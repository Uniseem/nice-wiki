// Package app 只装配知识域的私有存储与版本化客户端；公共机制全部由platform拥有。
package app

import (
	"context"
	"encoding/json"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/events"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
	"nice-wiki/modules/knowledge/internal/overview"
	"nice-wiki/modules/knowledge/internal/transport"
	"nice-wiki/modules/knowledge/internal/tree"
)

const ModuleSlug = "knowledge"

// BuildApplication 校验 knowledge 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug, platform.CodeValidation, false, "配置module与知识域不一致")
	anchors, key := try.Pair(lifecycle.LoadServiceIdentity(config))
	for _, name := range []string{"site-config", "content", "jobs", "model-gateway", "identity"} {
		try.RejectIf(config.Dependencies[name] == "", platform.CodeDependencyUnavailable, false, "本域必需权威地址未配置")
	}
	try.Check(lifecycle.EnsurePrivateDataLayout(config.DataRoot))
	authority, view := try.Pair(lifecycle.OpenRuntime(ctx, config, key))
	operation := serviceOperation(ctx, "system", view.DataEpoch)
	siteClient := serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key)
	validateSite := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "SiteConfigReadSiteConfigResult"))
	raw := try.Value(siteClient.ReadSiteConfig(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), operation)))
	try.Check(validateSite(raw))
	var site struct {
		Config struct {
			SiteID       string `json:"siteId"`
			BaseLanguage string `json:"baseLanguage"`
		} `json:"config"`
	}
	try.RejectIf(json.Unmarshal(raw, &site) != nil, platform.CodeIntegrityError, false, "站点配置权威不可读")
	operation.Actor.SiteID = site.Config.SiteID
	db := try.Value(indexer.OpenRepository(ctx, config.DataRoot, site.Config.SiteID, view.DataEpoch))
	retain := false
	defer func() {
		if !retain {
			_ = db.Close()
		}
	}()
	window := lifecycle.CachedRuntime(authority)
	gateway := serviceclient.NewModelGatewayClient(config.Dependencies["model-gateway"], ModuleSlug, key)
	model := try.Value(modelruntime.NewModelRuntime(gateway, db, window))
	indexes := try.Value(indexer.NewRuntime(indexer.Runtime{DB: db, DataRoot: config.DataRoot, Gateway: gateway, Jobs: serviceclient.NewJobsClient(config.Dependencies["jobs"], ModuleSlug, key), Content: serviceclient.NewContentClient(config.Dependencies["content"], ModuleSlug, key), BaseLanguage: site.Config.BaseLanguage, WriteWindow: window, PageIndexRuntime: config.PageIndexRuntime}))
	bind := func(work context.Context) context.Context {
		return modelruntime.WithModelRuntime(indexer.WithRuntime(work, indexes), model)
	}
	tasks := assembleBackgroundTasks(bind, site.Config.SiteID, view.DataEpoch, window)
	application := try.Value(transport.NewApplication(config, anchors, authority, view.DataEpoch, db, bind, apivalidate.NewIdentityAuthorizer(serviceclient.NewIdentityClient(config.Dependencies["identity"], ModuleSlug, key)), tasks))
	retain = true
	return application, nil
}

func serviceOperation(ctx context.Context, siteID, epoch string) platform.OperationContext {
	deadline := time.Now().UTC().Add(30 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	id := platform.NewIdentifier()
	expires := deadline.UTC().Format(time.RFC3339Nano)
	return platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, Deadline: expires, DataEpoch: epoch, CostClass: platform.CostClassBackground, Actor: platform.AuthContext{SubjectID: ModuleSlug, Kind: "service", SiteID: siteID, ExpiresAt: expires, Grants: []string{}}}
}

func assembleBackgroundTasks(bind func(context.Context) context.Context, siteID, epoch string, window platform.WriteWindowConfig) []platform.BackgroundTask {
	loop := func(name string, pollMillis int, run func(context.Context, platform.OperationContext) error) platform.BackgroundTask {
		return platform.BackgroundTask{Name: name, Run: func(ctx context.Context) error {
			return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{PollMillis: pollMillis, Runtime: window, Recover: func(work context.Context) error {
				op := serviceOperation(work, siteID, epoch)
				return run(bind(platform.WithOperationContext(work, op)), op)
			}})
		}}
	}
	// long 给建树、概括这类要跑几分钟的循环用：不套恢复循环的 30 秒窗口，写入时各自取写窗口；服务停止时取消。
	long := func(name string, every time.Duration, run func(context.Context, platform.OperationContext) error) platform.BackgroundTask {
		return platform.BackgroundTask{Name: name, Run: func(ctx context.Context) error {
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
				}
				op := serviceOperation(ctx, siteID, epoch)
				if err := run(bind(platform.WithOperationContext(ctx, op)), op); err != nil && ctx.Err() == nil {
					// 连续故障每分钟只报一次。
					report := op
					report.OperationID = platform.HashBytes([]byte(name + "/" + time.Now().UTC().Truncate(time.Minute).Format(time.RFC3339)))
					maintenance.Report(report, maintenance.FromError(ModuleSlug, name, siteID, err))
				}
			}
		}}
	}
	return []platform.BackgroundTask{
		{Name: "knowledge.events", Run: func(ctx context.Context) error {
			op := serviceOperation(ctx, siteID, epoch)
			_, err := events.ConsumeEvents(bind(platform.WithOperationContext(ctx, op)), op, events.ConsumeEventsInput{ConsumerID: ModuleSlug, MaxInFlight: 1})
			return err
		}},
		loop("knowledge.outbox", 1000, func(ctx context.Context, op platform.OperationContext) error {
			_, err := events.PublishOutbox(ctx, op, events.PublishOutboxInput{Limit: 100, WorkerID: ModuleSlug})
			return err
		}),
		long("knowledge.trees", 2*time.Second, tree.Runner{}.Tick),
		long("knowledge.overview", 5*time.Second, overview.Runner{}.Tick),
	}
}
