//go:build !unix

package main

// setUmask does nothing where there is no umask; the folder is still made 0700.
func setUmask() {}
