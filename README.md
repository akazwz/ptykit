# ptykit

A pure Go library that starts programs attached to a pseudo-terminal on macOS,
Linux, and Windows.

**Status: design stage, not usable yet.**

## Scope

- Open a terminal and start a program in it
- Read, write, and resize
- Wait for exit and get the exit code
- Kill the process tree

Terminal emulation, snapshots, sessions, networking, and shell selection are
out of scope and belong in the layers above.

## Platforms

| Platform | Terminal | Process tree |
| --- | --- | --- |
| macOS | System PTY | Process group |
| Linux | System PTY | Process group |
| Windows 10 22H2, Windows 11 | Bundled Microsoft ConPTY | Job Object |

On macOS and Linux, a program that leaves its process group is not killed with
it.

On Windows, ptykit embeds `conpty.dll` and `OpenConsole.exe` from Microsoft's
MIT-licensed `Microsoft.Windows.Console.ConPTY` package. Builds for other
platforms do not contain these files.
