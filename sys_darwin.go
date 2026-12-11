package ptykit

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The system calls on the master that the terminal makes once it is running
// go to libc directly, through the syscall package's rawSyscall, without
// telling the scheduler that the goroutine may block, as on Linux
// (sys_linux.go); x/sys/unix makes its calls through the same function. The
// master is non-blocking, so none of them waits for an event. Through
// unix.Read and the like each call also told the scheduler, and when every P
// had been idle, as while a reader waits for an echo, the first such call
// woke sysmon.
//
// The functions of libc are reached through trampolines of this package
// (sys_darwin_*.s), as in x/sys/unix.

//go:linkname rawSyscall syscall.rawSyscall
func rawSyscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err syscall.Errno)

var (
	libc_read_trampoline_addr  uintptr
	libc_write_trampoline_addr uintptr
	libc_ioctl_trampoline_addr uintptr
)

//go:cgo_import_dynamic libc_read read "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_write write "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_ioctl ioctl "/usr/lib/libSystem.B.dylib"

func sysRead(fd int, p []byte) (int, error) {
	r, _, e := rawSyscall(libc_read_trampoline_addr, uintptr(fd), uintptr(unsafe.Pointer(unsafe.SliceData(p))), uintptr(len(p)))
	runtime.KeepAlive(p)
	if e != 0 {
		return 0, e
	}
	n := int(r)
	if raceEnabled {
		if n > 0 {
			raceWriteRange(unsafe.Pointer(unsafe.SliceData(p)), n)
		}
		raceAcquire(unsafe.Pointer(&ioSync))
	}
	return n, nil
}

func sysWrite(fd int, p []byte) (int, error) {
	if raceEnabled {
		raceReleaseMerge(unsafe.Pointer(&ioSync))
	}
	r, _, e := rawSyscall(libc_write_trampoline_addr, uintptr(fd), uintptr(unsafe.Pointer(unsafe.SliceData(p))), uintptr(len(p)))
	runtime.KeepAlive(p)
	if e != 0 {
		return 0, e
	}
	n := int(r)
	if raceEnabled && n > 0 {
		raceReadRange(unsafe.Pointer(unsafe.SliceData(p)), n)
	}
	return n, nil
}

func setWinsize(fd int, ws *unix.Winsize) syscall.Errno {
	_, _, e := rawSyscall(libc_ioctl_trampoline_addr, uintptr(fd), unix.TIOCSWINSZ, uintptr(unsafe.Pointer(ws)))
	runtime.KeepAlive(ws)
	return e
}
