package invocation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/billing"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"nice-wiki/modules/model-gateway/internal/stream"
)

func NewExecutionHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"lookupInference": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input LookupInvocationInput
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "原调用查找输入不可读"))
				return
			}
			if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "原调用查找键不一致"))
				return
			}
			result, err := LookupInvocation(r.Context(), op, input)
			writeExecutionResult(w, op, result, err)
		}),
		"createInference": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input CreateInvocationInput
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "模型输入不可读"))
				return
			}
			if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "模型输入幂等头不一致"))
				return
			}
			result, err := CreateInvocation(r.Context(), op, input)
			if err != nil {
				writeExecutionResult(w, op, nil, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(result)
		}),
		"cancelInference": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input CancelInvocationInput
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "模型取消输入不可读"))
				return
			}
			if input.InvocationId != r.PathValue("invocationId") {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "取消路径与对象不一致"))
				return
			}
			if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "取消幂等头不一致"))
				return
			}
			result, err := CancelInvocation(r.Context(), op, input)
			writeExecutionResult(w, op, result, err)
		}),
		"readInference": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := GetInvocation(r.Context(), op, GetInvocationInput{InvocationID: r.PathValue("invocationId")})
			writeExecutionResult(w, op, result, err)
		}),
		"reconcileCharge": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input billing.ReconcileChargeInput
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "费用证明请求不可读"))
				return
			}
			if input.InvocationID != r.PathValue("invocationId") {
				writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "费用证明路径与对象不一致"))
				return
			}
			result, err := billing.ReconcileCharge(r.Context(), op, input)
			writeExecutionResult(w, op, result, err)
		}),
		"resumeInference": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			after, _ := strconv.ParseInt(r.URL.Query().Get("afterSequence"), 0, 64)
			limit, _ := strconv.ParseInt(r.URL.Query().Get("limit"), 0, 64)
			if value := r.Header.Get("Last-Event-ID"); value != "" {
				cursor, err := strconv.ParseInt(value, 10, 64)
				if err != nil || cursor < 0 {
					writeExecutionResult(w, op, nil, platform.NewError(platform.CodeValidation, false, "模型流续读游标不合法"))
					return
				}
				after = max(after, cursor)
			}
			input := stream.ResumeStreamInput{InvocationID: r.PathValue("invocationId"), AfterSequence: int(after), Limit: int(limit)}
			batch, err := stream.ResumeStream(r.Context(), op, input)
			if err != nil {
				writeExecutionResult(w, op, nil, err)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
			reader := &invocationEventStream{op: op, input: input, batch: batch, cancel: cancel}
			_ = apivalidate.ServeJSONEventStream(ctx, w, reader)
		}),
	}
}
func writeExecutionResult(w http.ResponseWriter, op OperationContext, result any, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

type invocationEventStream struct {
	op     OperationContext
	input  stream.ResumeStreamInput
	batch  stream.ResumeStreamResult
	cancel context.CancelFunc
}

func (s *invocationEventStream) Next(ctx context.Context) (_ platform.SSEFrame, caught error) {
	defer try.Return(&caught)
	for {
		if len(s.batch.Events) > 0 {
			event := s.batch.Events[0]
			s.batch.Events = s.batch.Events[1:]
			s.input.AfterSequence = event.Sequence
			raw, err := json.Marshal(event)
			try.RejectIf(err != nil, platform.CodeIntegrityError, false, "模型流事件无法编码")
			return platform.SSEFrame{ID: strconv.Itoa(event.Sequence), Event: event.Event, Data: raw}, nil
		}
		if s.batch.Terminal {
			return platform.SSEFrame{}, io.EOF
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return platform.SSEFrame{}, ctx.Err()
		case <-timer.C:
		}
		batch := try.Value(stream.ResumeStream(ctx, s.op, s.input))
		s.batch = batch
	}
}
func (s *invocationEventStream) Close() error { s.cancel(); return nil }

// 编译期约束流实现仅返回持久的本域结构，不转发供应方原始正文。
var _ platform.JSONEventStream = (*invocationEventStream)(nil)

// CreateProbeInvocation只接受本域已验证的超管诊断，不进入公开AI任务/档位入口。
func CreateProbeInvocation(ctx context.Context, op OperationContext, input gen.CreateConnectionProbeInput, model gen.Model) (_ gen.CreateConnectionProbeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal" || op.Actor.Kind != "admin" || !slices.Contains(op.Actor.Grants, "superadmin"), platform.CodeForbidden, false, "连接探测须当前超管明确批准")
	op.CostClass = platform.CostClassAdminProbe
	canonical := struct {
		Input                    gen.CreateConnectionProbeInput
		Actor, Site, Epoch, Root string
	}{input, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, op.RootOperationID}
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, false))
	var result gen.CreateConnectionProbeResult
	replay, err := gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.CreateConnectionProbe", input.IdempotencyKey, canonical, &result)
	if err != nil {
		tx.Close()
		return result, err
	}
	if replay {
		record, e := gatewayruntime.ReadInvocationRecord(tx, op, result.Invocation.InvocationId)
		tx.Close()
		if e != nil {
			return result, e
		}
		options, e := gatewayruntime.ExecutionDependencies()
		if e != nil {
			return result, e
		}
		if record.Invocation.State == "accepted" || record.Invocation.State == "reserved" {
			if _, e = StartAcceptedInvocation(ctx, options, record); e != nil {
				return result, e
			}
		}
		result.Invocation = record.Invocation
		return result, nil
	}
	if err = RequireInvocationLookupTracking(tx, op); err != nil {
		tx.Close()
		return result, err
	}
	tx.Close()
	if !model.Enabled || model.ModelId != input.ModelId || model.ProviderId != input.ProviderId {
		return result, platform.NewError(platform.CodeUnsupportedCapability, false, "诊断模型须当前启用且属于选定渠道")
	}
	price, err := billing.ReadPriceSnapshot(ctx, op, model.ModelId, time.Now().UTC(), true)
	if err != nil {
		return result, err
	}
	options, err := gatewayruntime.ExecutionDependencies()
	if err != nil {
		return result, err
	}
	if options.Tasks == nil {
		return result, platform.NewError(platform.CodeDependencyUnavailable, false, "诊断任务生命周期尚未装配")
	}
	tx, err = gatewayruntime.BeginExecution(ctx, op, true)
	if err != nil {
		return result, err
	}
	defer tx.Close()
	replay, err = gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.CreateConnectionProbe", input.IdempotencyKey, canonical, &result)
	if err != nil {
		return result, err
	}
	if replay {
		record, e := gatewayruntime.ReadInvocationRecord(tx, op, result.Invocation.InvocationId)
		tx.Close()
		if e != nil {
			return result, e
		}
		if record.Invocation.State == "accepted" || record.Invocation.State == "reserved" {
			if _, e = StartAcceptedInvocation(ctx, options, record); e != nil {
				return result, e
			}
		}
		result.Invocation = record.Invocation
		return result, nil
	}
	if err = RequireInvocationLookupTracking(tx, op); err != nil {
		return result, err
	}
	var version int
	var enabled bool
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT version,enabled FROM models WHERE model_id=? AND data_epoch=?`, model.ModelId, op.DataEpoch).Scan(&version, &enabled)
	if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	if version != model.Version || !enabled {
		return result, platform.NewError(platform.CodeStaleResult, false, "诊断模型在批准期间已变化")
	}
	provider, err := ReadDispatchProvider(tx, op, input.ProviderId)
	if err != nil {
		return result, err
	}
	if !provider.Enabled && input.CredentialVersion == nil {
		return result, platform.NewError(platform.CodeDependencyUnavailable, false, "诊断渠道尚未启用或没有真实凭据")
	}
	provider.CredentialVersion, err = gatewayruntime.SelectProviderCredential(tx, op, provider.ProviderId, input.CredentialVersion, false)
	if err != nil {
		return result, err
	}
	request := gen.CreateInvocationInput{IdempotencyKey: input.IdempotencyKey, Messages: []gen.GatewayMessage{}, Texts: []string{}, CandidateIds: []string{}}
	// 一个供应方可同时挂对话和向量模型（向量走 /embeddings），按模型能力选探测方式。
	adapter := string(provider.Adapter)
	if slices.Contains(model.Capabilities, "embedding") {
		adapter = "openai_embeddings"
	}
	switch adapter {
	case "openai_embeddings", "gemini_embeddings":
		request.Capability = "embedding"
		request.Texts = []string{"OK"}
	case "rerank":
		request.Capability = "rerank"
		query := "OK"
		request.Query = &query
		request.Texts = []string{"OK"}
		request.CandidateIds = []string{"probe"}
	default:
		request.Capability = "chat"
		if !slices.Contains(model.Capabilities, "chat") && slices.Contains(model.Capabilities, "decision") {
			// 决策模型不生成文本：用一道是非题探测连接。
			request.Capability = "decision"
			request.Decision = &gen.DecisionRequest{State: "OK", Questions: map[string]gen.DecisionQuestion{"ok": {Type: "noul", Instructions: "Does the state say OK?"}}}
			break
		}
		if !slices.Contains(model.Capabilities, "chat") && slices.Contains(model.Capabilities, "translation") {
			request.Capability = "translation"
		}
		request.MaximumOutputTokens = 16
		request.Messages = []gen.GatewayMessage{{Role: "user", Content: "OK"}}
	}
	if !slices.Contains(model.Capabilities, string(request.Capability)) {
		return result, platform.NewError(platform.CodeUnsupportedCapability, false, "所选模型没有诊断适配器需要的明确能力")
	}
	deadline, err := platform.ParseTimestamp(op.Deadline)
	if err != nil {
		return result, err
	}
	now := time.Now().UTC()
	if bound := now.Add(30 * time.Second); deadline.After(bound) {
		deadline = bound
	}
	op.Deadline = deadline.Format(time.RFC3339Nano)
	// 内部诊断请求没有AI task/profile/QA许可；其原始JSON及显式策略都被原executionHash覆盖。
	requestRaw, _ := platform.CanonicalJSON(struct {
		IdempotencyKey      string               `json:"idempotencyKey"`
		Capability          string               `json:"capability"`
		Messages            []gen.GatewayMessage `json:"messages"`
		Texts               []string             `json:"texts"`
		Candidates          []string             `json:"candidateIds"`
		Query               *string              `json:"query,omitempty"`
		MaximumOutputTokens int                  `json:"maximumOutputTokens"`
		Decision            *gen.DecisionRequest `json:"decision,omitempty"`
	}{input.IdempotencyKey, string(request.Capability), request.Messages, request.Texts, request.CandidateIds, request.Query, request.MaximumOutputTokens, request.Decision})
	policy := gatewayruntime.ProbePolicy{Kind: "admin-probe", SchemaVersion: 1, ApprovedBy: op.Actor.SubjectID, PermissionRevision: int64(op.Actor.PermissionRevision)}
	policyRaw, _ := platform.CanonicalJSON(policy)
	id := platform.NewIdentifier()
	fixed := gatewayruntime.FixedRoute{Version: "admin-probe-v1", Candidates: []gatewayruntime.FixedCandidate{{Model: model, Provider: provider, CredentialVersion: provider.CredentialVersion, Price: price}}, RequiredCapabilities: []string{string(request.Capability)}, AssetVersions: map[string]int{}, Fallback: false}
	routeRaw, _ := platform.CanonicalJSON(fixed)
	record := gatewayruntime.InvocationRecord{Invocation: gen.Invocation{InvocationId: id, RootOperationId: op.RootOperationID, CostClass: gen.CostClass(op.CostClass), State: "accepted", Deadline: deadline, PriceSnapshotId: price.PriceSnapshotId, Attempts: []gen.Attempt{}}, Request: request, Operation: op, Route: routeRaw, Probe: &policy, CreatedNS: now.UnixNano()}
	if _, err = tx.Tx.ExecContext(tx.Context, `INSERT INTO connection_probes(invocation_id,provider_id,model_id,data_epoch,created_ns) VALUES(?,?,?,?,?)`, id, input.ProviderId, input.ModelId, op.DataEpoch, record.CreatedNS); err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	accepted, err := AcceptPreparedInvocation(ctx, op, tx, record, fixed, requestRaw, policyRaw, "model-gateway.CreateConnectionProbe", input.IdempotencyKey, canonical, options)
	if err != nil {
		return result, err
	}
	result.Invocation = accepted.Invocation
	return result, nil
}

// ReleaseUnacceptedAttempt只凭未派发或持久明确未接收证明释放，不凭超时推零。
func ReleaseUnacceptedAttempt(ctx context.Context, op OperationContext, invocationID, attemptID string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, invocationID))
	attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, attemptID))
	try.RejectIf(attempt.Attempt.InvocationId != invocationID, platform.CodeForbidden, false, "未收费证明不属于本调用")
	if attempt.DispatchedNS > 0 {
		evidence := try.Value(ReadAttemptEvidence(tx, attemptID))
		try.RejectIf(evidence.AcceptanceProof != "not_accepted", platform.CodeConflict, false, "供应方接收未知不能释放held")
	}
	reservation := try.Value(billing.ReadReservation(tx, attempt.Attempt.ReservationId))
	if reservation.State != "held" {
		return nil
	}
	var zero any
	if reservation.PricingKnown {
		zero = 0
	}
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE reservations SET state='released',held_micro_usd=?,version=version+1 WHERE reservation_id=?`, zero, reservation.ReservationId); err != nil {
		return gatewayruntime.ExecutionStorageError(err)
	}
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE fee_commitments SET state='released',amount_micro_usd=0,pricing_known=1 WHERE reservation_id=?`, reservation.ReservationId); err != nil {
		return gatewayruntime.ExecutionStorageError(err)
	}
	attempt.Attempt.State = gen.AttemptState("failed")
	try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
	for i := range record.Invocation.Attempts {
		if record.Invocation.Attempts[i].AttemptId == attemptID {
			record.Invocation.Attempts[i] = attempt.Attempt
		}
	}
	try.Check(gatewayruntime.SaveInvocationRecord(tx, record))
	return tx.Commit()
}
func FinishCancelledInvocation(ctx context.Context, op OperationContext, record gatewayruntime.InvocationRecord) (_ string, caught error) {
	defer try.Return(&caught)
	if record.ActiveAttemptID != "" {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		attempt := try.Value(ReadExecutionAttempt(work, op, record.ActiveAttemptID))
		if attempt.DispatchedNS == 0 {
			try.Check(ReleaseUnacceptedAttempt(ctx, op, record.Invocation.InvocationId, attempt.Attempt.AttemptId))
		} else {
			tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
			reservation, err := billing.ReadReservation(tx, attempt.Attempt.ReservationId)
			tx.Close()
			try.Check(err)
			if reservation.State == "held" {
				if _, err := billing.MarkUnknownCharge(ctx, op, billing.MarkUnknownChargeInput{InvocationID: record.Invocation.InvocationId, AttemptID: attempt.Attempt.AttemptId, Reason: "cancel_after_dispatch", ProviderRequestID: attempt.Attempt.ProviderRequestId}); err != nil {
					return "", err
				}
			}
		}
	}
	try.Check(FinishInvocation(ctx, op, record.Invocation.InvocationId, "cancelled", platform.CodeCancelled))
	return "cancelled", nil
}
func FinishInvocation(ctx context.Context, op OperationContext, id, state, code string) error {
	return finishInvocation(ctx, op, id, state, code, nil)
}

func finishInvocationAfterError(ctx context.Context, op OperationContext, id, state string, cause error) error {
	var message *string
	var failure *platform.Error
	if errors.As(cause, &failure) && failure.Code == platform.CodeRateLimited {
		message = &failure.Message
	}
	return finishInvocation(ctx, op, id, state, ErrorCode(cause), message)
}

func finishInvocation(ctx context.Context, op OperationContext, id, state, code string, rateLimitMessage *string) (caught error) {
	defer try.Return(&caught)
	if os.Getenv("NW_DEBUG") != "" && state != "succeeded" {
		fmt.Fprintf(os.Stderr, "调用结束 invocation=%s 状态=%s 错误码=%s\n%s\n", id, state, code, debugStack())
	}
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, id))
	if record.Invocation.State == "succeeded" || record.Invocation.State == "cancelled" || record.Invocation.State == "failed" || record.Invocation.State == "reconciled" {
		return nil
	}
	if record.CancelRequested {
		state = "cancelled"
		code = platform.CodeCancelled
		rateLimitMessage = nil
	}
	if record.ActiveAttemptID != "" {
		attempt := try.Value(gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID))
		if state == "succeeded" {
			evidence := try.Value(ReadAttemptEvidence(tx, attempt.Attempt.AttemptId))
			try.RejectIf(!evidence.Completed || evidence.Code != "" || record.Invocation.ResultAttemptId == nil || *record.Invocation.ResultAttemptId != attempt.Attempt.AttemptId, platform.CodeIntegrityError, false, "未完成校验的供应方结果不能成功交付")
		}
		if attempt.Attempt.State != "charge_unknown" && attempt.Attempt.State != "reconciled" {
			if state == "succeeded" {
				attempt.Attempt.State = gen.AttemptState("succeeded")
			} else {
				attempt.Attempt.State = gen.AttemptState("failed")
			}
			try.Check(gatewayruntime.SaveAttemptRecord(tx, attempt))
			for i := range record.Invocation.Attempts {
				if record.Invocation.Attempts[i].AttemptId == attempt.Attempt.AttemptId {
					record.Invocation.Attempts[i] = attempt.Attempt
				}
			}
		}
	}
	record.Invocation.State = gen.InvocationState(state)
	record.Invocation.RateLimitMessage = rateLimitMessage
	record.TerminalNS = time.Now().UnixNano()
	record.LeaseID = ""
	record.LeaseUntilNS = 0
	event := gatewayruntime.StreamEvent{Event: "error", Invocation: &record.Invocation, Code: Nonempty(code)}
	if state == "succeeded" {
		event.Event = "completed"
		event.Code = nil
		event.Output = record.Output
	} else if state == "cancelled" {
		event.Event = "cancelled"
	}
	try.Check(gatewayruntime.SaveInvocationEvent(tx, &record, event))
	try.Check(gatewayruntime.ReleaseResolvedReferences(tx, record))
	return tx.Commit()
}

// FinishInterruptedInvocation在本地IO失败后仅收敛已持久派发事实，不重发供应方请求。
func FinishInterruptedInvocation(ctx context.Context, op OperationContext, id, state, code string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginFinalization(ctx, op))
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, id)
	if err != nil {
		tx.Close()
		return err
	}
	var attempt gatewayruntime.AttemptRecord
	var held bool
	if record.ActiveAttemptID != "" {
		attempt, err = gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID)
		if err == nil {
			reservation, readErr := billing.ReadReservation(tx, attempt.Attempt.ReservationId)
			err = readErr
			held = reservation.State == "held"
		}
	}
	tx.Close()
	try.Check(err)
	if record.ActiveAttemptID != "" && held {
		if attempt.DispatchedNS == 0 {
			try.Check(ReleaseUnacceptedAttempt(ctx, op, id, attempt.Attempt.AttemptId))
		} else {
			if _, err := billing.MarkUnknownCharge(ctx, op, billing.MarkUnknownChargeInput{InvocationID: id, AttemptID: attempt.Attempt.AttemptId, Reason: "local_evidence_unavailable", ProviderRequestID: attempt.Attempt.ProviderRequestId}); err != nil {
				return err
			}
			state = "charge_unknown"
		}
	}
	return FinishInvocation(ctx, op, id, state, code)
}

func debugStack() string {
	if os.Getenv("NW_DEBUG_STACK") == "" {
		return ""
	}
	return string(debug.Stack())
}

func debugErr(err error) {
	if os.Getenv("NW_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "调用失败原因：%v\n", err)
	}
}
