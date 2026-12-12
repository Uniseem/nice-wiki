package turn

import (
	"context"
	"database/sql"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"nice-wiki/modules/qa/internal/stream"
	"strings"
	"time"
	"unicode/utf8"
)

type CompleteTurnInput struct {
	TurnID     string         `json:"turnId"`
	Answer     string         `json:"answer"`
	Citations  []gen.Citation `json:"citations"`
	LeaseID    string         `json:"leaseId"`
	AnswerKind string         `json:"answerKind"`
	TokenCount int            `json:"tokenCount"`
}
type CompleteTurnResult struct {
	Turn    gen.Turn    `json:"turn"`
	Message gen.Message `json:"message"`
}

func CompleteTurn(ctx context.Context, op OperationContext, input CompleteTurnInput) (_ CompleteTurnResult, caught error) {
	defer try.Return(&caught)
	read := try.Value(qaruntime.BeginRead(ctx, op))
	record, err := qaruntime.ReadTurn(read, op, input.TurnID, false)
	read.Close()
	try.Check(err)
	try.RejectIf(record.Operation.RootOperationID != op.RootOperationID, platform.CodeForbidden, false, "答案结果不属于原问答根操作")
	if record.State == "completed" {
		return replayCompletedTurn(ctx, op, record, input)
	}
	try.Check(qaruntime.CheckTurnLease(record, input.LeaseID))
	citations, err := qaruntime.ValidateCitations(ctx, op, input.Citations, record.Language)
	try.Check(err)
	tx, err := qaruntime.BeginWrite(ctx, op)
	try.Check(err)
	defer tx.Close()
	current, err := qaruntime.ReadTurn(tx, op, input.TurnID, false)
	try.Check(err)
	if current.State == "completed" {
		tx.Close()
		return replayCompletedTurn(ctx, op, current, input)
	}
	try.Check(qaruntime.CheckTurnLease(current, input.LeaseID))
	conversation, err := qaruntime.ReadConversation(tx, op, current.Turn.ConversationId, false)
	try.Check(err)
	try.RejectIf(conversation.VisitorSubject != current.SubjectID, platform.CodeIntegrityError, false, "答案会话拥有者不一致")
	var ordinal int
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT COALESCE(MAX(ordinal)+1,0) FROM messages WHERE conversation_id=?`, conversation.ConversationId).Scan(&ordinal), qaruntime.StorageError)
	message := gen.Message{MessageId: "answer." + input.TurnID, Ordinal: ordinal, Role: gen.MessageRole("assistant"), Text: input.Answer, TurnId: input.TurnID, Revision: current.Turn.AnswerRevision + 1}
	if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO messages(message_id,conversation_id,ordinal,role,text,turn_id,revision,token_count) VALUES(?,?,?,?,?,?,?,?)`, message.MessageId, conversation.ConversationId, message.Ordinal, message.Role, message.Text, message.TurnId, message.Revision, input.TokenCount); err != nil {
		return CompleteTurnResult{}, qaruntime.StorageError(err)
	}
	current.Turn.State = gen.TurnState("completed")
	current.State = "completed"
	current.Turn.AnswerRevision = message.Revision
	current.Citations = citations
	current.AnswerKind = input.AnswerKind
	hashInput := input
	hashInput.LeaseID = ""
	canonical, _ := platform.CanonicalJSON(hashInput)
	current.CompletionHash = platform.HashBytes(canonical)
	current.TerminalNS = time.Now().UnixNano()
	for _, citation := range citations {
		try.Check(stream.SaveEvent(tx, &current, gen.AnswerEvent{Event: "citation", Citation: &citation}, "", nil))
	}
	try.Check(alignDeliveredAnswer(tx, &current, input.Answer))
	current.Answer = input.Answer
	try.Check(stream.SaveEvent(tx, &current, gen.AnswerEvent{Event: gen.AnswerEventEvent("completed"), Turn: &current.Turn}, "", nil))
	payload, _ := json.Marshal(struct {
		TurnID          string `json:"turnId"`
		ConversationID  string `json:"conversationId"`
		RootOperationID string `json:"rootOperationId"`
		AnswerRevision  int    `json:"answerRevision"`
		Language        string `json:"language"`
		CacheHit        string `json:"cacheHit"`
		DurationMS      int64  `json:"durationMs"`
		DataEpoch       string `json:"dataEpoch"`
		AnswerKind      string `json:"answerKind"`
	}{input.TurnID, conversation.ConversationId, op.RootOperationID, message.Revision, current.Language, string(current.Turn.CacheHit), max(0, (current.TerminalNS-current.CreatedNS)/int64(time.Millisecond)), op.DataEpoch, input.AnswerKind})
	try.Check(outbox.EnqueueEvent(tx.Tx, platform.EventEnvelope{EventID: "qa.complete." + input.TurnID, EventType: "qa.turn.completed", EventVersion: 1, Producer: "qa", SubjectID: input.TurnID, Revision: int64(message.Revision), OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: payload}))
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE conversations SET version=version+1 WHERE conversation_id=?`, conversation.ConversationId); err != nil {
		return CompleteTurnResult{}, qaruntime.StorageError(err)
	}
	try.Check(tx.Commit())
	tx.Close()
	try.Check(releaseTurnPermit(ctx, current))
	return CompleteTurnResult{Turn: current.Turn, Message: message}, nil
}

// replayCompletedTurn 终态回放仍补做guard释放，不追加消息/事件或延长任何费用许可。
func replayCompletedTurn(ctx context.Context, op OperationContext, record qaruntime.TurnRecord, input CompleteTurnInput) (_ CompleteTurnResult, caught error) {
	defer try.Return(&caught)
	hashInput := input
	hashInput.LeaseID = ""
	canonical, _ := platform.CanonicalJSON(hashInput)
	try.RejectIf(record.CompletionHash != platform.HashBytes(canonical), platform.CodeConflict, false, "已完成轮次不能覆盖为其他答案")
	tx, err := qaruntime.BeginRead(ctx, op)
	try.Check(err)
	var message gen.Message
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT message_id,ordinal,role,text,turn_id,revision FROM messages WHERE message_id=?`, "answer."+input.TurnID).Scan(&message.MessageId, &message.Ordinal, &message.Role, &message.Text, &message.TurnId, &message.Revision)
	tx.Close()
	try.RejectIf(err == sql.ErrNoRows, platform.CodeIntegrityError, false, "完成终态缺少原答案消息")
	try.Map(err, qaruntime.StorageError)
	try.Check(releaseTurnPermit(ctx, record))
	return CompleteTurnResult{Turn: record.Turn, Message: message}, nil
}

func releaseTurnPermit(ctx context.Context, record qaruntime.TurnRecord) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Guard == nil, platform.CodeDependencyUnavailable, false, "准入释放权威未装配")
	// 轮次常在原请求结束后才收尾（长回答、重启后收尾），原请求的截止时间早已过去，释放调用用新的短截止时间。
	op := record.Operation
	op.Deadline = time.Now().UTC().Add(15 * time.Second).Format(time.RFC3339Nano)
	raw := try.Value(runtime.Guard.ReleaseAdmission(qaruntime.ServiceReadContext(ctx, op), record.Permit.AdmissionID, struct{}{}, "qa.release."+record.Turn.TurnId))
	var response struct {
		Released bool `json:"released"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "GuardReleasePermitResult", raw, &response))
	try.RejectIf(!response.Released, platform.CodeDependencyUnavailable, false, "准入并发占位尚未释放")
	return nil
}

// alignDeliveredAnswer 让访客最终看到的文字与权威答案一致：模型极快完成、或断流后读到完整快照时，
// 已持久的 delta 可能为空或缺尾部。已送达的是答案前缀就补发剩下的部分；对不上就先发 invalidate 再整段重发。
func alignDeliveredAnswer(tx *qaruntime.Transaction, record *qaruntime.TurnRecord, answer string) (caught error) {
	defer try.Return(&caught)
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT event_json FROM turn_events WHERE turn_id=? ORDER BY sequence`, record.Turn.TurnId)
	try.Map(err, qaruntime.StorageError)
	var delivered strings.Builder
	for rows.Next() {
		var raw []byte
		var event gen.AnswerEvent
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return qaruntime.StorageError(err)
		}
		if json.Unmarshal(raw, &event) != nil {
			rows.Close()
			return platform.NewError(platform.CodeIntegrityError, false, "原流事件损坏")
		}
		switch event.Event {
		case "delta":
			if event.Delta != nil {
				delivered.WriteString(*event.Delta)
			}
		case "invalidate":
			delivered.Reset()
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return qaruntime.StorageError(err)
	}
	rows.Close()
	missing := answer
	if sent := delivered.String(); strings.HasPrefix(answer, sent) {
		missing = answer[len(sent):]
	} else if err := stream.SaveEvent(tx, record, gen.AnswerEvent{Event: gen.AnswerEventEvent("invalidate")}, "", nil); err != nil {
		return err
	}
	for missing != "" {
		cut := min(len(missing), 16384)
		for cut < len(missing) && !utf8.RuneStart(missing[cut]) {
			cut--
		}
		piece := missing[:cut]
		try.Check(stream.SaveEvent(tx, record, gen.AnswerEvent{Event: gen.AnswerEventEvent("delta"), Delta: &piece}, "", nil))
		missing = missing[cut:]
	}
	return nil
}
