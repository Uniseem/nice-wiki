package language

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
)

// PutLanguageInput 与生成类型一致。
type PutLanguageInput = gen.PutLanguageInput

// PutLanguageResult 与生成类型一致。
type PutLanguageResult = gen.PutLanguageResult

// SetLanguageEnabledInput 与生成类型一致。
type SetLanguageEnabledInput = gen.SetLanguageEnabledInput

// SetLanguageEnabledResult 与生成类型一致。
type SetLanguageEnabledResult = gen.SetLanguageEnabledResult

// PutLanguage 保存语言配置。新语言立即启用，非基准语言进入自动翻译。
func PutLanguage(ctx context.Context, op OperationContext, input PutLanguageInput) (_ PutLanguageResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin", platform.CodeForbidden, false, "缺少语言配置权限")
	try.Check(requireIdempotencyKey(input.IdempotencyKey))
	try.Check(acceptStoredTag(input.Language.Tag, input.Language.Direction))
	if _, ok := platform.FindSiteLanguage(input.Language.Tag); !ok {
		return PutLanguageResult{}, platform.NewError(platform.CodeValidation, false, "只能添加预设的站点语言")
	}
	try.RejectIf(input.Language.Version != input.ExpectedVersion+1, platform.CodeVersionMismatch, false, "语言版本必须为预期版本加一")
	try.RejectIf(input.Language.ProfileId != nil && !platform.ValidIdentifier(string(*input.Language.ProfileId)), platform.CodeValidation, false, "翻译档位标识不合法")
	tx, err := openLanguage(ctx, op)
	try.Check(err)
	defer func() { _ = tx.Rollback() }()
	inputHash, err := digestInput(struct {
		CallerService   string              `json:"callerService"`
		DataEpoch       platform.Identifier `json:"dataEpoch"`
		Language        gen.Language        `json:"language"`
		ExpectedVersion int                 `json:"expectedVersion"`
	}{op.CallerService, op.DataEpoch, input.Language, input.ExpectedVersion})
	try.Check(err)
	if raw, found, err := readReceipt(ctx, tx, op, putLanguageFunctionID, input.IdempotencyKey, inputHash); err != nil {
		return PutLanguageResult{}, err
	} else if found {
		var result PutLanguageResult
		try.RejectIf(json.Unmarshal(raw, &result) != nil, platform.CodeInternal, false, "语言配置原回执损坏")
		return result, nil
	}
	try.Check(rejectHeldBarrier(ctx, tx))
	try.Check(rejectLanguageAlias(ctx, tx, input.Language.Tag))
	try.Check(rejectOtherDefault(ctx, tx, input.Language.Tag, input.Language.IsDefault))
	_, epoch, found, err := loadLanguage(ctx, tx, input.Language.Tag)
	try.Check(err)
	now := string(platform.Now())
	if !found {
		try.RejectIf(input.ExpectedVersion != 0, platform.CodeVersionMismatch, false, "语言配置尚未创建")
		input.Language.Enabled = true
		input.Language.AutomaticTranslation = !input.Language.IsDefault
		_, err = tx.ExecContext(ctx, `INSERT INTO languages (
			language_tag, version, enabled, default_language, translation_profile, automatic_translation,
			direction, reflection_enabled, batch_output_tokens, translation_memory_minimum_characters,
			data_epoch, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			input.Language.Tag, input.Language.Version, boolInt(input.Language.Enabled), boolInt(input.Language.IsDefault),
			profileValue(input.Language.ProfileId), boolInt(input.Language.AutomaticTranslation), string(input.Language.Direction),
			boolInt(input.Language.ReflectionEnabled), input.Language.BatchOutputTokens, input.Language.TranslationMemoryMinimumCharacters,
			string(op.DataEpoch), now, now)
		try.Map(err, mapWriteErr)
	} else if input.Language.IsDefault && !input.Language.Enabled {
		return PutLanguageResult{}, platform.NewError(platform.CodeValidation, false, "默认语言不能停用")
	} else if epoch != string(op.DataEpoch) {
		return PutLanguageResult{}, platform.NewError(platform.CodeVersionMismatch, false, "语言代次已变化")
	} else if _, err = updateLanguage(ctx, tx, input, now, op.DataEpoch); err != nil {
		return PutLanguageResult{}, err
	}
	try.Check(enqueueLanguageChanged(tx, input.Language.Tag, input.Language.Version, input.Language.Enabled, op.DataEpoch))
	saved := PutLanguageResult{Language: input.Language}
	try.Check(writeReceipt(ctx, tx, op, putLanguageFunctionID, input.IdempotencyKey, inputHash, saved))
	try.Check(finishTx(tx))
	return saved, nil
}

func updateLanguage(ctx context.Context, tx *sql.Tx, input PutLanguageInput, now string, epoch platform.Identifier) (_ sql.Result, caught error) {
	defer try.Return(&caught)
	result, err := tx.ExecContext(ctx, `UPDATE languages SET version = ?, enabled = ?, default_language = ?,
		translation_profile = ?, automatic_translation = ?, direction = ?, reflection_enabled = ?,
		batch_output_tokens = ?, translation_memory_minimum_characters = ?, updated_at = ?
		WHERE language_tag = ? AND version = ? AND data_epoch = ?`,
		input.Language.Version, boolInt(input.Language.Enabled), boolInt(input.Language.IsDefault),
		profileValue(input.Language.ProfileId), boolInt(input.Language.AutomaticTranslation), string(input.Language.Direction),
		boolInt(input.Language.ReflectionEnabled), input.Language.BatchOutputTokens, input.Language.TranslationMemoryMinimumCharacters,
		now, input.Language.Tag, input.ExpectedVersion, string(epoch))
	try.Map(err, mapWriteErr)
	changed, err := result.RowsAffected()
	try.Map(err, mapWriteErr)
	try.RejectIf(changed != 1, platform.CodeVersionMismatch, false, "语言版本已变化")
	return result, nil
}

// SetLanguageEnabled 启停已有语言。直接启用不会打开自动翻译，也不删除人工译文。
func SetLanguageEnabled(ctx context.Context, op OperationContext, input SetLanguageEnabledInput) (_ SetLanguageEnabledResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin", platform.CodeForbidden, false, "缺少语言配置权限")
	try.Check(requireIdempotencyKey(input.IdempotencyKey))
	try.RejectIf(input.Tag == "", platform.CodeValidation, false, "语言标签为空")
	tx := try.Value(openLanguage(ctx, op))
	defer func() { _ = tx.Rollback() }()
	inputHash := try.Value(digestInput(struct {
		CallerService   string              `json:"callerService"`
		DataEpoch       platform.Identifier `json:"dataEpoch"`
		Tag             string              `json:"tag"`
		Enabled         bool                `json:"enabled"`
		ExpectedVersion int                 `json:"expectedVersion"`
	}{op.CallerService, op.DataEpoch, input.Tag, input.Enabled, input.ExpectedVersion}))
	if raw, found, err := readReceipt(ctx, tx, op, setLanguageEnabledFunctionID, input.IdempotencyKey, inputHash); err != nil {
		return SetLanguageEnabledResult{}, err
	} else if found {
		var result SetLanguageEnabledResult
		try.RejectIf(json.Unmarshal(raw, &result) != nil, platform.CodeInternal, false, "语言启停原回执损坏")
		return result, nil
	}
	try.Check(rejectHeldBarrier(ctx, tx))
	existing, epoch, found := try.Triple(loadLanguage(ctx, tx, input.Tag))
	try.RejectIf(!found, platform.CodeConflict, false, "语言配置不存在")
	try.RejectIf(epoch != string(op.DataEpoch) || existing.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "语言版本或代次已变化")
	try.RejectIf(!input.Enabled && existing.IsDefault, platform.CodeConflict, false, "默认语言不能停用")
	if !input.Enabled {
		// 只结束本域未完成任务。不删除 translation_units，也不调用模型或 jobs。
		if _, err := tx.ExecContext(ctx, `UPDATE translation_jobs SET state = 'cancelled', updated_at = ?
			WHERE target_language = ? AND data_epoch = ? AND state IN ('queued', 'running', 'review')`,
			string(platform.Now()), input.Tag, string(op.DataEpoch)); err != nil {
			return SetLanguageEnabledResult{}, mapWriteErr(err)
		}
	}
	now := string(platform.Now())
	result, err := tx.ExecContext(ctx, `UPDATE languages SET enabled = ?, version = ?, updated_at = ?
		WHERE language_tag = ? AND version = ? AND data_epoch = ?`,
		boolInt(input.Enabled), input.ExpectedVersion+1, now, input.Tag, input.ExpectedVersion, string(op.DataEpoch))
	try.Map(err, mapWriteErr)
	changed, err := result.RowsAffected()
	try.Map(err, mapWriteErr)
	try.RejectIf(changed != 1, platform.CodeVersionMismatch, false, "语言版本已变化")
	existing.Enabled = input.Enabled
	existing.Version = input.ExpectedVersion + 1
	try.Check(enqueueLanguageChanged(tx, existing.Tag, existing.Version, existing.Enabled, op.DataEpoch))
	saved := SetLanguageEnabledResult{Language: existing}
	try.Check(writeReceipt(ctx, tx, op, setLanguageEnabledFunctionID, input.IdempotencyKey, inputHash, saved))
	try.Check(finishTx(tx))
	return saved, nil
}

func rejectOtherDefault(ctx context.Context, tx *sql.Tx, tag string, isDefault bool) error {
	if !isDefault {
		return nil
	}
	var other string
	err := tx.QueryRowContext(ctx, `SELECT language_tag FROM languages WHERE default_language = 1 AND language_tag <> ?`, tag).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "默认语言不可读")
	}
	return platform.NewError(platform.CodeConflict, false, "已存在其他默认语言")
}

// rejectLanguageAlias 保留原文标签显示，但不允许两个配置代表同一规范语言。
func rejectLanguageAlias(ctx context.Context, tx *sql.Tx, tag string) (caught error) {
	defer try.Return(&caught)
	wanted := try.Value(NormalizeLanguageTag(ctx, OperationContext{}, NormalizeLanguageTagInput{Tag: tag}))
	rows, err := tx.QueryContext(ctx, `SELECT language_tag FROM languages WHERE language_tag<>?`, tag)
	try.Map(err, mapWriteErr)
	defer rows.Close()
	for rows.Next() {
		var other string
		err = rows.Scan(&other)
		try.Map(err, mapWriteErr)
		normalized, err := NormalizeLanguageTag(ctx, OperationContext{}, NormalizeLanguageTagInput{Tag: other})
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "现有语言标签不能规范解析")
		try.RejectIf(normalized.Tag == wanted.Tag, platform.CodeConflict, false, "规范语言已存在其他原文标签配置")
	}
	return mapWriteErr(rows.Err())
}
