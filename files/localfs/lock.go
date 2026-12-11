package localfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/skoszewski/simple-storage"
	"github.com/skoszewski/simple-storage/internal/fsutil"
)

// Lock modes, the third field of a lock file.
const (
	modeReplace = "replace"
	modeAppend  = "append"
)

// maxDelay is the longest wait between two tries for a lock or for a file being replaced.
const maxDelay = 50 * time.Millisecond

/*
lockInfo is the content of a lock file, one line "PID HOST MODE VALUE": VALUE is the size of the
file before the append in mode append, and "exists" or "new" in mode replace.
*/
type lockInfo struct {
	pid    int
	host   string
	mode   string
	size   int64
	exists bool
}

func (l lockInfo) String() string {
	value := "new"
	switch {
	case l.mode == modeAppend:
		value = strconv.FormatInt(l.size, 10)
	case l.exists:
		value = "exists"
	}
	return fmt.Sprintf("%d %s %s %s\n", l.pid, l.host, l.mode, value)
}

// parseLock reads a lock file's content, and reports false for one that is empty or incomplete.
func parseLock(data []byte) (lockInfo, bool) {
	line, ok := strings.CutSuffix(string(data), "\n")
	f := strings.Fields(line)
	if !ok || strings.Contains(line, "\n") || len(f) != 4 {
		return lockInfo{}, false
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil {
		return lockInfo{}, false
	}
	l := lockInfo{pid: pid, host: f[1], mode: f[2]}
	switch {
	case l.mode == modeAppend:
		if l.size, err = strconv.ParseInt(f[3], 10, 64); err != nil || l.size < 0 {
			return lockInfo{}, false
		}
	case l.mode == modeReplace && (f[3] == "exists" || f[3] == "new"):
		l.exists = f[3] == "exists"
	default:
		return lockInfo{}, false
	}
	return l, true
}

func lockName(name string) string { return name + ".lock" }

// readLock reads the lock of name, and reports false when there is none or it is incomplete.
func (s *store) readLock(name string) (lockInfo, fs.FileInfo, bool) {
	f, err := s.root.Open(lockName(name))
	if err != nil {
		return lockInfo{}, nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return lockInfo{}, nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return lockInfo{}, info, false
	}
	l, ok := parseLock(data)
	return l, info, ok
}

// heldLock is a lock this process holds.
type heldLock struct {
	s    *store
	name string
}

func (l *heldLock) release() error {
	return l.s.root.Remove(lockName(l.name))
}

/*
lock creates the lock file of name in mode, waiting while another writer holds it, until ctx is
done. It gives the description of name taken under the lock, nil when name does not exist. A lock
of a writer that died is taken over: a stale append is rolled back first.
*/
func (s *store) lock(ctx context.Context, name, mode string) (*heldLock, fs.FileInfo, error) {
	delay := time.Millisecond
	for {
		f, err := s.root.OpenFile(lockName(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			l := &heldLock{s: s, name: name}
			info, err := s.writeLock(f, name, mode)
			if err != nil {
				return nil, nil, errors.Join(err, l.release())
			}
			return l, info, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, nil, err
		}
		if err := s.takeStale(name); err != nil {
			return nil, nil, err
		}
		if err := sleep(ctx, &delay); err != nil {
			return nil, nil, &fs.PathError{Op: "lock", Path: name, Err: fmt.Errorf("%w: %w", storage.ErrLocked, err)}
		}
	}
}

/*
writeLock writes the content of the new lock file f of name. A lock of an append is synced with
its directory before the append starts.
*/
func (s *store) writeLock(f *os.File, name, mode string) (fs.FileInfo, error) {
	info, err := s.root.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		info, err = nil, nil
	}
	l := lockInfo{pid: os.Getpid(), host: s.host, mode: mode, exists: info != nil}
	if err == nil && info != nil && mode == modeAppend {
		l.size = info.Size()
	}
	if err == nil {
		_, err = f.WriteString(l.String())
	}
	if err == nil && mode == modeAppend {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && mode == modeAppend {
		err = fsutil.SyncDir(s.root, filepath.Dir(name))
	}
	return info, err
}

/*
takeStale removes the lock of name when its writer is gone: its host is this host and its PID
does not run, or it stayed incomplete for longer than the lock timeout. Before that it undoes the
writer's work: an append is truncated to the recorded size, a temporary file is removed, and a
file renamed to its backup by an unfinished commit is renamed back.
*/
func (s *store) takeStale(name string) error {
	l, info, ok := s.readLock(name)
	switch {
	case info == nil:
		return nil
	case !ok && time.Since(info.ModTime()) <= s.timeout:
		return nil
	case ok && (l.host != s.host || fsutil.PIDAlive(l.pid)):
		return nil
	}
	if ok && l.mode == modeAppend {
		if err := s.truncate(name, l.size); err != nil {
			return err
		}
	}
	if ok && l.mode == modeReplace {
		if err := s.root.Remove(name + ".tmp"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if _, err := s.root.Lstat(name); l.exists && errors.Is(err, fs.ErrNotExist) {
			if err := s.root.Rename(name+".bak", name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	now, err := s.root.Lstat(lockName(name))
	if err != nil || !os.SameFile(info, now) {
		return nil
	}
	if err := s.root.Remove(lockName(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// truncate cuts the file name to size when it is longer, and syncs it.
func (s *store) truncate(name string, size int64) error {
	f, err := s.root.OpenFile(name, os.O_WRONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && info.Size() > size {
		err = f.Truncate(size)
		if err == nil {
			err = f.Sync()
		}
	}
	return errors.Join(err, f.Close())
}

// sleep waits for delay, doubled up to maxDelay for the next call, or until ctx is done.
func sleep(ctx context.Context, delay *time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(*delay):
	}
	*delay = min(2**delay, maxDelay)
	return nil
}
