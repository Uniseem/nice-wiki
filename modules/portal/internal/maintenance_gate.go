package internal

import (
	"context"

	"nice-wiki/libs/platform"
)

func CheckEntranceGate(ctx context.Context, op OperationContext, input CheckEntranceGateInput) (CheckEntranceGateResult, error) {
	current, err := ReadRuntimeState(ctx, op, ReadRuntimeStateInput{})
	if err != nil {
		return CheckEntranceGateResult{}, err
	}
	if input.RuntimeRevision != 0 && input.RuntimeRevision != current.Revision {
		return CheckEntranceGateResult{}, platform.NewError(platform.CodeVersionMismatch, false, "运行状态版本已变化")
	}
	if current.Maintenance && !maintenanceControlRoute(input.Route) {
		return CheckEntranceGateResult{}, platform.NewError(platform.CodeLocked, true, "站点正在维护")
	}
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
