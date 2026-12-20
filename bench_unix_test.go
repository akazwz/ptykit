//go:build darwin || linux

package ptykit

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// counters are what a benchmark cost this process beyond wall time.
type counters struct {
	syscalls, mach, csw int64 // -1 when the system does not count them
}

// meter reports per-op CPU time, system calls and context switches of this
// process. The program in the terminal is another process and is not counted.
type meter struct {
	cpu time.Duration
	c   counters
}

func cpuTime() time.Duration {
	var ru unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func startMeter() meter { return meter{cpu: cpuTime(), c: processCounters()} }

func (m meter) report(b *testing.B) {
	b.StopTimer()
	cpu, c := cpuTime(), processCounters()
	n := float64(b.N)
	b.ReportMetric(float64(cpu-m.cpu)/n, "cpu-ns/op")
	if c.syscalls >= 0 {
		b.ReportMetric(float64(c.syscalls-m.c.syscalls)/n, "sys/op")
		b.ReportMetric(float64(c.mach-m.c.mach)/n, "mach/op")
	}
	if c.csw >= 0 {
		b.ReportMetric(float64(c.csw-m.c.csw)/n, "csw/op")
	}
}

// benchHelper runs the programs the benchmarks start in the terminal. They
// read and write with helperRead and helperWrite, the package's own sysRead
// and sysWrite: system calls made directly on Linux and libc called directly
// on macOS, as the Rust benchmarks' programs call libc. Through unix.Read and
// unix.Write each also costs Go's syscall bookkeeping in the program: on
// Linux in ReadLines that was 3-5% of the time per line, which the benchmark
// showed as the reader's, and in Echo about 0.15 µs of the round trip. A call
// that blocks this way keeps the program's P, and the program has nothing
// else to run.
func benchHelper(mode string, args []string) {
	switch mode {
	case "pump":
		// pump SIZE COUNT: after a line of input, writes COUNT lines of SIZE
		// bytes, one write each, as seq or a program printing lines does.
		size, _ := strconv.Atoi(args[0])
		count, _ := strconv.Atoi(args[1])
		line := bytes.Repeat([]byte{'x'}, size)
		line[size-1] = '\n'
		os.Stdout.WriteString("ready\n")
		var go_ [64]byte
		helperRead(0, go_[:])
		for range count {
			for p := line; len(p) > 0; {
				n, err := helperWrite(1, p)
				if err == unix.EINTR || err == unix.EAGAIN {
					continue
				}
				if err != nil {
					os.Exit(1)
				}
				p = p[n:]
			}
		}
	case "echo-raw":
		// Writes back what it reads, at once, with the terminal raw.
		makeRaw(0)
		os.Stdout.WriteString("ready")
		var buf [4096]byte
		for {
			n, err := helperRead(0, buf[:])
			if err == unix.EINTR {
				continue
			}
			if err != nil || n == 0 {
				os.Exit(0)
			}
			helperWrite(1, buf[:n])
		}
	case "still":
		// Waits without handling SIGWINCH, like most programs and the
		// benchmarks' helper in Rust. Go installs a handler for every
		// signal, which would make the kernel deliver each resize's
		// SIGWINCH and the benchmark measure that: about 900 ns of 1.4 µs
		// on Linux. Ignored, the signal is dropped as it is sent.
		signal.Ignore(unix.SIGWINCH)
		os.Stdout.WriteString("ready\n")
		time.Sleep(time.Hour)
	case "sink":
		// Reads its input and discards it, with the terminal raw.
		makeRaw(0)
		os.Stdout.WriteString("ready")
		var buf [4096]byte
		for {
			n, err := helperRead(0, buf[:])
			if err == unix.EINTR {
				continue
			}
			if err != nil || n == 0 {
				os.Exit(0)
			}
		}
	}
}

// startPump starts a pump writing count lines of size bytes, and returns once
// it is waiting for the go-ahead.
func startPump(b *testing.B, size, count int) *Terminal {
	term := mustStart(b, helperCommand(b, "pump", strconv.Itoa(size), strconv.Itoa(count)))
	readUntil(b, term, "ready\r\n")
	return term
}

// drainLoop reads until EOF the way a host's output pump does: a Read that may wait,
// then, if avail, ReadAvailable for whatever else has arrived. work is spent
// on each chunk, as the pump spends it passing a chunk on. It returns the
// bytes, the reads that returned output, and the chunks handed on.
func drainLoop(b *testing.B, term *Terminal, avail bool, work time.Duration) (total, reads, chunks int) {
	buf := make([]byte, 32*1024)
	for {
		n, err := term.Read(buf)
		if n > 0 {
			reads++
		}
		for avail && err == nil && n > 0 && n < len(buf) {
			m, aerr := term.ReadAvailable(buf[n:])
			if m == 0 || aerr != nil {
				break
			}
			reads++
			n += m
		}
		if n > 0 {
			chunks++
			total += n
			for start := time.Now(); time.Since(start) < work; {
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				b.Fatal(err)
			}
			return total, reads, chunks
		}
	}
}

func benchPump(b *testing.B, size int, avail bool, work time.Duration) {
	term := startPump(b, size, b.N)
	b.SetBytes(int64(size))
	b.ReportAllocs()
	b.ResetTimer()
	m := startMeter()
	if _, err := term.Write([]byte("go\n")); err != nil {
		b.Fatal(err)
	}
	total, reads, chunks := drainLoop(b, term, avail, work)
	m.report(b)
	// Output processing turns each \n into \r\n.
	if want := b.N * (size + 1); total < want {
		b.Fatalf("read %d bytes, want %d", total, want)
	}
	b.ReportMetric(float64(total)/float64(max(reads, 1)), "B/read")
	b.ReportMetric(float64(total)/float64(max(chunks, 1)), "B/chunk")
}

// BenchmarkReadLines is a host relay's read loop under seq: one 15-byte write
// at a time. An op is one line.
func BenchmarkReadLines(b *testing.B) { benchPump(b, 15, true, 0) }

// BenchmarkReadLinesNoAvail is the same with Read alone.
func BenchmarkReadLinesNoAvail(b *testing.B) { benchPump(b, 15, false, 0) }

// BenchmarkReadLinesWork spends 2 µs on each chunk, about what passing it on
// costs the relay.
func BenchmarkReadLinesWork(b *testing.B) { benchPump(b, 15, true, 2*time.Microsecond) }

// BenchmarkReadLinesWorkNoAvail is the same with Read alone.
func BenchmarkReadLinesWorkNoAvail(b *testing.B) { benchPump(b, 15, false, 2*time.Microsecond) }

// BenchmarkReadBulk is cat of a large file: 64 KiB writes.
func BenchmarkReadBulk(b *testing.B) { benchPump(b, 64*1024, true, 0) }

// BenchmarkEcho is a keystroke's round trip: write one byte, read it back
// from a program that echoes it.
func BenchmarkEcho(b *testing.B) {
	term := mustStart(b, helperCommand(b, "echo-raw"))
	readUntil(b, term, "ready")
	key, buf := []byte{'k'}, make([]byte, 4096)
	b.ReportAllocs()
	b.ResetTimer()
	m := startMeter()
	for range b.N {
		if _, err := term.Write(key); err != nil {
			b.Fatal(err)
		}
		for got := 0; got < 1; {
			n, err := term.Read(buf)
			if err != nil {
				b.Fatal(err)
			}
			got += n
		}
	}
	m.report(b)
}

// BenchmarkEchoGoroutines is a keystroke's round trip through a host that serves terminals over a socket:
// the daemon at the other end of a socket, a goroutine taking input off the
// socket, and one reading the terminal and writing its output to the socket.
// The input goroutine must never wait for the program: it writes what the
// terminal takes at once (WriteAvailable) and leaves only the rest to a
// writer goroutine, so a keystroke wakes no other goroutine on its way in,
// as in Rust's benchmark.
func BenchmarkEchoGoroutines(b *testing.B) {
	term := mustStart(b, helperCommand(b, "echo-raw"))
	readUntil(b, term, "ready")
	daemon, conn := socketPair(b)
	defer daemon.Close()
	defer conn.Close()
	// Bytes left to the writer goroutine: what comes later goes after them.
	var waiting atomic.Int64
	rest := make(chan []byte, 64)
	go func() {
		for p := range rest {
			if _, err := term.Write(p); err != nil {
				return
			}
			waiting.Add(-int64(len(p)))
		}
	}()
	go func() {
		defer close(rest)
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			input := buf[:n]
			if waiting.Load() == 0 {
				w, err := term.WriteAvailable(input)
				if err != nil {
					return
				}
				input = input[w:]
			}
			if len(input) > 0 {
				waiting.Add(int64(len(input)))
				rest <- bytes.Clone(input)
			}
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := term.Read(buf)
			if err != nil {
				return
			}
			if _, err := conn.Write(buf[:n]); err != nil {
				return
			}
		}
	}()
	key, buf := []byte{'k'}, make([]byte, 4096)
	b.ResetTimer()
	m := startMeter()
	for range b.N {
		if _, err := daemon.Write(key); err != nil {
			b.Fatal(err)
		}
		for got := 0; got < 1; {
			n, err := daemon.Read(buf)
			if err != nil {
				b.Fatal(err)
			}
			got += n
		}
	}
	m.report(b)
}

// socketPair returns the two ends of a connected Unix socket, in the
// netpoller as a relay's connection to the daemon is.
func socketPair(b *testing.B) (net.Conn, net.Conn) {
	// macOS has no SOCK_CLOEXEC: as the net package there, hold ForkLock so
	// that no program starts with the descriptors before they are marked.
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		b.Fatal(err)
	}
	var conns [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socket")
		c, err := net.FileConn(f) // a duplicate of f's descriptor
		f.Close()
		if err != nil {
			b.Fatal(err)
		}
		conns[i] = c
	}
	return conns[0], conns[1]
}

// BenchmarkWriteKey is writing one keystroke to a program that reads it.
func BenchmarkWriteKey(b *testing.B) {
	term := mustStart(b, helperCommand(b, "sink"))
	readUntil(b, term, "ready")
	key := []byte{'k'}
	b.ResetTimer()
	m := startMeter()
	for range b.N {
		if _, err := term.Write(key); err != nil {
			b.Fatal(err)
		}
	}
	m.report(b)
}

// BenchmarkReadAvailableEmpty is ReadAvailable when nothing has arrived, the
// call that ends every drain in a relay.
func BenchmarkReadAvailableEmpty(b *testing.B) {
	term := mustStart(b, helperCommand(b, "sleep"))
	readUntil(b, term, "ready\r\n")
	buf := make([]byte, 32*1024)
	b.ReportAllocs()
	b.ResetTimer()
	m := startMeter()
	for range b.N {
		if n, err := term.ReadAvailable(buf); n != 0 || err != nil {
			b.Fatal(n, err)
		}
	}
	m.report(b)
}

// BenchmarkSetReadDeadline is a relay pausing and resuming its reader: an op
// sets a deadline of now and clears it.
func BenchmarkSetReadDeadline(b *testing.B) {
	term := mustStart(b, helperCommand(b, "sleep"))
	readUntil(b, term, "ready\r\n")
	b.ReportAllocs()
	b.ResetTimer()
	m := startMeter()
	for range b.N {
		term.SetReadDeadline(time.Now())
		term.SetReadDeadline(time.Time{})
	}
	m.report(b)
}

// BenchmarkResize alternates between two sizes, with a program in the
// terminal that does not handle SIGWINCH.
func BenchmarkResize(b *testing.B) {
	term := mustStart(b, helperCommand(b, "still"))
	readUntil(b, term, "ready\r\n")
	sizes := [2]Size{{Cols: 80, Rows: 24}, {Cols: 120, Rows: 40}}
	b.ReportAllocs()
	b.ResetTimer()
	m := startMeter()
	for i := range b.N {
		if err := term.Resize(sizes[i&1]); err != nil {
			b.Fatal(err)
		}
	}
	m.report(b)
}
