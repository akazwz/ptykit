package ptykit

// syscall3 makes a system call with three arguments and returns its result
// or its error number. It is assembly, which Go calls directly: through
// syscall.RawSyscall6 each call also went through a Go function of its own
// before the system call, a call level that Rust's libc wrappers do not
// have, and Resize took 1% longer than Rust's.
func syscall3(trap, a1, a2, a3 uintptr) (r, errno uintptr)
