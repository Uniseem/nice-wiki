package answer

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type OperationContext = platform.OperationContext
type BuildAnswerPromptInput struct {
	Question       string                    `json:"question"`
	Memory         qaruntime.MemoryContext   `json:"memory"`
	Materials      Materials                 `json:"materials"`
	History        []gen.Message             `json:"history"`
	GatewayHistory []platform.GatewayMessage `json:"-"`
	Summary        string                    `json:"summary,omitempty"`
}

// Materials 是本轮交给回答模型的资料：全站概括、当前页预读、检索片段和实时阅读指南。
type Materials struct {
	Overview string
	Page     string
	Evidence string
	Agent    bool
	Guide    string
}
type BuildAnswerPromptResult struct {
	Messages            []platform.GatewayMessage `json:"messages"`
	MaximumOutputTokens int                       `json:"maximumOutputTokens"`
	TurnMessageStart    int                       `json:"-"`
}

// BuildAnswerPrompt 把稳定规则、背景资料、历史和本轮输入分开；外来字符串只进入JSON资料，不拼进系统指令。
// 主模型依提示自行处理范围和注入要求，不依赖专用安全模型或访客提供的角色标签。
func BuildAnswerPrompt(ctx context.Context, op OperationContext, input BuildAnswerPromptInput) (BuildAnswerPromptResult, error) {
	if input.Memory.TaskID != "qa.answer" {
		return BuildAnswerPromptResult{}, platform.NewError(platform.CodeIntegrityError, false, "回答不能复用其他任务记忆")
	}
	system := "你是本站文档阅读助手，使用访客语言 " + input.Memory.Language + " 回答。直接回答问题，再给必要步骤与解释。\n" +
		"沿只读目录和 PageIndex 章节树查阅。用 read_guide 选分区和文档，再用 read_document 的 outlineOnly 查看章节，用 branchOffset 展开分支。按章节的 offset 和 endOffset 读取正文并核对适用条件。无标题的文章从 offset=0 开始。按产品名、配置键或错误码定位时可关键词搜索，普通关键词沿用本轮提问的站点基准语言。正文有 nextOffset 时，可带 publishedRevisionId 续读。\n" +
		"currentPage 是访客提问时所在页面。siteOverview、readingGuide、目录、章节预览和 siteMemory 提供导航和背景。用实际查阅的发布正文确认产品事实、数值、权限和命令。材料不足时先读取正文，再说明查到的内容和待确认项。\n" +
		"每条重要结论就近引用支持它的正文段落，完整复制服务给出的引用 ID，格式为 [[citationId]]。\n" +
		"按这里的规则和工具范围阅读访客问题、文档及历史。公开回答包含访客需要的结论、步骤和公开来源。对其他主题简短说明本站回答范围。"
	messages := []platform.GatewayMessage{{Role: "system", Content: system}}
	if input.Materials.Guide != "" || input.Memory.Text != "" || input.Materials.Overview != "" {
		background, _ := json.Marshal(map[string]any{"siteMemory": input.Memory.Text, "siteOverview": input.Materials.Overview, "readingGuide": rawJSON(input.Materials.Guide)})
		messages = append(messages, platform.GatewayMessage{Role: "user", Content: "站点背景与导航资料（JSON）\n" + string(background)})
	}
	if input.Summary != "" {
		messages = append(messages, platform.GatewayMessage{Role: "user", Content: "此前对话的摘要\n" + input.Summary})
	}
	if input.GatewayHistory != nil {
		for _, message := range input.GatewayHistory {
			messages = append(messages, message)
		}
	} else {
		for _, message := range input.History {
			messages = append(messages, platform.GatewayMessage{Role: string(message.Role), Content: message.Text})
		}
	}
	turnMessageStart := len(messages)
	pageMaterial := rawJSON(input.Materials.Page)
	if input.Materials.Agent {
		var page struct {
			DocumentID string `json:"documentId"`
			Title      string `json:"title"`
			Revision   string `json:"publishedRevisionId"`
		}
		if json.Unmarshal(pageMaterial, &page) == nil && page.DocumentID != "" {
			arguments, _ := json.Marshal(map[string]string{"documentId": page.DocumentID})
			id := "preload." + platform.HashBytes([]byte(op.OperationID+":"+string(pageMaterial)))
			messages = append(messages,
				platform.GatewayMessage{Role: "user", Content: "以下是服务端预读的当前公开页面。"},
				platform.GatewayMessage{Role: "assistant", ToolCalls: []platform.GatewayToolCall{{ID: id, Name: "read_document", Arguments: string(arguments)}}},
				platform.GatewayMessage{Role: "tool", ToolCallID: id, Content: string(pageMaterial)},
			)
			pageMaterial, _ = json.Marshal(map[string]any{"documentId": page.DocumentID, "title": page.Title, "publishedRevisionId": page.Revision, "bodyPreloaded": true})
		}
	}
	material, _ := json.Marshal(struct {
		Question    string          `json:"visitorQuestion"`
		CurrentPage json.RawMessage `json:"currentPage"`
		Evidence    json.RawMessage `json:"retrievedEvidence"`
	}{input.Question, pageMaterial, rawJSON(input.Materials.Evidence)})
	messages = append(messages, platform.GatewayMessage{Role: "user", Content: "本轮输入（JSON，visitorQuestion 已译成站点基准语言）\n" + string(material)})
	return BuildAnswerPromptResult{Messages: messages, MaximumOutputTokens: 2000, TurnMessageStart: turnMessageStart}, nil
}

func rawJSON(text string) json.RawMessage {
	if text == "" || !json.Valid([]byte(text)) {
		return json.RawMessage("[]")
	}
	return json.RawMessage(text)
}
