package runtime

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
)

type InvokeModelInput = platform.InvokeModelRequest
type InvokeModelResult = platform.InvokeModelOutcome

// PlanTaskRoute 是免费任务路由的保守主候选快照。
type PlanTaskRoute struct {
	TaskID            string
	ProfileID         string
	CostClass         string
	RouteVersion      platform.Hash
	ModelID           string
	ModelSnapshotHash platform.Hash
	Concurrency       int
}

// ConfigureExecutionAdapters 仅注入平台适配器，构造期间不探测或调用模型。
func ConfigureExecutionAdapters(gateway platform.GatewayClient, publisher platform.EventPublisher) error {
	store, _ := LanguageGateway()
	if store == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "本地化存储未装配")
	}
	store.gateway = gateway
	store.publisher = publisher
	return nil
}

// ConfigurePlanAdapters 装配免费路由、token 估价、报价与任务提交端口。
func ConfigurePlanAdapters(gateway *gen.ModelGatewayClient, jobs *gen.JobsClient, validators map[string]func(json.RawMessage) error) (caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || gateway == nil || jobs == nil, platform.CodeDependencyUnavailable, true, "本地化计划生产方未装配")
	for _, name := range []string{"GatewayResolveTaskRouteResult", "GatewayEstimateTokensResult", "GatewayQuoteCostResult", "JobsCreateJobResult"} {
		try.RejectIf(validators[name] == nil, platform.CodeDependencyUnavailable, true, "本地化计划响应校验器未装配")
	}
	store.planGateway = gateway
	store.planJobs = jobs
	store.planValidators = validators
	return nil
}

func validatePlanPayload(name string, raw json.RawMessage) error {
	store, _ := LanguageGateway()
	if store == nil || store.planValidators[name] == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "本地化计划响应校验未装配")
	}
	return store.planValidators[name](raw)
}

// ResolvePlanTaskRoute 只读取当前 eligible 主候选，不创建调用或费用。
func ResolvePlanTaskRoute(ctx context.Context, op OperationContext, taskID string) (_ PlanTaskRoute, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planGateway == nil, platform.CodeDependencyUnavailable, true, "模型任务路由未装配")
	raw, err := store.planGateway.ResolveTaskRoute(SourceOperation(ctx, op), struct {
		TaskID    string `json:"taskId"`
		CostClass string `json:"costClass"`
	}{taskID, op.CostClass})
	try.Check(err)
	err = validatePlanPayload("GatewayResolveTaskRouteResult", raw)
	try.Check(err)
	var response struct {
		Resolved struct {
			Profile struct {
				ProfileID   string `json:"profileId"`
				CostClass   string `json:"costClass"`
				Concurrency int    `json:"concurrency"`
			} `json:"profile"`
			Assignment struct {
				TaskID string `json:"taskId"`
			} `json:"assignment"`
		} `json:"resolved"`
		Candidates []struct {
			Model struct {
				ModelID string `json:"modelId"`
			} `json:"model"`
			ModelSnapshotHash string `json:"modelSnapshotHash"`
		} `json:"candidates"`
		RouteVersion string `json:"routeVersion"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || response.Resolved.Assignment.TaskID != taskID ||
		response.Resolved.Profile.CostClass != op.CostClass || response.Resolved.Profile.ProfileID == "" ||
		len(response.Candidates) == 0 || !platform.ValidHash(response.RouteVersion) ||
		!platform.ValidIdentifier(response.Candidates[0].Model.ModelID) ||
		!platform.ValidHash(response.Candidates[0].ModelSnapshotHash), platform.CodeIntegrityError, false, "模型任务路由作用域或主候选不一致")
	return PlanTaskRoute{
		TaskID:            taskID,
		ProfileID:         response.Resolved.Profile.ProfileID,
		CostClass:         response.Resolved.Profile.CostClass,
		RouteVersion:      platform.Hash(response.RouteVersion),
		ModelID:           response.Candidates[0].Model.ModelID,
		ModelSnapshotHash: platform.Hash(response.Candidates[0].ModelSnapshotHash),
		Concurrency:       response.Resolved.Profile.Concurrency,
	}, nil
}

// EstimatePlanTextTokens 按生产方接口上限分批估算完整 Unicode 文本，不截断。
func EstimatePlanTextTokens(ctx context.Context, op OperationContext, modelID string, texts []string) (_ int64, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planGateway == nil, platform.CodeDependencyUnavailable, true, "免费token估算未装配")
	try.RejectIf(!platform.ValidIdentifier(modelID), platform.CodeValidation, false, "token估算模型标识不合法")
	chunks := make([]string, 0, 256)
	var total int64
	flush := func() (caught error) {
		defer try.Return(&caught)
		if len(chunks) == 0 {
			return nil
		}
		raw, err := store.planGateway.EstimateTokens(SourceOperation(ctx, op), struct {
			ModelID  string                    `json:"modelId"`
			Texts    []string                  `json:"texts"`
			Messages []platform.GatewayMessage `json:"messages"`
		}{modelID, chunks, []platform.GatewayMessage{}})
		try.Check(err)
		err = validatePlanPayload("GatewayEstimateTokensResult", raw)
		try.Check(err)
		var response struct {
			InputTokens      int64  `json:"inputTokens"`
			EstimatorVersion string `json:"estimatorVersion"`
		}
		try.RejectIf(json.Unmarshal(raw, &response) != nil || response.InputTokens < 0 || response.EstimatorVersion == "" ||
			response.InputTokens > math.MaxInt64-total, platform.CodeIntegrityError, false, "免费token估算回执不合法")
		total += response.InputTokens
		chunks = chunks[:0]
		return nil
	}
	for _, text := range texts {
		try.RejectIf(!utf8.ValidString(text), platform.CodeIntegrityError, false, "待估文本不是有效UTF8")
		for len(text) > 0 {
			end := 0
			for end < len(text) && end < 4096 {
				_, size := utf8.DecodeRuneInString(text[end:])
				end += size
			}
			chunks = append(chunks, text[:end])
			text = text[end:]
			if len(chunks) == 256 {
				try.Check(flush())
			}
		}
	}
	try.Check(flush())
	return total, nil
}

// QuotePlanCost 只读当前真实固定价目，不写预算、额度或账本。
func QuotePlanCost(ctx context.Context, op OperationContext, modelID string, inputTokens, maximumOutputTokens int64) (_ gen.QuoteCostResult, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planGateway == nil, platform.CodeDependencyUnavailable, true, "免费费用报价未装配")
	raw, err := store.planGateway.QuoteCost(SourceOperation(ctx, op), struct {
		ModelID             string `json:"modelId"`
		InputTokens         int64  `json:"inputTokens"`
		MaximumOutputTokens int64  `json:"maximumOutputTokens"`
	}{modelID, inputTokens, maximumOutputTokens})
	try.Check(err)
	err = validatePlanPayload("GatewayQuoteCostResult", raw)
	try.Check(err)
	var result gen.QuoteCostResult
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.PriceSnapshot.ModelId != modelID ||
		(result.PricingKnown && result.MaximumCost == nil) || (!result.PricingKnown && result.MaximumCost != nil), platform.CodeIntegrityError, false, "免费费用报价回执不合法")
	return result, nil
}

// CreatePlanJob 持久提交一条任务并按严格响应识别真实接受回执。
func CreatePlanJob(ctx context.Context, op OperationContext, input any, idempotencyKey string) (_ gen.AcceptedJob, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.planJobs == nil, platform.CodeDependencyUnavailable, true, "本地化计划任务端口未装配")
	raw, err := store.planJobs.CreateJob(SourceOperation(ctx, op), input, idempotencyKey)
	try.Check(err)
	err = validatePlanPayload("JobsCreateJobResult", raw)
	try.Check(err)
	var response struct {
		Job gen.AcceptedJob `json:"job"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || !platform.ValidIdentifier(response.Job.JobId) ||
		!platform.ValidIdentifier(response.Job.OperationId) || response.Job.State != "queued", platform.CodeIntegrityError, false, "任务接受回执不合法")
	return response.Job, nil
}
func InvokeModel(ctx context.Context, op OperationContext, input InvokeModelInput) (InvokeModelResult, error) {
	store, _ := LanguageGateway()
	if store == nil || store.gateway == nil {
		return InvokeModelResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "本地化模型适配器未装配")
	}
	return modelclient.InvokeModel(ctx, store.gateway, op, input)
}

// PublishBatch 使用平台单批outbox；租约、旧代丢弃和失败退避只由平台实现。
func PublishBatch(ctx context.Context, limit int) (platform.RelayBatchResult, error) {
	store, runtimeClient := LanguageGateway()
	if store == nil || runtimeClient == nil || store.publisher == nil {
		return platform.RelayBatchResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "本地化事件发布依赖未装配")
	}
	return outbox.RunRelayBatch(ctx, outbox.NewStore(store.db), store.publisher, platform.RelayConfig{BatchLimit: limit, PollMillis: 1000, Runtime: func(work context.Context) (_ platform.RuntimeView, caught error) {
		defer try.Return(&caught)
		view := try.Value(runtimeClient.ReadRuntimeState(work))
		var state string
		try.IO(store.db.QueryRowContext(work, `SELECT state FROM local_barrier WHERE singleton=1`).Scan(&state), platform.CodeInternal, false, "本地化屏障不可读取")
		try.RejectIf(state != "released", platform.CodeLocked, true, "本地化屏障暂停事件转发")
		return view, nil
	}})
}

type PublishedSnapshot struct {
	Reference          gen.PublishedRevisionRef
	Body               json.RawMessage
	SourceLanguage     string
	Title              string
	Description        string // 搜索摘要（seoDescription），没有时为空
	VisibilityRevision int
}

// PublicTreeDocument 是 content 公开树中通过生产方 schema 校验的文档引用。
type PublicTreeDocument struct {
	DocumentID string
	Reference  gen.PublishedRevisionRef
}

// PublicTreeSnapshot 固定一次公开树 revision 与完整文档引用集合。
type PublicTreeSnapshot struct {
	TreeRevision int64
	Documents    []PublicTreeDocument
}

// ConfigureSourceClient 仅装配生成端口与严格生产方载荷schema，不访问源正文。
func ConfigureSourceClient(client *gen.ContentClient, validators map[string]func(json.RawMessage) error, key platform.SigningKey) error {
	store, _ := LanguageGateway()
	if store == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "本地化存储未装配")
	}
	store.content = client
	store.sourceValidators = validators
	store.cursorKey = key
	return nil
}
func ValidateSourcePayload(name string, raw json.RawMessage) (caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.sourceValidators[name] == nil, platform.CodeDependencyUnavailable, true, "本地化源响应校验器未装配")
	try.RejectIf(store.sourceValidators[name](raw) != nil, platform.CodeIntegrityError, false, "发布来源或目标树不符合生产方合同")
	return nil
}
func SourceOperation(ctx context.Context, op OperationContext) context.Context {
	service := op
	service.CallerService = "localization"
	service.Actor = platform.AuthContext{Kind: "service", SubjectID: "localization", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	return platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service)
}
func FetchPublishedSnapshot(ctx context.Context, op OperationContext, document gen.PublishedRevisionRef) (PublishedSnapshot, error) {
	return readPublishedSnapshot(ctx, op, document.DocumentId, &document)
}
func FetchCurrentPublishedSnapshot(ctx context.Context, op OperationContext, documentID string) (PublishedSnapshot, error) {
	return readPublishedSnapshot(ctx, op, documentID, nil)
}

// ReadPublicTree 读取 content 已登记的公开树并校验完整生产方响应。
func ReadPublicTree(ctx context.Context, op OperationContext) (_ PublicTreeSnapshot, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.content == nil || store.sourceValidators["ContentReadPublicTreeResult"] == nil, platform.CodeDependencyUnavailable, true, "本地化公开树客户端未装配")
	raw, err := store.content.ReadPublicTree(SourceOperation(ctx, op))
	try.Check(err)
	err = ValidateSourcePayload("ContentReadPublicTreeResult", raw)
	try.Check(err)
	var response struct {
		Nodes []struct {
			DocumentID string                   `json:"documentId"`
			Reference  gen.PublishedRevisionRef `json:"reference"`
		} `json:"nodes"`
		TreeRevision int64 `json:"treeRevision"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || response.TreeRevision < 0 || len(response.Nodes) > 10000, platform.CodeIntegrityError, false, "公开树响应不可读取")
	result := PublicTreeSnapshot{TreeRevision: response.TreeRevision, Documents: make([]PublicTreeDocument, 0, len(response.Nodes))}
	seen := map[string]bool{}
	for _, node := range response.Nodes {
		try.RejectIf(node.DocumentID == "" || node.Reference.DocumentId != node.DocumentID ||
			node.Reference.DataEpoch != op.DataEpoch || seen[node.DocumentID], platform.CodeIntegrityError, false, "公开树文档引用重复、跨代次或身份不一致")
		seen[node.DocumentID] = true
		result.Documents = append(result.Documents, PublicTreeDocument{DocumentID: node.DocumentID, Reference: node.Reference})
	}
	return result, nil
}
func readPublishedSnapshot(ctx context.Context, op OperationContext, documentID string, expected *gen.PublishedRevisionRef) (_ PublishedSnapshot, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.content == nil, platform.CodeDependencyUnavailable, true, "本地化权威正文客户端未装配")
	query := url.Values{}
	if expected != nil {
		query.Set("publishedRevisionId", expected.PublishedRevisionId)
	}
	raw, err := store.content.ReadPublishedRevision(SourceOperation(ctx, op), documentID, query)
	try.Check(err)
	err = ValidateSourcePayload("ContentReadPublishedRevisionResult", raw)
	try.Check(err)
	var response struct {
		Metadata struct {
			SiteId         string  `json:"siteId"`
			SourceLanguage string  `json:"sourceLanguage"`
			Title          string  `json:"title"`
			SEODescription *string `json:"seoDescription"`
		} `json:"metadata"`
		Reference          gen.PublishedRevisionRef `json:"reference"`
		Body               json.RawMessage          `json:"body"`
		VisibilityRevision int                      `json:"visibilityRevision"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil, platform.CodeIntegrityError, false, "权威正文响应不可读取")
	try.RejectIf((expected != nil && response.Reference != *expected) || response.Reference.DocumentId != documentID || response.Reference.DataEpoch != op.DataEpoch || response.Metadata.SiteId != op.Actor.SiteID, platform.CodeVersionMismatch, false, "翻译来源已变化或不属于本站")
	canonical, err := platform.CanonicalJSON(response.Body)
	try.RejectIf(err != nil || platform.HashBytes(canonical) != response.Reference.ContentHash, platform.CodeIntegrityError, false, "权威源正文摘要不匹配")
	snapshot := PublishedSnapshot{Reference: response.Reference, Body: canonical, SourceLanguage: response.Metadata.SourceLanguage, Title: response.Metadata.Title, VisibilityRevision: response.VisibilityRevision}
	if response.Metadata.SEODescription != nil {
		snapshot.Description = *response.Metadata.SEODescription
	}
	return snapshot, nil
}
func CheckPublication(ctx context.Context, op OperationContext, document gen.PublishedRevisionRef, expectedVisibility *int) (_ int, caught error) {
	defer try.Return(&caught)
	store, _ := LanguageGateway()
	try.RejectIf(store == nil || store.content == nil, platform.CodeDependencyUnavailable, true, "本地化发布校验客户端未装配")
	raw, err := store.content.ValidatePublications(SourceOperation(ctx, op), struct {
		Refs []gen.PublishedRevisionRef `json:"refs"`
	}{[]gen.PublishedRevisionRef{document}})
	try.Check(err)
	err = ValidateSourcePayload("ContentValidatePublicationsResult", raw)
	try.Check(err)
	var result struct {
		Validations []struct {
			Reference  gen.PublishedRevisionRef `json:"reference"`
			Visible    bool                     `json:"visible"`
			Matches    bool                     `json:"matchesCurrent"`
			Current    int                      `json:"currentRevision"`
			Visibility int                      `json:"visibilityRevision"`
		} `json:"validations"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || len(result.Validations) != 1 || result.Validations[0].Reference != document, platform.CodeIntegrityError, false, "发布校验响应顺序或引用不匹配")
	v := result.Validations[0]
	try.RejectIf(!v.Visible || !v.Matches, platform.CodeStaleResult, false, "翻译来源已撤回或被新发布替换")
	try.RejectIf(v.Current != document.Revision, platform.CodeIntegrityError, false, "发布校验的当前修订与引用矛盾")
	try.RejectIf(expectedVisibility != nil && v.Visibility != *expectedVisibility, platform.CodeStaleResult, false, "翻译读取期间可见性水位改变")
	return v.Visibility, nil
}

// CursorKey 返回已装配服务密钥引用，游标加解密机制只使用平台serviceauth。
func CursorKey() (platform.SigningKey, error) {
	store, _ := LanguageGateway()
	if store == nil || store.cursorKey.KeyID == "" {
		return platform.SigningKey{}, platform.NewError(platform.CodeDependencyUnavailable, true, "本地化游标签名密钥未装配")
	}
	return store.cursorKey, nil
}
