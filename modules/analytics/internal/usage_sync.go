package analytics

import (
	"context"
	"nice-wiki/libs/platform/try"
	"time"
)

// SyncUsage 从模型网关读取账项（自本域已投影水位之后）并投影；整段收齐后才标记“费用统计完整”。
// 任一页失败都不投影、不标记，下一轮从同一水位重来。
func SyncUsage(ctx context.Context, op OperationContext, rt *Runtime) (caught error) {
	defer try.Return(&caught)
	if rt.UsageGateway == nil {
		return nil
	}
	ctx = WithUsageGateway(ctx, rt.UsageGateway)
	var after int64
	try.Map(rt.DB.QueryRowContext(ctx, `SELECT coalesce((SELECT revision FROM aggregation_watermarks WHERE source='usage'),0)`).Scan(&after), storageError)
	snapshot, err := FetchUsagePage(ctx, op, UsageGatewayFetchInput{AfterRevision: after, DataEpoch: rt.Epoch})
	try.Check(err)
	input := UsageProjectionInput{DataEpoch: rt.Epoch}
	for _, page := range snapshot.Pages {
		input.Changes = append(input.Changes, page.Changes...)
		input.Observations = append(input.Observations, page.Observations...)
	}
	if len(input.Changes) > 0 || len(input.Observations) > 0 {
		_, err = ProjectUsage(ctx, op, input)
		try.Check(err)
	}
	if !snapshot.CompleteFeeCoverage {
		return nil
	}
	now := time.Now().UTC().Format(analyticsTimeLayout)
	for _, source := range []string{"usage-v2-complete", "usage-reconciled"} {
		_, err = rt.DB.ExecContext(ctx, `INSERT INTO aggregation_watermarks(source,revision,updated_at) VALUES(?,?,?) ON CONFLICT(source) DO UPDATE SET revision=excluded.revision,updated_at=excluded.updated_at`, source, snapshot.ThroughRevision, now)
		try.Map(err, storageError)
	}
	return nil
}
