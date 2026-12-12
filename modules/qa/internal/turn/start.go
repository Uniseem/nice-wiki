package turn

import (
	"context"
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/modelagent"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/admission"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"nice-wiki/modules/qa/internal/stream"
)

type StartTurnInput = gen.StartTurnInput
type StartTurnResult = gen.StartTurnResult

// StartTurn 接受访客提问：校验会话与准入、写入问题与 queued 轮次，随后在本进程里异步执行回答。
func StartTurn(ctx context.Context, op OperationContext, input StartTurnInput) (_ StartTurnResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal" || op.Actor.Kind != "visitor", platform.CodeForbidden, false, "仅允许当前伪名访客提问")
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.BaseLanguage == "", platform.CodeDependencyUnavailable, true, "站点基准语言暂不可读，请稍后再试")
	var result StartTurnResult
	// 业务幂等只看访客提交的内容：准入是入口每次按原根交来的短期凭据（续租还会改到期时间），不算业务输入。
	request := input
	request.Admission = gen.AdmissionPermit{}
	tx, err := qaruntime.BeginWrite(ctx, op)
	if err != nil {
		return result, err
	}
	replay, err := qaruntime.ReplayReceipt(tx, op, "qa.StartTurn", input.IdempotencyKey, request, &result)
	tx.Close()
	if err != nil || replay {
		return result, err
	}
	read, err := qaruntime.BeginRead(ctx, op)
	if err != nil {
		return result, err
	}
	conversation, err := qaruntime.ReadConversation(read, op, input.ConversationId, true)
	var policy gen.TypesQaPolicy
	if err == nil {
		policy, err = qaruntime.ReadPolicy(read)
	}
	var active int
	if err == nil {
		err = qaruntime.StorageError(read.Tx.QueryRowContext(read.Context, `SELECT COUNT(*) FROM turns WHERE conversation_id=? AND state NOT IN ('completed','cancelled','failed','invalidated')`, input.ConversationId).Scan(&active))
	}
	read.Close()
	switch {
	case err != nil:
	case !policy.Enabled:
		err = platform.NewError(platform.CodeForbidden, false, "公开问答尚未开启")
	case active > 0:
		err = platform.NewError(platform.CodeConflict, false, "上一个问题还在回答，请稍候")
	case utf8.RuneCountInString(input.Question) > policy.MaximumQuestionCharacters || len(input.Question) > 8192:
		err = platform.NewError(platform.CodeValidation, false, "问题过长")
	}
	if err != nil {
		// 入口为这次提问领的准入还没用就被拒了（比如会话已过期）：释放占位，访客马上换新会话再问不会被并发上限挡住。
		if runtime.Guard != nil {
			_, _ = runtime.Guard.ReleaseAdmission(qaruntime.ServiceReadContext(ctx, op), input.Admission.AdmissionId, struct{}{}, "qa.turn.release."+platform.HashBytes([]byte(op.RootOperationID+":"+input.Admission.AdmissionId)))
		}
		return result, err
	}
	permit := platform.AdmissionPermit{AdmissionID: input.Admission.AdmissionId, RequestID: input.Admission.RequestId, SubjectID: input.Admission.SubjectId, Action: input.Admission.Action, Token: input.Admission.Token, ExpiresAt: input.Admission.ExpiresAt.UTC().Format(time.RFC3339Nano), SessionBudgetScope: input.Admission.SessionBudgetScope, NetworkBudgetScope: input.Admission.NetworkBudgetScope, DataEpoch: input.Admission.DataEpoch, Audience: string(input.Admission.Audience)}
	validated, err := admission.ValidateAdmission(ctx, op, admission.ValidateAdmissionInput{Admission: permit, ConversationID: input.ConversationId, Action: "qa.ask"})
	if err != nil {
		return result, err
	}
	tx, err = qaruntime.BeginWrite(ctx, op)
	if err != nil {
		return result, err
	}
	defer tx.Close()
	replay, err = qaruntime.ReplayReceipt(tx, op, "qa.StartTurn", input.IdempotencyKey, request, &result)
	if err != nil || replay {
		return result, err
	}
	stored := op
	stored.CostClass = platform.CostClassQA
	stored.LoginNetworkScopes, stored.NetworkBudgetScopes = nil, nil
	turn := gen.Turn{TurnId: platform.NewIdentifier(), ConversationId: input.ConversationId, RootOperationId: op.RootOperationID, State: gen.TurnState("queued"), QuestionHash: platform.HashBytes([]byte(input.Question)), ContextHash: platform.HashBytes(nil), CacheHit: gen.TurnCacheHit("none")}
	rawTurn, _ := platform.CanonicalJSON(turn)
	rawPermit, _ := json.Marshal(validated.Permit)
	rawOperation, _ := json.Marshal(stored)
	now := time.Now()
	if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO turns(turn_id,conversation_id,site_id,data_epoch,visitor_subject,language,turn_json,question,state,created_at,created_ns,permit_json,operation_json) VALUES(?,?,?,?,?,?,?,?,'queued',?,?,?,?)`, turn.TurnId, input.ConversationId, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, conversation.Language, rawTurn, input.Question, now.UTC().Format(time.RFC3339Nano), now.UnixNano(), rawPermit, rawOperation); err != nil {
		return result, qaruntime.StorageError(err)
	}
	var ordinal int
	if err := tx.Tx.QueryRowContext(tx.Context, `SELECT COALESCE(MAX(ordinal)+1,0) FROM messages WHERE conversation_id=?`, input.ConversationId).Scan(&ordinal); err != nil {
		return result, qaruntime.StorageError(err)
	}
	if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO messages(message_id,conversation_id,ordinal,role,text,turn_id,revision,token_count) VALUES(?,?,?,'user',?,?,1,0)`, "question."+turn.TurnId, input.ConversationId, ordinal, input.Question, turn.TurnId); err != nil {
		return result, qaruntime.StorageError(err)
	}
	record := qaruntime.TurnRecord{Turn: turn}
	if err := stream.SaveEvent(tx, &record, gen.AnswerEvent{Event: gen.AnswerEventEvent("accepted"), Turn: &record.Turn}, "", nil); err != nil {
		return result, err
	}
	result = StartTurnResult{Turn: record.Turn, StreamPath: "/v1/turns/" + turn.TurnId + "/events"}
	try.Check(qaruntime.SaveReceipt(tx, op, "qa.StartTurn", input.IdempotencyKey, request, result))
	try.Check(tx.Commit())
	execution := stored
	execution.Deadline = time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339Nano)
	execution.Actor.ExpiresAt = execution.Deadline
	// 访客所在页面只用于本轮回答（交给回答模型的预读材料），随执行一起交过去，不另存。
	current := ""
	if input.CurrentDocumentId != nil {
		current = string(*input.CurrentDocumentId)
	}
	go ExecuteTurn(qaruntime.WithRuntime(context.Background(), runtime), execution, turn.TurnId, current)
	return result, nil
}

type OperationContext = platform.OperationContext
type ResolveTurnContextInput struct {
	TurnID   string `json:"turnId"`
	Language string `json:"language"`
	LeaseID  string `json:"leaseId"`
}
type ResolveTurnContextResult struct {
	Memory      qaruntime.MemoryContext `json:"memory"`
	Policy      gen.TypesQaPolicy       `json:"policy"`
	ContextHash string                  `json:"contextHash"`
}

func ResolveTurnContext(ctx context.Context, op OperationContext, input ResolveTurnContextInput) (_ ResolveTurnContextResult, caught error) {
	defer try.Return(&caught)
	read := try.Value(qaruntime.BeginRead(ctx, op))
	record, err := qaruntime.ReadTurn(read, op, input.TurnID, false)
	if err != nil {
		read.Close()
		return ResolveTurnContextResult{}, err
	}
	conversation, err := qaruntime.ReadConversation(read, op, record.Turn.ConversationId, false)
	if err != nil {
		read.Close()
		return ResolveTurnContextResult{}, err
	}
	policy, err := qaruntime.ReadPolicy(read)
	read.Close()
	try.Check(err)
	try.RejectIf(record.Turn.RootOperationId != op.RootOperationID || input.Language != conversation.Language, platform.CodeForbidden, false, "轮次根任务或回答语言不匹配")
	try.Check(qaruntime.CheckTurnLease(record, input.LeaseID))
	// 旧轮次沿用已登记的版本标识，多轮历史由问答自身维护。
	memory := qaruntime.MemoryContext{TaskID: "qa.answer", Language: input.Language, VersionHash: record.MemoryHash}
	if memory.VersionHash == "" {
		memory.VersionHash = platform.HashBytes([]byte("published-documents"))
	}
	raw, _ := platform.CanonicalJSON(struct {
		Epoch      string
		Policy     gen.TypesQaPolicy
		MemoryHash string
	}{op.DataEpoch, policy, memory.VersionHash})
	hash := platform.HashBytes(raw)
	tx, err := qaruntime.BeginWrite(ctx, op)
	try.Check(err)
	defer tx.Close()
	current, err := qaruntime.ReadTurn(tx, op, input.TurnID, false)
	try.Check(err)
	activePolicy, err := qaruntime.ReadPolicy(tx)
	try.Check(err)
	try.RejectIf(activePolicy.Version != policy.Version, platform.CodeStaleResult, false, "问答上下文读取期间策略已变化")
	try.Check(qaruntime.CheckTurnLease(current, input.LeaseID))
	try.RejectIf(current.MemoryHash != "" && (current.MemoryHash != memory.VersionHash || current.Turn.ContextHash != hash), platform.CodeStaleResult, false, "该轮已经固定了其他上下文版本")
	current.MemoryHash = memory.VersionHash
	current.Turn.ContextHash = hash
	try.Check(qaruntime.SaveTurn(tx, current))
	try.Check(tx.Commit())
	return ResolveTurnContextResult{Memory: memory, Policy: policy, ContextHash: hash}, nil
}

type CancelTurnInput = gen.CancelTurnInput
type CancelTurnResult = gen.CancelTurnResult

// CancelTurn 先原子提交取消标记和唯一终态，随后幂等取消下游；重放继续清理未完成副作用。
func CancelTurn(ctx context.Context, op OperationContext, input CancelTurnInput) (_ CancelTurnResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	var result CancelTurnResult
	replay, err := qaruntime.ReplayReceipt(tx, op, "qa.CancelTurn", input.IdempotencyKey, input, &result)
	if err != nil {
		return result, err
	}
	record, err := qaruntime.ReadTurn(tx, op, input.TurnId, true)
	if err != nil {
		return result, err
	}
	if !replay {
		if !qaruntime.IsTerminal(record.State) {
			record.CancelRequested = true
			record.Turn.State = gen.TurnState("cancelled")
			record.State = "cancelled"
			record.AnswerKind = "cancelled"
			record.TerminalNS = time.Now().UnixNano()
			if err := stream.SaveEvent(tx, &record, gen.AnswerEvent{Event: gen.AnswerEventEvent("cancelled"), Turn: &record.Turn}, "", nil); err != nil {
				return result, err
			}
		}
		result.Turn = record.Turn
		try.Check(qaruntime.SaveReceipt(tx, op, "qa.CancelTurn", input.IdempotencyKey, input, result))
	}
	try.Check(tx.Commit())
	tx.Close()
	if record.State == "cancelled" {
		// 本进程里还在跑的就直接打断：在途模型调用随上下文取消，后续步骤不再开始。
		stopRunningTurn(record.Turn.TurnId, errTurnCancelled)
		try.Check(cancelTurnDependencies(ctx, record))
	}
	return result, nil
}

func cancelTurnDependencies(ctx context.Context, record qaruntime.TurnRecord) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	// 取消常在原提问请求结束之后，原截止时间早已过去：控制请求沿用原调用、根操作和代次，只换新的短截止时间。
	op := record.Operation
	op.Deadline = time.Now().UTC().Add(15 * time.Second).Format(time.RFC3339Nano)
	callCtx := qaruntime.ServiceReadContext(ctx, op)
	if record.JobID != "" {
		try.RejectIf(runtime.Jobs == nil, platform.CodeDependencyUnavailable, false, "取消任务客户端尚未装配")
		raw := try.Value(runtime.Jobs.CancelJob(callCtx, record.JobID, struct{}{}, "qa.cancel-job."+record.Turn.TurnId))
		var response struct {
			State string `json:"state"`
		}
		try.Check(qaruntime.DecodeResponse(runtime, "JobsRequestCancelResult", raw, &response))
	}
	for _, id := range record.InvocationIDs {
		try.RejectIf(runtime.Gateway == nil, platform.CodeDependencyUnavailable, false, "模型取消客户端尚未装配")
		try.Check(runtime.Gateway.CancelInference(callCtx, "qa.cancel-model."+record.Turn.TurnId+":"+id, id, "user_cancelled"))
	}
	try.RejectIf(runtime.Guard == nil, platform.CodeDependencyUnavailable, false, "取消排队客户端尚未装配")
	raw := try.Value(runtime.Guard.QueueSessionAdmission(callCtx, struct {
		SessionKey string `json:"sessionKey"`
		RequestID  string `json:"requestId"`
		Mode       string `json:"mode"`
	}{record.Permit.SessionBudgetScope, record.Operation.RootOperationID, "cancel"}, "qa.cancel-queue."+record.Turn.TurnId))
	var queue struct {
		Queued   bool  `json:"queued"`
		Position int64 `json:"position"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "GuardQueueSessionAdmissionResult", raw, &queue))
	try.RejectIf(queue.Queued, platform.CodeIntegrityError, false, "取消排队回执仍声明当前请求排队")
	return releaseTurnPermit(ctx, record)
}

// turnProgress 投影每次真实活动的生命周期；只展示公开说明与只读工具的必要参数，不转发内部上下文。
type turnProgress struct {
	op            OperationContext
	turnID, lease string
	started       map[string]time.Time
	round         int
}

func (p *turnProgress) emit(ctx context.Context, id string, value gen.AnswerStep) {
	started, exists := p.started[id]
	if !exists {
		started = time.Now()
		p.started[id] = started
	}
	startedAt := started.UTC()
	value.Id, value.StartedAt = &id, &startedAt
	if value.Status != gen.AnswerStepStatusRunning {
		ms := int(time.Since(started).Milliseconds())
		value.DurationMs = &ms
	}
	if value.Detail != nil {
		detail := clip(*value.Detail, 2000)
		value.Detail = &detail
	}
	if value.Items != nil {
		items := append([]string{}, (*value.Items)[:min(20, len(*value.Items))]...)
		for index := range items {
			items[index] = clip(items[index], 300)
		}
		value.Items = &items
	}
	_, _ = stream.AppendAnswerEvent(ctx, p.op, stream.AppendAnswerEventInput{TurnID: p.turnID, LeaseID: p.lease, Event: gen.AnswerEvent{Event: "step", Step: &value}})
}

func (p *turnProgress) stage(ctx context.Context, key gen.AnswerStepKey, status gen.AnswerStepStatus, title, detail string, items []string) {
	value := gen.AnswerStep{Key: key, Status: status, Title: title}
	if detail != "" {
		value.Detail = &detail
	}
	if len(items) > 0 {
		value.Items = &items
	}
	p.emit(ctx, string(key), value)
}

func (p *turnProgress) model(ctx context.Context, round int, output *platform.ModelOutput) {
	p.round = round
	value := gen.AnswerStep{Key: gen.Answer, Status: gen.AnswerStepStatusRunning, Title: "分析资料", Round: &round}
	if output != nil {
		value.Status = gen.AnswerStepStatusDone
		if len(output.ToolCalls) == 0 {
			value.Title = "整理回答"
		} else if output.Text != nil && *output.Text != "" {
			// 这是原本会作为公开正文流出的过程说明；工具回合结束后单独保留，不把它混入最终答案。
			value.Detail = output.Text
		}
	}
	p.emit(ctx, "model."+strconv.Itoa(round), value)
}

func (p *turnProgress) tool(ctx context.Context, call platform.GatewayToolCall, result *modelagent.ToolResult) {
	name := gen.AnswerStepTool(call.Name)
	value := gen.AnswerStep{Key: gen.Search, Status: gen.AnswerStepStatusRunning, Tool: &name, Round: &p.round}
	var arguments struct {
		Query          string `json:"query"`
		RootDocumentID string `json:"rootDocumentId"`
		Offset         int    `json:"offset"`
		OutlineOnly    bool   `json:"outlineOnly"`
	}
	_ = json.Unmarshal([]byte(call.Arguments), &arguments)
	switch call.Name {
	case "report_abuse":
		value.Title = "上报滥用信号"
	case "read_guide":
		value.Title = "阅读全站指南"
		if arguments.RootDocumentID != "" {
			value.Title = "阅读分区指南"
		}
	case "search_documents":
		value.Title = "搜索文档"
		if arguments.Query != "" {
			query := clip(arguments.Query, 500)
			value.Query = &query
		}
	case "read_document":
		value.Title = "阅读文档"
		if arguments.OutlineOnly {
			value.Title = "浏览文章章节"
		} else if arguments.Offset > 0 {
			value.Offset = &arguments.Offset
			value.Title = "继续阅读"
		} else {
			value.Offset = &arguments.Offset
		}
	}
	if result != nil {
		value.Status = gen.AnswerStepStatusDone
		var returned struct {
			Offset    *int           `json:"offset"`
			Next      *int           `json:"nextOffset"`
			Total     *int           `json:"totalCharacters"`
			Citations []gen.Citation `json:"citations"`
			Matches   []struct {
				Title string `json:"title"`
			} `json:"matches"`
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal([]byte(result.Content), &returned)
		if result.IsError || returned.Error != "" {
			value.Status = gen.AnswerStepStatus("failed")
			if returned.Error == "TOOL_LIMIT" {
				value.Status = gen.AnswerStepStatusSkipped
			}
			if returned.Message != "" {
				value.Detail = &returned.Message
			}
		} else {
			value.NextOffset, value.TotalCharacters = returned.Next, returned.Total
			if returned.Offset != nil {
				value.Offset = returned.Offset
			}
		}
		items := citedTitles(returned.Citations)
		for _, match := range returned.Matches {
			if match.Title != "" && len(items) < 8 {
				items = append(items, match.Title)
			}
		}
		if len(items) == 0 && result.Title != "" && call.Name == "read_document" {
			items = []string{result.Title}
		}
		if len(items) > 0 {
			value.Items = &items
		}
	}
	p.emit(ctx, "tool."+platform.HashBytes([]byte(call.ID)), value)
}
