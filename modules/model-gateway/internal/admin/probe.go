package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	"nice-wiki/modules/model-gateway/internal/invocation"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

type CreateConnectionProbeInput = gen.CreateConnectionProbeInput
type CreateConnectionProbeResult = gen.CreateConnectionProbeResult

// CreateConnectionProbe只由已即时授权的超管按钮调用，读真实模型后走显式诊断执行策略。
func CreateConnectionProbe(ctx context.Context, op OperationContext, input CreateConnectionProbeInput) (_ CreateConnectionProbeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal" || op.Actor.Kind != "admin" || !slices.Contains(op.Actor.Grants, "superadmin"), platform.CodeForbidden, false, "连接探测须超管明确批准")
	tx := try.Value(beginAdminSnapshot(ctx, op))
	models, err := readCatalogModels(ctx, op, tx, nil, 1000)
	_ = tx.Rollback()
	try.Check(err)
	for _, model := range models {
		if model.ModelId == input.ModelId {
			return invocation.CreateProbeInvocation(ctx, op, input, model)
		}
	}
	return CreateConnectionProbeResult{}, platform.NewError(platform.CodeNotFound, false, "诊断模型不存在")
}

// FeeProbeLimit的缺失等同本次用户明确批准的0不限，不借用QA额度。
func FeeProbeLimit(policy gen.FeeBudgetPolicy) int {
	if policy.DailyProbeLimit == nil {
		return 0
	}
	return policy.DailyProbeLimit.Micros
}

// ReadLatestProbes只读原诊断和实际响应证据；历史版本不冒当前渠道或当前密钥的成功证明。
func ReadLatestProbes(ctx context.Context, op OperationContext, tx *sql.Tx, providers []gen.ProviderSummary) (caught error) {
	defer try.Return(&caught)
	execution := &gatewayruntime.ExecutionTransaction{Tx: tx, Context: ctx}
	for i := range providers {
		provider := &providers[i]
		var id, modelID string
		var created int64
		err := tx.QueryRowContext(ctx, `SELECT invocation_id,model_id,created_ns FROM connection_probes WHERE provider_id=? AND data_epoch=? ORDER BY created_ns DESC,invocation_id DESC LIMIT 1`, provider.ProviderId, op.DataEpoch).Scan(&id, &modelID, &created)
		if err == sql.ErrNoRows {
			continue
		}
		try.Map(err, adminStorageError)
		summary, err := readProbeSummary(execution, op, provider.ProviderId, id, modelID, created)
		try.Check(err)
		provider.LastProbe = &summary
	}
	return nil
}

// ReadConnectionProbe 读取指定测试的执行结果。
func ReadConnectionProbe(ctx context.Context, op OperationContext, providerID string, invocationID string) (_ gen.ConnectionProbeSummary, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal" || op.Actor.Kind != "admin" || !slices.Contains(op.Actor.Grants, "superadmin"), platform.CodeForbidden, false, "连接测试仅供后台超管读取")
	tx, err := gatewayruntime.BeginExecution(ctx, op, false)
	try.Check(err)
	defer tx.Close()
	var modelID string
	var created int64
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT model_id,created_ns FROM connection_probes WHERE invocation_id=? AND provider_id=? AND data_epoch=?`, invocationID, providerID, op.DataEpoch).Scan(&modelID, &created)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeNotFound, false, "连接测试不存在")
	try.Map(err, adminStorageError)
	return readProbeSummary(tx, op, providerID, invocationID, modelID, created)
}

func readProbeSummary(execution *gatewayruntime.ExecutionTransaction, op OperationContext, providerID, id, modelID string, created int64) (_ gen.ConnectionProbeSummary, caught error) {
	defer try.Return(&caught)
	record := try.Value(gatewayruntime.ReadInvocationRecord(execution, op, id))
	var fixed gatewayruntime.FixedRoute
	try.RejectIf(record.Probe == nil || record.Operation.CostClass != platform.CostClassAdminProbe || record.CreatedNS != created || json.Unmarshal(record.Route, &fixed) != nil || len(fixed.Candidates) != 1 || fixed.Fallback || fixed.Assignment != nil, platform.CodeIntegrityError, false, "最近诊断缺唯一原批准路线")
	candidate := fixed.Candidates[0]
	try.RejectIf(candidate.Model.ModelId != modelID || candidate.Provider.ProviderId != providerID || candidate.CredentialVersion < 1, platform.CodeIntegrityError, false, "最近诊断冻结来源矛盾")
	summary := gen.ConnectionProbeSummary{Invocation: record.Invocation, ModelId: modelID, ProviderVersion: candidate.Provider.Version, ModelVersion: candidate.Model.Version, CredentialVersion: candidate.CredentialVersion, CreatedAt: time.Unix(0, created).UTC()}
	try.RejectIf(len(record.Invocation.Attempts) > 1, platform.CodeIntegrityError, false, "单次连接诊断出现多个收费尝试")
	if len(record.Invocation.Attempts) == 1 {
		attempt, err := gatewayruntime.ReadAttemptRecord(execution, record.Invocation.Attempts[0].AttemptId)
		try.Check(err)
		listed := record.Invocation.Attempts[0]
		try.RejectIf(attempt.Attempt.InvocationId != id || attempt.Attempt.Ordinal != listed.Ordinal || attempt.Model.ModelId != modelID ||
			attempt.Model.Version != candidate.Model.Version || attempt.Provider.ProviderId != providerID || attempt.CredentialVersion != candidate.CredentialVersion, platform.CodeIntegrityError, false, "最近诊断原attempt与原调用不同")
		var responded int64
		err = execution.Tx.QueryRowContext(execution.Context, `SELECT recorded_ns FROM attempt_evidence WHERE attempt_id=?`, attempt.Attempt.AttemptId).Scan(&responded)
		if err != nil && err != sql.ErrNoRows {
			return gen.ConnectionProbeSummary{}, adminStorageError(err)
		}
		if err == nil {
			try.RejectIf(attempt.DispatchedNS <= 0 || responded < attempt.DispatchedNS, platform.CodeIntegrityError, false, "最近诊断响应时间与真实派发矛盾")
			latency := int((responded - attempt.DispatchedNS) / int64(time.Millisecond))
			summary.LatencyMs = &latency
			// 失败时把供应方的 HTTP 状态和错误说明带给后台，方便当场看出原因（余额、模型名、隐私设置等）。
			outcome := try.Value(invocation.ReadAttemptEvidence(execution, attempt.Attempt.AttemptId))
			if outcome.HTTPStatus > 0 {
				status := outcome.HTTPStatus
				summary.HttpStatus = &status
			}
			if outcome.Code != "" {
				code := outcome.Code
				summary.FailureCode = &code
			}
			if outcome.ProviderMessage != "" {
				message := outcome.ProviderMessage
				summary.ProviderMessage = &message
			}
		}
	}
	return summary, nil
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
	AttemptCount     int    `json:"attemptCount"`
	AllAttemptsFinal bool   `json:"allAttemptsFinal"`
}
type UsageAttemptFact struct {
	AttemptID         string `json:"attemptId"`
	State             string `json:"state"`
	ProviderID        string `json:"providerId"`
	ProviderVersion   int    `json:"providerVersion"`
	ModelID           string `json:"modelId"`
	ModelVersion      int    `json:"modelVersion"`
	ModelSnapshotHash string `json:"modelSnapshotHash"`
	PriceSnapshotID   string `json:"priceSnapshotId"`
	Dispatched        bool   `json:"dispatched"`
}
type UsageReservationFact struct {
	ReservationID     string     `json:"reservationId"`
	AttemptID         string     `json:"attemptId"`
	State             string     `json:"state"`
	Version           int64      `json:"version"`
	AmountKnown       bool       `json:"amountKnown"`
	MaximumCost       *gen.Money `json:"maximumCost,omitempty"`
	HeldCost          *gen.Money `json:"heldCost,omitempty"`
	UnknownUsageCount int64      `json:"unknownUsageCount"`
}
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
type usageOriginEvidence struct {
	UsageObservationOrigin
	ExecutionHash string `json:"executionHash"`
}
type storedUsageObservation struct {
	Origin usageOriginEvidence `json:"origin"`
	Fact   json.RawMessage     `json:"fact"`
}

// ReadUsageObservation只给真实来源安全事实；无ledger调用、独立attempt与held金额均不补0。
func ReadUsageObservation(ctx context.Context, op OperationContext, tx *sql.Tx, kind, entity string, raw []byte, revision, version int64, deleted bool, observed string) (_ UsageObservation, caught error) {
	defer try.Return(&caught)
	var stored storedUsageObservation
	try.RejectIf(len(raw) > 16384 || json.Unmarshal(raw, &stored) != nil, platform.CodeIntegrityError, false, "统计安全观察JSON损坏或超过16KiB")
	origin := stored.Origin
	try.RejectIf(origin.InvocationID == "" || origin.OperationID == "" || origin.RootOperationID == "" || origin.OwnerService == "" || origin.SiteID == "" || origin.SourceDataEpoch == "" || origin.CostClass == "" || origin.ExecutionHash == "", platform.CodeDependencyUnavailable, false, "原无账项观察缺完整归属/原执行证据，不能当0")
	for _, id := range []string{origin.InvocationID, origin.OperationID, origin.RootOperationID, origin.OwnerService, origin.SiteID, origin.SourceDataEpoch} {
		try.RejectIf(!platform.ValidIdentifier(id), platform.CodeIntegrityError, false, "统计观察原来源身份非法")
	}
	try.RejectIf(!slices.Contains([]string{platform.CostClassQA, platform.CostClassBackground, platform.CostClassAdminProbe}, origin.CostClass), platform.CodeIntegrityError, false, "统计观察费用类别非法")
	normalized, _ := platform.CanonicalJSON(stored)
	original, e := platform.CanonicalJSON(json.RawMessage(raw))
	try.RejectIf(e != nil || platform.HashBytes(normalized) != platform.HashBytes(original), platform.CodeIntegrityError, false, "统计观察包含不能损失的信息")
	record, err := gatewayruntime.ReadStatisticsInvocationRecord(&gatewayruntime.ExecutionTransaction{Tx: tx, Context: ctx}, op, origin.InvocationID)
	try.Check(err)
	var hash string
	err = tx.QueryRowContext(ctx, `SELECT execution_hash FROM invocations WHERE invocation_id=?`, origin.InvocationID).Scan(&hash)
	try.Map(err, adminStorageError)
	try.RejectIf(hash != origin.ExecutionHash || origin.OperationID != record.Operation.OperationID || origin.RootOperationID != record.Operation.RootOperationID || origin.OwnerService != record.Operation.CallerService || origin.SiteID != record.Operation.Actor.SiteID || origin.SourceDataEpoch != record.Operation.DataEpoch || origin.CostClass != record.Operation.CostClass || revision < 1 || version < 1 || !platform.ValidIdentifier(entity), platform.CodeIntegrityError, false, "安全观察原完整来源与冻结调用不同")
	at, e := platform.ParseTimestamp(observed)
	try.RejectIf(e != nil, platform.CodeIntegrityError, false, "安全观察真实时刻损坏")
	result := UsageObservation{ChangeRevision: revision, EntityRevision: version, Kind: kind, EntityID: entity, Origin: origin.UsageObservationOrigin, Deleted: deleted, ObservedAt: at.UTC().Format(ledgerTimeLayout)}
	canonicalFact := func(value any) bool {
		a, e := platform.CanonicalJSON(value)
		b, e2 := platform.CanonicalJSON(stored.Fact)
		return e == nil && e2 == nil && platform.HashBytes(a) == platform.HashBytes(b)
	}
	switch kind {
	case "invocation":
		var fact struct {
			State            string `json:"state"`
			CreatedAt        string `json:"createdAt"`
			TerminalNS       int64  `json:"terminalNS"`
			LeaseID          string `json:"leaseID"`
			LeaseUntilNS     int64  `json:"leaseUntilNS"`
			AttemptCount     *int   `json:"attemptCount"`
			AllAttemptsFinal int    `json:"allAttemptsFinal"`
		}
		try.RejectIf(json.Unmarshal(stored.Fact, &fact) != nil || !canonicalFact(fact) || fact.AttemptCount == nil || *fact.AttemptCount < 0 || *fact.AttemptCount > 100000 || fact.AllAttemptsFinal < 0 || fact.AllAttemptsFinal > 1 || fact.TerminalNS < 0 || fact.LeaseUntilNS < 0 || ((fact.LeaseID == "") != (fact.LeaseUntilNS == 0)) || entity != origin.InvocationID || !slices.Contains([]string{"accepted", "reserved", "dispatching", "streaming", "cancel_requested", "cancelled", "failed", "succeeded", "charge_unknown", "reconciled"}, fact.State), platform.CodeIntegrityError, false, "原调用观察状态/完整尝试数损坏")
		created, e := platform.ParseTimestamp(fact.CreatedAt)
		try.RejectIf(e != nil || created.UnixNano() != record.CreatedNS, platform.CodeIntegrityError, false, "原调用观察创建时间不同")
		result.Invocation = &UsageInvocationFact{State: fact.State, CreatedAt: created.UTC().Format(ledgerTimeLayout), Terminal: fact.TerminalNS > 0, ActiveExecution: fact.LeaseID != "" || fact.LeaseUntilNS != 0, AttemptCount: *fact.AttemptCount, AllAttemptsFinal: fact.AllAttemptsFinal == 1 && (*fact.AttemptCount > 0 || fact.TerminalNS > 0)} // 还没有任何尝试的未终止调用不能算“全部尝试已终结”（空真值）
	case "attempt":
		var fact struct {
			AttemptID         string  `json:"attemptId"`
			State             string  `json:"state"`
			ProviderID        string  `json:"providerId"`
			ProviderVersion   int     `json:"providerVersion"`
			ModelID           string  `json:"modelId"`
			ModelVersion      int     `json:"modelVersion"`
			ModelSnapshotHash *string `json:"modelSnapshotHash"`
			PriceSnapshotID   string  `json:"priceSnapshotId"`
			DispatchedNS      int64   `json:"dispatchedNS"`
		}
		try.RejectIf(json.Unmarshal(stored.Fact, &fact) != nil || !canonicalFact(fact) || entity != fact.AttemptID || !slices.Contains([]string{"reserved", "dispatching", "streaming", "failed", "succeeded", "charge_unknown", "reconciled"}, fact.State), platform.CodeIntegrityError, false, "原独立尝试观察损坏")
		lineage := try.Value(readStatisticsLineage(ctx, op, tx, storedUsageChange{InvocationID: origin.InvocationID, AttemptID: fact.AttemptID, SourceDataEpoch: origin.SourceDataEpoch}))
		attempt := lineage.Attempt
		try.RejectIf(fact.ProviderID != attempt.Provider.ProviderId || fact.ProviderVersion != attempt.Provider.Version || fact.ModelID != attempt.Model.ModelId || fact.ModelVersion != attempt.Model.Version || fact.PriceSnapshotID != attempt.Price.PriceSnapshotId || (fact.ModelSnapshotHash != nil && *fact.ModelSnapshotHash != lineage.ModelHash) || fact.DispatchedNS < 0, platform.CodeIntegrityError, false, "独立尝试观察不等于原冻结模型/渠道/价目")
		result.Attempt = &UsageAttemptFact{AttemptID: fact.AttemptID, State: fact.State, ProviderID: fact.ProviderID, ProviderVersion: fact.ProviderVersion, ModelID: fact.ModelID, ModelVersion: fact.ModelVersion, ModelSnapshotHash: lineage.ModelHash, PriceSnapshotID: fact.PriceSnapshotID, Dispatched: fact.DispatchedNS > 0}
	case "reservation":
		var fact struct {
			ReservationID     string `json:"reservationId"`
			AttemptID         string `json:"attemptId"`
			State             string `json:"state"`
			Version           int64  `json:"version"`
			PricingKnown      int    `json:"pricingKnown"`
			MaximumMicros     *int64 `json:"maximumMicros"`
			HeldMicros        *int64 `json:"heldMicros"`
			UnknownUsageCount int64  `json:"unknownUsageCount"`
		}
		try.RejectIf(json.Unmarshal(stored.Fact, &fact) != nil || !canonicalFact(fact) || entity != fact.ReservationID || !slices.Contains([]string{"held", "settled", "released"}, fact.State) || fact.Version < 0 || fact.Version > 9007199254740991 || fact.UnknownUsageCount < 0 || fact.UnknownUsageCount > 9007199254740991 || (fact.PricingKnown != 0 && fact.PricingKnown != 1), platform.CodeIntegrityError, false, "原费用预留观察损坏")
		attempt := try.Value(gatewayruntime.ReadAttemptRecord(&gatewayruntime.ExecutionTransaction{Tx: tx, Context: ctx}, fact.AttemptID))
		try.RejectIf(attempt.Attempt.InvocationId != origin.InvocationID || attempt.Attempt.ReservationId != fact.ReservationID, platform.CodeIntegrityError, false, "真实预留不属于原独立尝试")
		known := fact.PricingKnown == 1
		try.RejectIf(known != (fact.MaximumMicros != nil) || known != (fact.HeldMicros != nil) || (known && (*fact.MaximumMicros < 0 || *fact.MaximumMicros > 9007199254740991 || *fact.HeldMicros < 0 || *fact.HeldMicros > *fact.MaximumMicros)), platform.CodeIntegrityError, false, "真实预留金额已知/未知与原值矛盾")
		value := &UsageReservationFact{ReservationID: fact.ReservationID, AttemptID: fact.AttemptID, State: fact.State, Version: fact.Version, AmountKnown: known, UnknownUsageCount: fact.UnknownUsageCount}
		if known {
			value.MaximumCost = &gen.Money{Currency: "USD", Micros: int(*fact.MaximumMicros)}
			value.HeldCost = &gen.Money{Currency: "USD", Micros: int(*fact.HeldMicros)}
		}
		result.Reservation = value
	default:
		return UsageObservation{}, platform.NewError(platform.CodeIntegrityError, false, "未知安全观察种类")
	}
	return result, nil
}
