package ptykit

import "golang.org/x/sys/unix"

func sysRead(fd int, p []byte) (int, error) { return unix.Read(fd, p) }

func setWinsize(fd int, s Size) error {
	return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{
		Row: s.Rows, Col: s.Cols, Xpixel: s.XPixel, Ypixel: s.YPixel,
	})
}
