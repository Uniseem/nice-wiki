// Package glossary 管理人工/批准术语和固定代数；不反向请求memory。
package glossary

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
)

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
