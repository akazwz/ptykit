//go:build amd64 || arm64

package ptykit

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func platformHelper(mode string, args []string) bool {
	switch mode {
	case "reader":
		readerHelper()
		return true
	case "sink":
		sinkHelper(args)
		return true
	case "size":
		for {
			var info windows.ConsoleScreenBufferInfo
			if err := windows.GetConsoleScreenBufferInfo(windows.Handle(os.Stdout.Fd()), &info); err != nil {
				fmt.Println(err)
				os.Exit(1)
			}
			fmt.Printf("size<%d %d>\n", info.Window.Right-info.Window.Left+1, info.Window.Bottom-info.Window.Top+1)
			time.Sleep(100 * time.Millisecond)
		}
	default:
		return false
	}
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}

func openHandles(t *testing.T) int {
	t.Helper()
	var n uint32
	r, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount").Call(
		uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		t.Fatal(err)
	}
	return int(n)
}

func TestSize(t *testing.T) {
	c := helperCommand(t, "size")
	c.Size = Size{Cols: 101, Rows: 33}
	term := mustStart(t, c)
	readUntil(t, term, "size<101 33>")
	if err := term.Resize(Size{Cols: 60, Rows: 20}); err != nil {
		t.Fatal(err)
	}
	readUntil(t, term, "size<60 20>")
}

func TestDefaultSize(t *testing.T) {
	readUntil(t, mustStart(t, helperCommand(t, "size")), "size<80 24>")
}

func TestUsesBundledHost(t *testing.T) {
	term := mustStart(t, helperCommand(t, "sleep"))
	readUntil(t, term, "ready")
	if len(hostProcesses(t)) == 0 {
		t.Error("no OpenConsole.exe child process")
	}
}

// hostProcesses returns the process IDs of this process's OpenConsole.exe
// children.
func hostProcesses(t *testing.T) map[uint32]bool {
	t.Helper()
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snap)
	hosts := map[uint32]bool{}
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ParentProcessID == uint32(os.Getpid()) &&
			strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), "OpenConsole.exe") {
			hosts[e.ProcessID] = true
		}
	}
	return hosts
}

func TestWriteBlocks(t *testing.T) {
	term := mustStart(t, helperCommand(t, "flood"))
	// Nobody reads output, so the console host eventually stops reading input.
	data := bytes.Repeat([]byte("x"), 64<<20)
	if err := term.SetWriteDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	n, err := term.Write(data)
	if !errors.Is(err, os.ErrDeadlineExceeded) || n == len(data) {
		t.Fatalf("Write = %d, %v; want a deadline error", n, err)
	}
	if err := term.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() { _, err := term.Write(data); errc <- err }()
	time.Sleep(300 * time.Millisecond)
	within(t, 10*time.Second, "Close", func() { term.Close() })
	within(t, 5*time.Second, "Write", func() { <-errc })
}

func TestWriteAvailableDoesNotWait(t *testing.T) {
	// Nobody reads output, so the console host eventually stops reading input.
	term := mustStart(t, helperCommand(t, "flood"))
	writeAvailableUntilFull(t, term)
}

func TestCgroupUnsupported(t *testing.T) {
	c := helperCommand(t, "exit", "0")
	c.Cgroup = t.TempDir()
	term, err := Start(c)
	if err == nil {
		term.Close()
		t.Fatal("no error")
	}
	var se *StartError
	if !errors.As(err, &se) || se.Stage != StageConfig || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("error %v", err)
	}
}

func TestBatchFile(t *testing.T) {
	bat := filepath.Join(t.TempDir(), "x.bat")
	if err := os.WriteFile(bat, []byte("@echo batch<%1>\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Start(Command{Path: bat, Args: []string{bat, "a"}})
	var se *StartError
	if !errors.As(err, &se) || se.Stage != StageConfig {
		t.Errorf("error %v", err)
	}
	cmdExe := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	out := readAll(t, mustStart(t, Command{Path: cmdExe, CommandLine: `cmd.exe /d /s /c ""` + bat + `" a"`}))
	if !strings.Contains(out, "batch<a>") {
		t.Errorf("output %q", out)
	}
}

func TestPowerShell(t *testing.T) {
	ps := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	// Use a bare expression instead of Write-Output: Write-Output is in a
	// module, and searching PSModulePath on GitHub's Windows arm64 runners
	// scans the preinstalled Az modules for over 20 s.
	term := mustStart(t, Command{Path: ps, Args: []string{ps, "-NoProfile", "-Command", "'a'+'b'; exit 7"}})
	if out := readAll(t, term); !strings.Contains(out, "ab") {
		t.Errorf("output %q", out)
	}
	if st, err := term.Wait(); err != nil || st.Code != 7 {
		t.Errorf("Wait = %v, %v", st, err)
	}
}

func TestEnsureFile(t *testing.T) {
	dir := t.TempDir()
	f := conptyFile{"f.bin", conptyDLL.data, conptyDLL.sha256}
	path := filepath.Join(dir, f.name)
	if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			file, err := ensureFile(dir, f)
			if err != nil {
				t.Error(err)
				return
			}
			defer file.Close()
			if err := os.WriteFile(path, []byte("x"), 0o600); err == nil {
				t.Error("file can be changed while it is held")
			}
			if err := os.Remove(path); err == nil {
				t.Error("file can be removed while it is held")
			}
			file.Seek(0, io.SeekStart)
			if b, err := io.ReadAll(file); err != nil || string(b) != f.data {
				t.Errorf("wrong content, %v", err)
			}
		})
	}
	wg.Wait()
	left, _ := filepath.Glob(filepath.Join(dir, "tmp-*"))
	if len(left) > 0 {
		t.Errorf("temporary files left: %q", left)
	}
}

func TestEnvBlock(t *testing.T) {
	b := envBlock([]string{"_X=4", "Z=5", "A=1", "b=3", "a=2", "=C:=C:\\"})
	if b[len(b)-1] != 0 || b[len(b)-2] != 0 {
		t.Error("block is not terminated")
	}
	s := windows.UTF16ToString(b)
	if s == "" {
		t.Error("empty block")
	}
	var all []string
	for i := 0; b[i] != 0; i += len(windows.StringToUTF16(all[len(all)-1])) {
		all = append(all, windows.UTF16ToString(b[i:]))
	}
	joined := strings.Join(all, "\n")
	if strings.Contains(joined, "A=1") || !strings.Contains(joined, "a=2") ||
		!strings.Contains(strings.ToLower(joined), "systemroot=") {
		t.Errorf("block %q", all)
	}
	wantOrder := []string{"=C:=C:\\", "a=2", "b=3", "Z=5", "_X=4"}
	prev := -1
	for _, want := range wantOrder {
		idx := -1
		for i, kv := range all {
			if kv == want {
				idx = i
				break
			}
		}
		if idx <= prev {
			t.Fatalf("entries out of order: %q", all)
		}
		prev = idx
	}
}

// sinkHelper reads args[0] bytes of input raw, then prints their SHA-256.
func sinkHelper(args []string) {
	want, _ := strconv.Atoi(args[0])
	in := windows.Handle(os.Stdin.Fd())
	if err := windows.SetConsoleMode(in, windows.ENABLE_VIRTUAL_TERMINAL_INPUT); err != nil {
		fmt.Println("mode:", err)
		os.Exit(1)
	}
	fmt.Println("ready")
	h := sha256.New()
	buf := make([]byte, 4096)
	total := 0
	for total < want {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			fmt.Println("read:", err)
			os.Exit(1)
		}
		h.Write(buf[:n])
		total += n
		fmt.Printf("have %d\n", total)
	}
	fmt.Printf("sum<%x> n<%d>\n", h.Sum(nil), total)
	time.Sleep(time.Hour)
}

// What WriteAvailable says it wrote is what the program gets: a paste larger
// than the pipe has room for, offered again and again as a host that relays input does, arrives
// once. A write cancelled once it did not complete at once reports nothing
// written though the console host may have taken it in, and what is offered
// again arrives twice (the program's sum differed every time).
func TestWriteAvailableWritesWhatItSays(t *testing.T) {
	const size = 4 << 20
	term := mustStart(t, helperCommand(t, "sink", strconv.Itoa(size)))
	readUntil(t, term, "ready")
	data := make([]byte, size)
	for i := range data {
		data[i] = "abcdefghijklmnopqrstuvwxyz0123456789"[(i*7+i/97)%36]
	}
	want := fmt.Sprintf("sum<%x>", sha256.Sum256(data))
	done := make(chan error, 1)
	var calls, partial atomic.Int64
	go func() {
		rest := data
		for len(rest) > 0 {
			n, err := term.WriteAvailable(rest)
			calls.Add(1)
			if n > 0 && n < len(rest) {
				partial.Add(1)
			}
			rest = rest[n:]
			if err != nil {
				done <- err
				return
			}
			if n == 0 {
				time.Sleep(time.Duration(rand.IntN(500)) * time.Microsecond)
			}
		}
		done <- nil
	}()
	var out []byte
	buf := make([]byte, 64<<10)
	deadline := time.Now().Add(60 * time.Second)
	for !bytes.Contains(out, []byte("sum<")) || !bytes.Contains(out[bytes.Index(out, []byte("sum<")):], []byte("\n")) {
		if time.Now().After(deadline) {
			t.Fatalf("no sum after %d calls; output ends %q", calls.Load(), out[max(0, len(out)-300):])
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
		t.Fatalf("the program got %s, want %s; %d calls, %d partial", out[at:at+bytes.IndexByte(out[at:], '\n')], want, calls.Load(), partial.Load())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	t.Logf("%d calls, %d partial", calls.Load(), partial.Load())
}
