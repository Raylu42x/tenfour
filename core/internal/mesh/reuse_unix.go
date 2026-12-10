//go:build !windows

package mesh

import "syscall"

// Several processes (and the Node version during migration) may share the
// discovery port, and we must be allowed to send broadcasts.
func reuseControl(network, address string, c syscall.RawConn) error {
	var serr error
	c.Control(func(fd uintptr) {
		syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1)
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	})
	return serr
}
