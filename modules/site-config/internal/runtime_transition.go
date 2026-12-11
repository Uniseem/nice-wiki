package siteconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/modules/site-config/internal/gen"
)

// RegisterActivation 以 (restoreId,module) 唯一键登记域回执，并用 revision
// CAS 串行化并发域回执。
func RegisterActivation(ctx context.Context, op platform.OperationContext, input gen.RegisterActivationInput) (gen.RegisterActivationResult, error) {
	if err := checkOperationDeadline(ctx, op); err != nil {
		return gen.RegisterActivationResult{}, err
	}
	if op.CallerService == "" || op.CallerService != string(input.Receipt.Module) {
		return gen.RegisterActivationResult{}, platform.NewError(platform.CodeForbidden, false, "服务身份与激活回执module不一致")
	}
	store := activeRuntimeStore()
	if store == nil {
		return gen.RegisterActivationResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "运行控制库不可用")
	}
	input.Receipt.RecordedAt = input.Receipt.RecordedAt.UTC()
	inputHash, err := hashInput(input)
	if err != nil {
		return gen.RegisterActivationResult{}, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return gen.RegisterActivationResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "打开激活回执事务失败")
	}
	defer tx.Rollback()
	current, err := store.readStateFrom(ctx, tx)
	if err != nil {
		return gen.RegisterActivationResult{}, err
	}
	if stored, found, err := store.readOperation(ctx, tx, op.OperationID, "activation", inputHash); err != nil {
		return gen.RegisterActivationResult{}, err
	} else if found {
		return gen.RegisterActivationResult{State: stored}, nil
	}
	if string(current.DataEpoch) != string(op.DataEpoch) {
		return gen.RegisterActivationResult{}, platform.NewError(platform.CodeVersionMismatch, false, "运行状态dataEpoch已变化")
	}
	if input.ExpectedRevision != current.Revision {
		return gen.RegisterActivationResult{}, platform.NewError(platform.CodeVersionMismatch, false, "运行状态revision已变化")
	}
	if err := validateActivationInput(current, input); err != nil {
		return gen.RegisterActivationResult{}, err
	}
	anchors, err := store.activationVerifierAnchors()
	if err != nil {
		return gen.RegisterActivationResult{}, err
	}
	if err := verifyActivationReceipt(anchors, op.CallerService, input); err != nil {
		return gen.RegisterActivationResult{}, err
	}
	next := current
	next.Revision++
	next.UpdatedAt = time.Now().UTC()
	next.ActivationReceipts = append([]gen.ActivationReceipt(nil), current.ActivationReceipts...)
	next.ActivationReceipts = appendOrReplaceReceipt(next.ActivationReceipts, input.Receipt)
	if err := upsertActivationReceipt(ctx, tx, input.RestoreId, input.Receipt); err != nil {
		return gen.RegisterActivationResult{}, err
	}
	if err := updateRuntimeState(ctx, tx, current, next); err != nil {
		return gen.RegisterActivationResult{}, err
	}
	if err := store.writeOperation(ctx, tx, op.OperationID, "activation", inputHash, next); err != nil {
		return gen.RegisterActivationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return gen.RegisterActivationResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "提交激活回执事务失败")
	}
	return gen.RegisterActivationResult{State: next}, nil
}

func verifyActivationReceipt(anchors platform.TrustAnchors, issuer string, input gen.RegisterActivationInput) error {
	receipt := input.Receipt
	claims := serviceauth.ActivationReceiptClaims{
		Version:         1,
		RestoreID:       platform.Identifier(input.RestoreId),
		Module:          string(receipt.Module),
		StageID:         platform.Identifier(receipt.StageId),
		TargetDataEpoch: platform.Identifier(receipt.TargetDataEpoch),
		State:           string(receipt.State),
		ManifestHash:    platform.Hash(receipt.ManifestHash),
		RecordedAt:      platform.Timestamp(receipt.RecordedAt.UTC().Format(time.RFC3339Nano)),
	}
	if err := serviceauth.VerifyActivationReceipt(anchors, issuer, claims, receipt.Signature); err != nil {
		var failure *platform.Error
		if errors.As(err, &failure) && failure.Code == platform.CodeUnauthenticated {
			return platform.NewError(platform.CodeIntegrityError, false, "激活回执验签失败")
		}
		return err
	}
	return nil
}

func updateRuntimeState(ctx context.Context, tx *sql.Tx, current, next gen.RuntimeState) error {
	requiredJSON, err := json.Marshal(next.RequiredModules)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "编码requiredModules失败")
	}
	result, err := tx.ExecContext(ctx, `
        UPDATE runtime_state
           SET data_epoch = ?, target_data_epoch = ?, phase = ?, maintenance = ?,
               restore_id = ?, barrier_id = ?, revision = ?, required_modules = ?, updated_at = ?
         WHERE singleton = 1 AND revision = ?`,
		string(next.DataEpoch), next.TargetDataEpoch, string(next.Phase), boolInt(next.Maintenance),
		next.RestoreId, next.BarrierId, int64(next.Revision), string(requiredJSON),
		next.UpdatedAt.UTC().Format(time.RFC3339Nano), int64(current.Revision))
	if err != nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "写入运行状态失败")
	}
	rows, err := result.RowsAffected()
	if err != nil || rows != 1 {
		return platform.NewError(platform.CodeVersionMismatch, false, "运行状态revision已变化")
	}
	return nil
}

func boolInt(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func validateActivationInput(current gen.RuntimeState, input gen.RegisterActivationInput) error {
	if current.Phase != gen.RestoreSwitching && current.Phase != gen.RestoreRollingBack {
		return platform.NewError(platform.CodeLocked, false, "当前阶段不接受激活回执")
	}
	if input.RestoreId == "" || current.RestoreId == nil || input.RestoreId != *current.RestoreId {
		return platform.NewError(platform.CodeVersionMismatch, false, "restoreId与当前恢复不一致")
	}
	receipt := input.Receipt
	if !isRequiredModule(string(receipt.Module)) || !platform.ValidIdentifier(platform.Identifier(receipt.StageId)) || current.TargetDataEpoch == nil || receipt.TargetDataEpoch != *current.TargetDataEpoch || !platform.ValidHash(platform.Hash(receipt.ManifestHash)) || receipt.Signature == "" {
		return platform.NewError(platform.CodeIntegrityError, false, "激活回执字段不合法")
	}
	if current.Phase == gen.RestoreSwitching && receipt.State != gen.Switched {
		return platform.NewError(platform.CodeLocked, false, "切换阶段只接受switched回执")
	}
	if current.Phase == gen.RestoreRollingBack && receipt.State != gen.RolledBack {
		return platform.NewError(platform.CodeLocked, false, "换回阶段只接受rolled-back回执")
	}
	if receipt.RecordedAt.IsZero() {
		return platform.NewError(platform.CodeIntegrityError, false, "激活回执时间缺失")
	}
	for _, existing := range current.ActivationReceipts {
		if existing.Module != receipt.Module {
			continue
		}
		if existing.StageId == receipt.StageId && existing.TargetDataEpoch == receipt.TargetDataEpoch && existing.State == receipt.State && existing.ManifestHash == receipt.ManifestHash && existing.RecordedAt.Equal(receipt.RecordedAt) && existing.Signature == receipt.Signature {
			return nil
		}
		if existing.State == receipt.State {
			return platform.NewError(platform.CodeStaleResult, false, "同一域已有不同激活回执")
		}
	}
	return nil
}

func allReceiptsInState(state gen.RuntimeState, expected gen.ActivationReceiptState) bool {
	seen := make(map[string]bool, len(state.ActivationReceipts))
	for _, receipt := range state.ActivationReceipts {
		if receipt.State == expected {
			seen[string(receipt.Module)] = true
		}
	}
	for _, module := range state.RequiredModules {
		if !seen[module] {
			return false
		}
	}
	return true
}

// switchedReceiptsRolledBack 判断已换入的域是否全部换回：回执按域覆盖，
// 换回后的域回执变为 rolled-back，仍为 switched 的域即尚未换回。从未换入
// 的域在平台换目录协议中不会产生回执（ApplyRestoreSwap 返回 none），不能
// 要求其提交 rolled-back，否则换回永远无法完成。
func switchedReceiptsRolledBack(state gen.RuntimeState) bool {
	for _, receipt := range state.ActivationReceipts {
		if receipt.State != gen.RolledBack {
			return false
		}
	}
	return true
}

func appendOrReplaceReceipt(receipts []gen.ActivationReceipt, receipt gen.ActivationReceipt) []gen.ActivationReceipt {
	for i := range receipts {
		if receipts[i].Module == receipt.Module {
			receipts[i] = receipt
			return receipts
		}
	}
	return append(receipts, receipt)
}

func upsertActivationReceipt(ctx context.Context, tx *sql.Tx, restoreID gen.Identifier, receipt gen.ActivationReceipt) error {
	_, err := tx.ExecContext(ctx, `
        INSERT INTO activation_receipts
            (restore_id, module, stage_id, target_data_epoch, state,
             manifest_hash, recorded_at, signature)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT (restore_id, module) DO UPDATE SET
            stage_id = excluded.stage_id,
            target_data_epoch = excluded.target_data_epoch,
            state = excluded.state,
            manifest_hash = excluded.manifest_hash,
            recorded_at = excluded.recorded_at,
            signature = excluded.signature`,
		string(restoreID), string(receipt.Module), string(receipt.StageId),
		string(receipt.TargetDataEpoch), string(receipt.State), string(receipt.ManifestHash),
		receipt.RecordedAt.UTC().Format(time.RFC3339Nano), receipt.Signature)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "保存激活回执失败")
	}
	return nil
}

func hashInput(input any) (string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", platform.NewError(platform.CodeValidation, false, "运行操作参数不可编码")
	}
	return string(platform.HashBytes(raw)), nil
}
