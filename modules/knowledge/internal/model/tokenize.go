package model

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
)

type TokenizeSourceInput struct {
	ModelID string             `json:"modelId"`
	Space   gen.EmbeddingSpace `json:"space"`
	Text    string             `json:"text"`
}
type TokenizeSourceResult struct {
	TokenEnds  []int `json:"tokenEnds"`
	TokenCount int   `json:"tokenCount"`
}

// TokenizeSource 只调用免费真实BPE端口，核完整空间与原文字节，不猜测分词。
func TokenizeSource(ctx context.Context, op OperationContext, input TokenizeSourceInput) (_ TokenizeSourceResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(modelRuntimeKey{}).(ModelRuntime)
	try.RejectIf(!ok || runtime.Raw == nil || runtime.ValidateTokenization == nil, platform.CodeDependencyUnavailable, false, "真实分词端口未装配")
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	raw, err := runtime.Raw.TokenizeText(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), struct {
		ModelID string `json:"modelId"`
		Text    string `json:"text"`
	}{input.ModelID, input.Text})
	try.Check(err)
	err = runtime.ValidateTokenization(raw)
	try.Check(err)
	var result struct {
		Space            gen.EmbeddingSpace `json:"embeddingSpace"`
		TokenizerVersion string             `json:"tokenizerVersion"`
		TokenCount       int                `json:"tokenCount"`
		TokenEnds        []int              `json:"byteTokenEnds"`
		TextHash         string             `json:"textHash"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Space != input.Space || result.TokenizerVersion != input.Space.PreprocessingVersion || result.TextHash != platform.HashBytes([]byte(input.Text)) || result.TokenCount != len(result.TokenEnds), platform.CodeIntegrityError, false, "真实分词来源、空间或计数不一致")
	previous := 0
	for _, end := range result.TokenEnds {
		try.RejectIf(end <= previous || end > len(input.Text), platform.CodeIntegrityError, false, "真实分词字节范围不一致")
		previous = end
	}
	try.RejectIf(previous != len(input.Text), platform.CodeIntegrityError, false, "真实分词未覆盖完整原文")
	return TokenizeSourceResult{TokenEnds: result.TokenEnds, TokenCount: result.TokenCount}, nil
}
