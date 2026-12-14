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
//
// The master is watched for input only while reads may wait for it: a
// program that writes while nobody reads would otherwise wake the netpoller
// for every write, a line at a time under seq. A Read that ends at its
// deadline, a deadline already past set while no Read is in progress (the
// reader pauses), and on macOS a Read that finds input there without
// waiting (unwatchWhenFound: the reader is busy until its next Read) leave
// it unwatched (unwatchRead); the next Read that finds nothing to read
// watches it again (watchRead). A Read of an unwatched master that finds
// input reads it straight away, and one that waits for each input (a key's
// echo) keeps it watched.
type waiter struct {
	// in is what a read waits on and out what a write waits on; they may be
	// the same file, and may be made only when needed (waitFiles).
	in, out         *os.File
	inConn, outConn syscall.RawConn
	rdl, wdl        deadline // of in and out

	// rdl's watching is whether the master is watched for input. It changes
	// under rmu, with fmu held for the files it opens and closes.
	fmu     sync.Mutex
	fclosed bool // Close has begun: no more files are opened

	// A Read hands its buffer to tryRead through these, under rmu, so that
	// it does not allocate a closure each time.
	rmu     sync.Mutex
	rbuf    []byte
	rn      int
	rerr    error
	rwait   bool // the Read has set rdl's waiting
	tryRead func(uintptr) bool

	wmu      sync.Mutex
	wbuf     []byte
	wn       int
	werr     error
	wwait    bool // the Write has set wdl's waiting
	armed    bool // out waits for room (arm)
	tryWrite func(uintptr) bool
}

// openWaiter closes fd if it fails.
func (t *terminal) openWaiter() error {
	if err := t.openWaitFiles(); err != nil {
		unix.Close(t.fd)
		return err
	}
	t.rdl.flags.Or(watching)
	t.rdl.reader = t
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
	t.fmu.Lock()
	t.fclosed = true
	in, out := t.in, t.out
	t.fmu.Unlock()
	var err error
	if in != nil {
		err = in.Close()
	}
	if out != nil && out != in {
		err = errors.Join(err, out.Close())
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
	if !t.rdl.watchingNow() {
		if t.rdl.state.Load() == 0 {
			// Without a deadline there is nothing to check first: what
			// is there is read without watching the master.
			n, err, wait := t.readNow(p)
			if !wait {
				t.rmu.Unlock()
				return n, err
			}
		}
		if err := t.watchRead(); err != nil {
			t.rmu.Unlock()
			return 0, &os.PathError{Op: "read", Path: masterName, Err: err}
		}
	}
	t.rdl.apply()
	t.rbuf = p
	err := t.inConn.Read(t.tryRead)
	waited := t.rwait
	if t.rwait {
		t.rwait = false
		t.rdl.flags.And(^waiting)
	}
	n, rerr := t.rn, t.rerr
	t.rbuf, t.rerr = nil, nil
	if err != nil && errors.Is(err, os.ErrDeadlineExceeded) || unwatchWhenFound && err == nil && rerr == nil && !waited {
		t.unwatchRead()
	}
	t.rmu.Unlock()
	if err != nil {
		return 0, waitError("read", err)
	}
	return n, rerr
}

// readNow reads what is there, and reports wait if there is nothing.
func (t *terminal) readNow(p []byte) (n int, err error, wait bool) {
	t.mu.RLock()
	if t.closed {
		t.mu.RUnlock()
		return 0, &os.PathError{Op: "read", Path: masterName, Err: os.ErrClosed}, false
	}
	n, err = sysRead(t.fd, p)
	for err == unix.EINTR {
		n, err = sysRead(t.fd, p)
	}
	t.mu.RUnlock()
	switch {
	case err == unix.EAGAIN:
		return 0, nil, true
	case err != nil:
		return 0, readError(&os.PathError{Op: "read", Path: masterName, Err: err}), false
	case n == 0:
		return 0, io.EOF, false
	}
	return n, nil, false
}

// watchRead watches the master for input, under rmu.
func (t *terminal) watchRead() error {
	t.fmu.Lock()
	defer t.fmu.Unlock()
	if t.fclosed {
		return os.ErrClosed
	}
	if err := t.watchInput(); err != nil {
		return err
	}
	t.rdl.flags.Or(watching)
	return nil
}

// unwatchRead stops watching the master for input, under rmu.
func (t *terminal) unwatchRead() {
	t.fmu.Lock()
	defer t.fmu.Unlock()
	if t.fclosed || !t.rdl.watchingNow() {
		return
	}
	t.unwatchInput()
	t.rdl.flags.And(^watching)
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
	if err := t.openOut(); err != nil {
		return nn, &os.PathError{Op: "write", Path: masterName, Err: err}
	}
	t.wdl.apply()
	t.wbuf, t.wn = p[nn:], nn
	err := waitWrite(t.outConn, t.tryWrite)
	if t.wwait {
		t.wwait = false
		t.wdl.flags.And(^waiting)
	}
	if t.armed && err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		// The wait ended at a deadline: let go of the master. After Close
		// out is gone and there is nothing to let go of.
		t.outConn.Control(func(ep uintptr) { t.disarm(int(ep)) })
	}
	t.closeOut()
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

func (t *terminal) setReadDeadline(d time.Time) error { return t.rdl.set(d) }

// pausedRead is called when a read deadline of state st (stateOf) is set
// while the master is watched for input and no Read waits. One already past
// stops watching it: the caller is not reading (waiter). A Read about to
// start, or ending, stops it as it ends at the deadline.
func (t *terminal) pausedRead(st uint64) {
	if st <= t.rdl.stateOf(time.Now()) && t.rmu.TryLock() {
		t.unwatchRead()
		t.rmu.Unlock()
	}
}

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
	f     *os.File // nil while there is none to wait in (attach)
	write bool     // f waits for room, and the deadline is its write deadline
	// base is when the terminal started, with its monotonic clock reading:
	// the deadline is kept as the time from base to it.
	base  time.Time
	state atomic.Uint64 // see stateOf, and ended
	given atomic.Uint64 // the state f has; changed under mu
	// flags: waiting, a call waits in f or is about to; and for reads,
	// watching. One word, so that setting a deadline looks at both at once.
	flags atomic.Uint32

	mu sync.Mutex

	// reader is the terminal whose reads this is the deadline of, told of
	// deadlines set while it watches the master for input (watching,
	// pausedRead). Last, so that the words above keep their places.
	reader *terminal
}

// ended is added to the state once Close has begun.
const ended = 1

// The flags of a deadline.
const (
	waiting  uint32 = 1 << iota // a call waits in f, or is about to
	watching                    // the master is watched for input (waiter)
)

func (d *deadline) watchingNow() bool { return d.flags.Load()&watching != 0 }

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
	flags := d.flags.Load()
	if flags == 0 {
		return nil
	}
	if flags&waiting != 0 {
		// A Read that ends at the deadline stops watching the master
		// itself.
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.applyLocked()
	}
	if st != 0 && flags&watching != 0 {
		d.reader.pausedRead(st)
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
	d.flags.Or(waiting)
	d.apply()
}

func (d *deadline) applyLocked() error {
	st := d.state.Load()
	if st&ended != 0 || st == d.given.Load() || d.f == nil {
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

// attach makes f, which has no deadline of this direction, the file to wait
// in, or none.
func (d *deadline) attach(f *os.File) {
	d.mu.Lock()
	d.f = f
	d.given.Store(0)
	d.mu.Unlock()
}

// detach leaves no file to wait in. f is kept open when the other direction
// waits in it too (macOS), and is then left without this direction's
// deadline, so that it has none when it is attached again.
func (d *deadline) detach(kept bool) {
	d.mu.Lock()
	if kept && d.given.Load() != 0 && d.f != nil {
		if d.write {
			d.f.SetWriteDeadline(time.Time{})
		} else {
			d.f.SetReadDeadline(time.Time{})
		}
	}
	d.f = nil
	d.given.Store(0)
	d.mu.Unlock()
}

func (d *deadline) close() {
	d.mu.Lock()
	d.state.Or(ended)
	d.mu.Unlock()
}

// ioSync orders reads after the writes they read, for the race detector, as
// in x/sys/unix.
var ioSync int64
