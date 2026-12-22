package pisandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"nice-wiki/libs/platform"
)

// Hooks 是父进程处理子进程请求和进度的回调。Invoke 经模型网关执行一次模型请求。
type Hooks struct {
	Invoke    func(ctx context.Context, request ModelRequest) (platform.ModelOutput, error)
	ToolStart func(ctx context.Context, tool ToolEvent)
	ToolEnd   func(ctx context.Context, tool ToolEvent)
}

// Run 起一个沙盒子进程跑一轮 pi 会话：docs 是唯一可读的目录，start 是本轮输入。
// 子进程是本程序自己（os.Executable）加 ChildCommand 子命令；ctx 取消时杀掉子进程。
func Run(ctx context.Context, docs string, start Start, hooks Hooks) (_ Result, caught error) {
	executable, err := os.Executable()
	if err != nil {
		return Result{}, err
	}
	cmd := exec.CommandContext(ctx, executable, ChildCommand, docs)
	cmd.Env = []string{}
	cmd.Dir = docs
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{builder: &stderr, limit: 4096}
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	defer func() {
		_ = stdin.Close()
		if waitErr := cmd.Wait(); caught == nil && waitErr != nil && ctx.Err() == nil {
			caught = errors.New("沙盒进程异常退出：" + strings.TrimSpace(stderr.String()))
		}
	}()
	var mu sync.Mutex
	encoder := json.NewEncoder(stdin)
	send := func(frame Frame) {
		mu.Lock()
		defer mu.Unlock()
		_ = encoder.Encode(frame)
	}
	send(Frame{Type: "start", Start: &start})
	reader := bufio.NewReaderSize(stdout, 1<<20)
	var pending sync.WaitGroup
	defer pending.Wait()
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) == 0 && err != nil {
			if errors.Is(err, io.EOF) {
				if ctx.Err() != nil {
					return Result{}, ctx.Err()
				}
				return Result{}, errors.New("沙盒进程没有返回结果：" + strings.TrimSpace(stderr.String()))
			}
			return Result{}, err
		}
		var frame Frame
		if json.Unmarshal(line, &frame) != nil {
			return Result{}, errors.New("沙盒进程输出格式不对")
		}
		switch frame.Type {
		case "model_request":
			if frame.Request == nil {
				continue
			}
			request := *frame.Request
			pending.Add(1)
			go func() {
				defer pending.Done()
				output, err := hooks.Invoke(ctx, request)
				reply := Frame{Type: "model_result", Request: &ModelRequest{ID: request.ID}}
				if err != nil {
					reply.Error = err.Error()
					if reply.Error == "" {
						reply.Error = "模型调用失败"
					}
				} else {
					reply.Output = &output
				}
				send(reply)
			}()
		case "tool_start":
			if frame.Tool != nil && hooks.ToolStart != nil {
				hooks.ToolStart(ctx, *frame.Tool)
			}
		case "tool_end":
			if frame.Tool != nil && hooks.ToolEnd != nil {
				hooks.ToolEnd(ctx, *frame.Tool)
			}
		case "done":
			if frame.Result == nil {
				return Result{}, errors.New("沙盒进程结果为空")
			}
			return *frame.Result, nil
		case "error":
			return Result{}, platform.NewError(platform.CodeDependencyUnavailable, false, "问答 Agent 失败：%s", frame.Error)
		}
	}
}

type limitedWriter struct {
	builder *strings.Builder
	limit   int
}

func (w *limitedWriter) Write(data []byte) (int, error) {
	if room := w.limit - w.builder.Len(); room > 0 {
		w.builder.Write(data[:min(len(data), room)])
	}
	return len(data), nil
}
