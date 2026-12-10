//go:build !linux && !windows

package mesh

import "syscall"

const soReusePort = syscall.SO_REUSEPORT
