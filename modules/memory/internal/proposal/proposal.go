// Package proposal 验证人工审阅候选；验证不修改 active 记忆。
package proposal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/entry"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
)

type RejectProposalInput = gen.RejectProposalInput
type RejectProposalResult = gen.RejectProposalResult

func RejectProposal(ctx context.Context, op OperationContext, input RejectProposalInput) (RejectProposalResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return RejectProposalResult{}, err
	}
	var result RejectProposalResult
	err := memoryruntime.Write(ctx, op, "memory.RejectProposal", input.IdempotencyKey, input, &result, func(_ *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var raw []byte
		var state string
		var revision int
		err := tx.QueryRowContext(ctx, `SELECT payload_json,state,approval_revision FROM proposals WHERE site_id=? AND proposal_id=?`, op.Actor.SiteID, input.ProposalId).Scan(&raw, &state, &revision)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "记忆提议不存在")
		try.Map(err, memoryruntime.DBError)
		try.RejectIf(state != "pending", platform.CodeConflict, false, "只有待审阅提议可以拒绝")
		try.RejectIf(revision != input.ExpectedApprovalRevision, platform.CodeVersionMismatch, false, "提议修订已变化")
		try.RejectIf(json.Unmarshal(raw, &result.Proposal) != nil, platform.CodeIntegrityError, false, "记忆提议正文损坏")
		result.Proposal.State = "rejected"
		result.Proposal.ApprovalRevision++
		result.Proposal.ApprovedBy = &op.Actor.SubjectID
		updated, _ := platform.CanonicalJSON(result.Proposal)
		_, err = tx.ExecContext(ctx, `UPDATE proposals SET state='rejected',approved_by=?,approval_revision=?,payload_json=?,rejection_reason=? WHERE site_id=? AND proposal_id=? AND state='pending' AND approval_revision=?`, op.Actor.SubjectID, result.Proposal.ApprovalRevision, updated, input.Reason, op.Actor.SiteID, input.ProposalId, revision)
		return memoryruntime.DBError(err)
	})
	return result, err
}

type ApproveProposalInput = gen.ApproveProposalInput
type ApproveProposalResult = gen.ApproveProposalResult

func ApproveProposal(ctx context.Context, op OperationContext, input ApproveProposalInput) (ApproveProposalResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return ApproveProposalResult{}, err
	}
	var result ApproveProposalResult
	err := memoryruntime.Write(ctx, op, "memory.ApproveProposal", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		p, err := ReadProposal(ctx, tx, op.Actor.SiteID, input.ProposalId)
		try.Check(err)
		try.RejectIf(p.State != "pending", platform.CodeConflict, false, "只有待审阅提议可以批准")
		try.RejectIf(p.ApprovalRevision != input.ExpectedApprovalRevision || p.PayloadHash != input.ExpectedPayloadHash, platform.CodeVersionMismatch, false, "提议版本或摘要已变化")
		var generation int
		var runState string
		err = tx.QueryRowContext(ctx, `SELECT source_generation,state FROM assistant_runs WHERE site_id=? AND run_id=?`, op.Actor.SiteID, p.RunId).Scan(&generation, &runState)
		try.Map(err, memoryruntime.DBError)
		try.RejectIf(runState != "review", platform.CodeVersionMismatch, false, "助手候选已失效或尚未完成")
		checked, err := ValidateProposal(ctx, op, ValidateProposalInput{Proposal: p, SourceGeneration: generation})
		try.Check(err)
		try.RejectIf(checked.ProposalHash != p.PayloadHash, platform.CodeIntegrityError, false, "提议持久摘要不一致")
		p.State = "approved"
		p.ApprovedBy = &op.Actor.SubjectID
		p.ApprovalRevision++
		err = SaveProposal(ctx, tx, op, p)
		try.Check(err)
		err = memoryruntime.Emit(tx, op, "memory.proposal.approved", p.ProposalId, p.ApprovalRevision, map[string]any{"proposalId": p.ProposalId, "proposalHash": p.PayloadHash, "approvalRevision": p.ApprovalRevision, "approvedBy": op.Actor.SubjectID, "kind": p.Kind, "dataEpoch": op.DataEpoch})
		try.Check(err)
		if p.Kind == "glossary" {
			enqueued, err := EnqueueGlossaryCommand(ctx, tx, op, p)
			result.Proposal = enqueued.Proposal
			return err
		}
		expected := 0
		if p.ExpectedEntryVersion != nil {
			expected = *p.ExpectedEntryVersion
		}
		applied, err := ApplyEntryProposal(ctx, s, tx, op, p, expected)
		result.Proposal = applied.Proposal
		return err
	})
	return result, err
}
func ReadProposal(ctx context.Context, q memoryruntime.Queryer, site, id string) (_ gen.MemoryProposal, caught error) {
	defer try.Return(&caught)
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT payload_json FROM proposals WHERE site_id=? AND proposal_id=?`, site, id).Scan(&raw)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "记忆提议不存在")
	try.Map(err, memoryruntime.DBError)
	var p gen.MemoryProposal
	if json.Unmarshal(raw, &p) != nil {
		return p, platform.NewError(platform.CodeIntegrityError, false, "记忆提议正文损坏")
	}
	return p, nil
}
func SaveProposal(ctx context.Context, tx *sql.Tx, op OperationContext, p gen.MemoryProposal) error {
	raw, err := platform.CanonicalJSON(p)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "记忆提议不可编码")
	}
	_, err = tx.ExecContext(ctx, `UPDATE proposals SET state=?,approved_by=?,approval_revision=?,payload_json=? WHERE site_id=? AND proposal_id=?`, p.State, p.ApprovedBy, p.ApprovalRevision, raw, op.Actor.SiteID, p.ProposalId)
	return memoryruntime.DBError(err)
}

type ApplyEntryProposalInput struct {
	ProposalId           string `json:"proposalId"`
	ExpectedEntryVersion int    `json:"expectedEntryVersion"`
	IdempotencyKey       string `json:"idempotencyKey"`
}
type ApplyEntryProposalResult struct {
	Proposal gen.MemoryProposal `json:"proposal"`
	Entry    *gen.MemoryEntry   `json:"entry,omitempty"`
}

func ApplyEntryProposal(ctx context.Context, s *memoryruntime.Store, tx *sql.Tx, op OperationContext, p gen.MemoryProposal, expected int) (ApplyEntryProposalResult, error) {
	result := ApplyEntryProposalResult{Proposal: p}
	if p.State != "approved" || p.ApprovedBy == nil || p.ApprovalRevision < 1 || p.Kind == "glossary" {
		return result, platform.NewError(platform.CodeForbidden, false, "记忆提议尚未由人工批准")
	}
	var e gen.MemoryEntry
	var previous *int
	if p.Kind == "entry_create" {
		if p.ProposedTitle == nil || p.ProposedBody == nil || p.ProposedLanguage == nil {
			return result, platform.NewError(platform.CodeIntegrityError, false, "新建记忆提议字段缺失")
		}
		e = gen.MemoryEntry{EntryId: platform.NewIdentifier(), Version: 0, Title: *p.ProposedTitle, Description: *p.ProposedTitle, Body: *p.ProposedBody, Language: *p.ProposedLanguage, MaximumBytes: 1536, Priority: 100, Tags: []string{}, State: "active", Source: "assistant", Readonly: false, AutoUpdateEnabled: false}
	} else {
		if p.EntryId == nil || p.ExpectedEntryVersion == nil {
			return result, platform.NewError(platform.CodeIntegrityError, false, "记忆提议目标版本缺失")
		}
		current, err := s.ReadEntryObject(ctx, tx, op.Actor.SiteID, *p.EntryId, nil)
		if err != nil {
			return result, err
		}
		if current.Version != *p.ExpectedEntryVersion || current.Version != expected {
			p.State = "conflicted"
			result.Proposal = p
			if err = SaveProposal(ctx, tx, op, p); err != nil {
				return result, err
			}
			return result, memoryruntime.Emit(tx, op, "memory.proposal.conflicted", p.ProposalId, p.ApprovalRevision, map[string]any{"proposalId": p.ProposalId, "proposalHash": p.PayloadHash, "approvalRevision": p.ApprovalRevision, "code": platform.CodeVersionMismatch, "dataEpoch": op.DataEpoch})
		}
		if current.Readonly {
			return result, platform.NewError(platform.CodeForbidden, false, "只读记忆只能由管理员直接编辑")
		}
		if current.State != "active" {
			return result, platform.NewError(platform.CodeConflict, false, "助手不能修改归档记忆")
		}
		v := current.Version
		previous = &v
		e = current
		e.Version++
		e.Source = "assistant"
		e.AutoUpdateEnabled = false
		if p.Kind == "entry_archive" {
			e.State = "archived"
		} else {
			if p.ProposedTitle == nil || p.ProposedBody == nil || p.ProposedLanguage == nil {
				return result, platform.NewError(platform.CodeIntegrityError, false, "更新记忆提议字段缺失")
			}
			e.Title = *p.ProposedTitle
			e.Body = *p.ProposedBody
			e.Language = *p.ProposedLanguage
		}
	}
	saved, err := entry.PersistVersion(ctx, s, tx, op, e, previous)
	if err != nil {
		return result, err
	}
	p.State = "applied"
	if p.EntryId == nil {
		p.EntryId = &saved.EntryId
	}
	if err = SaveProposal(ctx, tx, op, p); err != nil {
		return result, err
	}
	if err = memoryruntime.Emit(tx, op, "memory.proposal.applied", p.ProposalId, p.ApprovalRevision, map[string]any{"proposalId": p.ProposalId, "proposalHash": p.PayloadHash, "approvalRevision": p.ApprovalRevision, "entryId": saved.EntryId, "dataEpoch": op.DataEpoch}); err != nil {
		return result, err
	}
	return ApplyEntryProposalResult{Proposal: p, Entry: &saved}, nil
}

type EnqueueGlossaryCommandInput struct {
	ProposalId     string `json:"proposalId"`
	IdempotencyKey string `json:"idempotencyKey"`
}
type EnqueueGlossaryCommandResult struct {
	CommandId string             `json:"commandId"`
	Proposal  gen.MemoryProposal `json:"proposal"`
}

func EnqueueGlossaryCommand(ctx context.Context, tx *sql.Tx, op OperationContext, p gen.MemoryProposal) (_ EnqueueGlossaryCommandResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(p.Kind != "glossary" || p.State != "approved" || p.ApprovedBy == nil || p.SourceLanguage == nil || p.SourceTerm == nil || p.TargetTerm == nil || p.TargetLanguage == nil || p.ExpectedGlossaryGeneration == nil, platform.CodeForbidden, false, "术语提议未经完整人工批准")
	termID := platform.NewIdentifier()
	commandID := platform.NewIdentifier()
	approved := map[string]any{"proposalId": p.ProposalId, "approvedBy": *p.ApprovedBy, "approvalRevision": p.ApprovalRevision, "proposalHash": p.PayloadHash, "expectedGlossaryGeneration": *p.ExpectedGlossaryGeneration, "term": map[string]any{"termId": termID, "version": 0, "sourceLanguage": *p.SourceLanguage, "targetLanguage": *p.TargetLanguage, "sourceTerm": *p.SourceTerm, "targetTerm": *p.TargetTerm, "scope": "global", "generation": *p.ExpectedGlossaryGeneration, "source": "manual"}}
	payload := map[string]any{"proposal": approved, "idempotencyKey": p.ProposalId}
	raw, err := platform.CanonicalJSON(payload)
	try.RejectIf(err != nil, platform.CodeInternal, false, "术语批准命令编码失败")
	_, err = tx.ExecContext(ctx, `INSERT INTO proposal_commands(site_id,command_id,proposal_id,payload_hash,state,command_json) VALUES(?,?,?,?,'pending',?)`, op.Actor.SiteID, commandID, p.ProposalId, p.PayloadHash, raw)
	try.Map(err, memoryruntime.DBError)
	p.State = "applying"
	err = SaveProposal(ctx, tx, op, p)
	try.Check(err)
	return EnqueueGlossaryCommandResult{CommandId: commandID, Proposal: p}, nil
}

type OperationContext = platform.OperationContext
type ValidateProposalInput struct {
	Proposal         gen.MemoryProposal `json:"proposal"`
	SourceGeneration int                `json:"sourceGeneration"`
}
type ValidateProposalResult struct {
	Valid        bool   `json:"valid"`
	ProposalHash string `json:"proposalHash"`
}

func ValidateProposal(ctx context.Context, op OperationContext, input ValidateProposalInput) (_ ValidateProposalResult, caught error) {
	defer try.Return(&caught)
	p := input.Proposal
	bad := false
	if p.State != "pending" || p.ApprovedBy != nil || p.ApprovalRevision != 0 {
		bad = true
	}
	entryFields := p.EntryId != nil || p.ExpectedEntryVersion != nil || p.ProposedTitle != nil || p.ProposedBody != nil || p.ProposedLanguage != nil
	glossaryFields := p.SourceLanguage != nil || p.SourceTerm != nil || p.TargetTerm != nil || p.TargetLanguage != nil || p.ExpectedGlossaryGeneration != nil
	switch p.Kind {
	case "entry_create":
		bad = bad || glossaryFields || p.EntryId != nil || p.ExpectedEntryVersion != nil || p.ProposedTitle == nil || p.ProposedBody == nil || p.ProposedLanguage == nil
	case "entry_update":
		bad = bad || glossaryFields || p.EntryId == nil || p.ExpectedEntryVersion == nil || p.ProposedTitle == nil || p.ProposedBody == nil || p.ProposedLanguage == nil
	case "entry_archive":
		bad = bad || glossaryFields || p.EntryId == nil || p.ExpectedEntryVersion == nil || p.ProposedTitle != nil || p.ProposedBody != nil || p.ProposedLanguage != nil
	case "glossary":
		bad = bad || entryFields || p.SourceLanguage == nil || p.SourceTerm == nil || p.TargetTerm == nil || p.TargetLanguage == nil || p.ExpectedGlossaryGeneration == nil
	default:
		bad = true
	}
	try.RejectIf(bad, platform.CodeValidation, false, "提议类型与字段集合不匹配")
	for _, value := range []*string{p.ProposedTitle, p.ProposedBody, p.SourceTerm, p.TargetTerm} {
		try.RejectIf(value != nil && entry.ContainsPrivateMaterial(*value), platform.CodeValidation, false, "提议包含禁止公开的凭证或敏感标记")
	}
	p.PayloadHash = ""
	raw, err := platform.CanonicalJSON(map[string]any{"proposal": p, "sourceGeneration": input.SourceGeneration})
	try.RejectIf(err != nil, platform.CodeInternal, false, "提议摘要编码失败")
	return ValidateProposalResult{Valid: true, ProposalHash: platform.HashBytes(raw)}, nil
}
