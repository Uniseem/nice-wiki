package extract

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/source"
	"strings"
	"unicode/utf8"
)

type DescribeAttachmentInput struct {
	ExtractionID string                 `json:"extractionId"`
	Asset        platform.AssetRef      `json:"asset"`
	Source       source.AssetSource     `json:"source"`
	SourceText   string                 `json:"sourceText,omitempty"`
	Memory       platform.MemoryContext `json:"memory"`
	LeaseID      string                 `json:"leaseId"`
}
type DescribeAttachmentResult struct {
	Extraction Extraction `json:"extraction"`
}

// DescribeAttachment PDF原生文件分支只用于已批准的附件任务，不作为无文字PDF的自动OCR回退。
func DescribeAttachment(ctx context.Context, op OperationContext, input DescribeAttachmentInput) (_ DescribeAttachmentResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!SameAsset(input.Asset, input.Source), platform.CodeIntegrityError, false, "附件原资源与授权版本不一致")
	raw := try.Value(DownloadExtractionAsset(ctx, op, input.Source))
	task, tier, capability := "knowledge.describe", "fast", platform.CapabilityChat
	var parts []platform.GatewayPart
	text := input.SourceText
	switch input.Asset.MediaType {
	case "text/plain", "text/markdown", "text/csv", "application/json":
		try.RejectIf(!utf8.Valid(raw) || strings.ContainsRune(string(raw), 0), platform.CodeUnsupportedSchema, false, "文本附件编码不支持")
		original := string(raw)
		try.RejectIf(text != "" && text != original, platform.CodeIntegrityError, false, "文本附件来源不完整或被替换")
		text = original
	case "application/pdf":
		if text == "" {
			task = "knowledge.extract-attachment"
			tier = "vision"
			capability = platform.CapabilityVision
			parts = []platform.GatewayPart{{Kind: "file", File: &input.Asset}}
		}
	default:
		return DescribeAttachmentResult{}, platform.NewError(platform.CodeUnsupportedCapability, false, "模型未声明此附件格式的原生受控输入")
	}
	try.RejectIf(text != "" && utf8.RuneCountInString(text) > 65536, platform.CodeValidation, false, "完整附件文字超过模型消息预算")
	limit := int64(800)
	if task == "knowledge.extract-attachment" {
		limit = 1500
	}
	extraction := try.Value(DescribeResource(ctx, op, input.ExtractionID, input.Source, input.Memory, task, tier, capability, text, parts, limit))
	return DescribeAttachmentResult{Extraction: extraction}, nil
}
