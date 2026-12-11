//go:build !darwin && !linux && !(windows && (amd64 || arm64))

package ptykit

import (
	"errors"
	"time"
)

type terminal struct {
	done    chan struct{}
	status  ExitStatus
	waitErr error
}

func start(Command) (*terminal, error) {
	return nil, &StartError{Stage: StageTerminal, Err: errors.ErrUnsupported}
}

func (*terminal) read([]byte) (int, error)           { return 0, errors.ErrUnsupported }
func (*terminal) readAvailable([]byte) (int, error)  { return 0, errors.ErrUnsupported }
func (*terminal) write([]byte) (int, error)          { return 0, errors.ErrUnsupported }
func (*terminal) writeAvailable([]byte) (int, error) { return 0, errors.ErrUnsupported }
func (*terminal) setReadDeadline(time.Time) error    { return errors.ErrUnsupported }
func (*terminal) setWriteDeadline(time.Time) error   { return errors.ErrUnsupported }
func (*terminal) resize(s Size) error {
	if err := s.validate(); err != nil {
		return err
	}
	return errors.ErrUnsupported
}
func (*terminal) pid() int     { return 0 }
func (*terminal) close() error { return errors.ErrUnsupported }
