package search

import (
	"context"
	"sort"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
)

type ReadSectionsInput = gen.ReadSectionsInput
type ReadSectionsResult = gen.ReadSectionsResult
type ReadDocumentChunksInput = gen.ReadDocumentChunksInput
type ReadDocumentChunksResult = gen.ReadDocumentChunksResult

// ReadSections 仅从 active 快照选精确引用，任一旧来源使整次读取失败。
func ReadSections(ctx context.Context, op OperationContext, input ReadSectionsInput) (_ ReadSectionsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(input.ChunkIds) > 20, platform.CodeValidation, false, "一次最多读取二十个证据块")
	snapshot := try.Value(activeSnapshot(ctx, op))
	refs := make(map[string]bool)
	for _, ref := range input.DocumentRefs {
		refs[publicationKey(ref)] = true
	}
	byID := make(map[string]gen.Chunk)
	for _, row := range snapshot.Rows {
		byID[row.Chunk.ChunkId] = row.Chunk
	}
	candidates := make([]gen.Candidate, 0, len(input.ChunkIds))
	for _, id := range input.ChunkIds {
		chunk, ok := byID[id]
		try.RejectIf(!ok, platform.CodeNotFound, false, "证据块不是当前活动索引")
		try.RejectIf(!refs[publicationKey(chunk.Document)], platform.CodeStaleResult, false, "证据块来源与调用引用不一致")
		candidates = append(candidates, gen.Candidate{Chunk: chunk})
	}
	validated := try.Value(ValidateCandidates(ctx, op, ValidateCandidatesInput{Candidates: candidates}))
	try.RejectIf(len(validated.Candidates) != len(candidates), platform.CodeStaleResult, false, "证据来源已撤回或被替换")
	result := ReadSectionsResult{Chunks: make([]gen.Chunk, 0, len(candidates))}
	for _, candidate := range validated.Candidates {
		result.Chunks = append(result.Chunks, candidate.Chunk)
	}
	try.Check(ValidateSectionSources(ctx, op, result.Chunks))
	return result, nil
}

// ReadDocumentChunks 按文档读出活动索引里的全部分块（文内顺序），供问答把路由选中的文档整篇交给回答模型。
// 按请求顺序装入 tokenCount 预算：装不下的文档截断并标记，之后的文档不再给；已撤回或被替换的文档跳过。
func ReadDocumentChunks(ctx context.Context, op OperationContext, input ReadDocumentChunksInput) (_ ReadDocumentChunksResult, caught error) {
	defer try.Return(&caught)
	snapshot := try.Value(activeSnapshot(ctx, op))
	byDocument := map[string][]gen.Chunk{}
	for _, row := range snapshot.Rows {
		byDocument[row.Chunk.Document.DocumentId] = append(byDocument[row.Chunk.Document.DocumentId], row.Chunk)
	}
	result := ReadDocumentChunksResult{Documents: []gen.DocumentChunks{}, IndexVersionHash: snapshot.VersionHash}
	budget := input.MaximumTokens
	for _, id := range input.DocumentIds {
		chunks := byDocument[id]
		if len(chunks) == 0 {
			continue
		}
		sort.Slice(chunks, func(i, j int) bool { return chunks[i].Ordinal < chunks[j].Ordinal })
		candidates := make([]gen.Candidate, len(chunks))
		for i, chunk := range chunks {
			candidates[i] = gen.Candidate{Chunk: chunk}
		}
		validated := try.Value(ValidateCandidates(ctx, op, ValidateCandidatesInput{Candidates: candidates}))
		if len(validated.Candidates) != len(candidates) {
			continue
		}
		document := gen.DocumentChunks{DocumentId: id, Chunks: []gen.Chunk{}}
		for _, chunk := range chunks {
			if chunk.TokenCount > budget {
				document.Truncated = true
				break
			}
			budget -= chunk.TokenCount
			document.Chunks = append(document.Chunks, chunk)
		}
		if len(document.Chunks) == 0 {
			break
		}
		try.Check(ValidateSectionSources(ctx, op, document.Chunks))
		result.Documents = append(result.Documents, document)
		if document.Truncated {
			break
		}
	}
	return result, nil
}
