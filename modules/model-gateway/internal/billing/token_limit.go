package billing

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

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
