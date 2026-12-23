//go:build !unix && !windows

package main

import "os"

// setUmask does nothing where there is no umask.
func setUmask() {}

// lockFile does nothing where renraku knows no file lock: there, two renraku processes changing
// the allowlist at the same moment can lose one of the changes.
func lockFile(*os.File) error { return nil }
