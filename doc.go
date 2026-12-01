// Package ptykit starts programs attached to a pseudo-terminal on macOS,
// Linux, and Windows.
//
// It covers opening the terminal, reading and writing, resizing, waiting for
// exit, and killing the whole process tree. It does not interpret terminal
// control sequences and knows nothing about sessions, networks, or shells.
package ptykit
