//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore ETXTBSY

import (
	"os"
	"syscall"
)

// writeProgram writes an executable script to path. A child forked during the write holds
// the file open until its exec, and a start of the script then fails with ETXTBSY
// (golang/go#22315). ForkLock delays such forks.
func writeProgram(path, script string) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, []byte(script), 0o700)
}
