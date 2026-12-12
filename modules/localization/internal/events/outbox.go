// Package events 装配本域引用事件与平台持久中转。
package events

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

type OperationContext = platform.OperationContext
type PublishOutboxInput struct {
	Limit    int    `json:"limit"`
	WorkerId string `json:"workerId"`
}
type PublishOutboxResult struct {
	Published int64 `json:"published"`
	Pending   int64 `json:"pending"`
}

func PublishOutbox(ctx context.Context, op OperationContext, input PublishOutboxInput) (_ PublishOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "localization" || op.Actor.Kind != "service" || op.Actor.SubjectID != "localization", platform.CodeForbidden, false, "本地化outbox只供受信后台调用")
	result := try.Value(localizationruntime.PublishBatch(ctx, input.Limit))
	return PublishOutboxResult{Published: result.Relayed, Pending: result.Pending}, nil
}
