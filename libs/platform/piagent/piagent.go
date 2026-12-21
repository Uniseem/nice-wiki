// Package piagent 在本进程内运行 pi（sky-valley/pi，earendil-works/pi 的 Go 移植）的 Agent 循环。
// 模型请求交回调用方经模型网关执行，工具由调用方实现；本包不持有模型密钥，也不访问业务数据。
package piagent

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/sky-valley/pi/agent"
	"github.com/sky-valley/pi/ai"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// Tool 是开放给模型的只读工具；Execute 返回交给模型的文本，出错时把错误说明交给模型。
type Tool struct {
	platform.GatewayTool
	Execute func(ctx context.Context, call platform.GatewayToolCall) (string, error)
}

// ToolOutcome 是一次工具调用交给模型的结果；Failed 时 Content 是给模型的错误说明。
type ToolOutcome struct {
	Content, Title string
	Failed         bool
}

// Invoke 用网关执行一次模型请求，返回完整输出。public 表示这一步的文字可能是给访客的回答。
type Invoke func(ctx context.Context, round int, request Request) (platform.ModelOutput, error)

type Request struct {
	Messages            []platform.GatewayMessage
	Tools               []platform.GatewayTool
	MaximumOutputTokens int
}

type Config struct {
	Messages            []platform.GatewayMessage // 首条为 system，其余为背景、历史和本轮问题
	TurnStart           int                       // Messages 中本轮新消息的起点，之前的是历史
	Tools               []platform.GatewayTool
	Execute             func(ctx context.Context, call platform.GatewayToolCall) ToolOutcome
	MaximumOutputTokens int
	MaximumRounds       int // 最多几次模型请求
	MaximumToolCalls    int // 最多几次工具调用
	ContextTokens       int // 模型输入窗口；历史超出时从最早的轮次丢起
	Invoke              Invoke
	OnToolStart         func(ctx context.Context, call platform.GatewayToolCall) error
	OnToolDone          func(ctx context.Context, call platform.GatewayToolCall, outcome ToolOutcome) error
}

type Result struct {
	Text      string
	Messages  []platform.GatewayMessage // 本轮新增的助手与工具消息，供下一轮重放
	Rounds    int
	ToolCalls int
}

// Run 跑完一轮问答：pi 负责工具循环，被输出上限截断的回答会接着续写并拼回一段。
func Run(ctx context.Context, config Config) (_ Result, caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(config.Messages) < 2 || config.Messages[0].Role != "system", platform.CodeIntegrityError, false, "Agent 输入缺少系统提示或问题")
	tools := make([]agent.AgentTool, len(config.Tools))
	result := Result{}
	var callbackErr error
	for index, tool := range config.Tools {
		schema := &ai.Schema{}
		raw, _ := json.Marshal(tool.Parameters)
		try.RejectIf(json.Unmarshal(raw, schema) != nil, platform.CodeIntegrityError, false, "工具参数结构无效")
		tools[index] = agent.AgentTool{Name: tool.Name, Description: tool.Description, Parameters: schema, ExecutionMode: agent.ToolSequential,
			Execute: func(ctx context.Context, id string, params map[string]any, _ agent.ToolUpdateFunc) (agent.AgentToolResult, error) {
				arguments, _ := json.Marshal(params)
				call := platform.GatewayToolCall{ID: id, Name: tool.Name, Arguments: string(arguments)}
				if config.OnToolStart != nil && callbackErr == nil {
					callbackErr = config.OnToolStart(ctx, call)
				}
				outcome := ToolOutcome{Content: `{"error":"TOOL_LIMIT","message":"本轮工具调用次数已用完，请根据已读资料直接回答。"}`, Failed: true}
				if result.ToolCalls < config.MaximumToolCalls {
					outcome = config.Execute(ctx, call)
				}
				result.ToolCalls++
				if config.OnToolDone != nil && callbackErr == nil {
					callbackErr = config.OnToolDone(ctx, call, outcome)
				}
				return agent.AgentToolResult{Content: ai.ContentList{ai.TextContent{Text: outcome.Content}}, IsError: outcome.Failed}, nil
			}}
	}
	var invokeErr error
	stream := func(ctx context.Context, model *ai.Model, request ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		events := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{Api: model.Api, Provider: model.Provider, Model: model.ID}
			output, err := config.Invoke(ctx, result.Rounds, Request{Messages: toGateway(request.Messages), Tools: config.Tools, MaximumOutputTokens: config.MaximumOutputTokens})
			result.Rounds++
			if err == nil {
				err = callbackErr
			}
			if err != nil {
				invokeErr = err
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
	}
	try.RejectIf(config.TurnStart < 1 || config.TurnStart >= len(config.Messages), platform.CodeIntegrityError, false, "Agent 本轮消息起点无效")
	history := fromGateway(config.Messages[:config.TurnStart])
	prompts := fromGateway(config.Messages[config.TurnStart:])
	answered := ""
	loop := agent.AgentLoopConfig{
		Model:         &ai.Model{ID: "gateway", Api: "gateway", Provider: "gateway"},
		ToolExecution: agent.ToolSequential,
		TransformContext: func(_ context.Context, messages []agent.AgentMessage) []agent.AgentMessage {
			return trimHistory(messages, len(history), config.ContextTokens-config.MaximumOutputTokens)
		},
		// 截断的回答接着写；工具轮之前的文字不算回答。达到请求上限就停。
		FinishTurn: func(_ context.Context, turn agent.AgentTurnContext) agent.AgentTurnDecision {
			if len(turn.ToolResults) > 0 {
				answered = ""
			} else if turn.Message.StopReason == ai.StopLength {
				answered = joinAnswer(answered, textOf(turn.Message))
			}
			if result.Rounds >= config.MaximumRounds {
				return agent.TurnEnd
			}
			if turn.Message.StopReason == ai.StopLength && len(turn.ToolResults) == 0 {
				return agent.TurnContinue
			}
			return ""
		},
		PrepareNextTurn: func(turn agent.AgentTurnContext) *agent.AgentLoopTurnUpdate {
			if turn.Message.StopReason == ai.StopLength && len(turn.ToolResults) == 0 {
				return &agent.AgentLoopTurnUpdate{Messages: []agent.AgentMessage{ai.NewUserText(continuePrompt, 0)}}
			}
			return nil
		},
	}
	events := agent.AgentLoop(ctx, prompts, agent.AgentContext{Messages: history, Tools: tools}, loop, stream)
	var last *ai.AssistantMessage
	for event := range events.Events() {
		if event.Type == agent.EvMessageEnd {
			if message, ok := event.Message.(*ai.AssistantMessage); ok {
				last = message
			}
		}
	}
	try.Check(ctx.Err())
	try.Check(invokeErr)
	try.Check(callbackErr)
	try.RejectIf(last == nil, platform.CodeDependencyUnavailable, false, "Agent 没有返回回答")
	for _, message := range events.Result() {
		if user, ok := message.(ai.UserMessage); ok && textOfUser(user) == continuePrompt {
			continue
		}
		result.Messages = append(result.Messages, toGateway([]ai.Message{message})...)
	}
	result.Text = joinAnswer(answered, textOf(last))
	return result, nil
}

// trimHistory 在估算超出窗口时丢掉最早的历史消息（保留首条系统提示和本轮消息），从用户消息处切开，不留孤立的工具结果。
func trimHistory(messages []agent.AgentMessage, historyLength, budget int) []agent.AgentMessage {
	size := func(list []agent.AgentMessage) int {
		raw, _ := json.Marshal(toGateway(list))
		return platform.EstimateInputTokens(len(raw), len(list))
	}
	if budget <= 0 || size(messages) <= budget {
		return messages
	}
	for start := 1; start < historyLength; start++ {
		if messages[start].MessageRole() != ai.RoleUser {
			continue
		}
		trimmed := append([]agent.AgentMessage{messages[0]}, messages[start:]...)
		if size(trimmed) <= budget {
			return trimmed
		}
	}
	return append([]agent.AgentMessage{messages[0]}, messages[historyLength:]...)
}

const continuePrompt = "Output token limit hit. Resume directly — no apology, no recap. Pick up mid-thought if that is where the cut happened."

// joinAnswer 去掉截断处未闭合的引用标记；续写重写了被截断的那一行时只保留续写那份。
func joinAnswer(before, next string) string {
	if before == "" {
		return next
	}
	if open := strings.LastIndex(before, "[["); open > strings.LastIndex(before, "]]") {
		before = before[:open]
	}
	cut := strings.LastIndex(before, "\n") + 1
	tail := strings.TrimSpace(before[cut:])
	if trimmed := strings.TrimLeft(next, " \t\n"); tail != "" && strings.HasPrefix(trimmed, tail) {
		return before[:cut] + trimmed
	}
	return before + next
}

func fromOutput(message *ai.AssistantMessage, output platform.ModelOutput) {
	if output.Text != nil && *output.Text != "" {
		message.Content = append(message.Content, ai.TextContent{Text: *output.Text})
	}
	for _, call := range output.ToolCalls {
		arguments := map[string]any{}
		parsed := ai.ToolCall{ID: call.ID, Name: call.Name, Arguments: arguments, ThoughtSignature: call.Signature}
		if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
			parsed.ArgumentsError = "参数不是 JSON 对象"
		}
		message.Content = append(message.Content, parsed)
	}
	if output.Usage != nil && output.Usage.InputTokens != nil && output.Usage.OutputTokens != nil {
		message.Usage = ai.Usage{Input: *output.Usage.InputTokens, Output: *output.Usage.OutputTokens}
	}
	switch {
	case len(output.ToolCalls) > 0:
		message.StopReason = ai.StopToolUse
	case output.FinishReason == "length":
		message.StopReason = ai.StopLength
	default:
		message.StopReason = ai.StopStop
	}
}

func textOf(message *ai.AssistantMessage) string {
	var text strings.Builder
	for _, content := range message.Content {
		if part, ok := content.(ai.TextContent); ok {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func textOfUser(message ai.UserMessage) string {
	var text strings.Builder
	for _, content := range message.Content {
		if part, ok := content.(ai.TextContent); ok {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func fromGateway(messages []platform.GatewayMessage) []agent.AgentMessage {
	result := make([]agent.AgentMessage, 0, len(messages))
	names := map[string]string{}
	for _, message := range messages {
		switch message.Role {
		case "system":
			result = append(result, ai.NewSystemText(message.Content, 0))
		case "user":
			result = append(result, ai.NewUserText(message.Content, 0))
		case "assistant":
			assistant := &ai.AssistantMessage{Api: "gateway", Provider: "gateway", Model: "gateway", StopReason: ai.StopStop}
			fromOutput(assistant, platform.ModelOutput{Text: &message.Content, ToolCalls: message.ToolCalls})
			for _, call := range message.ToolCalls {
				names[call.ID] = call.Name
			}
			result = append(result, assistant)
		case "tool":
			result = append(result, ai.ToolResultMessage{ToolCallID: message.ToolCallID, ToolName: names[message.ToolCallID], Content: ai.ContentList{ai.TextContent{Text: message.Content}}})
		}
	}
	return result
}

func toGateway(messages []ai.Message) []platform.GatewayMessage {
	result := make([]platform.GatewayMessage, 0, len(messages))
	for _, message := range messages {
		switch value := message.(type) {
		case ai.SystemMessage:
			text, _ := value.StringContent()
			if text == "" {
				for _, content := range value.Content {
					if part, ok := content.(ai.TextContent); ok {
						text += part.Text
					}
				}
			}
			if text != "" {
				result = append(result, platform.GatewayMessage{Role: "system", Content: text})
			}
		case ai.UserMessage:
			result = append(result, platform.GatewayMessage{Role: "user", Content: textOfUser(value)})
		case *ai.AssistantMessage:
			item := platform.GatewayMessage{Role: "assistant", Content: textOf(value)}
			for _, content := range value.Content {
				if call, ok := content.(ai.ToolCall); ok {
					arguments, _ := json.Marshal(call.Arguments)
					item.ToolCalls = append(item.ToolCalls, platform.GatewayToolCall{ID: call.ID, Name: call.Name, Arguments: string(arguments), Signature: call.ThoughtSignature})
				}
			}
			result = append(result, item)
		case ai.ToolResultMessage:
			var text strings.Builder
			for _, content := range value.Content {
				if part, ok := content.(ai.TextContent); ok {
					text.WriteString(part.Text)
				}
			}
			result = append(result, platform.GatewayMessage{Role: "tool", ToolCallID: value.ToolCallID, Content: text.String()})
		}
	}
	return result
}
