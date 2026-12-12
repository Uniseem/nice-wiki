// Package billing 提供免费价目读取与整数报价，不执行模型或修改费用状态。
package billing

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

type OperationContext = platform.OperationContext
type PriceSnapshot = gen.PriceSnapshot
type QuoteCostInput = gen.QuoteCostInput
type QuoteCostResult = gen.QuoteCostResult
type ManualPrice struct {
	InputPerMillionCost  *gen.Money `json:"inputPerMillionCost,omitempty"`
	OutputPerMillionCost *gen.Money `json:"outputPerMillionCost,omitempty"`
	FixedCost            *gen.Money `json:"fixedCost,omitempty"`
}

const priceWarning = "该模型价格不完整，调用花费无法完整计入金额上限。"

// MakePriceSnapshot 缺任一费率为unknown，显式零与省略有不同含义。
func MakePriceSnapshot(ctx context.Context, op OperationContext, modelID string, modelVersion int, source string, effectiveAt time.Time, price ManualPrice) (_ PriceSnapshot, caught error) {
	defer try.Return(&caught)
	snapshot := PriceSnapshot{ModelId: modelID, Currency: gen.USD, EffectiveAt: gen.Timestamp(effectiveAt.UTC()), InputPerMillionCost: price.InputPerMillionCost, OutputPerMillionCost: price.OutputPerMillionCost, FixedCost: price.FixedCost, PricingKnown: price.InputPerMillionCost != nil && price.OutputPerMillionCost != nil && price.FixedCost != nil}
	for _, money := range []*gen.Money{price.InputPerMillionCost, price.OutputPerMillionCost, price.FixedCost} {
		try.RejectIf(money != nil && (money.Currency != "USD" || money.Micros < 0 || money.Micros > 9007199254740991), platform.CodeValidation, false, "价目必须为非负USD整数微额")
	}
	if !snapshot.PricingKnown {
		warning := priceWarning
		snapshot.Warning = &warning
	}
	raw, err := platform.CanonicalJSON(struct {
		Format   string        `json:"format"`
		Epoch    string        `json:"dataEpoch"`
		Source   string        `json:"source"`
		Version  int           `json:"modelVersion"`
		Snapshot PriceSnapshot `json:"snapshot"`
	}{"price-snapshot-v1", op.DataEpoch, source, modelVersion, snapshot})
	try.RejectIf(err != nil, platform.CodeInternal, false, "价目身份编码失败")
	snapshot.PriceSnapshotId = platform.HashBytes(raw)
	return snapshot, nil
}

// SaveManualPrice 仅从真实模型CAS事务追加人工价目，不改历史行。
func SaveManualPrice(ctx context.Context, op OperationContext, tx *sql.Tx, modelID string, modelVersion int, price ManualPrice) (caught error) {
	defer try.Return(&caught)
	effectiveAt := time.Now().UTC()
	snapshot := try.Value(MakePriceSnapshot(ctx, op, modelID, modelVersion, "manual", effectiveAt, price))
	raw, err := platform.CanonicalJSON(snapshot)
	try.RejectIf(err != nil, platform.CodeInternal, false, "人工价目编码失败")
	_, err = tx.ExecContext(ctx, `INSERT INTO price_book_entries(price_snapshot_id,model_id,model_version,data_epoch,source,effective_seconds,effective_nanos,snapshot_json,snapshot_hash) VALUES(?,?,?,?,?,?,?,?,?)`, snapshot.PriceSnapshotId, modelID, modelVersion, op.DataEpoch, "manual", effectiveAt.Unix(), effectiveAt.Nanosecond(), string(raw), platform.HashBytes(raw))
	return platform.NormalizeIOError(err, platform.CodeDependencyUnavailable, true, "保存人工价目失败")
}

func beginPriceSnapshot(ctx context.Context, op OperationContext) (_ *sql.Tx, caught error) {
	defer try.Return(&caught)
	store := gatewayruntime.CurrentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "价目私有存储未装配")
	tx, err := store.BeginTx(ctx)
	try.Check(err)
	var epoch string
	if err = tx.QueryRowContext(ctx, `SELECT data_epoch FROM runtime_meta WHERE singleton=1`).Scan(&epoch); err != nil {
		tx.Rollback()
		return nil, platform.NormalizeIOError(err, platform.CodeDependencyUnavailable, true, "价目权威代次不可读")
	}
	if epoch == "" {
		tx.Rollback()
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "价目权威代次未知")
	}
	if epoch != op.DataEpoch {
		tx.Rollback()
		return nil, platform.NewError(platform.CodeVersionMismatch, false, "价目权威代次已变化")
	}
	return tx, nil
}

// ReadPriceSnapshot 每次共用一个SQL快照；未知不当作零价格或已登记历史。
func ReadPriceSnapshot(ctx context.Context, op OperationContext, modelID string, effectiveAt time.Time, allowUnknown bool) (PriceSnapshot, error) {
	tx, err := beginPriceSnapshot(ctx, op)
	if err != nil {
		return PriceSnapshot{}, err
	}
	defer tx.Rollback()
	return ReadPriceSnapshotInTransaction(ctx, op, tx, modelID, effectiveAt, allowUnknown)
}

// ReadPriceSnapshotInTransaction在接受事务复读真实当前价目，原source价目以认证投影读取并用原epoch核hash。
func ReadPriceSnapshotInTransaction(ctx context.Context, op OperationContext, tx *sql.Tx, modelID string, effectiveAt time.Time, allowUnknown bool) (_ PriceSnapshot, caught error) {
	defer try.Return(&caught)
	var err error
	var epoch, updated string
	var version int
	if err = tx.QueryRowContext(ctx, `SELECT data_epoch,version,updated_at FROM models WHERE model_id=?`, modelID).Scan(&epoch, &version, &updated); errors.Is(err, sql.ErrNoRows) {
		return PriceSnapshot{}, platform.NewError(platform.CodeNotFound, false, "报价模型不存在")
	} else if err != nil {
		return PriceSnapshot{}, platform.NormalizeIOError(err, platform.CodeDependencyUnavailable, true, "读取报价模型失败")
	}
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "报价模型代次已变化")
	var otherEpoch bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM price_book_entries p WHERE model_id=? AND data_epoch<>? AND NOT EXISTS(SELECT 1 FROM restored_epoch_sources s WHERE s.source_epoch=p.data_epoch AND s.target_epoch=?))`, modelID, op.DataEpoch, op.DataEpoch).Scan(&otherEpoch)
	try.IO(err, platform.CodeDependencyUnavailable, true, "核对价目代次失败")
	try.RejectIf(otherEpoch, platform.CodeVersionMismatch, false, "价目历史含其他数据代次")
	var raw, digest, id, source, priceEpoch string
	var priceVersion int
	var seconds int64
	var nanos int
	err = tx.QueryRowContext(ctx, `SELECT price_snapshot_id,model_version,source,data_epoch,effective_seconds,effective_nanos,snapshot_json,snapshot_hash FROM price_book_entries WHERE model_id=? AND (data_epoch=? OR data_epoch IN (SELECT source_epoch FROM restored_epoch_sources WHERE target_epoch=?)) AND (effective_seconds<? OR (effective_seconds=? AND effective_nanos<=?)) ORDER BY CASE source WHEN 'manual' THEN 0 WHEN 'remote' THEN 1 ELSE 2 END,effective_seconds DESC,effective_nanos DESC,model_version DESC LIMIT 1`, modelID, op.DataEpoch, op.DataEpoch, effectiveAt.Unix(), effectiveAt.Unix(), effectiveAt.Nanosecond()).Scan(&id, &priceVersion, &source, &priceEpoch, &seconds, &nanos, &raw, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		try.RejectIf(!allowUnknown, platform.CodeNotFound, false, "指定时刻尚无已登记价目")
		changed, parseErr := platform.ParseTimestamp(updated)
		try.RejectIf(parseErr != nil || version < 1 || version > 9007199254740991, platform.CodeIntegrityError, false, "未知价目缺有效模型版本或持久时刻")
		return MakePriceSnapshot(ctx, op, modelID, version, "unconfigured", changed, ManualPrice{})
	}
	try.IO(err, platform.CodeDependencyUnavailable, true, "读取不可变价目失败")
	var stored PriceSnapshot
	try.RejectIf(len(raw) > 1<<20 || platform.HashBytes([]byte(raw)) != digest || json.Unmarshal([]byte(raw), &stored) != nil || priceVersion < 1 || priceVersion > version, platform.CodeIntegrityError, false, "不可变价目材料损坏")
	projected := try.Value(gatewayruntime.IsRestoredEpoch(ctx, tx, priceEpoch, op.DataEpoch))
	try.RejectIf(!projected, platform.CodeStaleResult, false, "价目来源没有当前target认证投影")
	proofOp := op
	proofOp.DataEpoch = priceEpoch
	expected, err := MakePriceSnapshot(ctx, proofOp, modelID, priceVersion, source, time.Unix(seconds, int64(nanos)), ManualPrice{stored.InputPerMillionCost, stored.OutputPerMillionCost, stored.FixedCost})
	encoded, encodeErr := platform.CanonicalJSON(expected)
	try.RejectIf(err != nil || encodeErr != nil || id != expected.PriceSnapshotId || !bytes.Equal([]byte(raw), encoded), platform.CodeIntegrityError, false, "不可变价目身份、时刻或完整率矛盾")
	return expected, nil
}

func RequirePriceCaller(ctx context.Context, op OperationContext) error {
	if op.CallerService == "portal" && op.Actor.Kind == "admin" && (slices.Contains(op.Actor.Grants, "model.manage") || slices.Contains(op.Actor.Grants, "superadmin")) {
		return nil
	}
	if op.CallerService == "knowledge" && (op.Actor.Kind != "service" || op.Actor.SubjectID != "knowledge" || op.CostClass != platform.CostClassBackground) {
		return platform.NewError(platform.CodeForbidden, false, "知识估价只允许原后台计划纯服务上下文")
	}
	if op.Actor.Kind == "service" && op.Actor.SubjectID == op.CallerService {
		for _, task := range gen.AITaskCatalog {
			if task.Owner == op.CallerService {
				return nil
			}
		}
	}
	return platform.NewError(platform.CodeForbidden, false, "免费报价只允许AI任务所属服务")
}

// QuoteCost 不写报价缓存、额度或账本，缺价不伪造零。
func QuoteCost(ctx context.Context, op OperationContext, input QuoteCostInput) (_ QuoteCostResult, caught error) {
	defer try.Return(&caught)
	try.Check(RequirePriceCaller(ctx, op))
	snapshot := try.Value(ReadPriceSnapshot(ctx, op, input.ModelId, time.Now().UTC(), true))
	result := QuoteCostResult{PriceSnapshot: snapshot, PricingKnown: snapshot.PricingKnown, Warning: snapshot.Warning}
	if !snapshot.PricingKnown {
		return result, nil
	}
	total := big.NewInt(int64(snapshot.FixedCost.Micros))
	for _, component := range []struct{ tokens, rate int }{{input.InputTokens, snapshot.InputPerMillionCost.Micros}, {input.MaximumOutputTokens, snapshot.OutputPerMillionCost.Micros}} {
		amount := new(big.Int).Mul(big.NewInt(int64(component.tokens)), big.NewInt(int64(component.rate)))
		amount.Add(amount, big.NewInt(999999))
		amount.Quo(amount, big.NewInt(1000000))
		total.Add(total, amount)
	}
	try.RejectIf(total.Cmp(big.NewInt(9007199254740991)) > 0, platform.CodeValidation, false, "保守报价超出可表示整数范围")
	result.MaximumCost = &gen.Money{Currency: "USD", Micros: int(total.Int64())}
	return result, nil
}

func NewPriceHandlers() map[string]http.Handler {
	return map[string]http.Handler{"quoteCost": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		op, _ := platform.OperationContextFrom(r.Context())
		var input QuoteCostInput
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "报价输入不可读"), op.RequestID))
			return
		}
		result, err := QuoteCost(r.Context(), op, input)
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_ = json.NewEncoder(w).Encode(result)
	})}
}

// checkQATokenLimit 与预留在同一写事务内执行，窗口内已派发用量与待派发预留共享额度。
func checkQATokenLimit(tx *gatewayruntime.ExecutionTransaction, record gatewayruntime.InvocationRecord, additional int, now time.Time) (caught error) {
	defer try.Return(&caught)
	if record.Operation.CostClass != platform.CostClassQA {
		return nil
	}
	op := record.Operation
	var raw sql.NullString
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT qa_token_limit_json FROM fee_budget_policy
		WHERE singleton=1 AND site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !raw.Valid) {
		return nil
	}
	try.Map(err, gatewayruntime.ExecutionStorageError)
	var policy gen.QaTokenLimit
	try.RejectIf(json.Unmarshal([]byte(raw.String), &policy) != nil || !ValidQATokenLimit(&policy), platform.CodeIntegrityError, false, "访客 Token 策略不可读")
	if !policy.Enabled {
		return nil
	}
	seconds := int64(*policy.WindowSeconds)
	windowStart := now.Unix() / seconds * seconds
	var visitor, network, site int64
	err = tx.Tx.QueryRowContext(tx.Context, `WITH current_usage AS (
		SELECT f.session_scope, f.network_scope,
			COALESCE(json_extract(u.usage_json, '$.inputTokens') + json_extract(u.usage_json, '$.outputTokens'),
				a.input_token_budget + a.output_token_budget) AS tokens
		FROM fee_commitments f
		JOIN invocation_attempts a ON a.attempt_id=f.attempt_id
		LEFT JOIN invocation_usage u ON u.attempt_id=a.attempt_id AND u.usage_hash=a.usage_hash AND u.conflict_hash IS NULL
		WHERE f.site_id=? AND f.data_epoch=? AND f.cost_class='qa'
			AND f.state IN ('held','settled') AND f.created_ns>=?
	)
	SELECT COALESCE(SUM(CASE WHEN session_scope=? THEN tokens ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN network_scope=? THEN tokens ELSE 0 END),0),
		COALESCE(SUM(tokens),0) FROM current_usage`,
		op.Actor.SiteID, op.DataEpoch, time.Unix(windowStart, 0).UnixNano(),
		record.Binding.SessionBudgetScope, record.Binding.NetworkBudgetScope).Scan(&visitor, &network, &site)
	try.Map(err, gatewayruntime.ExecutionStorageError)
	if exceedsTokenLimit(policy.VisitorTokens, visitor, additional) ||
		exceedsTokenLimit(policy.NetworkTokens, network, additional) ||
		exceedsTokenLimit(policy.SiteTokens, site, additional) {
		return platform.NewError(platform.CodeRateLimited, false, "%s", *policy.LimitMessage)
	}
	return nil
}

func exceedsTokenLimit(limit *int, used int64, additional int) bool {
	return limit != nil && int64(additional) > int64(*limit)-used
}

func ValidQATokenLimit(policy *gen.QaTokenLimit) bool {
	return policy == nil || !policy.Enabled || (policy.WindowSeconds != nil && *policy.WindowSeconds > 0 &&
		policy.LimitMessage != nil && strings.TrimSpace(*policy.LimitMessage) != "" &&
		(policy.VisitorTokens != nil || policy.NetworkTokens != nil || policy.SiteTokens != nil))
}

type ReserveCostInput struct {
	InvocationID    string                        `json:"invocationId"`
	AttemptID       string                        `json:"attemptId"`
	MaximumCost     *gen.Money                    `json:"maximumCost,omitempty"`
	PricingKnown    bool                          `json:"pricingKnown"`
	IdempotencyKey  string                        `json:"idempotencyKey"`
	PreparedAttempt *gatewayruntime.AttemptRecord `json:"preparedAttempt,omitempty"`
}
type ReserveCostResult struct {
	Reservation gen.Reservation `json:"reservation"`
}
type ExtendReservationInput struct {
	ReservationID   string    `json:"reservationId"`
	AdditionalCost  gen.Money `json:"additionalCost"`
	ExpectedVersion int       `json:"expectedVersion"`
	IdempotencyKey  string    `json:"idempotencyKey"`
}
type ExtendReservationResult = ReserveCostResult

// ComputeUsageCost 对固定价目按两个token费率分别向上取整，再加固定费；缺价返回nil。
func ComputeUsageCost(price gen.PriceSnapshot, inputTokens, outputTokens int) (_ *gen.Money, caught error) {
	defer try.Return(&caught)
	if !price.PricingKnown {
		return nil, nil
	}
	try.RejectIf(price.FixedCost == nil || price.InputPerMillionCost == nil || price.OutputPerMillionCost == nil, platform.CodeIntegrityError, false, "已知价目缺少完整费率")
	total := big.NewInt(int64(price.FixedCost.Micros))
	for _, part := range []struct{ Tokens, Rate int }{{inputTokens, price.InputPerMillionCost.Micros}, {outputTokens, price.OutputPerMillionCost.Micros}} {
		amount := new(big.Int).Mul(big.NewInt(int64(part.Tokens)), big.NewInt(int64(part.Rate)))
		amount.Add(amount, big.NewInt(999999))
		amount.Quo(amount, big.NewInt(1000000))
		total.Add(total, amount)
	}
	try.RejectIf(total.Sign() < 0 || total.Cmp(big.NewInt(9007199254740991)) > 0, platform.CodeBudgetExceeded, false, "固定价目费用超出可表示范围")
	return &gen.Money{Currency: "USD", Micros: int(total.Int64())}, nil
}
func ReadReservation(tx *gatewayruntime.ExecutionTransaction, id string) (gen.Reservation, error) {
	var result gen.Reservation
	var maximum, held sql.NullInt64
	var state string
	var known int
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT reservation_id,invocation_id,state,maximum_micro_usd,held_micro_usd,version,pricing_known,unknown_usage_count FROM reservations WHERE reservation_id=?`, id).Scan(&result.ReservationId, &result.InvocationId, &state, &maximum, &held, &result.Version, &known, &result.UnknownUsageCount)
	if err == sql.ErrNoRows {
		return result, platform.NewError(platform.CodeNotFound, false, "费用预留不存在")
	}
	if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	result.State = gen.ReservationState(state)
	result.PricingKnown = known == 1
	validState := state == "held" || state == "settled" || state == "released"
	if !validState || result.Version < 0 || result.Version > 9007199254740991 || result.UnknownUsageCount < 0 || result.UnknownUsageCount > 9007199254740991 || (maximum.Valid && (maximum.Int64 < 0 || maximum.Int64 > 9007199254740991)) || (held.Valid && (held.Int64 < 0 || held.Int64 > maximum.Int64)) {
		return result, platform.NewError(platform.CodeIntegrityError, false, "预留状态、金额或版本越界")
	}
	if known < 0 || known > 1 || maximum.Valid != result.PricingKnown || held.Valid != result.PricingKnown {
		return result, platform.NewError(platform.CodeIntegrityError, false, "费用预留金额与价目状态不一致")
	}
	if maximum.Valid {
		result.MaximumCost = &gen.Money{Currency: "USD", Micros: int(maximum.Int64)}
		result.HeldCost = &gen.Money{Currency: "USD", Micros: int(held.Int64)}
	}
	return result, nil
}

// CheckFeeBudgets 必须在调用方短写事务内执行，所有held含旧日未知继续占同scope。
func CheckFeeBudgets(tx *gatewayruntime.ExecutionTransaction, record gatewayruntime.InvocationRecord, additional *gen.Money, now time.Time) (caught error) {
	defer try.Return(&caught)
	if !platform.BillingEnabled {
		return nil
	}
	profile := record.Profile
	if profile.MaximumCost.Micros > 0 {
		try.RejectIf(additional == nil, platform.CodeBudgetExceeded, false, "有限请求额度不能接受本次未知最大费用")
		rows, err := tx.Tx.QueryContext(tx.Context, `SELECT f.amount_micro_usd FROM fee_commitments f JOIN reservations r ON r.reservation_id=f.reservation_id WHERE r.invocation_id=? AND f.state IN ('held','settled')`, record.Invocation.InvocationId)
		try.Map(err, gatewayruntime.ExecutionStorageError)
		sum := big.NewInt(int64(additional.Micros))
		for rows.Next() {
			var amount sql.NullInt64
			if err := rows.Scan(&amount); err != nil {
				rows.Close()
				return gatewayruntime.ExecutionStorageError(err)
			}
			if !amount.Valid {
				rows.Close()
				return platform.NewError(platform.CodeBudgetExceeded, false, "原调用已有未知费用，不能证明请求额度足够")
			}
			if amount.Int64 < 0 || amount.Int64 > 9007199254740991 {
				rows.Close()
				return platform.NewError(platform.CodeIntegrityError, false, "费用投影金额越界")
			}
			sum.Add(sum, big.NewInt(amount.Int64))
		}
		err = rows.Err()
		rows.Close()
		try.Map(err, gatewayruntime.ExecutionStorageError)
		try.RejectIf(sum.Cmp(big.NewInt(int64(profile.MaximumCost.Micros))) > 0, platform.CodeBudgetExceeded, false, "原调用全部独立尝试超过档位请求费用上限")
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).UnixNano()
	hour := now.Truncate(time.Hour).UnixNano()
	type budget struct {
		Limit int64
		Scope string
		Value string
		Start int64
	}
	budgets := []budget{}
	if record.Probe != nil {
		var daily int64
		var site, epoch string
		err := tx.Tx.QueryRowContext(tx.Context, `SELECT site_id,data_epoch,daily_probe_limit_micro_usd FROM fee_budget_policy WHERE singleton=1`).Scan(&site, &epoch, &daily)
		if err != nil && err != sql.ErrNoRows {
			return gatewayruntime.ExecutionStorageError(err)
		}
		try.RejectIf(err == nil && (site != record.Operation.Actor.SiteID || epoch != record.Operation.DataEpoch), platform.CodeStaleResult, false, "诊断费用策略站点/代际变化")
		budgets = append(budgets, budget{daily, "probe_lane", platform.CostClassAdminProbe, day})
	} else {
		budgets = append(budgets, budget{int64(profile.DailyLimitCost.Micros), "profile_id", profile.ProfileId, day})
	}
	if record.Operation.CostClass == platform.CostClassQA {
		try.RejectIf(record.Binding == nil, platform.CodeForbidden, false, "QA费用缺少已验证签名范围")
		var enabled bool
		var sessionLimit, multiplier, daily int64
		var site, epoch string
		if err := tx.Tx.QueryRowContext(tx.Context, `SELECT site_id,data_epoch,hourly_limits_enabled,session_hourly_limit_micro_usd,network_multiplier,daily_qa_limit_micro_usd FROM fee_budget_policy WHERE singleton=1`).Scan(&site, &epoch, &enabled, &sessionLimit, &multiplier, &daily); err != nil && err != sql.ErrNoRows {
			return gatewayruntime.ExecutionStorageError(err)
		} else if err == nil && (site != record.Operation.Actor.SiteID || epoch != record.Operation.DataEpoch) {
			return platform.NewError(platform.CodeStaleResult, false, "费用策略站点或代际不匹配")
		}
		budgets = append(budgets, budget{daily, "cost_class", "qa", day})
		if enabled && sessionLimit > 0 {
			network := new(big.Int).Mul(big.NewInt(sessionLimit), big.NewInt(multiplier))
			try.RejectIf(!network.IsInt64(), platform.CodeIntegrityError, false, "网络费用额度超出整数范围")
			budgets = append(budgets, budget{sessionLimit, "session_scope", record.Binding.SessionBudgetScope, hour}, budget{network.Int64(), "network_scope", record.Binding.NetworkBudgetScope, hour})
		}
	}
	for _, bound := range budgets {
		if bound.Limit == 0 {
			continue
		}
		try.RejectIf(additional == nil, platform.CodeBudgetExceeded, false, "有限作用域额度不能接受本次未知最大费用")
		scope := bound.Scope + `=?`
		if bound.Scope == "probe_lane" {
			scope = `cost_class=? AND reservation_id IN (SELECT r.reservation_id FROM reservations r JOIN connection_probes p ON p.invocation_id=r.invocation_id)`
		}
		rows, err := tx.Tx.QueryContext(tx.Context, `SELECT amount_micro_usd FROM fee_commitments WHERE site_id=? AND data_epoch=? AND `+scope+` AND (state='held' OR (state='settled' AND created_ns>=?))`, record.Operation.Actor.SiteID, record.Operation.DataEpoch, bound.Value, bound.Start)
		try.Map(err, gatewayruntime.ExecutionStorageError)
		total := big.NewInt(int64(additional.Micros))
		for rows.Next() {
			var amount sql.NullInt64
			if err := rows.Scan(&amount); err != nil {
				rows.Close()
				return gatewayruntime.ExecutionStorageError(err)
			}
			if !amount.Valid {
				rows.Close()
				return platform.NewError(platform.CodeBudgetExceeded, false, "费用作用域含未知金额，不能证明有限额度足够")
			}
			if amount.Int64 < 0 || amount.Int64 > 9007199254740991 {
				rows.Close()
				return platform.NewError(platform.CodeIntegrityError, false, "费用投影金额越界")
			}
			total.Add(total, big.NewInt(amount.Int64))
		}
		err = rows.Err()
		rows.Close()
		try.Map(err, gatewayruntime.ExecutionStorageError)
		try.RejectIf(total.Cmp(big.NewInt(bound.Limit)) > 0, platform.CodeBudgetExceeded, false, "费用预留超过当前作用域额度")
	}
	return nil
}
func ReserveCost(ctx context.Context, op OperationContext, input ReserveCostInput) (_ ReserveCostResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, true))
	defer tx.Close()
	var result ReserveCostResult
	replay, err := gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.ReserveCost", input.IdempotencyKey, input, &result)
	if err != nil || replay {
		return result, err
	}
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID)
	if err != nil {
		return result, err
	}
	var attempt gatewayruntime.AttemptRecord
	if input.PreparedAttempt != nil {
		attempt = *input.PreparedAttempt
		if attempt.Attempt.AttemptId != input.AttemptID || attempt.Attempt.InvocationId != input.InvocationID || attempt.Attempt.Ordinal != len(record.Invocation.Attempts)+1 || attempt.LeaseID != record.LeaseID || record.LeaseUntilNS <= time.Now().UnixNano() {
			return result, platform.NewError(platform.CodeStaleResult, false, "准备尝试与当前序列不一致")
		}
		record.ActiveAttemptID = input.AttemptID
	} else {
		attempt, err = gatewayruntime.ReadAttemptRecord(tx, input.AttemptID)
		if err != nil {
			return result, err
		}
	}
	if record.ActiveAttemptID != input.AttemptID || attempt.Attempt.InvocationId != input.InvocationID || string(attempt.Attempt.State) != "reserved" || record.CancelRequested {
		return result, platform.NewError(platform.CodeStaleResult, false, "预留不属于当前未取消尝试")
	}
	maximum, err := ComputeUsageCost(attempt.Price, attempt.InputTokenBudget, attempt.OutputTokenBudget)
	if err != nil {
		return result, err
	}
	if input.PricingKnown != (maximum != nil) || (maximum == nil) != (input.MaximumCost == nil) || (maximum != nil && *maximum != *input.MaximumCost) {
		return result, platform.NewError(platform.CodeIntegrityError, false, "费用预留与固定价目估算不一致")
	}
	if record.Operation.CostClass == platform.CostClassQA && record.Binding == nil {
		return result, platform.NewError(platform.CodeForbidden, false, "QA费用缺少已验证许可范围")
	}
	now := time.Now().UTC()
	if err := checkQATokenLimit(tx, record, attempt.InputTokenBudget+attempt.OutputTokenBudget, now); err != nil {
		return result, err
	}
	if err := CheckFeeBudgets(tx, record, maximum, now); err != nil {
		return result, err
	}
	if input.PreparedAttempt != nil {
		attemptRaw, _ := platform.CanonicalJSON(attempt.Attempt)
		modelRaw, _ := platform.CanonicalJSON(attempt.Model)
		providerRaw, _ := platform.CanonicalJSON(attempt.Provider)
		priceRaw, _ := platform.CanonicalJSON(attempt.Price)
		if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO invocation_attempts(attempt_id,invocation_id,ordinal,attempt_json,model_json,provider_json,credential_version,price_snapshot_json,lease_id,lease_until_ns,input_token_budget,output_token_budget) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, input.AttemptID, input.InvocationID, attempt.Attempt.Ordinal, attemptRaw, modelRaw, providerRaw, attempt.CredentialVersion, priceRaw, attempt.LeaseID, attempt.LeaseUntilNS, attempt.InputTokenBudget, attempt.OutputTokenBudget); err != nil {
			return result, gatewayruntime.ExecutionStorageError(err)
		}
		if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO credential_references(attempt_id,provider_id,credential_version,data_epoch) VALUES(?,?,?,?)`, input.AttemptID, attempt.Provider.ProviderId, attempt.CredentialVersion, op.DataEpoch); err != nil {
			return result, gatewayruntime.ExecutionStorageError(err)
		}
		record.Invocation.Attempts = append(record.Invocation.Attempts, attempt.Attempt)
	}
	id := "reservation." + input.AttemptID
	var amount any
	if maximum != nil {
		amount = maximum.Micros
	}
	_, err = tx.Tx.ExecContext(tx.Context, `INSERT INTO reservations(reservation_id,invocation_id,maximum_micro_usd,held_micro_usd,state,version,pricing_known,unknown_usage_count,attempt_id) VALUES(?,?,?,?,'held',1,?,?,?)`, id, input.InvocationID, amount, amount, maximum != nil, 0, input.AttemptID)
	if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	session, network := "", ""
	if record.Binding != nil {
		session = record.Binding.SessionBudgetScope
		network = record.Binding.NetworkBudgetScope
	}
	_, err = tx.Tx.ExecContext(tx.Context, `INSERT INTO fee_commitments(reservation_id,attempt_id,site_id,data_epoch,cost_class,profile_id,root_operation_id,session_scope,network_scope,created_ns,state,amount_micro_usd,pricing_known) VALUES(?,?,?,?,?,?,?,?,?,?,'held',?,?)`, id, input.AttemptID, op.Actor.SiteID, op.DataEpoch, op.CostClass, record.Profile.ProfileId, op.RootOperationID, session, network, now.UnixNano(), amount, maximum != nil)
	if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	attempt.Attempt.ReservationId = id
	if err := gatewayruntime.SaveAttemptRecord(tx, attempt); err != nil {
		return result, err
	}
	record.Invocation.ReservationId = &id
	record.Invocation.PriceSnapshotId = attempt.Price.PriceSnapshotId
	priceJSON, _ := platform.CanonicalJSON(attempt.Price)
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE invocations SET price_snapshot_json=? WHERE invocation_id=?`, priceJSON, input.InvocationID); err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	record.Invocation.State = gen.InvocationState("reserved")
	for i := range record.Invocation.Attempts {
		if record.Invocation.Attempts[i].AttemptId == input.AttemptID {
			record.Invocation.Attempts[i] = attempt.Attempt
		}
	}
	if err := gatewayruntime.SaveInvocationRecord(tx, record); err != nil {
		return result, err
	}
	result.Reservation, err = ReadReservation(tx, id)
	if err != nil {
		return result, err
	}
	if err := gatewayruntime.SaveExecutionReceipt(tx, op, "model-gateway.ReserveCost", input.IdempotencyKey, input, result); err != nil {
		return result, err
	}
	try.Check(tx.Commit())
	return result, nil
}
