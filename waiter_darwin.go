package ptykit

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// On macOS a duplicate of the master is in Go's netpoller, and reads and
// writes wait on it for input and room. A kqueue holding the master for one
// direction, as the epoll instances on Linux, cannot stand in for it: the
// netpoller registers every file for reading and writing, and a kqueue
// cannot be registered for writing (EINVAL), so os.File takes it as not
// pollable. The master in the netpoller therefore also signals room each
// time the program reads its input, which wakes a thread waiting in the
// netpoller if there is one.

// writeWaitsWritable is true: a write waits for the master to be writable.
const writeWaitsWritable = true

// waitFiles returns the duplicate of the master, as in and out.
func waitFiles(fd int) (in, out *os.File, err error) {
	d, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, nil, os.NewSyscallError("fcntl", err)
	}
	f, err := pollable(d, masterName)
	if err != nil {
		return nil, nil, err
	}
	return f, f, nil
}

// waitWrite waits until the master has room.
func waitWrite(out syscall.RawConn, f func(uintptr) bool) error { return out.Write(f) }

// arm and disarm only keep track: the master is in the netpoller for room
// all along, and room that came before is signaled to a write that waits
// after it.
func (t *terminal) arm(int) (again bool, err error) {
	t.armed = true
	return false, nil
}

func (t *terminal) disarm(int) { t.armed = false }
