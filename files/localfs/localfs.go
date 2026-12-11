/*
Package localfs is the files driver for a directory of the local file system. The directory is
opened with os.Root; names cannot reach outside it, and Open writes nothing.

A file opened for writing other than by O_APPEND is written to NAME.tmp, which starts as a copy of
NAME unless O_TRUNC is set. Close syncs NAME.tmp, renames NAME to NAME.bak when O_BACKUP is set,
renames NAME.tmp to NAME, and syncs the directory. A replaced file keeps its mode; a new file gets
the mode given, less the umask.

While a file is open for writing, NAME.lock exists. It is created exclusively and holds one line
"PID HOST MODE VALUE", where MODE is replace or append. A lock whose host is this host and whose
process no longer runs, or which stays incomplete for longer than the lock timeout, is taken over:
an append is truncated back to the size recorded in the lock, NAME.tmp is removed, and NAME.bak is
renamed back to NAME when a commit stopped between its two renames.

O_APPEND without O_TRUNC writes to NAME in place. Its lock records the size of NAME before the
append and is synced with its directory before the append starts. While it is held, reads and Stat
see NAME up to that size. A read that finds NAME missing between the two renames of a commit with
a backup waits for the new file.

On Windows a rename is tried again while another handle keeps the target open, up to the lock
timeout. The only files the driver adds are NAME.lock, NAME.tmp and NAME.bak beside the file
written, and ReadDir lists them.
*/
package localfs

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/skoszewski/simple-storage"
	"github.com/skoszewski/simple-storage/files"
)

// store is a store of the files beneath one local directory.
type store struct {
	root    *os.Root
	host    string
	timeout time.Duration
}

/*
Open opens the existing directory dir as a store. It writes nothing; a store that is only read
needs read permission only.
*/
func Open(dir string, opts files.Options) (files.Files, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "localhost"
	}
	return &store{root: root, host: host, timeout: cmp.Or(opts.LockTimeout, storage.DefaultLockTimeout)}, nil
}

func (s *store) Close() error { return s.root.Close() }

func (s *store) Open(name string) (files.File, error) {
	return s.OpenFile(name, os.O_RDONLY, 0)
}

func (s *store) Create(name string) (files.File, error) {
	return s.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o666)
}

func (s *store) OpenFile(name string, flag int, perm fs.FileMode) (files.File, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	return s.OpenFileContext(ctx, name, flag, perm)
}

func (s *store) OpenFileContext(ctx context.Context, name string, flag int, perm fs.FileMode) (files.File, error) {
	backup := flag&files.O_BACKUP != 0
	flag &^= files.O_BACKUP
	write := flag&(os.O_WRONLY|os.O_RDWR) != 0
	switch {
	case !write && flag&(os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	case !write:
		return s.openRead(ctx, name)
	case flag&os.O_APPEND != 0 && flag&os.O_TRUNC == 0:
		return s.openAppend(ctx, name, flag, perm)
	default:
		return s.openReplace(ctx, name, flag, perm, backup)
	}
}

func (s *store) ReadFile(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	f, err := s.openRead(ctx, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if f.r == nil {
		return nil, &fs.PathError{Op: "read", Path: name, Err: syscall.EISDIR}
	}
	data := make([]byte, f.r.Size())
	n, err := io.ReadFull(f.r, data)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	return data[:n], err
}

func (s *store) WriteFile(name string, data []byte, perm fs.FileMode) error {
	f, err := s.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func (s *store) Stat(name string) (fs.FileInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	delay := time.Millisecond
	for {
		info, err := s.root.Stat(name)
		if err == nil {
			if info.Mode().IsRegular() {
				return sized(info, info.Name(), s.committedSize(name, info.Size())), nil
			}
			return info, nil
		}
		if !s.replacing(name, err) || sleep(ctx, &delay) != nil {
			return nil, err
		}
	}
}

func (s *store) Lstat(name string) (fs.FileInfo, error) { return s.root.Lstat(name) }

func (s *store) ReadDir(name string) ([]fs.DirEntry, error) {
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

func (s *store) Mkdir(name string, perm fs.FileMode) error    { return s.root.Mkdir(name, perm) }
func (s *store) MkdirAll(name string, perm fs.FileMode) error { return s.root.MkdirAll(name, perm) }
func (s *store) Remove(name string) error                     { return s.root.Remove(name) }
func (s *store) RemoveAll(name string) error                  { return s.root.RemoveAll(name) }
func (s *store) Rename(oldname, newname string) error         { return s.root.Rename(oldname, newname) }

/*
openRead opens name for reading. A regular file is read up to its committed size at the open.
When name is missing while a commit with a backup replaces it, it waits for the new file until
ctx is done.
*/
func (s *store) openRead(ctx context.Context, name string) (*readFile, error) {
	delay := time.Millisecond
	for {
		f, err := s.root.Open(name)
		if err == nil {
			return s.newReadFile(f, name)
		}
		if !s.replacing(name, err) {
			return nil, err
		}
		if sleep(ctx, &delay) != nil {
			return nil, err
		}
	}
}

func (s *store) newReadFile(f *os.File, name string) (*readFile, error) {
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	r := &readFile{f: f, name: name}
	if info.Mode().IsRegular() {
		r.r = io.NewSectionReader(f, 0, s.committedSize(name, info.Size()))
	}
	return r, nil
}

/*
committedSize gives the part of size, the size of the file name, that is committed: while an
append holds the lock, the size before the append. The lock is read after the size is taken.
*/
func (s *store) committedSize(name string, size int64) int64 {
	if l, _, ok := s.readLock(name); ok && l.mode == modeAppend {
		return min(size, l.size)
	}
	return size
}

// replacing reports whether err, of a read of name, is a missing file that a commit replaces.
func (s *store) replacing(name string, err error) bool {
	if !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	l, _, ok := s.readLock(name)
	return ok && l.mode == modeReplace && l.exists
}

// sizedInfo is a description of a file with another name or size.
type sizedInfo struct {
	fs.FileInfo
	name string
	size int64
}

func sized(info fs.FileInfo, name string, size int64) fs.FileInfo {
	return sizedInfo{FileInfo: info, name: name, size: size}
}

func (i sizedInfo) Name() string { return i.name }
func (i sizedInfo) Size() int64  { return i.size }
