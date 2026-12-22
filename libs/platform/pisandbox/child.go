package pisandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sky-valley/pi/agent"
	"github.com/sky-valley/pi/ai"
	"github.com/sky-valley/pi/coding"

	"nice-wiki/libs/platform"
)

// ChildCommand 是单文件版里沙盒子进程的子命令名：nice-wiki __pi-sandbox <文档目录>。
const ChildCommand = "__pi-sandbox"

// tools 是子进程里唯一开放的 pi 工具：读文件、搜正文、按名字找文件、列目录。都是纯 Go 实现，不起外部程序。
var tools = []string{"read", "grep", "find", "ls"}

// Main 是可执行文件分派到子命令时的入口，返回进程退出码。
func Main(docs string) int {
	if err := RunChild(docs, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// RunChild 是子进程入口：先锁住自己（只读 docs、不能写、不能联网），再读一帧 start，跑一轮 pi 会话后退出。
func RunChild(docs string, in io.Reader, out io.Writer) error {
	docs, err := filepath.Abs(docs)
	if err != nil {
		return err
	}
	// 清空环境：pi 不会读到主机的家目录、密钥或代理设置；工作目录就是文档目录。
	os.Clearenv()
	if err := os.Chdir(docs); err != nil {
		return err
	}
	if err := restrict(docs); err != nil {
		return err
	}
	child := &child{out: json.NewEncoder(out), results: map[int]chan Frame{}}
	reader := bufio.NewReaderSize(in, 1<<20)
	first, err := readFrame(reader)
	if err != nil {
		return err
	}
	if first.Type != "start" || first.Start == nil {
		return errors.New("沙盒第一帧必须是 start")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go child.dispatch(reader, cancel)
	result, err := child.run(ctx, docs, *first.Start)
	if err != nil {
		child.send(Frame{Type: "error", Error: err.Error()})
		return nil
	}
	child.send(Frame{Type: "done", Result: result})
	return nil
}

type child struct {
	mu      sync.Mutex
	out     *json.Encoder
	next    int
	results map[int]chan Frame
}

func readFrame(reader *bufio.Reader) (Frame, error) {
	line, err := reader.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return Frame{}, err
	}
	var frame Frame
	return frame, json.Unmarshal(line, &frame)
}

func (c *child) send(frame Frame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.out.Encode(frame)
}

// dispatch 读父进程写回的模型结果，交给等待中的请求；父进程关掉管道或发 abort 时取消本轮。
func (c *child) dispatch(reader *bufio.Reader, cancel context.CancelFunc) {
	defer cancel()
	for {
		frame, err := readFrame(reader)
		if err != nil || frame.Type == "abort" {
			return
		}
		if frame.Type != "model_result" || frame.Request == nil {
			continue
		}
		c.mu.Lock()
		waiting := c.results[frame.Request.ID]
		delete(c.results, frame.Request.ID)
		c.mu.Unlock()
		if waiting != nil {
			waiting <- frame
		}
	}
}

// invoke 把一次模型请求交给父进程并等结果。
func (c *child) invoke(ctx context.Context, request ModelRequest) (platform.ModelOutput, error) {
	waiting := make(chan Frame, 1)
	c.mu.Lock()
	c.next++
	request.ID = c.next
	c.results[request.ID] = waiting
	c.mu.Unlock()
	c.send(Frame{Type: "model_request", Request: &request})
	select {
	case <-ctx.Done():
		return platform.ModelOutput{}, ctx.Err()
	case frame := <-waiting:
		if frame.Error != "" || frame.Output == nil {
			return platform.ModelOutput{}, errors.New(frame.Error)
		}
		return *frame.Output, nil
	}
}

func (c *child) run(ctx context.Context, docs string, start Start) (_ *Result, caught error) {
	model := &ai.Model{ID: "gateway", Name: "gateway", Api: "gateway", Provider: "gateway", Input: []string{"text"}, ContextWindow: start.ContextWindow, MaxTokens: start.MaxTokens}
	rounds, toolCalls, compacted := 0, 0, false
	var settings *coding.CompactionSettings
	if start.Compaction {
		settings = coding.DefaultCompactionSettings()
		settings.Retry = nil
	}
	session, err := coding.NewSession(coding.SessionOptions{
		Model: model, Cwd: docs, ToolNames: tools, NoTools: coding.NoToolsBuiltin, SystemPrompt: start.SystemPrompt,
		ThinkingLevel: agent.ThinkOff, MaxTokens: &start.MaxTokens, Compaction: settings,
		BeforeToolCall: func(_ context.Context, call agent.BeforeToolCallContext) *agent.BeforeToolCallResult {
			if toolCalls >= start.MaxToolCalls {
				return &agent.BeforeToolCallResult{Block: true, Reason: "本轮工具调用次数已用完，请根据已读资料直接回答。"}
			}
			toolCalls++
			arguments, _ := json.Marshal(call.Args)
			c.send(Frame{Type: "tool_start", Tool: &ToolEvent{ID: call.ToolCall.ID, Name: call.ToolCall.Name, Arguments: string(arguments)}})
			return nil
		},
		AfterToolCall: func(_ context.Context, call agent.AfterToolCallContext) *agent.AfterToolCallResult {
			arguments, _ := json.Marshal(call.Args)
			c.send(Frame{Type: "tool_end", Tool: &ToolEvent{ID: call.ToolCall.ID, Name: call.ToolCall.Name, Arguments: string(arguments), Content: ai.ContentText(call.Result.Content), Failed: call.IsError}})
			return nil
		},
		StreamFn: func(ctx context.Context, _ *ai.Model, request ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			events := ai.NewAssistantMessageEventStream()
			go func() {
				message := &ai.AssistantMessage{Api: model.Api, Provider: model.Provider, Model: model.ID}
				messages := toGateway(ai.CollapseSystemMessages(request).Messages)
				// pi 的压缩摘要请求只有一条系统提示和一条用户消息、不带工具；回答请求带工具。
				purpose := "answer"
				if len(messages) == 2 && messages[0].Role == "system" && strings.HasPrefix(messages[0].Content, "You are a context summarization assistant.") {
					purpose, compacted = "compact", true
				} else {
					rounds++
					if rounds > start.MaxRounds {
						message.StopReason, message.ErrorMessage = ai.StopError, "本轮模型请求次数已用完"
						events.Push(ai.AssistantMessageEvent{Type: ai.EventError, Reason: message.StopReason, Error: message})
						return
					}
				}
				var declared []platform.GatewayTool
				if purpose == "answer" {
					for _, tool := range ai.GetCurrentTools(request.Messages) {
						var parameters map[string]any
						raw, _ := json.Marshal(tool.Parameters)
						_ = json.Unmarshal(raw, &parameters)
						declared = append(declared, platform.GatewayTool{Name: tool.Name, Description: tool.Description, Parameters: parameters})
					}
				}
				maxTokens := start.MaxTokens
				if purpose == "compact" {
					// pi 的摘要请求不设输出上限，网关要一个上限：取压缩预留空间的 80%。
					maxTokens = settings.ReserveTokens * 4 / 5
				}
				output, err := c.invoke(ctx, ModelRequest{Purpose: purpose, Messages: messages, Tools: declared, MaxTokens: maxTokens})
				if err != nil {
					message.StopReason, message.ErrorMessage = ai.StopError, err.Error()
					if ctx.Err() != nil {
						message.StopReason = ai.StopAborted
					}
					events.Push(ai.AssistantMessageEvent{Type: ai.EventError, Reason: message.StopReason, Error: message})
					return
				}
				fromOutput(message, output)
				events.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: message.StopReason, Message: message})
			}()
			return events
		},
	})
	if err != nil {
		return nil, err
	}
	if len(start.Session) > 0 {
		var raw []json.RawMessage
		if err := json.Unmarshal(start.Session, &raw); err != nil {
			return nil, errors.New("会话记录损坏")
		}
		history := make([]agent.AgentMessage, 0, len(raw))
		for _, item := range raw {
			message, err := ai.UnmarshalMessage(item)
			if err != nil {
				return nil, errors.New("会话记录损坏")
			}
			history = append(history, message)
		}
		session.LoadHistory(history)
	}
	result, err := session.Run(ctx, start.Prompt)
	if err != nil {
		return nil, err
	}
	if result.StopReason == ai.StopError || result.StopReason == ai.StopAborted {
		return nil, errors.New(result.ErrorMessage)
	}
	// pi 的压缩检查点只在内存里；下一轮是新的子进程，所以压缩过就导出压缩后的视图（系统提示、摘要、保留的消息），
	// 下一轮从这份视图接着走，不会每轮重新压缩。
	history := session.History()
	if compacted {
		history = session.Agent.TransformContext(ctx, history)
	}
	exported, err := json.Marshal(history)
	if err != nil {
		return nil, err
	}
	return &Result{Text: result.Text, Session: exported, Rounds: rounds, ToolCalls: toolCalls, Compacted: compacted}, nil
}
