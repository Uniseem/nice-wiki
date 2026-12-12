package feedback

import (
	"context"
	"database/sql"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type OperationContext = platform.OperationContext
type RecordFeedbackInput = gen.RecordFeedbackInput
type RecordFeedbackResult = gen.RecordFeedbackResult

func RecordFeedback(ctx context.Context, op OperationContext, input RecordFeedbackInput) (result RecordFeedbackResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()

	replay, err := qaruntime.ReplayReceipt(tx, op, "qa.RecordFeedback", input.IdempotencyKey, input, &result)
	try.Check(err)
	if replay {
		return result, nil
	}
	record, err := qaruntime.ReadTurn(tx, op, input.TurnId, true)
	try.Check(err)
	try.RejectIf(record.State != "completed" || record.Turn.AnswerRevision != input.AnswerRevision, platform.CodeVersionMismatch, false, "反馈答案版本不是当前完成答案")
	var version int
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT version FROM feedback WHERE turn_id=? AND visitor_subject=?`, input.TurnId, op.Actor.SubjectID).Scan(&version)
	if err != nil && err != sql.ErrNoRows {
		return result, qaruntime.StorageError(err)
	}
	version++
	err = platform.Exec(tx.Context, tx.Tx, `INSERT INTO feedback(turn_id,visitor_subject,answer_revision,value,version) VALUES(?,?,?,?,?) ON CONFLICT(turn_id,visitor_subject) DO UPDATE SET answer_revision=excluded.answer_revision,value=excluded.value,version=excluded.version`, input.TurnId, op.Actor.SubjectID, input.AnswerRevision, input.Value, version)
	try.Map(err, qaruntime.StorageError)
	payload, _ := json.Marshal(struct {
		TurnID          string `json:"turnId"`
		AnswerRevision  int    `json:"answerRevision"`
		Value           string `json:"value"`
		FeedbackVersion int    `json:"feedbackVersion"`
		DataEpoch       string `json:"dataEpoch"`
	}{input.TurnId, input.AnswerRevision, string(input.Value), version, op.DataEpoch})
	try.Check(outbox.EnqueueEvent(tx.Tx, platform.EventEnvelope{EventID: "qa.feedback." + platform.HashBytes(payload), EventType: "qa.feedback.changed", EventVersion: 1, Producer: "qa", SubjectID: input.TurnId, Revision: int64(version), OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: payload}))
	result = RecordFeedbackResult{Version: version, Value: gen.RecordFeedbackResultValue(input.Value)}
	if err := qaruntime.SaveReceipt(tx, op, "qa.RecordFeedback", input.IdempotencyKey, input, result); err != nil {
		return RecordFeedbackResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordFeedbackResult{}, err
	}
	return result, nil
}
