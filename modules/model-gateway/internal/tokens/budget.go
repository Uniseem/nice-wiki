// Package tokens 提供不读取正文存储、不调用供应方的保守文本预算。
package tokens

import (
	"context"
	"encoding/json"
	"math"
	"slices"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/catalog"
	"nice-wiki/modules/model-gateway/internal/gen"
)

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
func EstimateTokens(ctx context.Context, op platform.OperationContext, input EstimateTokensInput) (_ EstimateTokensResult, caught error) {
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

// ValidateEmbeddingSpace核对MG原空间身份和原始有限向量；默认none，不擅自L2归一化。
type ValidateEmbeddingSpaceInput struct {
	Space   gen.EmbeddingSpace `json:"space"`
	Vectors [][]float64        `json:"vectors"`
}
type ValidateEmbeddingSpaceResult struct {
	Valid            bool   `json:"valid"`
	EmbeddingSpaceID string `json:"embeddingSpaceId"`
}

func ValidateEmbeddingSpace(ctx context.Context, op platform.OperationContext, input ValidateEmbeddingSpaceInput) (_ ValidateEmbeddingSpaceResult, caught error) {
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
