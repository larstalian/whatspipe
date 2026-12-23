//go:build unix

package main

import (
	"os"
	"syscall"
)

// setUmask makes every file this process creates (the device store, SQLite's journal beside
// it, the allowlist) private to this user.
func setUmask() { syscall.Umask(0o077) }

// lockFile takes an exclusive lock on f, waiting for it.
func lockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }
