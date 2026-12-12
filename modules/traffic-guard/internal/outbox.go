package trafficguard

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

type PublishGuardEventsInput struct {
	BatchSize int
	NowMs     int64
}
type PublishGuardEventsResult struct{ PublishedCount int64 }

// PublishGuardEvents 只装配本域参数；领取、重试、确认、代次隔离由公共relay拥有。
func PublishGuardEvents(ctx context.Context, op OperationContext, in PublishGuardEventsInput) (_ PublishGuardEventsResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.Store == nil || runtime.Jobs == nil || runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "风控事件转发依赖未装配")
	try.RejectIf(op.CallerService != "traffic-guard", platform.CodeForbidden, false, "仅本域后台可转发风控事件")
	store := runtime.Store
	store.mu.RLock()
	defer store.mu.RUnlock()
	try.RejectIf(store.db == nil || !store.JournalRecovered, platform.CodeDependencyUnavailable, true, "风控事件库尚未恢复")
	try.RejectIf(store.openedDataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "风控事件打开代次已变化")
	config := platform.RelayConfig{BatchLimit: in.BatchSize, PollMillis: 1000, Runtime: func(work context.Context) (_ platform.RuntimeView, caught error) {
		defer try.Return(&caught)
		view := try.Value(runtime.WriteWindow(work))
		try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "风控事件运行代次已变化")
		return view, nil
	}}
	result := try.Value(outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(store.db), outbox.NewEventPublisher(runtime.Jobs), config))
	return PublishGuardEventsResult{PublishedCount: result.Relayed}, nil
}
