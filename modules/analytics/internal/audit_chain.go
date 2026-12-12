package analytics

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// ComputeAuditHash 的输入不包含链自身hash，避免自引用。
func ComputeAuditHash(ctx context.Context, op OperationContext, in ComputeAuditHashInput) (_ ComputeAuditHashResult, caught error) {
	defer try.Return(&caught)
	record := in.AuditJSON
	try.RejectIf(record.SchemaVersion < 0 || record.SchemaVersion > 2, platform.CodeUnsupportedSchema, false, "审计链版本不支持")
	fields := map[string]any{"auditId": record.AuditID, "actorId": record.ActorID, "action": record.Action, "resourceId": record.ResourceID, "resultCode": record.ResultCode, "occurredAt": record.OccurredAt, "metadata": record.Metadata}
	if record.SchemaVersion >= 2 {
		fields["schemaVersion"] = 2
		fields["siteId"] = record.SiteID
		fields["producer"] = record.Producer
		fields["actorKind"] = record.ActorKind
		fields["sourceOperationId"] = record.SourceOperationID
		fields["originEpoch"] = record.OriginEpoch
	}
	raw := try.Value(platform.CanonicalJSON(fields))
	return ComputeAuditHashResult{Hash: platform.HashBytes(append([]byte(in.PreviousHash), raw...))}, nil
}
