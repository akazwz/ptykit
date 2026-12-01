// Package ptykit starts programs attached to a pseudo-terminal on macOS,
// Linux, and Windows.
//
// It covers opening the terminal, reading and writing, resizing, waiting for
// exit, and killing the process tree. It does not interpret terminal control
// sequences and knows nothing about sessions, networks, or shells.
//
// # Process trees
//
// Close kills every process that still belongs to the terminal:
//
//   - On macOS and Linux, all processes in the program's session, whatever
//     process group they are in. A process that calls setsid leaves the session
//     and is not killed. macOS has no mechanism to contain such processes.
//   - On Linux, Command.Cgroup also covers processes that left the session.
//   - On Windows, all processes in a job object that does not allow breakaway.
//
// # Reading until the end
//
// Keep reading until Read returns io.EOF. A program blocks when nobody reads
// its output, and on macOS it can also block while exiting.
package ptykit
