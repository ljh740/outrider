package main

import "golang.org/x/sys/unix"

const getTermios, setTermios = unix.TIOCGETA, unix.TIOCSETA

// unread 查询管道中还没有读走的字节数。
const unread = 0x4004667f // FIONREAD
