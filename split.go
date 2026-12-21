package ptykit

import (
	"io"
	"time"
)

// A terminal can be held by one process and read and written by another: the
// one that starts the program (StartProcess) is its parent, waits for it and
// ends it, and keeps the master open without ever reading it; another process
// given a duplicate of the master (on macOS and Linux a descriptor passed over
// a Unix socket, on Windows the console's two pipes put into it with
// DuplicateHandle: ControlPipes, NewMasterPipes) reads and writes it as a
// Master. The program's terminal then
// outlives the reader: a new reader takes the master up where the last one
// left it, and output written meanwhile waits in the terminal.

// Process is a program started in a new terminal, from its parent's side. It
// neither reads nor writes the terminal, and its master is in no netpoller:
// output the program writes wakes nothing in this process. All methods may
// be called concurrently.
type Process struct {
	impl *held
}

// StartProcess starts a program in a new terminal, to be read and written
// elsewhere (Master). The caller must call Close, even after the program
// exits.
func StartProcess(cmd Command) (*Process, error) {
	p, err := cmd.prepare()
	if err != nil {
		return nil, err
	}
	h, err := startHeld(p)
	if err != nil {
		return nil, err
	}
	return &Process{impl: h}, nil
}

// Pid returns the process ID of the program.
func (p *Process) Pid() int { return p.impl.pid() }

// Done returns a channel that is closed when the program exits.
func (p *Process) Done() <-chan struct{} { return p.impl.done }

// Wait waits for the program to exit and returns how it ended. It may be
// called more than once.
func (p *Process) Wait() (ExitStatus, error) {
	<-p.impl.done
	return p.impl.status, p.impl.waitErr
}

// Resize changes the size and notifies the program.
func (p *Process) Resize(s Size) error { return p.impl.resize(s) }

// Control calls f with the master's descriptor, which stays open while f
// runs: to pass a duplicate of it to another process. It returns
// os.ErrClosed after Close; on Windows errors.ErrUnsupported (ControlPipes).
func (p *Process) Control(f func(master uintptr)) error { return p.impl.control(f) }

// Close kills the process tree and closes the terminal. Output that no
// Master has read is discarded, also while a Master elsewhere holds the
// terminal: that Master then reads io.EOF. Calls after the first return the
// same result.
func (p *Process) Close() error { return p.impl.close() }

// Master reads and writes a terminal held by a Process, possibly in another
// process. Closing it closes only this side of it: the terminal and its
// program go on.
type Master struct {
	impl *terminal
}

var _ io.ReadWriteCloser = (*Master)(nil)

// NewMaster reads and writes the terminal whose master is fd, a descriptor
// this process owns from then on (on macOS and Linux; on Windows
// NewMasterPipes). It is made
// non-blocking, which every descriptor of the master then is. fd is closed
// if NewMaster fails.
func NewMaster(fd uintptr) (*Master, error) {
	t, err := newMaster(fd)
	if err != nil {
		return nil, err
	}
	return &Master{impl: t}, nil
}

// Read is Terminal.Read.
func (m *Master) Read(p []byte) (int, error) { return m.impl.read(p) }

// ReadAvailable is Terminal.ReadAvailable.
func (m *Master) ReadAvailable(p []byte) (int, error) { return m.impl.readAvailable(p) }

// Write is Terminal.Write.
func (m *Master) Write(p []byte) (int, error) { return m.impl.write(p) }

// WriteAvailable is Terminal.WriteAvailable.
func (m *Master) WriteAvailable(p []byte) (int, error) { return m.impl.writeAvailable(p) }

// SetReadDeadline is Terminal.SetReadDeadline.
func (m *Master) SetReadDeadline(d time.Time) error {
	return deadlineErr(m.impl.setReadDeadline(d))
}

// SetWriteDeadline is Terminal.SetWriteDeadline.
func (m *Master) SetWriteDeadline(d time.Time) error {
	return deadlineErr(m.impl.setWriteDeadline(d))
}

// Resize changes the size and notifies the program, on macOS and Linux;
// on Windows only the Process can (errors.ErrUnsupported).
func (m *Master) Resize(s Size) error { return m.impl.resize(s) }

// Size is the terminal's size, on macOS and Linux.
func (m *Master) Size() (Size, error) { return m.impl.size() }

// Echoes reports whether the terminal echoes what is written to it, as a
// program in cooked mode has it (ECHO); on macOS and Linux.
func (m *Master) Echoes() (bool, error) { return m.impl.echoes() }

// Close closes this side of the terminal: Read and Write in progress end
// with os.ErrClosed. The terminal and its program go on while the Process
// holds it.
func (m *Master) Close() error { return m.impl.close() }
