//go:build darwin || linux

package ptykit

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// held is a Process: the program and the master's descriptor, in no
// netpoller, and a descriptor of the slave until the program exits.
//
// The slave is kept so that the program's exit is not the terminal's last
// close. On macOS that close waits some 0.6 s for the output to be read and
// then throws it away: a program that exits while no Master reads (a host
// handing the terminal over to a new process) would lose its last output. With the slave kept, its exit
// waits for the output to be read, as a write to a full terminal does; once
// it has exited the slave is closed, so that a Master reads to the end.
type held struct {
	*process

	fd     int
	slave  int          // -1 once closed
	mu     sync.RWMutex // as terminal's: held for reading while fd is used
	closed bool

	closeOnce sync.Once
	closeErr  error
}

func startHeld(c Command) (*held, error) {
	p, fd, slave, err := startProcess(c, true)
	if err != nil {
		return nil, err
	}
	h := &held{process: p, fd: fd, slave: slave}
	go func() {
		<-p.done
		h.closeSlave()
	}()
	return h, nil
}

func (h *held) closeSlave() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.slave >= 0 {
		unix.Close(h.slave)
		h.slave = -1
	}
}

func (h *held) resize(s Size) error {
	if err := s.validate(); err != nil {
		return err
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return os.ErrClosed
	}
	if e := setWinsize(h.fd, winsize(s)); e != 0 {
		return e
	}
	return nil
}

func (h *held) control(f func(uintptr)) error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return os.ErrClosed
	}
	f(uintptr(h.fd))
	return nil
}

func (h *held) close() error {
	h.closeOnce.Do(func() {
		h.closeErr = h.end(func() error {
			h.closeSlave()
			h.mu.Lock()
			h.closed = true
			h.mu.Unlock()
			if err := unix.Close(h.fd); err != nil {
				return &os.PathError{Op: "close", Path: masterName, Err: err}
			}
			return nil
		})
	})
	return h.closeErr
}

func newMaster(fd uintptr) (*terminal, error) {
	return newMasterOf(int(fd))
}

func (t *terminal) echoes() (bool, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.closed {
		return false, os.ErrClosed
	}
	tio, err := unix.IoctlGetTermios(t.fd, getTermios)
	if err != nil {
		return false, err
	}
	return tio.Lflag&unix.ECHO != 0, nil
}

func (t *terminal) size() (Size, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.closed {
		return Size{}, os.ErrClosed
	}
	ws, err := unix.IoctlGetWinsize(t.fd, unix.TIOCGWINSZ)
	if err != nil {
		return Size{}, err
	}
	return Size{Cols: ws.Col, Rows: ws.Row, XPixel: ws.Xpixel, YPixel: ws.Ypixel}, nil
}
