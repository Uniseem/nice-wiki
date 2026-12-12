// Package tokens 提供不读取正文存储、不调用供应方的保守文本预算。
package tokens

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"slices"

	"github.com/tiktoken-go/tokenizer"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/catalog"
	"nice-wiki/modules/model-gateway/internal/gen"
)

type OperationContext = platform.OperationContext
type EstimateTokensInput struct {
	ModelId  string               `json:"modelId"`
	Texts    []string             `json:"texts"`
	Messages []gen.GatewayMessage `json:"messages"`
	Tools    *[]gen.GatewayTool   `json:"tools,omitempty"`
}
type EstimateTokensResult struct {
	InputTokens      int    `json:"inputTokens"`
	EstimatorVersion string `json:"estimatorVersion"`
}

// EstimateTokens 使用已确认的UTF8回退规则；文本无内置tokenizer；非文本用模型明确完整输入窗口保守预留。
func EstimateTokens(ctx context.Context, op OperationContext, input EstimateTokensInput) (_ EstimateTokensResult, caught error) {
	defer try.Return(&caught)
	size := 0
	hasMedia, hasFile := false, false
	for _, text := range input.Texts {
		size += len(text)
	}
	for _, message := range input.Messages {
		try.RejectIf(len(message.Content) > 65536, platform.CodeValidation, false, "单条消息正文超过UTF8字节预算")
		size += len(message.Content)
		if message.ToolCalls != nil {
			raw, _ := json.Marshal(message.ToolCalls)
			size += len(raw)
		}
		if message.ToolCallId != nil {
			size += len(*message.ToolCallId)
		}
		if message.Parts != nil {
			for _, part := range *message.Parts {
				if part.Kind != "text" {
					hasMedia = true
					if part.Kind == "file" {
						hasFile = true
					}
					continue
				}
				size += len(*part.Text)
			}
		}
	}
	if input.Tools != nil {
		raw, _ := json.Marshal(input.Tools)
		size += len(raw)
	}
	if hasMedia {
		model := try.Value(catalog.ReadInputBudgetModel(ctx, op, input.ModelId))
		try.RejectIf(!slices.Contains(model.Capabilities, "vision") || (hasFile && !slices.Contains(model.Capabilities, "file")), platform.CodeUnsupportedCapability, false, "媒体预算须模型明确vision/file能力")
		return EstimateTokensResult{InputTokens: model.MaxInputTokens, EstimatorVersion: "fixed-model-input-window-v1"}, nil
	}
	return EstimateTokensResult{InputTokens: platform.EstimateInputTokens(size, len(input.Messages)), EstimatorVersion: "utf8-half-message32-six-fifths-v1"}, nil
}

// NewTokenHandlers 只绑定localization免费文本估算，严格结构与服务身份由公共入口建立。
func NewTokenHandlers() map[string]http.Handler {
	return map[string]http.Handler{"estimateTokens": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		op, _ := platform.OperationContextFrom(r.Context())
		if op.CallerService != "localization" || op.Actor.Kind != "service" || op.Actor.SubjectID != "localization" {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeForbidden, false, "文本预算只允许localization纯服务"), op.RequestID))
			return
		}
		var input EstimateTokensInput
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "文本预算输入不可读"), op.RequestID))
			return
		}
		result, err := EstimateTokens(r.Context(), op, input)
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_ = json.NewEncoder(w).Encode(result)
	})}
}

// ValidateEmbeddingSpace核对MG原空间身份和原始有限向量；默认none，不擅自L2归一化。
type ValidateEmbeddingSpaceInput struct {
	Space   gen.EmbeddingSpace `json:"space"`
	Vectors [][]float64        `json:"vectors"`
}
type ValidateEmbeddingSpaceResult struct {
	Valid            bool   `json:"valid"`
	EmbeddingSpaceID string `json:"embeddingSpaceId"`
}

func ValidateEmbeddingSpace(ctx context.Context, op OperationContext, input ValidateEmbeddingSpaceInput) (_ ValidateEmbeddingSpaceResult, caught error) {
	defer try.Return(&caught)
	model := catalog.Model{ProviderId: input.Space.Provider, ProviderModelVersion: input.Space.ModelVersion, Dimension: input.Space.Dimensions, PreprocessorVersion: input.Space.PreprocessingVersion}
	space := try.Value(catalog.ModelEmbeddingSpace(model))
	try.RejectIf(space.SpaceID != input.Space.SpaceId, platform.CodeIntegrityError, false, "嵌入空间摘要与原五字段身份不一致")
	for _, vector := range input.Vectors {
		try.RejectIf(len(vector) != space.Dimensions, platform.CodeIntegrityError, false, "向量维度与固定空间不一致")
		for _, component := range vector {
			try.RejectIf(math.IsNaN(component) || math.IsInf(component, 0), platform.CodeIntegrityError, false, "向量存在非有限分量")
		}
	}
	return ValidateEmbeddingSpaceResult{Valid: true, EmbeddingSpaceID: space.SpaceID}, nil
}

type TokenizeTextInput struct {
	ModelID string `json:"modelId"`
	Text    string `json:"text"`
}

type TokenizeTextResult struct {
	EmbeddingSpace   catalog.EmbeddingSpace `json:"embeddingSpace"`
	TokenizerVersion string                 `json:"tokenizerVersion"`
	TokenCount       int                    `json:"tokenCount"`
	ByteTokenEnds    []int                  `json:"byteTokenEnds"`
	TextHash         platform.Hash          `json:"textHash"`
}

// TokenizeText 使用模型不可变声明中的离线BPE；不创建调用或费用记录。
func TokenizeText(ctx context.Context, op OperationContext, input TokenizeTextInput) (_ TokenizeTextResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "knowledge" || op.Actor.Kind != "service" || op.Actor.SubjectID != "knowledge", platform.CodeForbidden, false, "分词只允许知识纯服务")
	try.RejectIf(len(input.Text) > 4<<20, platform.CodeValidation, false, "分词正文超过4MiB字节预算")
	model := try.Value(catalog.ReadTokenizerModel(ctx, op, input.ModelID))
	space := try.Value(catalog.ModelEmbeddingSpace(model))
	var encoding tokenizer.Encoding
	switch model.PreprocessorVersion {
	case "none;tiktoken-go@v0.7.0;cl100k_base":
		encoding = tokenizer.Cl100kBase
	case "none;tiktoken-go@v0.7.0;o200k_base":
		encoding = tokenizer.O200kBase
	default:
		return TokenizeTextResult{}, platform.NewError(platform.CodeDependencyUnavailable, false, "模型没有受支持的固定分词声明")
	}
	codec, err := tokenizer.Get(encoding)
	try.RejectIf(err != nil, platform.CodeInternal, false, "固定分词器无法装配")
	ids, pieces, err := codec.Encode(input.Text)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "文本无法按固定分词器编码")
	// 真实BPE可在一个Unicode字符中间结束；调用方据原始token序号选择合法字符边界。
	ends := make([]int, 0, len(pieces))
	offset := 0
	for _, piece := range pieces {
		end := offset + len(piece)
		try.RejectIf(len(piece) == 0 || end > len(input.Text) || input.Text[offset:end] != piece, platform.CodeIntegrityError, false, "分词字节片与输入不一致")
		ends = append(ends, end)
		offset = end
	}
	try.RejectIf(offset != len(input.Text) || len(ids) != len(ends), platform.CodeIntegrityError, false, "分词结果没有完整覆盖输入")
	sum := sha256.Sum256([]byte(input.Text))
	return TokenizeTextResult{EmbeddingSpace: space, TokenizerVersion: model.PreprocessorVersion, TokenCount: len(ids), ByteTokenEnds: ends, TextHash: hex.EncodeToString(sum[:])}, nil
}

// NewTokenizerHandlers 由公共严格校验入口绑定免费分词操作。
func NewTokenizerHandlers() map[string]http.Handler {
	return map[string]http.Handler{"tokenizeText": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		op, _ := platform.OperationContextFrom(r.Context())
		var input TokenizeTextInput
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "分词输入不可读"), op.RequestID))
			return
		}
		result, err := TokenizeText(r.Context(), op, input)
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_ = json.NewEncoder(w).Encode(result)
	})}
}
