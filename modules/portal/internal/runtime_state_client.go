package internal

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

func ReadRuntimeState(ctx context.Context, op OperationContext, input ReadRuntimeStateInput) (_ ReadRuntimeStateResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := proxyRuntimeFromContext(ctx)
	try.RejectIf(!ok || runtime.Runtime == nil, platform.CodeDependencyUnavailable, true, "运行状态依赖未装配")
	view := try.Value(runtime.Runtime.ReadRuntimeState(ctx))
	try.RejectIf(view.DataEpoch == "" || view.Phase == "", platform.CodeIntegrityError, false, "运行状态不完整")
	return ReadRuntimeStateResult{DataEpoch: view.DataEpoch, Maintenance: view.Maintenance, Revision: 0}, nil
}
