package history

import (
	"context"
	"encoding/json"
	"regexp"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type AgentTurn struct {
	State        json.RawMessage           `json:"state,omitempty"`
	Messages     []platform.GatewayMessage `json:"messages"`
	Citations    []gen.Citation            `json:"citations"`
	GuideVersion string                    `json:"guideVersion,omitempty"`
}

// ForGateway 从独立的服务端记录重放原生工具消息，访客原话永远只作为user文本。
func (c Conversation) ForGateway() []platform.GatewayMessage {
	checked := map[string]bool{}
	for _, message := range c.Messages {
		if _, exists := c.AgentTurns[message.MessageId]; exists {
			checked[message.TurnId] = true
		}
	}
	result := []platform.GatewayMessage{}
	for _, message := range c.Messages {
		if agent, exists := c.AgentTurns[message.MessageId]; exists {
			for _, item := range agent.Messages {
				if item.Role == "tool" {
					// 旧目录不跨轮保留；每轮都有当前全站指南，展开分区时重新读取。
					for _, prior := range agent.Messages {
						for _, call := range prior.ToolCalls {
							if call.ID == item.ToolCallID && call.Name == "read_guide" {
								item.Content = `{"message":"目录导航已由本轮全站AGENTS.md更新，需要分区细节时请重新read_guide。"}`
							}
						}
					}
				}
				result = append(result, item)
			}
			continue
		}
		// 原问题可帮助理解追问；历史回答随对应的工具记录和发布版本一起保留。
		if message.Role == "user" || checked[message.TurnId] {
			result = append(result, platform.GatewayMessage{Role: string(message.Role), Content: message.Text})
		}
	}
	return result
}

// matchGuide 丢弃含旧目录或概括的检查点和历史工具记录。旧版记录从保留的问题重新查阅。
func (c *Conversation) matchGuide(version string) {
	for id, turn := range c.AgentTurns {
		if version == "" || turn.GuideVersion != version {
			delete(c.AgentTurns, id)
			delete(c.ModelTexts, id)
		}
	}
}

func (c Conversation) AgentCitations() []gen.Citation {
	result := []gen.Citation{}
	seen := map[string]bool{}
	for _, message := range c.Messages {
		for _, citation := range c.AgentTurns[message.MessageId].Citations {
			if !seen[citation.CitationId] {
				seen[citation.CitationId] = true
				result = append(result, citation)
			}
		}
	}
	return result
}

// AgentState 只返回最后一轮经发布版本复核的原生检查点。
func (c Conversation) AgentState() string {
	for index := len(c.Messages) - 1; index >= 0; index-- {
		if turn, ok := c.AgentTurns[c.Messages[index].MessageId]; ok && len(turn.State) > 0 {
			return string(turn.State)
		}
	}
	return ""
}

// ForAgentGateway 只补检查点之后尚未进入原生会话的消息，避免再次发送全部原始历史。
func (c Conversation) ForAgentGateway() []platform.GatewayMessage {
	latest := -1
	for index, message := range c.Messages {
		if len(c.AgentTurns[message.MessageId].State) > 0 {
			latest = index
		}
	}
	if latest < 0 {
		return c.ForGateway()
	}
	turn := c.Messages[latest].TurnId
	remainder := c
	remainder.Messages = []gen.Message{}
	for _, message := range c.Messages[latest+1:] {
		if message.TurnId != turn {
			remainder.Messages = append(remainder.Messages, message)
		}
	}
	return remainder.ForGateway()
}

// validateAgentSources 批量核对原生历史材料，版本变化或撤回后不把旧正文交给下一轮模型。
func (c *Conversation) validateAgentSources(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	refs := []gen.PublishedRevisionRef{}
	seen := map[gen.PublishedRevisionRef]bool{}
	for _, turn := range c.AgentTurns {
		for _, citation := range turn.Citations {
			if !seen[citation.Document] {
				seen[citation.Document] = true
				refs = append(refs, citation.Document)
			}
		}
	}
	if len(refs) == 0 {
		return nil
	}
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Content == nil, platform.CodeDependencyUnavailable, false, "历史材料发布权威未装配")
	valid := map[gen.PublishedRevisionRef]bool{}
	for start := 0; start < len(refs); start += 100 {
		batch := refs[start:min(start+100, len(refs))]
		raw := try.Value(runtime.Content.ValidatePublications(qaruntime.ServiceReadContext(ctx, op), struct {
			Refs []gen.PublishedRevisionRef `json:"refs"`
		}{batch}))
		var response struct {
			Validations []struct {
				Reference gen.PublishedRevisionRef `json:"reference"`
				Visible   bool                     `json:"visible"`
				Matches   bool                     `json:"matchesCurrent"`
				Revision  int                      `json:"currentRevision"`
			} `json:"validations"`
		}
		try.Check(qaruntime.DecodeResponse(runtime, "ContentValidatePublicationsResult", raw, &response))
		try.RejectIf(len(response.Validations) != len(batch), platform.CodeIntegrityError, false, "历史材料发布核对不完整")
		for index, item := range response.Validations {
			try.RejectIf(item.Reference != batch[index], platform.CodeIntegrityError, false, "历史材料发布身份不一致")
			valid[item.Reference] = item.Visible && item.Matches && item.Revision == item.Reference.Revision
		}
	}
	for id, turn := range c.AgentTurns {
		for _, citation := range turn.Citations {
			if !valid[citation.Document] {
				delete(c.AgentTurns, id)
				delete(c.ModelTexts, id)
				break
			}
		}
	}
	return nil
}

func SaveAgentTurn(ctx context.Context, op OperationContext, turnID string, turn AgentTurn) (caught error) {
	defer try.Return(&caught)
	raw, err := json.Marshal(turn)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "本轮工具消息无法保存")
	tx, err := qaruntime.BeginWrite(ctx, op)
	try.Check(err)
	defer tx.Close()
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE messages SET agent_messages_json=? WHERE message_id=?`, raw, "question."+turnID); err != nil {
		return qaruntime.StorageError(err)
	}
	// 只保留最新完整 checkpoint，逐轮原始工具消息仍保留，避免重复保存累计上下文。
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE messages SET agent_messages_json=json_remove(agent_messages_json,'$.state') WHERE conversation_id=(SELECT conversation_id FROM messages WHERE message_id=?) AND message_id<>? AND json_valid(agent_messages_json) AND json_type(agent_messages_json,'$.state') IS NOT NULL`, "question."+turnID, "question."+turnID); err != nil {
		return qaruntime.StorageError(err)
	}
	return tx.Commit()
}

type OperationContext = platform.OperationContext

// Conversation 是一轮回答前的对话上下文：增量摘要，以及摘要之后按顺序的全部原样消息（不含本轮）。
type Conversation struct {
	ID           string
	Summary      string
	SummaryHash  string
	SummaryUntil int
	Generation   int
	Messages     []gen.Message
	// ModelTexts 保留旧格式问题快照。原生工具只重放来源已复核的 AgentTurns。
	ModelTexts map[string]string
	AgentTurns map[string]AgentTurn
	// EnglishQuestions 是此前最近几轮提问的英文译文（按时间顺序），只给决策模型看。
	EnglishQuestions []string
}

// citationMarker 匹配回答里各种写法的引用标识；历史回答去掉它们，免得模型把旧轮次的引用抄进新回答。
var citationMarker = regexp.MustCompile(`</?sup>|\[\[?[^\]\n]*\]?\]\(citation\.[0-9a-f]+\)|\[\[?citation\.[0-9a-f]+\]?\]|[(（]citation\.[0-9a-f]+[)）]|citation\.[0-9a-f]{8,64}`)

// LoadConversation 读取会话摘要和摘要之后的全部消息；不按条数截断，是否放得下由回答前的窗口检查决定。
func LoadConversation(ctx context.Context, op OperationContext, conversationID, turnID, guideVersion string) (_ Conversation, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	conversation := Conversation{ID: conversationID, ModelTexts: map[string]string{}, AgentTurns: map[string]AgentTurn{}}
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT summary,summary_hash,summary_until,history_generation FROM conversations WHERE conversation_id=?`, conversationID).Scan(&conversation.Summary, &conversation.SummaryHash, &conversation.SummaryUntil, &conversation.Generation), qaruntime.StorageError)
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT message_id,ordinal,role,text,turn_id,revision,model_text,agent_messages_json FROM messages WHERE conversation_id=? AND turn_id<>? AND ordinal>=? ORDER BY ordinal`, conversationID, turnID, conversation.SummaryUntil)
	try.Map(err, qaruntime.StorageError)
	defer rows.Close()
	for rows.Next() {
		var message gen.Message
		var modelText string
		var agentRaw []byte
		try.Map(rows.Scan(&message.MessageId, &message.Ordinal, &message.Role, &message.Text, &message.TurnId, &message.Revision, &modelText, &agentRaw), qaruntime.StorageError)
		if len(agentRaw) > 0 {
			var agent AgentTurn
			try.RejectIf(json.Unmarshal(agentRaw, &agent) != nil || len(agent.Messages) == 0 || agent.Messages[0].Role != "user", platform.CodeIntegrityError, false, "历史工具消息损坏")
			conversation.AgentTurns[message.MessageId] = agent
		}
		message.Text = citationMarker.ReplaceAllString(message.Text, "")
		if modelText != "" {
			conversation.ModelTexts[message.MessageId] = modelText
		}
		conversation.Messages = append(conversation.Messages, message)
	}
	try.Map(rows.Err(), qaruntime.StorageError)
	english, err := tx.Tx.QueryContext(tx.Context, `SELECT english_question FROM turns WHERE conversation_id=? AND turn_id<>? AND english_question<>'' ORDER BY created_ns DESC LIMIT 4`, conversationID, turnID)
	try.Map(err, qaruntime.StorageError)
	defer english.Close()
	for english.Next() {
		var question string
		try.Map(english.Scan(&question), qaruntime.StorageError)
		conversation.EnglishQuestions = append([]string{question}, conversation.EnglishQuestions...)
	}
	try.Map(english.Err(), qaruntime.StorageError)
	english.Close()
	tx.Close()
	conversation.matchGuide(guideVersion)
	try.Check(conversation.validateAgentSources(ctx, op))
	return conversation, nil
}
