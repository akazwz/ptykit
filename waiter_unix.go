//go:build darwin || linux

package ptykit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// waiter is how Read and Write wait for the master: in Go's netpoller,
// through files that each system provides (waitFiles), with the system calls
// on the master made directly (sysRead, sysWrite). Waiting this way, rather
// than in a system call of the goroutine's own, lets the thread run whatever
// else is ready meanwhile; see waiter_linux.go for what the alternatives cost.
type waiter struct {
	// in is what a read waits on and out what a write waits on; they may be
	// the same file (waitFiles).
	in, out         *os.File
	inConn, outConn syscall.RawConn
	rdl, wdl        deadline // of in and out

	// A Read hands its buffer to tryRead through these, under rmu, so that
	// it does not allocate a closure each time.
	rmu     sync.Mutex
	rbuf    []byte
	rn      int
	rerr    error
	rwait   bool // the Read has set rdl.waiting
	tryRead func(uintptr) bool

	wmu      sync.Mutex
	wbuf     []byte
	wn       int
	werr     error
	wwait    bool // the Write has set wdl.waiting
	armed    bool // out waits for room (arm)
	tryWrite func(uintptr) bool
}

// openWaiter closes fd if it fails.
func (t *terminal) openWaiter() error {
	in, out, err := waitFiles(t.fd)
	if err != nil {
		unix.Close(t.fd)
		return err
	}
	inConn, err := in.SyscallConn()
	if err == nil {
		t.outConn, err = out.SyscallConn()
	}
	if err != nil {
		in.Close()
		if out != in {
			out.Close()
		}
		unix.Close(t.fd)
		return err
	}
	t.in, t.inConn, t.out = in, inConn, out
	t.rdl.f, t.wdl.f = in, out
	t.wdl.write = writeWaitsWritable
	t.rdl.base = time.Now()
	t.wdl.base = t.rdl.base
	t.tryRead, t.tryWrite = t.readOnce, t.writeSome
	return nil
}

// pollable puts fd, which is non-blocking, in the netpoller as a file named
// name, and closes fd if it cannot.
func pollable(fd int, name string) (*os.File, error) {
	f := os.NewFile(uintptr(fd), name)
	if err := f.SetDeadline(time.Time{}); err != nil {
		f.Close()
		return nil, fmt.Errorf("terminal is not pollable: %w", err)
	}
	return f, nil
}

// closeWaiter ends the reads and writes in progress and closes fd. Closing
// in and out waits for the calls that use fd through them to return.
func (t *terminal) closeWaiter() error {
	t.rdl.close()
	t.wdl.close()
	err := t.in.Close()
	if t.out != t.in {
		err = errors.Join(err, t.out.Close())
	}
	if cerr := unix.Close(t.fd); cerr != nil {
		err = errors.Join(err, &os.PathError{Op: "close", Path: masterName, Err: cerr})
	}
	return err
}

func (t *terminal) read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, t.emptyIO("read")
	}
	t.rmu.Lock()
	t.rdl.apply()
	t.rbuf = p
	err := t.inConn.Read(t.tryRead)
	if t.rwait {
		t.rwait = false
		t.rdl.waiting.Store(false)
	}
	n, rerr := t.rn, t.rerr
	t.rbuf, t.rerr = nil, nil
	t.rmu.Unlock()
	if err != nil {
		return 0, waitError("read", err)
	}
	return n, rerr
}

// readOnce reads into rbuf, and reports false if there is nothing to read.
func (t *terminal) readOnce(uintptr) bool {
	n, err := sysRead(t.fd, t.rbuf)
	for err == unix.EINTR {
		n, err = sysRead(t.fd, t.rbuf)
	}
	switch {
	case err == unix.EAGAIN:
		if !t.rwait {
			t.rwait = true
			t.rdl.wait()
		}
		return false
	case err != nil:
		t.rn, t.rerr = 0, readError(&os.PathError{Op: "read", Path: masterName, Err: err})
	case n == 0:
		t.rn, t.rerr = 0, io.EOF
	default:
		t.rn = n
	}
	return true
}

func (t *terminal) write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, t.emptyIO("write")
	}
	t.wmu.Lock()
	defer t.wmu.Unlock()
	nn := 0
	if t.wdl.state.Load() == 0 {
		// Without a deadline there is nothing to check first: write
		// straight away, and wait only when there is no room.
		n, err, ok := t.writeNow(p)
		if !ok || err != nil || n == len(p) {
			return n, err
		}
		nn = n
	}
	t.wdl.apply()
	t.wbuf, t.wn = p[nn:], nn
	err := waitWrite(t.outConn, t.tryWrite)
	if t.wwait {
		t.wwait = false
		t.wdl.waiting.Store(false)
	}
	if t.armed && err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		// The wait ended at a deadline: let go of the master. After Close
		// out is gone and there is nothing to let go of.
		t.outConn.Control(func(ep uintptr) { t.disarm(int(ep)) })
	}
	n, werr := t.wn, t.werr
	t.wbuf, t.werr = nil, nil
	if err != nil {
		return n, waitError("write", err)
	}
	return n, werr
}

func (t *terminal) writeAvailable(p []byte) (int, error) {
	if !t.wmu.TryLock() {
		// A Write in progress has yet to write the rest of its input.
		t.mu.RLock()
		closed := t.closed
		t.mu.RUnlock()
		if closed {
			return 0, &os.PathError{Op: "write", Path: masterName, Err: os.ErrClosed}
		}
		return 0, nil
	}
	n, err, _ := t.writeNow(p)
	t.wmu.Unlock()
	return n, err
}

// writeNow writes what fits at once. ok is false after Close.
func (t *terminal) writeNow(p []byte) (n int, err error, ok bool) {
	t.mu.RLock()
	if t.closed {
		t.mu.RUnlock()
		return 0, &os.PathError{Op: "write", Path: masterName, Err: os.ErrClosed}, false
	}
	for n < len(p) {
		m, werr := sysWrite(t.fd, p[n:])
		if werr == unix.EINTR {
			continue
		}
		if werr == unix.EAGAIN {
			break
		}
		if werr != nil {
			err = &os.PathError{Op: "write", Path: masterName, Err: werr}
			break
		}
		if m == 0 {
			err = &os.PathError{Op: "write", Path: masterName, Err: io.ErrUnexpectedEOF}
			break
		}
		n += m
	}
	t.mu.RUnlock()
	return n, err, true
}

// writeSome writes wbuf, and reports false if it has to wait for room. ep is
// out.
func (t *terminal) writeSome(ep uintptr) bool {
	for len(t.wbuf) > 0 {
		n, err := sysWrite(t.fd, t.wbuf)
		switch {
		case err == unix.EINTR:
			continue
		case err == unix.EAGAIN:
			if !t.armed {
				again, err := t.arm(int(ep))
				if err != nil {
					t.werr = &os.PathError{Op: "write", Path: masterName, Err: err}
					return true
				}
				if again {
					continue
				}
			}
			if hungUp(t.fd) {
				t.werr = &os.PathError{Op: "write", Path: masterName, Err: unix.EIO}
				break
			}
			if !t.wwait {
				t.wwait = true
				t.wdl.wait()
			}
			return false
		case err != nil:
			t.werr = &os.PathError{Op: "write", Path: masterName, Err: err}
		case n == 0:
			t.werr = &os.PathError{Op: "write", Path: masterName, Err: io.ErrUnexpectedEOF}
		}
		if t.werr != nil {
			break
		}
		t.wn += n
		t.wbuf = t.wbuf[n:]
	}
	if t.armed {
		t.disarm(int(ep))
	}
	return true
}

// hungUp reports whether no process has the terminal open any more. Linux
// then still takes input until the buffer is full, and after that every
// write fails with EAGAIN and wakes the writer that waits for room, so a
// Write that waited would spin until Close.
func hungUp(fd int) bool {
	p := [1]unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
	n, err := unix.Poll(p[:], 0)
	return err == nil && n > 0 && p[0].Revents&unix.POLLHUP != 0
}

// emptyIO is the result of reading or writing nothing: an error after Close,
// as from os.File.
func (t *terminal) emptyIO(op string) error {
	t.mu.RLock()
	closed := t.closed
	t.mu.RUnlock()
	if closed {
		return &os.PathError{Op: op, Path: masterName, Err: os.ErrClosed}
	}
	return nil
}

// waitError is the error of a wait that ended at a deadline or by Close.
func waitError(op string, err error) error {
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		err = os.ErrClosed
	}
	return &os.PathError{Op: op, Path: masterName, Err: err}
}

func (t *terminal) setReadDeadline(d time.Time) error  { return t.rdl.set(d) }
func (t *terminal) setWriteDeadline(d time.Time) error { return t.wdl.set(d) }

// deadline is the deadline of in or out. It reaches the netpoller only when a
// call is about to wait there or waits there: a deadline set and cleared
// while nothing waits, as the shim's pause and resume of a reader busy with
// a chunk, makes no call into the runtime at all, which takes about 70 ns
// and three readings of the clock for each change. Setting it is one
// compare-and-swap of state.
//
// A call waiting sets waiting and then looks at state, and set changes state
// and then looks at waiting, so that at least one of them sees the other and
// the netpoller gets the deadline before the call waits.
type deadline struct {
	f     *os.File
	write bool // f waits for room, and the deadline is its write deadline
	// base is when the terminal started, with its monotonic clock reading:
	// the deadline is kept as the time from base to it.
	base    time.Time
	state   atomic.Uint64 // see stateOf, and ended
	given   atomic.Uint64 // the state f has; changed under mu
	waiting atomic.Bool   // a call waits in f, or is about to

	mu sync.Mutex
}

// ended is added to the state once Close has begun.
const ended = 1

// stateOf returns the state of a deadline of at: 0 for none, or 2 more than
// twice the nanoseconds from base to at, at least 0.
func (d *deadline) stateOf(at time.Time) uint64 {
	if at.IsZero() {
		return 0
	}
	var since time.Duration
	if at.Round(0) == at {
		// at has no monotonic clock reading, so it is a time on the
		// wall clock, which may have been set since base: measure it
		// from now, as os.File does.
		since = time.Until(at) + time.Since(d.base)
	} else {
		since = at.Sub(d.base) // the monotonic readings alone
	}
	return uint64(min(max(since, 0), 1<<61))<<1 + 2
}

func (d *deadline) set(at time.Time) error {
	st := d.stateOf(at)
	for {
		old := d.state.Load()
		if old&ended != 0 {
			return os.ErrClosed
		}
		if d.state.CompareAndSwap(old, st) {
			break
		}
	}
	if d.waiting.Load() {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.applyLocked()
	}
	return nil
}

// apply gives f the deadline last set, before a call that may wait. A
// deadline already past then fails the call, as it would with f's own.
func (d *deadline) apply() {
	if d.state.Load() != d.given.Load() {
		d.mu.Lock()
		d.applyLocked()
		d.mu.Unlock()
	}
}

// wait is called by a call about to wait in f.
func (d *deadline) wait() {
	d.waiting.Store(true)
	d.apply()
}

func (d *deadline) applyLocked() error {
	st := d.state.Load()
	if st&ended != 0 || st == d.given.Load() {
		return nil
	}
	d.given.Store(st)
	var at time.Time
	if st != 0 {
		at = d.base.Add(time.Duration(st>>1 - 1))
	}
	if d.write {
		return d.f.SetWriteDeadline(at)
	}
	return d.f.SetReadDeadline(at)
}

func (d *deadline) close() {
	d.mu.Lock()
	d.state.Or(ended)
	d.mu.Unlock()
}

// ioSync orders reads after the writes they read, for the race detector, as
// in x/sys/unix.
var ioSync int64
