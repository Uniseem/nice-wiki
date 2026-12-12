package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
)

type CancelTranslationInput = gen.CancelTranslationInput
type CancelTranslationResult = gen.CancelTranslationResult

// CancelTranslation 提交取消状态，再通知本进程正在执行的翻译批次。
func CancelTranslation(ctx context.Context, op OperationContext, input CancelTranslationInput) (CancelTranslationResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return CancelTranslationResult{}, err
	}
	var result CancelTranslationResult
	err := language.Mutate(ctx, op, "localization.CancelTranslation", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var ref, target, state string
		err := tx.QueryRowContext(ctx, `SELECT publication_ref,target_language,state FROM translation_manifests WHERE translation_id=? AND data_epoch=?`, input.TranslationId, op.DataEpoch).Scan(&ref, &target, &state)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "译文不存在")
		try.Map(err, language.StorageError)
		try.RejectIf(state != "queued" && state != "running", platform.CodeConflict, false, "只有排队或进行中的译文可以取消")
		if _, err := tx.ExecContext(ctx, `UPDATE translation_manifests SET state='cancelled',updated_at=? WHERE translation_id=? AND state IN('queued','running')`, platform.Now(), input.TranslationId); err != nil {
			return language.StorageError(err)
		}
		var document gen.PublishedRevisionRef
		try.RejectIf(json.Unmarshal([]byte(ref), &document) != nil, platform.CodeIntegrityError, false, "译文来源引用损坏")
		var total int
		try.Map(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM translation_units WHERE translation_id=?`, input.TranslationId).Scan(&total), language.StorageError)
		result = CancelTranslationResult{Translation: gen.Translation{TranslationId: input.TranslationId, Document: document, TargetLanguage: target, State: gen.TranslationState("cancelled"), Total: total, MemoryVersionHash: platform.HashBytes(nil)}}
		return nil
	})
	if err == nil {
		if stop, running := executing.Load(input.TranslationId); running {
			stop.(context.CancelCauseFunc)(errTranslationCancelled)
		}
	}
	return result, err
}

// translationCancelled 执行协程在每批调用模型之前检查，被取消就停止。
func translationCancelled(ctx context.Context, op OperationContext, translationID string) bool {
	cancelled := false
	_ = language.ReadData(ctx, op, func(tx *sql.Tx) error {
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM translation_manifests WHERE translation_id=?`, translationID).Scan(&state); err == nil {
			cancelled = state == "cancelled"
		}
		return nil
	})
	return cancelled
}
