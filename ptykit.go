package ptykit

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Size is the size of a terminal.
type Size struct {
	Cols, Rows uint16

	// XPixel and YPixel are the size in pixels, or 0 if unknown. Windows
	// ignores them.
	XPixel, YPixel uint16
}

// DefaultSize is the size used when Command.Size is the zero Size.
var DefaultSize = Size{Cols: 80, Rows: 24}

// maxDim is the largest row or column count ConPTY can represent. It
// applies on every platform so that a size valid on one is valid on all.
const maxDim = 32767

func (s Size) validate() error {
	// 0 wraps around to the largest value, so one comparison checks both
	// bounds.
	if s.Cols-1 >= maxDim || s.Rows-1 >= maxDim {
		return s.invalid()
	}
	return nil
}

// invalid is apart from validate so that validate inlines.
func (s Size) invalid() error {
	return fmt.Errorf("ptykit: invalid size %dx%d", s.Cols, s.Rows)
}

// Command describes a program to start in a new terminal.
type Command struct {
	// Path is the program to run. A relative path is resolved against the
	// current directory, not Dir. PATH is not searched; use exec.LookPath.
	Path string

	// Args are the arguments, including the program name as Args[0]. If empty,
	// Path is the only argument.
	Args []string

	// Dir is the working directory. If empty, the current directory is used.
	Dir string

	// Env is the environment as "key=value" strings. If nil, the environment
	// of the current process is used. The last value of a repeated key wins.
	// On Windows, SystemRoot is added from the current process if missing.
	Env []string

	// Size is the initial size. The zero Size means DefaultSize.
	Size Size

	// Cgroup is the path of a cgroup v2 directory to start the program in.
	// Close kills every process in it and in its descendants, so it must be
	// used for this terminal alone. The caller creates and removes it. It
	// needs Linux 5.14 and is an error on other systems.
	Cgroup string

	// CommandLine, if not empty, is passed to the program on Windows instead
	// of a command line built from Args. It is for programs such as cmd.exe
	// that do not parse arguments in the standard way. Other systems ignore it.
	CommandLine string
}

// StartStage is the step at which starting a program failed.
type StartStage string

const (
	// StageConfig means the Command is invalid.
	StageConfig StartStage = "command"
	// StageExecutable means the program is missing or cannot be executed.
	StageExecutable StartStage = "executable"
	// StageDirectory means the working directory cannot be used.
	StageDirectory StartStage = "directory"
	// StageTerminal means the pseudo-terminal could not be opened.
	StageTerminal StartStage = "terminal"
	// StageProcess means the system refused to start the process.
	StageProcess StartStage = "process"
)

// StartError is the error returned by Start. Use errors.Is with
// fs.ErrNotExist, fs.ErrPermission, or errors.ErrUnsupported to find the cause.
type StartError struct {
	Stage StartStage
	Path  string // the path involved, if any
	Err   error
}

func (e *StartError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("ptykit: start: %s %q: %v", e.Stage, e.Path, e.Err)
	}
	return fmt.Sprintf("ptykit: start: %s: %v", e.Stage, e.Err)
}

func (e *StartError) Unwrap() error { return e.Err }

// ErrProcessesRemain is returned by Close when some processes could not be
// confirmed dead in time. The terminal itself is closed.
var ErrProcessesRemain = errors.New("ptykit: processes remain")

// ExitStatus is how a program ended.
type ExitStatus struct {
	// Code is the exit code, or -1 if the program was ended by a signal.
	Code int

	// Signal is the signal that ended the program, or 0. It is always 0 on
	// Windows.
	Signal syscall.Signal
}

func (s ExitStatus) String() string {
	if s.Signal != 0 {
		return "signal: " + s.Signal.String()
	}
	return fmt.Sprintf("exit status %d", s.Code)
}

// Terminal is a program running in a pseudo-terminal. All methods may be
// called concurrently unless noted otherwise.
type Terminal struct {
	impl *terminal
}

var _ io.ReadWriteCloser = (*Terminal)(nil)

// Start starts a program in a new terminal. The caller must call Close, even
// after the program exits.
func Start(cmd Command) (*Terminal, error) {
	p, err := cmd.prepare()
	if err != nil {
		return nil, err
	}
	t, err := start(p)
	if err != nil {
		return nil, err
	}
	return &Terminal{impl: t}, nil
}

// prepare returns a validated copy with defaults filled in.
func (c Command) prepare() (Command, error) {
	if c.Path == "" {
		return c, &StartError{Stage: StageConfig, Err: errors.New("empty path")}
	}
	for _, s := range append(append([]string{c.Path, c.Dir, c.CommandLine, c.Cgroup}, c.Args...), c.Env...) {
		if strings.IndexByte(s, 0) >= 0 {
			return c, &StartError{Stage: StageConfig, Err: errors.New("string contains NUL")}
		}
	}
	if c.Size == (Size{}) {
		c.Size = DefaultSize
	}
	if err := c.Size.validate(); err != nil {
		return c, &StartError{Stage: StageConfig, Err: err}
	}
	if len(c.Args) == 0 {
		c.Args = []string{c.Path}
	}
	path, err := filepath.Abs(c.Path)
	if err != nil {
		return c, &StartError{Stage: StageExecutable, Path: c.Path, Err: err}
	}
	c.Path = path
	if c.Env == nil {
		c.Env = os.Environ()
	}
	if c.Dir != "" {
		fi, err := os.Stat(c.Dir)
		if err == nil && !fi.IsDir() {
			err = syscall.ENOTDIR
		}
		if err != nil {
			return c, &StartError{Stage: StageDirectory, Path: c.Dir, Err: cause(err)}
		}
	}
	fi, err := os.Stat(c.Path)
	if err != nil {
		return c, &StartError{Stage: StageExecutable, Path: c.Path, Err: cause(err)}
	}
	if fi.IsDir() {
		return c, &StartError{Stage: StageExecutable, Path: c.Path, Err: fs.ErrPermission}
	}
	return c, nil
}

// cause strips the operation and path that StartError already carries.
func cause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Read reads output. It returns io.EOF when no process has the terminal open
// any more, os.ErrDeadlineExceeded after a read deadline, and os.ErrClosed
// after Close.
func (t *Terminal) Read(p []byte) (int, error) { return t.impl.read(p) }

// ReadAvailable reads output without waiting. It returns 0 and a nil error
// when there is none. It ignores the read deadline.
//
// Do not call it while another goroutine is in Read: the two would receive
// output in an undefined order. To use it from elsewhere, first stop the reader
// with SetReadDeadline.
func (t *Terminal) ReadAvailable(p []byte) (int, error) { return t.impl.readAvailable(p) }

// Write writes input. It blocks while the program does not read its input.
// It returns os.ErrDeadlineExceeded after a write deadline, and os.ErrClosed
// after Close. On macOS and Linux, once no process has the terminal open, a
// Write that would wait fails with an error wrapping syscall.EIO.
func (t *Terminal) Write(p []byte) (int, error) { return t.impl.write(p) }

// WriteAvailable writes what the terminal takes now, without waiting. It
// returns how much it wrote, which may be less than len(p), and 0 with a nil
// error when the terminal takes nothing now. That includes while a Write is
// in progress in another goroutine, so that nothing written here goes before
// the rest of that Write. It ignores the write deadline.
//
// A goroutine that must never wait for the program, such as one taking input
// off a connection, writes with it and leaves only what the terminal did not
// take to a goroutine that waits in Write. Input then reaches the program
// without waking another goroutine.
//
// It writes as much as there is room for. On Windows that is the free space
// of the pipe to the console host, which takes such a write at once: a write
// that waits there and is cancelled reports nothing written, however much
// of it the host read, so it is never started.
func (t *Terminal) WriteAvailable(p []byte) (int, error) { return t.impl.writeAvailable(p) }

// SetReadDeadline sets the time after which Read fails, including a Read in
// progress. The zero time means no deadline.
func (t *Terminal) SetReadDeadline(d time.Time) error {
	return deadlineErr(t.impl.setReadDeadline(d))
}

// SetWriteDeadline sets the time after which Write fails, including a Write in
// progress. The zero time means no deadline. A Write that fails may have
// written part of its input.
func (t *Terminal) SetWriteDeadline(d time.Time) error {
	return deadlineErr(t.impl.setWriteDeadline(d))
}

// deadlineErr maps internal/poll.ErrFileClosing from os.File deadline methods
// to os.ErrClosed so errors.Is(err, os.ErrClosed) matches after Close. The
// check of nil is apart so that it inlines.
func deadlineErr(err error) error {
	if err == nil {
		return nil
	}
	return closedErr(err)
}

func closedErr(err error) error {
	if !errors.Is(err, os.ErrClosed) && err.Error() == "use of closed file" {
		return os.ErrClosed
	}
	return err
}

// Resize changes the size and notifies the program.
func (t *Terminal) Resize(s Size) error { return t.impl.resize(s) }

// Pid returns the process ID of the program.
func (t *Terminal) Pid() int { return t.impl.pid() }

// Done returns a channel that is closed when the program exits.
func (t *Terminal) Done() <-chan struct{} { return t.impl.done }

// Wait waits for the program to exit and returns how it ended. It may be
// called more than once. Other processes may still be using the terminal.
//
// Keep reading output meanwhile, or the program may never be able to exit.
func (t *Terminal) Wait() (ExitStatus, error) {
	<-t.impl.done
	return t.impl.status, t.impl.waitErr
}

// Close kills the process tree, closes the terminal, and releases its
// resources. It interrupts Read and Write calls in progress, and discards
// output that has not been read. Calls after the first return the same result.
func (t *Terminal) Close() error { return t.impl.close() }
