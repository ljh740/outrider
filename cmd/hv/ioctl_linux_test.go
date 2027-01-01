package main

import "golang.org/x/sys/unix"

const getTermios, setTermios = unix.TCGETS, unix.TCSETS

// unread 查询管道中还没有读走的字节数。
const unread = unix.TIOCINQ
