package analytics

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

// PublishAggregateEvents只装配本域批次，通用领取/重试/隔离由平台处理。
func PublishAggregateEvents(ctx context.Context, op OperationContext, in PublishAggregateEventsInput) (_ PublishAggregateEventsResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(rt.Publisher == nil, platform.CodeDependencyUnavailable, true, "事件转发端口未装配")
	limit := int(in.BatchSize)
	if limit < 1 || limit > 100 {
		limit = 100
	}
	result, err := outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(rt.DB), rt.Publisher, platform.RelayConfig{BatchLimit: limit, PollMillis: 1000, Runtime: rt.Window})
	return PublishAggregateEventsResult{Sent: result.Relayed}, err
}
