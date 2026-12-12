package answer

import (
	"context"
	"math"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type AcquireQueryEmbeddingInput struct {
	CanonicalQuestion string             `json:"canonicalQuestion"`
	Space             gen.EmbeddingSpace `json:"space"`
}
type AcquireQueryEmbeddingResult struct {
	Embedding qaruntime.QueryEmbedding `json:"embedding"`
}

func AcquireQueryEmbedding(ctx context.Context, op OperationContext, input AcquireQueryEmbeddingInput) (_ AcquireQueryEmbeddingResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Knowledge == nil, platform.CodeDependencyUnavailable, false, "知识查询嵌入权威未装配")
	try.RejectIf(op.CostClass == platform.CostClassQA && runtime.Permit() == nil, platform.CodeForbidden, false, "查询嵌入缺少已消费准入许可")
	queryHash := platform.HashBytes([]byte(input.CanonicalQuestion))
	key := "qa.query." + platform.HashBytes([]byte(op.RootOperationID+":"+queryHash+":"+input.Space.SpaceId))
	raw := try.Value(runtime.Knowledge.CreateQueryEmbedding(qaruntime.ServiceReadContext(ctx, op), struct {
		Query  string                    `json:"query"`
		Space  gen.EmbeddingSpace        `json:"space"`
		Key    string                    `json:"idempotencyKey"`
		Permit *platform.AdmissionPermit `json:"admissionPermit,omitempty"`
	}{input.CanonicalQuestion, input.Space, key, runtime.Permit()}))
	var result AcquireQueryEmbeddingResult
	try.Check(qaruntime.DecodeResponse(runtime, "KnowledgeCreateQueryEmbeddingResult", raw, &result))
	embedding := result.Embedding
	try.RejectIf(embedding.QueryHash != queryHash || embedding.Space != input.Space || embedding.DataEpoch != op.DataEpoch || len(embedding.Vector) != input.Space.Dimensions, platform.CodeIntegrityError, false, "查询嵌入身份、空间或维度不一致")
	for _, value := range embedding.Vector {
		try.RejectIf(math.IsNaN(value) || math.IsInf(value, 0), platform.CodeIntegrityError, false, "查询嵌入包含非有限分量")
	}
	encoded, _ := platform.CanonicalJSON(embedding.Vector)
	try.RejectIf(platform.HashBytes(encoded) != embedding.VectorHash, platform.CodeIntegrityError, false, "查询嵌入摘要不一致")
	return result, nil
}
