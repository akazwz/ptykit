//go:build amd64 || arm64

package ptykit

import (
	"errors"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// held is a Process on Windows: the pseudo console, which only it resizes
// and closes, the job its program is in, and its own ends of the console's
// two pipes, which it never reads or writes and puts in no completion port:
// nothing the program writes wakes this process. A Master is made of
// duplicates of the two ends (ControlPipes, NewMasterPipes), in another
// process. What the program writes while no Master reads waits in the output
// pipe; once that is full the console host waits to write, and the program
// for it. A program that exits while none reads keeps its last output: the
// host exits once it has written it, and the pipe ends (EOF) after it.
// Close, which kills the program, throws that output away instead: it
// disconnects the pipes.
type held struct {
	con *console

	mu     sync.RWMutex // held for reading while the pipes or the console are used
	closed bool

	done    chan struct{}
	status  ExitStatus
	waitErr error

	closeOnce sync.Once
	closeErr  error
}

func startHeld(c Command) (*held, error) {
	con, err := openConsole(c)
	if err != nil {
		return nil, err
	}
	h := &held{con: con, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		h.status, h.waitErr = waitProcess(con.process)
	}()
	return h, nil
}

func (h *held) pid() int { return int(h.con.id) }

func (h *held) resize(s Size) error {
	if err := s.validate(); err != nil {
		return err
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return os.ErrClosed
	}
	return hresult(h.con.api.resize.Call(uintptr(h.con.hpc), packCoord(s)))
}

// control: Windows has no one master to pass (ControlPipes).
func (*held) control(func(uintptr)) error { return errors.ErrUnsupported }

func (h *held) pipes(f func(out, in uintptr)) error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return os.ErrClosed
	}
	f(uintptr(h.con.out), uintptr(h.con.in))
	return nil
}

func (h *held) close() error {
	h.closeOnce.Do(func() {
		con := h.con
		closePipes := func() error {
			h.mu.Lock()
			h.closed = true
			out, in := con.out, con.in
			con.out, con.in = 0, 0
			h.mu.Unlock()
			// A Master elsewhere keeps the pipes open, so closing ours
			// does not end them: the console host would wait to write
			// for as long as that Master does not read. Disconnecting
			// throws away what nobody has read and fails the host's
			// reads and writes at once.
			windows.DisconnectNamedPipe(out)
			windows.DisconnectNamedPipe(in)
			return errors.Join(windows.CloseHandle(out), windows.CloseHandle(in))
		}
		closeConsole := func() {
			if con.hpc != 0 {
				con.api.close.Call(uintptr(con.hpc))
				con.hpc = 0
			}
		}
		remain, err := endJob(con.job, closePipes, closeConsole)
		h.closeErr = err
		if remain {
			go func() {
				<-h.done
				con.release()
			}()
			return
		}
		<-h.done
		con.release()
	})
	return h.closeErr
}

// ControlPipes calls f with the Process's ends of its terminal's output and
// input pipes, which stay open while f runs: to put duplicates of them into
// another process (DuplicateHandle), which reads and writes the terminal
// with them (NewMasterPipes). It returns os.ErrClosed after Close.
func (p *Process) ControlPipes(f func(out, in uintptr)) error { return p.impl.pipes(f) }

// NewMasterPipes reads and writes the terminal whose output and input pipes
// are out and in: duplicates of a Process's (ControlPipes), which this
// process owns from then on. A pipe's completion port is its file object's,
// one for all its handles: the duplicates are first taken out of the port of
// whoever read them before (a Master before this one, maybe in a process
// that has exited), which fails while one of its reads or writes is still
// in progress. Both are closed if NewMasterPipes fails.
func NewMasterPipes(out, in uintptr) (*Master, error) {
	t, err := newMasterOf(windows.Handle(out), windows.Handle(in))
	if err != nil {
		return nil, err
	}
	return &Master{impl: t}, nil
}

func newMasterOf(out, in windows.Handle) (*terminal, error) {
	// A pipe in no port fails to be taken out of one, and one whose reads are
	// still in progress in another fails too: then it cannot be put into Go's.
	outErr, inErr := unbind(out), unbind(in)
	fo, err := pollable(out, "conpty")
	if err != nil {
		windows.CloseHandle(in)
		return nil, errors.Join(err, outErr)
	}
	fi, err := pollable(in, "conpty")
	if err != nil {
		fo.Close()
		return nil, errors.Join(err, inErr)
	}
	return &terminal{out: fo, in: fi}, nil
}

// unbind takes the pipe h's file object out of the completion port it is
// in. It fails for one in none.
func unbind(h windows.Handle) error {
	var info struct { // FILE_COMPLETION_INFORMATION: none
		port windows.Handle
		key  uintptr
	}
	var iosb windows.IO_STATUS_BLOCK
	return windows.NtSetInformationFile(h, &iosb, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)),
		windows.FileReplaceCompletionInformation)
}

// NewMaster: on Windows a Master is two pipes (NewMasterPipes).
func newMaster(uintptr) (*terminal, error) { return nil, errors.ErrUnsupported }

func (*terminal) size() (Size, error) { return Size{}, errors.ErrUnsupported }

func (*terminal) echoes() (bool, error) { return false, errors.ErrUnsupported }
