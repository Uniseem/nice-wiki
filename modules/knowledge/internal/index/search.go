// Package index 维护本域独立索引代数，不修改正文权威数据。
package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
)

type StoreEmbeddingsInput struct {
	BuildID  string             `json:"buildId"`
	ChunkIDs []string           `json:"chunkIds"`
	Vectors  [][]float64        `json:"vectors"`
	Space    gen.EmbeddingSpace `json:"space"`
	LeaseID  string             `json:"leaseId"`
}
type StoreEmbeddingsResult struct {
	Stored int `json:"stored"`
}

// StoreEmbeddings 校验完整空间、固定 chunkHash 与有限分量后原子写入。
func StoreEmbeddings(ctx context.Context, op OperationContext, input StoreEmbeddingsInput) (_ StoreEmbeddingsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(input.ChunkIDs) != len(input.Vectors) || len(input.Vectors) > 64, platform.CodeIntegrityError, false, "嵌入数量不匹配或超过批次上限")
	work, tx, record, cancel, err := BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	try.RejectIf(record.Build.Space != input.Space, platform.CodeIntegrityError, false, "嵌入空间已变化")
	space, _ := platform.CanonicalJSON(input.Space)
	seen := make(map[string]bool)
	for i, id := range input.ChunkIDs {
		try.RejectIf(seen[id] || len(input.Vectors[i]) != input.Space.Dimensions, platform.CodeIntegrityError, false, "分块重复或向量维度不匹配")
		seen[id] = true
		for _, value := range input.Vectors[i] {
			try.RejectIf(math.IsNaN(value) || math.IsInf(value, 0), platform.CodeIntegrityError, false, "向量含非有限数")
		}
		var hash string
		if err := tx.QueryRowContext(work, `SELECT chunk_hash FROM chunks WHERE build_id=? AND chunk_id=?`, input.BuildID, id).Scan(&hash); err != nil {
			try.RejectIf(err == sql.ErrNoRows, platform.CodeIntegrityError, false, "嵌入来源分块不存在")
			return StoreEmbeddingsResult{}, storageError(err)
		}
		raw, err := platform.CanonicalJSON(input.Vectors[i])
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "向量无法编码")
		var existingHash string
		err = tx.QueryRowContext(work, `SELECT vector_hash FROM vectors WHERE build_id=? AND chunk_id=?`, input.BuildID, id).Scan(&existingHash)
		if err == nil {
			try.RejectIf(existingHash != platform.HashBytes(raw), platform.CodeIntegrityError, false, "同一分块已有不同的付费向量")
			continue
		}
		if err != sql.ErrNoRows {
			return StoreEmbeddingsResult{}, storageError(err)
		}
		_, err = tx.ExecContext(work, `INSERT INTO vectors(build_id,chunk_id,chunk_hash,space_json,vector_json,vector_hash) VALUES(?,?,?,?,?,?)`, input.BuildID, id, hash, space, raw, platform.HashBytes(raw))
		try.Map(err, storageError)
	}
	if _, err := tx.ExecContext(work, `UPDATE builds SET completed_chunks=(SELECT COUNT(*) FROM vectors WHERE build_id=?) WHERE build_id=?`, input.BuildID, input.BuildID); err != nil {
		return StoreEmbeddingsResult{}, storageError(err)
	}
	try.Map(tx.Commit(), storageError)
	return StoreEmbeddingsResult{Stored: len(input.Vectors)}, nil
}

// DecodeVector 校验持久向量摘要；供构建与只读快照共用。
func DecodeVector(raw []byte, hash string, dimensions int) (_ []float64, caught error) {
	defer try.Return(&caught)
	var vector []float64
	try.RejectIf(platform.HashBytes(raw) != hash || json.Unmarshal(raw, &vector) != nil || len(vector) != dimensions, platform.CodeIntegrityError, false, "持久向量摘要或维度不匹配")
	for _, value := range vector {
		try.RejectIf(math.IsNaN(value) || math.IsInf(value, 0), platform.CodeIntegrityError, false, "持久向量非有限")
	}
	return vector, nil
}

type RequestEmbeddingsInput struct {
	BuildID  string             `json:"buildId"`
	ChunkIDs []string           `json:"chunkIds"`
	Space    gen.EmbeddingSpace `json:"space"`
	LeaseID  string             `json:"leaseId"`
}
type RequestEmbeddingsResult struct {
	InvocationID string             `json:"invocationId"`
	Vectors      [][]float64        `json:"vectors"`
	Space        gen.EmbeddingSpace `json:"space"`
}

// RequestEmbeddings 对固定来源最多64项发起一次幂等网关调用，之后写入另核当前租约。
func RequestEmbeddings(ctx context.Context, op OperationContext, input RequestEmbeddingsInput) (_ RequestEmbeddingsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(input.ChunkIDs) == 0 || len(input.ChunkIDs) > 64, platform.CodeValidation, false, "嵌入批次必须一至六十四项")
	runtime := try.Value(RuntimeFromContext(ctx))

	tx, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Map(err, storageError)
	defer tx.Rollback()
	record, err := ReadBuildRecord(ctx, tx, op, input.BuildID)
	try.Check(err)
	try.RejectIf(record.LeaseID != input.LeaseID || !record.LeaseUntil.After(time.Now()) || record.Build.Space != input.Space, platform.CodeStaleResult, false, "嵌入构建租约或空间已变化")
	chunks, err := ReadChunks(ctx, tx, input.BuildID)
	try.Check(err)
	byID := make(map[string]gen.Chunk)
	for _, chunk := range chunks {
		byID[chunk.ChunkId] = chunk
	}
	_ = tx.Rollback()
	catalog, err := ReadModelCatalog(ctx, op, runtime)
	try.Check(err)
	_, selectedModel, err := EmbeddingProfile(catalog, record.EmbeddingProfileID, op.CostClass, input.Space)
	try.Check(err)
	texts := make([]string, 0, len(input.ChunkIDs))
	hashes := make([]string, 0, len(input.ChunkIDs))
	tokens := 0
	seen := make(map[string]bool)
	for _, id := range input.ChunkIDs {
		chunk, exists := byID[id]
		try.RejectIf(!exists || seen[id], platform.CodeIntegrityError, false, "嵌入分块重复或不存在")
		seen[id] = true
		text := RetrievalText(chunk)
		try.RejectIf(utf8.RuneCountInString(text) > 4096, platform.CodeValidation, false, "嵌入输入超过模型或网关预算")
		tokenized := try.Value(modelruntime.TokenizeSource(ctx, op, modelruntime.TokenizeSourceInput{ModelID: selectedModel.ModelID, Space: input.Space, Text: text}))
		try.RejectIf(tokenized.TokenCount > selectedModel.MaximumInputTokens-tokens, platform.CodeValidation, false, "嵌入批次超过真实模型token预算")
		try.RejectIf(chunk.EmbeddingTokenCount != nil && *chunk.EmbeddingTokenCount != tokenized.TokenCount, platform.CodeIntegrityError, false, "已保存完整检索文本token计数不一致")
		tokens += tokenized.TokenCount
		texts = append(texts, text)
		hashes = append(hashes, platform.HashBytes([]byte(text)))
	}
	binding, _ := platform.CanonicalJSON(struct {
		Build       string
		Space       gen.EmbeddingSpace
		IDs, Hashes []string
	}{input.BuildID, input.Space, input.ChunkIDs, hashes})
	_, qualified, _, releaseQualification, err := BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	_ = qualified.Rollback()
	releaseQualification()
	ctx, err = modelruntime.WithModelOwner(ctx, input.BuildID)
	try.Check(err)
	expected := &platform.EmbeddingSpace{SpaceID: input.Space.SpaceId, Provider: input.Space.Provider, ModelVersion: input.Space.ModelVersion, Dimensions: int64(input.Space.Dimensions), PreprocessingVersion: input.Space.PreprocessingVersion}
	outcome, err := modelruntime.InvokeModel(ctx, op, modelruntime.InvokeModelInput{SemanticKey: "embedding." + platform.HashBytes([]byte(strings.Join(input.ChunkIDs, "\x00"))), Request: platform.CreateInvocationInput{TaskID: "knowledge.embed", ProfileID: record.EmbeddingProfileID, Capability: platform.CapabilityEmbedding, ExpectedEmbeddingSpace: expected, Texts: texts, MaximumOutputTokens: 0, IDempotencyKey: "build." + platform.HashBytes(binding)}})
	try.Check(err)
	output, err := modelruntime.CompletedOutput(outcome, platform.CapabilityEmbedding)
	try.Check(err)
	try.RejectIf(output.EmbeddingSpace == nil || len(output.Vectors) != len(input.ChunkIDs), platform.CodeIntegrityError, false, "分块嵌入数量或空间缺失")
	space := output.EmbeddingSpace
	try.RejectIf(space.SpaceID != input.Space.SpaceId || space.Provider != input.Space.Provider || space.ModelVersion != input.Space.ModelVersion || space.Dimensions != int64(input.Space.Dimensions) || space.PreprocessingVersion != input.Space.PreprocessingVersion, platform.CodeIntegrityError, false, "分块嵌入空间不一致")
	for _, vector := range output.Vectors {
		try.RejectIf(len(vector) != input.Space.Dimensions, platform.CodeIntegrityError, false, "分块嵌入维度不一致")
		for _, value := range vector {
			try.RejectIf(math.IsNaN(value) || math.IsInf(value, 0), platform.CodeIntegrityError, false, "分块嵌入非有限")
		}
	}
	return RequestEmbeddingsResult{InvocationID: outcome.InvocationID, Vectors: output.Vectors, Space: input.Space}, nil
}

const TokenizerVersion = "unicode-code-cjk-bigram-v1"

// TokenizeText 固定保留代码标识符大小写，中日韩连续文字使用双字词项。
// 单字片段保留单字；标点、空白分隔词项，组合标记留在前词中。
func TokenizeText(text string) []string {
	terms := make([]string, 0)
	var word strings.Builder
	var cjk []rune
	flushWord := func() {
		if word.Len() != 0 {
			terms = append(terms, word.String())
			word.Reset()
		}
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			terms = append(terms, string(cjk))
		}
		for i := 1; i < len(cjk); i++ {
			terms = append(terms, string(cjk[i-1:i+1]))
		}
		cjk = cjk[:0]
	}
	for _, r := range text {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			flushWord()
			cjk = append(cjk, r)
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || (unicode.IsMark(r) && word.Len() != 0) {
			flushCJK()
			word.WriteRune(r)
		} else {
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return terms
}

type BuildLexicalIndexInput struct {
	BuildID  string `json:"buildId"`
	Language string `json:"language"`
	LeaseID  string `json:"leaseId"`
}
type BuildLexicalIndexResult struct {
	Indexed          int    `json:"indexed"`
	TokenizerVersion string `json:"tokenizerVersion"`
}

// BuildLexicalIndex 在同一租约事务内保存词频与长度；空词项也有一行完整记录。
func BuildLexicalIndex(ctx context.Context, op OperationContext, input BuildLexicalIndexInput) (_ BuildLexicalIndexResult, caught error) {
	defer try.Return(&caught)
	work, tx, record, cancel, err := BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	try.RejectIf(record.Language != input.Language, platform.CodeIntegrityError, false, "词项索引语言不匹配")
	chunks, err := ReadChunks(work, tx, input.BuildID)
	try.Check(err)
	for _, chunk := range chunks {
		frequency := make(map[string]int)
		terms := TokenizeText(RetrievalText(chunk))
		for _, term := range terms {
			frequency[term]++
		}
		raw, err := json.Marshal(frequency)
		try.RejectIf(err != nil, platform.CodeInternal, false, "词项无法编码")
		_, err = tx.ExecContext(work, `INSERT INTO terms(build_id,chunk_id,language,tokenizer_version,terms_json,length) VALUES(?,?,?,?,?,?) ON CONFLICT(build_id,chunk_id) DO UPDATE SET language=excluded.language,tokenizer_version=excluded.tokenizer_version,terms_json=excluded.terms_json,length=excluded.length`, input.BuildID, chunk.ChunkId, input.Language, TokenizerVersion, raw, len(terms))
		try.Map(err, storageError)
	}
	try.Map(tx.Commit(), storageError)
	return BuildLexicalIndexResult{Indexed: len(chunks), TokenizerVersion: TokenizerVersion}, nil
}

// RetrievalText 仅用于检索，机器上下文绝不改写引文原text和偏移。
func RetrievalText(value gen.Chunk) string {
	if value.ContextPrefix != nil && *value.ContextPrefix != "" {
		return *value.ContextPrefix + "\n" + value.Text
	}
	return value.Text
}

// ResolveTaskMemory 只读原任务完整记忆，空文字保留真实版本而不生成替代内容。
func ResolveTaskMemory(ctx context.Context, op OperationContext, taskID, language string) (_ platform.MemoryContext, caught error) {
	defer try.Return(&caught)
	runtime, err := RuntimeFromContext(ctx)
	try.Check(err)
	validate := runtime.Validators["MemoryResolveContextResult"]
	try.RejectIf(runtime.Memory == nil || validate == nil, platform.CodeDependencyUnavailable, false, "任务记忆权威未装配")
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	raw, err := runtime.Memory.ResolveContext(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), struct {
		TaskID   string `json:"taskId"`
		Language string `json:"language"`
	}{taskID, language})
	try.Check(err)
	err = validate(raw)
	try.Check(err)
	var result platform.MemoryContext
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.TaskID != taskID || result.Language != language || result.ByteSize != int64(len(result.Text)), platform.CodeIntegrityError, false, "完整任务记忆来源或字节数不一致")
	return result, nil
}
