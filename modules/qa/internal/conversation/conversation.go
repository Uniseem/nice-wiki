package conversation

import (
	"context"
	"encoding/json"
	"time"

	"golang.org/x/text/language"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/admission"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"nice-wiki/modules/qa/internal/turn"
)

type OperationContext = platform.OperationContext
type CreateConversationInput = gen.CreateConversationInput
type CreateConversationResult = gen.CreateConversationResult

func CreateConversation(ctx context.Context, op OperationContext, input CreateConversationInput) (_ CreateConversationResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal" || op.Actor.Kind != "visitor", platform.CodeForbidden, false, "仅允许当前伪名访客创建对话")
	try.RejectIf(input.Admission.RequestId != op.RootOperationID || input.Admission.Action != "qa.conversation" || input.Admission.SubjectId != op.Actor.SubjectID || input.Admission.DataEpoch != op.DataEpoch || input.Admission.Token != "", platform.CodeForbidden, false, "免费会话准入与原根、主体或代际不匹配")
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Guard == nil, platform.CodeDependencyUnavailable, false, "会话准入权威尚未装配")
	var result CreateConversationResult
	// 仅在本地提交/原回执读取结束后调用；重放补释放，不再次消费或创建会话。
	finish := func() (_ CreateConversationResult, caught error) {
		defer try.Return(&caught)
		raw := try.Value(runtime.Guard.ReleaseAdmission(qaruntime.ServiceReadContext(ctx, op), input.Admission.AdmissionId, struct{}{}, "qa.conversation.release."+platform.HashBytes([]byte(op.RootOperationID+":"+input.Admission.AdmissionId))))
		var released struct {
			Released bool `json:"released"`
		}
		try.Check(qaruntime.DecodeResponse(runtime, "GuardReleasePermitResult", raw, &released))
		try.RejectIf(!released.Released, platform.CodeDependencyUnavailable, false, "会话准入占位尚未释放")
		return result, nil
	}
	// 业务幂等只看访客提交的内容：准入是入口每次按原根交来的短期凭据，已与根操作绑定，不算业务输入。
	request := input
	request.Admission = gen.AdmissionPermit{}
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	replay, err := qaruntime.ReplayReceipt(tx, op, "qa.CreateConversation", input.IdempotencyKey, request, &result)
	tx.Close()
	if err != nil {
		return result, err
	}
	if replay {
		return finish()
	}
	// 入口为这次建会话领的准入没用上就被拒（语言不合法、准入校验不过）：释放占位，免得访客重试时被并发上限挡住。
	reject := func(cause error) (CreateConversationResult, error) {
		_, _ = finish()
		return CreateConversationResult{}, cause
	}
	tag, err := language.Parse(input.Language)
	if err != nil {
		return reject(platform.NewError(platform.CodeValidation, false, "对话语言不合法"))
	}
	// 生成DTO与平台标量同义，显式转换保留所有签名许可字段。
	permit := platform.AdmissionPermit{AdmissionID: input.Admission.AdmissionId, RequestID: input.Admission.RequestId, SubjectID: input.Admission.SubjectId, Action: input.Admission.Action, Token: input.Admission.Token, ExpiresAt: input.Admission.ExpiresAt.UTC().Format(time.RFC3339Nano), SessionBudgetScope: input.Admission.SessionBudgetScope, NetworkBudgetScope: input.Admission.NetworkBudgetScope, DataEpoch: input.Admission.DataEpoch, Audience: string(input.Admission.Audience)}
	if _, err := admission.ValidateAdmission(ctx, op, admission.ValidateAdmissionInput{Admission: permit, Action: "qa.conversation"}); err != nil {
		return reject(err)
	}
	tx, err = qaruntime.BeginWrite(ctx, op)
	if err != nil {
		return result, err
	}
	defer tx.Close()
	replay, err = qaruntime.ReplayReceipt(tx, op, "qa.CreateConversation", input.IdempotencyKey, request, &result)
	if err != nil {
		return result, err
	}
	if replay {
		tx.Close()
		return finish()
	}
	policy, err := qaruntime.ReadPolicy(tx)
	try.Check(err)
	retention := time.Duration(policy.RecordRetentionDays) * 24 * time.Hour
	result.Conversation = gen.Conversation{ConversationId: platform.NewIdentifier(), VisitorSubject: op.Actor.SubjectID, Language: tag.String(), State: gen.ConversationState("active"), Version: 1, HistoryGeneration: 0, ExpiresAt: time.Now().Add(retention).UTC()}
	_, err = tx.Tx.ExecContext(tx.Context, `INSERT INTO conversations(conversation_id,site_id,data_epoch,visitor_subject,language,state,version,history_generation,expires_at) VALUES(?,?,?,?,?,'active',1,0,?)`, result.Conversation.ConversationId, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, result.Conversation.Language, result.Conversation.ExpiresAt.UTC().Format(time.RFC3339Nano))
	try.Map(err, qaruntime.StorageError)
	try.Check(qaruntime.SaveReceipt(tx, op, "qa.CreateConversation", input.IdempotencyKey, request, result))
	try.Check(tx.Commit())
	tx.Close()
	return finish()
}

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

type DeleteConversationInput struct {
	ConversationId string `json:"conversationId"`
	IdempotencyKey string `json:"idempotencyKey"`
}
type DeleteConversationResult = gen.DeleteConversationResult

func DeleteConversation(ctx context.Context, op OperationContext, input DeleteConversationInput) (_ DeleteConversationResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	var result DeleteConversationResult
	replay, err := qaruntime.ReplayReceipt(tx, op, "qa.DeleteConversation", input.IdempotencyKey, input, &result)
	if err != nil {
		tx.Close()
		return result, err
	}
	if replay {
		tx.Close()
		return result, nil
	}
	if _, err := qaruntime.ReadConversation(tx, op, input.ConversationId, true); err != nil {
		tx.Close()
		return result, err
	}
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT turn_id FROM turns WHERE conversation_id=? AND state IN ('admitted','queued','retrieving','generating','cancelled') ORDER BY created_ns,turn_id`, input.ConversationId)
	if err != nil {
		tx.Close()
		return result, qaruntime.StorageError(err)
	}
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			tx.Close()
			return result, qaruntime.StorageError(err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	tx.Close()
	if err != nil {
		return result, qaruntime.StorageError(err)
	}
	for _, id := range ids {
		cancelled, err := turn.CancelTurn(ctx, op, turn.CancelTurnInput{TurnId: id, Reason: "conversation_deleted", IdempotencyKey: "qa.delete-turn." + id})
		if err != nil {
			return result, err
		}
		if string(cancelled.Turn.State) == "cancelled" {
			result.CancelledTurns++
		}
	}
	tx, err = qaruntime.BeginWrite(ctx, op)
	if err != nil {
		return result, err
	}
	defer tx.Close()
	replay, err = qaruntime.ReplayReceipt(tx, op, "qa.DeleteConversation", input.IdempotencyKey, input, &result)
	if err != nil {
		return result, err
	}
	if replay {
		return result, nil
	}
	if _, err := qaruntime.ReadConversation(tx, op, input.ConversationId, true); err != nil {
		return result, err
	}
	var active int
	if err := tx.Tx.QueryRowContext(tx.Context, `SELECT COUNT(*) FROM turns WHERE conversation_id=? AND state IN ('admitted','queued','retrieving','generating')`, input.ConversationId).Scan(&active); err != nil {
		return result, qaruntime.StorageError(err)
	}
	if active != 0 {
		return result, platform.NewError(platform.CodeConflict, false, "会话在清理期间又创建了活动轮次")
	}
	if err := qaruntime.RedactConversation(tx, input.ConversationId, "deleted"); err != nil {
		return result, err
	}
	result.Deleted = true
	try.Check(qaruntime.SaveReceipt(tx, op, "qa.DeleteConversation", input.IdempotencyKey, input, result))
	try.Check(tx.Commit())
	return result, nil
}
