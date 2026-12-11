// Package storage holds the error and the lock timeout shared by the storage types.
package storage

import (
	"errors"
	"time"
)

// DefaultLockTimeout is the lock wait of a store whose LockTimeout option is zero.
const DefaultLockTimeout = 10 * time.Second

// ErrLocked is the error, wrapped in an *fs.PathError, of a lock wait that ran out of time.
var ErrLocked = errors.New("file is locked")
