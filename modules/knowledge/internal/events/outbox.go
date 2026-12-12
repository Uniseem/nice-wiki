package events

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

type PublishOutboxInput struct {
	Limit    int    `json:"limit"`
	WorkerID string `json:"workerId"`
}
type PublishOutboxResult struct {
	Published int64 `json:"published"`
	Pending   int64 `json:"pending"`
}

// PublishOutbox 复用平台单批relay，pending只代表本批未确认数，不假报全域积压。
func PublishOutbox(ctx context.Context, op OperationContext, input PublishOutboxInput) (_ PublishOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "knowledge" || op.Actor.Kind != "service", platform.CodeForbidden, false, "仅本域后台可转发索引事件")
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Jobs == nil || runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, false, "索引事件转发依赖未装配")
	config := platform.RelayConfig{BatchLimit: input.Limit, PollMillis: 1000, Runtime: func(work context.Context) (_ platform.RuntimeView, caught error) {
		defer try.Return(&caught)
		view := try.Value(runtime.WriteWindow(work))
		try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "索引事件打开代次已改变")
		return view, nil
	}}
	result := try.Value(outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(runtime.DB), outbox.NewEventPublisher(runtime.Jobs), config))
	return PublishOutboxResult{Published: result.Relayed, Pending: result.Pending}, nil
}
