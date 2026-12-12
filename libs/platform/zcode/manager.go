// Package zcode 连接原生 ZCode 运行时与 owning-service 的模型、工具端口。
package zcode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/modelagent"
	"nice-wiki/libs/platform/try"
)

type execution struct {
	owner   string
	frames  []Frame
	pending map[string]bool
	changed chan struct{}
	done    bool
	stop    func() bool
}

// Manager 承载同一 Node 进程里的独立原生运行时，不接触业务表或模型凭据。
type Manager struct {
	mu                      sync.Mutex
	writeMu                 sync.Mutex
	node, worker, directory string
	command                 *exec.Cmd
	input                   io.WriteCloser
	encoder                 *json.Encoder
	runs                    map[string]*execution
	closed                  bool
}

func NewManager(node, worker, directory string) *Manager {
	if node == "" {
		node = "node"
	}
	return &Manager{node: node, worker: worker, directory: directory, runs: map[string]*execution{}}
}

func (m *Manager) Ready() error {
	if _, err := exec.LookPath(m.node); err != nil {
		return unavailable()
	}
	if _, err := os.Stat(m.worker); err != nil {
		return unavailable()
	}
	return nil
}

func unavailable() error {
	return platform.NewError(platform.CodeDependencyUnavailable, true, "原生 Agent 运行时不可用")
}

func (m *Manager) startProcess() (caught error) {
	defer try.Return(&caught)
	if m.closed {
		return unavailable()
	}
	if m.command != nil {
		return nil
	}
	try.Check(m.Ready())
	command := exec.Command(m.node, m.worker)
	command.Dir = m.directory
	command.Env = []string{}
	for _, name := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "TZ", "NODE_OPTIONS", "NW_DEBUG"} {
		if value, ok := os.LookupEnv(name); ok {
			command.Env = append(command.Env, name+"="+value)
		}
	}
	input, err := command.StdinPipe()
	try.Replace(err, unavailable)
	output, err := command.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return unavailable()
	}
	// IPC 承载必要上下文；第三方诊断不写进服务日志，避免记录正文或提示词。
	command.Stderr = io.Discard
	if err = command.Start(); err != nil {
		_ = input.Close()
		return unavailable()
	}
	m.command, m.input, m.encoder = command, input, json.NewEncoder(input)
	go m.readProcess(command, output)
	return nil
}

func (m *Manager) readProcess(command *exec.Cmd, output io.Reader) {
	decoder := json.NewDecoder(output)
	for {
		var frame Frame
		if err := decoder.Decode(&frame); err != nil {
			break
		}
		m.mu.Lock()
		if run := m.runs[frame.RunID]; run != nil && !run.done {
			if frame.Kind == "invoke" || frame.Kind == "tool" {
				run.pending[frame.ID] = true
			}
			m.append(run, frame)
		}
		m.mu.Unlock()
	}
	_ = command.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.command != command {
		return
	}
	m.command, m.input, m.encoder = nil, nil, nil
	for id, run := range m.runs {
		if !run.done {
			m.append(run, Frame{RunID: id, Kind: "failed", Payload: `{"code":"DEPENDENCY_UNAVAILABLE"}`})
		}
	}
}

func (m *Manager) append(run *execution, frame Frame) {
	frame.Sequence = len(run.frames) + 1
	run.frames = append(run.frames, frame)
	if frame.Kind == "done" || frame.Kind == "failed" {
		run.done = true
	}
	close(run.changed)
	run.changed = make(chan struct{})
}

func (m *Manager) write(frame Frame) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	m.mu.Lock()
	encoder := m.encoder
	m.mu.Unlock()
	if encoder == nil || encoder.Encode(frame) != nil {
		return unavailable()
	}
	return nil
}

// Start 的最长生命周期来自原操作截止；已完成结果由 owning-service 取走后释放。
func (m *Manager) Start(owner string, input Input, deadline time.Time) (string, error) {
	m.mu.Lock()
	if err := m.startProcess(); err != nil {
		m.mu.Unlock()
		return "", err
	}
	id := platform.NewIdentifier()
	run := &execution{owner: owner, pending: map[string]bool{}, changed: make(chan struct{}), stop: func() bool { return false }}
	m.runs[id] = run
	m.mu.Unlock()
	if err := m.write(Frame{RunID: id, Kind: "start", Payload: payload(input)}); err != nil {
		_ = m.Cancel(owner, id)
		return "", err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", unavailable()
	}
	run.stop = time.AfterFunc(time.Until(deadline), func() { _ = m.Cancel(owner, id) }).Stop
	m.mu.Unlock()
	return id, nil
}

func (m *Manager) owned(owner, id string) (_ *execution, caught error) {
	defer try.Return(&caught)
	run := m.runs[id]
	try.RejectIf(run == nil, platform.CodeNotFound, false, "Agent 运行不存在")
	try.RejectIf(run.owner != owner, platform.CodeForbidden, false, "Agent 运行不属于当前操作")
	return run, nil
}

func (m *Manager) Read(ctx context.Context, owner, id string, after int) (Events, error) {
	for {
		m.mu.Lock()
		run, err := m.owned(owner, id)
		if err != nil {
			m.mu.Unlock()
			return Events{}, err
		}
		if after > len(run.frames) {
			m.mu.Unlock()
			return Events{}, platform.NewError(platform.CodeValidation, false, "Agent 事件游标超出范围")
		}
		if after < len(run.frames) || run.done {
			events := Events{Frames: append([]Frame{}, run.frames[after:]...), Done: run.done}
			m.mu.Unlock()
			return events, nil
		}
		changed := run.changed
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return Events{}, ctx.Err()
		case <-changed:
		}
	}
}

func (m *Manager) Reply(owner, id, request string, reply Reply) error {
	m.mu.Lock()
	run, err := m.owned(owner, id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if !run.pending[request] || run.done {
		m.mu.Unlock()
		return platform.NewError(platform.CodeConflict, false, "Agent 请求已结束")
	}
	delete(run.pending, request)
	m.mu.Unlock()
	return m.write(Frame{RunID: id, Kind: "reply", ID: request, Payload: reply.Payload})
}

func (m *Manager) Cancel(owner, id string) error {
	m.mu.Lock()
	run, err := m.owned(owner, id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if !run.done {
		m.append(run, Frame{RunID: id, Kind: "failed", Payload: `{"code":"CANCELLED"}`})
	}
	run.stop()
	delete(m.runs, id)
	m.mu.Unlock()
	return m.write(Frame{RunID: id, Kind: "cancel", Payload: "{}"})
}

func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	command, input := m.command, m.input
	for id, run := range m.runs {
		run.stop()
		if !run.done {
			m.append(run, Frame{RunID: id, Kind: "failed", Payload: `{"code":"CANCELLED"}`})
		}
	}
	m.mu.Unlock()
	if input != nil {
		_ = input.Close()
	}
	if command != nil && command.Process != nil {
		_ = command.Process.Kill()
	}
	return nil
}

type Model struct {
	ProviderID      string `json:"providerId"`
	ModelID         string `json:"modelId"`
	ContextWindow   int    `json:"contextWindow"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
}

type Input struct {
	Model     Model                     `json:"model"`
	Language  string                    `json:"language"`
	Messages  []platform.GatewayMessage `json:"messages"`
	Tools     []platform.GatewayTool    `json:"tools"`
	TurnStart int                       `json:"turnStart"`
	State     string                    `json:"state,omitempty"`
}

type Frame struct {
	RunID    string `json:"runId,omitempty"`
	Sequence int    `json:"sequence,omitempty"`
	Kind     string `json:"kind"`
	ID       string `json:"id,omitempty"`
	Payload  string `json:"payload"`
}

type Events struct {
	Frames []Frame `json:"frames"`
	Done   bool    `json:"done"`
}

type Invocation struct {
	Public              bool                      `json:"public"`
	Messages            []platform.GatewayMessage `json:"messages"`
	Tools               []platform.GatewayTool    `json:"tools,omitempty"`
	MaximumOutputTokens int                       `json:"maximumOutputTokens"`
	ToolChoice          string                    `json:"toolChoice"`
}

type ToolRequest struct {
	Call         platform.GatewayToolCall `json:"call"`
	MaximumBytes int                      `json:"maximumBytes"`
}

type Result struct {
	Text      string                    `json:"text"`
	State     string                    `json:"state"`
	Messages  []platform.GatewayMessage `json:"-"`
	Rounds    int                       `json:"-"`
	ToolCalls int                       `json:"-"`
}

type InvokeResult struct {
	Output platform.ModelOutput `json:"output"`
	Usage  map[string]int       `json:"usage,omitempty"`
	Model  *Model               `json:"model,omitempty"`
}

type Reply struct {
	Payload string `json:"payload"`
}

func payload(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

// Client 是生成的 agent 客户端所实现的版本化端口。
type Client interface {
	StartAgentRun(context.Context, any) (json.RawMessage, error)
	ReadAgentEvents(context.Context, string, ...url.Values) (json.RawMessage, error)
	ReplyAgentRequest(context.Context, string, string, any) (json.RawMessage, error)
	CancelAgentRun(context.Context, string, any) (json.RawMessage, error)
}

type Config struct {
	Input       Input
	Invoke      func(context.Context, int, Invocation) (InvokeResult, error)
	Execute     func(context.Context, platform.GatewayToolCall, int) (modelagent.ToolResult, error)
	OnToolRound func(context.Context, platform.ModelOutput) error
	OnToolStart func(context.Context, platform.GatewayToolCall) error
	OnToolDone  func(context.Context, platform.GatewayToolCall, modelagent.ToolResult) error
	OnEvent     func(context.Context, string) error
}

// Run 只转发原生运行时请求；决策、工具循环和压缩全部在 ZCode 服务执行。
func Run(ctx context.Context, client Client, config Config) (Result, error) {
	result := Result{Messages: append([]platform.GatewayMessage{}, config.Input.Messages[config.Input.TurnStart:]...)}
	raw, err := client.StartAgentRun(ctx, config.Input)
	if err != nil {
		return result, err
	}
	var started struct {
		RunID string `json:"runId"`
	}
	if json.Unmarshal(raw, &started) != nil || started.RunID == "" {
		return result, unavailable()
	}
	defer func() {
		op, _ := platform.OperationContextFrom(ctx)
		op.Deadline = time.Now().UTC().Add(5 * time.Second).Format(time.RFC3339Nano)
		cleanup, cancel := context.WithTimeout(platform.WithOperationContext(context.WithoutCancel(ctx), op), 5*time.Second)
		defer cancel()
		_, _ = client.CancelAgentRun(cleanup, started.RunID, struct{}{})
	}()
	after := 0
	for {
		raw, err = client.ReadAgentEvents(ctx, started.RunID, url.Values{"afterSequence": {strconv.Itoa(after)}})
		if err != nil {
			return result, err
		}
		var events Events
		if json.Unmarshal(raw, &events) != nil {
			return result, unavailable()
		}
		for _, frame := range events.Frames {
			after = frame.Sequence
			var reply any
			switch frame.Kind {
			case "invoke":
				var request Invocation
				if json.Unmarshal([]byte(frame.Payload), &request) != nil {
					return result, unavailable()
				}
				output, callErr := config.Invoke(ctx, result.Rounds, request)
				if callErr != nil {
					var failure *platform.Error
					if errors.As(callErr, &failure) && failure.Code == platform.CodeBudgetExceeded && strings.Contains(failure.Message, "窗口") {
						// 把网关的窗口错误交给原生 reactive compact，而不另造重试循环。
						reply = map[string]string{"error": "context length exceeded"}
						result.Rounds++
						break
					}
					return result, callErr
				}
				result.Rounds++
				if len(output.Output.ToolCalls) > 0 {
					if request.Public && config.OnToolRound != nil {
						if err := config.OnToolRound(ctx, output.Output); err != nil {
							return result, err
						}
					}
					text := ""
					if output.Output.Text != nil {
						text = *output.Output.Text
					}
					result.Messages = append(result.Messages, platform.GatewayMessage{Role: "assistant", Content: text, ToolCalls: output.Output.ToolCalls})
				}
				reply = output
			case "tool":
				var request ToolRequest
				if json.Unmarshal([]byte(frame.Payload), &request) != nil {
					return result, unavailable()
				}
				if config.OnToolStart != nil {
					if err := config.OnToolStart(ctx, request.Call); err != nil {
						return result, err
					}
				}
				output, callErr := config.Execute(ctx, request.Call, request.MaximumBytes)
				if callErr != nil {
					return result, callErr
				}
				result.ToolCalls++
				result.Messages = append(result.Messages, platform.GatewayMessage{Role: "tool", ToolCallID: request.Call.ID, Content: output.Content})
				if config.OnToolDone != nil {
					if err := config.OnToolDone(ctx, request.Call, output); err != nil {
						return result, err
					}
				}
				reply = map[string]any{"content": output.Content, "isError": output.IsError}
			case "event":
				if config.OnEvent != nil {
					if err := config.OnEvent(ctx, frame.Payload); err != nil {
						return result, err
					}
				}
				continue
			case "done":
				var completed Result
				if json.Unmarshal([]byte(frame.Payload), &completed) != nil {
					return result, unavailable()
				}
				result.Text, result.State = completed.Text, completed.State
				return result, nil
			case "failed":
				var failure struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal([]byte(frame.Payload), &failure)
				if failure.Code == "CANCELLED" {
					return result, platform.NewError(platform.CodeCancelled, false, "原生 Agent 已取消")
				}
				return result, unavailable()
			default:
				return result, unavailable()
			}
			if _, err = client.ReplyAgentRequest(ctx, started.RunID, frame.ID, Reply{Payload: payload(reply)}); err != nil {
				return result, err
			}
		}
		if events.Done {
			return result, unavailable()
		}
	}
}
