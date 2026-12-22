//go:build unix

package main

import "syscall"

// setUmask makes every file this process creates (the device store, SQLite's journal beside
// it, the allowlist) private to this user.
func setUmask() { syscall.Umask(0o077) }
