package ptykit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openMaster opens a new terminal and returns its master and the slave's path.
func openMaster() (int, string, error) {
	fd, err := openRetry("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC)
	if err != nil {
		return -1, "", err
	}
	var name [128]byte // the size TIOCPTYGNAME encodes
	for _, req := range []struct {
		n   uintptr
		arg unsafe.Pointer
	}{
		{unix.TIOCPTYGRANT, nil},
		{unix.TIOCPTYUNLK, nil},
		{unix.TIOCPTYGNAME, unsafe.Pointer(&name[0])},
	} {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req.n, uintptr(req.arg)); e != 0 {
			unix.Close(fd)
			return -1, "", e
		}
	}
	i := bytes.IndexByte(name[:], 0)
	if i <= 0 {
		unix.Close(fd)
		return -1, "", errors.New("terminal has no name")
	}
	return fd, string(name[:i]), nil
}

// retryOpen reports whether an open failed with EREDRIVEOPEN. The kernel uses
// it internally to restart an open, but it can reach programs that open
// /dev/ptmx concurrently.
func retryOpen(err error) bool {
	e, ok := err.(syscall.Errno)
	return ok && int32(e) == -6
}

// siginfo is the start of siginfo_t.
type siginfo struct {
	signo, errno, code, pid, uid, status int32
	_                                    [128]byte
}

func waitNoReap(pid int) (code, status int32, err error) {
	const (
		pPID    = 1
		wExited = 0x4
		wNoWait = 0x20
	)
	var si siginfo
	for {
		_, _, e := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(pid),
			uintptr(unsafe.Pointer(&si)), wExited|wNoWait, 0, 0)
		if e == 0 {
			return si.code, si.status, nil
		}
		if e != syscall.EINTR {
			return 0, 0, e
		}
	}
}

// killSession kills the live processes of a session and returns how many it
// found. Session membership is read per process because macOS has no way to
// list a session.
func killSession(sid int) (int, error) {
	const zombie = 5 // SZOMB
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return 0, err
	}
	found := 0
	var errs []error
	for i := range procs {
		pid := int(procs[i].Proc.P_pid)
		if pid <= 1 || procs[i].Proc.P_stat == zombie {
			continue
		}
		if s, err := unix.Getsid(pid); err != nil || s != sid {
			continue
		}
		found++
		if err := unix.Kill(pid, unix.SIGKILL); err != nil && err != unix.ESRCH {
			errs = append(errs, err)
		}
	}
	return found, errors.Join(errs...)
}

type cgroup struct{}

func openCgroup(path string) (*cgroup, error) {
	if path != "" {
		return nil, errors.ErrUnsupported
	}
	return nil, nil
}

func (*cgroup) apply(*syscall.SysProcAttr) {}
func (*cgroup) kill() (int, error)         { return 0, nil }
func (*cgroup) close()                     {}

// waiter is the master as an os.File in Go's netpoller, which Read and Write
// wait in. It owns fd: closing it closes fd.
type waiter struct {
	master *os.File
}

// openWaiter closes fd if it fails.
func (t *terminal) openWaiter() error {
	t.master = os.NewFile(uintptr(t.fd), masterName)
	if err := t.master.SetDeadline(time.Time{}); err != nil {
		t.master.Close()
		return fmt.Errorf("terminal is not pollable: %w", err)
	}
	return nil
}

// closeWaiter ends the reads and writes in progress and closes fd.
func (t *terminal) closeWaiter() error { return t.master.Close() }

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
