//go:build unix

package fsutil

import (
	"errors"
	"os"
	"syscall"
)

// prepareReplace does nothing on Unix.
func prepareReplace(*os.Root, string) error { return nil }

// retryRename reports false on Unix.
func retryRename(*os.Root, string, error) bool { return false }

func syncDir(root *os.Root, dir string) error {
	d, err := root.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return true
	}
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
