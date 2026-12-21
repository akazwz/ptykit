//go:build darwin || linux

package ptykit

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// heldPair starts c held by a Process and reads and writes it by a Master
// on a duplicate of its master, as another process would.
func heldPair(t *testing.T, c Command) (*Process, *Master) {
	t.Helper()
	p, err := StartProcess(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p, dupMaster(t, p)
}

// endlessWriter is a program that writes until it is killed. A shell, not
// the helper: macOS holds such a program in exit while its output waits to
// be read, but lets a Go program go.
func endlessWriter(t *testing.T) Command {
	return sh(t, "while :; do echo 0123456789abcdefghijklmnopqrstuvwxyz; done")
}

func dupMaster(t *testing.T, p *Process) *Master {
	t.Helper()
	var fd int
	var derr error
	if err := p.Control(func(master uintptr) {
		fd, derr = unix.FcntlInt(master, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil || derr != nil {
		t.Fatal(err, derr)
	}
	m, err := NewMaster(uintptr(fd))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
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
	if _, err := m.Write([]byte("hi\n")); err != nil {
		t.Fatal(err)
	}
	readMasterUntil(t, m, "got<hi>")
	if err := m.Resize(Size{Cols: 101, Rows: 33}); err != nil {
		t.Fatal(err)
	}
	if s, err := m.Size(); err != nil || s.Cols != 101 || s.Rows != 33 {
		t.Fatalf("size %+v, %v", s, err)
	}
	if err := p.Resize(Size{Cols: 90, Rows: 20}); err != nil {
		t.Fatal(err)
	}
	if s, err := m.Size(); err != nil || s.Cols != 90 || s.Rows != 20 {
		t.Fatalf("size after the process's resize %+v, %v", s, err)
	}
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
	if _, err := m2.Write([]byte("again\n")); err != nil {
		t.Fatal(err)
	}
	readMasterUntil(t, m2, "got<again>")
}

// A Process never reads: the program writes until the terminal is full and
// then waits, and the master is in no netpoller.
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
	if err := p.Control(func(uintptr) {}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("control after close: %v", err)
	}
}

// A program that exits while no Master reads keeps its last output: its exit
// waits for it to be read (macOS), or it waits in the terminal (Linux).
func TestOutputOfAnExitNobodyReadIsKept(t *testing.T) {
	p, err := StartProcess(helperCommand(t, "lines", "50"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	time.Sleep(1500 * time.Millisecond) // past macOS's 0.6 s
	m := dupMaster(t, p)
	m.SetReadDeadline(time.Now().Add(20 * time.Second))
	out, err := io.ReadAll(m)
	if err != nil {
		t.Fatalf("read: %v (%q)", err, out)
	}
	if !strings.Contains(string(out), "line 49") || !strings.Contains(string(out), "end-of-lines") {
		t.Fatalf("output %q", out)
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("no exit after the output was read")
	}
	if st, err := p.Wait(); err != nil || st.Code != 0 {
		t.Fatalf("exit %v, %v", st, err)
	}
}

// A Master tells whether the terminal echoes, as the program last set it.
func TestAMasterTellsWhetherTheTerminalEchoes(t *testing.T) {
	p, m := heldPair(t, helperCommand(t, "sleep"))
	readMasterUntil(t, m, "ready")
	if echoes, err := m.Echoes(); err != nil || !echoes {
		t.Fatalf("a new terminal: echoes %v, %v", echoes, err)
	}
	// As a program in raw mode would: the slave's settings are the master's.
	err := p.Control(func(fd uintptr) {
		tio, err := unix.IoctlGetTermios(int(fd), getTermios)
		if err == nil {
			tio.Lflag &^= unix.ECHO
			err = unix.IoctlSetTermios(int(fd), setTermios, tio)
		}
		if err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if echoes, err := m.Echoes(); err != nil || echoes {
		t.Fatalf("with echo off: echoes %v, %v", echoes, err)
	}
	m.Close()
	if _, err := m.Echoes(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}
