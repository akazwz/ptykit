package ptykit

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// procTaskinfo is struct proc_taskinfo from <sys/proc_info.h>.
type procTaskinfo struct {
	virtualSize, residentSize          uint64
	totalUser, totalSystem             uint64
	threadsUser, threadsSystem         uint64
	policy, faults, pageins, cowFaults int32
	messagesSent, messagesReceived     int32
	syscallsMach, syscallsUnix         int32
	csw, threadnum, numrunning         int32
	priority                           int32
}

// processCounters returns this process's system calls and context switches so
// far. macOS counts them per task; reading them needs no privileges.
func processCounters() (c counters) {
	const (
		procInfoCallPidinfo = 2
		procPidTaskinfo     = 4
	)
	var ti procTaskinfo
	_, _, e := syscall.Syscall6(unix.SYS_PROC_INFO, procInfoCallPidinfo, uintptr(unix.Getpid()),
		procPidTaskinfo, 0, uintptr(unsafe.Pointer(&ti)), unsafe.Sizeof(ti))
	if e != 0 {
		return counters{syscalls: -1, mach: -1, csw: -1}
	}
	return counters{syscalls: int64(ti.syscallsUnix), mach: int64(ti.syscallsMach), csw: int64(ti.csw)}
}

func helperRead(fd int, p []byte) (int, error)  { return unix.Read(fd, p) }
func helperWrite(fd int, p []byte) (int, error) { return unix.Write(fd, p) }
