package internal

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

func CheckEntranceGate(ctx context.Context, op OperationContext, input CheckEntranceGateInput) (_ CheckEntranceGateResult, caught error) {
	defer try.Return(&caught)
	current := try.Value(ReadRuntimeState(ctx, op, ReadRuntimeStateInput{}))
	try.RejectIf(input.RuntimeRevision != 0 && input.RuntimeRevision != current.Revision, platform.CodeVersionMismatch, false, "运行状态版本已变化")
	try.RejectIf(current.Maintenance && !maintenanceControlRoute(input.Route), platform.CodeLocked, true, "站点正在维护")
	return CheckEntranceGateResult{Allowed: true, RetryAfterSeconds: 5}, nil
}

func maintenanceControlRoute(route ResolvedRoute) bool {
	path := route.Definition.PathTemplate
	if path == "/healthz" || path == "/readyz" {
		return true
	}
	for _, prefix := range []string{"/v1/registration", "/v1/sessions"} {
		if len(path) >= len(prefix) && path[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}
