//go:build amd64 || arm64

package ptykit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// heldPair starts c held by a Process and reads and writes it by a Master
// on duplicates of its pipes, as another process would.
func heldPair(t *testing.T, c Command) (*Process, *Master) {
	t.Helper()
	p, err := StartProcess(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p, dupMaster(t, p)
}

// endlessWriter is a program that writes until it is killed.
func endlessWriter(t *testing.T) Command { return helperCommand(t, "flood") }

func dupMaster(t *testing.T, p *Process) *Master {
	t.Helper()
	out, in, err := dupPipes(p, windows.CurrentProcess())
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewMasterPipes(uintptr(out), uintptr(in))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

// dupPipes puts duplicates of p's pipes into the process to.
func dupPipes(p *Process, to windows.Handle) (out, in windows.Handle, err error) {
	var derr error
	if err := p.ControlPipes(func(o, i uintptr) {
		self := windows.CurrentProcess()
		if derr = windows.DuplicateHandle(self, windows.Handle(o), to, &out, 0, false, windows.DUPLICATE_SAME_ACCESS); derr != nil {
			return
		}
		derr = windows.DuplicateHandle(self, windows.Handle(i), to, &in, 0, false, windows.DUPLICATE_SAME_ACCESS)
	}); err != nil {
		return 0, 0, err
	}
	return out, in, derr
}

func readMasterUntil(t *testing.T, m *Master, want string) string {
	t.Helper()
	m.SetReadDeadline(time.Now().Add(20 * time.Second))
	defer m.SetReadDeadline(time.Time{})
	var out []byte
	buf := make([]byte, 4096)
	for !bytes.Contains(out, []byte(want)) {
		n, err := m.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			t.Fatalf("reading for %q: %v; output %q", want, err, out)
		}
	}
	return string(out)
}

func TestMasterOfAHeldProcess(t *testing.T) {
	p, m := heldPair(t, helperCommand(t, "echo"))
	readMasterUntil(t, m, "ready")
	if _, err := m.Write([]byte("hi\r")); err != nil {
		t.Fatal(err)
	}
	readMasterUntil(t, m, "got<hi>")
	if err := m.Resize(Size{Cols: 101, Rows: 33}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("a Master's resize: %v, want ErrUnsupported", err)
	}
	if err := p.Control(func(uintptr) {}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Control: %v, want ErrUnsupported", err)
	}
}

func TestTheProcessResizes(t *testing.T) {
	p, m := heldPair(t, helperCommand(t, "size"))
	readMasterUntil(t, m, "size<80 24>")
	if err := p.Resize(Size{Cols: 60, Rows: 20}); err != nil {
		t.Fatal(err)
	}
	readMasterUntil(t, m, "size<60 20>")
}

// A Master closed leaves the terminal to the Process: what the program
// writes meanwhile waits there for the next Master, which reads it whole.
func TestTheTerminalOutlivesItsMaster(t *testing.T) {
	p, m := heldPair(t, helperCommand(t, "echo"))
	readMasterUntil(t, m, "ready")
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Read(make([]byte, 8)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
	m2 := dupMaster(t, p)
	if _, err := m2.Write([]byte("again\r")); err != nil {
		t.Fatal(err)
	}
	readMasterUntil(t, m2, "got<again>")
}

func TestAProcessClosedEndsTheMastersReads(t *testing.T) {
	p, m := heldPair(t, helperCommand(t, "sleep"))
	readMasterUntil(t, m, "ready")
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	m.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(m); err != nil {
		t.Fatalf("read after the process closed: %v", err)
	}
	if err := p.ControlPipes(func(uintptr, uintptr) {}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("control after close: %v", err)
	}
}

// Close ends the console host too while a Master elsewhere holds the pipes
// without reading: the host does not wait to write what nobody will read.
func TestCloseEndsTheHostWithAMasterOpen(t *testing.T) {
	before := hostProcesses(t)
	p, _ := heldPair(t, endlessWriter(t))
	time.Sleep(300 * time.Millisecond) // let it fill the pipe
	var host []uint32
	for pid := range hostProcesses(t) {
		if !before[pid] {
			host = append(host, pid)
		}
	}
	if len(host) != 1 {
		t.Fatalf("console hosts started: %v", host)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for hostProcesses(t)[host[0]] {
		if time.Now().After(deadline) {
			t.Fatal("the console host runs 5 s after Close")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A program that exits while no Master reads keeps its last output, more
// than the pipe holds: the console host waits to write it, and the output
// ends (EOF) after it. Its exit code is the Process's.
func TestOutputOfAnExitNobodyReadIsKept(t *testing.T) {
	c := helperCommand(t, "lines", "20000") // some 230 KB, the pipe holds 64 KiB
	c.Args = append(c.Args, "7")
	p, err := StartProcess(c)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	exited := false
	select {
	case <-p.Done():
		exited = true
	case <-time.After(1500 * time.Millisecond):
	}
	t.Logf("exited before anything read: %v", exited)
	m := dupMaster(t, p)
	m.SetReadDeadline(time.Now().Add(20 * time.Second))
	out, err := io.ReadAll(m)
	if err != nil {
		t.Fatalf("read: %v (%q)", err, out[max(0, len(out)-200):])
	}
	if !strings.Contains(string(out), "line 19999") || !strings.Contains(string(out), "end-of-lines") {
		t.Fatalf("output ends %q", out[max(0, len(out)-200):])
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("no exit after the output was read")
	}
	if st, err := p.Wait(); err != nil || st.Code != 7 {
		t.Fatalf("exit %v, %v", st, err)
	}
}

// readerHelper is a process that takes a terminal up from a Process in
// another: it is given the handles the holder put into it on stdin, reads
// until a deadline cut a read in flight (or to the end), writes what it read
// to stdout and exits, leaving the pipes' file objects in its completion
// port. With "nounbind" it only says whether the pipes, as they come, can be
// put into its own port.
func readerHelper() {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var out, in uintptr
	var delay time.Duration
	var mode string
	if _, err := fmt.Sscan(line, &out, &in, &delay, &mode); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if mode == "nounbind" {
		f := os.NewFile(out, "conpty")
		fmt.Printf("pollable<%v>", f.SetDeadline(time.Time{}))
		return
	}
	m, err := NewMasterPipes(out, in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	var got []byte
	buf := make([]byte, 64<<10)
	if mode == "final" {
		m.SetReadDeadline(time.Now().Add(60 * time.Second))
	} else {
		go func() {
			time.Sleep(delay)
			m.SetReadDeadline(time.Now())
		}()
	}
	reads := 0
	for {
		n, err := m.Read(buf)
		got = append(got, buf[:n]...)
		reads++
		if err == nil {
			continue
		}
		if mode == "final" && errors.Is(err, io.EOF) || mode != "final" && errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		fmt.Fprintf(os.Stderr, "read: %v after %d reads, %d bytes, last %d; tail %q\n", err, reads, len(got), n, got[max(0, len(got)-60):])
		os.Exit(4)
	}
	m.Close()
	fmt.Fprintf(os.Stderr, "reads %d bytes %d\n", reads, len(got))
	os.Stdout.Write(got)
}

// takeUp starts a reader process, puts the holder's pipes into it and
// returns what it read.
func takeUp(t *testing.T, p *Process, delay time.Duration, mode string) []byte {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), helperEnv+"=reader")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	out, in, err := dupPipes(p, child)
	windows.CloseHandle(child)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(stdin, "%d %d %d %s\n", out, in, int64(delay), mode)
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("reader: %v: %s", err, stderr.Bytes())
	}
	return stdout.Bytes()
}

// ansi is the control sequences the console host puts into the output (its
// greeting, the cursor's showing and hiding).
var ansi = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\))`)

// A terminal taken up by a hundred processes one after another, each
// stopping a read in flight, while the program writes flat out: every byte
// comes once, in order. Each reader binds the pipes to its own completion
// port and exits; the next takes them out of it.
func TestAStreamGoesWholeAcrossAHundredReaders(t *testing.T) {
	const lines = 3000000
	p, err := StartProcess(helperCommand(t, "lines", strconv.Itoa(lines)))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var stream []byte
	start := time.Now()
	for i := range 100 {
		got := takeUp(t, p, time.Duration(rand.IntN(3000))*time.Microsecond, "cut")
		stream = append(stream, got...)
		if i == 0 && len(got) == 0 {
			t.Log("the first reader read nothing")
		}
	}
	t.Logf("100 readers took %v, %d bytes of %d", time.Since(start), len(stream), lines*len("line 1000000\r\n"))
	stream = append(stream, takeUp(t, p, 0, "final")...)

	var want bytes.Buffer
	for i := range lines {
		fmt.Fprintf(&want, "line %d\r\n", i)
	}
	want.WriteString("end-of-lines\r\n")
	got := ansi.ReplaceAll(stream, nil)
	if sha256.Sum256(got) != sha256.Sum256(want.Bytes()) {
		i := 0
		for i < len(got) && i < want.Len() && got[i] == want.Bytes()[i] {
			i++
		}
		t.Fatalf("the stream differs at byte %d of %d (want %d): got %q, want %q", i, len(got), want.Len(),
			got[max(0, i-40):min(len(got), i+40)], want.Bytes()[max(0, i-40):min(want.Len(), i+40)])
	}
}

// Many reads cut by a deadline in one Master: a read that completed before
// it was cancelled brings its bytes, one that did not took none.
func TestReadsCutInFlightLoseNothing(t *testing.T) {
	const lines = 300000
	_, m := heldPair(t, helperCommand(t, "lines", strconv.Itoa(lines)))
	var stream []byte
	buf := make([]byte, 64<<10)
	cuts := 0
	for {
		m.SetReadDeadline(time.Now().Add(time.Duration(rand.IntN(300)) * time.Microsecond))
		n, err := m.Read(buf)
		stream = append(stream, buf[:n]...)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			cuts++
			continue
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d reads cut", cuts)
	var want bytes.Buffer
	for i := range lines {
		fmt.Fprintf(&want, "line %d\r\n", i)
	}
	want.WriteString("end-of-lines\r\n")
	if got := ansi.ReplaceAll(stream, nil); !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("stream differs: %d bytes, want %d", len(got), want.Len())
	}
}

// Without being taken out of the port a reader before bound them to, the
// pipes cannot be put into another (what NewMasterPipes does first).
func TestPipesOfAReaderBeforeAreInItsPort(t *testing.T) {
	p, err := StartProcess(helperCommand(t, "sleep"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	takeUp(t, p, time.Millisecond, "cut")
	got := string(takeUp(t, p, 0, "nounbind"))
	t.Logf("a reader after another, not unbinding: %s", got)
}

// Writes cut by a deadline while the console host takes no input (its output
// is not read): what a cut write reports written is what the program gets,
// and the rest, written again, comes once.
func TestWritesCutInFlightLoseNothing(t *testing.T) {
	const size = 4 << 20
	term := mustStart(t, helperCommand(t, "sink", strconv.Itoa(size)))
	readUntil(t, term, "ready")
	data := make([]byte, size)
	for i := range data {
		data[i] = "abcdefghijklmnopqrstuvwxyz0123456789"[(i*7+i/97)%36]
	}
	want := fmt.Sprintf("sum<%x>", sha256.Sum256(data))
	done := make(chan error, 1)
	var cuts, left atomic.Int64
	left.Store(size)
	go func() {
		rest := data
		for len(rest) > 0 {
			term.SetWriteDeadline(time.Now().Add(time.Duration(rand.IntN(3000)) * time.Microsecond))
			n, err := term.Write(rest)
			rest = rest[n:]
			left.Store(int64(len(rest)))
			if errors.Is(err, os.ErrDeadlineExceeded) {
				cuts.Add(1)
				continue
			}
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	// Output read in fits and starts: while it is not, the console host
	// takes no input and writes wait.
	var out []byte
	buf := make([]byte, 64<<10)
	deadline := time.Now().Add(60 * time.Second)
	for !bytes.Contains(out, []byte("sum<")) || !bytes.Contains(out[bytes.Index(out, []byte("sum<")):], []byte("\n")) {
		if time.Now().After(deadline) {
			t.Fatalf("no sum; output ends %q", out[max(0, len(out)-300):])
		}
		if rand.IntN(4) == 0 {
			time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
		}
		term.SetReadDeadline(time.Now().Add(time.Second))
		n, err := term.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal(err)
		}
		if len(out) > 1<<20 {
			out = out[len(out)-4096:]
		}
	}
	at := bytes.Index(out, []byte("sum<"))
	if got := string(out[at : at+len(want)]); got != want {
		t.Fatalf("the program got %s, want %s; %d bytes of %d left to write after %d writes cut", out[at:at+bytes.IndexByte(out[at:], '\n')], want, left.Load(), size, cuts.Load())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	t.Logf("%d writes cut", cuts.Load())
}
