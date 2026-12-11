package fsutil

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// stillActive is the exit code GetExitCodeProcess gives for a process that runs.
const stillActive = 259

// prepareReplace gives a regular target without owner write the owner write permission.
func prepareReplace(root *os.Root, newname string) error {
	info, err := root.Lstat(newname)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o200 != 0 {
		return nil
	}
	return root.Chmod(newname, info.Mode().Perm()|0o200)
}

/*
retryRename reports whether a failed rename is tried again: on a sharing violation, and on a
denied access while the target is a file that is not read-only.
*/
func retryRename(root *os.Root, newname string, err error) bool {
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return true
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return false
	}
	info, statErr := root.Lstat(newname)
	return statErr == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o200 != 0
}

func syncDir(*os.Root, string) error { return nil }

func pidAlive(pid int) bool {
	if pid <= 0 {
		return true
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}
