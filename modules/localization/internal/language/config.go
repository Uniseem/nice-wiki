// Package language 实现语言配置的标识、写入与列表。
// 本文件只拒绝已写明的空标签和长度；大小写、脚本与私用归一化没有可执行规则。
package language

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	textlanguage "golang.org/x/text/language"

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

// EnabledEnglish 返回站点启用的英文标签（en、en-US 等）；没有启用英文时返回 NOT_FOUND。
func EnabledEnglish(ctx context.Context, tx *sql.Tx, op OperationContext) (_ string, caught error) {
	defer try.Return(&caught)
	rows, err := tx.QueryContext(ctx, `SELECT language_tag FROM languages WHERE enabled=1 AND data_epoch=? ORDER BY language_tag`, string(op.DataEpoch))
	try.Map(err, StorageError)
	defer rows.Close()
	for rows.Next() {
		var tag string
		try.Map(rows.Scan(&tag), StorageError)
		if platform.IsEnglishTag(tag) {
			return tag, nil
		}
	}
	try.Map(rows.Err(), StorageError)
	return "", platform.NewError(platform.CodeNotFound, false, "站点没有启用英文")
}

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

// ListLanguagesInput 对应本域 types.json。列表请求没有正文，
// OpenAPI 生成物只有查询参数，没有这个业务输入类型。
type ListLanguagesInput struct {
	IncludeDisabled bool `json:"includeDisabled"`
}

// ListLanguagesResult 与生成类型一致。
type ListLanguagesResult = gen.ListLanguagesResult

// LanguageForTag 在同一只读快照内按规范 BCP47 查找配置并返回展示原文。
func LanguageForTag(ctx context.Context, op OperationContext, tx *sql.Tx, tag string) (_ gen.Language, caught error) {
	defer try.Return(&caught)
	wanted := try.Value(NormalizeLanguageTag(ctx, OperationContext{}, NormalizeLanguageTagInput{Tag: tag}))
	rows, err := tx.QueryContext(ctx, `SELECT language_tag, version, enabled, default_language, translation_profile,
		automatic_translation, direction, reflection_enabled, batch_output_tokens,
		translation_memory_minimum_characters, data_epoch
		FROM languages WHERE data_epoch = ? ORDER BY language_tag`, string(op.DataEpoch))
	try.IO(err, platform.CodeInternal, false, "语言配置不可读")
	defer rows.Close()
	var found gen.Language
	for rows.Next() {
		item, _, scanErr := scanLanguage(rows)
		try.IO(scanErr, platform.CodeInternal, false, "语言配置记录损坏")
		normalized, normalizeErr := NormalizeLanguageTag(ctx, OperationContext{}, NormalizeLanguageTagInput{Tag: item.Tag})
		try.RejectIf(normalizeErr != nil, platform.CodeIntegrityError, false, "既有语言配置不是有效BCP47")
		if normalized.Tag == wanted.Tag {
			try.RejectIf(found.Tag != "", platform.CodeIntegrityError, false, "规范语言存在多个原文配置")
			found = item
		}
	}
	err = rows.Err()
	try.IO(err, platform.CodeInternal, false, "语言配置不可读")
	try.RejectIf(found.Tag == "", platform.CodeNotFound, false, "语言配置不存在")
	return found, nil
}

// ListLanguages 从本域语言表读取当前代次的配置。
// 缺译不改变启用状态；响应只含语言配置，不含模型密钥。
func ListLanguages(ctx context.Context, op OperationContext, input ListLanguagesInput) (_ ListLanguagesResult, caught error) {
	defer try.Return(&caught)
	if input.IncludeDisabled {
		if op.CallerService == "public-site" && op.Actor.Kind == "service" {
			try.Check(requireActor(op))
			return ListLanguagesResult{}, platform.NewError(platform.CodeForbidden, false, "公开站点服务只能读取已启用语言")
		}
		try.RejectIf(op.Actor.Kind != "admin", platform.CodeForbidden, false, "停用语言列表需要语言管理权限")
	}
	tx := try.Value(openLanguage(ctx, op))
	defer func() { _ = tx.Rollback() }()
	try.Check(rejectHeldBarrier(ctx, tx))
	query := `SELECT language_tag, version, enabled, default_language, translation_profile, automatic_translation,
		direction, reflection_enabled, batch_output_tokens, translation_memory_minimum_characters, data_epoch
		FROM languages WHERE data_epoch = ?`
	args := []any{string(op.DataEpoch)}
	if !input.IncludeDisabled {
		query += ` AND enabled = 1`
	}
	query += ` ORDER BY default_language DESC, language_tag ASC LIMIT ?`
	args = append(args, maxLanguages+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	try.IO(err, platform.CodeInternal, false, "语言列表不可读")
	defer rows.Close()
	languages := make([]gen.Language, 0)
	for rows.Next() {
		item, _, err := scanLanguage(rows)
		try.IO(err, platform.CodeInternal, false, "语言列表记录损坏")
		languages = append(languages, item)
		try.RejectIf(len(languages) > maxLanguages, platform.CodeInternal, false, "语言数量超过登记上限")
	}
	try.IO(rows.Err(), platform.CodeInternal, false, "语言列表不可读")
	return ListLanguagesResult{Languages: languages}, nil
}

// OperationContext 是平台可信执行上下文的本域别名。
type OperationContext = platform.OperationContext

// NormalizeLanguageTagInput 对应 types.json。该函数没有 HTTP 操作，生成客户端不包含这个类型。
type NormalizeLanguageTagInput struct {
	Tag string `json:"tag"`
}

// NormalizeLanguageTagResult 对应 types.json。失败时结果无效。
type NormalizeLanguageTagResult struct {
	Tag       string `json:"tag"`
	Direction string `json:"direction"`
}

// NormalizeLanguageTag 用已批准的 x/text/language 规范BCP47；配置展示标签仍按用户原文保存。
func NormalizeLanguageTag(ctx context.Context, op OperationContext, input NormalizeLanguageTagInput) (_ NormalizeLanguageTagResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Tag == "" || len(input.Tag) > 35 || strings.Contains(input.Tag, "_"), platform.CodeValidation, false, "语言标签为空、超过35或使用非BCP47分隔符")
	tag, err := textlanguage.Parse(input.Tag)
	try.RejectIf(err != nil, platform.CodeValidation, false, "语言标签不是有效BCP47")
	normalized := tag.String()
	try.RejectIf(len(normalized) > 35, platform.CodeValidation, false, "规范语言标签超过35")
	base, _ := tag.Base()
	direction := "ltr"
	switch base.String() {
	case "ar", "he", "fa", "ur":
		direction = "rtl"
	}
	return NormalizeLanguageTagResult{Tag: normalized, Direction: direction}, nil
}

type LanguageSuggestionPolicy struct {
	Enabled    bool               `json:"enabled"`
	Version    int64              `json:"version"`
	ApprovalID string             `json:"approvalId,omitempty"`
	SiteID     string             `json:"siteId"`
	DataEpoch  string             `json:"dataEpoch"`
	ApprovedAt platform.Timestamp `json:"approvedAt,omitempty"`
}
type ReadLanguageSuggestionPolicyInput struct{}
type PutLanguageSuggestionPolicyInput struct {
	Enabled         bool   `json:"enabled"`
	ExpectedVersion int64  `json:"expectedVersion"`
	IdempotencyKey  string `json:"idempotencyKey"`
}
type ReadLanguageSuggestionApprovalInput struct {
	ApprovalID string `json:"approvalId"`
}
type ReadLanguageSuggestionApprovalResult = LanguageSuggestionPolicy

func readSuggestionPolicy(ctx context.Context, tx *sql.Tx, op OperationContext) (LanguageSuggestionPolicy, error) {
	result := LanguageSuggestionPolicy{SiteID: op.Actor.SiteID, DataEpoch: op.DataEpoch}
	var enabled int
	err := tx.QueryRowContext(ctx, `SELECT a.enabled,p.version,p.approval_id,a.approved_at
 FROM suggestion_policy p JOIN suggestion_approvals a ON a.approval_id=p.approval_id AND a.site_id=p.site_id AND a.data_epoch=p.data_epoch AND a.version=p.version
 WHERE p.site_id=? AND p.data_epoch=?`, op.Actor.SiteID, op.DataEpoch).Scan(&enabled, &result.Version, &result.ApprovalID, &result.ApprovedAt)
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM suggestion_policy WHERE site_id=? AND data_epoch=?)`, op.Actor.SiteID, op.DataEpoch).Scan(&exists); err != nil {
			return result, StorageError(err)
		}
		if exists {
			return result, platform.NewError(platform.CodeIntegrityError, false, "语言建议批准指针损坏")
		}
		return result, nil
	}
	if err != nil {
		return result, StorageError(err)
	}
	result.Enabled = enabled == 1
	return result, nil
}

// CurrentSuggestionPolicy 在调用方事务里读当前语言建议开关（无配置即关闭）。
func CurrentSuggestionPolicy(ctx context.Context, tx *sql.Tx, op OperationContext) (LanguageSuggestionPolicy, error) {
	return readSuggestionPolicy(ctx, tx, op)
}

func ReadLanguageSuggestionPolicy(ctx context.Context, op OperationContext, input ReadLanguageSuggestionPolicyInput) (LanguageSuggestionPolicy, error) {
	if err := RequireAdministrator(op); err != nil {
		return LanguageSuggestionPolicy{}, err
	}
	var result LanguageSuggestionPolicy
	err := ReadData(ctx, op, func(tx *sql.Tx) error { var err error; result, err = readSuggestionPolicy(ctx, tx, op); return err })
	return result, err
}

// PutLanguageSuggestionPolicy 只接受管理员明确开启，不把站点内容偏好转成付费批准。
func PutLanguageSuggestionPolicy(ctx context.Context, op OperationContext, input PutLanguageSuggestionPolicyInput) (LanguageSuggestionPolicy, error) {
	if err := RequireAdministrator(op); err != nil {
		return LanguageSuggestionPolicy{}, err
	}
	var result LanguageSuggestionPolicy
	err := Mutate(ctx, op, "localization.PutLanguageSuggestionPolicy", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		current := try.Value(readSuggestionPolicy(ctx, tx, op))
		try.RejectIf(current.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "语言建议开关版本已变化")
		result = LanguageSuggestionPolicy{Enabled: input.Enabled, Version: current.Version + 1, ApprovalID: platform.NewIdentifier(), SiteID: op.Actor.SiteID, DataEpoch: op.DataEpoch, ApprovedAt: platform.Now()}
		if _, err := tx.ExecContext(ctx, `INSERT INTO suggestion_approvals(approval_id,site_id,data_epoch,version,enabled,approved_at,approved_by,permission_revision,root_operation_id) VALUES(?,?,?,?,?,?,?,?,?)`, result.ApprovalID, result.SiteID, result.DataEpoch, result.Version, boolInt(result.Enabled), result.ApprovedAt, op.Actor.SubjectID, op.Actor.PermissionRevision, op.RootOperationID); err != nil {
			return StorageError(err)
		}
		saved, err := tx.ExecContext(ctx, `INSERT INTO suggestion_policy(site_id,data_epoch,version,approval_id) VALUES(?,?,?,?) ON CONFLICT(site_id,data_epoch) DO UPDATE SET version=excluded.version,approval_id=excluded.approval_id WHERE suggestion_policy.version=?`, result.SiteID, result.DataEpoch, result.Version, result.ApprovalID, input.ExpectedVersion)
		try.Map(err, StorageError)
		count, err := saved.RowsAffected()
		try.Map(err, StorageError)
		try.RejectIf(count != 1, platform.CodeVersionMismatch, false, "语言建议开关并发改变")
		return nil
	})
	return result, err
}

// ReadLanguageSuggestionApproval 让网关从持久权威核每个新attempt的许可。
func ReadLanguageSuggestionApproval(ctx context.Context, op OperationContext, input ReadLanguageSuggestionApprovalInput) (ReadLanguageSuggestionApprovalResult, error) {
	if op.CallerService != "model-gateway" || op.Actor.Kind != "service" || op.Actor.SubjectID != "model-gateway" {
		return LanguageSuggestionPolicy{}, platform.NewError(platform.CodeForbidden, false, "批准核验只允许模型网关纯服务")
	}
	var result LanguageSuggestionPolicy
	err := ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var err error
		result, err = readSuggestionPolicy(ctx, tx, op)
		try.Check(err)
		try.RejectIf(result.ApprovalID == "" || result.ApprovalID != input.ApprovalID, platform.CodeNotFound, false, "当前语言建议批准不存在")
		return nil
	})
	return result, err
}

func NewSuggestionPolicyHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"readLanguageSuggestionPolicy": JSONHandler(ReadLanguageSuggestionPolicy),
		"putLanguageSuggestionPolicy": JSONHandler(PutLanguageSuggestionPolicy, func(input *PutLanguageSuggestionPolicyInput, r *http.Request) error {
			if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
				return platform.NewError(platform.CodeValidation, false, "幂等头与正文不同")
			}
			return nil
		}),
		"readLanguageSuggestionApproval": JSONHandler(ReadLanguageSuggestionApproval, func(input *ReadLanguageSuggestionApprovalInput, r *http.Request) error {
			input.ApprovalID = r.PathValue("approvalId")
			return nil
		}),
	}
}
