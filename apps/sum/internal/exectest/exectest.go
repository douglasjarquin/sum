// Package exectest writes files that a test runs as programs.
//
// Linux refuses to exec a file while any process holds it open for writing
// (ETXTBSY). A fork copies every open descriptor of the forking process, and
// the child keeps those copies until its own exec closes them, so a file one
// goroutine has just written can be "text file busy" because another
// goroutine forked while the write descriptor was open. Every fork in
// syscall and os/exec holds syscall.ForkLock for writing across the clone, so
// a file opened, written and closed under the read lock is never open when a
// child copies this process's descriptors.
package exectest

import (
	"os"
	"syscall"
)

// WriteFile is os.WriteFile for a file the test will execute.
func WriteFile(name string, data []byte, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(name, data, perm)
}
