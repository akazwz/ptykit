//go:build amd64 || arm64

package ptykit

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// closeTimeout bounds how long close waits for killed processes to disappear.
const closeTimeout = 5 * time.Second

var procPeekNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekNamedPipe")

// terminal is a Terminal, or the Master of a terminal another process holds
// (newMasterOf): then it has only the pipes, and no console or process.
type terminal struct {
	api     *conptyAPI // nil for a Master
	in, out *os.File   // overlapped pipes
	wmu     sync.Mutex // held by write, so that writeAvailable goes after it
	job     windows.Handle
	process windows.Handle
	id      uint32

	mu  sync.Mutex
	hpc windows.Handle // 0 once closed

	done    chan struct{} // closed once status and waitErr are set
	status  ExitStatus
	waitErr error

	closeOnce sync.Once
	closeErr  error
}

// console is a program started in a new pseudo console: the console, this
// side's ends of its two pipes, and the job the program and whatever it
// starts are in. The pipes are in no completion port yet.
type console struct {
	api     *conptyAPI
	out, in windows.Handle // overlapped: output read here, input written
	hpc     windows.Handle
	job     windows.Handle
	process windows.Handle
	id      uint32
}

func start(c Command) (*terminal, error) {
	con, err := openConsole(c)
	if err != nil {
		return nil, err
	}
	t := &terminal{api: con.api, hpc: con.hpc, job: con.job, process: con.process, id: con.id, done: make(chan struct{})}
	if t.out, err = pollable(con.out, "conpty"); err == nil {
		t.in, err = pollable(con.in, "conpty")
	} else {
		windows.CloseHandle(con.in)
	}
	if err != nil {
		windows.TerminateJobObject(t.job, 1)
		t.release()
		return nil, &StartError{Stage: StageTerminal, Err: err}
	}
	go func() {
		defer close(t.done)
		t.status, t.waitErr = waitProcess(t.process)
	}()
	return t, nil
}

// openConsole starts c in a new pseudo console.
func openConsole(c Command) (_ *console, err error) {
	// CreateProcess runs batch files through cmd.exe, whose parsing makes it
	// impossible to quote arguments safely.
	if c.CommandLine == "" {
		switch strings.ToLower(filepath.Ext(strings.TrimRight(c.Path, ". "))) {
		case ".bat", ".cmd":
			return nil, &StartError{Stage: StageConfig, Path: c.Path,
				Err: errors.New("batch files must be run through cmd.exe with CommandLine")}
		}
	}
	if c.Cgroup != "" {
		return nil, &StartError{Stage: StageConfig, Path: c.Cgroup, Err: errors.ErrUnsupported}
	}
	api, err := loadConPTY()
	if err != nil {
		return nil, &StartError{Stage: StageTerminal, Err: err}
	}

	con := &console{api: api}
	defer func() {
		if err != nil {
			con.release()
		}
	}()
	terminalError := func(err error) (*console, error) {
		return nil, &StartError{Stage: StageTerminal, Err: err}
	}

	var conIn, conOut windows.Handle
	if con.in, conIn, err = newPipe(false); err != nil {
		return terminalError(err)
	}
	defer windows.CloseHandle(conIn)
	if con.out, conOut, err = newPipe(true); err != nil {
		return terminalError(err)
	}
	defer windows.CloseHandle(conOut)
	if err := hresult(api.create.Call(packCoord(c.Size), uintptr(conIn), uintptr(conOut), 0,
		uintptr(unsafe.Pointer(&con.hpc)))); err != nil {
		return terminalError(err)
	}

	if con.job, err = newJob(); err != nil {
		return terminalError(err)
	}
	if err := con.startProcess(c); err != nil {
		return nil, &StartError{Stage: StageProcess, Path: c.Path, Err: err}
	}
	// Once the reference is released, the console host exits with its last
	// client, which ends the output with io.EOF.
	if err := hresult(api.release.Call(uintptr(con.hpc))); err != nil {
		windows.TerminateJobObject(con.job, 1)
		return terminalError(err)
	}
	return con, nil
}

// release closes whatever of con is open.
func (con *console) release() {
	for _, h := range []*windows.Handle{&con.in, &con.out, &con.process, &con.job} {
		if *h != 0 {
			windows.CloseHandle(*h)
			*h = 0
		}
	}
	if con.hpc != 0 {
		con.api.close.Call(uintptr(con.hpc))
		con.hpc = 0
	}
}

// pollable makes h, an overlapped pipe, a file whose reads and writes wait in
// Go's completion port, with deadlines. h is the file's, or closed when it
// cannot be.
func pollable(h windows.Handle, name string) (*os.File, error) {
	f := os.NewFile(uintptr(h), name)
	if err := f.SetDeadline(time.Time{}); err != nil {
		f.Close()
		return nil, fmt.Errorf("pipe is not pollable: %w", err)
	}
	return f, nil
}

func (con *console) startProcess(c Command) error {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	// The attribute value is the handle itself, not a pointer to it.
	value := *(*unsafe.Pointer)(unsafe.Pointer(&con.hpc))
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, value, unsafe.Sizeof(con.hpc)); err != nil {
		return err
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	// Without this, the program would get this process's standard handles if
	// they are redirected, instead of the terminal.
	si.Flags = windows.STARTF_USESTDHANDLES
	si.ProcThreadAttributeList = attrs.List()

	cmdline := c.CommandLine
	if cmdline == "" {
		cmdline = windows.ComposeCommandLine(c.Args)
	}
	path, err := windows.UTF16PtrFromString(c.Path)
	if err != nil {
		return err
	}
	line, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		return err
	}
	var dir *uint16
	if c.Dir != "" {
		if dir, err = windows.UTF16PtrFromString(c.Dir); err != nil {
			return err
		}
	}
	env := envBlock(c.Env)

	// The process starts suspended so that it is in the job before it can
	// create any other.
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(path, line, nil, nil, false,
		windows.CREATE_SUSPENDED|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT,
		&env[0], dir, &si.StartupInfo, &pi); err != nil {
		return err
	}
	defer windows.CloseHandle(pi.Thread)
	con.process, con.id = pi.Process, pi.ProcessId
	err = windows.AssignProcessToJobObject(con.job, pi.Process)
	if err == nil {
		_, err = windows.ResumeThread(pi.Thread)
	}
	if err != nil {
		windows.TerminateProcess(pi.Process, 1)
	}
	return err
}

// newPipe creates a pipe and returns this process's end, overlapped, and the
// console's end, which is synchronous. Windows has no anonymous pipes that
// work this way, so it is a named pipe that only this user can open, and
// whose only instance is already connected. This end, which may be read and
// written by another process (a Master), is in no completion port; its file
// object skips the completion port and the handle's event for operations that
// complete at once, for whoever reads it (Go then waits for no packet).
func newPipe(inbound bool) (server, client windows.Handle, err error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return 0, 0, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return 0, 0, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	name, err := windows.UTF16PtrFromString(`\\.\pipe\LOCAL\ptykit-` + rand.Text())
	if err != nil {
		return 0, 0, err
	}
	access := uint32(windows.GENERIC_READ)
	if inbound {
		access = windows.GENERIC_WRITE
	}
	const bufSize = 64 << 10
	// PIPE_ACCESS_DUPLEX gives the server end read-attribute access so Go's
	// os.NewFile detects FILE_FLAG_OVERLAPPED and registers it with the poller
	// (enabling SetWriteDeadline on the input pipe). The client end stays
	// one-way.
	server, err = windows.CreateNamedPipe(name,
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, bufSize, bufSize, 0, sa)
	if err != nil {
		return 0, 0, fmt.Errorf("create pipe: %w", err)
	}
	if err := windows.SetFileCompletionNotificationModes(server,
		windows.FILE_SKIP_COMPLETION_PORT_ON_SUCCESS|windows.FILE_SKIP_SET_EVENT_ON_HANDLE); err != nil {
		windows.CloseHandle(server)
		return 0, 0, fmt.Errorf("pipe completion modes: %w", err)
	}
	client, err = windows.CreateFile(name, access, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		windows.CloseHandle(server)
		return 0, 0, fmt.Errorf("open pipe: %w", err)
	}
	return server, client, nil
}

func newJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// envBlock encodes an environment for CreateProcess, sorted by upper-case key
// as Windows expects. Many programs fail without SystemRoot, so it is added if
// missing.
func envBlock(env []string) []uint16 {
	if root, ok := os.LookupEnv("SystemRoot"); ok {
		env = append([]string{"SystemRoot=" + root}, env...)
	}
	deduped := dedupEnv(env, true)
	slices.SortFunc(deduped, func(a, b string) int {
		return strings.Compare(envUpperKey(a), envUpperKey(b))
	})
	var b []uint16
	for _, kv := range deduped {
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	if len(b) == 0 {
		b = append(b, 0)
	}
	return append(b, 0)
}

func envUpperKey(kv string) string {
	j := strings.IndexByte(kv, '=')
	if j == 0 {
		if k := strings.IndexByte(kv[1:], '='); k >= 0 {
			j = k + 1
		}
	}
	if j <= 0 {
		return ""
	}
	return strings.ToUpper(kv[:j])
}

// packCoord encodes a size as a COORD passed by value.
func packCoord(s Size) uintptr { return uintptr(s.Cols) | uintptr(s.Rows)<<16 }

// hresult converts the results of a call that returns an HRESULT.
func hresult(r, _ uintptr, _ error) error {
	if hr := int32(r); hr < 0 {
		if uint32(hr)&0xffff0000 == 0x80070000 { // HRESULT_FROM_WIN32
			return syscall.Errno(uint32(hr) & 0xffff)
		}
		return syscall.Errno(uint32(hr))
	}
	return nil
}

// waitProcess waits for the process h to exit and returns how it ended.
func waitProcess(h windows.Handle) (ExitStatus, error) {
	if _, err := windows.WaitForSingleObject(h, windows.INFINITE); err != nil {
		return ExitStatus{}, fmt.Errorf("ptykit: wait: %w", err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return ExitStatus{}, fmt.Errorf("ptykit: wait: %w", err)
	}
	return ExitStatus{Code: int(code)}, nil
}

func (t *terminal) pid() int { return int(t.id) }

func (t *terminal) read(p []byte) (int, error) {
	n, err := t.out.Read(p)
	if outputEnded(err) {
		err = io.EOF
	}
	return n, err
}

// outputEnded reports whether a read failed because the output has ended:
// the console host has closed its end of the pipe, or a Process has
// disconnected it (Close), which ReadFile reports as not connected and
// PeekNamedPipe as a bad pipe.
func outputEnded(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) ||
		errors.Is(err, windows.ERROR_BAD_PIPE)
}

// write writes p to the input pipe, waiting for room as the program reads.
// A write the pipe has no room for waits in it, and once cancelled (a
// deadline, Close) reports nothing written, however much of it was read
// meanwhile: all of it, seen (TestWritesCutInFlightLoseNothing). So only what
// the pipe has room for is written, which it takes at once, and while it has
// none a single byte, which, cancelled, was read or was not. That byte waits
// until the program read all before it, and the next write fills the pipe
// again.
func (t *terminal) write(p []byte) (int, error) {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	n := 0
	for n < len(p) {
		r, err := t.room()
		if err != nil {
			return n, err
		}
		m, err := t.in.Write(p[n : n+min(len(p)-n, max(r, 1))])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// room is how much the input pipe takes now, without waiting.
func (t *terminal) room() (int, error) {
	rc, err := t.in.SyscallConn()
	if err != nil {
		return 0, err
	}
	var r int
	var qerr error
	if rc.Control(func(fd uintptr) { r, qerr = pipeRoom(windows.Handle(fd)) }) != nil {
		return 0, &os.PathError{Op: "write", Path: t.in.Name(), Err: os.ErrClosed} // the only way Control fails
	}
	if qerr != nil {
		return 0, &os.PathError{Op: "write", Path: t.in.Name(), Err: qerr}
	}
	return r, nil
}

// pipeLocalInformation is FILE_PIPE_LOCAL_INFORMATION.
type pipeLocalInformation struct {
	NamedPipeType, NamedPipeConfiguration, MaximumInstances, CurrentInstances uint32
	InboundQuota, ReadDataAvailable, OutboundQuota, WriteQuotaAvailable       uint32
	NamedPipeState, NamedPipeEnd                                              uint32
}

// filePipeLocalInformation is the FILE_INFORMATION_CLASS of
// pipeLocalInformation.
const filePipeLocalInformation = 24

// pipeRoom is the free space of the pipe h's buffer, which a write takes at
// once.
func pipeRoom(h windows.Handle) (int, error) {
	var info pipeLocalInformation
	var iosb windows.IO_STATUS_BLOCK
	if err := windows.NtQueryInformationFile(h, &iosb, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), filePipeLocalInformation); err != nil {
		return 0, err
	}
	return int(info.WriteQuotaAvailable), nil
}

func (t *terminal) writeAvailable(p []byte) (int, error) {
	rc, err := t.in.SyscallConn()
	if err != nil {
		return 0, err
	}
	if !t.wmu.TryLock() {
		// A Write in progress has yet to write the rest of its input.
		if rc.Control(func(uintptr) {}) != nil {
			return 0, os.ErrClosed
		}
		return 0, nil
	}
	defer t.wmu.Unlock()
	var n int
	var werr error
	if rc.Control(func(fd uintptr) {
		// Only what the pipe has room for, which it takes at once: a write
		// that waits and is cancelled reports nothing written, however much
		// of it the console host read.
		r, err := pipeRoom(windows.Handle(fd))
		if err != nil {
			werr = &os.PathError{Op: "write", Path: t.in.Name(), Err: err}
			return
		}
		if p = p[:min(len(p), r)]; len(p) > 0 {
			n, werr = transferNow(windows.Handle(fd), p, true)
		}
	}) != nil {
		return 0, os.ErrClosed
	}
	return n, werr
}

func (t *terminal) setReadDeadline(d time.Time) error  { return t.out.SetReadDeadline(d) }
func (t *terminal) setWriteDeadline(d time.Time) error { return t.in.SetWriteDeadline(d) }

func (t *terminal) readAvailable(p []byte) (int, error) {
	rc, err := t.out.SyscallConn()
	if err != nil {
		return 0, err
	}
	var avail uint32
	var perr error
	if rc.Control(func(fd uintptr) {
		if len(p) == 0 {
			return
		}
		r, _, e := procPeekNamedPipe.Call(fd, 0, 0, 0, uintptr(unsafe.Pointer(&avail)), 0)
		if r == 0 {
			perr = e
		}
	}) != nil {
		return 0, os.ErrClosed // the only way Control fails
	}
	if len(p) == 0 {
		return 0, nil
	}
	if perr != nil {
		if outputEnded(perr) {
			return 0, io.EOF
		}
		return 0, &os.PathError{Op: "read", Path: t.out.Name(), Err: perr}
	}
	if avail == 0 {
		return 0, nil
	}
	if int(avail) < len(p) {
		p = p[:avail]
	}
	// The buffer is allocated here, so avoid a huge one.
	p = p[:min(len(p), 64<<10)]
	var n int
	var rerr error
	if rc.Control(func(fd uintptr) { n, rerr = transferNow(windows.Handle(fd), p, false) }) != nil {
		return 0, os.ErrClosed
	}
	return n, rerr
}

// transferNow reads what the pipe h has, or writes what it has room for,
// now, ignoring deadlines. A read that does not complete at once is
// cancelled: it returns 0 when another reader took the data first. A write
// is waited for: one the pipe has room for completes at once, and a write
// cancelled reports nothing written, however much of it was read.
func transferNow(h windows.Handle, p []byte, write bool) (int, error) {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)
	// The system may use these until the operation ends, so they must not
	// be on the stack, which can move.
	buf := make([]byte, len(p))
	if write {
		copy(buf, p)
	}
	o := new(windows.Overlapped)
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&buf[0])
	pin.Pin(o)
	// Setting the low bit keeps the completion off the runtime's port, which
	// did not start this operation.
	o.HEvent = ev | 1
	var n uint32
	// The count comes from GetOverlappedResult, but done must not be nil:
	// x/sys dereferences it in race builds.
	var done uint32
	if write {
		err = windows.WriteFile(h, buf, &done, o)
	} else {
		err = windows.ReadFile(h, buf, &done, o)
	}
	if err == nil || err == windows.ERROR_IO_PENDING {
		err = windows.GetOverlappedResult(h, o, &n, write)
		if err == windows.ERROR_IO_INCOMPLETE {
			windows.CancelIoEx(h, o)
			err = windows.GetOverlappedResult(h, o, &n, true)
		}
	}
	op := "read"
	if write {
		op = "write"
	}
	switch {
	case err == nil:
		if write {
			return int(n), nil
		}
		return copy(p, buf[:n]), nil
	case err == windows.ERROR_OPERATION_ABORTED:
		return 0, nil
	case !write && outputEnded(err):
		return 0, io.EOF
	}
	return 0, &os.PathError{Op: op, Path: "conpty", Err: err}
}

func (t *terminal) resize(s Size) error {
	if err := s.validate(); err != nil {
		return err
	}
	if t.api == nil {
		return errors.ErrUnsupported // the Process's to do
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hpc == 0 {
		return os.ErrClosed
	}
	return hresult(t.api.resize.Call(uintptr(t.hpc), packCoord(s)))
}

func (t *terminal) close() error {
	t.closeOnce.Do(func() { t.closeErr = t.doClose() })
	return t.closeErr
}

func (t *terminal) doClose() error {
	closePipes := func() error { return errors.Join(t.in.Close(), t.out.Close()) }
	if t.api == nil {
		return closePipes() // a Master: the terminal is another's
	}
	remain, err := endJob(t.job, closePipes, t.closeConsole)
	if remain {
		// Leave the process handle open until it is waited for, then
		// release both.
		go func() {
			<-t.done
			t.release()
		}()
		return err
	}
	<-t.done
	t.release()
	return err
}

// endJob kills the job's processes, closes the pipes (closePipes), then the
// console, and waits for the processes to be gone, closeTimeout at most:
// remain says some were left, with ErrProcessesRemain in err.
func endJob(job windows.Handle, closePipes func() error, closeConsole func()) (remain bool, err error) {
	killErr := windows.TerminateJobObject(job, 1)
	// The pipes go before the pseudo-console. A console host that is blocked
	// writing output fails at once, so closing it cannot wait on us.
	pipeErr := closePipes()
	closeConsole()

	deadline := time.Now().Add(closeTimeout)
	left := 1
	var queryErr error
	for pause := time.Millisecond; ; pause = min(pause*2, 50*time.Millisecond) {
		n, err := activeProcesses(job)
		if err == nil {
			left = n
			queryErr = nil
		} else {
			queryErr = err
		}
		if left == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(pause)
	}
	if left > 0 {
		return true, errors.Join(ErrProcessesRemain, killErr, queryErr, pipeErr)
	}
	return false, errors.Join(killErr, pipeErr)
}

func (t *terminal) closeConsole() {
	t.mu.Lock()
	hpc := t.hpc
	t.hpc = 0
	t.mu.Unlock()
	if hpc != 0 {
		t.api.close.Call(uintptr(hpc))
	}
}

// release frees whatever has been opened.
func (t *terminal) release() {
	if t.in != nil {
		t.in.Close()
	}
	if t.out != nil {
		t.out.Close()
	}
	if t.api != nil {
		t.closeConsole()
	}
	if t.process != 0 {
		windows.CloseHandle(t.process)
		t.process = 0
	}
	if t.job != 0 {
		windows.CloseHandle(t.job)
		t.job = 0
	}
}

// activeProcesses returns the number of live processes in a job.
func activeProcesses(job windows.Handle) (int, error) {
	// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION
	var info struct {
		totalUserTime, totalKernelTime           int64
		thisPeriodUserTime, thisPeriodKernelTime int64
		totalPageFaultCount, totalProcesses      uint32
		activeProcesses, totalTerminated         uint32
	}
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return int(info.activeProcesses), err
}
