/*
Package files defines a file API that follows the os package. A Files store has the os functions
of the same name, with the same flags, modes and *fs.PathError errors, and adds:

  - copy-on-write: a file opened for writing is changed on a private copy, which replaces the
    file when the handle is closed; a read sees the old or the new content, never a part. When a
    write, seek or truncation of the handle failed, Close commits nothing;
  - one backup: with the flag O_BACKUP, Close keeps the replaced content as NAME.bak, replacing an
    older backup;
  - one writer per file: a writer waits while another writer holds the file, until the context of
    OpenFileContext is done or Options.LockTimeout passes, and then fails with an *fs.PathError
    that wraps storage.ErrLocked;
  - append: O_APPEND without O_TRUNC appends to the file, and readers see the appended data once
    it is committed.

Reads take no lock and do not wait for writers; they see committed content only, and Stat of a
file being appended to reports its committed size. Directory calls behave as the os functions.
*/
package files

import (
	"context"
	"io"
	"io/fs"
	"os"
	"time"
)

/*
O_BACKUP is a flag of OpenFile that renames the file the write replaces to NAME.bak, replacing an
older backup. It is a bit none of the os flags use, and it is not passed to the operating system.
*/
const O_BACKUP = 0x40000000

// Options configure a store.
type Options struct {
	// LockTimeout bounds the wait of calls without a context for a lock, or for a file being
	// replaced; zero means storage.DefaultLockTimeout.
	LockTimeout time.Duration
}

/*
Files is a store of files and directories beneath one directory. Names are relative to it. The
methods behave as the os functions of the same name, with the additions described in the package
documentation.
*/
type Files interface {
	// Open opens the file name for reading.
	Open(name string) (File, error)
	// Create creates or truncates the file name, as OpenFile(name, O_RDWR|O_CREATE|O_TRUNC, 0666).
	Create(name string) (File, error)
	// OpenFile opens the file name with the os flags and O_BACKUP, waiting up to the lock timeout
	// for the lock of a write.
	OpenFile(name string, flag int, perm fs.FileMode) (File, error)
	// OpenFileContext is OpenFile, waiting for the lock or for a file being replaced until ctx is done.
	OpenFileContext(ctx context.Context, name string, flag int, perm fs.FileMode) (File, error)
	// ReadFile reads the committed content of the file name.
	ReadFile(name string) ([]byte, error)
	// WriteFile replaces the content of the file name, creating it with perm when missing.
	WriteFile(name string, data []byte, perm fs.FileMode) error
	// Stat describes the file name; the size of a file being appended to is its committed size.
	Stat(name string) (fs.FileInfo, error)
	// Lstat describes the file name without following a final symbolic link.
	Lstat(name string) (fs.FileInfo, error)
	// ReadDir lists the directory name, sorted by name.
	ReadDir(name string) ([]fs.DirEntry, error)
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
	Rename(oldname, newname string) error
	// Close releases the store; files open from it stay usable.
	Close() error
}

/*
File is an open file of a store. A file open for writing other than by O_APPEND works on a private
copy that its Close commits; Close commits nothing when a write, truncation or seek of it failed.
*/
type File interface {
	io.Reader
	io.ReaderAt
	io.Writer
	io.WriterAt
	io.Seeker
	io.Closer
	Name() string
	Stat() (fs.FileInfo, error)
	ReadDir(n int) ([]fs.DirEntry, error)
	Truncate(size int64) error
	Sync() error
}

// Flags of the os package for OpenFile.
const (
	O_RDONLY = os.O_RDONLY
	O_WRONLY = os.O_WRONLY
	O_RDWR   = os.O_RDWR
	O_APPEND = os.O_APPEND
	O_CREATE = os.O_CREATE
	O_EXCL   = os.O_EXCL
	O_SYNC   = os.O_SYNC
	O_TRUNC  = os.O_TRUNC
)
