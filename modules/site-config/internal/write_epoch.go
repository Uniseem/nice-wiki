package siteconfig

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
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
func CheckWriteEpoch(ctx context.Context, op platform.OperationContext, input CheckWriteEpochInput) (_ CheckWriteEpochResult, caught error) {
	defer try.Return(&caught)
	try.Check(checkOperationDeadline(ctx, op))
	store := activeRuntimeStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "运行控制库不可用")
	state := try.Value(store.readState(ctx))
	try.RejectIf(state.Phase != gen.Running || state.Maintenance, platform.CodeLocked, false, "运行状态处于维护阶段")
	try.RejectIf(input.DataEpoch == "" || input.DataEpoch != state.DataEpoch || op.DataEpoch != input.DataEpoch, platform.CodeVersionMismatch, false, "写入dataEpoch已变化")
	active := currentActiveStore()
	try.RejectIf(active == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	return CheckWriteEpochResult{Allowed: true}, nil
}
