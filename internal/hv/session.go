package hv

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// activity 报告连接状态，并在本机 Tab 处于后台且空闲到期时脱离。
type activity struct {
	file    string // 供菜单和 hv list 读取的状态文件，为空时不报告
	address string
	hidden  func() (bool, error) // 当前 Tab 是否在后台，为空时不自动脱离
	idle    time.Duration
	since   time.Time
	next    time.Time
}

// bridgeState 是状态文件的内容：状态、远端终端和代理的进程号。
type bridgeState struct {
	State   string `json:"state"`
	Address string `json:"address"`
	PID     int    `json:"pid"`
}

func (s *activity) notify(state, address string) {
	if s != nil && s.file != "" {
		replace(s.file, bridgeState{state, address, os.Getpid()})
	}
}

func (s *activity) ready() { s.notify(stateConnected, s.address) }

func (s *activity) tick(typed bool) error {
	if s.idle <= 0 || s.hidden == nil {
		return nil
	}
	now := time.Now()
	if typed {
		s.since = time.Time{}
	}
	if now.Before(s.next) {
		return nil
	}
	s.next = now.Add(time.Second)
	hidden, err := s.hidden()
	switch {
	case err != nil && final(err):
		return err
	case err != nil || !hidden: // 无法确认时保持连接
		s.since = time.Time{}
	case s.since.IsZero():
		s.since = now
	case now.Sub(s.since) >= s.idle:
		return errIdle
	}
	return nil
}

// exclusive 保证本机对同一个远端终端只有一个交互连接。已有连接时切换到它所在的 Tab。
func (a *app) exclusive(r row, local string) (unlock func(), err error) {
	if err := os.MkdirAll(a.state(), 0o700); err != nil {
		return nil, err
	}
	target := r.Target
	if target == "" {
		target = r.Token
	}
	name := filepath.Join(a.state(), digest(target)+".lock")
	f, err := tryLock(name, syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	if f == nil {
		holder, _ := os.ReadFile(name)
		if len(holder) > 0 {
			found, err := a.focusTerminal(string(holder))
			if err != nil {
				return nil, err
			}
			if found {
				return nil, errors.New(textSwitched)
			}
		}
		return nil, errors.New(textAlreadyOpen)
	}
	f.Truncate(0)
	io.WriteString(f, local)
	return func() { f.Close() }, nil
}

// visit 接入终端，直到用户脱离。短暂断网时重连，每次都重新核对身份，期间的按键不会发送。
func (a *app) visit(host, origin string, r row, observe bool, act *activity) error {
	act.address = r.Address
	if !observe {
		again, err := a.interactive(host, origin, r, act)
		if err != nil || !again {
			return err
		}
	}
	_, err := a.reconnecting(host, origin, r, true, act)
	return err
}

// interactive 持有写入锁进行交互。返回真表示用户选择转为旁观，此时锁已释放。
func (a *app) interactive(host, origin string, r row, act *activity) (watch bool, err error) {
	unlock, err := a.exclusive(r, owner())
	if err != nil {
		return false, err
	}
	defer unlock()
	for {
		menuWanted, err := a.reconnecting(host, origin, r, false, act)
		if err != nil || !menuWanted {
			return false, err
		}
		act.notify(stateDetached, "")
		choice, err := a.fullMenu(menu{title: host + " / " + r.Address, note: textSessionNote,
			options: []option{{textSessionBack, "back"}, {textSessionResume, "resume"}, {textSessionWatch, "watch"}}})
		if err != nil {
			return false, err
		}
		if choice != "resume" {
			return choice == "watch", nil
		}
	}
}

func (a *app) reconnecting(host, origin string, r row, observe bool, act *activity) (menuWanted bool, err error) {
	for delay := time.Second; ; delay *= 2 {
		act.notify(stateConnecting, r.Address)
		menuWanted, err = a.attach(host, origin, r, observe, act)
		if !errors.As(err, new(networkError)) || delay > 4*time.Second {
			return menuWanted, err
		}
		act.notify(stateReconnecting, r.Address)
		fmt.Printf(textReconnect, delay/time.Second)
		ready, err := a.wait(delay, []int{0})
		if err != nil {
			return false, err
		}
		if ready.Read(0) {
			unix.Read(0, make([]byte, 4096))
			return false, nil
		}
	}
}
