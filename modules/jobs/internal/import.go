package internal

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
)

// StageSnapshot把已认证data-protection归档流交给同一SnapshotManager暂存。
func StageSnapshot(ctx context.Context, op OperationContext, input SnapshotStageRequest) (SnapshotStageResult, error) {
	return SnapshotStageResult{}, platform.NewError(platform.CodeDependencyUnavailable, false, "备份与恢复功能已移除")
}

// DiscardSnapshot只允许删除本次恢复范围内的staged或before目录。
func DiscardSnapshot(ctx context.Context, op OperationContext, input SnapshotDiscardRequest) (SnapshotDiscardResult, error) {
	if op.CallerService != "data-protection" {
		return SnapshotDiscardResult{}, platform.NewError(platform.CodeForbidden, false, "仅data-protection可以丢弃jobs恢复目录")
	}
	store := currentStore()
	if store == nil {
		return SnapshotDiscardResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "任务存储尚未装配")
	}
	manager, err := store.currentSnapshotManager()
	if err != nil {
		return SnapshotDiscardResult{}, err
	}
	scope, ok := input.Scope.(string)
	if !ok || (scope != "staged" && scope != "before") {
		return SnapshotDiscardResult{}, platform.NewError(platform.CodeValidation, false, "恢复目录范围不合法")
	}
	result, err := manager.Discard(ctx, lifecycle.SnapshotDiscardInput{RestoreID: input.RestoreId, Scope: scope})
	if err != nil {
		return SnapshotDiscardResult{}, err
	}
	return SnapshotDiscardResult{RestoreId: result.RestoreID, Scope: result.Scope, Removed: result.Removed}, nil
}
