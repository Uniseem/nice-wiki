package events

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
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

func PublishOutbox(ctx context.Context, op OperationContext, input PublishOutboxInput) (_ PublishOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "model-gateway" || op.Actor.Kind != "service" || op.Actor.SubjectID != "model-gateway", platform.CodeForbidden, false, "模型outbox只能由本域后台转发")
	result := try.Value(gatewayruntime.RelayOutbox(ctx, op, input.Limit))
	return PublishOutboxResult{Published: int(result.Relayed), Pending: int(result.Pending)}, nil
}
