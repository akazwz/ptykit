package ptykit

import "golang.org/x/sys/unix"

// processCounters returns this process's context switches. Linux has no
// per-process system call count without tracing, so syscalls is -1.
func processCounters() counters {
	var ru unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &ru) != nil {
		return counters{syscalls: -1, mach: -1, csw: -1}
	}
	return counters{syscalls: -1, mach: -1, csw: int64(ru.Nvcsw) + int64(ru.Nivcsw)}
}

func helperRead(fd int, p []byte) (int, error)  { return sysRead(fd, p) }
func helperWrite(fd int, p []byte) (int, error) { return sysWrite(fd, p) }
