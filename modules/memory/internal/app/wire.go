// Package app 装配 memory 域的目录布局、服务身份信任锚、运行权威
// 客户端与 HTTP 容器；不承载记忆条目、映射或助手业务规则。
package app

import (
	"context"
	"path/filepath"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
	"nice-wiki/modules/memory/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "memory"

var requiredDependencies = [...]string{
	"identity",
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
	anchors, key := try.Pair(lifecycle.LoadServiceReferences(config))
	runtimeAuthority, view := try.Pair(lifecycle.OpenRuntime(ctx, config, key))

	store := try.Value(memoryruntime.LoadRuntime(ctx, config.DataRoot, view.DataEpoch))
	fail := func(cause error) (*transport.Application, error) {
		_ = store.Close()
		return nil, cause
	}
	window := lifecycle.NewAdmission(ModuleSlug, runtimeAuthority.ReadRuntimeState, view.DataEpoch).Runtime
	jobs := serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key)
	if err := memoryruntime.Configure(window, jobs); err != nil {
		return fail(err)
	}
	identity := serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)
	application, err := transport.NewApplication(config, anchors, runtimeAuthority, view.DataEpoch, apivalidate.NewIdentityAuthorizer(identity), store)
	if err != nil {
		return fail(err)
	}
	return application, nil
}
