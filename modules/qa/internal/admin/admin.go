package admin

import (
	"context"
	"encoding/json"
	"strconv"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type RecordPage struct {
	Cursor string `json:"cursor,omitempty" query:"cursor"`
	Limit  int    `json:"limit" query:"limit"`
}
type ListTurnRecordsInput struct {
	Page     RecordPage `json:"page"`
	Filter   string     `json:"filter" query:"filter"`
	Language string     `json:"language,omitempty" query:"language"`
}
type TurnRecordItem struct {
	TurnID          string `json:"turnId"`
	QuestionPreview string `json:"questionPreview"`
	AnswerKind      string `json:"answerKind"`
	Feedback        string `json:"feedback"`
	CreatedAt       string `json:"createdAt"`
}
type ListTurnRecordsResult struct {
	Items    []TurnRecordItem `json:"items"`
	PageInfo gen.PageInfo     `json:"pageInfo"`
}
type ReadTurnRecordInput struct {
	TurnID string `json:"turnId" path:"turnId"`
}
type CitationStatus struct {
	Block gen.BlockRef `json:"block"`
	Valid bool         `json:"valid"`
}
type ReadTurnRecordResult struct {
	Sources          []gen.Citation   `json:"sources"`
	TurnID           string           `json:"turnId"`
	Question         string           `json:"question"`
	Answer           string           `json:"answer"`
	Citations        []gen.BlockRef   `json:"citations"`
	AnswerKind       string           `json:"answerKind"`
	CitationStatuses []CitationStatus `json:"citationStatuses"`
}

func ListTurnRecords(ctx context.Context, op platform.OperationContext, input ListTurnRecordsInput) (_ ListTurnRecordsResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	binding, _ := platform.CanonicalJSON(struct {
		Actor                   any
		Epoch, Filter, Language string
		Limit                   int
	}{qaruntime.CursorActor(op), op.DataEpoch, input.Filter, input.Language, input.Page.Limit})
	// 最新的在前：按创建时间、轮次编号倒序做键集分页，游标记录上一页最后一条的位置。
	scope := "qa.records.v2:" + platform.HashBytes(binding)
	var after struct{ CreatedAt, TurnID string }
	if input.Page.Cursor != "" {
		raw := try.Value(serviceauth.VerifyCursor(tx.Runtime.SigningKey, scope, input.Page.Cursor))
		try.RejectIf(json.Unmarshal(raw, &after) != nil || after.CreatedAt == "" || !platform.ValidIdentifier(after.TurnID), platform.CodeValidation, false, "记录分页游标不合法")
	}
	items := make([]TurnRecordItem, 0)
	for rows, queryErr := range platform.Rows(tx.Tx.QueryContext(tx.Context, `SELECT t.turn_id,t.question,t.answer_kind,COALESCE(f.value,''),t.created_at FROM turns t LEFT JOIN feedback f ON f.turn_id=t.turn_id AND f.visitor_subject=t.visitor_subject WHERE t.site_id=? AND t.data_epoch=? AND t.redacted=0 AND (?='' OR t.created_at<? OR (t.created_at=? AND t.turn_id<?)) AND (?='' OR t.language=?) AND (?='all' OR (?='no_evidence' AND t.answer_kind='no_evidence') OR (?='unhelpful' AND f.value='unhelpful') OR (?='failed' AND t.state='failed')) ORDER BY t.created_at DESC, t.turn_id DESC LIMIT ?`, op.Actor.SiteID, op.DataEpoch, after.CreatedAt, after.CreatedAt, after.CreatedAt, after.TurnID, input.Language, input.Language, input.Filter, input.Filter, input.Filter, input.Filter, input.Page.Limit+1)) {
		try.Map(queryErr, qaruntime.StorageError)
		var item TurnRecordItem
		var question string
		try.Map(rows.Scan(&item.TurnID, &question, &item.AnswerKind, &item.Feedback, &item.CreatedAt), qaruntime.StorageError)
		runes := []rune(question)
		item.QuestionPreview = string(runes[:min(200, len(runes))])
		items = append(items, item)
	}
	result := ListTurnRecordsResult{Items: items[:min(len(items), input.Page.Limit)], PageInfo: gen.PageInfo{HasMore: len(items) > input.Page.Limit}}
	if result.PageInfo.HasMore {
		last := items[input.Page.Limit-1]
		raw, _ := json.Marshal(struct{ CreatedAt, TurnID string }{last.CreatedAt, last.TurnID})
		cursor := try.Value(serviceauth.SignCursor(tx.Runtime.SigningKey, scope, raw))
		result.PageInfo.NextCursor = &cursor
	}
	return result, nil
}

// ReadTurnRecord 保留原引用，同时标注已知失效；权威未知不能标成有效或静默遗漏。
func ReadTurnRecord(ctx context.Context, op platform.OperationContext, input ReadTurnRecordInput) (_ ReadTurnRecordResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	read := try.Value(qaruntime.BeginRead(ctx, op))
	record, err := qaruntime.ReadTurn(read, op, input.TurnID, false)
	read.Close()
	try.Check(err)
	result := ReadTurnRecordResult{TurnID: input.TurnID, Question: record.Question, Answer: record.Answer, Citations: make([]gen.BlockRef, 0, len(record.Citations)), AnswerKind: record.AnswerKind, CitationStatuses: make([]CitationStatus, 0, len(record.Citations))}
	result.Sources = record.Citations
	currentDocs := make(map[string]*qaruntime.PublishedDocument)
	for _, citation := range record.Citations {
		result.Citations = append(result.Citations, citation.Block)
		docID := citation.Document.DocumentId
		currentDoc, checked := currentDocs[docID]
		if !checked {
			if loaded, loadErr := qaruntime.ReadCurrentDocument(ctx, op, docID); loadErr == nil {
				if published, pubErr := qaruntime.ReadPublishedDocument(ctx, op, loaded.Reference); pubErr == nil {
					currentDoc = &published
				}
			}
			currentDocs[docID] = currentDoc
		}
		valid := currentDoc != nil && currentDoc.Reference == citation.Document && currentDoc.Blocks[citation.Block.BlockId] == citation.Block.BlockHash
		result.CitationStatuses = append(result.CitationStatuses, CitationStatus{Block: citation.Block, Valid: valid})
	}
	// 不返回访客标识、IP、准入token或模型请求体。
	return result, nil
}

type ReadQaPolicyInput struct{}
type ReadQaPolicyResult = gen.ReadQaPolicyResult
type ReadPublicCapabilityInput struct{}
type ReadPublicCapabilityResult = gen.ReadPublicCapabilityResult

func ReadQaPolicy(ctx context.Context, op platform.OperationContext, input ReadQaPolicyInput) (_ ReadQaPolicyResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	policy := try.Value(qaruntime.ReadPolicy(tx))
	return ReadQaPolicyResult{Policy: policy, Version: policy.Version}, nil
}

// ReadPublicCapability 读取公开策略，以及提问翻译和回答的模型就绪状态。
func ReadPublicCapability(ctx context.Context, op platform.OperationContext, input ReadPublicCapabilityInput) (_ ReadPublicCapabilityResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService || (op.CallerService != "site-config" && op.CallerService != "public-site") || platform.PortalProofFrom(ctx) != "", platform.CodeForbidden, false, "不允许读取公开问答能力")
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	runtime := tx.Runtime
	policy, policyErr := qaruntime.ReadPolicy(tx)
	tx.Close()
	try.Check(policyErr)
	if !policy.Enabled {
		return ReadPublicCapabilityResult{Available: false, Reason: gen.ReadPublicCapabilityResultReason("not_configured")}, nil
	}
	try.RejectIf(runtime.Models == nil, platform.CodeDependencyUnavailable, false, "模型配置权威未装配")
	tasks := []string{"qa.translate-question", "qa.answer"}
	raw := try.Value(runtime.Models.ReadTaskAvailability(qaruntime.ServiceReadContext(ctx, op), struct {
		Tasks []string `json:"taskIds"`
	}{tasks}))
	var response struct {
		Tasks []struct {
			TaskID    string `json:"taskId"`
			Available bool   `json:"available"`
			Reason    string `json:"reason"`
		} `json:"tasks"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "ModelTaskAvailabilityResult", raw, &response))
	try.RejectIf(len(response.Tasks) != len(tasks), platform.CodeDependencyUnavailable, false, "任务配置可用性回执不完整")
	result := ReadPublicCapabilityResult{Available: true, Reason: gen.ReadPublicCapabilityResultReason("available")}
	for i, item := range response.Tasks {
		try.RejectIf(item.TaskID != tasks[i] || item.Available != (item.Reason == "available"), platform.CodeDependencyUnavailable, false, "任务配置可用性回执不一致")
		if !item.Available {
			result.Available = false
			if item.Reason == "not_configured" {
				result.Reason = gen.ReadPublicCapabilityResultReason("not_configured")
			} else if result.Reason != gen.ReadPublicCapabilityResultReason("not_configured") {
				result.Reason = gen.ReadPublicCapabilityResultReason("unavailable")
			}
		}
	}
	return result, nil
}

type PutQaPolicyInput = gen.PutQaPolicyInput
type PutQaPolicyResult = gen.PutQaPolicyResult

// PutQaPolicy 乐观并发地替换公开问答策略；同幂等键重放原结果，不重复写。
func PutQaPolicy(ctx context.Context, op platform.OperationContext, input PutQaPolicyInput) (_ PutQaPolicyResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	var replayed PutQaPolicyResult
	if found, replayErr := qaruntime.ReplayReceipt(tx, op, "qa.PutQaPolicy", input.IdempotencyKey, input, &replayed); replayErr != nil || found {
		return replayed, replayErr
	}
	current := try.Value(qaruntime.ReadPolicy(tx))
	try.RejectIf(current.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "问答策略版本已变化")
	next := input.Policy
	next.Version = current.Version + 1
	raw, err := json.Marshal(next)
	try.RejectIf(err != nil || tx.Runtime.Validators["QaPolicy"] == nil || tx.Runtime.Validators["QaPolicy"](raw) != nil, platform.CodeValidation, false, "问答策略不符合合同")
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE qa_policy SET version=?,policy_json=? WHERE singleton=1 AND version=?`, next.Version, raw, current.Version), qaruntime.StorageError)
	// 保留天数改了，进行中的会话也按“创建时间 + 新天数”到期：缩短立刻生效，延长也一并顺延。
	if delta := next.RecordRetentionDays - current.RecordRetentionDays; delta != 0 {
		try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE conversations SET expires_at=strftime('%Y-%m-%dT%H:%M:%fZ',expires_at,?) WHERE state='active'`, strconv.Itoa(delta)+" days"), qaruntime.StorageError)
	}
	result := PutQaPolicyResult{Policy: next}
	try.Check(qaruntime.SaveReceipt(tx, op, "qa.PutQaPolicy", input.IdempotencyKey, input, result))
	try.Check(tx.Commit())
	return result, nil
}
