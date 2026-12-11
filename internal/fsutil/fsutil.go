// Package fsutil holds platform-specific file system calls.
package fsutil

import (
	"context"
	"os"
	"time"
)

/*
Rename renames oldname to newname beneath root, replacing newname. On Windows it tries again
while another handle of newname makes the rename fail, until ctx is done.
*/
func Rename(ctx context.Context, root *os.Root, oldname, newname string) error {
	if err := prepareReplace(root, newname); err != nil {
		return err
	}
	delay := time.Millisecond
	for {
		err := root.Rename(oldname, newname)
		if err == nil || !retryRename(root, newname, err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay = min(2*delay, 50*time.Millisecond)
	}
}

// SyncDir syncs the directory dir beneath root; it does nothing on Windows.
func SyncDir(root *os.Root, dir string) error { return syncDir(root, dir) }

// PIDAlive reports whether a process of the PID runs on this host; it is true when it cannot tell.
func PIDAlive(pid int) bool { return pidAlive(pid) }
