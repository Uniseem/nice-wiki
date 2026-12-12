package language

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

const (
	putLanguageFunctionID        = "localization.PutLanguage"
	setLanguageEnabledFunctionID = "localization.SetLanguageEnabled"
	languageChangedEvent         = "localization.language.changed"
	// unsignedServiceSite 是公共入口在没有已核站点时写入的占位值。
	// 本域不把它当作真实站点，也不自行补签。
	unsignedServiceSite = "system"
	receiptTTL          = 7 * 24 * time.Hour
	maxLanguages        = 256
)

func requireActor(op OperationContext) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!platform.ValidIdentifier(op.Actor.SubjectID), platform.CodeUnauthenticated, false, "操作主体缺失")
	try.RejectIf(op.Actor.SiteID == "" || op.Actor.SiteID == unsignedServiceSite || !platform.ValidIdentifier(op.Actor.SiteID), platform.CodeDependencyUnavailable, true, "缺少已核本站")
	return nil
}

func requireIdempotencyKey(key string) error {
	if !platform.ValidIdentifier(key) {
		return platform.NewError(platform.CodeValidation, false, "幂等键不合法")
	}
	return nil
}

// acceptStoredTag 只落实合同已经点名的长度和书写方向。
// 第一个连字符前的原文与 ar/he/fa/ur 逐字相同才是 rtl，其余标签是 ltr。
// 不折叠大小写，不删除脚本，不解释私用段，也不调用 NormalizeLanguageTag 冒充规范标签。
func acceptStoredTag(tag string, direction gen.LanguageDirection) (caught error) {
	defer try.Return(&caught)
	normalized := try.Value(NormalizeLanguageTag(context.Background(), OperationContext{}, NormalizeLanguageTagInput{Tag: tag}))
	try.RejectIf(string(direction) != normalized.Direction, platform.CodeValidation, false, "语言方向与规范语言主子标签不一致")
	return nil
}

func openLanguage(ctx context.Context, op OperationContext) (_ *sql.Tx, caught error) {
	defer try.Return(&caught)
	try.Check(requireActor(op))
	try.RejectIf(!platform.ValidIdentifier(op.DataEpoch), platform.CodeVersionMismatch, false, "操作数据代次缺失")
	store, runtimeClient := localizationruntime.LanguageGateway()
	try.RejectIf(store == nil || store.DB() == nil || runtimeClient == nil, platform.CodeDependencyUnavailable, true, "语言配置存储或运行权威尚未装配")
	view, err := runtimeClient.ReadRuntimeState(ctx)
	try.IO(err, platform.CodeDependencyUnavailable, true, "当前运行权威不可读")
	try.RejectIf(view.DataEpoch == "", platform.CodeDependencyUnavailable, true, "当前数据代次未知")
	try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "数据代次与当前站点不一致")
	try.RejectIf(view.Maintenance || view.Phase != platform.PhaseRunning, platform.CodeLocked, false, "当前维护阶段不接受语言配置")
	tx, err := store.DB().BeginTx(ctx, nil)
	try.IO(err, platform.CodeInternal, true, "开始语言配置事务失败")
	var epoch string
	if err := tx.QueryRowContext(ctx, `SELECT data_epoch FROM runtime_meta WHERE singleton = 1`).Scan(&epoch); err != nil {
		_ = tx.Rollback()
		return nil, platform.NormalizeIOError(err, platform.CodeInternal, false, "本域代次水位不可读")
	}
	if epoch != string(op.DataEpoch) {
		_ = tx.Rollback()
		return nil, platform.NewError(platform.CodeVersionMismatch, false, "本域代次水位与操作不一致")
	}
	return tx, nil
}

func rejectHeldBarrier(ctx context.Context, tx *sql.Tx) (caught error) {
	defer try.Return(&caught)
	var state string
	try.IO(tx.QueryRowContext(ctx, `SELECT state FROM local_barrier WHERE singleton = 1`).Scan(&state), platform.CodeInternal, false, "本地维护屏障不可读")
	try.RejectIf(state != "released", platform.CodeLocked, false, "本地维护屏障尚未释放")
	return nil
}

func digestInput(value any) (platform.Hash, error) {
	raw, err := platform.CanonicalJSON(value)
	if err != nil {
		return "", err
	}
	return platform.HashBytes(raw), nil
}

func readReceipt(ctx context.Context, tx *sql.Tx, op OperationContext, functionID, key string, inputHash platform.Hash) (_ json.RawMessage, _ bool, caught error) {
	defer try.Return(&caught)
	var storedHash, createdAt string
	var result []byte
	err := tx.QueryRowContext(ctx, `SELECT input_hash, result_json, created_at FROM operation_receipts
		WHERE site_id = ? AND actor_id = ? AND function_id = ? AND idempotency_key = ?`,
		op.Actor.SiteID, op.Actor.SubjectID, functionID, key).Scan(&storedHash, &result, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	try.IO(err, platform.CodeInternal, false, "语言配置原回执不可读")
	created, err := platform.ParseTimestamp(platform.Timestamp(createdAt))
	now := time.Now().UTC()
	try.RejectIf(err != nil || created.After(now), platform.CodeInternal, false, "语言配置原回执时间损坏")
	if now.Sub(created) > receiptTTL {
		return nil, false, nil
	}
	try.RejectIf(storedHash != string(inputHash), platform.CodeConflict, false, "幂等键已绑定不同语言配置或代次")
	try.RejectIf(!json.Valid(result), platform.CodeInternal, false, "语言配置原回执损坏")
	return result, true, nil
}

func writeReceipt(ctx context.Context, tx *sql.Tx, op OperationContext, functionID, key string, inputHash platform.Hash, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "语言配置原回执编码失败")
	}
	now := string(platform.Now())
	if _, err := tx.ExecContext(ctx, `DELETE FROM operation_receipts
		WHERE site_id = ? AND actor_id = ? AND function_id = ? AND idempotency_key = ?`,
		op.Actor.SiteID, op.Actor.SubjectID, functionID, key); err != nil {
		return mapWriteErr(err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO operation_receipts
		(site_id, actor_id, function_id, idempotency_key, data_epoch, input_hash, result_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		op.Actor.SiteID, op.Actor.SubjectID, functionID, key, string(op.DataEpoch), string(inputHash), raw, now)
	return mapWriteErr(err)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanLanguage(row rowScanner) (_ gen.Language, _ string, caught error) {
	defer try.Return(&caught)
	var item gen.Language
	var epoch, direction string
	var enabled, isDefault, automatic, reflection int
	var profile sql.NullString
	err := row.Scan(&item.Tag, &item.Version, &enabled, &isDefault, &profile, &automatic, &direction,
		&reflection, &item.BatchOutputTokens, &item.TranslationMemoryMinimumCharacters, &epoch)
	try.Check(err)
	try.RejectIf((enabled != 0 && enabled != 1) || (isDefault != 0 && isDefault != 1) || (automatic != 0 && automatic != 1) || (reflection != 0 && reflection != 1), platform.CodeInternal, false, "语言配置记录损坏")
	try.RejectIf(direction != string(gen.Ltr) && direction != string(gen.Rtl), platform.CodeInternal, false, "语言方向记录损坏")
	item.Enabled = enabled == 1
	item.IsDefault = isDefault == 1
	item.AutomaticTranslation = automatic == 1
	item.ReflectionEnabled = reflection == 1
	item.Direction = gen.LanguageDirection(direction)
	if profile.Valid {
		id := profile.String
		item.ProfileId = &id
	}
	return item, epoch, nil
}

func loadLanguage(ctx context.Context, tx *sql.Tx, tag string) (gen.Language, string, bool, error) {
	item, epoch, err := scanLanguage(tx.QueryRowContext(ctx, `SELECT language_tag, version, enabled, default_language,
		translation_profile, automatic_translation, direction, reflection_enabled, batch_output_tokens,
		translation_memory_minimum_characters, data_epoch
		FROM languages WHERE language_tag = ?`, tag))
	if errors.Is(err, sql.ErrNoRows) {
		return gen.Language{}, "", false, nil
	}
	if err != nil {
		return gen.Language{}, "", false, platform.NormalizeIOError(err, platform.CodeInternal, false, "语言配置不可读")
	}
	return item, epoch, true, nil
}

func profileValue(id *gen.Identifier) any {
	if id == nil {
		return nil
	}
	return string(*id)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func enqueueLanguageChanged(tx *sql.Tx, tag string, version int, enabled bool, epoch platform.Identifier) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!platform.ValidIdentifier(tag), platform.CodeValidation, false, "语言标签不能作为事件主体")
	payload, err := json.Marshal(struct {
		Tag       string `json:"tag"`
		Version   int    `json:"version"`
		Enabled   bool   `json:"enabled"`
		DataEpoch string `json:"dataEpoch"`
	}{tag, version, enabled, string(epoch)})
	try.RejectIf(err != nil, platform.CodeInternal, false, "语言变更事件编码失败")
	return outbox.EnqueueEvent(tx, platform.EventEnvelope{
		EventID:      platform.NewIdentifier(),
		EventType:    languageChangedEvent,
		EventVersion: 1,
		Producer:     "localization",
		SubjectID:    tag,
		Revision:     platform.Revision(version),
		OccurredAt:   platform.Now(),
		DataEpoch:    epoch,
		Payload:      payload,
	})
}

func mapWriteErr(err error) (caught error) {
	defer try.Return(&caught)
	if err == nil {
		return nil
	}
	var public *platform.Error
	if errors.As(err, &public) {
		return public
	}
	try.RejectIf(errors.Is(err, context.Canceled), platform.CodeCancelled, false, "语言配置操作已取消")
	try.RejectIf(errors.Is(err, context.DeadlineExceeded), platform.CodeDeadlineExceeded, false, "语言配置操作已到截止")
	try.RejectIf(strings.Contains(err.Error(), "constraint"), platform.CodeConflict, false, "语言配置与已有默认语言或主键冲突")
	return platform.NewError(platform.CodeInternal, false, "语言配置写入失败")
}

func finishTx(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "提交语言配置失败")
	}
	return nil
}

// ReadData 固定本域已核代次与屏障下的一致快照，不向调用方泄露其他域资源。
func ReadData(ctx context.Context, op OperationContext, read func(*sql.Tx) error) error {
	tx, err := openLanguage(ctx, op)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = rejectHeldBarrier(ctx, tx); err != nil {
		return err
	}
	return read(tx)
}

// WriteData 在本域代次和已释放屏障下执行无独立回执的内部事务。
func WriteData(ctx context.Context, op OperationContext, write func(*sql.Tx) error) (caught error) {
	defer try.Return(&caught)
	tx, err := openLanguage(ctx, op)
	try.Check(err)
	defer tx.Rollback()
	err = rejectHeldBarrier(ctx, tx)
	try.Check(err)
	err = write(tx)
	try.Check(err)
	return finishTx(tx)
}

// Mutate 复用既有语言写入的七天回执和事务；业务CAS、审计事件由用例写在同一事务。
func Mutate[I, R any](ctx context.Context, op OperationContext, functionID, key string, input I, result *R, write func(*sql.Tx) error) (caught error) {
	defer try.Return(&caught)
	tx, err := openLanguage(ctx, op)
	try.Check(err)
	defer tx.Rollback()
	digest, err := digestInput(struct {
		Epoch string `json:"epoch"`
		Input I      `json:"input"`
	}{op.DataEpoch, input})
	try.Check(err)
	raw, found, err := readReceipt(ctx, tx, op, functionID, key, digest)
	try.Check(err)
	if found {
		try.RejectIf(json.Unmarshal(raw, result) != nil, platform.CodeIntegrityError, false, "本地化原回执损坏")
		return nil
	}
	err = rejectHeldBarrier(ctx, tx)
	try.Check(err)
	err = write(tx)
	try.Check(err)
	err = writeReceipt(ctx, tx, op, functionID, key, digest, result)
	try.Check(err)
	return finishTx(tx)
}

// RequireAdministrator 的功能权限由平台HTTP入口核验一次，内部只落实人工主体约束。
func RequireAdministrator(op OperationContext) error {
	if op.Actor.Kind != "admin" {
		return platform.NewError(platform.CodeForbidden, false, "此本地化操作仅接受管理员")
	}
	return nil
}

// EmitReference 登记不含正文的本域引用事件。
func EmitReference(tx *sql.Tx, op OperationContext, event, subject string, revision int, payload any) error {
	raw, err := platform.CanonicalJSON(payload)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "本地化事件编码失败")
	}
	return outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: event, EventVersion: 1, Producer: "localization", SubjectID: subject, Revision: int64(revision), OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: raw})
}
func StorageError(err error) error {
	if err == nil {
		return nil
	}
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "本地化私有存储失败")
}
