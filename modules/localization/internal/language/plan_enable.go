package language

import (
	"context"
	"database/sql"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
)

// EnableLanguageForPlan 在批准事务内把预期代次的语言切换为自动翻译。
func EnableLanguageForPlan(ctx context.Context, op OperationContext, tx *sql.Tx, tag string, expectedVersion int) (_ gen.Language, caught error) {
	defer try.Return(&caught)
	existing, epoch, found := try.Triple(loadLanguage(ctx, tx, tag))
	try.RejectIf(!found, platform.CodeValidation, false, "语言配置不存在")
	try.RejectIf(epoch != string(op.DataEpoch) || existing.Version != expectedVersion, platform.CodeVersionMismatch, false, "批准期间语言版本或代次已变化")
	try.RejectIf(existing.AutomaticTranslation, platform.CodeConflict, false, "语言计划已被批准")
	try.RejectIf(existing.ProfileId == nil || !platform.ValidIdentifier(string(*existing.ProfileId)), platform.CodeValidation, false, "语言没有可用翻译档位")
	result, err := tx.ExecContext(ctx, `UPDATE languages SET enabled = 1, automatic_translation = 1,
		version = ?, updated_at = ? WHERE language_tag = ? AND version = ? AND data_epoch = ?`,
		expectedVersion+1, string(platform.Now()), tag, expectedVersion, string(op.DataEpoch))
	try.Map(err, mapWriteErr)
	changed, err := result.RowsAffected()
	try.Map(err, mapWriteErr)
	try.RejectIf(changed != 1, platform.CodeVersionMismatch, false, "语言计划批准前配置已变化")
	existing.Enabled = true
	existing.AutomaticTranslation = true
	existing.Version = expectedVersion + 1
	err = enqueueLanguageChanged(tx, existing.Tag, existing.Version, true, op.DataEpoch)
	try.Check(err)
	return existing, nil
}
