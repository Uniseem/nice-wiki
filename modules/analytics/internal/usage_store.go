package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// ValidateUsageEvent核V2账项金额与状态语义；生产字段和枚举由生成schema校验。
func ValidateUsageEvent(change UsageLedgerChange) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(change.AmountKnown != (change.Amount != nil), platform.CodeIntegrityError, false, "费用账项金额已知标志与字段不一致")
	try.RejectIf(change.AmountKnown && (change.Amount.Currency != "USD" || change.Amount.Micros < 0 || change.Amount.Micros > 9007199254740991), platform.CodeIntegrityError, false, "费用账项真实金额不合法")
	try.RejectIf(change.LedgerStatus == "price_unknown" && change.AmountKnown, platform.CodeIntegrityError, false, "未知价格账项不能带已知金额")
	try.RejectIf(change.State != "superseded" && change.State != "voided" && change.State != "deleted" && change.State != change.LedgerStatus, platform.CodeIntegrityError, false, "费用账项状态与账本状态矛盾")
	return nil
}

// ProjectUsage只接读取边界已核验的完整V2事实，不从事件引用推测金额或修订。
// 事件入口应使用ProjectUsageTx，与平台inbox认领在同一安全写事务提交。
func ProjectUsage(ctx context.Context, op OperationContext, in UsageProjectionInput) (_ ProjectUsageResult, caught error) {
	defer try.Return(&caught)
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	result, err := ProjectUsageTx(work, op, tx, in)
	try.Check(err)
	err = tx.Commit()
	try.Map(err, storageError)
	return result, nil
}

// ProjectUsageTx不新建或提交事务。调用方必须先通过beginWrite取得本域安全写事务，
// 在其中ClaimInboxBeforeWrite，再调用本函数；任何错误均不得提交业务写入。
// usage水位是实际持久事实的最大changeRevision，不是本域自增修订、事件修订或
// 远端尚未收齐的watermark；本函数不建立usage-v2-complete标记。
func ProjectUsageTx(ctx context.Context, op OperationContext, tx *sql.Tx, in UsageProjectionInput) (_ ProjectUsageResult, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	try.RejectIf(in.DataEpoch != rt.Epoch, platform.CodeVersionMismatch, false, "费用投影当前代次不匹配")
	var site, epoch string
	var schema int
	err = tx.QueryRowContext(ctx, `SELECT schema_version,site_id,data_epoch FROM analytics_meta WHERE singleton=1`).Scan(&schema, &site, &epoch)
	try.Map(err, storageError)
	try.RejectIf(site != rt.SiteID || epoch != rt.Epoch, platform.CodeVersionMismatch, false, "费用投影持久站点或代次已变化")
	try.RejectIf(schema != 7, platform.CodeUnsupportedSchema, false, "完整费用投影要求schemaVersion7")
	result := ProjectUsageResult{}
	var newest int64
	var recorded bool
	for _, change := range in.Changes {
		err = ValidateUsageEvent(change)
		try.Check(err)
		try.RejectIf(change.SiteID != site || change.SourceDataEpoch == "", platform.CodeVersionMismatch, false, "账项原站点或来源代次缺失/不匹配")
		raw, e := platform.CanonicalJSON(change)
		try.RejectIf(e != nil, platform.CodeIntegrityError, false, "完整账项事实不能规范编码")
		fact := usageStoredFact{Kind: "ledger", EntityID: change.LedgerEntryID, EntityRevision: change.LedgerRevision, ChangeRevision: change.ChangeRevision, SiteID: change.SiteID, SourceDataEpoch: change.SourceDataEpoch, Hash: platform.HashBytes(raw), JSON: string(raw)}
		fresh, e := recordUsageFact(ctx, tx, epoch, fact)
		try.Check(e)
		if fresh {
			applied := try.Value(projectUsageLedger(ctx, tx, epoch, change, fact))
			recorded = true
			result.Applied = result.Applied || applied
		}
		if change.ChangeRevision > newest {
			newest = change.ChangeRevision
		}
	}
	for _, observation := range in.Observations {
		try.RejectIf(observation.Origin.SiteID != site || observation.Origin.SourceDataEpoch == "", platform.CodeVersionMismatch, false, "未入账观察原站点或来源代次缺失/不匹配")
		// 最大额与held额仅作为原预留事实保留；未知时不编码Money零值。
		if reservation := observation.Reservation; reservation != nil {
			try.RejectIf(reservation.AmountKnown != (reservation.MaximumCost != nil) || reservation.AmountKnown != (reservation.HeldCost != nil), platform.CodeIntegrityError, false, "预留已知金额标记与原金额不一致")
		}
		raw, e := platform.CanonicalJSON(observation)
		try.RejectIf(e != nil, platform.CodeIntegrityError, false, "完整未入账观察不能规范编码")
		fact := usageStoredFact{Kind: observation.Kind, EntityID: observation.EntityID, EntityRevision: observation.EntityRevision, ChangeRevision: observation.ChangeRevision, SiteID: observation.Origin.SiteID, SourceDataEpoch: observation.Origin.SourceDataEpoch, Hash: platform.HashBytes(raw), JSON: string(raw)}
		fresh, e := recordUsageFact(ctx, tx, epoch, fact)
		try.Check(e)
		if fresh {
			applied := try.Value(projectUsageObservation(ctx, tx, epoch, observation, fact))
			recorded = true
			result.Applied = result.Applied || applied
		}
		if observation.ChangeRevision > newest {
			newest = observation.ChangeRevision
		}
	}
	if recorded {
		var revision int64
		err = tx.QueryRowContext(ctx, `UPDATE analytics_meta SET revision=revision+1 WHERE singleton=1 AND revision<9223372036854775807 RETURNING revision`).Scan(&revision)
		try.Map(err, storageError)
	}
	if newest > 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO aggregation_watermarks(source,revision,updated_at) VALUES('usage',?,?) ON CONFLICT(source) DO UPDATE SET revision=excluded.revision,updated_at=excluded.updated_at WHERE excluded.revision>aggregation_watermarks.revision`, newest, time.Now().UTC().Format(analyticsTimeLayout))
		try.Map(err, storageError)
	}
	return result, nil
}

type usageStoredFact struct {
	Kind, EntityID, SiteID, SourceDataEpoch, Hash, JSON string
	EntityRevision, ChangeRevision                      int64
}

// recordUsageFact保留每个完整历史修订，因此迟到旧修订也不能绕过同修订hash冲突。
func recordUsageFact(ctx context.Context, tx *sql.Tx, epoch string, fact usageStoredFact) (_ bool, caught error) {
	defer try.Return(&caught)
	var kind, entity, hash string
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT fact_kind,entity_id,entity_revision,payload_hash FROM usage_facts_v2 WHERE data_epoch=? AND change_revision=?`, epoch, fact.ChangeRevision).Scan(&kind, &entity, &revision, &hash)
	if err == nil {
		try.RejectIf(kind != fact.Kind || entity != fact.EntityID || revision != fact.EntityRevision || hash != fact.Hash, platform.CodeConflict, false, "同费用时间线修订对应不同原事实")
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, storageError(err)
	}
	err = tx.QueryRowContext(ctx, `SELECT change_revision,payload_hash FROM usage_facts_v2 WHERE data_epoch=? AND fact_kind=? AND entity_id=? AND entity_revision=?`, epoch, fact.Kind, fact.EntityID, fact.EntityRevision).Scan(&revision, &hash)
	try.RejectIf(err == nil, platform.CodeConflict, false, "同费用实体修订对应不同时间线或完整事实")
	if !errors.Is(err, sql.ErrNoRows) {
		return false, storageError(err)
	}
	// 单调关系同时绑定实体修订和全局来源修订；乱序到达只留历史，不使当前行倒退。
	var inconsistent bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM usage_facts_v2 WHERE data_epoch=? AND fact_kind=? AND entity_id=? AND ((entity_revision<? AND change_revision>=?) OR (entity_revision>? AND change_revision<=?)))`, epoch, fact.Kind, fact.EntityID, fact.EntityRevision, fact.ChangeRevision, fact.EntityRevision, fact.ChangeRevision).Scan(&inconsistent)
	try.Map(err, storageError)
	try.RejectIf(inconsistent, platform.CodeConflict, false, "费用实体修订与来源时间线顺序矛盾")
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_facts_v2(data_epoch,change_revision,fact_kind,entity_id,entity_revision,site_id,source_data_epoch,payload_hash,fact_json) VALUES(?,?,?,?,?,?,?,?,?)`, epoch, fact.ChangeRevision, fact.Kind, fact.EntityID, fact.EntityRevision, fact.SiteID, fact.SourceDataEpoch, fact.Hash, fact.JSON)
	return err == nil, storageError(err)
}

func projectUsageLedger(ctx context.Context, tx *sql.Tx, epoch string, change UsageLedgerChange, fact usageStoredFact) (bool, error) {
	var amount, currency any
	if change.Amount != nil {
		amount, currency = change.Amount.Micros, change.Amount.Currency
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO usage_projection_v2(data_epoch,ledger_entry_id,ledger_revision,change_revision,invocation_id,attempt_id,owner_service,site_id,source_data_epoch,operation_id,root_operation_id,cost_class,provider_id,provider_version,model_id,model_version,model_snapshot_hash,amount_known,amount_micros,currency,state,ledger_status,occurred_at,observed_at,capture_kind,payload_hash,fact_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(data_epoch,ledger_entry_id) DO UPDATE SET
 ledger_revision=excluded.ledger_revision,change_revision=excluded.change_revision,
 invocation_id=excluded.invocation_id,attempt_id=excluded.attempt_id,
 owner_service=excluded.owner_service,site_id=excluded.site_id,source_data_epoch=excluded.source_data_epoch,
 operation_id=excluded.operation_id,root_operation_id=excluded.root_operation_id,cost_class=excluded.cost_class,
 provider_id=excluded.provider_id,provider_version=excluded.provider_version,model_id=excluded.model_id,
 model_version=excluded.model_version,model_snapshot_hash=excluded.model_snapshot_hash,
 amount_known=excluded.amount_known,amount_micros=excluded.amount_micros,currency=excluded.currency,
 state=excluded.state,ledger_status=excluded.ledger_status,occurred_at=excluded.occurred_at,
 observed_at=excluded.observed_at,capture_kind=excluded.capture_kind,payload_hash=excluded.payload_hash,fact_json=excluded.fact_json
WHERE excluded.ledger_revision>usage_projection_v2.ledger_revision`, epoch, change.LedgerEntryID, change.LedgerRevision, change.ChangeRevision, change.InvocationID, change.AttemptID, change.OwnerService, change.SiteID, change.SourceDataEpoch, change.OperationID, change.RootOperationID, change.CostClass, change.ProviderID, change.ProviderVersion, change.ModelID, change.ModelVersion, change.ModelSnapshotHash, change.AmountKnown, amount, currency, change.State, change.LedgerStatus, change.OccurredAt, change.ObservedAt, change.CaptureKind, fact.Hash, fact.JSON)
	if err != nil {
		return false, storageError(err)
	}
	count, err := result.RowsAffected()
	return count != 0, storageError(err)
}

func projectUsageObservation(ctx context.Context, tx *sql.Tx, epoch string, observation UsageObservation, fact usageStoredFact) (bool, error) {
	origin := observation.Origin
	result, err := tx.ExecContext(ctx, `INSERT INTO usage_observations_v2(data_epoch,kind,entity_id,entity_revision,change_revision,invocation_id,owner_service,site_id,source_data_epoch,operation_id,root_operation_id,cost_class,deleted,observed_at,payload_hash,fact_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(data_epoch,kind,entity_id) DO UPDATE SET
 entity_revision=excluded.entity_revision,change_revision=excluded.change_revision,
 invocation_id=excluded.invocation_id,owner_service=excluded.owner_service,site_id=excluded.site_id,
 source_data_epoch=excluded.source_data_epoch,operation_id=excluded.operation_id,
 root_operation_id=excluded.root_operation_id,cost_class=excluded.cost_class,
 deleted=excluded.deleted,observed_at=excluded.observed_at,payload_hash=excluded.payload_hash,fact_json=excluded.fact_json
WHERE excluded.entity_revision>usage_observations_v2.entity_revision`, epoch, observation.Kind, observation.EntityID, observation.EntityRevision, observation.ChangeRevision, origin.InvocationID, origin.OwnerService, origin.SiteID, origin.SourceDataEpoch, origin.OperationID, origin.RootOperationID, origin.CostClass, observation.Deleted, observation.ObservedAt, fact.Hash, fact.JSON)
	if err != nil {
		return false, storageError(err)
	}
	count, err := result.RowsAffected()
	return count != 0, storageError(err)
}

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

// usageEventReference只提取定位权威费用事实所需的原引用，不读取事件金额。
type usageEventReference struct {
	InvocationID    string `json:"invocationId"`
	AttemptID       string `json:"attemptId"`
	RootOperationID string `json:"rootOperationId"`
	CostClass       string `json:"costClass"`
	EntryID         string `json:"entryId"`
	ProofKind       string `json:"proofKind"`
	DataEpoch       string `json:"dataEpoch"`
	SourceDataEpoch string `json:"sourceDataEpoch"`
}

// parseUsageEventReference接在平台schema校验之后，仅核本入口的生产者、版本及原引用绑定。
func parseUsageEventReference(event platform.EventEnvelope, epoch string) (_ usageEventReference, caught error) {
	defer try.Return(&caught)
	try.RejectIf(event.Producer != "model-gateway" || event.EventVersion != 1 || (event.EventType != "invocation.settled" && event.EventType != "invocation.reconciled"), platform.CodeForbidden, false, "费用事件生产者、类型或版本不匹配")
	try.RejectIf(event.DataEpoch != epoch, platform.CodeVersionMismatch, false, "费用事件代次不匹配")
	var ref usageEventReference
	try.RejectIf(json.Unmarshal(event.Payload, &ref) != nil, platform.CodeIntegrityError, false, "费用事件引用不可读")
	try.RejectIf(ref.DataEpoch != event.DataEpoch || ref.InvocationID != event.SubjectID, platform.CodeIntegrityError, false, "费用事件载荷与信封引用不一致")
	try.RejectIf(event.EventType == "invocation.settled" && ref.EntryID == "" || event.EventType == "invocation.reconciled" && (ref.ProofKind != "charged" && ref.ProofKind != "not_charged" || (ref.ProofKind == "charged") != (ref.EntryID != "")), platform.CodeIntegrityError, false, "费用事件缺对应证明种类的原账项引用")
	if ref.SourceDataEpoch == "" {
		ref.SourceDataEpoch = ref.DataEpoch
	}
	return ref, nil
}

// validateUsageEventReference只绑定原引用，事件金额和event.Revision均不成为账项事实。
// 高于事件的权威事实仍然有效，例如迟到settled对应的账项已被supersede或void。
func validateUsageEventReference(ref usageEventReference, siteID string, changes []UsageLedgerChange, observations []UsageObservation) (caught error) {
	defer try.Return(&caught)
	entryFound := false
	for _, change := range changes {
		if ref.EntryID == "" || change.LedgerEntryID != ref.EntryID {
			continue
		}
		try.RejectIf(change.InvocationID != ref.InvocationID || change.AttemptID != ref.AttemptID || change.RootOperationID != ref.RootOperationID || change.CostClass != ref.CostClass || change.SiteID != siteID || change.SourceDataEpoch != ref.SourceDataEpoch, platform.CodeIntegrityError, false, "权威账项与费用事件原引用不一致")
		entryFound = true
	}
	if ref.EntryID != "" {
		try.RejectIf(!entryFound, platform.CodeDependencyUnavailable, true, "完整权威费用页尚无事件所引账项，不确认事件")
		return nil
	}
	// not_charged不生成账项，只能由权威页中的原attempt事实确认原引用存在。
	attemptFound := false
	for _, observation := range observations {
		if observation.Kind != "attempt" || observation.Attempt == nil || observation.Attempt.AttemptID != ref.AttemptID {
			continue
		}
		origin := observation.Origin
		try.RejectIf(origin.InvocationID != ref.InvocationID || origin.RootOperationID != ref.RootOperationID || origin.CostClass != ref.CostClass || origin.SiteID != siteID || origin.SourceDataEpoch != ref.SourceDataEpoch, platform.CodeIntegrityError, false, "权威尝试与费用事件原引用不一致")
		attemptFound = true
	}
	if attemptFound {
		return nil
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "完整权威费用页尚无事件所引尝试，不确认事件")
}

// QueryUsageStatistics只汇总本域已有已知账项投影，水位与未对账状态明确返回。
func QueryUsageStatistics(ctx context.Context, op OperationContext, in QueryUsageStatisticsInput) (_ QueryUsageStatisticsResult, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	var complete int
	err = rt.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM aggregation_watermarks WHERE source='usage-v2-complete'`).Scan(&complete)
	try.Map(err, storageError)
	try.RejectIf(complete != 1, platform.CodeDependencyUnavailable, true, "完整费用上界及未入账负债尚未投影，不把已入账部分或0当全站费用")
	interval, err := ValidateDateRange(ctx, op, ValidateDateRangeInput{From: in.From, To: in.To, MaxDays: 366})
	try.Check(err)
	begin, _ := time.Parse(time.RFC3339Nano, interval.FromUTC)
	end, _ := time.Parse(time.RFC3339Nano, interval.ToUTC)
	tx, err := rt.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Map(err, storageError)
	defer tx.Rollback()
	result := QueryUsageStatisticsResult{Entries: []UsageEntry{}}
	err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT revision FROM aggregation_watermarks WHERE source='usage'),0),coalesce((SELECT updated_at FROM aggregation_watermarks WHERE source='usage-reconciled'),'')`).Scan(&result.Watermark, &result.LastReconciledAt)
	try.Map(err, storageError)
	rows, err := tx.QueryContext(ctx, `SELECT ledger_entry_id,ledger_revision,operation_id,cost_class,amount_micros,currency,state,occurred_at FROM usage_projection_v2 WHERE occurred_at>=? AND occurred_at<? AND (?='' OR cost_class=?) AND data_epoch=? ORDER BY occurred_at,ledger_entry_id LIMIT 10001`, begin.Format(analyticsTimeLayout), end.Format(analyticsTimeLayout), in.CostClass, in.CostClass, rt.Epoch)
	try.Map(err, storageError)
	defer rows.Close()
	for rows.Next() {
		var entry UsageEntry
		err = rows.Scan(&entry.LedgerEntryID, &entry.LedgerRevision, &entry.OperationID, &entry.CostClass, &entry.Amount.Micros, &entry.Amount.Currency, &entry.State, &entry.OccurredAt)
		try.Map(err, storageError)
		try.RejectIf(entry.Amount.Currency != "USD" || entry.Amount.Micros < 0 || entry.State == "price_unknown" || entry.State == "charge_unknown", platform.CodeDependencyUnavailable, true, "现有投影含未知费用，不能用0或已知部分充总额")
		try.RejectIf(result.AmountMicros > 9007199254740991-entry.Amount.Micros, platform.CodeBudgetExceeded, false, "费用投影超过精确整数预算")
		result.AmountMicros += entry.Amount.Micros
		result.Entries = append(result.Entries, entry)
	}
	err = rows.Err()
	try.Map(err, storageError)
	try.RejectIf(len(result.Entries) > 10000, platform.CodeBudgetExceeded, false, "费用投影超过响应预算")
	return result, nil
}

// UsageLedgerChange对应model-gateway V2安全统计页；金额未知时Amount必须为空。
// 此模型只接已核验权威页，不使用invocation事件修订推导账项修订。
type UsageLedgerChange struct {
	LedgerEntryID     string `json:"ledgerEntryId"`
	InvocationID      string `json:"invocationId"`
	AttemptID         string `json:"attemptId"`
	OperationID       string `json:"operationId"`
	RootOperationID   string `json:"rootOperationId"`
	OwnerService      string `json:"ownerService"`
	SiteID            string `json:"siteId"`
	SourceDataEpoch   string `json:"sourceDataEpoch"`
	ProviderID        string `json:"providerId"`
	ModelID           string `json:"modelId"`
	ChangeRevision    int64  `json:"changeRevision"`
	LedgerRevision    int64  `json:"ledgerRevision"`
	ProviderVersion   int64  `json:"providerVersion"`
	ModelVersion      int64  `json:"modelVersion"`
	ModelSnapshotHash string `json:"modelSnapshotHash"`
	CostClass         string `json:"costClass"`
	AmountKnown       bool   `json:"amountKnown"`
	Amount            *Money `json:"amount,omitempty"`
	State             string `json:"state"`
	LedgerStatus      string `json:"ledgerStatus"`
	OccurredAt        string `json:"occurredAt"`
	ObservedAt        string `json:"observedAt"`
	CaptureKind       string `json:"captureKind"`
}

type UsageObservationOrigin struct {
	InvocationID    string `json:"invocationId"`
	OperationID     string `json:"operationId"`
	RootOperationID string `json:"rootOperationId"`
	OwnerService    string `json:"ownerService"`
	SiteID          string `json:"siteId"`
	SourceDataEpoch string `json:"sourceDataEpoch"`
	CostClass       string `json:"costClass"`
}

type UsageInvocationFact struct {
	State            string `json:"state"`
	CreatedAt        string `json:"createdAt"`
	Terminal         bool   `json:"terminal"`
	ActiveExecution  bool   `json:"activeExecution"`
	AttemptCount     int64  `json:"attemptCount"`
	AllAttemptsFinal bool   `json:"allAttemptsFinal"`
}

type UsageAttemptFact struct {
	AttemptID         string `json:"attemptId"`
	State             string `json:"state"`
	ProviderID        string `json:"providerId"`
	ProviderVersion   int64  `json:"providerVersion"`
	ModelID           string `json:"modelId"`
	ModelVersion      int64  `json:"modelVersion"`
	ModelSnapshotHash string `json:"modelSnapshotHash"`
	PriceSnapshotID   string `json:"priceSnapshotId"`
	Dispatched        bool   `json:"dispatched"`
}

type UsageReservationFact struct {
	ReservationID     string `json:"reservationId"`
	AttemptID         string `json:"attemptId"`
	State             string `json:"state"`
	Version           int64  `json:"version"`
	AmountKnown       bool   `json:"amountKnown"`
	MaximumCost       *Money `json:"maximumCost,omitempty"`
	HeldCost          *Money `json:"heldCost,omitempty"`
	UnknownUsageCount int64  `json:"unknownUsageCount"`
}

// UsageObservation保留无账项的原调用、独立尝试与预留事实；不能折成零金额账项。
type UsageObservation struct {
	ChangeRevision int64                  `json:"changeRevision"`
	EntityRevision int64                  `json:"entityRevision"`
	Kind           string                 `json:"kind"`
	EntityID       string                 `json:"entityId"`
	Origin         UsageObservationOrigin `json:"origin"`
	Deleted        bool                   `json:"deleted"`
	ObservedAt     string                 `json:"observedAt"`
	Invocation     *UsageInvocationFact   `json:"invocation,omitempty"`
	Attempt        *UsageAttemptFact      `json:"attempt,omitempty"`
	Reservation    *UsageReservationFact  `json:"reservation,omitempty"`
}

// UsageProjectionInput是参考级ProjectUsage的完整事实输入。
// DataEpoch是本次已核验页/操作的当前代次；SourceDataEpoch保留原财务事实代次，
// 已认证恢复后的历史事实可属于旧来源代次，不能改写为当前代次。
// 权威页的schema、pageHash、固定范围由读取边界核验；此输入不宣称范围已收齐。
type UsageProjectionInput struct {
	DataEpoch    string              `json:"dataEpoch"`
	Changes      []UsageLedgerChange `json:"changes"`
	Observations []UsageObservation  `json:"observations"`
}

// UsageStatisticsPageReader由本域生成的ModelGatewayClient直接满足；只使用版本化HTTP端口。
type UsageStatisticsPageReader interface {
	ReadUsageStatisticsPage(context.Context, ...url.Values) (json.RawMessage, error)
}

// UsageGateway只由启动装配；ValidatePage由生成的生产方V2 schema构建。
type UsageGateway struct {
	Reader       UsageStatisticsPageReader
	ValidatePage func(json.RawMessage) error
	SiteID       string
	DataEpoch    string
}

// UsageGatewayFetchInput总是从AfterRevision开始收齐固定上界，不接受半途游标作为完整结果。
type UsageGatewayFetchInput struct {
	AfterRevision int64  `json:"afterRevision"`
	Watermark     int64  `json:"watermark"`
	DataEpoch     string `json:"dataEpoch"`
}

// UsageGatewayPage是生产方V2响应的本地无损模型；pageHash只在计算自身摘要时省略。
type UsageGatewayPage struct {
	SchemaVersion       int                 `json:"schemaVersion"`
	Watermark           int64               `json:"watermark"`
	ThroughRevision     int64               `json:"throughRevision"`
	Changes             []UsageLedgerChange `json:"changes"`
	Observations        []UsageObservation  `json:"observations"`
	NextCursor          string              `json:"nextCursor"`
	FeeCoverage         string              `json:"feeCoverage"`
	CompleteFeeCoverage bool                `json:"completeFeeCoverage"`
	PageHash            string              `json:"pageHash,omitempty"`
}

// UsageGatewaySnapshot只在最后一页收齐后返回；Pages保留每页原hash、游标和全部事实供隔离投影。
// CompleteFeeCoverage只表示来源闭包完整，不表示金额均已知或没有in-flight负债。
type UsageGatewaySnapshot struct {
	SchemaVersion       int                `json:"schemaVersion"`
	AfterRevision       int64              `json:"afterRevision"`
	Watermark           int64              `json:"watermark"`
	ThroughRevision     int64              `json:"throughRevision"`
	Pages               []UsageGatewayPage `json:"pages"`
	FeeCoverage         string             `json:"feeCoverage"`
	CompleteFeeCoverage bool               `json:"completeFeeCoverage"`
}
