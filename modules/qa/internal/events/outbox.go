package events

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type OperationContext = platform.OperationContext
type PublishOutboxInput struct {
	Limit    int    `json:"limit"`
	WorkerID string `json:"workerId"`
}
type PublishOutboxResult struct {
	Published int `json:"published"`
	Pending   int `json:"pending"`
}

// PublishOutbox 只装配本域已提交事件，转发、租约和有限重试完全交平台。
func PublishOutbox(ctx context.Context, op OperationContext, input PublishOutboxInput) (_ PublishOutboxResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Jobs == nil, platform.CodeDependencyUnavailable, false, "任务事件接收端未装配")
	result := try.Value(outbox.RunRelayBatch(qaruntime.ServiceReadContext(ctx, op), outbox.NewStore(runtime.DB), outbox.NewEventPublisher(runtime.Jobs), platform.RelayConfig{BatchLimit: input.Limit, PollMillis: 1000, Runtime: runtime.WriteWindow}))
	return PublishOutboxResult{Published: int(result.Relayed), Pending: int(result.Pending)}, nil
}
