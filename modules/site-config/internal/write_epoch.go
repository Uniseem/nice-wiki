package siteconfig

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/modules/site-config/internal/gen"
)

// CheckWriteEpochInput 是业务写入前运行状态与数据代次检查的输入。
type CheckWriteEpochInput struct {
	DataEpoch gen.Identifier `json:"dataEpoch"`
}

// CheckWriteEpochResult 是运行状态与数据代次检查结果。
type CheckWriteEpochResult struct {
	Allowed bool `json:"allowed"`
}

// CheckWriteEpoch 在提交业务写入前核对权威运行状态和当前数据代次。
func CheckWriteEpoch(ctx context.Context, op platform.OperationContext, input CheckWriteEpochInput) (CheckWriteEpochResult, error) {
	if err := checkOperationDeadline(ctx, op); err != nil {
		return CheckWriteEpochResult{}, err
	}
	store := activeRuntimeStore()
	if store == nil {
		return CheckWriteEpochResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "运行控制库不可用")
	}
	state, err := store.readState(ctx)
	if err != nil {
		return CheckWriteEpochResult{}, err
	}
	if state.Phase != gen.Running || state.Maintenance {
		return CheckWriteEpochResult{}, platform.NewError(platform.CodeLocked, false, "运行状态处于维护阶段")
	}
	if input.DataEpoch == "" || input.DataEpoch != state.DataEpoch || op.DataEpoch != input.DataEpoch {
		return CheckWriteEpochResult{}, platform.NewError(platform.CodeVersionMismatch, false, "写入dataEpoch已变化")
	}
	active := currentActiveStore()
	if active == nil {
		return CheckWriteEpochResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "active业务库不可用")
	}
	return CheckWriteEpochResult{Allowed: true}, nil
}
