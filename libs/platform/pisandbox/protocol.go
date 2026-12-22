// Package pisandbox 在受限子进程里跑原生 pi 会话（sky-valley/pi coding.Session）：
// 子进程只能读一个文档目录、不能写文件、不能联网，只开 read/grep/find/ls 四个只读工具，长对话由 pi 自带的压缩处理。
// 模型请求不在子进程里发：子进程把请求写到标准输出，父进程经模型网关执行后把结果写回标准输入。
package pisandbox

import (
	"encoding/json"

	"nice-wiki/libs/platform"
)

// 父子进程之间按行交换 JSON 帧。父 → 子：start、model_result、abort。子 → 父：model_request、tool_start、tool_end、done、error。
type Frame struct {
	Type string `json:"type"`

	// start
	Start *Start `json:"start,omitempty"`

	// model_request / model_result
	Request *ModelRequest         `json:"request,omitempty"`
	Output  *platform.ModelOutput `json:"output,omitempty"`
	Error   string                `json:"error,omitempty"`

	// tool_start / tool_end
	Tool *ToolEvent `json:"tool,omitempty"`

	// done
	Result *Result `json:"result,omitempty"`
}

// Start 是一次提问：恢复的 pi 会话记录、本轮问题和模型限制。
type Start struct {
	Session       json.RawMessage `json:"session,omitempty"` // 上一轮结束时导出的 pi 会话（JSONL 文本），新会话为空
	SystemPrompt  string          `json:"systemPrompt"`
	Prompt        string          `json:"prompt"`
	ContextWindow int             `json:"contextWindow"`
	MaxTokens     int             `json:"maxTokens"`
	MaxToolCalls  int             `json:"maxToolCalls"`
	MaxRounds     int             `json:"maxRounds"`
	Compaction    bool            `json:"compaction"` // 是否开 pi 自带的自动压缩
}

// ModelRequest 是 pi 要发的一次模型请求，已转成网关消息；Purpose 区分回答（answer）和压缩摘要（compact）。
type ModelRequest struct {
	ID        int                       `json:"id"`
	Purpose   string                    `json:"purpose"`
	Messages  []platform.GatewayMessage `json:"messages"`
	Tools     []platform.GatewayTool    `json:"tools,omitempty"`
	MaxTokens int                       `json:"maxTokens"`
}

type ToolEvent struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   string `json:"content,omitempty"`
	Failed    bool   `json:"failed,omitempty"`
}

// Result 是本轮结果：最终回答、导出的会话（下一轮原样传回）、本轮模型轮数和工具调用数。
type Result struct {
	Text      string          `json:"text"`
	Session   json.RawMessage `json:"session"`
	Rounds    int             `json:"rounds"`
	ToolCalls int             `json:"toolCalls"`
	Compacted bool            `json:"compacted"`
}
