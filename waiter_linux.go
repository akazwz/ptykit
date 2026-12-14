package ptykit

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// On Linux each direction has an epoll instance that holds the master for
// that direction alone, and the instance, not the master, is in Go's
// netpoller. An epoll instance only ever signals that it is readable, so
// deadlines and Close work on it as on any file, and the netpoller is woken
// only for what someone may wait for.
//
// The master itself in the netpoller would be registered for input and
// output at once. A program reading its input makes the kernel signal the
// master writable, so a read waiting for an echo would wake the netpoller
// once for that and once for the echo.
//
// Blocking in epoll_wait in a system call instead, as Rust's pty does, makes
// a key and its echo faster when one goroutine does both (13.9 µs and 5.0 µs
// of CPU, against 14.4 µs and 6.1 µs). But a goroutine in a system call keeps
// its P until sysmon takes it back, and a thread that waits on its own cannot
// run the goroutines its output wakes: with a goroutine on each side, as in
// latch's shim (BenchmarkEchoGoroutines), the round trip took 28.9 µs instead
// of 23.8 µs, and 147 µs instead of 22 µs with GOMAXPROCS=1. Handing the P on
// first (the runtime's entersyscallblock) is slower still: the runtime then
// wakes a thread to poll the network and, on the way back, sysmon, each time
// (docs/performance.md).

// writeWaitsWritable is false: out signals room by becoming readable.
const writeWaitsWritable = false

// unwatchWhenFound is false: a Read that finds input without waiting leaves
// the master watched. The two epoll_ctl for each time the reader falls
// behind and catches up cost more here than the wakeups they save:
// ReadLinesWork took 2.4% longer, with 2.3% more CPU.
const unwatchWhenFound = false

// openWaitFiles makes the epoll instances, in holding the master for input
// and out holding it for nothing until a write arms it: otherwise every
// input the program reads would signal it.
func (t *terminal) openWaitFiles() error {
	in, err := newEpoll(t.fd, unix.EPOLLIN)
	if err != nil {
		return err
	}
	out, err := newEpoll(t.fd, 0)
	if err != nil {
		in.Close()
		return err
	}
	inConn, err := in.SyscallConn()
	if err == nil {
		t.outConn, err = out.SyscallConn()
	}
	if err != nil {
		in.Close()
		out.Close()
		return err
	}
	t.in, t.inConn, t.out = in, inConn, out
	t.rdl.attach(in)
	t.wdl.attach(out)
	return nil
}

// watchInput has in hold the master for input again, under fmu and rmu.
// Input already there signals it.
func (t *terminal) watchInput() error { return t.holdInput(unix.EPOLLIN) }

// unwatchInput has in hold the master for nothing but hangups, which it
// cannot leave out, under fmu and rmu.
func (t *terminal) unwatchInput() { t.holdInput(0) }

func (t *terminal) holdInput(events uint32) error {
	var err error
	cerr := t.inConn.Control(func(ep uintptr) {
		ev := unix.EpollEvent{Events: events, Fd: int32(t.fd)}
		err = unix.EpollCtl(int(ep), unix.EPOLL_CTL_MOD, t.fd, &ev)
	})
	if cerr != nil {
		return cerr
	}
	if err != nil {
		return os.NewSyscallError("epoll_ctl", err)
	}
	return nil
}

// openOut and closeOut have nothing to do: out is there all along.
func (t *terminal) openOut() error { return nil }
func (t *terminal) closeOut()      {}

// newEpoll returns an epoll instance holding fd for events, in the
// netpoller.
func newEpoll(fd int, events uint32) (*os.File, error) {
	ep, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		return nil, os.NewSyscallError("epoll_create1", err)
	}
	ev := unix.EpollEvent{Events: events, Fd: int32(fd)}
	if err := unix.EpollCtl(ep, unix.EPOLL_CTL_ADD, fd, &ev); err != nil {
		unix.Close(ep)
		return nil, os.NewSyscallError("epoll_ctl", err)
	}
	if err := unix.SetNonblock(ep, true); err != nil {
		unix.Close(ep)
		return nil, err
	}
	return pollable(ep, "epoll")
}

// waitWrite waits until out is readable, that is the master has room.
func waitWrite(out syscall.RawConn, f func(uintptr) bool) error { return out.Read(f) }

// arm makes out signal room in the master, and asks for a write before
// waiting: room that came before would not signal it. ep is out.
func (t *terminal) arm(ep int) (again bool, err error) {
	ev := unix.EpollEvent{Events: unix.EPOLLOUT, Fd: int32(t.fd)}
	if err := unix.EpollCtl(ep, unix.EPOLL_CTL_MOD, t.fd, &ev); err != nil {
		return false, os.NewSyscallError("epoll_ctl", err)
	}
	t.armed = true
	return true, nil
}

// disarm leaves the master in out for nothing but hangups, which it cannot
// leave out.
func (t *terminal) disarm(ep int) {
	ev := unix.EpollEvent{Fd: int32(t.fd)}
	if unix.EpollCtl(ep, unix.EPOLL_CTL_MOD, t.fd, &ev) == nil {
		t.armed = false
	}
}
