package history

import (
	"context"
	"encoding/json"
	"regexp"

	"nice-wiki/libs/platform"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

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
func LoadConversation(ctx context.Context, op OperationContext, conversationID, turnID, guideVersion string) (Conversation, error) {
	tx, err := qaruntime.BeginRead(ctx, op)
	if err != nil {
		return Conversation{}, err
	}
	defer tx.Close()
	conversation := Conversation{ID: conversationID, ModelTexts: map[string]string{}, AgentTurns: map[string]AgentTurn{}}
	if err := tx.Tx.QueryRowContext(tx.Context, `SELECT summary,summary_hash,summary_until,history_generation FROM conversations WHERE conversation_id=?`, conversationID).Scan(&conversation.Summary, &conversation.SummaryHash, &conversation.SummaryUntil, &conversation.Generation); err != nil {
		return Conversation{}, qaruntime.StorageError(err)
	}
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT message_id,ordinal,role,text,turn_id,revision,model_text,agent_messages_json FROM messages WHERE conversation_id=? AND turn_id<>? AND ordinal>=? ORDER BY ordinal`, conversationID, turnID, conversation.SummaryUntil)
	if err != nil {
		return Conversation{}, qaruntime.StorageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var message gen.Message
		var modelText string
		var agentRaw []byte
		if err := rows.Scan(&message.MessageId, &message.Ordinal, &message.Role, &message.Text, &message.TurnId, &message.Revision, &modelText, &agentRaw); err != nil {
			return Conversation{}, qaruntime.StorageError(err)
		}
		if len(agentRaw) > 0 {
			var agent AgentTurn
			if json.Unmarshal(agentRaw, &agent) != nil || len(agent.Messages) == 0 || agent.Messages[0].Role != "user" {
				return Conversation{}, platform.NewError(platform.CodeIntegrityError, false, "历史工具消息损坏")
			}
			conversation.AgentTurns[message.MessageId] = agent
		}
		message.Text = citationMarker.ReplaceAllString(message.Text, "")
		if modelText != "" {
			conversation.ModelTexts[message.MessageId] = modelText
		}
		conversation.Messages = append(conversation.Messages, message)
	}
	if err := rows.Err(); err != nil {
		return Conversation{}, qaruntime.StorageError(err)
	}
	english, err := tx.Tx.QueryContext(tx.Context, `SELECT english_question FROM turns WHERE conversation_id=? AND turn_id<>? AND english_question<>'' ORDER BY created_ns DESC LIMIT 4`, conversationID, turnID)
	if err != nil {
		return Conversation{}, qaruntime.StorageError(err)
	}
	defer english.Close()
	for english.Next() {
		var question string
		if err := english.Scan(&question); err != nil {
			return Conversation{}, qaruntime.StorageError(err)
		}
		conversation.EnglishQuestions = append([]string{question}, conversation.EnglishQuestions...)
	}
	if err := english.Err(); err != nil {
		return Conversation{}, qaruntime.StorageError(err)
	}
	english.Close()
	tx.Close()
	conversation.matchGuide(guideVersion)
	if err := conversation.validateAgentSources(ctx, op); err != nil {
		return Conversation{}, err
	}
	return conversation, nil
}
