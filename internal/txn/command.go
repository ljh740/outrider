package txn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ljh740/outrider/internal/cmdline"
)

// Main 是 herdr-mods 和 herdr-prefs 共用的入口，返回退出码。
// 收到终止信号时取消 ctx，正在进行的写入先还原，再按信号退出。
func Main(tool string, run func(ctx context.Context, args []string) (int, error)) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, got := make(chan os.Signal, 1), make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		s := <-c
		got <- s
		cancel()
	}()
	code, err := run(ctx, os.Args[1:])
	var usage cmdline.UsageError
	switch {
	case errors.As(err, &usage):
		fmt.Fprintln(os.Stderr, strings.TrimRight(string(cmdline.Failure(err)), "\n"))
		code = 2
	case err != nil && err != error(Problem(textInterrupted)) && !errors.Is(err, context.Canceled):
		fmt.Fprint(os.Stderr, cmdline.Textf(textFailure, tool, err))
		code = 1
	}
	select {
	case s := <-got:
		return 128 + int(s.(syscall.Signal))
	default:
		return code
	}
}

// Execute 先由 plan 计算并显示改动，没有要做的事时返回 false。apply 为 false 时到此为止。
// 执行时在锁内重新计算，因此显示的就是实际执行的。
func (s *Store) Execute(apply bool, plan func() (bool, error), commit func() error) error {
	if apply {
		release, err := s.Lock()
		if err != nil {
			return err
		}
		defer release()
	}
	if err := s.EnsureIdle(); err != nil {
		return err
	}
	if todo, err := plan(); err != nil || !todo {
		return err
	}
	if !apply {
		fmt.Println(textPreview)
		return nil
	}
	return commit()
}

// Show 列出将要改动的文件。
func (s *Store) Show(changes []Change) {
	for _, c := range changes {
		verb := textUpdate
		switch {
		case c.Old == nil && c.New == nil:
			continue
		case c.Old == nil:
			verb = textAdd
		case c.New == nil:
			verb = textDelete
		}
		cmdline.Sayf("  %s  %s\n", verb, filepath.Join(s.Root, c.Path))
	}
}

// Rollback 撤销最近一次操作。
func (s *Store) Rollback(ctx context.Context, apply bool) error {
	var u *undoable
	return s.Execute(apply, func() (_ bool, err error) {
		if u, err = s.undoPlan(); err != nil {
			return false, err
		}
		cmdline.Sayf(textUndoing, u.Label)
		s.Show(u.changes)
		return true, nil
	}, func() error {
		if err := s.undo(ctx, u); err != nil {
			return err
		}
		fmt.Println(textUndone)
		return nil
	})
}

// RecoverCommand 还原被中断的操作，并说明结果。
func (s *Store) RecoverCommand(keepCurrent bool) error {
	release, err := s.Lock()
	if err != nil {
		return err
	}
	defer release()
	done, err := s.Recover(keepCurrent)
	if err != nil {
		return err
	}
	if done == nil {
		fmt.Println(textNothingToRecover)
		return nil
	}
	title := textRecovered
	if done.Committed {
		title = textCleaned
	}
	cmdline.Sayf(title, done.Label)
	for _, part := range []struct {
		title string
		names []string
	}{{textRestoredFile, done.Restored}, {textKeptFile, done.Kept}, {textLeftFile, done.Left}} {
		for _, name := range part.names {
			cmdline.Sayf("  %s  %s\n", part.title, name)
		}
	}
	return nil
}
