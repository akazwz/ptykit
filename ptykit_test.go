//go:build darwin || linux || (windows && (amd64 || arm64))

package ptykit

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const helperEnv = "PTYKIT_TEST_HELPER"

// TestMain runs a helper program instead of the tests if the environment asks
// for one.
func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		helper(mode, os.Args[1:])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helper(mode string, args []string) {
	switch mode {
	case "exit":
		n, _ := strconv.Atoi(args[0])
		os.Exit(n)
	case "echo":
		fmt.Println("ready")
		s := bufio.NewScanner(os.Stdin)
		for s.Scan() {
			fmt.Printf("got<%s>\n", s.Text())
		}
	case "args":
		for i, a := range args {
			fmt.Printf("arg%d<%s>\n", i, a)
		}
		wd, _ := os.Getwd()
		fmt.Printf("dir<%s>\n", filepath.Base(wd))
		fmt.Printf("env<%s>\n", os.Getenv("PTYKIT_TEST_VALUE"))
	case "lines":
		n, _ := strconv.Atoi(args[0])
		w := bufio.NewWriter(os.Stdout)
		for i := range n {
			fmt.Fprintf(w, "line %d\n", i)
		}
		fmt.Fprintln(w, "end-of-lines")
		w.Flush()
		if len(args) > 1 {
			code, _ := strconv.Atoi(args[1])
			os.Exit(code)
		}
	case "flood":
		b := bytes.Repeat([]byte("flood "), 1000)
		for {
			if _, err := os.Stdout.Write(b); err != nil {
				os.Exit(1)
			}
		}
	case "sleep":
		fmt.Println("ready")
		time.Sleep(time.Hour)
	case "spawn":
		// Starts a child and exits, leaving the child behind. On Unix, the
		// child inherits that SIGHUP, sent when its parent exits, is ignored.
		signal.Ignore(syscall.SIGHUP)
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), helperEnv+"=sleep")
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := c.Start(); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		fmt.Printf("child<%d>\n", c.Process.Pid)
	default:
		if !platformHelper(mode, args) {
			fmt.Println("unknown helper", mode)
			os.Exit(99)
		}
	}
}

func helperCommand(t testing.TB, mode string, args ...string) Command {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Command{
		Path: exe,
		Args: append([]string{exe}, args...),
		Env:  append(os.Environ(), helperEnv+"="+mode),
	}
}

func mustStart(t testing.TB, c Command) *Terminal {
	t.Helper()
	term, err := Start(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := term.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return term
}

// readUntil reads until the output contains want.
func readUntil(t testing.TB, term *Terminal, want string) string {
	t.Helper()
	term.SetReadDeadline(time.Now().Add(20 * time.Second))
	defer term.SetReadDeadline(time.Time{})
	var out []byte
	buf := make([]byte, 4096)
	for !bytes.Contains(out, []byte(want)) {
		n, err := term.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			t.Fatalf("reading for %q: %v (%s); output %q", want, err, exitState(term), out)
		}
	}
	return string(out)
}

func readAll(t *testing.T, term *Terminal) string {
	t.Helper()
	term.SetReadDeadline(time.Now().Add(30 * time.Second))
	out, err := io.ReadAll(term)
	if err != nil {
		t.Fatalf("reading: %v (%s); last output %q", err, exitState(term), out[max(0, len(out)-200):])
	}
	return string(out)
}

// exitState tells a program that never finishes from output that never ends.
func exitState(term *Terminal) string {
	select {
	case <-term.Done():
		st, err := term.Wait()
		return fmt.Sprintf("program exited: %v, %v", st, err)
	default:
		return "program still running"
	}
}

func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		buf := make([]byte, 1<<20)
		t.Fatalf("%s took longer than %v\n%s", what, d, buf[:runtime.Stack(buf, true)])
	}
}

func between(s, before, after string) string {
	_, s, _ = strings.Cut(s, before)
	s, _, _ = strings.Cut(s, after)
	return s
}

func TestEcho(t *testing.T) {
	term := mustStart(t, helperCommand(t, "echo"))
	readUntil(t, term, "ready")
	for _, word := range []string{"hello", "second"} {
		if _, err := term.Write([]byte(word + "\r")); err != nil {
			t.Fatal(err)
		}
		readUntil(t, term, "got<"+word+">")
	}
}

func TestArgsDirEnv(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"plain", "two words", "", `quo"te`, `back\slash\`, `trail \"x\\`, "%PATH%", "ünïcode"}
	c := helperCommand(t, "args", args...)
	c.Dir = dir
	c.Size = Size{Cols: 200, Rows: 50}
	c.Env = append(c.Env, "PTYKIT_TEST_VALUE=first", "PTYKIT_TEST_VALUE=last")
	out := readAll(t, mustStart(t, c))
	for i, a := range args {
		if want := fmt.Sprintf("arg%d<%s>", i, a); !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	for _, want := range []string{"dir<work dir>", "env<last>"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

func TestRelativePathAndDefaultArgs(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, exe)
	if err != nil {
		t.Skip(err) // e.g. different drives on Windows
	}
	dir := filepath.Join(t.TempDir(), "other")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := Command{
		Path: rel,
		Dir:  dir,
		Env:  append(os.Environ(), helperEnv+"=args"),
	}
	out := readAll(t, mustStart(t, c))
	if !strings.Contains(out, "dir<other>") {
		t.Errorf("output %q", out)
	}
}

func TestExitCode(t *testing.T) {
	for _, code := range []int{0, 1, 42, 255} {
		term := mustStart(t, helperCommand(t, "exit", strconv.Itoa(code)))
		go io.Copy(io.Discard, term)
		for range 2 {
			st, err := term.Wait()
			if err != nil || st != (ExitStatus{Code: code}) {
				t.Errorf("Wait = %v, %v; want exit status %d", st, err, code)
			}
		}
	}
}

func TestLargeOutput(t *testing.T) {
	const lines = 20000
	term := mustStart(t, helperCommand(t, "lines", strconv.Itoa(lines)))
	out := readAll(t, term)
	if !strings.Contains(out, "end-of-lines") {
		t.Errorf("output ends with %q", out[max(0, len(out)-100):])
	}
	if runtime.GOOS != "windows" { // ConPTY renders, so it may skip lines
		// When its queue fills up, macOS can repeat the CR it adds before a LF.
		for strings.Contains(out, "\r\r\n") {
			out = strings.ReplaceAll(out, "\r\r\n", "\r\n")
		}
		for i := range lines {
			if !strings.Contains(out[:min(len(out), 40)], fmt.Sprintf("line %d\r\n", i)) {
				t.Fatalf("line %d missing; next is %q", i, out[:min(len(out), 40)])
			}
			_, out, _ = strings.Cut(out, "\r\n")
		}
	}
	if st, err := term.Wait(); err != nil || st.Code != 0 {
		t.Errorf("Wait = %v, %v", st, err)
	}
}

func TestReadDeadline(t *testing.T) {
	term := mustStart(t, helperCommand(t, "sleep"))
	readUntil(t, term, "ready")
	// Drain anything else that the console emits at start.
	time.Sleep(200 * time.Millisecond)
	buf := make([]byte, 4096)
	for {
		n, err := term.ReadAvailable(buf)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	errc := make(chan error)
	go func() { _, err := term.Read(buf); errc <- err }()
	time.Sleep(50 * time.Millisecond)
	term.SetReadDeadline(time.Now())
	if err := <-errc; !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("Read = %v", err)
	}
	term.SetReadDeadline(time.Time{})
}

func TestReadAvailable(t *testing.T) {
	term := mustStart(t, helperCommand(t, "echo"))
	readUntil(t, term, "ready")
	term.Write([]byte("ping\r"))
	// An expired deadline must not matter.
	term.SetReadDeadline(time.Now().Add(-time.Second))
	var out []byte
	buf := make([]byte, 7)
	for end := time.Now().Add(10 * time.Second); !bytes.Contains(out, []byte("got<ping>")); {
		n, err := term.ReadAvailable(buf)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, buf[:n]...)
		if n == 0 {
			if time.Now().After(end) {
				t.Fatalf("output %q", out)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	// Reading normally must still work afterwards.
	term.SetReadDeadline(time.Time{})
	term.Write([]byte("pong\r"))
	readUntil(t, term, "got<pong>")
}

func TestWriteAvailable(t *testing.T) {
	term := mustStart(t, helperCommand(t, "echo"))
	readUntil(t, term, "ready")
	// An expired deadline must not matter.
	term.SetWriteDeadline(time.Now().Add(-time.Second))
	if n, err := term.WriteAvailable([]byte("ping\r")); n != 5 || err != nil {
		t.Fatalf("WriteAvailable = %d, %v", n, err)
	}
	readUntil(t, term, "got<ping>")
	if n, err := term.WriteAvailable(nil); n != 0 || err != nil {
		t.Errorf("WriteAvailable(nil) = %d, %v", n, err)
	}
}

// writeAvailableUntilFull writes to a program that reads no input with
// WriteAvailable until the terminal takes nothing, and fails if a call
// waits.
func writeAvailableUntilFull(t *testing.T, term *Terminal) {
	chunk := bytes.Repeat([]byte("x"), 4096)
	total := 0
	for end := time.Now().Add(10 * time.Second); ; {
		start := time.Now()
		n, err := term.WriteAvailable(chunk)
		if d := time.Since(start); d > time.Second {
			t.Fatalf("WriteAvailable took %v", d)
		}
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		total += n
		if time.Now().After(end) {
			t.Fatalf("the terminal still takes input after %d bytes", total)
		}
	}
	if total == 0 {
		t.Fatal("the terminal took nothing")
	}
	// A Write in progress keeps it from writing: what it writes would go
	// before the rest of that Write. The Write is large enough to be still
	// in progress on Windows too, where the console host goes on reading
	// some input.
	errc := make(chan error, 1)
	go func() { _, err := term.Write(bytes.Repeat([]byte("x"), 64<<20)); errc <- err }()
	time.Sleep(100 * time.Millisecond)
	if n, err := term.WriteAvailable(chunk); n != 0 || err != nil {
		t.Errorf("WriteAvailable during a Write = %d, %v", n, err)
	}
	within(t, 10*time.Second, "Close", func() { term.Close() })
	within(t, 5*time.Second, "Write", func() { <-errc })
}

func TestReadAvailableEOF(t *testing.T) {
	term := mustStart(t, helperCommand(t, "exit", "0"))
	buf := make([]byte, 4096)
	for end := time.Now().Add(10 * time.Second); ; {
		_, err := term.ReadAvailable(buf)
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if time.Now().After(end) {
			t.Fatal("no EOF")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCloseInterruptsRead(t *testing.T) {
	term := mustStart(t, helperCommand(t, "sleep"))
	readUntil(t, term, "ready")
	errc := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, term); errc <- err }()
	time.Sleep(50 * time.Millisecond)
	within(t, 10*time.Second, "Close", func() { term.Close() })
	within(t, 5*time.Second, "Read", func() { <-errc })
	if _, err := term.Wait(); err != nil {
		t.Error(err)
	}
}

func TestCloseUnreadOutput(t *testing.T) {
	term := mustStart(t, helperCommand(t, "flood"))
	time.Sleep(300 * time.Millisecond) // let it fill every buffer
	within(t, 10*time.Second, "Close", func() {
		if err := term.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestCloseAfterExitUnreadOutput(t *testing.T) {
	term := mustStart(t, helperCommand(t, "lines", "5"))
	time.Sleep(300 * time.Millisecond)
	within(t, 10*time.Second, "Close", func() {
		if err := term.Close(); err != nil {
			t.Error(err)
		}
	})
}

// A Process closes as a Terminal does while a Master holds the terminal
// without reading it: the program ends, and the output nobody read is thrown
// away rather than waited for. The Master then reads the end.
func TestCloseUnreadOutputWithAMasterOpen(t *testing.T) {
	p, m := heldPair(t, endlessWriter(t))
	time.Sleep(300 * time.Millisecond) // let it fill every buffer
	start := time.Now()
	within(t, 10*time.Second, "Close", func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %v", d)
	}
	select {
	case <-p.Done():
	default:
		t.Error("the program is still running after Close")
	}
	if n, err := m.ReadAvailable(make([]byte, 100)); n != 0 || err != io.EOF {
		t.Errorf("ReadAvailable after Close: %d bytes, %v; want io.EOF", n, err)
	}
	m.SetReadDeadline(time.Now().Add(5 * time.Second))
	if out, err := io.ReadAll(m); err != nil || len(out) > 0 {
		t.Errorf("the Master read %d bytes after Close, then %v; want io.EOF at once", len(out), err)
	}
}

func TestUseAfterClose(t *testing.T) {
	term := mustStart(t, helperCommand(t, "sleep"))
	if err := term.Close(); err != nil {
		t.Fatal(err)
	}
	if err := term.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
	b := make([]byte, 1)
	_, rerr := term.Read(b)
	_, rnerr := term.Read(nil)
	_, aerr := term.ReadAvailable(b)
	_, anerr := term.ReadAvailable(nil)
	_, werr := term.Write(b)
	_, waerr := term.WriteAvailable(b)
	_, wanerr := term.WriteAvailable(nil)
	for what, err := range map[string]error{
		"Read":              rerr,
		"Read(nil)":         rnerr,
		"ReadAvailable":     aerr,
		"ReadAvailable(0)":  anerr,
		"Write":             werr,
		"WriteAvailable":    waerr,
		"WriteAvailable(0)": wanerr,
		"SetReadDeadline":   term.SetReadDeadline(time.Now()),
		"SetWriteDeadline":  term.SetWriteDeadline(time.Now()),
		"Resize":            term.Resize(DefaultSize),
	} {
		if !errors.Is(err, os.ErrClosed) {
			t.Errorf("%s = %v, want os.ErrClosed", what, err)
		}
	}
}

func TestCloseKillsChild(t *testing.T) {
	term := mustStart(t, helperCommand(t, "spawn"))
	out := readUntil(t, term, ">")
	pid, err := strconv.Atoi(between(out, "child<", ">"))
	if err != nil {
		t.Fatalf("output %q", out)
	}
	go io.Copy(io.Discard, term) // or the program may not be able to exit
	if _, err := term.Wait(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if !processAlive(pid) {
		t.Fatal("child died with its parent, so this tests nothing")
	}
	if err := term.Close(); err != nil {
		t.Fatal(err)
	}
	waitDead(t, pid)
}

func waitDead(t *testing.T, pid int) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); processAlive(pid); {
		if time.Now().After(end) {
			t.Fatalf("process %d is still alive", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestConcurrentUse(t *testing.T) {
	for _, useAvailable := range []bool{false, true} {
		for range 3 {
			term := mustStart(t, helperCommand(t, "flood"))
			var wg sync.WaitGroup
			run := func(f func() error) {
				wg.Go(func() {
					for f() == nil {
					}
				})
			}
			buf := make([]byte, 4096)
			if useAvailable {
				run(func() error { _, err := term.ReadAvailable(buf); return err })
			} else {
				run(func() error { _, err := term.Read(buf); return err })
			}
			run(func() error { _, err := term.Write([]byte("x")); return err })
			run(func() error { return term.Resize(Size{Cols: 100, Rows: 30}) })
			run(func() error { return term.Resize(Size{Cols: 80, Rows: 24}) })
			run(func() error { return term.SetReadDeadline(time.Now().Add(time.Minute)) })
			wg.Go(func() { term.Wait() })
			time.Sleep(50 * time.Millisecond)
			for range 3 {
				wg.Go(func() {
					if err := term.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			within(t, 20*time.Second, "stopping", wg.Wait)
		}
	}
}

func TestConcurrentStart(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			term, err := Start(helperCommand(t, "exit", strconv.Itoa(i)))
			if err != nil {
				t.Error(err)
				return
			}
			go io.Copy(io.Discard, term)
			if st, err := term.Wait(); err != nil || st.Code != i {
				t.Errorf("Wait = %v, %v; want %d", st, err, i)
			}
			if err := term.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestNoLeaks(t *testing.T) {
	cycle := func() {
		for _, c := range []Command{helperCommand(t, "exit", "0"), helperCommand(t, "sleep")} {
			term, err := Start(c)
			if err != nil {
				t.Fatal(err)
			}
			if err := term.Close(); err != nil {
				t.Fatal(err)
			}
		}
		Start(Command{Path: filepath.Join(t.TempDir(), "missing")})
	}
	for range 3 {
		cycle()
	}
	before, goroutines := openHandles(t), runtime.NumGoroutine()
	for range 15 {
		cycle()
	}
	runtime.GC()
	slack := 0
	if runtime.GOOS == "windows" {
		slack = 10 // the runtime and system libraries cache handles
	}
	if after := openHandles(t); after > before+slack {
		t.Errorf("open handles went from %d to %d", before, after)
	}
	time.Sleep(50 * time.Millisecond)
	if n := runtime.NumGoroutine(); n > goroutines {
		t.Errorf("goroutines went from %d to %d", goroutines, n)
	}
}

func TestStartErrors(t *testing.T) {
	dir := t.TempDir()
	good := helperCommand(t, "exit", "0")
	edit := func(f func(*Command)) Command { c := good; f(&c); return c }
	for _, tt := range []struct {
		name  string
		cmd   Command
		stage StartStage
		is    error
	}{
		{"empty path", Command{}, StageConfig, nil},
		{"missing", Command{Path: filepath.Join(dir, "missing")}, StageExecutable, fs.ErrNotExist},
		{"directory", Command{Path: dir}, StageExecutable, fs.ErrPermission},
		{"missing dir", edit(func(c *Command) { c.Dir = filepath.Join(dir, "nowhere") }), StageDirectory, fs.ErrNotExist},
		{"dir is file", edit(func(c *Command) { c.Dir = c.Path }), StageDirectory, nil},
		{"zero rows", edit(func(c *Command) { c.Size = Size{Cols: 80} }), StageConfig, nil},
		{"huge", edit(func(c *Command) { c.Size = Size{Cols: 40000, Rows: 24} }), StageConfig, nil},
		{"NUL", edit(func(c *Command) { c.Env = []string{"A=b\x00c"} }), StageConfig, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			term, err := Start(tt.cmd)
			if err == nil {
				term.Close()
				t.Fatal("no error")
			}
			var se *StartError
			if !errors.As(err, &se) || se.Stage != tt.stage {
				t.Errorf("error %v, want stage %q", err, tt.stage)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("error %v is not %v", err, tt.is)
			}
		})
	}
}

func TestResizeInvalid(t *testing.T) {
	term := mustStart(t, helperCommand(t, "sleep"))
	for _, s := range []Size{{}, {Cols: 1}, {Rows: 1}, {Cols: 40000, Rows: 1}} {
		if err := term.Resize(s); err == nil {
			t.Errorf("Resize(%v) succeeded", s)
		}
	}
}

func TestDedupEnv(t *testing.T) {
	in := []string{"A=1", "b=2", "junk", "=C:=C:\\x", "a=3", "B=4", "A=5", "=D:=D:\\", "E="}
	if got, want := dedupEnv(in, false), []string{"b=2", "a=3", "B=4", "A=5", "E="}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := dedupEnv(in, true), []string{"=C:=C:\\x", "B=4", "A=5", "=D:=D:\\", "E="}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
