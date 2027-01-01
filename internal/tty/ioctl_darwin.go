package tty

import "golang.org/x/sys/unix"

const getTermios, setTermiosFlush = unix.TIOCGETA, unix.TIOCSETAF
