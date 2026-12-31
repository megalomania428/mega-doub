// cspell:ignore ETXTBSY

// Package executable writes programs that the process starts right after the write.
package executable

import (
	"os"
	"syscall"
)

// Write writes an executable script to path. A child forked during the write holds the
// file open until its exec, and a start of the script then fails with ETXTBSY
// (golang/go#22315). ForkLock delays such forks.
func Write(path, script string) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, []byte(script), 0o700)
}
