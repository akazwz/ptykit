package ptykit

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The system calls on the master that the terminal makes once it is
// running go to the kernel directly, without unix.Syscall telling the
// scheduler that the goroutine may block. With the master non-blocking none
// of them waits for an event: a read or write that cannot proceed at once
// returns EAGAIN, and TIOCSWINSZ sets the size and signals the foreground
// process group. They can only wait briefly for the terminal's locks. That is
// what Go's own syscall and x/sys/unix make raw calls of (their //sysnb):
// kill, which signals as TIOCSWINSZ does, and epoll_ctl, which takes a mutex.
//
// Telling the scheduler costs on its own: on Linux, ReadAvailable that finds
// nothing took 448 ns through unix.Read and takes 410 ns this way. And
// whenever every P has been idle, as while a reader waits for an echo, the
// first such call also wakes sysmon from its deep sleep and resets it to
// 20 µs naps: in BenchmarkEcho, 1.25 context switches per round trip instead
// of 1, and 1 µs more CPU.

func sysRead(fd int, p []byte) (int, error) {
	r, _, e := syscall.RawSyscall6(unix.SYS_READ, uintptr(fd), uintptr(unsafe.Pointer(unsafe.SliceData(p))), uintptr(len(p)), 0, 0, 0)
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
	r, _, e := syscall.RawSyscall6(unix.SYS_WRITE, uintptr(fd), uintptr(unsafe.Pointer(unsafe.SliceData(p))), uintptr(len(p)), 0, 0, 0)
	if e != 0 {
		return 0, e
	}
	n := int(r)
	if raceEnabled && n > 0 {
		raceReadRange(unsafe.Pointer(unsafe.SliceData(p)), n)
	}
	return n, nil
}

func setWinsize(fd int, s Size) error {
	ws := unix.Winsize{Row: s.Rows, Col: s.Cols, Xpixel: s.XPixel, Ypixel: s.YPixel}
	_, _, e := syscall.RawSyscall6(unix.SYS_IOCTL, uintptr(fd), unix.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)), 0, 0, 0)
	if e != 0 {
		return e
	}
	return nil
}

// ioSync orders reads after the writes they read, for the race detector, as
// in x/sys/unix.
var ioSync int64
