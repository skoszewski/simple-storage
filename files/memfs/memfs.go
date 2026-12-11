/*
Package memfs is the files driver that keeps a tree of files and directories in memory:

  - a file opened for writing is written to a private copy, which replaces the file when the
    handle is closed; a failed write, seek or truncation makes Close commit nothing;
  - with O_BACKUP the replaced content is kept as NAME.bak;
  - one writer at a time per file: another writer waits until the first closes, bounded by its
    context or Options.LockTimeout, and then fails with storage.ErrLocked;
  - O_APPEND appends to a private copy, committed when the handle is closed;
  - reads never wait, and a read handle sees the content committed when it was opened.

The lock is held in memory; no NAME.lock or NAME.tmp entries exist. There are no symbolic
links, modes are kept as given, and names follow fs.ValidPath.
*/
package memfs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/skoszewski/simple-storage"
	"github.com/skoszewski/simple-storage/files"
)

// node is a file or a directory. The data of a file is never changed in place.
type node struct {
	dir      bool
	data     []byte
	mode     fs.FileMode
	mod      time.Time
	children map[string]*node
}

func (n *node) info(name string) fs.FileInfo {
	mode := n.mode
	if n.dir {
		mode |= fs.ModeDir
	}
	return fileInfo{name: name, size: int64(len(n.data)), mode: mode, mod: n.mod}
}

// store is a store of files in memory.
type store struct {
	mu      sync.Mutex
	root    *node
	locks   map[string]chan struct{}
	timeout time.Duration
	closed  bool
}

// New gives an empty store.
func New(opts files.Options) files.Files {
	return &store{
		root:    &node{dir: true, mode: 0o755, mod: time.Now(), children: map[string]*node{}},
		locks:   map[string]chan struct{}{},
		timeout: cmp.Or(opts.LockTimeout, storage.DefaultLockTimeout),
	}
}

func (s *store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *store) Open(name string) (files.File, error) { return s.OpenFile(name, os.O_RDONLY, 0) }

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
	if !write {
		if flag&(os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
			return nil, pathError("open", name, fs.ErrInvalid)
		}
		return s.openRead(name)
	}
	if err := s.lock(ctx, name); err != nil {
		return nil, err
	}
	w, err := s.openWrite(name, flag, perm, backup)
	if err != nil {
		s.unlock(name)
		return nil, err
	}
	return w, nil
}

func (s *store) ReadFile(name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.find("read", name)
	if err != nil {
		return nil, err
	}
	if n.dir {
		return nil, pathError("read", name, syscall.EISDIR)
	}
	return slices.Clone(n.data), nil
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
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.find("stat", name)
	if err != nil {
		return nil, err
	}
	return n.info(path.Base(name)), nil
}

func (s *store) Lstat(name string) (fs.FileInfo, error) { return s.Stat(name) }

func (s *store) ReadDir(name string) ([]fs.DirEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.find("readdirent", name)
	if err != nil {
		return nil, err
	}
	if !n.dir {
		return nil, pathError("readdirent", name, syscall.ENOTDIR)
	}
	return entries(n), nil
}

func (s *store) Mkdir(name string, perm fs.FileMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, base, err := s.parent("mkdir", name)
	if err != nil {
		return err
	}
	if _, ok := parent.children[base]; ok {
		return pathError("mkdir", name, fs.ErrExist)
	}
	parent.children[base] = &node{dir: true, mode: perm.Perm(), mod: time.Now(), children: map[string]*node{}}
	return nil
}

func (s *store) MkdirAll(name string, perm fs.FileMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check("mkdir", name); err != nil {
		return err
	}
	n := s.root
	if name == "." {
		return nil
	}
	for elem := range strings.SplitSeq(name, "/") {
		child, ok := n.children[elem]
		if !ok {
			child = &node{dir: true, mode: perm.Perm(), mod: time.Now(), children: map[string]*node{}}
			n.children[elem] = child
		}
		if !child.dir {
			return pathError("mkdir", name, syscall.ENOTDIR)
		}
		n = child
	}
	return nil
}

func (s *store) Remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, base, err := s.parent("remove", name)
	if err != nil {
		return err
	}
	n, ok := parent.children[base]
	switch {
	case !ok:
		return pathError("remove", name, fs.ErrNotExist)
	case n.dir && len(n.children) > 0:
		return pathError("remove", name, syscall.ENOTEMPTY)
	}
	delete(parent.children, base)
	return nil
}

func (s *store) RemoveAll(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, base, err := s.parent("removeall", name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	delete(parent.children, base)
	return nil
}

func (s *store) Rename(oldname, newname string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	op := "rename"
	oldParent, oldBase, err := s.parent(op, oldname)
	if err != nil {
		return err
	}
	n, ok := oldParent.children[oldBase]
	if !ok {
		return pathError(op, oldname, fs.ErrNotExist)
	}
	newParent, newBase, err := s.parent(op, newname)
	if err != nil {
		return err
	}
	if n.dir && (newname == oldname || strings.HasPrefix(newname, oldname+"/")) {
		return pathError(op, newname, fs.ErrInvalid)
	}
	if target, ok := newParent.children[newBase]; ok && target != n {
		switch {
		case n.dir && !target.dir:
			return pathError(op, newname, syscall.ENOTDIR)
		case !n.dir && target.dir:
			return pathError(op, newname, syscall.EISDIR)
		case target.dir && len(target.children) > 0:
			return pathError(op, newname, syscall.ENOTEMPTY)
		}
	}
	delete(oldParent.children, oldBase)
	newParent.children[newBase] = n
	return nil
}

// openRead opens the committed content of name, or the listing of a directory.
func (s *store) openRead(name string) (files.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.find("open", name)
	if err != nil {
		return nil, err
	}
	r := &readFile{name: name, info: n.info(path.Base(name))}
	if n.dir {
		r.entries = entries(n)
	} else {
		r.r = bytes.NewReader(n.data)
	}
	return r, nil
}

// openWrite opens name for writing on a private copy; the caller holds the lock of name.
func (s *store) openWrite(name string, flag int, perm fs.FileMode, backup bool) (*writeFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, base, err := s.parent("open", name)
	if err != nil {
		return nil, err
	}
	n, exists := parent.children[base]
	switch {
	case !exists && flag&os.O_CREATE == 0:
		return nil, pathError("open", name, fs.ErrNotExist)
	case exists && flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
		return nil, pathError("open", name, fs.ErrExist)
	case exists && n.dir:
		return nil, pathError("open", name, syscall.EISDIR)
	}
	w := &writeFile{
		s:        s,
		name:     name,
		mode:     perm.Perm(),
		existed:  exists,
		backup:   backup,
		readable: flag&os.O_RDWR != 0,
		append:   flag&os.O_APPEND != 0,
	}
	if exists {
		w.mode = n.mode
		if flag&os.O_TRUNC == 0 {
			w.data = slices.Clone(n.data)
		}
	}
	return w, nil
}

// commit replaces the content of the file of w, keeping the old content as NAME.bak when asked.
func (s *store) commit(w *writeFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, base, err := s.walk("close", w.name)
	if err != nil {
		return err
	}
	old, exists := parent.children[base]
	if exists && old.dir {
		return pathError("close", w.name, syscall.EISDIR)
	}
	now := time.Now()
	if w.backup && w.existed && exists {
		if bak, ok := parent.children[base+".bak"]; ok && bak.dir {
			return pathError("close", w.name+".bak", syscall.EISDIR)
		}
		parent.children[base+".bak"] = &node{data: old.data, mode: old.mode, mod: old.mod}
	}
	parent.children[base] = &node{data: slices.Clone(w.data), mode: w.mode, mod: now}
	return nil
}

// lock takes the write lock of name, waiting until ctx is done.
func (s *store) lock(ctx context.Context, name string) error {
	key := path.Clean(name)
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return pathError("open", name, fs.ErrClosed)
		}
		held, ok := s.locks[key]
		if !ok {
			s.locks[key] = make(chan struct{})
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		select {
		case <-held:
		case <-ctx.Done():
			return pathError("lock", name, errors.Join(storage.ErrLocked, ctx.Err()))
		}
	}
}

// unlock releases the write lock of name and wakes its waiters.
func (s *store) unlock(name string) {
	key := path.Clean(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.locks[key]; ok {
		close(held)
		delete(s.locks, key)
	}
}

// check reports a closed store or an invalid name.
func (s *store) check(op, name string) error {
	if s.closed {
		return pathError(op, name, fs.ErrClosed)
	}
	if !fs.ValidPath(name) {
		return pathError(op, name, fs.ErrInvalid)
	}
	return nil
}

// find gives the node of name.
func (s *store) find(op, name string) (*node, error) {
	if err := s.check(op, name); err != nil {
		return nil, err
	}
	if name == "." {
		return s.root, nil
	}
	parent, base, err := s.parent(op, name)
	if err != nil {
		return nil, err
	}
	n, ok := parent.children[base]
	if !ok {
		return nil, pathError(op, name, fs.ErrNotExist)
	}
	return n, nil
}

// parent gives the directory that holds name, and the last element of name.
func (s *store) parent(op, name string) (*node, string, error) {
	if err := s.check(op, name); err != nil {
		return nil, "", err
	}
	return s.walk(op, name)
}

// walk gives the directory that holds the valid name, and the last element of name, on a closed
// store too.
func (s *store) walk(op, name string) (*node, string, error) {
	if name == "." {
		return nil, "", pathError(op, name, fs.ErrInvalid)
	}
	elems := strings.Split(name, "/")
	n := s.root
	for _, elem := range elems[:len(elems)-1] {
		child, ok := n.children[elem]
		if !ok {
			return nil, "", pathError(op, name, fs.ErrNotExist)
		}
		if !child.dir {
			return nil, "", pathError(op, name, syscall.ENOTDIR)
		}
		n = child
	}
	return n, elems[len(elems)-1], nil
}

// entries lists the directory n, sorted by name.
func entries(n *node) []fs.DirEntry {
	list := make([]fs.DirEntry, 0, len(n.children))
	for name, child := range n.children {
		list = append(list, fs.FileInfoToDirEntry(child.info(name)))
	}
	slices.SortFunc(list, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return list
}

func pathError(op, name string, err error) error {
	return &fs.PathError{Op: op, Path: name, Err: err}
}

type fileInfo struct {
	name string
	size int64
	mode fs.FileMode
	mod  time.Time
}

func (i fileInfo) Name() string       { return i.name }
func (i fileInfo) Size() int64        { return i.size }
func (i fileInfo) Mode() fs.FileMode  { return i.mode }
func (i fileInfo) ModTime() time.Time { return i.mod }
func (i fileInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fileInfo) Sys() any           { return nil }

// readFile is a file or directory open for reading, on the content committed at the open.
type readFile struct {
	name    string
	info    fs.FileInfo
	r       *bytes.Reader
	entries []fs.DirEntry
	closed  bool
}

func (r *readFile) Read(p []byte) (int, error) {
	if err := r.usable("read", false); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (r *readFile) ReadAt(p []byte, off int64) (int, error) {
	if err := r.usable("read", false); err != nil {
		return 0, err
	}
	return r.r.ReadAt(p, off)
}

func (r *readFile) Seek(offset int64, whence int) (int64, error) {
	if err := r.usable("seek", false); err != nil {
		return 0, err
	}
	return r.r.Seek(offset, whence)
}

func (r *readFile) Write([]byte) (int, error) { return 0, pathError("write", r.name, syscall.EBADF) }
func (r *readFile) WriteAt([]byte, int64) (int, error) {
	return 0, pathError("write", r.name, syscall.EBADF)
}
func (r *readFile) Truncate(int64) error { return pathError("truncate", r.name, syscall.EBADF) }
func (r *readFile) Name() string         { return r.name }
func (r *readFile) Sync() error          { return r.usable("sync", true) }

func (r *readFile) Stat() (fs.FileInfo, error) {
	if err := r.usable("stat", true); err != nil {
		return nil, err
	}
	return r.info, nil
}

func (r *readFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if err := r.usable("readdirent", true); err != nil {
		return nil, err
	}
	if r.r != nil {
		return nil, pathError("readdirent", r.name, syscall.ENOTDIR)
	}
	if n <= 0 {
		list := r.entries
		r.entries = nil
		return list, nil
	}
	if len(r.entries) == 0 {
		return nil, io.EOF
	}
	n = min(n, len(r.entries))
	list := r.entries[:n]
	r.entries = r.entries[n:]
	return list, nil
}

func (r *readFile) Close() error {
	if r.closed {
		return pathError("close", r.name, fs.ErrClosed)
	}
	r.closed = true
	return nil
}

// usable reports a closed handle, or a directory used as a file unless dirOK.
func (r *readFile) usable(op string, dirOK bool) error {
	switch {
	case r.closed:
		return pathError(op, r.name, fs.ErrClosed)
	case r.r == nil && !dirOK:
		return pathError(op, r.name, syscall.EISDIR)
	}
	return nil
}

/*
writeFile is a file open for writing on a private copy of its content. Close commits the copy,
keeping the old content as NAME.bak when a backup was asked for; it commits nothing after a
failed write, seek or truncation.
*/
type writeFile struct {
	s        *store
	name     string
	data     []byte
	off      int64
	mode     fs.FileMode
	existed  bool
	backup   bool
	readable bool
	append   bool
	err      error
	closed   bool
}

// fail keeps the first error of a change; Close commits nothing after one.
func (w *writeFile) fail(err error) error {
	if err != nil && w.err == nil {
		w.err = err
	}
	return err
}

func (w *writeFile) Read(p []byte) (int, error) {
	n, err := w.ReadAt(p, w.off)
	w.off += int64(n)
	return n, err
}

func (w *writeFile) ReadAt(p []byte, off int64) (int, error) {
	switch {
	case w.closed:
		return 0, pathError("read", w.name, fs.ErrClosed)
	case !w.readable:
		return 0, pathError("read", w.name, syscall.EBADF)
	case off < 0:
		return 0, pathError("read", w.name, fs.ErrInvalid)
	}
	return bytes.NewReader(w.data).ReadAt(p, off)
}

func (w *writeFile) Write(p []byte) (int, error) {
	if w.append {
		w.off = int64(len(w.data))
	}
	n, err := w.WriteAt(p, w.off)
	w.off += int64(n)
	return n, err
}

func (w *writeFile) WriteAt(p []byte, off int64) (int, error) {
	switch {
	case w.closed:
		return 0, pathError("write", w.name, fs.ErrClosed)
	case off < 0:
		return 0, w.fail(pathError("write", w.name, fs.ErrInvalid))
	}
	if end := off + int64(len(p)); end > int64(len(w.data)) {
		w.data = append(w.data, make([]byte, end-int64(len(w.data)))...)
	}
	copy(w.data[off:], p)
	return len(p), nil
}

func (w *writeFile) Seek(offset int64, whence int) (int64, error) {
	if w.closed {
		return 0, pathError("seek", w.name, fs.ErrClosed)
	}
	switch whence {
	case io.SeekCurrent:
		offset += w.off
	case io.SeekEnd:
		offset += int64(len(w.data))
	case io.SeekStart:
	default:
		return 0, w.fail(pathError("seek", w.name, fs.ErrInvalid))
	}
	if offset < 0 {
		return 0, w.fail(pathError("seek", w.name, fs.ErrInvalid))
	}
	w.off = offset
	return offset, nil
}

func (w *writeFile) Truncate(size int64) error {
	switch {
	case w.closed:
		return pathError("truncate", w.name, fs.ErrClosed)
	case size < 0:
		return w.fail(pathError("truncate", w.name, fs.ErrInvalid))
	case size <= int64(len(w.data)):
		w.data = w.data[:size]
	default:
		w.data = append(w.data, make([]byte, size-int64(len(w.data)))...)
	}
	return nil
}

func (w *writeFile) Sync() error  { return nil }
func (w *writeFile) Name() string { return w.name }

func (w *writeFile) Stat() (fs.FileInfo, error) {
	return fileInfo{name: path.Base(w.name), size: int64(len(w.data)), mode: w.mode, mod: time.Now()}, nil
}

func (w *writeFile) ReadDir(int) ([]fs.DirEntry, error) {
	return nil, pathError("readdirent", w.name, syscall.ENOTDIR)
}

func (w *writeFile) Close() error {
	if w.closed {
		return pathError("close", w.name, fs.ErrClosed)
	}
	w.closed = true
	defer w.s.unlock(w.name)
	if w.err != nil {
		return w.err
	}
	return w.s.commit(w)
}
