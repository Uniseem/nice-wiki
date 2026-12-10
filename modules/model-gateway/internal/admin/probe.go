package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/modules/model-gateway/internal/gen"
	"nice-wiki/modules/model-gateway/internal/invocation"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"slices"
	"time"
)

type CreateConnectionProbeInput = gen.CreateConnectionProbeInput
type CreateConnectionProbeResult = gen.CreateConnectionProbeResult

// CreateConnectionProbe只由已即时授权的超管按钮调用，读真实模型后走显式诊断执行策略。
func CreateConnectionProbe(ctx context.Context, op OperationContext, input CreateConnectionProbeInput) (CreateConnectionProbeResult, error) {
	if op.CallerService != "portal" || op.Actor.Kind != "admin" || !slices.Contains(op.Actor.Grants, "superadmin") {
		return CreateConnectionProbeResult{}, platform.NewError(platform.CodeForbidden, false, "连接探测须超管明确批准")
	}
	tx, err := beginAdminSnapshot(ctx, op)
	if err != nil {
		return CreateConnectionProbeResult{}, err
	}
	models, err := readCatalogModels(ctx, op, tx, nil, 1000)
	_ = tx.Rollback()
	if err != nil {
		return CreateConnectionProbeResult{}, err
	}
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
func ReadLatestProbes(ctx context.Context, op OperationContext, tx *sql.Tx, providers []gen.ProviderSummary) error {
	execution := &gatewayruntime.ExecutionTransaction{Tx: tx, Context: ctx}
	for i := range providers {
		provider := &providers[i]
		var id, modelID string
		var created int64
		err := tx.QueryRowContext(ctx, `SELECT invocation_id,model_id,created_ns FROM connection_probes WHERE provider_id=? AND data_epoch=? ORDER BY created_ns DESC,invocation_id DESC LIMIT 1`, provider.ProviderId, op.DataEpoch).Scan(&id, &modelID, &created)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return adminStorageError(err)
		}
		summary, err := readProbeSummary(execution, op, provider.ProviderId, id, modelID, created)
		if err != nil {
			return err
		}
		provider.LastProbe = &summary
	}
	return nil
}

// ReadConnectionProbe 读取指定测试的执行结果。
func ReadConnectionProbe(ctx context.Context, op OperationContext, providerID string, invocationID string) (gen.ConnectionProbeSummary, error) {
	if op.CallerService != "portal" || op.Actor.Kind != "admin" || !slices.Contains(op.Actor.Grants, "superadmin") {
		return gen.ConnectionProbeSummary{}, platform.NewError(platform.CodeForbidden, false, "连接测试仅供后台超管读取")
	}
	tx, err := gatewayruntime.BeginExecution(ctx, op, false)
	if err != nil {
		return gen.ConnectionProbeSummary{}, err
	}
	defer tx.Close()
	var modelID string
	var created int64
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT model_id,created_ns FROM connection_probes WHERE invocation_id=? AND provider_id=? AND data_epoch=?`, invocationID, providerID, op.DataEpoch).Scan(&modelID, &created)
	if err == sql.ErrNoRows {
		return gen.ConnectionProbeSummary{}, platform.NewError(platform.CodeNotFound, false, "连接测试不存在")
	}
	if err != nil {
		return gen.ConnectionProbeSummary{}, adminStorageError(err)
	}
	return readProbeSummary(tx, op, providerID, invocationID, modelID, created)
}

func readProbeSummary(execution *gatewayruntime.ExecutionTransaction, op OperationContext, providerID, id, modelID string, created int64) (gen.ConnectionProbeSummary, error) {
	record, err := gatewayruntime.ReadInvocationRecord(execution, op, id)
	if err != nil {
		return gen.ConnectionProbeSummary{}, err
	}
	var fixed gatewayruntime.FixedRoute
	if record.Probe == nil || record.Operation.CostClass != platform.CostClassAdminProbe || record.CreatedNS != created || json.Unmarshal(record.Route, &fixed) != nil || len(fixed.Candidates) != 1 || fixed.Fallback || fixed.Assignment != nil {
		return gen.ConnectionProbeSummary{}, platform.NewError(platform.CodeIntegrityError, false, "最近诊断缺唯一原批准路线")
	}
	candidate := fixed.Candidates[0]
	if candidate.Model.ModelId != modelID || candidate.Provider.ProviderId != providerID || candidate.CredentialVersion < 1 {
		return gen.ConnectionProbeSummary{}, platform.NewError(platform.CodeIntegrityError, false, "最近诊断冻结来源矛盾")
	}
	summary := gen.ConnectionProbeSummary{Invocation: record.Invocation, ModelId: modelID, ProviderVersion: candidate.Provider.Version, ModelVersion: candidate.Model.Version, CredentialVersion: candidate.CredentialVersion, CreatedAt: time.Unix(0, created).UTC()}
	if len(record.Invocation.Attempts) > 1 {
		return gen.ConnectionProbeSummary{}, platform.NewError(platform.CodeIntegrityError, false, "单次连接诊断出现多个收费尝试")
	}
	if len(record.Invocation.Attempts) == 1 {
		attempt, err := gatewayruntime.ReadAttemptRecord(execution, record.Invocation.Attempts[0].AttemptId)
		if err != nil {
			return gen.ConnectionProbeSummary{}, err
		}
		listed := record.Invocation.Attempts[0]
		if attempt.Attempt.InvocationId != id || attempt.Attempt.Ordinal != listed.Ordinal || attempt.Model.ModelId != modelID ||
			attempt.Model.Version != candidate.Model.Version || attempt.Provider.ProviderId != providerID || attempt.CredentialVersion != candidate.CredentialVersion {
			return gen.ConnectionProbeSummary{}, platform.NewError(platform.CodeIntegrityError, false, "最近诊断原attempt与原调用不同")
		}
		var responded int64
		err = execution.Tx.QueryRowContext(execution.Context, `SELECT recorded_ns FROM attempt_evidence WHERE attempt_id=?`, attempt.Attempt.AttemptId).Scan(&responded)
		if err != nil && err != sql.ErrNoRows {
			return gen.ConnectionProbeSummary{}, adminStorageError(err)
		}
		if err == nil {
			if attempt.DispatchedNS <= 0 || responded < attempt.DispatchedNS {
				return gen.ConnectionProbeSummary{}, platform.NewError(platform.CodeIntegrityError, false, "最近诊断响应时间与真实派发矛盾")
			}
			latency := int((responded - attempt.DispatchedNS) / int64(time.Millisecond))
			summary.LatencyMs = &latency
			// 失败时把供应方的 HTTP 状态和错误说明带给后台，方便当场看出原因（余额、模型名、隐私设置等）。
			outcome, err := invocation.ReadAttemptEvidence(execution, attempt.Attempt.AttemptId)
			if err != nil {
				return gen.ConnectionProbeSummary{}, err
			}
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
