//go:build linux && !amd64

package ptykit

import "syscall"

// syscall3 makes a system call with three arguments and returns its result
// or its error number. It does not split the stack, so a pointer passed as
// an argument stays valid until the call returns; the callers keep what it
// points to alive.
//
//go:nosplit
func syscall3(trap, a1, a2, a3 uintptr) (r, errno uintptr) {
	r, _, e := syscall.RawSyscall6(trap, a1, a2, a3, 0, 0, 0)
	return r, uintptr(e)
}
