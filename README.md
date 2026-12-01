# ptykit

A pure Go library that starts programs attached to a pseudo-terminal on macOS,
Linux, and Windows.

**Status: tested on macOS. Not yet run on Linux or Windows.**

## Scope

- Open a terminal and start a program in it
- Read, write, and resize
- Wait for exit and get the exit code
- Kill the process tree
- Interrupt blocked reads and writes, with deadlines or by closing
- Read what is available without waiting

Terminal emulation, snapshots, sessions, networking, and shell selection are
out of scope and belong in the layers above.

## Usage

```go
term, err := ptykit.Start(ptykit.Command{
	Path: "/bin/zsh",
	Args: []string{"-zsh"},
	Size: ptykit.Size{Cols: 120, Rows: 40},
})
if err != nil {
	return err
}
defer term.Close()

go io.Copy(os.Stdout, term)
term.Write([]byte("ls\r"))
term.Resize(ptykit.Size{Cols: 80, Rows: 24})
status, err := term.Wait()
```

## Platforms

| Platform | Terminal | Process tree |
| --- | --- | --- |
| macOS | System PTY | Session |
| Linux | System PTY | Session, and optionally a cgroup |
| Windows 10 22H2, Windows 11 | Bundled Microsoft ConPTY | Job Object |

On macOS and Linux, closing kills every process in the program's session,
whatever its process group. A process that starts a session of its own is not
killed, except in a cgroup.

On Windows, ptykit embeds `conpty.dll` and `OpenConsole.exe` from Microsoft's
MIT-licensed `Microsoft.Windows.Console.ConPTY` package. Builds for other
platforms do not contain these files. See [conpty](conpty/README.md).
