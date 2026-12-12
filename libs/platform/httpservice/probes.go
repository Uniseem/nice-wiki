package httpservice

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
)

// HealthStatus 对应公共探针合同。不同服务的 status 可以是状态码或状态名。
type HealthStatus struct {
	Capabilities []string `json:"capabilities"`
	Module       string   `json:"module"`
	Status       any      `json:"status"`
	Version      string   `json:"version"`
}

type ServiceReadiness struct {
	ActiveDataEpoch       *string           `json:"activeDataEpoch"`
	Health                HealthStatus      `json:"health"`
	Initialized           bool              `json:"initialized"`
	JournalRecovered      bool              `json:"journalRecovered"`
	Maintenance           bool              `json:"maintenance"`
	PublicRequestsAllowed bool              `json:"publicRequestsAllowed"`
	RuntimeRevision       platform.Revision `json:"runtimeRevision"`
	SafePoint             bool              `json:"safePoint"`
}

func Healthy(module string, status any, capabilities ...string) HealthStatus {
	if capabilities == nil {
		capabilities = []string{}
	}
	return HealthStatus{Module: module, Version: "1", Status: status, Capabilities: capabilities}
}

// Readiness 用于已完成日志恢复的服务。额外的放行条件、运行版本和安全点由各域填写。
func (h HealthStatus) Readiness(view platform.RuntimeView, epoch *string, initialized bool) ServiceReadiness {
	return ServiceReadiness{
		Health: h, ActiveDataEpoch: epoch, Initialized: initialized,
		Maintenance: view.Maintenance, PublicRequestsAllowed: !view.Maintenance && view.Phase == platform.PhaseRunning,
		JournalRecovered: true, SafePoint: true,
	}
}

func ActiveEpoch(epoch string) *string {
	if epoch == "" {
		return nil
	}
	return &epoch
}

func ReadRuntime(ctx context.Context, runtime platform.SiteConfigClient, epoch string) (platform.RuntimeView, error) {
	view, err := lifecycle.ReadRuntime(ctx, runtime)
	if err != nil {
		return platform.RuntimeView{}, err
	}
	if epoch != "" && view.DataEpoch != epoch {
		return platform.RuntimeView{}, platform.NewError(platform.CodeDependencyUnavailable, true, "数据代次已变化，等待重启换入")
	}
	return view, nil
}
