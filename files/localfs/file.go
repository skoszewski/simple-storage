package localfs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/skoszewski/simple-storage/internal/fsutil"
)

// testHook is called at named stages of a commit; tests replace it.
var testHook = func(stage string) {}

// readFile is a file open for reading; a regular file is read up to its committed size.
type readFile struct {
	f    *os.File
	name string
	r    *io.SectionReader
}

func (r *readFile) Read(p []byte) (int, error) {
	if r.r == nil {
		return r.f.Read(p)
	}
	return r.r.Read(p)
}

func (r *readFile) ReadAt(p []byte, off int64) (int, error) {
	if r.r == nil {
		return r.f.ReadAt(p, off)
	}
	return r.r.ReadAt(p, off)
}

func (r *readFile) Seek(offset int64, whence int) (int64, error) {
	if r.r == nil {
		return r.f.Seek(offset, whence)
	}
	return r.r.Seek(offset, whence)
}

func (r *readFile) Write([]byte) (int, error) { return 0, r.badFD("write") }

func (r *readFile) WriteAt([]byte, int64) (int, error) { return 0, r.badFD("write") }

func (r *readFile) Truncate(int64) error { return r.badFD("truncate") }

func (r *readFile) badFD(op string) error {
	return &fs.PathError{Op: op, Path: r.name, Err: syscall.EBADF}
}

func (r *readFile) Name() string { return r.name }

func (r *readFile) Stat() (fs.FileInfo, error) {
	info, err := r.f.Stat()
	if err != nil || r.r == nil {
		return info, err
	}
	return sized(info, info.Name(), r.r.Size()), nil
}

func (r *readFile) ReadDir(n int) ([]fs.DirEntry, error) { return r.f.ReadDir(n) }
func (r *readFile) Sync() error                          { return r.f.Sync() }
func (r *readFile) Close() error                         { return r.f.Close() }

/*
openReplace opens name for writing by copy-on-write under its lock: the handle reads and writes
name.tmp, which starts as a copy of name unless O_TRUNC is set.
*/
func (s *store) openReplace(ctx context.Context, name string, flag int, perm fs.FileMode, backup bool) (*writeFile, error) {
	l, info, err := s.lock(ctx, name, modeReplace)
	if err != nil {
		return nil, err
	}
	w, err := s.newWriteFile(l, info, name, flag, perm, backup)
	if err != nil {
		return nil, errors.Join(err, l.release())
	}
	return w, nil
}

func (s *store) newWriteFile(l *heldLock, info fs.FileInfo, name string, flag int, perm fs.FileMode, backup bool) (*writeFile, error) {
	switch {
	case info == nil && flag&os.O_CREATE == 0:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	case info != nil && flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrExist}
	case info != nil && info.IsDir():
		return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EISDIR}
	case info != nil && !info.Mode().IsRegular():
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	tmp := name + ".tmp"
	if err := s.root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if info != nil {
		perm = info.Mode().Perm()
	}
	access := flag & (os.O_WRONLY | os.O_RDWR | os.O_APPEND | os.O_SYNC)
	f, err := s.root.OpenFile(tmp, access|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return nil, err
	}
	w := &writeFile{s: s, f: f, lock: l, name: name, tmp: tmp, existed: info != nil, backup: backup}
	if info != nil {
		err = f.Chmod(perm)
		if err == nil && flag&os.O_TRUNC == 0 {
			err = s.copyInto(f, name)
		}
	}
	if err != nil {
		return nil, errors.Join(err, f.Close(), s.root.Remove(tmp))
	}
	return w, nil
}

// copyInto copies the file name into f and moves the offset of f back to the start.
func (s *store) copyInto(f *os.File, name string) error {
	src, err := s.root.Open(name)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, src)
	err = errors.Join(err, src.Close())
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	return err
}

/*
writeFile is a file open for writing by copy-on-write. Close commits name.tmp as name, with name
renamed to name.bak first when a backup was asked for; it commits nothing after a failed write.
*/
type writeFile struct {
	s       *store
	f       *os.File
	lock    *heldLock
	name    string
	tmp     string
	existed bool
	backup  bool
	err     error
	closed  bool
}

// fail keeps the first error of a change; Close commits nothing after one.
func (w *writeFile) fail(err error) error {
	if err != nil && w.err == nil {
		w.err = err
	}
	return err
}

func (w *writeFile) Read(p []byte) (int, error)              { return w.f.Read(p) }
func (w *writeFile) ReadAt(p []byte, off int64) (int, error) { return w.f.ReadAt(p, off) }

func (w *writeFile) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	return n, w.fail(err)
}

func (w *writeFile) WriteAt(p []byte, off int64) (int, error) {
	n, err := w.f.WriteAt(p, off)
	return n, w.fail(err)
}

func (w *writeFile) Seek(offset int64, whence int) (int64, error) {
	n, err := w.f.Seek(offset, whence)
	return n, w.fail(err)
}

func (w *writeFile) Truncate(size int64) error { return w.fail(w.f.Truncate(size)) }
func (w *writeFile) Sync() error               { return w.f.Sync() }
func (w *writeFile) Name() string              { return w.name }

func (w *writeFile) Stat() (fs.FileInfo, error) {
	info, err := w.f.Stat()
	if err != nil {
		return nil, err
	}
	return sized(info, filepath.Base(w.name), info.Size()), nil
}

func (w *writeFile) ReadDir(int) ([]fs.DirEntry, error) {
	return nil, &fs.PathError{Op: "readdirent", Path: w.name, Err: syscall.ENOTDIR}
}

func (w *writeFile) Close() error {
	if w.closed {
		return &fs.PathError{Op: "close", Path: w.name, Err: fs.ErrClosed}
	}
	w.closed = true
	err := w.err
	if err == nil {
		err = w.f.Sync()
	}
	err = errors.Join(err, w.f.Close())
	if err == nil {
		err = w.commit()
	}
	if err != nil {
		if rerr := w.s.root.Remove(w.tmp); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	return errors.Join(err, w.lock.release())
}

// commit renames name to name.bak when asked, then name.tmp to name, and syncs the directory.
func (w *writeFile) commit() error {
	ctx, cancel := context.WithTimeout(context.Background(), w.s.timeout)
	defer cancel()
	bak := w.name + ".bak"
	backedUp := false
	if w.backup && w.existed {
		if err := fsutil.Rename(ctx, w.s.root, w.name, bak); err != nil {
			return err
		}
		backedUp = true
		testHook("backed up")
	}
	if err := fsutil.Rename(ctx, w.s.root, w.tmp, w.name); err != nil {
		if backedUp {
			err = errors.Join(err, fsutil.Rename(ctx, w.s.root, bak, w.name))
		}
		return err
	}
	testHook("renamed")
	return fsutil.SyncDir(w.s.root, filepath.Dir(w.name))
}

/*
openAppend opens name for a real append under its lock, which records the size of name before the
append.
*/
func (s *store) openAppend(ctx context.Context, name string, flag int, perm fs.FileMode) (*appendFile, error) {
	l, info, err := s.lock(ctx, name, modeAppend)
	if err != nil {
		return nil, err
	}
	var f *os.File
	switch {
	case info == nil && flag&os.O_CREATE == 0:
		err = &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	case info != nil && flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
		err = &fs.PathError{Op: "open", Path: name, Err: fs.ErrExist}
	default:
		f, err = s.root.OpenFile(name, flag, perm)
	}
	if err != nil {
		return nil, errors.Join(err, l.release())
	}
	return &appendFile{File: f, s: s, lock: l, name: name, created: info == nil}, nil
}

// appendFile is a file open for a real append; Close syncs it and releases the lock.
type appendFile struct {
	*os.File
	s       *store
	lock    *heldLock
	name    string
	created bool
	closed  bool
}

func (a *appendFile) Name() string { return a.name }

func (a *appendFile) Close() error {
	if a.closed {
		return &fs.PathError{Op: "close", Path: a.name, Err: fs.ErrClosed}
	}
	a.closed = true
	err := errors.Join(a.File.Sync(), a.File.Close())
	if err == nil && a.created {
		err = fsutil.SyncDir(a.s.root, filepath.Dir(a.name))
	}
	return errors.Join(err, a.lock.release())
}
