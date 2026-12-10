//go:build darwin || linux

package ptykit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// closeTimeout bounds how long close waits for killed processes to disappear.
const closeTimeout = 5 * time.Second

type terminal struct {
	master *os.File
	proc   *os.Process
	cgroup *cgroup // nil unless Command.Cgroup was set

	// fd is the master's descriptor, for the calls that do not go through
	// the poller. mu is held for reading while fd is in use, and for writing
	// to set closed, after which fd is no longer used. This keeps a call from
	// reaching a descriptor that close has freed and something else reused.
	// SyscallConn's Control does the same through more calls and closures
	// around the system call, which cost more right after it: on Linux
	// Resize took 469 ns that way and takes 410 ns this way.
	fd     int
	mu     sync.RWMutex
	closed bool

	done    chan struct{} // closed once status and waitErr are set
	status  ExitStatus
	waitErr error

	closeOnce sync.Once
	closeErr  error
}

func start(c Command) (*terminal, error) {
	if err := unix.Access(c.Path, unix.X_OK); err != nil {
		return nil, &StartError{Stage: StageExecutable, Path: c.Path, Err: err}
	}
	cg, err := openCgroup(c.Cgroup)
	if err != nil {
		return nil, &StartError{Stage: StageConfig, Path: c.Cgroup, Err: err}
	}
	t, err := startIn(c, cg)
	if err != nil {
		cg.close()
		return nil, err
	}
	return t, nil
}

func startIn(c Command, cg *cgroup) (*terminal, error) {
	fd, name, err := openMaster()
	if err != nil {
		return nil, &StartError{Stage: StageTerminal, Err: err}
	}
	// Non-blocking mode makes os.File use the poller, which is what lets Close
	// and deadlines interrupt reads and writes.
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, &StartError{Stage: StageTerminal, Err: err}
	}
	master := os.NewFile(uintptr(fd), "/dev/ptmx")
	fail := func(stage StartStage, path string, err error) (*terminal, error) {
		master.Close()
		return nil, &StartError{Stage: stage, Path: path, Err: err}
	}
	if err := master.SetDeadline(time.Time{}); err != nil {
		return fail(StageTerminal, "", fmt.Errorf("terminal is not pollable: %w", err))
	}

	sfd, err := openRetry(name, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC)
	if err != nil {
		return fail(StageTerminal, name, err)
	}
	slave := os.NewFile(uintptr(sfd), name)
	defer slave.Close()
	if err := setWinsize(sfd, c.Size); err != nil {
		return fail(StageTerminal, name, err)
	}

	attr := &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	cg.apply(attr)
	proc, err := os.StartProcess(c.Path, c.Args, &os.ProcAttr{
		Dir:   c.Dir,
		Env:   dedupEnv(c.Env, false),
		Files: []*os.File{slave, slave, slave},
		Sys:   attr,
	})
	if err != nil {
		return fail(StageProcess, c.Path, cause(err))
	}

	t := &terminal{master: master, fd: fd, proc: proc, cgroup: cg, done: make(chan struct{})}
	go t.watch()
	return t, nil
}

// openRetry opens a file, retrying errors that only mean to try again.
func openRetry(name string, flags int) (int, error) {
	for retries := 0; ; {
		fd, err := unix.Open(name, flags, 0)
		if err == unix.EINTR {
			continue
		}
		if retries < 1000 && retryOpen(err) {
			retries++
			runtime.Gosched()
			continue
		}
		return fd, err
	}
}

// watch records how the program ended but leaves it as a zombie. That keeps its
// process ID, which is also the session ID, from being reused before close has
// used it to find the session's processes.
func (t *terminal) watch() {
	defer close(t.done)
	code, status, err := waitNoReap(t.proc.Pid)
	if err != nil {
		t.waitErr = fmt.Errorf("ptykit: wait: %w", err)
		return
	}
	const cldExited = 1
	if code == cldExited {
		t.status = ExitStatus{Code: int(status) & 0xff}
	} else {
		t.status = ExitStatus{Code: -1, Signal: syscall.Signal(status)}
	}
}

func (t *terminal) pid() int { return t.proc.Pid }

// read waits in Go's netpoller, which registers every descriptor for both
// input and output. A program reading its input makes the kernel signal the
// master writable, so on Linux a read waiting for an echo wakes once for that
// and once for the echo: in BenchmarkEcho, against a wait registered for
// input alone, 2 wakes instead of 1, about 2.8 µs more CPU and 0.9 µs more
// per round trip. Waiting outside the netpoller would mean a thread per read
// and deadlines and Close done again by hand; the netpoller is kept.
func (t *terminal) read(p []byte) (int, error) {
	n, err := t.master.Read(p)
	if err != nil {
		err = readError(err)
	}
	return n, err
}

func (t *terminal) write(p []byte) (int, error) { return t.master.Write(p) }

func (t *terminal) setReadDeadline(d time.Time) error  { return t.master.SetReadDeadline(d) }
func (t *terminal) setWriteDeadline(d time.Time) error { return t.master.SetWriteDeadline(d) }

func (t *terminal) readAvailable(p []byte) (int, error) {
	t.mu.RLock()
	if t.closed {
		t.mu.RUnlock()
		return 0, os.ErrClosed
	}
	if len(p) == 0 {
		t.mu.RUnlock()
		return 0, nil
	}
	n, err := unix.Read(t.fd, p)
	for err == unix.EINTR {
		n, err = unix.Read(t.fd, p)
	}
	t.mu.RUnlock()
	switch {
	case err == unix.EAGAIN:
		return 0, nil
	case err != nil:
		return 0, readError(&os.PathError{Op: "read", Path: t.master.Name(), Err: err})
	case n == 0:
		return 0, io.EOF
	}
	return n, nil
}

// readError maps EIO to io.EOF. Linux reports EIO when no process has the
// terminal open.
func readError(err error) error {
	if errors.Is(err, unix.EIO) {
		return io.EOF
	}
	return err
}

func (t *terminal) resize(s Size) error {
	t.mu.RLock()
	if t.closed {
		t.mu.RUnlock()
		return os.ErrClosed
	}
	err := setWinsize(t.fd, s)
	t.mu.RUnlock()
	return err
}

func setWinsize(fd int, s Size) error {
	return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{
		Row: s.Rows, Col: s.Cols, Xpixel: s.XPixel, Ypixel: s.YPixel,
	})
}

func (t *terminal) close() error {
	t.closeOnce.Do(func() { t.closeErr = t.doClose() })
	return t.closeErr
}

func (t *terminal) doClose() error {
	// Kill before closing the terminal, so that programs get no chance to
	// react to the hangup. Closing then frees processes that macOS holds in
	// exit until their output is read.
	sid := t.proc.Pid
	remaining, killErr := t.killAll(sid)
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	closeErr := t.master.Close()

	deadline := time.Now().Add(closeTimeout)
	for pause := time.Millisecond; ; pause = min(pause*2, 50*time.Millisecond) {
		if remaining == 0 && killErr == nil && t.exited() {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(pause)
		remaining, killErr = t.killAll(sid)
	}
	if !t.exited() {
		// Wait for watch to record the status before reaping the zombie.
		go func() {
			<-t.done
			t.proc.Wait()
		}()
		t.cgroup.close()
		return errors.Join(ErrProcessesRemain, killErr, closeErr)
	}
	_, reapErr := t.proc.Wait()
	t.cgroup.close()
	if remaining > 0 || killErr != nil {
		return errors.Join(ErrProcessesRemain, killErr, closeErr, reapErr)
	}
	return errors.Join(closeErr, reapErr)
}

func (t *terminal) exited() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// killAll kills every live process of the session and cgroup, and returns how
// many it found. Callers repeat it until there are none, since a process can
// fork while the list is being made.
func (t *terminal) killAll(sid int) (int, error) {
	n, err := killSession(sid)
	m, cerr := t.cgroup.kill()
	return n + m, errors.Join(err, cerr)
}
