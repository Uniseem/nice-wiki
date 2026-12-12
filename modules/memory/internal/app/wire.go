// Package app 装配 memory 域的目录布局、服务身份信任锚、运行权威
// 客户端与 HTTP 容器；不承载记忆条目、映射或助手业务规则。
package app

import (
	"context"
	"path/filepath"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
	"nice-wiki/modules/memory/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "memory"

var requiredDependencies = [...]string{
	"identity",
	"model-gateway",
	"localization",
	"jobs",
	"site-config",
}

// BuildApplication 校验 memory 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与本域服务身份不符")
	try.RejectIf(!filepath.IsAbs(config.DataRoot), platform.CodeValidation, false, "数据根必须为绝对路径")
	for _, dependency := range requiredDependencies {
		try.RejectIf(config.Dependencies[dependency] == "", platform.CodeDependencyUnavailable, true, "本域必需依赖尚未配置")
	}
	try.Check(lifecycle.EnsureDataLayout(config.DataRoot))
	anchors, key, err := lifecycle.LoadServiceReferences(config)
	try.Check(err)
	runtimeAuthority, view, err := lifecycle.OpenRuntime(ctx, config, key)
	try.Check(err)

	id := platform.NewIdentifier()
	deadline := time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano)
	startup := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, DataEpoch: view.DataEpoch, Deadline: deadline, Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: "system", ExpiresAt: deadline}}
	_, err = memoryruntime.LoadRuntime(ctx, startup, memoryruntime.LoadRuntimeInput{ServiceID: ModuleSlug, DataDirectory: config.DataRoot})
	try.Check(err)
	fail := func(cause error) (*transport.Application, error) {
		if store := memoryruntime.CurrentStore(); store != nil {
			_ = store.Close()
		}
		return nil, cause
	}
	err = memoryruntime.ConfigureWrites(lifecycle.NewAdmission(ModuleSlug, runtimeAuthority.ReadRuntimeState, view.DataEpoch).Runtime)
	if err != nil {
		return fail(err)
	}
	jobs := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	if err = memoryruntime.ConfigurePublisher(outbox.NewEventPublisher(jobs)); err != nil {
		return fail(err)
	}
	validators, err := apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"CreateInvocationResult", "CancelInvocationResult", "StreamEvent", "GetInvocationResult",
		"LookupInvocationResult", "ReadTaskAssignmentsResult", "ReadProfilesResult", "JobsCreateJobResult",
		"JobsRequestCancelResult", "AssistantModelOutput",
	)
	if err != nil {
		return fail(err)
	}
	if err = memoryruntime.ConfigureValidators(validators); err != nil {
		return fail(err)
	}
	rawGateway := serviceclient.NewModelGatewayClient(config.Dependencies["model-gateway"], ModuleSlug, key)
	gateway, gatewayErr := modelclient.NewGatewayClient(rawGateway, validators)
	if gatewayErr != nil {
		return fail(gatewayErr)
	}
	if err = memoryruntime.ConfigureGateway(gateway); err != nil {
		return fail(err)
	}
	if err = memoryruntime.ConfigureAssistantClients(jobs, rawGateway); err != nil {
		return fail(err)
	}
	identity := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	application, err := transport.NewApplication(config, anchors, runtimeAuthority, view.DataEpoch, apivalidate.NewIdentityAuthorizer(identity))
	if err != nil {
		return fail(err)
	}
	return application, nil
}
