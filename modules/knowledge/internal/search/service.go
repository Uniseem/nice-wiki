// Package search 实现基准语言检索；所有候选须经 content 权威过滤后交付。
package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	qaruntime "nice-wiki/modules/knowledge/internal/model"
	"nice-wiki/modules/knowledge/internal/source"
)

type RetrieveInput = gen.RetrieveInput
type RetrieveResult = gen.RetrieveResult

// SnapshotRow 的来源、词项和向量来自同一个只读事务。
type SnapshotRow struct {
	Chunk  gen.Chunk
	Terms  map[string]int
	Length int
	Vector []float64
}
type Snapshot struct {
	SiteID, DataEpoch string
	Language          string
	Space             gen.EmbeddingSpace
	VersionHash       string
	Rows              []SnapshotRow
}
type SnapshotReader interface {
	ReadActiveSnapshot(context.Context, platform.OperationContext, gen.EmbeddingSpace) (Snapshot, error)
}

// Runtime 只由服务装配传入，不能从 HTTP 输入建立。
// Rerank 必须装配网关持久调用链，不能直接访问模型供应方。
type Runtime struct {
	Store                        SnapshotReader
	Content                      *serviceclient.ContentClient
	ValidatePublicationResult    func(json.RawMessage) error
	Space                        gen.EmbeddingSpace
	Language, EmbeddingProfileID string
	RerankProfileID              string
	RerankEnabled                bool
}
type runtimeKey struct{}
type snapshotKey struct{}

func NewSearchRuntime(runtime Runtime) (_ Runtime, caught error) {
	defer try.Return(&caught)
	validator := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "ContentValidatePublicationsResult"))
	runtime.ValidatePublicationResult = validator
	return runtime, nil
}
func WithSearchRuntime(ctx context.Context, runtime Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, runtime)
}
func searchRuntime(ctx context.Context) (Runtime, error) {
	runtime, ok := ctx.Value(runtimeKey{}).(Runtime)
	if !ok || runtime.Store == nil || runtime.Content == nil || runtime.ValidatePublicationResult == nil {
		return Runtime{}, platform.NewError(platform.CodeDependencyUnavailable, false, "检索运行依赖未装配")
	}
	return runtime, nil
}
func activeSnapshot(ctx context.Context, op platform.OperationContext) (_ Snapshot, caught error) {
	defer try.Return(&caught)
	if snapshot, ok := ctx.Value(snapshotKey{}).(Snapshot); ok {
		return snapshot, nil
	}
	runtime := try.Value(searchRuntime(ctx))
	snapshot := try.Value(runtime.Store.ReadActiveSnapshot(ctx, op, runtime.Space))
	if snapshot.Language == "" && len(snapshot.Rows) == 0 {
		snapshot.Language = runtime.Language
	}
	try.RejectIf(snapshot.SiteID != op.Actor.SiteID || snapshot.DataEpoch != op.DataEpoch || snapshot.Space != runtime.Space || snapshot.Language != runtime.Language, platform.CodeIntegrityError, false, "活动索引范围或空间不匹配")
	return snapshot, nil
}

// Retrieve 固定一次 active 快照，先权威过滤再重排，选材后再次核对可见性。
func Retrieve(ctx context.Context, op platform.OperationContext, input RetrieveInput) (_ RetrieveResult, caught error) {
	defer try.Return(&caught)
	var bindErr error
	ctx, bindErr = qaruntime.BindAdmissionPermit(ctx, op, input.AdmissionPermit)
	try.Check(bindErr)
	runtime, err := searchRuntime(ctx)
	try.Check(err)
	if input.Space.Provider == "unconfigured" || input.Space.SpaceId == "" {
		input.Space = runtime.Space
	}
	try.RejectIf(input.Space != runtime.Space || input.Language != runtime.Language, platform.CodeIntegrityError, false, "查询不是当前基准语言和空间")
	query := try.Value(NormalizeQuery(ctx, op, NormalizeQueryInput{Query: input.Query, Language: input.Language}))
	snapshot := try.Value(activeSnapshot(ctx, op))
	ctx = context.WithValue(ctx, snapshotKey{}, snapshot)
	// 问答按文档路由选出的文档：只在这些文档里检索。
	documents := map[string]bool{}
	if input.DocumentIds != nil {
		for _, id := range *input.DocumentIds {
			documents[string(id)] = true
		}
	}
	lexical := try.Value(SearchLexical(ctx, op, SearchLexicalInput{Normalized: query.Normalized, Language: input.Language, Limit: 80, Documents: documents}))
	vector := SearchVectorResult{Candidates: make([]gen.Candidate, 0)}
	if !input.LexicalOnly {
		var embedding []float64
		if input.Embedding != nil {
			provided := input.Embedding
			for _, value := range provided.Vector {
				embedding = append(embedding, float64(value))
			}
			try.RejectIf(provided.QueryHash != query.QueryHash || provided.DataEpoch != op.DataEpoch || provided.Space != input.Space || !validVector(embedding, input.Space.Dimensions), platform.CodeIntegrityError, false, "复用查询嵌入身份不一致")
			raw, err := platform.CanonicalJSON(provided.Vector)
			try.RejectIf(err != nil || platform.HashBytes(raw) != provided.VectorHash, platform.CodeIntegrityError, false, "复用查询向量摘要不一致")
		} else {
			result := try.Value(EmbedQuery(ctx, op, EmbedQueryInput{Normalized: query.Normalized, Space: input.Space, ProfileID: runtime.EmbeddingProfileID, AdmissionPermit: input.AdmissionPermit}))
			embedding = result.Vector
		}
		vector, err = SearchVector(ctx, op, SearchVectorInput{Vector: embedding, Space: input.Space, Limit: 80, Documents: documents})
		try.Check(err)
	}
	fused := try.Value(FuseCandidates(ctx, op, FuseCandidatesInput{Lexical: lexical.Candidates, Vector: vector.Candidates, Limit: 40}))
	visible := try.Value(ValidateCandidates(ctx, op, ValidateCandidatesInput{Candidates: fused.Candidates}))
	candidates := visible.Candidates
	// 访客全文搜索要求不重排（SkipRerank）：按关键词与向量融合后的排名直接选材，省一次模型调用。
	if len(candidates) > 0 && runtime.RerankEnabled && (input.SkipRerank == nil || !*input.SkipRerank) {
		reranked := try.Value(RerankCandidates(ctx, op, RerankCandidatesInput{Query: query.Normalized, Candidates: candidates, ProfileID: runtime.RerankProfileID}))
		candidates = reranked.Candidates
	}
	selected := try.Value(SelectContext(ctx, op, SelectContextInput{Candidates: candidates, MaximumTokens: input.MaximumTokens, MaximumChunks: 8}))
	visible, err = ValidateCandidates(ctx, op, ValidateCandidatesInput{Candidates: selected.Candidates})
	try.Check(err)
	return RetrieveResult{Result: gen.SearchResult{Candidates: visible.Candidates, Space: snapshot.Space, IndexVersionHash: snapshot.VersionHash, Degraded: input.LexicalOnly, Truncated: selected.Truncated || len(visible.Candidates) < len(selected.Candidates)}}, nil
}

// publicationKey 绑定引用全部字段，不把同文档旧修订合并为一个身份。
func publicationKey(reference gen.PublishedRevisionRef) string {
	raw, _ := json.Marshal(reference)
	return string(raw)
}
func sortedSnapshotRows(rows []SnapshotRow) {
	sort.Slice(rows, func(i, j int) bool { return rows[i].Chunk.ChunkId < rows[j].Chunk.ChunkId })
}

// SQLSnapshotReader 只读取本域私有 SQL 索引；事务固定快照后把材料载入内存。
type SQLSnapshotReader struct{ DB *sql.DB }

func (reader SQLSnapshotReader) ReadActiveSnapshot(ctx context.Context, op platform.OperationContext, requested gen.EmbeddingSpace) (_ Snapshot, caught error) {
	defer try.Return(&caught)
	tx, err := reader.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "活动索引读取失败")
	defer tx.Rollback()
	snapshot := Snapshot{Rows: make([]SnapshotRow, 0), Space: requested}
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&snapshot.SiteID, &snapshot.DataEpoch) != nil, platform.CodeIntegrityError, false, "活动索引身份缺失")
	try.RejectIf(snapshot.SiteID != op.Actor.SiteID || snapshot.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "活动索引站点或代次已改变")
	rows, err := tx.QueryContext(ctx, `SELECT build_id,generation FROM active_indexes WHERE site_id=? AND data_epoch=? AND space_id=? ORDER BY document_id`, snapshot.SiteID, snapshot.DataEpoch, requested.SpaceId)
	try.IO(err, platform.CodeInternal, false, "活动代数读取失败")
	type active struct {
		id         string
		generation int
	}
	activeBuilds := make([]active, 0)
	for rows.Next() {
		var entry active
		if err := rows.Scan(&entry.id, &entry.generation); err != nil {
			rows.Close()
			return Snapshot{}, platform.NewError(platform.CodeInternal, false, "活动代数损坏")
		}
		activeBuilds = append(activeBuilds, entry)
	}
	err = rows.Err()
	rows.Close()
	try.IO(err, platform.CodeInternal, false, "活动代数读取中断")
	manifest := make([]string, 0, len(activeBuilds))
	seen := make(map[string]bool)
	for _, active := range activeBuilds {
		record := try.Value(indexer.ReadBuildRecord(ctx, tx, op, active.id))
		try.RejectIf(string(record.Build.State) != "active" || record.Build.Generation != active.generation || record.Build.Space != requested, platform.CodeIntegrityError, false, "活动代数指针或空间不一致")
		try.RejectIf(snapshot.Language != "" && snapshot.Language != record.Language, platform.CodeIntegrityError, false, "活动代数基准语言不一致")
		snapshot.Language = record.Language
		entries, hash := try.Pair(indexer.ReadGeneration(ctx, tx, record))
		try.RejectIf(hash != record.ManifestHash, platform.CodeIntegrityError, false, "活动代数清单摘要不一致")
		manifest = append(manifest, active.id+":"+hash)
		for _, entry := range entries {
			try.RejectIf(seen[entry.Chunk.ChunkId], platform.CodeIntegrityError, false, "活动分块标识重复")
			seen[entry.Chunk.ChunkId] = true
			snapshot.Rows = append(snapshot.Rows, SnapshotRow{Chunk: entry.Chunk, Terms: entry.Terms, Length: entry.Length, Vector: entry.Vector})
		}
	}
	raw, _ := platform.CanonicalJSON(struct {
		Space  gen.EmbeddingSpace
		Builds []string
	}{requested, manifest})
	snapshot.VersionHash = platform.HashBytes(raw)
	sortedSnapshotRows(snapshot.Rows)
	return snapshot, nil
}

type NormalizeQueryInput struct {
	Query    string `json:"query"`
	Language string `json:"language"`
}
type NormalizeQueryResult struct {
	Normalized string `json:"normalized"`
	QueryHash  string `json:"queryHash"`
}

// NormalizeQuery 保留大小写、统一换行和 NFC；摘要只绑定规范后的查询。
func NormalizeQuery(ctx context.Context, op platform.OperationContext, input NormalizeQueryInput) (_ NormalizeQueryResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!utf8.ValidString(input.Query) || len(input.Query) > 8192 || utf8.RuneCountInString(input.Query) > 2048, platform.CodeValidation, false, "查询超过字符或字节预算")
	query := strings.TrimSpace(norm.NFC.String(strings.ReplaceAll(strings.ReplaceAll(input.Query, "\r\n", "\n"), "\r", "\n")))
	try.RejectIf(query == "" || len(query) > 8192 || utf8.RuneCountInString(query) > 2048, platform.CodeValidation, false, "规范查询为空或超过预算")
	return NormalizeQueryResult{Normalized: query, QueryHash: platform.HashBytes([]byte(query))}, nil
}

type EmbedQueryInput struct {
	AdmissionPermit *gen.AdmissionPermit `json:"admissionPermit,omitempty"`
	Normalized      string               `json:"normalized"`
	Space           gen.EmbeddingSpace   `json:"space"`
	ProfileID       string               `json:"profileId"`
}
type EmbedQueryResult struct {
	Vector []float64          `json:"vector"`
	Space  gen.EmbeddingSpace `json:"space"`
}

// EmbedQuery 只接受网关返回的完整同空间向量，付费执行交由装配的网关调用链。
func EmbedQuery(ctx context.Context, op platform.OperationContext, input EmbedQueryInput) (_ EmbedQueryResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(searchRuntime(ctx))
	try.RejectIf(runtime.EmbeddingProfileID != input.ProfileID, platform.CodeIntegrityError, false, "查询嵌入档位不匹配")
	embedded := try.Value(CreateQueryEmbedding(ctx, op, CreateQueryEmbeddingInput{Query: input.Normalized, Space: input.Space, AdmissionPermit: input.AdmissionPermit, IdempotencyKey: "query." + platform.HashBytes([]byte(op.RootOperationID+":"+input.Space.SpaceId+":"+input.Normalized))}))
	result := EmbedQueryResult{Vector: embedded.Embedding.Vector, Space: embedded.Embedding.Space}
	try.RejectIf(result.Space != input.Space || !validVector(result.Vector, input.Space.Dimensions), platform.CodeIntegrityError, false, "查询嵌入空间或向量不一致")
	try.IO(ctx.Err(), platform.CodeInternal, false, "嵌入已停止")
	return result, nil
}

type SelectContextInput struct {
	Candidates    []gen.Candidate `json:"candidates"`
	MaximumTokens int             `json:"maximumTokens"`
	MaximumChunks int             `json:"maximumChunks"`
}
type SelectContextResult struct {
	Candidates []gen.Candidate `json:"candidates"`
	Truncated  bool            `json:"truncated"`
}

// SelectContext 保留整块和原始顺序，每文档最多三块；跳过的块明确记截断。
func SelectContext(ctx context.Context, op platform.OperationContext, input SelectContextInput) (SelectContextResult, error) {
	if input.MaximumTokens < 0 || input.MaximumChunks < 0 || input.MaximumChunks > 20 {
		return SelectContextResult{}, platform.NewError(platform.CodeValidation, false, "上下文预算不合法")
	}
	result := SelectContextResult{Candidates: make([]gen.Candidate, 0)}
	perDocument := make(map[string]int)
	seen := make(map[string]bool)
	remaining := input.MaximumTokens
	for _, candidate := range input.Candidates {
		id := candidate.Chunk.ChunkId
		if seen[id] {
			continue
		}
		seen[id] = true
		document := candidate.Chunk.Document.DocumentId
		if perDocument[document] >= 3 || len(result.Candidates) >= input.MaximumChunks || candidate.Chunk.TokenCount > remaining {
			result.Truncated = true
			continue
		}
		remaining -= candidate.Chunk.TokenCount
		perDocument[document]++
		result.Candidates = append(result.Candidates, candidate)
	}
	return result, nil
}

type ValidateCandidatesInput struct {
	Candidates []gen.Candidate `json:"candidates"`
}
type ValidateCandidatesResult struct {
	Candidates []gen.Candidate `json:"candidates"`
}
type publicationValidation struct {
	Reference          gen.PublishedRevisionRef `json:"reference"`
	Visible            bool                     `json:"visible"`
	MatchesCurrent     bool                     `json:"matchesCurrent"`
	CurrentRevision    int                      `json:"currentRevision"`
	VisibilityRevision int                      `json:"visibilityRevision"`
}

// ValidateCandidates 不把依赖失败视为空结果，引用逐项与权威响应身份对应。
func ValidateCandidates(ctx context.Context, op platform.OperationContext, input ValidateCandidatesInput) (_ ValidateCandidatesResult, caught error) {
	defer try.Return(&caught)
	result := ValidateCandidatesResult{Candidates: make([]gen.Candidate, 0)}
	if len(input.Candidates) == 0 {
		return result, nil
	}
	runtime := try.Value(searchRuntime(ctx))
	refs := make([]gen.PublishedRevisionRef, 0)
	seen := make(map[string]bool)
	for _, candidate := range input.Candidates {
		ref := candidate.Chunk.Document
		try.RejectIf(ref.DataEpoch != op.DataEpoch || candidate.Chunk.Block.Document != ref, platform.CodeStaleResult, false, "候选来源代次不匹配")
		if key := publicationKey(ref); !seen[key] {
			seen[key] = true
			refs = append(refs, ref)
		}
	}
	approved := make(map[string]int)
	for start := 0; start < len(refs); start += 100 {
		batch := refs[start:min(start+100, len(refs))]
		raw := try.Value(runtime.Content.ValidatePublications(platform.WithOperationContext(ctx, op), struct {
			Refs []gen.PublishedRevisionRef `json:"refs"`
		}{batch}))
		var response struct {
			Validations []publicationValidation `json:"validations"`
		}
		try.RejectIf(runtime.ValidatePublicationResult(raw) != nil || json.Unmarshal(raw, &response) != nil || len(response.Validations) != len(batch), platform.CodeDependencyUnavailable, false, "发布权威返回不完整")
		for i, validation := range response.Validations {
			try.RejectIf(validation.Reference != batch[i] || validation.VisibilityRevision < 0, platform.CodeDependencyUnavailable, false, "发布权威引用不匹配")
			if validation.Visible && validation.MatchesCurrent && validation.CurrentRevision == batch[i].Revision {
				approved[publicationKey(batch[i])] = validation.VisibilityRevision
			}
		}
	}
	for _, candidate := range input.Candidates {
		if revision, ok := approved[publicationKey(candidate.Chunk.Document)]; ok {
			candidate.VisibilityRevision = revision
			result.Candidates = append(result.Candidates, candidate)
		}
	}
	return result, nil
}

// ValidateSectionSources 回读本域保存的精确发布原文视图，不取latest，也不把机器背景当引文。
func ValidateSectionSources(ctx context.Context, op platform.OperationContext, chunks []gen.Chunk) (caught error) {
	defer try.Return(&caught)
	views := map[string]map[string]source.SourceLeaf{}
	for _, value := range chunks {
		if value.SourcePath == nil {
			continue
		} // 旧无path索引沿原证据映射兼容，不猜新叶路径。
		if value.Asset != nil {
			leaf := try.Value(source.ReadExtractionSourceView(ctx, op, value))
			try.Check(ValidateSourceRange(value, leaf))
			continue
		}
		key := publicationKey(value.Document)
		leaves, found := views[key]
		if !found {
			runtime := try.Value(indexer.RuntimeFromContext(ctx))
			documentRaw, _ := platform.CanonicalJSON(value.Document)
			var body []byte
			try.IO(runtime.DB.QueryRowContext(ctx, `SELECT s.body_json FROM build_sources s JOIN builds b ON b.build_id=s.build_id WHERE b.site_id=? AND b.data_epoch=? AND b.document_json=? ORDER BY b.generation DESC LIMIT 1`, op.Actor.SiteID, op.DataEpoch, documentRaw).Scan(&body), platform.CodeIntegrityError, false, "精确证据源快照不可读")
			try.RejectIf(len(body) > 16<<20 || platform.HashBytes(body) != value.Document.ContentHash, platform.CodeIntegrityError, false, "证据原文hash不一致")
			original := try.Value(source.CollectSourceLeaves(body, value.Document))
			// 旧索引按文本节点逐个切叶，路径与合并叶不重叠，两种都能查到。
			legacy := try.Value(source.CollectLegacySourceLeaves(body, value.Document))
			leaves = map[string]source.SourceLeaf{}
			for _, leaf := range append(original, legacy...) {
				leaves[leaf.Path] = leaf
			}
			views[key] = leaves
		}
		leaf, ok := leaves[*value.SourcePath]
		try.RejectIf(!ok, platform.CodeIntegrityError, false, "证据原叶路径不存在")
		try.Check(ValidateSourceRange(value, leaf))
	}
	return nil
}

// ValidateSourceRange 对人工原叶和资源机器原文使用同一真实UTF8区间规则，来源身份仍独立核对。
func ValidateSourceRange(value gen.Chunk, leaf source.SourceLeaf) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(leaf.Block != value.Block || value.ByteStart < leaf.BlockStart || value.ByteEnd > leaf.BlockStart+len(leaf.Text), platform.CodeIntegrityError, false, "证据原块或UTF8区间与原文不一致")
	for _, offset := range value.SourceOffsets {
		try.RejectIf(offset < value.ByteStart || offset >= value.ByteEnd, platform.CodeIntegrityError, false, "证据偏移超出真实原叶范围")
	}
	return nil
}

type ReadSectionsInput = gen.ReadSectionsInput
type ReadSectionsResult = gen.ReadSectionsResult
type ReadDocumentChunksInput = gen.ReadDocumentChunksInput
type ReadDocumentChunksResult = gen.ReadDocumentChunksResult

// ReadSections 仅从 active 快照选精确引用，任一旧来源使整次读取失败。
func ReadSections(ctx context.Context, op platform.OperationContext, input ReadSectionsInput) (_ ReadSectionsResult, caught error) {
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
func ReadDocumentChunks(ctx context.Context, op platform.OperationContext, input ReadDocumentChunksInput) (_ ReadDocumentChunksResult, caught error) {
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
