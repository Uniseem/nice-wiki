package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/audit"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/try"
)

type trustedAuditFact struct {
	Record     AuditRecord
	Historical bool
}

// AppendAudit只在固定producer边界接收已提交事实，不拿服务主体冒充原用户。
func AppendAudit(ctx context.Context, op OperationContext, in AppendAuditInput) (_ AppendAuditResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	producer, ok := audit.Producer(in.Action)
	try.RejectIf(!ok || producer != op.CallerService, platform.CodeForbidden, false, "审计动作不属于该生产者")
	present := 0
	if in.ActorKind != nil {
		present++
	}
	if in.OccurredAt != nil {
		present++
	}
	if in.SourceOperationID != nil {
		present++
	}
	try.RejectIf(present != 0 && present != 3, platform.CodeValidation, false, "历史审计来源字段必须完整同现")
	historical := present == 3
	actorKind := op.Actor.Kind
	occurredAt := time.Now().UTC().Format(analyticsTimeLayout)
	sourceOperationID := op.RootOperationID
	if historical {
		try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService, platform.CodeForbidden, false, "历史审计必须由原固定生产者纯服务提交")
		actorKind = *in.ActorKind
		occurredAt = *in.OccurredAt
		sourceOperationID = *in.SourceOperationID
	} else if in.ActorID != op.Actor.SubjectID {
		return AppendAuditResult{}, platform.NewError(platform.CodeForbidden, false, "实时审计主体与可信委托不同")
	}
	payload := AuditRecordedPayload{AuditID: in.AuditID, ActorID: in.ActorID, ActorKind: actorKind, OccurredAt: occurredAt, SourceOperationID: sourceOperationID, SiteID: rt.SiteID, Action: in.Action, ResourceID: in.ResourceID, ResultCode: in.ResultCode, Metadata: in.Metadata, DataEpoch: op.DataEpoch}
	record := try.Value(normalizeAuditFact(ctx, op, producer, payload, historical))
	result, _, err := appendTrustedAudit(ctx, op, trustedAuditFact{Record: record, Historical: historical}, nil)
	return result, err
}

// appendTrustedAudit的origin只来自已经核验的HTTP producer或事件envelope，不重写op.CallerService。
func appendTrustedAudit(ctx context.Context, op OperationContext, fact trustedAuditFact, envelope *platform.EventEnvelope) (_ AppendAuditResult, _ bool, caught error) {
	defer try.Return(&caught)
	record := fact.Record
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	newInbox := false
	if envelope != nil {
		claimed := try.Value(inbox.ClaimInbox(tx, *envelope))
		if !claimed {
			err = tx.Commit()
			try.Map(err, storageError)
			return AppendAuditResult{}, false, nil
		}
		newInbox = true
	}
	// 实时旧协议的接收时间/root由首次接收固定，重试不把新传输时间当不同原事实。
	digestRecord := record
	if !fact.Historical {
		digestRecord.OccurredAt = ""
		digestRecord.SourceOperationID = ""
	}
	digestJSON, _ := platform.CanonicalJSON(struct {
		Record     AuditRecord
		Historical bool
	}{digestRecord, fact.Historical})
	digest := platform.HashBytes(digestJSON)
	var oldDigest, oldHash string
	var seq int64
	err = tx.QueryRowContext(work, `SELECT seq,input_hash,hash FROM audit_records WHERE audit_id=?`, record.AuditID).Scan(&seq, &oldDigest, &oldHash)
	if err == nil {
		try.RejectIf(oldDigest != digest, platform.CodeConflict, false, "审计ID已用于不同原事实")
		if newInbox {
			_, err = advanceWatermark(work, tx, "audit-inbox")
			try.Check(err)
		}
		err = tx.Commit()
		try.Map(err, storageError)
		return AppendAuditResult{Seq: seq, Hash: oldHash}, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AppendAuditResult{}, false, storageError(err)
	}
	result, err := insertAuditRecord(work, op, tx, record, fact.Historical, envelope, digest)
	try.Check(err)
	_, err = advanceWatermark(work, tx, "audits")
	try.Check(err)
	err = tx.Commit()
	try.Map(err, storageError)
	return result, true, nil
}

// insertAuditRecord只写已认证事实，与调用方保留期锚/业务动作同事务。
func insertAuditRecord(work context.Context, op OperationContext, tx *sql.Tx, record AuditRecord, historical bool, envelope *platform.EventEnvelope, digest string) (_ AppendAuditResult, caught error) {
	defer try.Return(&caught)
	var err error
	var seq int64
	record.PreviousHash = strings.Repeat("0", 64)
	err = tx.QueryRowContext(work, `SELECT hash FROM audit_records ORDER BY seq DESC LIMIT 1`).Scan(&record.PreviousHash)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(work, `SELECT hash FROM audit_anchors ORDER BY last_seq DESC LIMIT 1`).Scan(&record.PreviousHash)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	}
	try.Map(err, storageError)
	hashed, err := ComputeAuditHash(work, op, ComputeAuditHashInput{PreviousHash: record.PreviousHash, AuditJSON: record})
	try.Check(err)
	record.Hash = hashed.Hash
	mode := "live"
	if historical {
		mode = "historical"
	}
	var eventID any
	if envelope != nil {
		eventID = envelope.EventID
	}
	err = tx.QueryRowContext(work, `INSERT INTO audit_records(audit_id,event_id,actor_id,actor_kind,action,resource_ref,result_code,occurred_at,hash,previous_hash,metadata,data_epoch,producer,source_operation_id,hash_schema_version,origin_mode,input_hash,origin_epoch,origin_site_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,2,?,?,?,?) RETURNING seq`, record.AuditID, eventID, record.ActorID, record.ActorKind, record.Action, record.ResourceID, record.ResultCode, record.OccurredAt, record.Hash, record.PreviousHash, record.Metadata, op.DataEpoch, record.Producer, record.SourceOperationID, mode, digest, record.OriginEpoch, record.SiteID).Scan(&seq)
	try.Map(err, storageError)
	return AppendAuditResult{Seq: seq, Hash: record.Hash}, nil
}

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

// ValidateAudit 核对固定生产者、可信主体与五分钟内的发生时间。
func ValidateAudit(ctx context.Context, op OperationContext, in ValidateAuditInput) (_ ValidateAuditResult, caught error) {
	defer try.Return(&caught)
	origin := op.CallerService
	if in.VerifiedOrigin != "" {
		origin = in.VerifiedOrigin
	}
	producer, ok := audit.Producer(in.Action)
	try.RejectIf(!ok || producer != origin || (!in.Historical && in.ActorID != op.Actor.SubjectID), platform.CodeForbidden, false, "审计生产者或主体不匹配")
	try.RejectIf(!platform.ValidIdentifier(in.AuditID) || !platform.ValidIdentifier(in.ResourceID), platform.CodeValidation, false, "审计引用不合法")
	if in.ResultCode != "SUCCESS" && in.ResultCode != "OK" {
		if _, ok := platform.ProblemHTTPStatus[in.ResultCode]; !ok {
			return ValidateAuditResult{}, platform.NewError(platform.CodeValidation, false, "审计结果未登记")
		}
	}
	at, err := time.Parse(time.RFC3339Nano, in.OccurredAt)
	try.RejectIf(err != nil || (!in.Historical && time.Since(at) > 5*time.Minute) || time.Until(at) > 5*time.Minute, platform.CodeValidation, false, "审计发生时间超过允许窗口")
	return ValidateAuditResult{Valid: true}, nil
}

type EventDelivery = platform.EventDelivery
type EventHandled = platform.EventHandled

// AuditRecordedPayload对应本域types，生产者原事务outbox经jobs送来；不接原文或用户proof。
type AuditRecordedPayload struct {
	AuditID           string `json:"auditId"`
	ActorID           string `json:"actorId"`
	ActorKind         string `json:"actorKind"`
	OccurredAt        string `json:"occurredAt"`
	SourceOperationID string `json:"sourceOperationId"`
	SiteID            string `json:"siteId"`
	Action            string `json:"action"`
	ResourceID        string `json:"resourceId"`
	ResultCode        string `json:"resultCode"`
	Metadata          string `json:"metadata"`
	DataEpoch         string `json:"dataEpoch"`
}

func normalizeAuditFact(ctx context.Context, op OperationContext, origin string, payload AuditRecordedPayload, historical bool) (_ AuditRecord, caught error) {
	defer try.Return(&caught)
	if _, err := ValidateAudit(ctx, op, ValidateAuditInput{VerifiedOrigin: origin, Historical: historical, AuditID: payload.AuditID, ActorID: payload.ActorID, Action: payload.Action, ResourceID: payload.ResourceID, ResultCode: payload.ResultCode, OccurredAt: payload.OccurredAt}); err != nil {
		return AuditRecord{}, err
	}
	try.RejectIf(payload.ActorKind != "admin" && payload.ActorKind != "visitor" && payload.ActorKind != "service" || !platform.ValidIdentifier(payload.SourceOperationID), platform.CodeValidation, false, "原审计主体类别或操作引用不合法")
	safe := try.Value(RedactAuditMetadata(ctx, op, RedactAuditMetadataInput{Action: payload.Action, Metadata: payload.Metadata}))
	at, _ := time.Parse(time.RFC3339Nano, payload.OccurredAt)
	code := payload.ResultCode
	if code == "SUCCESS" {
		code = "OK"
	}
	return AuditRecord{SchemaVersion: 2, SiteID: payload.SiteID, Producer: origin, ActorKind: payload.ActorKind, SourceOperationID: payload.SourceOperationID, OriginEpoch: payload.DataEpoch, AuditID: payload.AuditID, ActorID: payload.ActorID, Action: payload.Action, ResourceID: payload.ResourceID, ResultCode: code, OccurredAt: at.UTC().Format(analyticsTimeLayout), Metadata: safe.SafeMetadata}, nil
}

// ConsumeAuditEvent的schema由公共订阅边界一次校验；这里只核本入口独有的来源/站点/版本绑定。
func ConsumeAuditEvent(ctx context.Context, op OperationContext, input EventDelivery) (_ EventHandled, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	event := input.Envelope
	try.RejectIf(event.EventType != event.Producer+".audit-recorded" || event.EventVersion != 1 || event.Revision != 1, platform.CodeForbidden, false, "审计事件来源或版本不合法")
	var payload AuditRecordedPayload
	try.RejectIf(json.Unmarshal(event.Payload, &payload) != nil, platform.CodeIntegrityError, false, "审计事实载荷不可读")
	try.RejectIf(event.DataEpoch != rt.Epoch || payload.DataEpoch != rt.Epoch || payload.SiteID != rt.SiteID || event.SubjectID != payload.AuditID, platform.CodeVersionMismatch, false, "审计事实站点/代次或引用不匹配")
	record := try.Value(normalizeAuditFact(ctx, op, event.Producer, payload, true))
	_, applied, err := appendTrustedAudit(ctx, op, trustedAuditFact{Record: record, Historical: true}, &event)
	return EventHandled{Applied: applied}, err
}
