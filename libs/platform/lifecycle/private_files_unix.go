//go:build !windows

package lifecycle

import "syscall"

const noFollow = syscall.O_NOFOLLOW
const nonBlocking = syscall.O_NONBLOCK
