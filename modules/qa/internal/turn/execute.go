package turn

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/piagent"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/answer"
	"nice-wiki/modules/qa/internal/gen"
	"nice-wiki/modules/qa/internal/history"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"nice-wiki/modules/qa/internal/stream"
)

// ExecuteTurn 在本进程里跑完一轮回答：预读当前页、自主查阅、风险上报、流式回答及引用终态；
// 任何失败都落 failed 终态并释放准入。currentDocument 是访客提问时所在页面（可为空）。
func ExecuteTurn(ctx context.Context, op platform.OperationContext, turnID, currentDocument string) {
	work, cancel := context.WithDeadline(ctx, mustDeadline(op))
	defer cancel()
	work = maintenance.WithPromptRun(work)
	if err := runTurn(work, op, turnID, currentDocument); err != nil {
		if os.Getenv("NW_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "问答轮次失败 turn=%s err=%v\n", turnID, err)
		}
		failTurn(ctx, op, turnID, err)
		fault := maintenance.FromError("qa", "answer-turn", turnID, err)
		if fault.Code != platform.CodeCancelled && fault.Code != platform.CodeRateLimited {
			fault.PromptVersions = maintenance.PromptVersions(work)
			maintenance.Report(op, fault)
		}
	}
}

func mustDeadline(op platform.OperationContext) time.Time {
	deadline, err := platform.ParseTimestamp(op.Deadline)
	if err != nil {
		return time.Now().Add(time.Minute)
	}
	return deadline
}

// running 记着本进程里正在执行的轮次，取消接口据此直接中断在途步骤和模型调用。
var running sync.Map

var errTurnCancelled = platform.NewError(platform.CodeCancelled, false, "问答轮次已取消")

// stopRunningTurn 中断本进程里正在执行的轮次；没有在执行（已结束或在别处）时什么也不做。
func stopRunningTurn(turnID string, cause error) {
	if stop, ok := running.Load(turnID); ok {
		stop.(context.CancelCauseFunc)(cause)
	}
}

func runTurn(parent context.Context, op platform.OperationContext, turnID, currentDocument string) (err error) {
	runtime, err := qaruntime.FromContext(parent)
	if err != nil {
		return err
	}
	turnCtx, stop := context.WithCancelCause(parent)
	running.Store(turnID, stop)
	defer func() {
		running.Delete(turnID)
		// 被取消或续租被拒而中断的，报告真正的原因，而不是某一步看到的“上下文已取消”。
		if err != nil && turnCtx.Err() != nil {
			if cause := context.Cause(turnCtx); cause != nil {
				err = cause
			}
		}
		stop(nil)
	}()
	ctx := turnCtx
	lease := platform.NewIdentifier()
	record, err := takeLease(ctx, op, turnID, lease, "retrieving")
	if err != nil {
		return err
	}
	runtime.SetPermit(record.Permit)
	stopRenew := make(chan struct{})
	defer close(stopRenew)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopRenew:
				return
			case <-ticker.C:
				_ = renewLease(ctx, op, turnID, lease)
				if err := renewPermit(ctx, runtime, record); err != nil {
					stop(err)
					return
				}
			}
		}
	}()
	runtime.OnModelAccepted = func(id platform.Identifier) error {
		return recordInvocation(ctx, op, turnID, id)
	}
	runtime.OnModelEvent = func(event platform.StreamEvent) error {
		if event.Event == platform.StreamDelta && event.Delta != "" {
			delta := event.Delta
			_, err := stream.AppendAnswerEvent(ctx, op, stream.AppendAnswerEventInput{TurnID: turnID, LeaseID: lease, Event: gen.AnswerEvent{Event: gen.AnswerEventEvent("delta"), Delta: &delta}})
			return err
		}
		return nil
	}
	ctx = qaruntime.WithRuntime(ctx, runtime)
	progress := &turnProgress{op: op, turnID: turnID, lease: lease, started: map[string]time.Time{}}
	progress.emit(ctx, "prepare", gen.AnswerStep{Key: gen.Understand, Status: gen.AnswerStepStatusRunning, Title: "准备回答"})

	resolved, err := ResolveTurnContext(ctx, op, ResolveTurnContextInput{TurnID: turnID, Language: record.Language, LeaseID: lease})
	if err != nil {
		return err
	}
	progress.emit(ctx, "prepare", gen.AnswerStep{Key: gen.Understand, Status: gen.AnswerStepStatusDone, Title: "准备回答"})
	step := func(key gen.AnswerStepKey, status gen.AnswerStepStatus, title, detail string, items []string) {
		progress.stage(ctx, key, status, title, detail, items)
	}
	task, profile := "qa.answer", string(resolved.Policy.ProfileId)
	if routed, err := qaruntime.ResolveTaskProfile(ctx, op, "qa.answer"); err == nil {
		profile = routed
	}
	step(gen.Understand, gen.AnswerStepStatusRunning, "理解问题", "", nil)
	step(gen.Search, gen.AnswerStepStatusRunning, "阅读全站指南", "", nil)
	if currentDocument != "" {
		step(gen.Page, gen.AnswerStepStatusRunning, "阅读当前页面", "", nil)
	}
	var question, pageTitle, siteOverview string
	var guide answer.AgentToolResult
	var conversation history.Conversation
	page := answer.RetrieveEvidenceResult{Citations: []gen.Citation{}, EvidenceText: "[]"}
	prepare := []func(context.Context) error{
		func(work context.Context) error {
			var err error
			question, err = answer.TranslateQuestion(work, op, record.Question)
			return err
		},
		func(work context.Context) error {
			guideBytes := 16000
			if window, err := qaruntime.ResolveTaskWindow(work, op, task); err == nil && window > 0 {
				guideBytes = min(guideBytes, max(4096, window/5))
			}
			guide, _ = answer.ReadAgentGuide(work, op, "", 0, guideBytes)
			siteOverview = qaruntime.ReadSiteOverview(work, op)
			var err error
			conversation, err = history.LoadConversation(work, op, record.Turn.ConversationId, turnID, guide.Version)
			return err
		},
	}
	if currentDocument != "" {
		prepare = append(prepare, func(work context.Context) error {
			budget := materialBudget(work, op, resolved.Policy, task)
			read, title, err := answer.ReadCurrentPage(work, op, answer.ReadDocumentsInput{TurnID: turnID, DocumentIDs: []string{currentDocument}, Language: record.Language, MaximumTokens: budget})
			if err == nil {
				page, pageTitle = read, title
			}
			return nil
		})
	}
	if err := platform.RunParallel(ctx, len(prepare), len(prepare), func(work context.Context, index int) error {
		return prepare[index](work)
	}); err != nil {
		return err
	}
	step(gen.Understand, gen.AnswerStepStatusDone, "理解问题", "", nil)
	if currentDocument != "" {
		if pageTitle != "" {
			step(gen.Page, gen.AnswerStepStatusDone, "阅读当前页面", "", []string{pageTitle})
		} else {
			step(gen.Page, gen.AnswerStepStatusSkipped, "阅读当前页面", "", nil)
		}
	}
	if guide.Content != "" {
		step(gen.Search, gen.AnswerStepStatusDone, "阅读全站指南", "", []string{guide.Title})
	} else {
		step(gen.Search, gen.AnswerStepStatusSkipped, "阅读全站指南", "", nil)
	}
	if _, err := takeState(ctx, op, turnID, lease, "generating"); err != nil {
		return err
	}
	materials := answer.Materials{Overview: siteOverview, Page: page.EvidenceText, Evidence: "[]", Agent: true, Guide: guide.Content}
	prompt, err := answerPrompt(ctx, op, question, resolved, materials, conversation)
	if err != nil {
		return err
	}
	// 自动压缩（照 pi）：整段上下文估算超过“回答模型窗口减预留”时，把较早的轮次写成摘要再重建提示。
	// 摘要失败就照旧带原样历史，超出窗口的部分仍由 pi 循环从最早的轮次丢起。
	if model, err := qaruntime.ResolveTaskModel(ctx, op, task); err == nil && resolved.Policy.CompactionEnabled && len(conversation.Messages) > 0 &&
		piagent.ShouldCompact(piagent.EstimateTokens(prompt.Messages), model.ContextWindow) {
		progress.emit(ctx, "compact", gen.AnswerStep{Key: gen.Understand, Status: gen.AnswerStepStatusRunning, Title: "压缩早期对话"})
		compacted, err := history.Compact(ctx, op, conversation, task, profile, piagent.KeepRecent(model.ContextWindow))
		status := gen.AnswerStepStatusDone
		if err != nil {
			status = gen.AnswerStepStatusSkipped
		} else if compacted.SummaryUntil != conversation.SummaryUntil {
			conversation = compacted
			if prompt, err = answerPrompt(ctx, op, question, resolved, materials, conversation); err != nil {
				return err
			}
		}
		progress.emit(ctx, "compact", gen.AnswerStep{Key: gen.Understand, Status: status, Title: "压缩早期对话"})
	}
	// 保留原有问题快照字段；原生工具历史在独立列保存，后续轮次先复核来源再重放。
	if err := saveModelText(ctx, op, turnID, prompt.Messages[len(prompt.Messages)-1].Content); err != nil {
		return err
	}
	generated, err := answer.GenerateAgentAnswer(ctx, op, answer.AgentAnswerInput{
		TurnID: turnID, TaskID: task, ProfileID: profile, Language: record.Language, Policy: resolved.Policy, Prompt: prompt,
		Citations: append(page.Citations, conversation.AgentCitations()...),
		OnModelStart: func(ctx context.Context, round int) error {
			progress.model(ctx, round, nil)
			return nil
		},
		OnModelDone: func(ctx context.Context, round int, output platform.ModelOutput) error {
			progress.model(ctx, round, &output)
			return nil
		},
		OnToolRound: func(ctx context.Context, output platform.ModelOutput) error {
			if output.Text != nil && *output.Text != "" {
				_, err := stream.AppendAnswerEvent(ctx, op, stream.AppendAnswerEventInput{TurnID: turnID, LeaseID: lease, Event: gen.AnswerEvent{Event: "invalidate"}})
				return err
			}
			return nil
		},
		OnToolStart: func(ctx context.Context, call platform.GatewayToolCall) error {
			progress.tool(ctx, call, nil)
			return nil
		},
		OnToolDone: func(ctx context.Context, call platform.GatewayToolCall, result piagent.ToolOutcome) error {
			progress.tool(ctx, call, &result)
			return nil
		},
	})
	if err != nil {
		return err
	}
	step(gen.Answer, gen.AnswerStepStatusRunning, "整理引用", "", nil)
	text, citations := answer.FinalizeCitations(generated.Text, generated.Citations)
	if err := history.SaveAgentTurn(ctx, op, turnID, history.AgentTurn{Messages: generated.Messages, Citations: generated.Citations, GuideVersion: guide.Version}); err != nil {
		return err
	}
	if err := saveAgentCounters(ctx, op, turnID, lease, generated.Rounds, generated.ToolCalls); err != nil {
		return err
	}
	step(gen.Answer, gen.AnswerStepStatusDone, "整理引用", "", nil)
	kind := "answered"
	if len(citations) == 0 {
		kind = "no_evidence"
	}
	if _, err = CompleteTurn(ctx, op, CompleteTurnInput{TurnID: turnID, Answer: text, Citations: citations, LeaseID: lease, AnswerKind: kind, TokenCount: len(text)/4 + 1}); err != nil {
		return err
	}
	return nil
}

func saveAgentCounters(ctx context.Context, op platform.OperationContext, turnID, lease string, rounds, calls int) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE turns SET rounds=?,tool_calls=? WHERE turn_id=? AND lease_id=?`, rounds, calls, turnID, lease), qaruntime.StorageError)
	return tx.Commit()
}

// takeLease 取得执行租约并进入新状态；轮次已终止则放弃执行。
func takeLease(ctx context.Context, op platform.OperationContext, turnID, lease, state string) (_ qaruntime.TurnRecord, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	record, err := qaruntime.ReadTurn(tx, op, turnID, false)
	if err != nil {
		return record, err
	}
	if qaruntime.IsTerminal(record.State) || record.CancelRequested {
		return record, platform.NewError(platform.CodeCancelled, false, "问答轮次已终止")
	}
	until := time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano)
	if err := platform.Exec(tx.Context, tx.Tx, `UPDATE turns SET lease_id=?,lease_until=? WHERE turn_id=?`, lease, until, turnID); err != nil {
		return record, qaruntime.StorageError(err)
	}
	record.LeaseID, record.LeaseUntil = lease, until
	record.Turn.State, record.State = gen.TurnState(state), state
	if err := stream.SaveEvent(tx, &record, gen.AnswerEvent{Event: gen.AnswerEventEvent("progress"), Turn: &record.Turn}, "", nil); err != nil {
		return record, err
	}
	return record, tx.Commit()
}

func renewLease(ctx context.Context, op platform.OperationContext, turnID, lease string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	until := time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano)
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE turns SET lease_until=? WHERE turn_id=? AND lease_id=?`, until, turnID, lease), qaruntime.StorageError)
	return tx.Commit()
}

// renewPermit 在原根和风控允许的最长窗口内续租准入，换上新签的许可。
// 风控明确拒绝（封禁、到期、已释放）时返回错误，本轮随即停止，不再发起新的付费步骤；连不上风控就等下一次再试。
func renewPermit(ctx context.Context, runtime qaruntime.Runtime, record qaruntime.TurnRecord) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(runtime.Guard == nil, platform.CodeDependencyUnavailable, false, "准入续租权威未装配")
	op := record.Operation
	op.Deadline = time.Now().UTC().Add(10 * time.Second).Format(time.RFC3339Nano)
	raw, err := runtime.Guard.RenewAdmission(qaruntime.ServiceReadContext(ctx, op), record.Permit.AdmissionID, struct{}{}, "qa.renew."+platform.NewIdentifier())
	if err != nil {
		var problem *platform.Error
		if errors.As(err, &problem) && !problem.Retryable {
			return err
		}
		return nil
	}
	var response struct {
		Permit platform.AdmissionPermit `json:"permit"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "GuardRenewPermitResult", raw, &response))
	runtime.SetPermit(response.Permit)
	return nil
}

// recordInvocation 把网关已接受的模型调用记进轮次，取消时逐个取消；轮次已取消就拒绝，平台随即取消这次调用。
func recordInvocation(ctx context.Context, op platform.OperationContext, turnID string, id platform.Identifier) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	record := try.Value(qaruntime.ReadTurn(tx, op, turnID, false))
	if qaruntime.IsTerminal(record.State) || record.CancelRequested {
		return errTurnCancelled
	}
	if slices.Contains(record.InvocationIDs, id) {
		return nil
	}
	raw, _ := json.Marshal(append(record.InvocationIDs, id))
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE turns SET invocation_ids_json=? WHERE turn_id=?`, string(raw), turnID), qaruntime.StorageError)
	return tx.Commit()
}

func takeState(ctx context.Context, op platform.OperationContext, turnID, lease, state string) (_ qaruntime.TurnRecord, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	record, err := qaruntime.ReadTurn(tx, op, turnID, false)
	if err != nil {
		return record, err
	}
	if err := qaruntime.CheckTurnLease(record, lease); err != nil {
		return record, err
	}
	record.Turn.State, record.State = gen.TurnState(state), state
	if err := stream.SaveEvent(tx, &record, gen.AnswerEvent{Event: gen.AnswerEventEvent("progress"), Turn: &record.Turn}, "", nil); err != nil {
		return record, err
	}
	return record, tx.Commit()
}

// answerPrompt 带上会话摘要和摘要之后的原样历史；仍超出模型窗口时 pi 循环从最早的轮次丢起。
func answerPrompt(ctx context.Context, op platform.OperationContext, question string, resolved ResolveTurnContextResult, materials answer.Materials, conversation history.Conversation) (answer.BuildAnswerPromptResult, error) {
	return answer.BuildAnswerPrompt(ctx, op, answer.BuildAnswerPromptInput{Question: question, Memory: resolved.Memory, Materials: materials, Summary: conversation.Summary, GatewayHistory: conversation.ForGateway()})
}

// saveModelText 保留本轮问题快照；原生历史重放使用独立的agent_messages_json。
func saveModelText(ctx context.Context, op platform.OperationContext, turnID, text string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE messages SET model_text=? WHERE message_id=?`, text, "question."+turnID), qaruntime.StorageError)
	return tx.Commit()
}

// citedTitles 是命中片段所在文档的标题（去重、保持顺序，最多 8 个），给访客看检索到了什么。
func citedTitles(citations []gen.Citation) []string {
	seen := map[string]bool{}
	titles := []string{}
	for _, citation := range citations {
		if citation.Title == "" || seen[citation.Title] || len(titles) >= 8 {
			continue
		}
		seen[citation.Title] = true
		titles = append(titles, platform.Clip(citation.Title, 300))
	}
	return titles
}

// materialBudget 仅分配当前页预读份额，不缩小 Agent 的完整上下文窗口。
func materialBudget(ctx context.Context, op platform.OperationContext, policy gen.TypesQaPolicy, task string) int {
	window, err := qaruntime.ResolveTaskWindow(ctx, op, task)
	if err != nil {
		return 4096
	}
	return max(1, (window-policy.MaximumOutputTokens)/4)
}

// FailInterruptedTurns 收尾上次进程留下的未终止轮次：执行它们的协程已随进程退出，落 failed 并释放准入，同会话才能继续提问。
// 只收尾、不重新执行，不会用新的幂等键再花一次钱。
func FailInterruptedTurns(ctx context.Context, op platform.OperationContext, startedNS int64) (caught error) {
	defer try.Return(&caught)
	read := try.Value(qaruntime.BeginRead(ctx, op))
	rows, err := read.Tx.QueryContext(read.Context, `SELECT turn_id FROM turns WHERE site_id=? AND data_epoch=? AND state NOT IN ('completed','cancelled','failed','invalidated') AND created_ns<?`, op.Actor.SiteID, op.DataEpoch, startedNS)
	if err != nil {
		read.Close()
		return qaruntime.StorageError(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	read.Close()
	try.Map(err, qaruntime.StorageError)
	for _, id := range ids {
		failTurn(ctx, op, id, platform.NewError(platform.CodeDependencyUnavailable, true, "服务重启，回答已中断"))
	}
	return nil
}

// failTurn 把未终止的轮次落成 failed，并尽量释放准入占位。
func failTurn(ctx context.Context, op platform.OperationContext, turnID string, cause error) {
	code := platform.CodeInternal
	var rateLimitMessage *string
	var failure *platform.Error
	if errors.As(cause, &failure) {
		code = failure.Code
		if code == platform.CodeRateLimited {
			rateLimitMessage = &failure.Message
		}
	}
	work, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tx, err := qaruntime.BeginWrite(work, op)
	if err != nil {
		return
	}
	defer tx.Close()
	record, err := qaruntime.ReadTurn(tx, op, turnID, false)
	if err != nil || qaruntime.IsTerminal(record.State) {
		return
	}
	record.Turn.State, record.State = gen.TurnState("failed"), "failed"
	record.AnswerKind = "failed"
	record.TerminalNS = time.Now().UnixNano()
	if err := stream.SaveEvent(tx, &record, gen.AnswerEvent{Event: gen.AnswerEventEvent("failed"), Turn: &record.Turn, Code: &code, RateLimitMessage: rateLimitMessage}, "", nil); err != nil {
		return
	}
	if tx.Commit() != nil {
		return
	}
	tx.Close()
	_ = releaseTurnPermit(work, record)
}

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

func CompleteTurn(ctx context.Context, op platform.OperationContext, input CompleteTurnInput) (_ CompleteTurnResult, caught error) {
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
	citations := try.Value(qaruntime.ValidateCitations(ctx, op, input.Citations, record.Language))
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	current := try.Value(qaruntime.ReadTurn(tx, op, input.TurnID, false))
	if current.State == "completed" {
		tx.Close()
		return replayCompletedTurn(ctx, op, current, input)
	}
	try.Check(qaruntime.CheckTurnLease(current, input.LeaseID))
	conversation := try.Value(qaruntime.ReadConversation(tx, op, current.Turn.ConversationId, false))
	try.RejectIf(conversation.VisitorSubject != current.SubjectID, platform.CodeIntegrityError, false, "答案会话拥有者不一致")
	var ordinal int
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT COALESCE(MAX(ordinal)+1,0) FROM messages WHERE conversation_id=?`, conversation.ConversationId).Scan(&ordinal), qaruntime.StorageError)
	message := gen.Message{MessageId: "answer." + input.TurnID, Ordinal: ordinal, Role: gen.MessageRole("assistant"), Text: input.Answer, TurnId: input.TurnID, Revision: current.Turn.AnswerRevision + 1}
	try.Map(platform.Exec(tx.Context, tx.Tx, `INSERT INTO messages(message_id,conversation_id,ordinal,role,text,turn_id,revision,token_count) VALUES(?,?,?,?,?,?,?,?)`, message.MessageId, conversation.ConversationId, message.Ordinal, message.Role, message.Text, message.TurnId, message.Revision, input.TokenCount), qaruntime.StorageError)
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
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE conversations SET version=version+1 WHERE conversation_id=?`, conversation.ConversationId), qaruntime.StorageError)
	try.Check(tx.Commit())
	tx.Close()
	try.Check(releaseTurnPermit(ctx, current))
	return CompleteTurnResult{Turn: current.Turn, Message: message}, nil
}

// replayCompletedTurn 终态回放仍补做guard释放，不追加消息/事件或延长任何费用许可。
func replayCompletedTurn(ctx context.Context, op platform.OperationContext, record qaruntime.TurnRecord, input CompleteTurnInput) (_ CompleteTurnResult, caught error) {
	defer try.Return(&caught)
	hashInput := input
	hashInput.LeaseID = ""
	canonical, _ := platform.CanonicalJSON(hashInput)
	try.RejectIf(record.CompletionHash != platform.HashBytes(canonical), platform.CodeConflict, false, "已完成轮次不能覆盖为其他答案")
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	var message gen.Message
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT message_id,ordinal,role,text,turn_id,revision FROM messages WHERE message_id=?`, "answer."+input.TurnID).Scan(&message.MessageId, &message.Ordinal, &message.Role, &message.Text, &message.TurnId, &message.Revision)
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
	var delivered strings.Builder
	for rows, queryErr := range platform.Rows(tx.Tx.QueryContext(tx.Context, `SELECT event_json FROM turn_events WHERE turn_id=? ORDER BY sequence`, record.Turn.TurnId)) {
		try.Map(queryErr, qaruntime.StorageError)
		var raw []byte
		var event gen.AnswerEvent
		try.Map(rows.Scan(&raw), qaruntime.StorageError)
		if json.Unmarshal(raw, &event) != nil {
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
