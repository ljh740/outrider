package askhuman

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// 入口独占客户端的 stdio。可恢复的子进程只接收完整帧，退出时绝不重放工具请求。
type worker struct {
	cmd     *exec.Cmd
	input   io.WriteCloser
	replies chan []byte
	done    chan error
}

func startWorker(cmd *exec.Cmd) (*worker, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	w := &worker{cmd, in, make(chan []byte, 1), make(chan error, 1)}
	go func() {
		r := bufio.NewReader(out)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				break
			}
			w.replies <- line
		}
		w.done <- cmd.Wait()
		close(w.replies)
	}()
	return w, nil
}

func (w *worker) stop() {
	w.input.Close()
	select {
	case <-w.done:
	case <-time.After(40 * time.Second):
		_ = w.cmd.Process.Kill()
		<-w.done
	}
}

type frame struct {
	data []byte
	err  error
}

// 仅持久化分类、进程号和时间。终端文本、异常正文和请求参数一律不写。
func (e *Env) lifecycle(event string, pid int) {
	dir := filepath.Dir(e.watchPath())
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "lifecycle.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s client=%d front=%d worker=%d event=%s\n", time.Now().Format(time.RFC3339), os.Getppid(), os.Getpid(), pid, event)
}

func (e *Env) Supervise() int {
	if err := e.RequireTelegram(); err != nil {
		e.printJSON(errorOut{"error", err.Error()})
		fmt.Fprintln(e.Stderr, err)
		return ExitError
	}
	return e.supervise(func() *exec.Cmd {
		cmd := exec.Command(e.Exe, "mcp-worker")
		cmd.Stderr = e.Stderr
		return cmd
	})
}

func (e *Env) supervise(command func() *exec.Cmd) int {
	requests := make(chan frame)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		r := bufio.NewReader(e.Stdin)
		for {
			line, err := r.ReadBytes('\n')
			select {
			case requests <- frame{line, err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var init []byte
	var ready bool
	var w *worker
	var binding *Snapshot
	var retry <-chan time.Time
	delay := time.Second
	defer func() {
		if w != nil {
			w.stop()
		}
	}()
	// 仅重建协议握手。进程异常时，不将新会话接到旧客户端。
	spawn := func() bool {
		if e.hcMode() {
			snap, err := e.agentSnapshot()
			if binding != nil && (err != nil || !sameBinding(binding.asMap(), snap.asMap())) {
				return false
			}
			if err == nil {
				binding = &snap
			}
		}
		next, err := startWorker(command())
		if err != nil {
			return false
		}
		w = next
		if init != nil {
			if _, err = w.input.Write(init); err != nil {
				return true
			}
			reply, ok := <-w.replies
			if !ok {
				return true
			}
			var v struct{ Result json.RawMessage }
			if json.Unmarshal(reply, &v) != nil || len(v.Result) == 0 {
				w.stop()
				w = nil
				return false
			}
			if ready {
				if _, err = io.WriteString(w.input, "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n"); err != nil {
					return true
				}
			}
		}
		return true
	}
	if !spawn() {
		fmt.Fprintln(e.Stderr, "ask-human: 无法启动 MCP 工作进程")
		return ExitError
	}
	started := time.Now()
	var pending json.RawMessage
	var handshake []byte
	for {
		var replies <-chan []byte
		inputs := requests
		if w != nil {
			replies = w.replies
		}
		if pending != nil {
			inputs = nil
		}
		select {
		case <-retry:
			retry = nil
			if !spawn() {
				delay = min(delay*2, 30*time.Second)
				retry = time.After(delay)
				continue
			}
			started = time.Now()
			e.lifecycle("restart", w.cmd.Process.Pid)
			fmt.Fprintln(e.Stderr, "ask-human: MCP 工作进程已重启")
		case line, ok := <-replies:
			if !ok {
				err := <-w.done
				event := "worker_exit"
				if state := w.cmd.ProcessState; state != nil {
					event = fmt.Sprintf("exit_%d", state.ExitCode())
					if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
						event = fmt.Sprintf("signal_%d", status.Signal())
					}
				}
				e.lifecycle(event, w.cmd.Process.Pid)
				w.input.Close()
				fmt.Fprintf(e.Stderr, "ask-human: MCP 工作进程意外退出 pid=%d 原因=%v，禁止重放工具请求\n", w.cmd.Process.Pid, err)
				w = nil
				if pending != nil {
					if !e.unavailable(pending) {
						return ExitError
					}
					pending = nil
					handshake = nil
				}
				if time.Since(started) > time.Minute {
					delay = time.Second
				}
				retry = time.After(delay)
				delay = min(30*time.Second, 2*delay)
				continue
			}
			if handshake != nil {
				var v struct{ Result json.RawMessage }
				if json.Unmarshal(line, &v) == nil && len(v.Result) > 0 {
					init = handshake
				}
				handshake = nil
			}
			pending = nil
			if _, err := e.Stdout.Write(line); err != nil {
				e.lifecycle("stdout_error", 0)
				fmt.Fprintf(e.Stderr, "ask-human: 客户端输出失败 (%T)\n", err)
				return ExitError
			}
		case f := <-inputs:
			if f.err != nil {
				if !errors.Is(f.err, io.EOF) {
					e.lifecycle("stdin_error", 0)
					fmt.Fprintf(e.Stderr, "ask-human: 客户端输入失败 (%T)\n", f.err)
					return ExitError
				}
				if len(bytes.TrimSpace(f.data)) != 0 {
					e.lifecycle("partial_eof", 0)
					fmt.Fprintln(e.Stderr, "ask-human: 客户端半帧断开")
					return ExitError
				}
				e.lifecycle("client_eof", 0)
				return 0
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(f.data, &fields) != nil || fields == nil {
				fields = map[string]json.RawMessage{"id": json.RawMessage("null")}
			}
			id := fields["id"]
			var method string
			_ = json.Unmarshal(fields["method"], &method)
			if w == nil {
				if method == "notifications/initialized" && id == nil && init != nil {
					ready = true
				}
				if id != nil && !e.unavailable(id) {
					return ExitError
				}
				continue
			}
			pending = id
			if method == "initialize" && id != nil {
				// 只保存白名单字段，不缓存客户端凭据、工具参数或原始帧。
				var params struct {
					ProtocolVersion string `json:"protocolVersion"`
				}
				_ = json.Unmarshal(fields["params"], &params)
				handshake = append(marshal(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": params}), '\n')
			}
			if method == "notifications/initialized" && id == nil && init != nil {
				ready = true
			}
			if _, err := w.input.Write(f.data); err != nil {
				fmt.Fprintf(e.Stderr, "ask-human: 工作进程输入失败 (%T)\n", err)
			}
		}
	}
}

func (e *Env) unavailable(id json.RawMessage) bool {
	data := map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": "MCP 接入中断，结果未知。请核实原请求，不自动重试。"}}
	_, err := e.Stdout.Write(append(marshal(data), '\n'))
	return err == nil
}
