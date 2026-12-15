//go:build !darwin && !linux && !(windows && (amd64 || arm64))

package ptykit

import "errors"

// held is a Process. A Windows terminal held by one process and read and
// written by another (the ConPTY's pipes duplicated into it, the pseudo
// console's handle kept by its parent for Resize) is yet to be built.
type held struct {
	done    chan struct{}
	status  ExitStatus
	waitErr error
}

func startHeld(Command) (*held, error) {
	return nil, &StartError{Stage: StageTerminal, Err: errors.ErrUnsupported}
}

func (*held) pid() int                    { return 0 }
func (*held) resize(Size) error           { return errors.ErrUnsupported }
func (*held) control(func(uintptr)) error { return errors.ErrUnsupported }
func (*held) close() error                { return errors.ErrUnsupported }

func newMaster(uintptr) (*terminal, error) { return nil, errors.ErrUnsupported }

func (*terminal) size() (Size, error) { return Size{}, errors.ErrUnsupported }

func (*terminal) echoes() (bool, error) { return false, errors.ErrUnsupported }
