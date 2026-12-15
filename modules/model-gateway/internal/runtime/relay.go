package runtime

import (
	"context"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

// RelayOutbox 复用平台 outbox 将模型网关本地事件转发到 jobs。
func RelayOutbox(ctx context.Context, op platform.OperationContext, limit int) (_ platform.RelayBatchResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "model-gateway" || op.Actor.Kind != "service", platform.CodeForbidden, false, "仅本域后台可转发模型网关事件")
	store := CurrentStore()
	try.RejectIf(store == nil || store.DB() == nil, platform.CodeDependencyUnavailable, true, "模型网关存储未装配")
	options := try.Value(ExecutionDependencies())
	try.RejectIf(options.Jobs == nil || options.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "模型网关事件转发依赖未装配")
	if limit <= 0 {
		limit = 100
	}
	return outbox.RunRelayBatch(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op), outbox.NewStore(store.DB()), outbox.NewEventPublisher(options.Jobs), platform.RelayConfig{
		BatchLimit: limit,
		PollMillis: 1000,
		Runtime:    options.WriteWindow,
	})
}
