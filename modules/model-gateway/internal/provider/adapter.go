package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"nice-wiki/modules/model-gateway/internal/security"
)

type OperationContext = platform.OperationContext

type ClassifyFailureInput struct {
	HTTPStatus      int    `json:"httpStatus"`
	ProviderCode    string `json:"providerCode"`
	BytesSent       int    `json:"bytesSent"`
	ResponseStarted bool   `json:"responseStarted"`
	AcceptanceProof string `json:"acceptanceProof"`
	UsageRecorded   bool   `json:"usageRecorded"`
}
type ClassifyFailureResult struct {
	Classification            string `json:"classification"`
	RetryAfterMS              int    `json:"retryAfterMs"`
	RetainPreviousReservation bool   `json:"retainPreviousReservation"`
}

func ClassifyFailure(ctx context.Context, op OperationContext, input ClassifyFailureInput) (ClassifyFailureResult, error) {
	if input.AcceptanceProof == "unknown" || (input.AcceptanceProof == "accepted" && !input.UsageRecorded) {
		return ClassifyFailureResult{Classification: "charge_unknown", RetainPreviousReservation: true}, nil
	}
	if input.ResponseStarted {
		return ClassifyFailureResult{Classification: "terminal"}, nil
	}
	if input.ProviderCode == "invalid_structured_output" && input.UsageRecorded {
		return ClassifyFailureResult{Classification: "retry_same"}, nil
	}
	if input.HTTPStatus == 0 || input.HTTPStatus == 429 || input.HTTPStatus >= 500 {
		return ClassifyFailureResult{Classification: "fallback"}, nil
	}
	return ClassifyFailureResult{Classification: "terminal"}, nil
}

type BuildProviderRequestInput struct {
	InvocationID string `json:"invocationId"`
	Attempt      int    `json:"attempt"`
}
type BuildProviderRequestResult struct {
	Method           string      `json:"method"`
	URL              string      `json:"url"`
	Headers          http.Header `json:"headers"`
	Body             string      `json:"body"`
	ModelVersion     string      `json:"modelVersion"`
	ReportedCurrency string      `json:"reportedCurrency,omitempty"`
}

// BuildProviderRequest只使用accepted固定的模型/渠道/密文引用，不追随新active配置。
// EffectiveAdapter 让一个供应方同时承载对话和向量模型（参照 opencode 一个供应方挂多种模型）：
// OpenAI 兼容供应方的向量模型走 /embeddings；Gemini 的向量请求本来就在 gemini 分支里按能力区分。
// OpenRouter 上的决策模型（TypeSafe Jev）走同一供应方的 Decisions 接口（/api/alpha/decisions）。
func EffectiveAdapter(adapter, capability string) string {
	if adapter == "openai_chat" && capability == "embedding" {
		return "openai_embeddings"
	}
	if adapter == "openai_chat" && capability == "decision" {
		return "openrouter_decisions"
	}
	return adapter
}

func BuildProviderRequest(ctx context.Context, op OperationContext, input BuildProviderRequestInput) (_ BuildProviderRequestResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, false))
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID)
	if err != nil {
		tx.Close()
		return BuildProviderRequestResult{}, err
	}
	var selected string
	for _, attempt := range record.Invocation.Attempts {
		if attempt.Ordinal == input.Attempt {
			selected = attempt.AttemptId
		}
	}
	if selected == "" {
		tx.Close()
		return BuildProviderRequestResult{}, platform.NewError(platform.CodeNotFound, false, "供应方请求尝试不存在")
	}
	attempt, err := gatewayruntime.ReadAttemptRecord(tx, selected)
	tx.Close()
	try.Check(err)
	var route gatewayruntime.FixedRoute
	try.RejectIf(json.Unmarshal(record.Route, &route) != nil, platform.CodeIntegrityError, false, "固定供应方路线损坏")
	images, err := LoadImages(ctx, op, record.Request.Messages, route.AssetVersions)
	try.Check(err)
	headers, err := security.OpenAttemptHeaders(ctx, op, selected)
	try.Check(err)
	key, err := security.OpenAttemptCredential(ctx, op, selected)
	try.Check(err)
	defer clear(key)
	try.RejectIf(len(key) == 0 || strings.ContainsAny(string(key), "\r\n\x00"), platform.CodeValidation, false, "供应方主认证值不符合HTTP头规则")
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")
	request := record.Request
	output := min(request.MaximumOutputTokens, attempt.Model.MaxOutputTokens)
	path := ""
	body := ""
	base := strings.TrimRight(attempt.Provider.BaseUrl, "/")
	host := ""
	if endpoint, err := url.Parse(base); err == nil {
		host = strings.ToLower(endpoint.Hostname())
	}
	switch EffectiveAdapter(string(attempt.Provider.Adapter), string(request.Capability)) {
	case "anthropic_messages":
		mapped := try.Value(MapAnthropicRequest(ctx, op, MapAnthropicRequestInput{Messages: request.Messages, ModelID: attempt.Model.ProviderModelVersion, MaximumOutputTokens: output, Images: images, Stream: true, Tools: request.Tools, ToolChoice: request.ToolChoice}))
		body = mapped.Body
		path = "/messages"
		headers.Set("x-api-key", string(key))
		headers.Set("anthropic-version", "2023-06-01")
		headers.Set("Accept", "text/event-stream")
	case "gemini", "gemini_embeddings":
		mapped := try.Value(MapGeminiRequest(ctx, op, MapGeminiRequestInput{Messages: request.Messages, ModelID: attempt.Model.ProviderModelVersion, MaximumOutputTokens: output, Capability: string(request.Capability), Texts: request.Texts, Dimensions: attempt.Model.Dimension, Images: images, Stream: request.Capability != "embedding", Tools: request.Tools, ToolChoice: request.ToolChoice}))
		body = mapped.Body
		path = "/models/" + url.PathEscape(strings.TrimPrefix(attempt.Model.ProviderModelVersion, "models/")) + ":" + mapped.Method
		if mapped.Method == "streamGenerateContent" {
			path += "?alt=sse"
			headers.Set("Accept", "text/event-stream")
		}
		headers.Set("x-goog-api-key", string(key))
	case "openai_embeddings":
		raw, _ := json.Marshal(map[string]any{"model": attempt.Model.ProviderModelVersion, "input": request.Texts, "dimensions": attempt.Model.Dimension, "encoding_format": "float"})
		body = string(raw)
		path = "/embeddings"
		headers.Set("Authorization", "Bearer "+string(key))
	case "rerank":
		try.RejectIf(request.Query == nil, platform.CodeValidation, false, "原生重排缺少query")
		raw, _ := json.Marshal(map[string]any{"model": attempt.Model.ProviderModelVersion, "query": *request.Query, "documents": request.Texts, "top_n": len(request.CandidateIds), "return_documents": false})
		body = string(raw)
		path = "/rerank"
		headers.Set("Authorization", "Bearer "+string(key))
	case "openrouter_decisions":
		try.RejectIf(request.Decision == nil, platform.CodeValidation, false, "决策请求缺少题目")
		raw, _ := json.Marshal(map[string]any{"model": attempt.Model.ProviderModelVersion, "state": request.Decision.State, "questions": request.Decision.Questions})
		body = string(raw)
		// 供应方地址按对话接口配置（…/api/v1），决策接口在同级的 /api/alpha/decisions。
		base = strings.TrimSuffix(base, "/v1")
		path = "/alpha/decisions"
		headers.Set("Authorization", "Bearer "+string(key))
	case "openai_chat":
		payload := try.Value(mapOpenAIChatPayload(request, attempt.Model.ProviderModelVersion, output, images))
		if !slices.Contains(attempt.Model.Capabilities, "reasoning") {
			switch host {
			case "openrouter.ai":
				payload["reasoning"] = map[string]any{"enabled": false}
			case "api.deepseek.com":
				// DeepSeek 默认开启思考，并要求工具续轮回传推理正文。
				payload["thinking"] = map[string]any{"type": "disabled"}
			}
		}
		raw, _ := json.Marshal(payload)
		body = string(raw)
		path = "/chat/completions"
		headers.Set("Authorization", "Bearer "+string(key))
		headers.Set("Accept", "text/event-stream")
	default:
		return BuildProviderRequestResult{}, platform.NewError(platform.CodeUnsupportedCapability, false, "供应方协议不支持固定请求")
	}
	try.RejectIf(len(body) > 32<<20, platform.CodeBudgetExceeded, false, "供应方编码请求超过32MiB预算")
	reportedCurrency := ""
	if host == "openrouter.ai" {
		reportedCurrency = "USD"
	}
	return BuildProviderRequestResult{Method: "POST", URL: base + path, Headers: headers, Body: body, ModelVersion: attempt.Model.ProviderModelVersion, ReportedCurrency: reportedCurrency}, nil
}

type MapAnthropicRequestInput struct {
	Messages            []gen.GatewayMessage                 `json:"messages"`
	ModelID             string                               `json:"modelId"`
	MaximumOutputTokens int                                  `json:"maximumOutputTokens"`
	Images              map[string][]byte                    `json:"images,omitempty"`
	Stream              bool                                 `json:"stream"`
	Tools               *[]gen.GatewayTool                   `json:"tools,omitempty"`
	ToolChoice          *gen.CreateInvocationInputToolChoice `json:"toolChoice,omitempty"`
}
type MapAnthropicRequestResult struct {
	Body   string `json:"body"`
	System string `json:"system"`
}

// ImageKey 以已核AssetRef完整身份作内存索引，不接受任意外部URL。
func ImageKey(asset gen.AssetRef) string {
	raw, _ := platform.CanonicalJSON(asset)
	return platform.HashBytes(raw)
}
func ProviderContent(message gen.GatewayMessage, images map[string][]byte, protocol string) (_ []map[string]any, caught error) {
	defer try.Return(&caught)
	parts := []map[string]any{{"type": "text", "text": message.Content}}
	if protocol == "gemini" {
		parts = []map[string]any{{"text": message.Content}}
	}
	if message.Parts == nil {
		return parts, nil
	}
	for _, part := range *message.Parts {
		if part.Kind == "text" {
			if protocol == "gemini" {
				parts = append(parts, map[string]any{"text": *part.Text})
			} else {
				parts = append(parts, map[string]any{"type": "text", "text": *part.Text})
			}
			continue
		}
		asset := try.Value(MediaPartAsset(part))
		data, exists := images[ImageKey(asset)]
		try.RejectIf(!exists || len(data) != asset.ByteSize || platform.HashBytes(data) != asset.Sha256, platform.CodeIntegrityError, false, "媒体资源未受控读取或完整hash不符")
		encoded := base64.StdEncoding.EncodeToString(data)
		if part.Kind == "file" {
			switch protocol {
			case "anthropic":
				parts = append(parts, map[string]any{"type": "document", "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": encoded}})
			case "gemini":
				parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": "application/pdf", "data": encoded}})
			default:
				parts = append(parts, map[string]any{"type": "file", "file": map[string]any{"filename": "document.pdf", "file_data": "data:application/pdf;base64," + encoded}})
			}
		} else {
			switch protocol {
			case "anthropic":
				parts = append(parts, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": asset.MediaType, "data": encoded}})
			case "gemini":
				parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": asset.MediaType, "data": encoded}})
			default:
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:" + asset.MediaType + ";base64," + encoded}})
			}
		}
	}
	return parts, nil
}
func MapAnthropicRequest(ctx context.Context, op OperationContext, input MapAnthropicRequestInput) (_ MapAnthropicRequestResult, caught error) {
	defer try.Return(&caught)
	systems := make([]string, 0)
	messages := make([]map[string]any, 0)
	for _, message := range input.Messages {
		if message.Role == "system" {
			system := message.Content
			if message.Parts != nil {
				for _, part := range *message.Parts {
					try.RejectIf(part.Kind != "text" || part.Text == nil, platform.CodeUnsupportedSchema, false, "Messages系统段只允许文本")
					system += "\n" + *part.Text
				}
			}
			systems = append(systems, system)
			continue
		}
		content := try.Value(ProviderContent(message, input.Images, "anthropic"))
		role := string(message.Role)
		if message.Content == "" && message.Parts == nil {
			content = []map[string]any{}
		}
		if message.ToolCalls != nil {
			for _, call := range *message.ToolCalls {
				arguments := try.Value(decodeToolArguments(call.Arguments))
				content = append(content, map[string]any{"type": "tool_use", "id": call.Id, "name": call.Name, "input": arguments})
			}
		}
		if message.Role == "tool" {
			role = "user"
			content = []map[string]any{{"type": "tool_result", "tool_use_id": *message.ToolCallId, "content": message.Content}}
		}
		messages = appendProviderMessage(messages, role, content)
	}
	system := strings.Join(systems, "\n\n")
	body := map[string]any{"model": input.ModelID, "messages": messages, "max_tokens": input.MaximumOutputTokens, "stream": input.Stream}
	if system != "" {
		body["system"] = system
	}
	addProviderTools(body, input.Tools, input.ToolChoice, "anthropic")
	raw, err := json.Marshal(body)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "Messages请求无法编码")
	return MapAnthropicRequestResult{Body: string(raw), System: system}, nil
}

type MapGeminiRequestInput struct {
	Messages            []gen.GatewayMessage                 `json:"messages"`
	ModelID             string                               `json:"modelId"`
	MaximumOutputTokens int                                  `json:"maximumOutputTokens"`
	Capability          string                               `json:"capability"`
	Texts               []string                             `json:"texts"`
	Dimensions          int                                  `json:"dimensions"`
	Images              map[string][]byte                    `json:"images,omitempty"`
	Stream              bool                                 `json:"stream"`
	Tools               *[]gen.GatewayTool                   `json:"tools,omitempty"`
	ToolChoice          *gen.CreateInvocationInputToolChoice `json:"toolChoice,omitempty"`
}
type MapGeminiRequestResult struct {
	Body   string `json:"body"`
	Method string `json:"method"`
}

func MapGeminiRequest(ctx context.Context, op OperationContext, input MapGeminiRequestInput) (_ MapGeminiRequestResult, caught error) {
	defer try.Return(&caught)
	method := "generateContent"
	var body any
	if input.Capability == "embedding" {
		requests := make([]map[string]any, 0, len(input.Texts))
		for _, text := range input.Texts {
			requests = append(requests, map[string]any{"model": "models/" + strings.TrimPrefix(input.ModelID, "models/"), "content": map[string]any{"parts": []map[string]any{{"text": text}}}, "outputDimensionality": input.Dimensions})
		}
		if len(requests) == 1 {
			method = "embedContent"
			body = requests[0]
		} else {
			method = "batchEmbedContents"
			body = map[string]any{"requests": requests}
		}
	} else {
		contents := make([]map[string]any, 0)
		systemParts := make([]map[string]any, 0)
		callNames := map[string]string{}
		for _, message := range input.Messages {
			if message.Role == "system" {
				systemParts = append(systemParts, map[string]any{"text": message.Content})
				if message.Parts != nil {
					for _, part := range *message.Parts {
						try.RejectIf(part.Kind != "text" || part.Text == nil, platform.CodeUnsupportedSchema, false, "Gemini系统段只允许文本")
						systemParts = append(systemParts, map[string]any{"text": *part.Text})
					}
				}
				continue
			}
			parts := try.Value(ProviderContent(message, input.Images, "gemini"))
			role := string(message.Role)
			if message.Content == "" && message.Parts == nil {
				parts = []map[string]any{}
			}
			if role == "assistant" {
				role = "model"
			}
			if message.ToolCalls != nil {
				for _, call := range *message.ToolCalls {
					arguments := try.Value(decodeToolArguments(call.Arguments))
					function := map[string]any{"name": call.Name, "args": arguments}
					if !strings.HasPrefix(call.Id, "gemini.call.") {
						function["id"] = call.Id
					}
					part := map[string]any{"functionCall": function}
					if call.Signature != nil {
						part["thoughtSignature"] = *call.Signature
					}
					parts = append(parts, part)
					callNames[call.Id] = call.Name
				}
			}
			if message.Role == "tool" {
				role = "user"
				response := map[string]any{}
				if json.Unmarshal([]byte(message.Content), &response) != nil || response == nil {
					response = map[string]any{"content": message.Content}
				}
				function := map[string]any{"name": callNames[*message.ToolCallId], "response": response}
				if !strings.HasPrefix(*message.ToolCallId, "gemini.call.") {
					function["id"] = *message.ToolCallId
				}
				parts = []map[string]any{{"functionResponse": function}}
			}
			if len(contents) > 0 && contents[len(contents)-1]["role"] == role {
				last := contents[len(contents)-1]
				last["parts"] = append(last["parts"].([]map[string]any), parts...)
				continue
			}
			contents = append(contents, map[string]any{"role": role, "parts": parts})
		}
		payload := map[string]any{"contents": contents, "generationConfig": map[string]any{"maxOutputTokens": input.MaximumOutputTokens}}
		if len(systemParts) > 0 {
			payload["systemInstruction"] = map[string]any{"parts": systemParts}
		}
		addProviderTools(payload, input.Tools, input.ToolChoice, "gemini")
		body = payload
		if input.Stream {
			method = "streamGenerateContent"
		}
	}
	raw, err := json.Marshal(body)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "Gemini请求无法编码")
	return MapGeminiRequestResult{Body: string(raw), Method: method}, nil
}

// ServiceProviderContext只为media服务读取使用MG身份，不改本域原付费归属。
func ServiceProviderContext(ctx context.Context, op OperationContext) context.Context {
	op.CallerService = "model-gateway"
	op.Actor = platform.AuthContext{Kind: "service", SubjectID: "model-gateway", SiteID: op.Actor.SiteID, Grants: []string{}, ExpiresAt: op.Deadline}
	return platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
}
func AuthorizeImages(ctx context.Context, op OperationContext, messages []gen.GatewayMessage) (_ map[string]int, caught error) {
	defer try.Return(&caught)
	versions := make(map[string]int)
	options := try.Value(gatewayruntime.ExecutionDependencies())
	for _, message := range messages {
		if message.Parts == nil {
			continue
		}
		for _, part := range *message.Parts {
			if part.Kind == "text" {
				continue
			}
			asset := try.Value(MediaPartAsset(part))
			key := ImageKey(asset)
			if _, exists := versions[key]; exists {
				continue
			}
			try.RejectIf(options.Media == nil || options.Validators["MediaReadAssetResult"] == nil, platform.CodeDependencyUnavailable, false, "视觉资源权威未装配")
			raw := try.Value(options.Media.ReadAsset(ServiceProviderContext(ctx, op), asset.AssetId))
			var response struct {
				Asset struct {
					Ref struct {
						AssetID   string `json:"assetId"`
						Version   int    `json:"version"`
						Hash      string `json:"sha256"`
						MediaType string `json:"mediaType"`
						ByteSize  int    `json:"byteSize"`
					} `json:"ref"`
					SiteID string `json:"siteId"`
					State  string `json:"state"`
				} `json:"asset"`
			}
			try.RejectIf(options.Validators["MediaReadAssetResult"](raw) != nil || json.Unmarshal(raw, &response) != nil, platform.CodeIntegrityError, false, "视觉资源元数据不符合权威合同")
			ref := response.Asset.Ref
			if response.Asset.SiteID != op.Actor.SiteID || response.Asset.State != "ready" || ref.AssetID != asset.AssetId || ref.Hash != asset.Sha256 || ref.MediaType != asset.MediaType || ref.ByteSize != asset.ByteSize || ref.Version < 0 {
				if os.Getenv("NW_DEBUG") != "" {
					fmt.Fprintf(os.Stderr, "视觉资源核对不符 站点=%s/%s 状态=%s 引用=%+v 请求=%+v\n", response.Asset.SiteID, op.Actor.SiteID, response.Asset.State, ref, asset)
				}
				return nil, platform.NewError(platform.CodeStaleResult, false, "视觉资源内容、身份或授权已变化")
			}
			versions[key] = ref.Version
		}
	}
	return versions, nil
}
func LoadImages(ctx context.Context, op OperationContext, messages []gen.GatewayMessage, versions map[string]int) (_ map[string][]byte, caught error) {
	defer try.Return(&caught)
	result := make(map[string][]byte)
	options := try.Value(gatewayruntime.ExecutionDependencies())
	total := 0
	for _, message := range messages {
		if message.Parts == nil {
			continue
		}
		for _, part := range *message.Parts {
			if part.Kind == "text" {
				continue
			}
			asset := try.Value(MediaPartAsset(part))
			key := ImageKey(asset)
			if _, exists := result[key]; exists {
				continue
			}
			version, exists := versions[key]
			try.RejectIf(!exists, platform.CodeIntegrityError, false, "视觉资源没有accepted时固定的授权版本")
			try.RejectIf(asset.ByteSize < 1 || asset.ByteSize > 24<<20 || total+asset.ByteSize > 24<<20, platform.CodeBudgetExceeded, false, "内联视觉资源超过32MiB请求编码预算")
			try.RejectIf(options.MediaBytes == nil, platform.CodeDependencyUnavailable, false, "视觉资源字节权威未装配")
			response := try.Value(options.MediaBytes.ReadAssetBytes(ServiceProviderContext(ctx, op), asset.AssetId, url.Values{"version": {strconv.Itoa(version)}}))
			data := try.Value(ReadImageBytes(response, asset))
			result[key] = data
			total += len(data)
		}
	}
	return result, nil
}
func ReadImageBytes(response *http.Response, asset gen.AssetRef) (_ []byte, caught error) {
	defer try.Return(&caught)
	try.RejectIf(response == nil || response.Body == nil, platform.CodeIntegrityError, false, "视觉资源响应缺少正文")
	defer response.Body.Close()
	try.RejectIf(response.StatusCode != http.StatusOK, platform.CodeStaleResult, false, "视觉资源未返回完整授权字节")
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	try.RejectIf(err != nil || mediaType != asset.MediaType, platform.CodeIntegrityError, false, "视觉资源实际MIME不一致")
	data, err := io.ReadAll(io.LimitReader(response.Body, int64(asset.ByteSize)+1))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, false, "视觉资源字节读取未完成")
	try.RejectIf(len(data) != asset.ByteSize || platform.HashBytes(data) != asset.Sha256, platform.CodeIntegrityError, false, "视觉资源实际字节/hash不一致")
	try.RejectIf(asset.MediaType == "application/pdf" && !bytes.HasPrefix(data, []byte("%PDF-")), platform.CodeIntegrityError, false, "原生PDF字节头不符合MIME，不能伪装其他附件")
	return data, nil
}

// MediaPartAsset仅接受真实图像或原生PDF引用，不将附件伪装成图像。
func MediaPartAsset(part gen.GatewayPart) (gen.AssetRef, error) {
	if part.Kind == "image" && part.Image != nil {
		return *part.Image, nil
	}
	if part.Kind == "file" && part.File != nil {
		if part.File.MediaType != "application/pdf" {
			return gen.AssetRef{}, platform.NewError(platform.CodeUnsupportedCapability, false, "当前原生文件仅支持application/pdf")
		}
		return *part.File, nil
	}
	return gen.AssetRef{}, platform.NewError(platform.CodeIntegrityError, false, "媒体片段缺少对应的唯一固定资源引用")
}

type ParseRerankResponseInput struct {
	CandidateIDs []string `json:"candidateIds"`
	ResponseBody string   `json:"responseBody"`
}
type ParseRerankResponseResult struct {
	OrderedIDs []string `json:"orderedIds"`
}

func ParseRerankResponse(ctx context.Context, op OperationContext, input ParseRerankResponseInput) (_ ParseRerankResponseResult, caught error) {
	defer try.Return(&caught)
	type ranked struct {
		Index *int     `json:"index"`
		Score *float64 `json:"relevance_score"`
	}
	var response struct {
		Results []ranked `json:"results"`
	}
	try.RejectIf(json.Unmarshal([]byte(input.ResponseBody), &response) != nil || response.Results == nil, platform.CodeUnsupportedSchema, false, "重排响应缺少results")
	seen := make(map[int]bool)
	for _, item := range response.Results {
		try.RejectIf(item.Index == nil || item.Score == nil || *item.Index < 0 || *item.Index >= len(input.CandidateIDs) || seen[*item.Index] || math.IsNaN(*item.Score) || math.IsInf(*item.Score, 0), platform.CodeIntegrityError, false, "重排响应index重复、越界或分数非有限")
		seen[*item.Index] = true
	}
	sort.SliceStable(response.Results, func(i, j int) bool { return *response.Results[i].Score > *response.Results[j].Score })
	result := ParseRerankResponseResult{OrderedIDs: make([]string, 0, len(input.CandidateIDs))}
	for _, item := range response.Results {
		result.OrderedIDs = append(result.OrderedIDs, input.CandidateIDs[*item.Index])
	}
	for index, id := range input.CandidateIDs {
		if !seen[index] {
			result.OrderedIDs = append(result.OrderedIDs, id)
		}
	}
	return result, nil
}
