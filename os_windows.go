//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// setUmask does nothing: Windows has no umask, and whatspipe sets no permissions there.
func setUmask() {}

// lockFile takes an exclusive lock on f, waiting for it.
func lockFile(f *os.File) error {
	var ol windows.Overlapped
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &ol)
}
