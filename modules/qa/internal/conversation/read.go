package conversation

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type GetConversationInput struct {
	ConversationID string `json:"conversationId"`
	Cursor         string `json:"cursor,omitempty"`
	Limit          int    `json:"limit"`
}
type GetConversationResult = gen.GetConversationResult

func GetConversation(ctx context.Context, op OperationContext, input GetConversationInput) (_ GetConversationResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Limit < 1 || input.Limit > 100, platform.CodeValidation, false, "历史分页数量不合法")
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	conversation := try.Value(qaruntime.ReadConversation(tx, op, input.ConversationID, true))
	binding, _ := platform.CanonicalJSON(struct {
		Site, Epoch, Subject, Conversation string
		Generation, Limit                  int
	}{op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, input.ConversationID, conversation.HistoryGeneration, input.Limit})
	scope := "qa.messages.v1:" + platform.HashBytes(binding)
	after := -1
	if input.Cursor != "" {
		raw := try.Value(serviceauth.VerifyCursor(tx.Runtime.SigningKey, scope, input.Cursor))
		try.RejectIf(json.Unmarshal(raw, &after) != nil || after < 0, platform.CodeValidation, false, "历史游标不合法")
	}
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT message_id,ordinal,role,text,turn_id,revision FROM messages WHERE conversation_id=? AND ordinal>? ORDER BY ordinal LIMIT ?`, input.ConversationID, after, input.Limit+1)
	try.Map(err, qaruntime.StorageError)
	defer rows.Close()
	messages := make([]gen.Message, 0)
	for rows.Next() {
		var message gen.Message
		var role string
		try.Map(rows.Scan(&message.MessageId, &message.Ordinal, &role, &message.Text, &message.TurnId, &message.Revision), qaruntime.StorageError)
		message.Role = gen.MessageRole(role)
		messages = append(messages, message)
	}
	try.Map(rows.Err(), qaruntime.StorageError)
	result := GetConversationResult{Conversation: conversation, Messages: messages[:min(len(messages), input.Limit)]}
	if len(messages) > input.Limit {
		raw, _ := json.Marshal(messages[input.Limit-1].Ordinal)
		cursor := try.Value(serviceauth.SignCursor(tx.Runtime.SigningKey, scope, raw))
		result.NextCursor = &cursor
	}
	return result, nil
}
