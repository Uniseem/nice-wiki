// Package glossary 管理人工/批准术语和固定代数；不反向请求memory。
package glossary

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
)

type PutGlossaryTermInput = gen.PutGlossaryTermInput
type PutGlossaryTermResult = gen.PutGlossaryTermResult
type DeleteGlossaryTermInput struct {
	TermId          string `json:"termId"`
	ExpectedVersion int    `json:"expectedVersion"`
	IdempotencyKey  string `json:"idempotencyKey"`
}
type DeleteGlossaryTermResult = gen.DeleteGlossaryTermResult

func NormalizeTerm(ctx context.Context, op OperationContext, t gen.GlossaryTerm) (gen.GlossaryTerm, error) {
	a, err := language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: t.SourceLanguage})
	if err != nil {
		return t, err
	}
	b, err := language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: t.TargetLanguage})
	if err != nil {
		return t, err
	}
	t.SourceLanguage = a.Tag
	t.TargetLanguage = b.Tag
	t.SourceTerm = norm.NFC.String(strings.TrimSpace(t.SourceTerm))
	t.TargetTerm = norm.NFC.String(strings.TrimSpace(t.TargetTerm))
	if t.SourceTerm == "" || t.TargetTerm == "" || utf8.RuneCountInString(t.SourceTerm) > 256 || utf8.RuneCountInString(t.TargetTerm) > 256 {
		return t, platform.NewError(platform.CodeValidation, false, "术语必须为1到256个字符")
	}
	if (t.Scope == "document" && (t.DocumentId == nil || !platform.ValidIdentifier(*t.DocumentId))) || (t.Scope == "global" && t.DocumentId != nil) {
		return t, platform.NewError(platform.CodeValidation, false, "术语范围与文档字段不匹配")
	}
	return t, nil
}
func PutGlossaryTerm(ctx context.Context, op OperationContext, input PutGlossaryTermInput) (_ PutGlossaryTermResult, caught error) {
	defer try.Return(&caught)
	try.Check(language.RequireAdministrator(op))
	normalized, err := NormalizeTerm(ctx, op, input.Term)
	try.Check(err)
	normalized.Source = "manual"
	normalized.ExtractionBatchId = nil
	var result PutGlossaryTermResult
	err = language.Mutate(ctx, op, "localization.PutGlossaryTerm", input.IdempotencyKey, input, &result, func(tx *sql.Tx) error {
		var err error
		result.Term, result.Generation, err = StoreTerm(ctx, tx, op, normalized, input.ExpectedVersion)
		return err
	})
	return result, err
}
func StoreTerm(ctx context.Context, tx *sql.Tx, op OperationContext, t gen.GlossaryTerm, expected int) (gen.GlossaryTerm, int, error) {
	var oldVersion int
	var oldSource, oldTarget, oldEpoch string
	err := tx.QueryRowContext(ctx, `SELECT version,source_language,target_language,data_epoch FROM glossary WHERE term_id=?`, t.TermId).Scan(&oldVersion, &oldSource, &oldTarget, &oldEpoch)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return t, 0, language.StorageError(err)
	}
	if err == nil && oldEpoch != op.DataEpoch {
		return t, 0, platform.NewError(platform.CodeVersionMismatch, false, "术语数据代次已变化")
	}
	if oldVersion != expected {
		return t, 0, platform.NewError(platform.CodeVersionMismatch, false, "术语版本已变化")
	}
	document := ""
	if t.DocumentId != nil {
		document = *t.DocumentId
	}
	var duplicate string
	err = tx.QueryRowContext(ctx, `SELECT term_id FROM glossary WHERE source_language=? AND target_language=? AND scope=? AND COALESCE(document_id,'')=? AND source_term=? AND deleted=0 AND term_id<>?`, t.SourceLanguage, t.TargetLanguage, t.Scope, document, t.SourceTerm, t.TermId).Scan(&duplicate)
	if err == nil {
		return t, 0, platform.NewError(platform.CodeConflict, false, "同范围原词已存在术语")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return t, 0, language.StorageError(err)
	}
	generation, err := AdvanceGeneration(ctx, tx)
	if err != nil {
		return t, 0, err
	}
	t.Version = oldVersion + 1
	t.Generation = generation
	_, err = tx.ExecContext(ctx, `INSERT INTO glossary(term_id,source_language,target_language,source_term,target_term,scope,document_id,version,generation,source,extraction_batch_id,data_epoch,created_at,updated_at,deleted) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,0) ON CONFLICT(term_id) DO UPDATE SET source_language=excluded.source_language,target_language=excluded.target_language,source_term=excluded.source_term,target_term=excluded.target_term,scope=excluded.scope,document_id=excluded.document_id,version=excluded.version,generation=excluded.generation,source=excluded.source,extraction_batch_id=excluded.extraction_batch_id,updated_at=excluded.updated_at,deleted=0`, t.TermId, t.SourceLanguage, t.TargetLanguage, t.SourceTerm, t.TargetTerm, t.Scope, t.DocumentId, t.Version, t.Generation, t.Source, t.ExtractionBatchId, op.DataEpoch, platform.Now(), platform.Now())
	if err != nil {
		return t, 0, language.StorageError(err)
	}
	if err = PublishChange(ctx, tx, op, t.SourceLanguage, t.TargetLanguage, generation, []string{t.TermId}, string(t.Source)); err != nil {
		return t, 0, err
	}
	if oldSource != "" && (oldSource != t.SourceLanguage || oldTarget != t.TargetLanguage) {
		if err = PublishChange(ctx, tx, op, oldSource, oldTarget, generation, []string{t.TermId}, string(t.Source)); err != nil {
			return t, 0, err
		}
	}
	return t, generation, nil
}
func AdvanceGeneration(ctx context.Context, tx *sql.Tx) (int, error) {
	_, err := tx.ExecContext(ctx, `UPDATE domain_versions SET glossary_generation=glossary_generation+1 WHERE singleton=1`)
	if err != nil {
		return 0, language.StorageError(err)
	}
	return Generation(ctx, tx)
}
func DeleteGlossaryTerm(ctx context.Context, op OperationContext, input DeleteGlossaryTermInput) (DeleteGlossaryTermResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return DeleteGlossaryTermResult{}, err
	}
	var result DeleteGlossaryTermResult
	err := language.Mutate(ctx, op, "localization.DeleteGlossaryTerm", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		t, err := scanTerm(tx.QueryRowContext(ctx, `SELECT `+termColumns+` FROM glossary WHERE term_id=? AND deleted=0 AND data_epoch=?`, input.TermId, op.DataEpoch))
		try.Check(err)
		try.RejectIf(t.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "术语版本已变化")
		generation, err := AdvanceGeneration(ctx, tx)
		try.Check(err)
		_, err = tx.ExecContext(ctx, `UPDATE glossary SET deleted=1,version=version+1,generation=?,updated_at=? WHERE term_id=? AND version=? AND data_epoch=? AND deleted=0`, generation, platform.Now(), t.TermId, t.Version, op.DataEpoch)
		try.Map(err, language.StorageError)
		result = DeleteGlossaryTermResult{Deleted: true, Generation: generation}
		return PublishChange(ctx, tx, op, t.SourceLanguage, t.TargetLanguage, generation, []string{t.TermId}, string(t.Source))
	})
	return result, err
}
func PublishChange(ctx context.Context, tx *sql.Tx, op OperationContext, source, target string, generation int, ids []string, origin string) error {
	if _, err := HandleGlossaryChange(ctx, tx, op, source, target, generation); err != nil {
		return err
	}
	return language.EmitReference(tx, op, "glossary.changed", "glossary", generation, map[string]any{"generation": generation, "sourceLanguage": source, "targetLanguage": target, "termIds": ids, "source": origin, "dataEpoch": op.DataEpoch})
}

type OperationContext = platform.OperationContext
type ListGlossaryInput struct {
	SourceLanguage string  `json:"sourceLanguage"`
	TargetLanguage string  `json:"targetLanguage"`
	Cursor         *string `json:"cursor,omitempty"`
	Limit          int     `json:"limit"`
}
type ListGlossaryResult = gen.ListGlossaryResult

const termColumns = `term_id,version,source_language,target_language,source_term,target_term,scope,document_id,generation,source,extraction_batch_id`

type rowScanner interface{ Scan(...any) error }

func scanTerm(row rowScanner) (gen.GlossaryTerm, error) {
	var t gen.GlossaryTerm
	var document, batch sql.NullString
	err := row.Scan(&t.TermId, &t.Version, &t.SourceLanguage, &t.TargetLanguage, &t.SourceTerm, &t.TargetTerm, &t.Scope, &document, &t.Generation, &t.Source, &batch)
	if document.Valid {
		t.DocumentId = &document.String
	}
	if batch.Valid {
		t.ExtractionBatchId = &batch.String
	}
	if errors.Is(err, sql.ErrNoRows) {
		return t, platform.NewError(platform.CodeNotFound, false, "术语不存在")
	}
	return t, language.StorageError(err)
}
func Generation(ctx context.Context, tx *sql.Tx) (int, error) {
	var g int
	err := tx.QueryRowContext(ctx, `SELECT glossary_generation FROM domain_versions WHERE singleton=1`).Scan(&g)
	return g, language.StorageError(err)
}

type glossaryCursor struct {
	Source     string `json:"source"`
	Target     string `json:"target"`
	Generation int    `json:"generation"`
	Last       string `json:"last"`
	Epoch      string `json:"epoch"`
}

func ListGlossary(ctx context.Context, op OperationContext, input ListGlossaryInput) (_ ListGlossaryResult, caught error) {
	defer try.Return(&caught)
	a := try.Value(language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: input.SourceLanguage}))
	b := try.Value(language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: input.TargetLanguage}))
	input.SourceLanguage = a.Tag
	input.TargetLanguage = b.Tag

	try.Check(language.RequireAdministrator(op))
	result := ListGlossaryResult{Terms: []gen.GlossaryTerm{}}
	err := language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		generation := try.Value(Generation(ctx, tx))
		result.Generation = generation
		cursor := glossaryCursor{Source: input.SourceLanguage, Target: input.TargetLanguage, Generation: generation, Epoch: op.DataEpoch}
		if input.Cursor != nil {
			raw, err := base64.RawURLEncoding.DecodeString(*input.Cursor)
			try.RejectIf(err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Source != input.SourceLanguage || cursor.Target != input.TargetLanguage || cursor.Epoch != op.DataEpoch, platform.CodeValidation, false, "术语分页游标不匹配")
			try.RejectIf(cursor.Generation != generation, platform.CodeVersionMismatch, false, "术语已变化，请重新查询")
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+termColumns+` FROM glossary WHERE source_language=? AND target_language=? AND term_id>? AND deleted=0 AND data_epoch=? ORDER BY term_id LIMIT ?`, input.SourceLanguage, input.TargetLanguage, cursor.Last, op.DataEpoch, input.Limit+1)
		try.Map(err, language.StorageError)
		defer rows.Close()
		for rows.Next() {
			t := try.Value(scanTerm(rows))
			result.Terms = append(result.Terms, t)
		}
		err = rows.Err()
		try.Map(err, language.StorageError)
		if len(result.Terms) > input.Limit {
			result.Terms = result.Terms[:input.Limit]
			cursor.Last = result.Terms[len(result.Terms)-1].TermId
			raw, _ := json.Marshal(cursor)
			next := base64.RawURLEncoding.EncodeToString(raw)
			result.NextCursor = &next
		}
		return nil
	})
	return result, err
}

type ApplyApprovedGlossaryProposalInput = gen.ApplyApprovedGlossaryProposalInput
type ApplyApprovedGlossaryProposalResult = gen.ApplyApprovedGlossaryProposalResult

// ApplyApprovedGlossaryProposal 只接受memory签名的持久人工批准；重试不重复创建术语。
func ApplyApprovedGlossaryProposal(ctx context.Context, op OperationContext, input ApplyApprovedGlossaryProposalInput) (_ ApplyApprovedGlossaryProposalResult, caught error) {
	defer try.Return(&caught)
	p := input.Proposal
	try.RejectIf(op.CallerService != "memory" || op.Actor.Kind != "service" || op.Actor.SubjectID != "memory" || p.ApprovalRevision < 1 || !platform.ValidIdentifier(p.ApprovedBy) || input.IdempotencyKey != p.ProposalId, platform.CodeForbidden, false, "术语命令缺少可信memory人工批准")
	term, err := NormalizeTerm(ctx, op, p.Term)
	try.Check(err)
	try.RejectIf(term.Source != "manual", platform.CodeForbidden, false, "人工批准命令不能声明自动术语")
	var result ApplyApprovedGlossaryProposalResult
	err = language.Mutate(ctx, op, "localization.ApplyApprovedGlossaryProposal", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		rawTerm, _ := platform.CanonicalJSON(p.Term)
		var digest, state, by, epoch, site, root string
		var revision, expectedGeneration, resultGeneration int
		var oldTerm []byte
		var termID sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT proposal_hash,state,approved_by,approval_revision,term_json,data_epoch,site_id,root_operation_id,term_id,expected_glossary_generation,result_generation FROM approved_proposals WHERE proposal_id=?`, p.ProposalId).Scan(&digest, &state, &by, &revision, &oldTerm, &epoch, &site, &root, &termID, &expectedGeneration, &resultGeneration)
		generation := try.Value(Generation(ctx, tx))
		if err == nil {
			try.RejectIf(digest != p.ProposalHash || by != p.ApprovedBy || revision != p.ApprovalRevision || string(oldTerm) != string(rawTerm) || epoch != op.DataEpoch || site != op.Actor.SiteID || root != op.RootOperationID || expectedGeneration != p.ExpectedGlossaryGeneration, platform.CodeConflict, false, "批准命令已绑定不同内容、根或代次")
			result.Applied = state == "applied"
			result.Generation = resultGeneration
			if termID.Valid {
				result.TermId = &termID.String
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return language.StorageError(err)
		}
		state = "rejected"
		if generation == p.ExpectedGlossaryGeneration {
			saved, next, writeErr := StoreTerm(ctx, tx, op, term, 0)
			if writeErr == nil {
				result.Applied = true
				result.Generation = next
				result.TermId = &saved.TermId
				state = "applied"
			} else {
				var cause *platform.Error
				if !errors.As(writeErr, &cause) || (cause.Code != platform.CodeConflict && cause.Code != platform.CodeVersionMismatch) {
					return writeErr
				}
			}
		}
		if !result.Applied {
			result.Generation = generation
		}
		var storedID any
		if result.TermId != nil {
			storedID = *result.TermId
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO approved_proposals(proposal_id,proposal_hash,state,term_id,approved_by,approval_revision,expected_glossary_generation,term_json,data_epoch,created_at,updated_at,site_id,root_operation_id,result_generation) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, p.ProposalId, p.ProposalHash, state, storedID, p.ApprovedBy, p.ApprovalRevision, p.ExpectedGlossaryGeneration, string(rawTerm), op.DataEpoch, platform.Now(), platform.Now(), op.Actor.SiteID, op.RootOperationID, result.Generation)
		try.Map(err, language.StorageError)
		payload := map[string]any{"proposalId": p.ProposalId, "proposalHash": p.ProposalHash, "approvalRevision": p.ApprovalRevision, "result": state, "glossaryGeneration": result.Generation, "dataEpoch": op.DataEpoch}
		if result.TermId != nil {
			payload["termId"] = *result.TermId
		}
		return language.EmitReference(tx, op, "glossary.proposal."+state, p.ProposalId, p.ApprovalRevision, payload)
	})
	return result, err
}

type RollbackAutomaticGlossaryBatchInput struct {
	BatchId            string `json:"batchId"`
	ExpectedGeneration int    `json:"expectedGeneration"`
	IdempotencyKey     string `json:"idempotencyKey"`
}
type RollbackAutomaticGlossaryBatchResult struct {
	Removed    int `json:"removed"`
	Generation int `json:"generation"`
}

func RollbackAutomaticGlossaryBatch(ctx context.Context, op OperationContext, input RollbackAutomaticGlossaryBatchInput) (RollbackAutomaticGlossaryBatchResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return RollbackAutomaticGlossaryBatchResult{}, err
	}
	var result RollbackAutomaticGlossaryBatchResult
	err := language.Mutate(ctx, op, "localization.RollbackAutomaticGlossaryBatch", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		g := try.Value(Generation(ctx, tx))
		try.RejectIf(g != input.ExpectedGeneration, platform.CodeVersionMismatch, false, "术语代数已变化")
		rows, err := tx.QueryContext(ctx, `SELECT term_id,source_language,target_language FROM glossary WHERE extraction_batch_id=? AND source='auto' AND deleted=0 AND data_epoch=? ORDER BY term_id`, input.BatchId, op.DataEpoch)
		try.Map(err, language.StorageError)
		type pair struct{ source, target string }
		groups := map[pair][]string{}
		ids := []string{}
		for rows.Next() {
			var id, a, b string
			if err = rows.Scan(&id, &a, &b); err != nil {
				rows.Close()
				return language.StorageError(err)
			}
			ids = append(ids, id)
			groups[pair{a, b}] = append(groups[pair{a, b}], id)
		}
		err = rows.Err()
		rows.Close()
		try.Map(err, language.StorageError)
		try.RejectIf(len(ids) > 256, platform.CodeIntegrityError, false, "自动术语批次超过已登记上限")
		if len(ids) == 0 {
			result.Generation = g
			return nil
		}
		result.Generation, err = AdvanceGeneration(ctx, tx)
		try.Check(err)
		res, err := tx.ExecContext(ctx, `UPDATE glossary SET deleted=1,version=version+1,generation=?,updated_at=? WHERE extraction_batch_id=? AND source='auto' AND deleted=0 AND data_epoch=?`, result.Generation, platform.Now(), input.BatchId, op.DataEpoch)
		try.Map(err, language.StorageError)
		removed, _ := res.RowsAffected()
		result.Removed = int(removed)
		pairs := []pair{}
		for p := range groups {
			pairs = append(pairs, p)
		}
		sort.Slice(pairs, func(i, j int) bool {
			if pairs[i].source != pairs[j].source {
				return pairs[i].source < pairs[j].source
			}
			return pairs[i].target < pairs[j].target
		})
		for _, p := range pairs {
			err = PublishChange(ctx, tx, op, p.source, p.target, result.Generation, groups[p], "auto")
			try.Check(err)
		}
		return nil
	})
	return result, err
}

// HandleGlossaryChange 与术语提交同事务失效机翻；保护文本仅置review，不重新计费。
func HandleGlossaryChange(ctx context.Context, tx *sql.Tx, op OperationContext, source, target string, generation int) (_ int, caught error) {
	defer try.Return(&caught)
	result, err := tx.ExecContext(ctx, `UPDATE translation_manifests SET state='stale',updated_at=? WHERE target_language=? AND data_epoch=? AND glossary_generation<? AND state IN('ready','review') AND EXISTS(SELECT 1 FROM translation_units u WHERE u.translation_id=translation_manifests.translation_id AND u.origin='machine' AND u.protected=0)`, platform.Now(), target, op.DataEpoch, generation)
	try.Map(err, language.StorageError)
	count, err := result.RowsAffected()
	try.Map(err, language.StorageError)
	_, err = tx.ExecContext(ctx, `UPDATE translation_units SET status='review',updated_at=? WHERE target_language=? AND data_epoch=? AND (protected=1 OR origin='human')`, platform.Now(), target, op.DataEpoch)
	return int(count), language.StorageError(err)
}

// NewGlossaryHandlers 只做HTTP协议转换，结构与权限均由公共入口建立。
func NewGlossaryHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"putGlossaryTerm": glossaryJSON(PutGlossaryTerm, http.StatusOK, func(i *PutGlossaryTermInput, r *http.Request) error {
			if i.Term.TermId != r.PathValue("termId") {
				return platform.NewError(platform.CodeValidation, false, "路径与术语正文不一致")
			}
			return nil
		}),
		"deleteGlossaryTerm": glossaryJSON(DeleteGlossaryTerm, http.StatusOK, func(i *DeleteGlossaryTermInput, r *http.Request) error {
			i.TermId = r.PathValue("termId")
			i.ExpectedVersion, _ = strconv.Atoi(r.URL.Query().Get("expectedVersion"))
			i.IdempotencyKey = r.Header.Get("Idempotency-Key")
			return nil
		}),
		"listGlossary": glossaryJSON(ListGlossary, http.StatusOK, func(i *ListGlossaryInput, r *http.Request) error {
			i.SourceLanguage = r.URL.Query().Get("sourceLanguage")
			i.TargetLanguage = r.URL.Query().Get("targetLanguage")
			i.Limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
			if r.URL.Query().Has("cursor") {
				v := r.URL.Query().Get("cursor")
				i.Cursor = &v
			}
			return nil
		}),
		"applyApprovedGlossaryProposal": glossaryJSON(ApplyApprovedGlossaryProposal, http.StatusAccepted),
		"rollbackAutomaticGlossaryBatch": glossaryJSON(RollbackAutomaticGlossaryBatch, http.StatusOK, func(i *RollbackAutomaticGlossaryBatchInput, r *http.Request) error {
			if i.BatchId != r.PathValue("batchId") {
				return platform.NewError(platform.CodeValidation, false, "路径与术语批次不一致")
			}
			return nil
		}),
	}
}
func glossaryJSON[I, R any](fn func(context.Context, OperationContext, I) (R, error), status int, bind ...func(*I, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, _ := platform.OperationContextFrom(r.Context())
		var input I
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "术语请求无法转换"), op.RequestID))
				return
			}
		}
		for _, bindInput := range bind {
			if err := bindInput(&input, r); err != nil {
				_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
				return
			}
		}
		result, err := fn(r.Context(), op, input)
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(result)
	})
}
