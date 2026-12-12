// Package modelclient只用原键观察真实模型事实，不重放付费或伪造历史事件。
package modelclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

const (
	maxEvents        = 4096
	resumeRetryPause = time.Second
	cancelBudget     = 5 * time.Second
	maxIdempotency   = 256
)

func InvokeModel(ctx context.Context, client platform.GatewayClient, op platform.OperationContext, input platform.InvokeModelRequest) (platform.InvokeModelOutcome, error) {
	outcome := platform.InvokeModelOutcome{Events: []platform.StreamEvent{}}
	if client == nil || input.IDempotencyKey == "" || len(input.IDempotencyKey) > maxIdempotency {
		return outcome, platform.NewError(platform.CodeValidation, false, "模型调用请求不完整")
	}
	lookup, ok := client.(platform.InvocationLookupReader)
	if !ok {
		return outcome, platform.NewError(platform.CodeUnsupportedCapability, false, "模型客户端缺原键只读查找，禁止盲目重新创建")
	}
	current, ok := client.(platform.CurrentInvocationReader)
	if !ok {
		return outcome, platform.NewError(platform.CodeUnsupportedCapability, false, "模型客户端缺当前结果权威读取")
	}
	original := platform.WithOperationContext(ctx, op)
	paid, cancelPaid, err := bindDeadline(original, op)
	if err != nil {
		return outcome, err
	}
	defer cancelPaid()
	read, cancelRead := gatewayReadContext(original, op)
	snapshot, lookupErr := lookup.LookupInference(read, input.IDempotencyKey, input.Request)
	cancelRead()
	if lookupErr == nil {
		outcome.InvocationID = snapshot.Invocation.InvocationID
		outcome.CurrentSnapshot = &snapshot
	} else {
		var problem *platform.Error
		if !errors.As(lookupErr, &problem) || problem.Code != platform.CodeInvocationNotAccepted {
			return outcome, lookupErr
		}
		if err = paid.Err(); err != nil {
			return outcome, platform.NormalizeIOError(err, platform.CodeDeadlineExceeded, false, "原付费截止已到或调用已取消，未创建新模型调用")
		}
		invocation, createErr := client.CreateInference(paid, input.IDempotencyKey, input.Request)
		if createErr != nil {
			// 传输失败可能发生在真实接受之后；只查同原输入/原键，不再次Create。
			read, cancelRead = gatewayReadContext(original, op)
			snapshot, lookupErr = lookup.LookupInference(read, input.IDempotencyKey, input.Request)
			cancelRead()
			if lookupErr != nil {
				var failure *platform.Error
				if !errors.As(lookupErr, &failure) || failure.Code != platform.CodeInvocationNotAccepted {
					return outcome, lookupErr
				}
				return outcome, createErr
			}
			outcome.InvocationID = snapshot.Invocation.InvocationID
			outcome.CurrentSnapshot = &snapshot
		} else {
			outcome.InvocationID = invocation.InvocationID
			outcome.CurrentSnapshot = &platform.GatewayInvocationSnapshot{Invocation: invocation}
			if err = readCurrentGatewaySnapshot(original, current, op, &outcome); err != nil {
				return outcome, err
			}
		}
	}
	if input.OnAccepted != nil {
		if err = input.OnAccepted(outcome.InvocationID); err != nil {
			_ = cancelCall(original, client, outcome.InvocationID, input.IDempotencyKey)
			return outcome, err
		}
	}
	var lastSequence int64
	for {
		complete, err := finishKnownGatewaySnapshot(&outcome, lastSequence)
		if err != nil {
			return outcome, err
		}
		if complete {
			return outcome, nil
		}
		if err = paid.Err(); err != nil {
			_ = cancelCall(original, client, outcome.InvocationID, input.IDempotencyKey)
			_ = readCurrentGatewaySnapshot(original, current, op, &outcome)
			return outcome, platform.NormalizeIOError(err, platform.CodeCancelled, false, "模型原调用已取消或到达截止，保留已接受事实")
		}
		stream, streamErr := client.ResumeInference(paid, outcome.InvocationID, lastSequence)
		terminal := false
		if streamErr == nil {
			terminal, streamErr = drain(paid, client, stream, input, &outcome, &lastSequence)
			_ = stream.Close()
		}
		// 历史终态和EOF都不足以覆盖后来对账或完整结果，必须读当前权威。
		if err = readCurrentGatewaySnapshot(original, current, op, &outcome); err != nil {
			return outcome, err
		}
		// 调用方取消或到截止时流读取先报错返回：先取消原调用，不留下继续生成、继续计费的模型调用。
		if err = paid.Err(); err != nil {
			if complete, _ := finishKnownGatewaySnapshot(&outcome, lastSequence); !complete {
				_ = cancelCall(original, client, outcome.InvocationID, input.IDempotencyKey)
				_ = readCurrentGatewaySnapshot(original, current, op, &outcome)
			}
			return outcome, platform.NormalizeIOError(err, platform.CodeCancelled, false, "模型原调用已取消或到达截止，保留已接受事实")
		}
		if terminal && streamErr == nil {
			if err = notifyCurrentModelTerminal(input, outcome); err != nil {
				_ = cancelCall(original, client, outcome.InvocationID, input.IDempotencyKey)
				_ = readCurrentGatewaySnapshot(original, current, op, &outcome)
				return outcome, err
			}
		}
		var problem *platform.Error
		if streamErr != nil && errors.As(streamErr, &problem) && !problem.Retryable {
			return outcome, streamErr
		}
		if terminal && streamErr != nil && !errors.Is(streamErr, io.EOF) {
			return outcome, streamErr
		}
		complete, err = finishKnownGatewaySnapshot(&outcome, lastSequence)
		if err != nil {
			return outcome, err
		}
		if complete {
			return outcome, nil
		}
		if !modelInvokeSleep(paid, resumeRetryPause) {
			continue
		}
	}
}

// gatewayReadContext只给原根的只读观察/取消新的短RPC截止，不更改原业务op或付费请求。
func gatewayReadContext(ctx context.Context, op platform.OperationContext) (context.Context, context.CancelFunc) {
	work, cancel := context.WithTimeout(context.WithoutCancel(platform.WithPortalProof(ctx, "")), cancelBudget)
	deadline, _ := work.Deadline()
	op.Deadline = deadline.UTC().Format(time.RFC3339Nano)
	op.OperationID = platform.NewIdentifier()
	return platform.WithOperationContext(work, op), cancel
}
func readCurrentGatewaySnapshot(ctx context.Context, client platform.CurrentInvocationReader, op platform.OperationContext, outcome *platform.InvokeModelOutcome) (caught error) {
	defer try.Return(&caught)
	read, cancel := gatewayReadContext(ctx, op)
	defer cancel()
	snapshot, err := client.GetInference(read, outcome.InvocationID)
	if err != nil {
		var problem *platform.Error
		try.RejectIf(errors.As(err, &problem) && problem.Code == platform.CodeNotFound, platform.CodeIntegrityError, false, "已接受调用的当前权威记录缺失，禁止重新付费")
		return err
	}
	try.RejectIf(snapshot.Invocation.InvocationID != outcome.InvocationID, platform.CodeIntegrityError, false, "当前模型读取更换了原调用ID")
	outcome.CurrentSnapshot = &snapshot
	return nil
}
func finishKnownGatewaySnapshot(outcome *platform.InvokeModelOutcome, lastSequence int64) (bool, error) {
	if outcome.CurrentSnapshot == nil {
		return false, nil
	}
	snapshot := outcome.CurrentSnapshot
	if snapshot.Output != nil {
		outcome.State = "completed"
		return true, nil
	}
	state, terminal := terminalOf(snapshot.Invocation.State)
	if !terminal {
		return false, nil
	}
	if state != "completed" && snapshot.Invocation.ResultAttemptID == nil {
		outcome.State = state
		return true, nil
	}
	if lastSequence < snapshot.Invocation.LastSequence {
		return false, nil
	}
	// 兼容旧完整文本只有原持久SSE的情况，仍不伪造CurrentSnapshot.Output。
	for i := len(outcome.Events) - 1; i >= 0; i-- {
		event := outcome.Events[i]
		if event.Event != platform.StreamCompleted {
			continue
		}
		if event.Invocation != nil && event.Invocation.ResultAttemptID != nil && snapshot.Invocation.ResultAttemptID != nil && *event.Invocation.ResultAttemptID != *snapshot.Invocation.ResultAttemptID {
			continue
		}
		outcome.State = "completed"
		return true, nil
	}
	return false, platform.NewError(platform.CodeIntegrityError, false, "原终态缺完整输出或已登记持久完成事实，不能重派补算")
}
func modelEventTerminal(event platform.StreamEvent) bool {
	if event.Invocation != nil {
		if _, terminal := terminalOf(event.Invocation.State); terminal {
			return true
		}
	}
	return event.Event == platform.StreamCompleted || event.Event == platform.StreamError || event.Event == platform.StreamCancelled
}

// notifyCurrentModelTerminal只回调仍与当前事实相容的真实终态，旧错误仍原样保留Events。
func notifyCurrentModelTerminal(input platform.InvokeModelRequest, outcome platform.InvokeModelOutcome) error {
	if !input.Stream || input.OnEvent == nil || len(outcome.Events) == 0 || outcome.CurrentSnapshot == nil {
		return nil
	}
	event := outcome.Events[len(outcome.Events)-1]
	snapshot := outcome.CurrentSnapshot
	compatible := false
	switch event.Event {
	case platform.StreamCompleted:
		compatible = snapshot.Output != nil || snapshot.Invocation.State == platform.InvocationSucceeded || snapshot.Invocation.ResultAttemptID != nil
	case platform.StreamError:
		compatible = snapshot.Output == nil && snapshot.Invocation.ResultAttemptID == nil && (snapshot.Invocation.State == platform.InvocationFailed || snapshot.Invocation.State == platform.InvocationChargeUnknown || snapshot.Invocation.State == "reconciled")
	case platform.StreamCancelled:
		compatible = snapshot.Output == nil && snapshot.Invocation.ResultAttemptID == nil && snapshot.Invocation.State == platform.InvocationCancelled
	default:
		compatible = event.Invocation != nil && event.Invocation.State == snapshot.Invocation.State
	}
	if compatible && event.Invocation != nil && event.Invocation.ResultAttemptID != nil && snapshot.Invocation.ResultAttemptID != nil && *event.Invocation.ResultAttemptID != *snapshot.Invocation.ResultAttemptID {
		compatible = false
	}
	if compatible {
		if err := input.OnEvent(event); err != nil {
			return platform.NewError(platform.CodeCancelled, false, "调用方中止模型事件回调")
		}
	}
	return nil
}
func drain(ctx context.Context, client platform.GatewayClient, stream platform.ModelEventStream, input platform.InvokeModelRequest, outcome *platform.InvokeModelOutcome, lastSequence *int64) (bool, error) {
	for {
		event, err := stream.Next(ctx)
		if err != nil {
			return false, err
		}
		if event.Sequence <= *lastSequence {
			continue
		}
		if event.Sequence != *lastSequence+1 {
			return true, platform.NewError(platform.CodeIntegrityError, false, "模型持久事件序号缺失，不能拼接不完整结果")
		}
		if len(outcome.Events) >= maxEvents {
			_ = cancelCall(ctx, client, outcome.InvocationID, input.IDempotencyKey)
			return true, platform.NewError(platform.CodeBudgetExceeded, false, "模型持久结果超过读取事件上限")
		}
		*lastSequence = event.Sequence
		outcome.Events = append(outcome.Events, event)
		if modelEventTerminal(event) {
			return true, nil
		}
		if input.Stream && input.OnEvent != nil {
			if err = input.OnEvent(event); err != nil {
				_ = cancelCall(ctx, client, outcome.InvocationID, input.IDempotencyKey)
				return true, platform.NewError(platform.CodeCancelled, false, "调用方中止模型事件回调")
			}
		}
	}
}
func terminalOf(state string) (string, bool) {
	switch state {
	case platform.InvocationSucceeded:
		return "completed", true
	case platform.InvocationFailed, "reconciled":
		return "failed", true
	case platform.InvocationCancelled:
		return "cancelled", true
	case platform.InvocationChargeUnknown:
		return "charge_unknown", true
	}
	return "", false
}
func cancelCall(ctx context.Context, client platform.GatewayClient, invocationID platform.Identifier, idempotencyKey string) error {
	op, ok := platform.OperationContextFrom(ctx)
	if !ok {
		return platform.NewError(platform.CodeDependencyUnavailable, false, "取消原模型调用缺可信根")
	}
	work, cancel := gatewayReadContext(ctx, op)
	defer cancel()
	return client.CancelInference(work, idempotencyKey+":cancel", invocationID, "调用方取消或截止")
}
func bindDeadline(ctx context.Context, op platform.OperationContext) (context.Context, context.CancelFunc, error) {
	deadline, err := platform.ParseTimestamp(op.Deadline)
	if err != nil {
		return nil, nil, platform.NewError(platform.CodeIntegrityError, false, "原模型付费截止不合法")
	}
	work, cancel := context.WithDeadline(ctx, deadline)
	return work, cancel, nil
}
func modelInvokeSleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// ObserveInvocation仅观察原已知调用，供owner锁外恢复查询；没有Create或Cancel分支。
func ObserveInvocation(ctx context.Context, client platform.GatewayClient, op platform.OperationContext, invocationID platform.Identifier) (_ platform.GatewayInvocationSnapshot, caught error) {
	defer try.Return(&caught)
	reader, ok := client.(platform.CurrentInvocationReader)
	try.RejectIf(!ok, platform.CodeUnsupportedCapability, false, "模型客户端缺当前权威只读能力")
	try.RejectIf(invocationID == "", platform.CodeValidation, false, "原调用ID缺失")
	outcome := platform.InvokeModelOutcome{InvocationID: invocationID}
	try.Check(readCurrentGatewaySnapshot(ctx, reader, op, &outcome))
	return *outcome.CurrentSnapshot, nil
}

// LookupModelInvocation仅按原完整请求和原键只读查找，原付费截止有效也不会Create。
func LookupModelInvocation(ctx context.Context, client platform.GatewayClient, op platform.OperationContext, input platform.InvokeModelRequest) (_ platform.GatewayInvocationSnapshot, caught error) {
	defer try.Return(&caught)
	reader, ok := client.(platform.InvocationLookupReader)
	try.RejectIf(!ok, platform.CodeUnsupportedCapability, false, "模型客户端缺原键只读查找能力")
	try.RejectIf(input.IDempotencyKey == "" || len(input.IDempotencyKey) > maxIdempotency, platform.CodeValidation, false, "模型原键查找请求不完整")
	read, cancel := gatewayReadContext(ctx, op)
	defer cancel()
	return reader.LookupInference(read, input.IDempotencyKey, input.Request)
}

// RawGatewayClient 是生成客户端的 HTTP 端口；签名由其传输层负责。
type RawGatewayClient interface {
	CreateInference(context.Context, any) (json.RawMessage, error)
	CancelInference(context.Context, string, any) (json.RawMessage, error)
	ResumeInference(context.Context, string, string, ...url.Values) (platform.ModelEventStream, error)
}

// 兼容窄读接口，不要求旧RawGatewayClient实现新方法。
type RawCurrentGatewayClient interface {
	ReadInference(context.Context, string) (json.RawMessage, error)
}
type RawLookupGatewayClient interface {
	LookupInference(context.Context, any) (json.RawMessage, error)
}

type GatewayResponseValidators = map[string]func(json.RawMessage) error

type gatewayClient struct {
	raw        RawGatewayClient
	validators GatewayResponseValidators
}
type validatedModelStream struct {
	source platform.ModelEventStream
	raw    interface {
		NextRaw(context.Context) (json.RawMessage, error)
	}
	validate     func(json.RawMessage) error
	invocationID string
}

// NewGatewayClient统一适配生成端口，要求五个生产方严格响应校验器。
func NewGatewayClient(raw RawGatewayClient, validators GatewayResponseValidators) (_ platform.GatewayClient, caught error) {
	defer try.Return(&caught)
	try.RejectIf(raw == nil, platform.CodeValidation, false, "模型网关HTTP客户端缺失")
	copied := GatewayResponseValidators{}
	for _, name := range []string{"CreateInvocationResult", "CancelInvocationResult", "StreamEvent", "GetInvocationResult", "LookupInvocationResult"} {
		try.RejectIf(validators[name] == nil, platform.CodeValidation, false, "模型网关响应校验器缺失")
		copied[name] = validators[name]
	}
	return &gatewayClient{raw: raw, validators: copied}, nil
}

func (c *gatewayClient) decodeInvocation(name string, raw json.RawMessage) (platform.Invocation, error) {
	var result struct {
		Invocation platform.Invocation `json:"invocation"`
	}
	if !utf8.Valid(raw) || c.validators[name](raw) != nil || json.Unmarshal(raw, &result) != nil {
		return platform.Invocation{}, platform.NewError(platform.CodeIntegrityError, false, "模型网关成功响应不符合合同")
	}
	return result.Invocation, nil
}

func (c *gatewayClient) CreateInference(ctx context.Context, key string, input platform.CreateInvocationInput) (_ platform.Invocation, caught error) {
	defer try.Return(&caught)
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "模型调用缺可信操作上下文")
	input, err := normalizeGatewayInput(key, input)
	try.Check(err)
	raw, err := c.raw.CreateInference(ctx, input)
	try.Check(err)
	invocation, err := c.decodeInvocation("CreateInvocationResult", raw)
	try.Check(err)
	try.RejectIf(invocation.RootOperationID != op.RootOperationID || invocation.CostClass != op.CostClass, platform.CodeIntegrityError, false, "模型调用根操作或费用归属不匹配")
	return invocation, nil
}

func (c *gatewayClient) CancelInference(ctx context.Context, key, id, reason string) (caught error) {
	defer try.Return(&caught)
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "模型取消缺原可信操作")
	// 此生产方RequestBody明确包含invocationId及幂等键，与路径必须一致。
	raw := try.Value(c.raw.CancelInference(ctx, id, struct {
		InvocationID string `json:"invocationId"`
		Reason       string `json:"reason"`
		Key          string `json:"idempotencyKey"`
	}{id, reason, key}))
	invocation := try.Value(c.decodeInvocation("CancelInvocationResult", raw))
	try.RejectIf(invocation.InvocationID != id || invocation.RootOperationID != op.RootOperationID || invocation.CostClass != op.CostClass, platform.CodeIntegrityError, false, "模型取消回执对象不匹配")
	return nil
}

func (c *gatewayClient) ResumeInference(ctx context.Context, id string, after int64) (platform.ModelEventStream, error) {
	source, err := c.raw.ResumeInference(ctx, id, "", url.Values{"afterSequence": {strconv.FormatInt(after, 10)}, "limit": {"100"}})
	if err != nil {
		return nil, err
	}
	raw, ok := source.(interface {
		NextRaw(context.Context) (json.RawMessage, error)
	})
	if !ok {
		_ = source.Close()
		return nil, platform.NewError(platform.CodeUnsupportedCapability, false, "模型流缺原始严格校验端口")
	}
	return &validatedModelStream{source: source, raw: raw, validate: c.validators["StreamEvent"], invocationID: id}, nil
}

func (s *validatedModelStream) Next(ctx context.Context) (_ platform.StreamEvent, caught error) {
	defer try.Return(&caught)
	raw := try.Value(s.raw.NextRaw(ctx))
	var event platform.StreamEvent
	try.RejectIf(!utf8.Valid(raw) || s.validate(raw) != nil || json.Unmarshal(raw, &event) != nil, platform.CodeIntegrityError, false, "模型事件不符合生产方合同")
	try.RejectIf(event.Invocation != nil && event.Invocation.InvocationID != s.invocationID, platform.CodeIntegrityError, false, "模型事件对象不匹配")
	try.RejectIf(event.Output != nil && event.Event != platform.StreamCompleted, platform.CodeIntegrityError, false, "结构化模型结果不在完成事件中")
	try.Check(validateModelOutput(event.Output))
	return event, nil
}
func (s *validatedModelStream) Close() error { return s.source.Close() }

func (s *validatedModelStream) LastID() string { return s.source.LastID() }

func validateModelOutput(output *platform.ModelOutput) (caught error) {
	defer try.Return(&caught)
	if output != nil {
		switch output.Capability {
		case "chat", "vision", "translation":
			try.RejectIf(output.Text == nil || !utf8.ValidString(*output.Text) || len(*output.Text) > 64<<10 || output.EmbeddingSpace != nil || len(output.Vectors) > 0 || len(output.CandidateIDs) > 0, platform.CodeIntegrityError, false, "文本结果缺失、超UTF8预算或混入结构化数据")
			try.Check(platform.ValidateToolCalls(output.ToolCalls))
			try.RejectIf(len(output.ToolCalls) > 0 && output.FinishReason != "tool_calls", platform.CodeIntegrityError, false, "工具调用缺少完整结束证明")
		case "embedding":
			try.RejectIf(output.Text != nil || output.EmbeddingSpace == nil || output.EmbeddingSpace.Dimensions < 1 || len(output.CandidateIDs) > 0, platform.CodeIntegrityError, false, "向量结果空间缺失或包含混合结果")
			for _, vector := range output.Vectors {
				try.RejectIf(int64(len(vector)) != output.EmbeddingSpace.Dimensions, platform.CodeIntegrityError, false, "向量维度与空间不一致")
				for _, v := range vector {
					try.RejectIf(math.IsInf(v, 0) || math.IsNaN(v), platform.CodeIntegrityError, false, "向量包含非有限值")
				}
			}
		case "rerank":
			try.RejectIf(output.Text != nil || output.EmbeddingSpace != nil || len(output.Vectors) > 0, platform.CodeIntegrityError, false, "重排结果包含向量数据")
		case "decision":
			try.RejectIf(len(output.Decision) == 0 || output.Text != nil || output.EmbeddingSpace != nil || len(output.Vectors) > 0 || len(output.CandidateIDs) > 0, platform.CodeIntegrityError, false, "决策结果缺失或混入其他结果")
		default:
			return platform.NewError(platform.CodeUnsupportedSchema, false, "结构化结果能力未知")
		}
	}

	return nil
}

func normalizeGatewayInput(key string, input platform.CreateInvocationInput) (platform.CreateInvocationInput, error) {
	if input.IDempotencyKey != "" && input.IDempotencyKey != key {
		return input, platform.NewError(platform.CodeConflict, false, "模型原请求键与调用步骤键不一致")
	}
	input.IDempotencyKey = key
	if input.Messages == nil {
		input.Messages = []platform.GatewayMessage{}
	}
	if input.Texts == nil {
		input.Texts = []string{}
	}
	if input.CandidateIDs == nil {
		input.CandidateIDs = []platform.Identifier{}
	}
	return input, nil
}
func (c *gatewayClient) decodeGatewaySnapshot(name string, raw json.RawMessage) (_ platform.GatewayInvocationSnapshot, caught error) {
	defer try.Return(&caught)
	var result platform.GatewayInvocationSnapshot
	if !utf8.Valid(raw) || c.validators[name](raw) != nil || json.Unmarshal(raw, &result) != nil {
		return result, platform.NewError(platform.CodeIntegrityError, false, "模型当前权威响应不符合生产方合同")
	}
	try.Check(validateModelOutput(result.Output))
	if result.Output != nil {
		try.RejectIf(result.Invocation.ResultAttemptID == nil, platform.CodeIntegrityError, false, "真实输出缺winning attempt来源")
		found := false
		for _, attempt := range result.Invocation.Attempts {
			if attempt.AttemptID == *result.Invocation.ResultAttemptID && attempt.InvocationID == result.Invocation.InvocationID {
				found = true
			}
		}
		try.RejectIf(!found, platform.CodeIntegrityError, false, "真实输出winning来源不属于当前调用")
	}
	return result, nil
}
func (c *gatewayClient) LookupInference(ctx context.Context, key string, input platform.CreateInvocationInput) (_ platform.GatewayInvocationSnapshot, caught error) {
	defer try.Return(&caught)
	rawClient, ok := c.raw.(RawLookupGatewayClient)
	try.RejectIf(!ok, platform.CodeUnsupportedCapability, false, "模型客户端缺原键只读查找能力")
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "模型查找缺原可信操作")
	input, err := normalizeGatewayInput(key, input)
	try.Check(err)
	raw, err := rawClient.LookupInference(ctx, input)
	try.Check(err)
	snapshot, err := c.decodeGatewaySnapshot("LookupInvocationResult", raw)
	if err != nil {
		return snapshot, err
	}
	try.RejectIf(snapshot.Invocation.RootOperationID != op.RootOperationID || snapshot.Invocation.CostClass != op.CostClass || (snapshot.Output != nil && snapshot.Output.Capability != input.Capability), platform.CodeIntegrityError, false, "模型原键查找的根/费用/结果能力不匹配")
	return snapshot, nil
}
func (c *gatewayClient) GetInference(ctx context.Context, id string) (_ platform.GatewayInvocationSnapshot, caught error) {
	defer try.Return(&caught)
	rawClient, ok := c.raw.(RawCurrentGatewayClient)
	try.RejectIf(!ok, platform.CodeUnsupportedCapability, false, "模型客户端缺当前权威只读能力")
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "模型当前读取缺原可信操作")
	raw := try.Value(rawClient.ReadInference(ctx, id))
	snapshot, err := c.decodeGatewaySnapshot("GetInvocationResult", raw)
	if err != nil {
		return snapshot, err
	}
	try.RejectIf(snapshot.Invocation.InvocationID != id || snapshot.Invocation.RootOperationID != op.RootOperationID || snapshot.Invocation.CostClass != op.CostClass, platform.CodeIntegrityError, false, "模型当前读取的对象/原根/费用归属不匹配")
	return snapshot, nil
}
