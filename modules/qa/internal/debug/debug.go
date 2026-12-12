package debug

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/modelagent"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/answer"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type CreateDebugTurnInput = gen.CreateDebugTurnInput
type CreateDebugTurnResult = gen.CreateDebugTurnResult

// CreateDebugTurn 管理员诊断：不经访客准入、不碰访客会话和缓存，运行同一只读agent，
// 结果（回答、引用、失败原因）写进隔离的诊断记录，保留 7 天。费用按“后台任务”类别计（管理员触发、无访客准入；网关把 admin-probe 限定在连接探测和记忆助手两条专用通道，调试没有借用它）。
func CreateDebugTurn(ctx context.Context, op OperationContext, input CreateDebugTurnInput) (_ CreateDebugTurnResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.debug"))
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.BaseLanguage == "", platform.CodeDependencyUnavailable, true, "站点基准语言暂不可读，请稍后再试")
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	var result CreateDebugTurnResult
	if replay, err := qaruntime.ReplayReceipt(tx, op, "qa.CreateDebugTurn", input.IdempotencyKey, input, &result); err != nil || replay {
		return result, err
	}
	policy := try.Value(qaruntime.ReadPolicy(tx))
	try.RejectIf(utf8.RuneCountInString(input.Question) > policy.MaximumQuestionCharacters, platform.CodeValidation, false, "诊断问题过长")
	debugID := platform.NewIdentifier()
	turn := gen.Turn{TurnId: platform.NewIdentifier(), ConversationId: debugID, RootOperationId: op.RootOperationID, State: gen.TurnState("queued"), QuestionHash: platform.HashBytes([]byte(input.Question)), ContextHash: platform.HashBytes(nil), CacheHit: gen.TurnCacheHit("none")}
	record := gen.DebugTurn{DebugId: debugID, ActorId: op.Actor.SubjectID, Namespace: gen.DebugTurnNamespace("debug"), Turn: turn, ExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour)}
	raw := try.Value(platform.CanonicalJSON(record))
	if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO debug_turns(debug_id,site_id,data_epoch,actor_id,debug_json,expires_ns) VALUES(?,?,?,?,?,?)`, debugID, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, raw, record.ExpiresAt.UnixNano()); err != nil {
		return CreateDebugTurnResult{}, qaruntime.StorageError(err)
	}
	result = CreateDebugTurnResult{Debug: record}
	try.Check(qaruntime.SaveReceipt(tx, op, "qa.CreateDebugTurn", input.IdempotencyKey, input, result))
	try.Check(tx.Commit())
	execution := op
	execution.Deadline = time.Now().UTC().Add(3 * time.Minute).Format(time.RFC3339Nano)
	execution.Actor.ExpiresAt = execution.Deadline
	go runDebugTurn(qaruntime.WithRuntime(context.Background(), runtime), execution, record, input, policy)
	return result, nil
}

func runDebugTurn(ctx context.Context, op OperationContext, record gen.DebugTurn, input CreateDebugTurnInput, policy gen.TypesQaPolicy) {
	work, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	sequence := 0
	emit := func(event gen.AnswerEvent) {
		sequence++
		event.Sequence = sequence
		raw, _ := platform.CanonicalJSON(event)
		tx, err := qaruntime.BeginWrite(work, op)
		if err != nil {
			return
		}
		defer tx.Close()
		if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO debug_events(debug_id,sequence,event_json) VALUES(?,?,?)`, record.DebugId, sequence, raw); err == nil {
			_ = tx.Commit()
		}
	}
	finish := func(state string, code string) {
		record.Turn.State = gen.TurnState(state)
		record.Turn.LastSequence = sequence + 1
		event := gen.AnswerEvent{Event: gen.AnswerEventEvent(map[string]string{"completed": "completed", "failed": "failed"}[state]), Turn: &record.Turn}
		if code != "" {
			event.Code = &code
		}
		emit(event)
		raw, _ := platform.CanonicalJSON(record)
		if tx, err := qaruntime.BeginWrite(work, op); err == nil {
			defer tx.Close()
			if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE debug_turns SET debug_json=? WHERE debug_id=?`, raw, record.DebugId); err == nil {
				_ = tx.Commit()
			}
		}
	}
	if err := executeDebug(work, op, record, input, policy, emit); err != nil {
		if os.Getenv("NW_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "诊断轮次失败 debug=%s costClass=%q err=%v\n", record.DebugId, op.CostClass, err)
		}
		code := platform.CodeInternal
		if failure, ok := err.(*platform.Error); ok {
			code = failure.Code
		}
		finish("failed", code)
		return
	}
	finish("completed", "")
}

func executeDebug(ctx context.Context, op OperationContext, record gen.DebugTurn, input CreateDebugTurnInput, policy gen.TypesQaPolicy, emit func(gen.AnswerEvent)) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	guide := try.Value(answer.ReadAgentGuide(ctx, op, "", 0, 16000))
	memory := qaruntime.MemoryContext{TaskID: "qa.answer", Language: input.Language}
	// 档位以模型接入里的任务分配为准（网关只接受与任务路线一致的档位），解析不到时才用请求里给的。
	profile := input.ProfileId
	if routed, err := qaruntime.ResolveTaskProfile(ctx, op, "qa.answer"); err == nil {
		profile = platform.Identifier(routed)
	}
	question := try.Value(answer.TranslateQuestion(ctx, op, input.Question))
	prompt := try.Value(answer.BuildAnswerPrompt(ctx, op, answer.BuildAnswerPromptInput{Question: question, Memory: memory, Materials: answer.Materials{Evidence: "[]", Agent: true, Guide: guide.Content}, History: []gen.Message{}}))
	runtime.OnModelEvent = func(event platform.StreamEvent) error {
		if event.Event == platform.StreamDelta && event.Delta != "" {
			text := event.Delta
			emit(gen.AnswerEvent{Event: "delta", Delta: &text})
		}
		return nil
	}
	ctx = qaruntime.WithRuntime(ctx, runtime)
	generated := try.Value(answer.GenerateAgentAnswer(ctx, op, answer.AgentAnswerInput{
		TurnID: record.Turn.TurnId, TaskID: "qa.answer", ProfileID: string(profile), Language: input.Language, Policy: policy, Prompt: prompt,
		OnToolRound: func(context.Context, platform.ModelOutput) error {
			emit(gen.AnswerEvent{Event: "invalidate"})
			return nil
		},
		OnToolDone: func(_ context.Context, _ platform.GatewayToolCall, tool modelagent.ToolResult) error {
			items := []string{tool.Title}
			emit(gen.AnswerEvent{Event: "step", Step: &gen.AnswerStep{Key: gen.Search, Status: gen.AnswerStepStatusDone, Title: "查阅文档", Items: &items}})
			return nil
		},
	}))
	text, citations := answer.FinalizeCitations(generated.Text, generated.Citations)
	checked := try.Value(qaruntime.ValidateCitations(ctx, op, citations, input.Language))
	if text != generated.Text {
		emit(gen.AnswerEvent{Event: "invalidate"})
		emit(gen.AnswerEvent{Event: "delta", Delta: &text})
	}
	for _, citation := range checked {
		c := citation
		emit(gen.AnswerEvent{Event: gen.AnswerEventEvent("citation"), Citation: &c})
	}
	return nil
}

type OperationContext = platform.OperationContext
type ReadDebugTurnInput struct {
	DebugID       string `json:"debugId"`
	AfterSequence int    `json:"afterSequence"`
}
type ReadDebugTurnResult = gen.ReadDebugTurnResult

func ReadDebugTurn(ctx context.Context, op OperationContext, input ReadDebugTurnInput) (_ ReadDebugTurnResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.debug"))
	tx, err := qaruntime.BeginRead(ctx, op)
	try.Check(err)
	defer tx.Close()
	var raw []byte
	var actor string
	var expires int64
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT debug_json,actor_id,expires_ns FROM debug_turns WHERE debug_id=? AND site_id=? AND data_epoch=?`, input.DebugID, op.Actor.SiteID, op.DataEpoch).Scan(&raw, &actor, &expires)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeNotFound, false, "隔离诊断不存在")
	try.Map(err, qaruntime.StorageError)
	try.RejectIf(actor != op.Actor.SubjectID && !slices.Contains(op.Actor.Grants, "model.manage"), platform.CodeForbidden, false, "只能读取自己创建的隔离诊断")
	try.RejectIf(expires <= time.Now().UnixNano(), platform.CodeGone, false, "隔离诊断已超过保留期")
	var record gen.DebugTurn
	try.Check(qaruntime.DecodeResponse(tx.Runtime, "QaDebugTurn", raw, &record))
	try.RejectIf(record.DebugId != input.DebugID || record.ActorId != actor || string(record.Namespace) != "debug", platform.CodeIntegrityError, false, "隔离诊断记录身份不一致")
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT event_json FROM debug_events WHERE debug_id=? AND sequence>? ORDER BY sequence LIMIT 256`, input.DebugID, input.AfterSequence)
	try.Map(err, qaruntime.StorageError)
	defer rows.Close()
	result := ReadDebugTurnResult{Debug: record, Events: make([]gen.AnswerEvent, 0)}
	last := input.AfterSequence
	for rows.Next() {
		var raw []byte
		var event gen.AnswerEvent
		try.Map(rows.Scan(&raw), qaruntime.StorageError)
		try.RejectIf(json.Unmarshal(raw, &event) != nil || event.Sequence != last+1, platform.CodeIntegrityError, false, "隔离诊断事件不连续")
		last = event.Sequence
		result.Events = append(result.Events, event)
	}
	try.Map(rows.Err(), qaruntime.StorageError)
	return result, nil
}
