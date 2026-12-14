//go:build darwin || linux

package ptykit

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func platformHelper(mode string, args []string) bool {
	switch mode {
	case "size":
		ch := make(chan os.Signal, 8)
		signal.Notify(ch, unix.SIGWINCH)
		for {
			ws, err := unix.IoctlGetWinsize(0, unix.TIOCGWINSZ)
			if err != nil {
				fmt.Println(err)
				os.Exit(1)
			}
			fmt.Printf("size<%d %d %d %d>\n", ws.Col, ws.Row, ws.Xpixel, ws.Ypixel)
			<-ch
		}
	case "pump", "echo-raw", "sink", "still":
		benchHelper(mode, args)
	case "raw-sleep":
		makeRaw(0)
		fmt.Print("ready")
		time.Sleep(time.Hour)
	case "raw-later":
		makeRaw(0)
		fmt.Print("ready")
		time.Sleep(time.Second)
		fmt.Print("late")
		time.Sleep(time.Hour)
	case "ignore":
		signal.Ignore(unix.SIGHUP, unix.SIGTERM, unix.SIGINT)
		fmt.Println("ready")
		time.Sleep(time.Hour)
	case "ids":
		sid, _ := unix.Getsid(0)
		fg, err := unix.IoctlGetInt(0, unix.TIOCGPGRP)
		_, openErr := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		fds, _ := readFDNames()
		fmt.Printf("ids<%v %v %v %v>", sid == os.Getpid(), fg == unix.Getpgrp(), err, openErr)
		extra := 0
		for _, f := range fds {
			if n, err := strconv.Atoi(f); err == nil && n > 2 {
				var st unix.Stat_t
				if unix.Fstat(n, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFCHR {
					extra++
				}
			}
		}
		fmt.Printf("extra<%d>\n", extra)
	default:
		return false
	}
	return true
}

func sh(t *testing.T, script string) Command {
	t.Helper()
	return Command{Path: "/bin/sh", Args: []string{"sh", "-c", script}}
}

func processAlive(pid int) bool { return unix.Kill(pid, 0) == nil }

func readFDNames() ([]string, error) {
	d, err := os.Open("/dev/fd")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.Readdirnames(-1)
}

func openHandles(t *testing.T) int {
	t.Helper()
	d, err := readFDNames()
	if err != nil {
		t.Fatal(err)
	}
	return len(d)
}

func TestSize(t *testing.T) {
	c := helperCommand(t, "size")
	c.Size = Size{Cols: 101, Rows: 33, XPixel: 808, YPixel: 528}
	term := mustStart(t, c)
	readUntil(t, term, "size<101 33 808 528>")
	if err := term.Resize(Size{Cols: 60, Rows: 20, XPixel: 1, YPixel: 2}); err != nil {
		t.Fatal(err)
	}
	readUntil(t, term, "size<60 20 1 2>")
}

func TestDefaultSize(t *testing.T) {
	readUntil(t, mustStart(t, helperCommand(t, "size")), "size<80 24 0 0>")
}

func TestSessionAndFDs(t *testing.T) {
	// The program must lead a session with the terminal as controlling
	// terminal, in the foreground, and inherit no terminal file but its own.
	other := mustStart(t, helperCommand(t, "sleep"))
	readUntil(t, other, "ready")
	out := readAll(t, mustStart(t, helperCommand(t, "ids")))
	// /dev/tty is opened by the helper itself.
	if !strings.Contains(out, "ids<true true <nil> <nil>>") || !strings.Contains(out, "extra<1>") {
		t.Errorf("output %q", out)
	}
}

func TestSignalExit(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM, syscall.SIGHUP} {
		term := mustStart(t, sh(t, fmt.Sprintf("kill -%d $$", int(sig))))
		go io.Copy(io.Discard, term)
		if st, err := term.Wait(); err != nil || st != (ExitStatus{Code: -1, Signal: sig}) {
			t.Errorf("Wait = %v, %v; want %v", st, err, sig)
		}
	}
}

func TestCloseStatus(t *testing.T) {
	term := mustStart(t, helperCommand(t, "ignore"))
	readUntil(t, term, "ready")
	term.Close()
	if st, err := term.Wait(); err != nil || st.Signal != syscall.SIGKILL {
		t.Errorf("Wait = %v, %v", st, err)
	}
}

func TestCtrlC(t *testing.T) {
	term := mustStart(t, helperCommand(t, "sleep"))
	readUntil(t, term, "ready")
	term.Write([]byte{3})
	go io.Copy(io.Discard, term)
	within(t, 5*time.Second, "exit", func() { term.Wait() })
	if st, _ := term.Wait(); st.Code == 0 {
		t.Errorf("status %v", st)
	}
}

func TestWriteBlocks(t *testing.T) {
	term := mustStart(t, helperCommand(t, "raw-sleep"))
	readUntil(t, term, "ready")
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = 'x'
	}
	term.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
	n, err := term.Write(data)
	if !errors.Is(err, os.ErrDeadlineExceeded) || n == 0 || n == len(data) {
		t.Fatalf("Write = %d, %v; want a partial write and a deadline error", n, err)
	}
	term.SetWriteDeadline(time.Time{})
	errc := make(chan error, 1)
	go func() { _, err := term.Write(data); errc <- err }()
	select {
	case err := <-errc:
		t.Fatalf("Write did not block: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	within(t, 10*time.Second, "Close", func() { term.Close() })
	within(t, 5*time.Second, "Write", func() {
		if err := <-errc; err == nil {
			t.Error("Write succeeded")
		}
	})
}

func TestWriteAvailableDoesNotWait(t *testing.T) {
	term := mustStart(t, helperCommand(t, "raw-sleep"))
	readUntil(t, term, "ready")
	writeAvailableUntilFull(t, term)
}

// TestWriteEndsWhenNoneCanRead is a Write waiting for room when the program
// dies: no process has the terminal open, so it fails rather than waiting
// for nothing.
func TestWriteEndsWhenNoneCanRead(t *testing.T) {
	term := mustStart(t, helperCommand(t, "raw-sleep"))
	readUntil(t, term, "ready")
	errc := make(chan error, 1)
	go func() {
		_, err := term.Write(make([]byte, 1<<20))
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := unix.Kill(term.Pid(), unix.SIGKILL); err != nil {
		t.Fatal(err)
	}
	within(t, 5*time.Second, "Write", func() {
		if err := <-errc; !errors.Is(err, unix.EIO) {
			t.Errorf("Write: %v, want EIO", err)
		}
	})
}

// TestAReadDeadlineIsNotLeftForTheNext: on macOS a Read waits in the file a
// Write waiting for room waits in, and it stays open when the Read ends at
// its deadline. The next Read, with no deadline, waits for what comes.
func TestAReadDeadlineIsNotLeftForTheNext(t *testing.T) {
	term := mustStart(t, helperCommand(t, "raw-later"))
	readUntil(t, term, "ready")
	go term.Write(make([]byte, 1<<20)) // the program reads none of it
	time.Sleep(100 * time.Millisecond)
	buf := make([]byte, 64)
	term.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if _, err := term.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Read past its deadline = %v", err)
	}
	term.SetReadDeadline(time.Time{})
	if n, err := term.Read(buf); err != nil || string(buf[:n]) != "late" {
		t.Fatalf("Read without a deadline = %q, %v; want \"late\"", buf[:n], err)
	}
}

// TestDeadlineSetWhileNoneWaits sets deadlines while no call waits, and then
// starts the call: one already past fails it at once, even with output or
// TestTheMasterIsWatchedOnlyWhileReadsWait: a Read that waits for input
// watches the master; on macOS a Read that finds input there without
// waiting, a deadline already past set while no Read is in progress (a reader that
// pauses), and a Read that ends at its deadline leave it unwatched, so a
// program writing meanwhile wakes nothing. A Read of an unwatched master
// reads what came.
func TestTheMasterIsWatchedOnlyWhileReadsWait(t *testing.T) {
	term := mustStart(t, helperCommand(t, "echo-raw"))
	readUntil(t, term, "ready")
	watched := func() bool { return term.impl.rdl.watchingNow() }
	buf := make([]byte, 64)
	read := func(want string) {
		t.Helper()
		if n, err := term.Read(buf); err != nil || string(buf[:n]) != want {
			t.Fatalf("Read = %q, %v; want %q", buf[:n], err, want)
		}
	}
	waitFor := func(s string) {
		t.Helper()
		go func() {
			time.Sleep(50 * time.Millisecond)
			term.Write([]byte(s))
		}()
		read(s)
		if !watched() {
			t.Errorf("unwatched after a Read that waited for %q", s)
		}
	}
	findThere := func(s string) {
		t.Helper()
		if _, err := term.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond) // the echo is there to read
	}

	waitFor("zero")
	findThere("one")
	read("one")
	if watched() == unwatchWhenFound {
		t.Errorf("watched = %v after a Read that found input there", watched())
	}

	waitFor("two")
	term.SetReadDeadline(time.Now())
	if watched() {
		t.Error("watched with the reader paused")
	}
	findThere("three")
	term.SetReadDeadline(time.Time{})
	read("three")
	if watched() {
		t.Error("watched by a Read after the pause")
	}

	waitFor("four")
	term.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if _, err := term.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Read past its deadline = %v", err)
	}
	if watched() {
		t.Error("watched after a Read that ended at its deadline")
	}
	term.SetReadDeadline(time.Time{})
	waitFor("five")
}

// room there, and one ahead ends its wait.
func TestDeadlineSetWhileNoneWaits(t *testing.T) {
	term := mustStart(t, helperCommand(t, "echo-raw"))
	readUntil(t, term, "ready")
	if _, err := term.Write([]byte("k")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // the echo is there to read

	term.SetReadDeadline(time.Now().Add(-time.Second))
	buf := make([]byte, 64)
	if n, err := term.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) || n != 0 {
		t.Errorf("Read after a past deadline = %d, %v", n, err)
	}
	term.SetWriteDeadline(time.Now().Add(-time.Second))
	if n, err := term.Write([]byte("k")); !errors.Is(err, os.ErrDeadlineExceeded) || n != 0 {
		t.Errorf("Write after a past deadline = %d, %v", n, err)
	}

	term.SetReadDeadline(time.Time{})
	term.SetWriteDeadline(time.Time{})
	if n, err := term.Read(buf); err != nil || n != 1 {
		t.Fatalf("Read after clearing the deadline = %d, %v", n, err)
	}
	term.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	start := time.Now()
	if _, err := term.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("Read waiting past its deadline = %v", err)
	}
	if d := time.Since(start); d < 50*time.Millisecond || d > 5*time.Second {
		t.Errorf("Read ended after %v, want about 100ms", d)
	}
	term.SetReadDeadline(time.Time{})
	if _, err := term.Write([]byte("j")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, term, "j")
}

func TestCloseKillsProcessGroups(t *testing.T) {
	// Job control gives each job its own process group. They ignore SIGHUP, so
	// only being killed ends them.
	term := mustStart(t, sh(t, `set -m; trap '' HUP
sleep 1000 & a=$!; sleep 1000 & b=$!
(sleep 1000 & sleep 1000) & c=$!
ps -o pgid= -p $$,$a,$b,$c | sort -u | wc -l | sed 's/^/groups=/'
echo "pids<$a $b $c>"; exit 3`))
	out := readUntil(t, term, ">")
	if strings.Contains(out, "groups=1\r") || !strings.Contains(strings.ReplaceAll(out, " ", ""), "groups=4\r") {
		t.Fatalf("jobs are not in their own groups: %q", out)
	}
	go io.Copy(io.Discard, term) // or the program may not be able to exit
	if st, err := term.Wait(); err != nil || st.Code != 3 {
		t.Fatalf("Wait = %v, %v", st, err)
	}
	var pids []int
	for _, f := range strings.Fields(between(out, "pids<", ">")) {
		pid, err := strconv.Atoi(f)
		if err != nil || !processAlive(pid) {
			t.Fatalf("job %q is not alive", f)
		}
		pids = append(pids, pid)
	}
	if err := term.Close(); err != nil {
		t.Fatal(err)
	}
	for _, pid := range pids {
		waitDead(t, pid)
	}
}

func TestCloseKillsStopped(t *testing.T) {
	term := mustStart(t, sh(t, "echo ready; kill -STOP $$"))
	readUntil(t, term, "ready")
	time.Sleep(100 * time.Millisecond)
	within(t, 10*time.Second, "Close", func() {
		if err := term.Close(); err != nil {
			t.Error(err)
		}
	})
	waitDead(t, term.Pid())
}

func TestCloseKillsForker(t *testing.T) {
	// Processes that keep forking must not outrun Close.
	term := mustStart(t, sh(t, "trap '' HUP; while :; do (sleep 0.05 &) ; echo tick; done"))
	readUntil(t, term, "tick")
	go io.Copy(io.Discard, term)
	time.Sleep(200 * time.Millisecond)
	within(t, 10*time.Second, "Close", func() {
		if err := term.Close(); err != nil {
			t.Error(err)
		}
	})
	if n, err := killSession(term.Pid()); n != 0 || err != nil {
		t.Errorf("%d processes left in the session, %v", n, err)
	}
}

func TestReapedAfterClose(t *testing.T) {
	term := mustStart(t, sh(t, "exit 0"))
	term.Wait()
	if !processAlive(term.Pid()) {
		t.Error("process ID was released before Close")
	}
	if err := term.Close(); err != nil {
		t.Fatal(err)
	}
	if processAlive(term.Pid()) {
		t.Error("process was not reaped")
	}
}

func TestStartErrorsUnix(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tt := range []struct {
		name  string
		path  string
		stage StartStage
		is    error
	}{
		{"not executable", write("plain", "#!/bin/sh\n", 0o644), StageExecutable, fs.ErrPermission},
		{"missing interpreter", write("bad", "#!/nonexistent/sh\n", 0o755), StageProcess, fs.ErrNotExist},
		{"bad format", write("junk", "\x00\x01\x02\x03", 0o755), StageProcess, syscall.ENOEXEC},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := openHandles(t)
			term, err := Start(Command{Path: tt.path})
			if err == nil {
				term.Close()
				t.Fatal("no error")
			}
			var se *StartError
			if !errors.As(err, &se) || se.Stage != tt.stage || !errors.Is(err, tt.is) {
				t.Errorf("error %v; want stage %q and %v", err, tt.stage, tt.is)
			}
			if after := openHandles(t); after > before {
				t.Errorf("open files went from %d to %d", before, after)
			}
		})
	}
}

func TestNoTerminalLeft(t *testing.T) {
	// Out of file descriptors, opening the terminal must fail cleanly.
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	low := old
	low.Cur = 3
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &low); err != nil {
		t.Skip(err)
	}
	_, err := Start(sh(t, "true"))
	unix.Setrlimit(unix.RLIMIT_NOFILE, &old)
	var se *StartError
	if !errors.As(err, &se) || se.Stage != StageTerminal || !errors.Is(err, syscall.EMFILE) {
		t.Errorf("error %v", err)
	}
}

func TestCgroupInvalid(t *testing.T) {
	c := sh(t, "true")
	c.Cgroup = t.TempDir()
	term, err := Start(c)
	if err == nil {
		term.Close()
		t.Fatal("no error")
	}
	var se *StartError
	if !errors.As(err, &se) || se.Stage != StageConfig {
		t.Errorf("error %v", err)
	}
	if runtime.GOOS == "darwin" && !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("error %v, want ErrUnsupported", err)
	}
}
