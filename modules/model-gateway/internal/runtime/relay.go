package runtime

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

// RelayOutbox复用平台私有存储及jobs发布机制，载荷只能来自本域业务事务outbox。
func RelayOutbox(ctx context.Context, op OperationContext, limit int) (_ platform.RelayBatchResult, caught error) {
	defer try.Return(&caught)
	store := CurrentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, false, "模型事件私有存储未装配")
	options := try.Value(ExecutionDependencies())
	try.RejectIf(options.Jobs == nil, platform.CodeDependencyUnavailable, false, "jobs事件发布未装配")
	service := op
	service.CallerService = "model-gateway"
	service.Actor = platform.AuthContext{Kind: "service", SubjectID: "model-gateway", SiteID: op.Actor.SiteID, Grants: []string{}, ExpiresAt: op.Deadline}
	return outbox.RunRelayBatch(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), outbox.NewStore(store.db), outbox.NewEventPublisher(options.Jobs), platform.RelayConfig{BatchLimit: limit, PollMillis: 1000, Runtime: options.WriteWindow})
}
