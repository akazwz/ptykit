package ptykit

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func makeRaw(fd int) {
	tio, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		panic(err)
	}
	tio.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG
	tio.Iflag &^= unix.ICRNL | unix.IXON
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, tio); err != nil {
		panic(err)
	}
}

// TestCgroup needs PTYKIT_TEST_CGROUP to name a cgroup v2 directory that the
// tests may create children in.
func TestCgroup(t *testing.T) {
	parent := os.Getenv("PTYKIT_TEST_CGROUP")
	if parent == "" {
		t.Skip("PTYKIT_TEST_CGROUP is not set")
	}
	dir := filepath.Join(parent, fmt.Sprintf("ptykit-%d", os.Getpid()))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(dir); err != nil {
			t.Errorf("cgroup is still in use: %v", err)
		}
	}()
	c := sh(t, "setsid sleep 1000 & echo \"pid<$!>\"; wait")
	c.Cgroup = dir
	term, err := Start(c)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	out := readUntil(t, term, ">")
	pid, err := strconv.Atoi(between(out, "pid<", ">"))
	if err != nil {
		t.Fatalf("output %q", out)
	}
	for {
		if sid, err := unix.Getsid(pid); err != nil {
			t.Fatal(err)
		} else if sid == pid {
			break
		}
	}
	if err := term.Close(); err != nil {
		t.Fatal(err)
	}
	waitDead(t, pid)
}

const setTermios = unix.TCSETS
