package ptykit

import "golang.org/x/sys/unix"

func makeRaw(fd int) {
	tio, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		panic(err)
	}
	tio.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG
	tio.Iflag &^= unix.ICRNL | unix.IXON | unix.IMAXBEL
	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, tio); err != nil {
		panic(err)
	}
}

const setTermios = unix.TIOCSETA
