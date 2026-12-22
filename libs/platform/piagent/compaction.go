package piagent

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"

	"nice-wiki/libs/platform"
)

// 自动压缩照 pi（sky-valley/pi v1.10.38 coding/compaction.go，MIT）的做法：上下文估算超过“模型窗口减预留”时，
// 把较早的轮次交给模型写成结构化摘要，最近约 KeepRecentTokens 的轮次原样保留；已有摘要时在旧摘要上增量更新。
// 下面的提示词逐字取自 pi。pi 的 Session 把检查点放在内存里，这里由调用方持久化，每轮重建会话时直接复用。
const (
	ReserveTokens      = 16384
	KeepRecentTokens   = 20000
	toolResultMaxChars = 2000
)

const summarizationSystemPrompt = `You are a context summarization assistant. Your task is to read a conversation between a user and an AI assistant, then produce a structured summary following the exact format specified.

Do NOT continue the conversation. Do NOT respond to any questions in the conversation. ONLY output the structured summary.`

const summarizationPrompt = `The messages above are a conversation to summarize. Create a structured context checkpoint summary that another LLM will use to continue the work.

Use this EXACT format:

## Goal
[What is the user trying to accomplish? Can be multiple items if the session covers different tasks.]

## Constraints & Preferences
- [Any constraints, preferences, or requirements mentioned by user]
- [Or "(none)" if none were mentioned]

## Progress
### Done
- [x] [Completed tasks/changes]

### In Progress
- [ ] [Current work]

### Blocked
- [Issues preventing progress, if any]

## Key Decisions
- **[Decision]**: [Brief rationale]

## Next Steps
1. [Ordered list of what should happen next]

## Critical Context
- [Any data, examples, or references needed to continue]
- [Or "(none)" if not applicable]

Keep each section concise. Preserve exact file paths, function names, and error messages.`

const updateSummarizationPrompt = `The messages above are NEW conversation messages to incorporate into the existing summary provided in <previous-summary> tags.

Update the existing structured summary with new information. RULES:
- PRESERVE all existing information from the previous summary
- ADD new progress, decisions, and context from the new messages
- UPDATE the Progress section: move items from "In Progress" to "Done" when completed
- UPDATE "Next Steps" based on what was accomplished
- PRESERVE exact file paths, function names, and error messages
- If something is no longer relevant, you may remove it

Use this EXACT format:

## Goal
[Preserve existing goals, add new ones if the task expanded]

## Constraints & Preferences
- [Preserve existing, add new ones discovered]

## Progress
### Done
- [x] [Include previously done items AND newly completed items]

### In Progress
- [ ] [Current work - update based on progress]

### Blocked
- [Current blockers - remove if resolved]

## Key Decisions
- **[Decision]**: [Brief rationale] (preserve all previous, add new)

## Next Steps
1. [Update based on current state]

## Critical Context
- [Preserve important context, add new if needed]

Keep each section concise. Preserve exact file paths, function names, and error messages.`

// EstimateTokens 估算一组消息进模型时的词元数（与窗口裁剪用同一个估算）。
func EstimateTokens(messages []platform.GatewayMessage) int {
	raw, _ := json.Marshal(messages)
	return platform.EstimateInputTokens(len(raw), len(messages))
}

// ShouldCompact 对应 pi 的 shouldCompact：估算超过窗口减预留时压缩。
func ShouldCompact(contextTokens, contextWindow int) bool {
	return contextWindow > 0 && contextTokens > contextWindow-ReserveTokens
}

// KeepRecent 是压缩后原样保留的最近上下文量；小窗口模型不超过可用窗口的一半，免得压完仍然放不下。
func KeepRecent(contextWindow int) int {
	return max(1, min(KeepRecentTokens, (contextWindow-ReserveTokens)/2))
}

// SummaryRequest 生成摘要请求：pi 的摘要系统提示，加上序列化的旧对话和（有旧摘要时的）增量更新指令。
func SummaryRequest(older []platform.GatewayMessage, previousSummary string) []platform.GatewayMessage {
	prompt := "<conversation>\n" + serializeConversation(older) + "\n</conversation>\n\n"
	if previousSummary != "" {
		prompt += "<previous-summary>\n" + previousSummary + "\n</previous-summary>\n\n" + updateSummarizationPrompt
	} else {
		prompt += summarizationPrompt
	}
	return []platform.GatewayMessage{{Role: "system", Content: summarizationSystemPrompt}, {Role: "user", Content: prompt}}
}

// serializeConversation 对应 pi 的 serializeConversation：按角色写成纯文本，工具结果截到 2000 字符，不把工具消息原样重放给摘要模型。
func serializeConversation(messages []platform.GatewayMessage) string {
	var parts []string
	for _, message := range messages {
		switch message.Role {
		case "user":
			if message.Content != "" {
				parts = append(parts, "[User]: "+message.Content)
			}
		case "assistant":
			if message.Content != "" {
				parts = append(parts, "[Assistant]: "+message.Content)
			}
			if len(message.ToolCalls) > 0 {
				calls := make([]string, len(message.ToolCalls))
				for index, call := range message.ToolCalls {
					calls[index] = call.Name + "(" + call.Arguments + ")"
				}
				parts = append(parts, "[Assistant tool calls]: "+strings.Join(calls, "; "))
			}
		case "tool":
			if message.Content != "" {
				parts = append(parts, "[Tool result]: "+truncateForSummary(message.Content, toolResultMaxChars))
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// truncateForSummary 与 pi 相同按 UTF-16 码元计长，截断处不拆代理对。
func truncateForSummary(text string, limit int) string {
	units := utf16.Encode([]rune(text))
	if len(units) <= limit {
		return text
	}
	cut := limit
	if cut > 0 && utf16.IsSurrogate(rune(units[cut-1])) && units[cut-1] < 0xDC00 {
		cut--
	}
	return string(utf16.Decode(units[:cut])) + "\n\n[... " + strconv.Itoa(len(units)-cut) + " more characters truncated]"
}
