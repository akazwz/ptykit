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
// pollable. Nor can a file in the netpoller leave it but by closing it. So
// the duplicate is there only while it is waited in: while the master is
// watched for input (waiter), or while a Write waits for room. Both use the
// same one: the netpoller registers it for input and room alike, and a
// second duplicate would wake it twice for each, the program reading its
// input while a paste waits for room (a paste into a program that reads it
// all took 16% more CPU in the kernel).

// writeWaitsWritable is true: a write waits for the master to be writable.
const writeWaitsWritable = true

// unwatchWhenFound is true: a Read that finds input without waiting stops
// watching the master, so that the program's writes until the next Read wake
// nothing. Waking a thread in kevent for each costs more here than the
// duplicate made and closed when the reader catches up: ReadLines 2-4%
// faster, and a host relay, which reads on while it sends what it read,
// takes in `cat` a third faster with a third less CPU.
const unwatchWhenFound = true

// openWaitFiles watches the master for input.
func (t *terminal) openWaitFiles() error { return t.watchInput() }

// watchInput makes in the duplicate of the master in the netpoller, under
// fmu: out, if a Write waits in it.
func (t *terminal) watchInput() error {
	if t.out != nil {
		t.in, t.inConn = t.out, t.outConn
	} else {
		f, c, err := t.dupFile()
		if err != nil {
			return err
		}
		t.in, t.inConn = f, c
	}
	t.rdl.attach(t.in)
	return nil
}

// unwatchInput lets go of in, under fmu and rmu, and takes it out of the
// netpoller unless a Write waits in it.
func (t *terminal) unwatchInput() {
	kept := t.in == t.out
	t.rdl.detach(kept)
	if !kept {
		t.in.Close()
	}
	t.in, t.inConn = nil, nil
}

// openOut makes out the duplicate of the master in the netpoller, for a
// Write to wait in, under wmu: in, if the master is watched for input.
func (t *terminal) openOut() error {
	t.fmu.Lock()
	defer t.fmu.Unlock()
	if t.fclosed {
		return os.ErrClosed
	}
	if t.in != nil {
		t.out, t.outConn = t.in, t.inConn
	} else {
		f, c, err := t.dupFile()
		if err != nil {
			return err
		}
		t.out, t.outConn = f, c
	}
	t.wdl.attach(t.out)
	return nil
}

// closeOut lets go of out, under wmu, and takes it out of the netpoller
// unless the master is watched for input through it.
func (t *terminal) closeOut() {
	t.fmu.Lock()
	defer t.fmu.Unlock()
	f := t.out
	kept := f == t.in
	t.wdl.detach(kept)
	t.out, t.outConn = nil, nil
	if f != nil && !kept && !t.fclosed {
		f.Close()
	}
}

// dupFile returns a duplicate of the master in the netpoller.
func (t *terminal) dupFile() (*os.File, syscall.RawConn, error) {
	d, err := unix.FcntlInt(uintptr(t.fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, nil, os.NewSyscallError("fcntl", err)
	}
	f, err := pollable(d, masterName)
	if err != nil {
		return nil, nil, err
	}
	c, err := f.SyscallConn()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, c, nil
}

// waitWrite waits until the master has room.
func waitWrite(out syscall.RawConn, f func(uintptr) bool) error { return out.Write(f) }

// arm and disarm only keep track: out is in the netpoller for room all the
// while a Write waits, and room that came before is signaled to it.
func (t *terminal) arm(int) (again bool, err error) {
	t.armed = true
	return false, nil
}

func (t *terminal) disarm(int) { t.armed = false }
