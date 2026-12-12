package invocation

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/billing"
	"nice-wiki/modules/model-gateway/internal/catalog"
	"nice-wiki/modules/model-gateway/internal/gen"
	"nice-wiki/modules/model-gateway/internal/provider"
	"nice-wiki/modules/model-gateway/internal/routing"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

type CreateInvocationInput = gen.CreateInvocationInput
type CreateInvocationResult = gen.CreateInvocationResult

func CreateInvocation(ctx context.Context, op OperationContext, input CreateInvocationInput) (_ CreateInvocationResult, caught error) {
	defer try.Return(&caught)
	task, exists := gen.AITaskCatalog[input.TaskId]
	try.RejectIf(!exists || task.Owner != op.CallerService || op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService, platform.CodeForbidden, false, "模型任务只允许目录owner纯服务执行")
	try.RejectIf(op.CostClass != platform.CostClassQA && op.CostClass != platform.CostClassBackground && !(input.TaskId == "memory.assistant" && op.CallerService == "memory" && op.CostClass == platform.CostClassAdminProbe), platform.CodeForbidden, false, "公开模型创建仅原QA/后台或已批准memory.assistant费用链")
	try.RejectIf(input.TaskId != "localization.suggest" && input.LanguageSuggestionApprovalId != nil, platform.CodeValidation, false, "语言建议批准不能用于其他任务")
	try.Check(ValidateInvocationPayload(input))
	options := try.Value(gatewayruntime.ExecutionDependencies())
	try.RejectIf(options.SiteID == "" || op.Actor.SiteID != options.SiteID, platform.CodeForbidden, false, "新调用必须绑定当前实际站点")
	canonical := CanonicalInvocationInput(op, input)
	read := try.Value(gatewayruntime.BeginExecution(ctx, op, false))
	var result CreateInvocationResult
	replay, err := gatewayruntime.ReplayExecutionReceipt(read, op, "model-gateway.CreateInvocation", input.IdempotencyKey, canonical, &result)
	if err != nil {
		read.Close()
		return result, err
	}
	if replay {
		record, err := gatewayruntime.ReadInvocationRecord(read, op, result.Invocation.InvocationId)
		read.Close()
		if err != nil {
			return result, err
		}
		result.Invocation = record.Invocation
		if record.Invocation.State == "accepted" || record.Invocation.State == "reserved" {
			if _, err := StartAcceptedInvocation(ctx, options, record); err != nil {
				return CreateInvocationResult{}, err
			}
		}
		return result, nil
	}
	if err := RequireInvocationLookupTracking(read, op); err != nil {
		read.Close()
		return result, err
	}
	read.Close()
	if err := gatewayruntime.CheckLanguageSuggestionApproval(ctx, op, input); err != nil {
		return result, err
	}
	try.RejectIf(options.Tasks == nil, platform.CodeDependencyUnavailable, false, "模型调用任务组未装配")
	var binding *gatewayruntime.FeeScopeBinding
	if op.CostClass == platform.CostClassQA {
		if input.AdmissionPermit == nil || input.AdmissionPermit.Token == "" {
			return result, platform.NewError(platform.CodeForbidden, false, "QA模型消费缺少guard已消费签名")
		}
		verified, err := serviceauth.VerifyAdmissionPermit(options.Anchors, input.AdmissionPermit.Token)
		if err != nil {
			return result, err
		}
		raw, _ := platform.CanonicalJSON(input.AdmissionPermit)
		actual, _ := platform.CanonicalJSON(verified)
		if string(raw) != string(actual) || verified.RequestID != op.RootOperationID || verified.DataEpoch != op.DataEpoch || (verified.Action != "qa.ask" && verified.Action != "qa.followup") {
			return result, platform.NewError(platform.CodeForbidden, false, "QA原根、代际或付费动作与签名不一致")
		}
		expiry, _ := platform.ParseTimestamp(verified.ExpiresAt)
		binding = &gatewayruntime.FeeScopeBinding{RootOperationID: op.RootOperationID, AdmissionID: verified.AdmissionID, SessionBudgetScope: verified.SessionBudgetScope, NetworkBudgetScope: verified.NetworkBudgetScope, DataEpoch: op.DataEpoch, ExpiresAt: expiry}
	} else if input.AdmissionPermit != nil {
		return result, platform.NewError(platform.CodeForbidden, false, "后台费用不能冒用QA访客准入")
	}
	route, err := routing.ResolveRoute(ctx, op, routing.ResolveRouteInput{TaskId: input.TaskId, CostClass: op.CostClass})
	if err != nil {
		return result, err
	}
	if route.Resolved.Profile.ProfileId != input.ProfileId {
		return result, platform.NewError(platform.CodeStaleResult, false, "模型档位与当前任务固定路线不一致")
	}
	capability := string(input.Capability)
	if capability == "translation" {
		capability = "chat"
	}
	if !slices.Contains(route.Resolved.RequiredCapabilities, capability) {
		return result, platform.NewError(platform.CodeValidation, false, "请求能力不属于任务当前路线")
	}
	versions, err := provider.AuthorizeImages(ctx, op, input.Messages)
	if err != nil {
		return result, err
	}
	fixed := gatewayruntime.FixedRoute{Version: route.RouteVersion, Assignment: &route.Resolved.Assignment, RequiredCapabilities: route.Resolved.RequiredCapabilities, Fallback: route.Resolved.Fallback, AssetVersions: versions, Candidates: make([]gatewayruntime.FixedCandidate, 0, len(route.Candidates))}
	for index, candidate := range route.Candidates {
		if index == 0 && input.ExpectedEmbeddingSpace != nil {
			space, err := catalog.ModelEmbeddingSpace(candidate.Model)
			if err != nil {
				return result, err
			}
			expected := input.ExpectedEmbeddingSpace
			if expected.SpaceId != space.SpaceID || expected.Provider != space.Provider || expected.ModelVersion != space.ModelVersion || expected.Dimensions != space.Dimensions || expected.PreprocessingVersion != space.PreprocessingVersion {
				return result, platform.NewError(platform.CodeStaleResult, false, "接受前嵌入主模型空间与请求固定空间不一致")
			}
		}
		price, err := billing.ReadPriceSnapshot(ctx, op, candidate.Model.ModelId, time.Now().UTC(), true)
		if err != nil {
			return result, err
		}
		fixed.Candidates = append(fixed.Candidates, gatewayruntime.FixedCandidate{Model: candidate.Model, CredentialVersion: candidate.CredentialVersion, Price: price})
	}
	tx, err := gatewayruntime.BeginExecution(ctx, op, true)
	if err != nil {
		return result, err
	}
	defer tx.Close()
	replay, err = gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.CreateInvocation", input.IdempotencyKey, canonical, &result)
	if err != nil {
		return result, err
	}
	if replay {
		record, err := gatewayruntime.ReadInvocationRecord(tx, op, result.Invocation.InvocationId)
		tx.Close()
		if err != nil {
			return result, err
		}
		if record.Invocation.State == "accepted" || record.Invocation.State == "reserved" {
			if _, err := StartAcceptedInvocation(ctx, options, record); err != nil {
				return CreateInvocationResult{}, err
			}
		}
		result.Invocation = record.Invocation
		return result, nil
	}
	if err := RequireInvocationLookupTracking(tx, op); err != nil {
		return result, err
	}
	currentRoute, err := catalog.SelectCandidatesInTransaction(tx.Context, op, tx.Tx, routing.ResolveRouteInput{TaskId: input.TaskId, CostClass: op.CostClass})
	if err != nil {
		return result, err
	}
	if currentRoute.RouteVersion != route.RouteVersion || (input.ExpectedRouteVersion != nil && *input.ExpectedRouteVersion != currentRoute.RouteVersion) {
		return result, platform.NewError(platform.CodeStaleResult, false, "实际接受事务完整路线不同于原固定/批准路线")
	}
	if input.ExpectedPriceSnapshots != nil {
		expected := *input.ExpectedPriceSnapshots
		if len(expected) != len(route.Candidates) {
			return result, platform.NewError(platform.CodeStaleResult, false, "批准报价未完整覆盖实际有序候选")
		}
		seen := map[string]bool{}
		for i, item := range expected {
			if seen[item.ModelId] {
				return result, platform.NewError(platform.CodeValidation, false, "批准报价模型身份不能重复")
			}
			seen[item.ModelId] = true
			if item.ModelId != route.Candidates[i].Model.ModelId || item.PriceSnapshotId != fixed.Candidates[i].Price.PriceSnapshotId {
				return result, platform.NewError(platform.CodeStaleResult, false, "批准模型/价目与实际候选顺序不同")
			}
		}
	}
	var profileVersion, assignmentVersion int
	if err := tx.Tx.QueryRowContext(tx.Context, `SELECT version FROM profiles WHERE profile_id=? AND data_epoch=?`, route.Resolved.Profile.ProfileId, op.DataEpoch).Scan(&profileVersion); err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	if err := tx.Tx.QueryRowContext(tx.Context, `SELECT version FROM task_assignments WHERE task_id=? AND data_epoch=?`, input.TaskId, op.DataEpoch).Scan(&assignmentVersion); err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	if profileVersion != route.Resolved.Profile.Version || assignmentVersion != route.Resolved.Assignment.Version {
		return result, platform.NewError(platform.CodeStaleResult, false, "模型路线读取期间配置已变化")
	}
	for index, candidate := range route.Candidates {
		price, e := billing.ReadPriceSnapshotInTransaction(tx.Context, op, tx.Tx, candidate.Model.ModelId, time.Now().UTC(), true)
		if e != nil {
			return result, e
		}
		if price.PriceSnapshotId != fixed.Candidates[index].Price.PriceSnapshotId {
			return result, platform.NewError(platform.CodeStaleResult, false, "接受事务实际价目已变化，不能挪用旧报价")
		}
	}
	selectedKeys := make(map[string]int)
	for index, candidate := range route.Candidates {
		var modelVersion int
		if err := tx.Tx.QueryRowContext(tx.Context, `SELECT version FROM models WHERE model_id=? AND data_epoch=?`, candidate.Model.ModelId, op.DataEpoch).Scan(&modelVersion); err != nil {
			return result, gatewayruntime.ExecutionStorageError(err)
		}
		provider, err := ReadDispatchProvider(tx, op, candidate.Model.ProviderId)
		if err != nil {
			return result, err
		}
		if modelVersion != candidate.Model.Version || provider.Version != candidate.ProviderVersion || provider.CredentialVersion != candidate.CredentialVersion {
			return result, platform.NewError(platform.CodeStaleResult, false, "模型/渠道/凭据在固定路线期间变化")
		}
		if index == 0 {
			if err := ValidateInputModel(input, candidate.Model, string(provider.Adapter)); err != nil {
				return result, err
			}
		}
		keyVersion, chosen := selectedKeys[provider.ProviderId]
		if !chosen {
			keyVersion, err = gatewayruntime.SelectProviderCredential(tx, op, provider.ProviderId, nil, true)
			if err != nil {
				return result, err
			}
			selectedKeys[provider.ProviderId] = keyVersion
		}
		provider.CredentialVersion = keyVersion
		fixed.Candidates[index].CredentialVersion = keyVersion
		fixed.Candidates[index].Provider = provider
	}
	deadline, err := platform.ParseTimestamp(op.Deadline)
	if err != nil {
		return result, platform.NewError(platform.CodeIntegrityError, false, "可信原调用截止损坏")
	}
	now := time.Now().UTC()
	id := platform.NewIdentifier()
	if binding != nil {
		binding.InvocationID = id
	}
	invocation := gen.Invocation{InvocationId: id, RootOperationId: op.RootOperationID, CostClass: gen.CostClass(op.CostClass), State: gen.InvocationState("accepted"), Deadline: deadline, PriceSnapshotId: fixed.Candidates[0].Price.PriceSnapshotId, Attempts: make([]gen.Attempt, 0)}
	record := gatewayruntime.InvocationRecord{Invocation: invocation, Request: input, Operation: op, Profile: route.Resolved.Profile, Binding: binding, CreatedNS: now.UnixNano()}
	record.Route, _ = platform.CanonicalJSON(fixed)
	requestRaw, _ := platform.CanonicalJSON(input)
	profileRaw, _ := platform.CanonicalJSON(record.Profile)
	return AcceptPreparedInvocation(ctx, op, tx, record, fixed, requestRaw, profileRaw, "model-gateway.CreateInvocation", input.IdempotencyKey, canonical, options)
}

// AcceptPreparedInvocation共享已批准调用的原子接受与本进程任务启动；入口权限仍由各自调用方完成。
func AcceptPreparedInvocation(ctx context.Context, op OperationContext, tx *gatewayruntime.ExecutionTransaction, record gatewayruntime.InvocationRecord, fixed gatewayruntime.FixedRoute, requestRaw []byte, profileRaw []byte, function string, key string, canonical any, options gatewayruntime.ExecutionOptions) (_ CreateInvocationResult, caught error) {
	defer try.Return(&caught)
	for _, candidate := range fixed.Candidates {
		try.Check(gatewayruntime.CheckProviderMaterial(ctx, tx.Tx, op, candidate.Provider))
	}
	invocation := record.Invocation
	id := invocation.InvocationId
	deadline := time.Time(invocation.Deadline)
	now := time.Unix(0, record.CreatedNS).UTC()
	var result CreateInvocationResult
	raw, _ := platform.CanonicalJSON(invocation)
	operationRaw, _ := platform.CanonicalJSON(op)
	priceRaw, _ := platform.CanonicalJSON(fixed.Candidates[0].Price)
	var bindingRaw any
	if record.Binding != nil {
		bindingRaw, _ = platform.CanonicalJSON(record.Binding)
	}
	requestHash, _ := platform.CanonicalJSON(canonical)
	_, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO invocations(invocation_id,request_hash,root_operation_id,cost_class,state,deadline,price_snapshot_json,data_epoch,updated_at,owner_service,site_id,created_at,invocation_json,invocation_hash,request_json,operation_json,route_json,profile_json,fee_binding_json,active_attempt_id,created_ns,execution_hash,create_command_key) VALUES(?,?,?,?,'accepted',?,?,?,?,?,?,?,?,?,?,?,?,?,?,'',?,?,?)`, id, platform.HashBytes(requestHash), op.RootOperationID, op.CostClass, deadline.UTC().Format(time.RFC3339Nano), priceRaw, op.DataEpoch, platform.Now(), op.CallerService, op.Actor.SiteID, now.Format(time.RFC3339Nano), raw, platform.HashBytes(raw), requestRaw, operationRaw, record.Route, profileRaw, bindingRaw, record.CreatedNS, gatewayruntime.ExecutionSnapshotHash(requestRaw, operationRaw, record.Route, profileRaw, record.Binding, record.CreatedNS, op.CallerService, op.Actor.SiteID, op.DataEpoch), key)
	if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	for _, candidate := range fixed.Candidates {
		if _, err := tx.Tx.ExecContext(tx.Context, `INSERT OR IGNORE INTO route_credential_refs(invocation_id,provider_id,credential_version,data_epoch) VALUES(?,?,?,?)`, id, candidate.Provider.ProviderId, candidate.CredentialVersion, op.DataEpoch); err != nil {
			return result, gatewayruntime.ExecutionStorageError(err)
		}
		for _, ref := range candidate.Provider.ExtraHeaderSecretRefs {
			if _, err := tx.Tx.ExecContext(tx.Context, `INSERT OR IGNORE INTO route_header_refs(invocation_id,ref_id) VALUES(?,?)`, id, ref); err != nil {
				return result, gatewayruntime.ExecutionStorageError(err)
			}
		}
	}
	if err := gatewayruntime.SaveInvocationEvent(tx, &record, gatewayruntime.StreamEvent{Event: "accepted", Invocation: &record.Invocation}); err != nil {
		return result, err
	}
	payload := struct {
		ID        string `json:"invocationId"`
		Root      string `json:"rootOperationId"`
		CostClass string `json:"costClass"`
		State     string `json:"state"`
		Epoch     string `json:"dataEpoch"`
	}{id, op.RootOperationID, op.CostClass, "accepted", op.DataEpoch}
	if err := gatewayruntime.EnqueueExecutionEvent(tx, op, "invocation.accepted", id, 1, payload); err != nil {
		return result, err
	}
	result.Invocation = record.Invocation
	if err := gatewayruntime.SaveExecutionReceipt(tx, op, function, key, canonical, result); err != nil {
		return result, err
	}
	// 先取得平台任务组容量，但只有业务事务成功后才允许执行，满容量不会留下假accepted。
	ready, aborted := make(chan struct{}), make(chan struct{})
	committed := false
	defer func() {
		if !committed {
			close(aborted)
		}
	}()
	taskCtx, cancelTask := context.WithDeadline(platform.WithOperationContext(context.WithoutCancel(ctx), op), deadline)
	defer cancelTask()
	_, err = options.Tasks.Start(taskCtx, id, func(work context.Context) error {
		select {
		case <-ready:
			_, err := ExecuteInvocation(work, op, ExecuteInvocationInput{InvocationID: id})
			return err
		case <-aborted:
			return nil
		case <-work.Done():
			return nil
		}
	})
	try.Check(err)
	try.Check(tx.Commit())
	tx.Close()
	committed = true
	close(ready)
	return result, nil
}
func StartAcceptedInvocation(ctx context.Context, options gatewayruntime.ExecutionOptions, record gatewayruntime.InvocationRecord) (bool, error) {
	if options.Tasks == nil {
		return false, platform.NewError(platform.CodeDependencyUnavailable, false, "模型调用任务组未装配")
	}
	work, cancel := context.WithDeadline(platform.WithOperationContext(context.WithoutCancel(ctx), record.Operation), record.Invocation.Deadline)
	defer cancel()
	return options.Tasks.Start(work, record.Invocation.InvocationId, func(ctx context.Context) error {
		_, err := ExecuteInvocation(ctx, record.Operation, ExecuteInvocationInput{InvocationID: record.Invocation.InvocationId})
		return err
	})
}
func CanonicalInvocationInput(op OperationContext, input CreateInvocationInput) any {
	input.IdempotencyKey = ""
	if input.AdmissionPermit != nil {
		copy := *input.AdmissionPermit
		copy.Token = ""
		copy.ExpiresAt = time.Time{}
		input.AdmissionPermit = &copy
	}
	return struct {
		Owner, Site, Epoch, Root, CostClass string
		Input                               CreateInvocationInput
	}{op.CallerService, op.Actor.SiteID, op.DataEpoch, op.RootOperationID, op.CostClass, input}
}
func ValidateInvocationPayload(input CreateInvocationInput) (caught error) {
	defer try.Return(&caught)
	var toolRequest platform.CreateInvocationInput
	raw, err := json.Marshal(input)
	try.RejectIf(err != nil || json.Unmarshal(raw, &toolRequest) != nil, platform.CodeValidation, false, "模型工具请求无法解码")
	try.RejectIf(len(toolRequest.Tools) > 0 && input.Capability != "chat" && input.Capability != "vision", platform.CodeUnsupportedCapability, false, "工具只允许chat或vision调用")
	try.Check(platform.ValidateToolConversation(toolRequest.Messages, toolRequest.Tools, toolRequest.ToolChoice))
	for _, message := range input.Messages {
		if message.Parts != nil {
			for _, part := range *message.Parts {
				if part.Kind != "text" {
					try.RejectIf(input.Capability != "vision" || message.Role != "user", platform.CodeUnsupportedCapability, false, "非文本媒体只允许vision用户消息")
					if _, err := provider.MediaPartAsset(part); err != nil {
						return err
					}
				}
			}
		}
	}
	try.RejectIf(input.ExpectedEmbeddingSpace != nil && input.Capability != "embedding", platform.CodeValidation, false, "只有embedding调用可声明固定向量空间")
	try.RejectIf(input.Decision != nil && input.Capability != "decision", platform.CodeValidation, false, "只有decision调用可携带决策题目")
	switch string(input.Capability) {
	case "embedding":
		try.RejectIf(len(input.Texts) == 0 || len(input.Texts) > 64 || len(input.Messages) != 0 || len(input.CandidateIds) != 0 || input.MaximumOutputTokens != 0 || input.Query != nil, platform.CodeValidation, false, "嵌入只接受最多64段文本及0输出预算")
	case "rerank":
		try.RejectIf(input.Query == nil || *input.Query == "" || len(input.Texts) == 0 || len(input.Texts) != len(input.CandidateIds) || len(input.Messages) != 0, platform.CodeValidation, false, "原生重排必须明确query与等长候选文本/ID")
	case "decision":
		try.RejectIf(input.Decision == nil || len(input.Decision.Questions) == 0 || len(input.Messages) != 0 || len(input.Texts) != 0 || len(input.CandidateIds) != 0 || input.Query != nil || input.MaximumOutputTokens != 0, platform.CodeValidation, false, "决策调用只接受状态与题目及0输出预算")
		for _, question := range input.Decision.Questions {
			try.RejectIf((question.Type == "choice" || question.Type == "score") && question.Criteria == nil, platform.CodeValidation, false, "单选和打分题必须给出选项或等级")
		}
	case "chat", "vision", "translation":
		try.RejectIf(len(input.Messages) == 0 || len(input.Texts) != 0 || len(input.CandidateIds) != 0 || input.Query != nil || input.MaximumOutputTokens < 1, platform.CodeValidation, false, "聊天类调用必须明确消息及正输出预算")
	default:
		return platform.NewError(platform.CodeValidation, false, "未知模型能力")
	}
	return nil
}
func ReadDispatchProvider(tx *gatewayruntime.ExecutionTransaction, op OperationContext, id string) (gen.Provider, error) {
	var provider gen.Provider
	var names, refs []byte
	var epoch string
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT provider_id,version,adapter,base_url,enabled,credential_version,connect_timeout_ms,request_timeout_ms,display_name,extra_header_names_json,extra_header_secret_refs_json,concurrency_limit,stream_idle_timeout_ms,data_epoch FROM providers WHERE provider_id=?`, id).Scan(&provider.ProviderId, &provider.Version, &provider.Adapter, &provider.BaseUrl, &provider.Enabled, &provider.CredentialVersion, &provider.ConnectTimeoutMs, &provider.RequestTimeoutMs, &provider.DisplayName, &names, &refs, &provider.ConcurrencyLimit, &provider.StreamIdleTimeoutMs, &epoch)
	if err == sql.ErrNoRows {
		return provider, platform.NewError(platform.CodeNotFound, false, "固定路线渠道不存在")
	}
	if err != nil {
		return provider, gatewayruntime.ExecutionStorageError(err)
	}
	if epoch != op.DataEpoch {
		return provider, platform.NewError(platform.CodeStaleResult, false, "固定路线渠道代际已变化")
	}
	if json.Unmarshal(names, &provider.ExtraHeaderNames) != nil || json.Unmarshal(refs, &provider.ExtraHeaderSecretRefs) != nil || len(provider.ExtraHeaderNames) != len(provider.ExtraHeaderSecretRefs) {
		return provider, platform.NewError(platform.CodeIntegrityError, false, "固定路线渠道头映射损坏")
	}
	return provider, nil
}

// ValidateInputModel每个主/备用尝试在预留和派发前核原模型真实媒体能力。
func ValidateInputModel(input CreateInvocationInput, model gen.Model, adapter string) (caught error) {
	defer try.Return(&caught)
	for _, message := range input.Messages {
		if message.Parts == nil {
			continue
		}
		for _, part := range *message.Parts {
			if part.Kind == "text" {
				continue
			}
			try.RejectIf(!slices.Contains(model.Capabilities, "vision") || model.MaxInputTokens < 1, platform.CodeUnsupportedCapability, false, "媒体模型必须明确vision能力及完整输入窗口")
			try.RejectIf(part.Kind == "file" && (!slices.Contains(model.Capabilities, "file") || !slices.Contains([]string{"openai_chat", "anthropic_messages", "gemini"}, adapter)), platform.CodeUnsupportedCapability, false, "PDF模型必须明确file与vision能力")
		}
	}
	return nil
}

type LookupInvocationInput = gen.CreateInvocationInput
type LookupInvocationResult = GetInvocationResult

// RequireInvocationLookupTracking只读既有可信初始化来源；绝不从空库创建“未接受”的证明。
func RequireInvocationLookupTracking(tx *gatewayruntime.ExecutionTransaction, op OperationContext) (caught error) {
	defer try.Return(&caught)
	var version int
	var epoch, kind, proof string
	err := tx.Tx.QueryRowContext(tx.Context, `SELECT format_version,data_epoch,proof_kind,proof_hash FROM invocation_lookup_tracking WHERE singleton=1`).Scan(&version, &epoch, &kind, &proof)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeDependencyUnavailable, false, "原调用完整tracking来源尚未建立，不能证明从未接受")
	try.Map(err, gatewayruntime.ExecutionStorageError)
	try.RejectIf(version != 1 || epoch != op.DataEpoch || (kind != "fresh_activation" && kind != "verified_restore") || !platform.ValidHash(proof), platform.CodeIntegrityError, false, "原调用tracking来源或代际证据不合法")
	var unknown bool
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT EXISTS(SELECT 1 FROM invocations WHERE owner_service IS NULL OR owner_service='' OR site_id IS NULL OR site_id='' OR data_epoch='' OR (owner_service=? AND site_id=? AND ((data_epoch<>? AND NOT EXISTS(SELECT 1 FROM restored_epoch_sources s WHERE s.source_epoch=invocations.data_epoch AND s.target_epoch=?)) OR create_command_key IS NULL OR create_command_key='' OR execution_hash IS NULL OR execution_hash='')))`, op.CallerService, op.Actor.SiteID, op.DataEpoch, op.DataEpoch).Scan(&unknown)
	try.Map(err, gatewayruntime.ExecutionStorageError)
	try.RejectIf(unknown, platform.CodeDependencyUnavailable, false, "旧调用缺完整创建键/归属或恢复投影证据，不能返回未找到")
	return nil
}

func LookupInvocation(ctx context.Context, op OperationContext, input LookupInvocationInput) (_ LookupInvocationResult, caught error) {
	defer try.Return(&caught)
	task, exists := gen.AITaskCatalog[input.TaskId]
	try.RejectIf(!exists || task.Owner != op.CallerService || op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService, platform.CodeForbidden, false, "原调用查找仅AI任务owner纯服务")
	try.RejectIf(op.CostClass != platform.CostClassQA && op.CostClass != platform.CostClassBackground && !(input.TaskId == "memory.assistant" && op.CallerService == "memory" && op.CostClass == platform.CostClassAdminProbe), platform.CodeForbidden, false, "原调用查找须保留原费用类别")
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, false))
	defer tx.Close()
	canonical := CanonicalInvocationInput(op, input)
	var receipt CreateInvocationResult
	found := try.Value(gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.CreateInvocation", input.IdempotencyKey, canonical, &receipt))
	if !found {
		var orphan bool
		err := tx.Tx.QueryRowContext(tx.Context, `SELECT EXISTS(SELECT 1 FROM invocations WHERE owner_service=? AND site_id=? AND data_epoch=? AND create_command_key=?)`, op.CallerService, op.Actor.SiteID, op.DataEpoch, input.IdempotencyKey).Scan(&orphan)
		try.Map(err, gatewayruntime.ExecutionStorageError)
		try.RejectIf(orphan, platform.CodeIntegrityError, false, "创建键已有原调用但完整回执缺失，禁止重新收费")
		var previous bool
		try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT EXISTS(SELECT 1 FROM invocations i JOIN restored_epoch_sources s ON s.source_epoch=i.data_epoch WHERE i.owner_service=? AND i.site_id=? AND i.create_command_key=? AND s.target_epoch=?)`, op.CallerService, op.Actor.SiteID, input.IdempotencyKey, op.DataEpoch).Scan(&previous), gatewayruntime.ExecutionStorageError)
		try.RejectIf(previous, platform.CodeStaleResult, false, "原创建键存在已接受旧代调用，须读取原付费引用，不得改代重付")
		try.Check(RequireInvocationLookupTracking(tx, op))
		return LookupInvocationResult{}, platform.NewError(platform.CodeInvocationNotAccepted, false, "完整tracking确认原键尚无已接受调用")
	}
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, receipt.Invocation.InvocationId)
	if err != nil {
		try.RejectIf(ErrorCode(err) == platform.CodeNotFound, platform.CodeIntegrityError, false, "原创建回执引用的调用事实缺失")
		return LookupInvocationResult{}, err
	}
	original, _ := platform.CanonicalJSON(CanonicalInvocationInput(record.Operation, record.Request))
	expected, _ := platform.CanonicalJSON(canonical)
	try.RejectIf(record.Request.IdempotencyKey != input.IdempotencyKey || platform.HashBytes(original) != platform.HashBytes(expected), platform.CodeConflict, false, "原键对应的完整语义输入不一致")
	return ReadInvocationSnapshot(tx, record)
}

type OperationContext = platform.OperationContext
type GetInvocationInput struct {
	InvocationID string `json:"invocationId"`
}
type GetInvocationResult struct {
	Invocation gen.Invocation        `json:"invocation"`
	Output     *platform.ModelOutput `json:"output,omitempty"`
}

func GetInvocation(ctx context.Context, op OperationContext, input GetInvocationInput) (_ GetInvocationResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, false))
	defer tx.Close()
	record := try.Value(gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID))
	return ReadInvocationSnapshot(tx, record)
}

// ReadInvocationSnapshot核真实winning尝试与完整无错原证据；不以费用状态猜结果。
func ReadInvocationSnapshot(tx *gatewayruntime.ExecutionTransaction, record gatewayruntime.InvocationRecord) (_ GetInvocationResult, caught error) {
	defer try.Return(&caught)
	result := GetInvocationResult{Invocation: record.Invocation}
	textual := record.Request.Capability == "chat" || record.Request.Capability == "vision" || record.Request.Capability == "translation"
	if record.Invocation.ResultAttemptId == nil {
		try.RejectIf(record.Output != nil, platform.CodeIntegrityError, false, "持久结果缺winning来源")
		try.RejectIf(textual && record.Invocation.State == "succeeded", platform.CodeDependencyUnavailable, false, "旧文本缺winning完整证明，不能当空结果或重新收费")
		return result, nil
	}
	winner := *record.Invocation.ResultAttemptId
	attempt, err := gatewayruntime.ReadAttemptRecord(tx, winner)
	if err != nil {
		try.RejectIf(ErrorCode(err) == platform.CodeNotFound, platform.CodeIntegrityError, false, "winning尝试记录缺失")
		return GetInvocationResult{}, err
	}
	bound := false
	for _, item := range record.Invocation.Attempts {
		if item.AttemptId == winner {
			actual, _ := platform.CanonicalJSON(attempt.Attempt)
			listed, _ := platform.CanonicalJSON(item)
			bound = platform.HashBytes(actual) == platform.HashBytes(listed)
		}
	}
	try.RejectIf(!bound || attempt.Attempt.InvocationId != record.Invocation.InvocationId || attempt.DispatchedNS == 0, platform.CodeIntegrityError, false, "winning尝试与调用完整快照不一致")
	evidence, err := ReadAttemptEvidence(tx, winner)
	if err != nil {
		try.RejectIf(ErrorCode(err) == platform.CodeNotFound, platform.CodeIntegrityError, false, "原结果winning证据缺失")
		return GetInvocationResult{}, err
	}
	try.RejectIf(!evidence.Completed || evidence.Code != "" || evidence.HTTPStatus < 200 || evidence.HTTPStatus >= 300 || evidence.AcceptanceProof != "accepted", platform.CodeIntegrityError, false, "winning结果没有完整成功证据")
	if record.Output == nil && evidence.Output == nil && textual {
		output := try.Value(ReadLegacyTextResult(tx, record, evidence))
		result.Output = output
		return result, nil
	}
	try.RejectIf(record.Output == nil || evidence.Output == nil || record.Output.Capability != string(record.Request.Capability), platform.CodeIntegrityError, false, "winning结果与原持久结果不完整")
	stored, _ := platform.CanonicalJSON(record.Output)
	original, _ := platform.CanonicalJSON(evidence.Output)
	try.RejectIf(platform.HashBytes(stored) != platform.HashBytes(original), platform.CodeIntegrityError, false, "原完整输出与winning证据不一致")
	try.RejectIf(textual && (record.Output.Text == nil || !utf8.ValidString(*record.Output.Text) || len(*record.Output.Text) > 65536 || record.Output.EmbeddingSpace != nil || len(record.Output.Vectors) != 0 || len(record.Output.CandidateIDs) != 0), platform.CodeIntegrityError, false, "winning文本分支不符合完整UTF8/64KiB合同")
	result.Output = record.Output
	return result, nil
}

// ReadLegacyTextResult只读原连续SSE；单一已证明winning外不猜增量归属，不改原费用/证据/hash。
func ReadLegacyTextResult(tx *gatewayruntime.ExecutionTransaction, record gatewayruntime.InvocationRecord, evidence provider.ProviderOutcome) (_ *platform.ModelOutput, caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(record.Invocation.Attempts) != 1 || record.Invocation.Attempts[0].Ordinal != 1 || record.Invocation.Attempts[0].RetryReason != "initial" || record.Invocation.ResultAttemptId == nil || record.Invocation.Attempts[0].AttemptId != *record.Invocation.ResultAttemptId || record.TerminalNS <= 0 || record.Invocation.State != "succeeded", platform.CodeDependencyUnavailable, false, "旧文本无单一终态来源，不能免费猜合并或重新收费")
	var attempts int
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT count(*) FROM invocation_attempts WHERE invocation_id=?`, record.Invocation.InvocationId).Scan(&attempts), gatewayruntime.ExecutionStorageError)
	try.RejectIf(attempts != 1, platform.CodeDependencyUnavailable, false, "旧文本存在多尝试且增量无独立来源")
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT sequence,event,payload_json FROM stream_events WHERE invocation_id=? ORDER BY sequence LIMIT 65541`, record.Invocation.InvocationId)
	try.Map(err, gatewayruntime.ExecutionStorageError)
	defer rows.Close()
	var text strings.Builder
	sequence := 0
	completed := false
	rawBytes := 0
	for rows.Next() {
		var current int
		var kind string
		var raw []byte
		err = rows.Scan(&current, &kind, &raw)
		try.Map(err, gatewayruntime.ExecutionStorageError)
		try.RejectIf(current != sequence+1 || current > 65540 || completed, platform.CodeDependencyUnavailable, false, "旧文本原流缺失或不连续，不能重建完整结果")
		rawBytes += len(raw)
		try.RejectIf(rawBytes > 64<<20, platform.CodeBudgetExceeded, false, "旧文本原流超过64MiB读取预算")
		try.RejectIf(len(raw) > 1<<20, platform.CodeBudgetExceeded, false, "旧文本单事件超读取预算")
		var event gatewayruntime.StreamEvent
		try.RejectIf(json.Unmarshal(raw, &event) != nil || event.Sequence != current || event.Event != kind, platform.CodeIntegrityError, false, "旧文本持久事件身份不一致")
		original, e := platform.CanonicalJSON(json.RawMessage(raw))
		decoded, e2 := platform.CanonicalJSON(event)
		try.RejectIf(e != nil || e2 != nil || platform.HashBytes(original) != platform.HashBytes(decoded), platform.CodeIntegrityError, false, "旧文本事件含未知字段，不能损失信息合并")
		if event.Invocation != nil {
			snapshot := event.Invocation
			try.RejectIf(snapshot.InvocationId != record.Invocation.InvocationId || snapshot.RootOperationId != record.Invocation.RootOperationId || snapshot.CostClass != record.Invocation.CostClass || !snapshot.Deadline.Equal(record.Invocation.Deadline) || snapshot.PriceSnapshotId != record.Invocation.PriceSnapshotId || snapshot.LastSequence != current, platform.CodeIntegrityError, false, "旧文本事件原调用绑定不一致")
		}
		try.RejectIf(event.Code != nil || event.Output != nil, platform.CodeIntegrityError, false, "旧文本事件已有错误或冲突完整输出")
		switch kind {
		case "accepted":
			try.RejectIf(current != 1 || event.Invocation == nil || event.Invocation.State != "accepted" || event.Delta != nil, platform.CodeIntegrityError, false, "旧文本起始事件不完整")
		case "delta":
			try.RejectIf(current == 1 || event.Delta == nil || *event.Delta == "" || event.Invocation != nil || !utf8.ValidString(*event.Delta) || len(*event.Delta) > 16384 || text.Len()+len(*event.Delta) > 65536, platform.CodeIntegrityError, false, "旧文本增量不符合原UTF8/大小边界")
			_, _ = text.WriteString(*event.Delta)
		case "usage":
			try.RejectIf(current == 1 || event.Delta != nil, platform.CodeIntegrityError, false, "旧文本用量事件混入文本")
		case "completed":
			try.RejectIf(current == 1 || event.Delta != nil || event.Invocation == nil || event.Invocation.State != "succeeded" || event.Invocation.ResultAttemptId == nil || *event.Invocation.ResultAttemptId != *record.Invocation.ResultAttemptId || len(event.Invocation.Attempts) != 1 || event.Invocation.Attempts[0].AttemptId != *record.Invocation.ResultAttemptId, platform.CodeIntegrityError, false, "旧文本完成事件缺单一winning证明")
			completed = true
		default:
			return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "旧文本原流不是完整成功分支")
		}
		sequence = current
	}
	err = rows.Err()
	try.Map(err, gatewayruntime.ExecutionStorageError)
	try.RejectIf(!completed || sequence != record.Invocation.LastSequence || evidence.OutputStarted != (text.Len() > 0), platform.CodeDependencyUnavailable, false, "旧文本缺完整原终态或增量证明")
	complete := text.String()
	return &platform.ModelOutput{Capability: string(record.Request.Capability), Text: &complete}, nil
}

type CancelInvocationInput = gen.CancelInvocationInput
type CancelInvocationResult = gen.CancelInvocationResult

func CancelInvocation(ctx context.Context, op OperationContext, input CancelInvocationInput) (CancelInvocationResult, error) {
	tx, err := gatewayruntime.BeginFinalization(ctx, op)
	if err != nil {
		return CancelInvocationResult{}, err
	}
	var result CancelInvocationResult
	replay, err := gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.CancelInvocation", input.IdempotencyKey, input, &result)
	if err != nil {
		tx.Close()
		return result, err
	}
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationId)
	if err != nil {
		tx.Close()
		return result, err
	}
	if !replay {
		if record.Invocation.State != "succeeded" && record.Invocation.State != "cancelled" && record.Invocation.State != "failed" && record.Invocation.State != "reconciled" {
			record.CancelRequested = true
			record.Invocation.State = gen.InvocationState("cancel_requested")
			if err := gatewayruntime.SaveInvocationRecord(tx, record); err != nil {
				tx.Close()
				return result, err
			}
		}
		result.Invocation = record.Invocation
		if err := gatewayruntime.SaveExecutionReceipt(tx, op, "model-gateway.CancelInvocation", input.IdempotencyKey, input, result); err != nil {
			tx.Close()
			return result, err
		}
	}
	if err := tx.Commit(); err != nil {
		tx.Close()
		return result, err
	}
	tx.Close()
	options, err := gatewayruntime.ExecutionDependencies()
	if err != nil {
		return result, err
	}
	if options.Tasks != nil {
		options.Tasks.Cancel(input.InvocationId)
	}
	if record.CancelRequested {
		if _, err := FinishCancelledInvocation(ctx, op, record); err != nil {
			return result, err
		}
	}
	current, err := ReadExecutionRecord(ctx, op, input.InvocationId)
	if err != nil {
		return result, err
	}
	return CancelInvocationResult{Invocation: current.Invocation}, nil
}
