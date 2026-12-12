package build

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/card"
	"nice-wiki/modules/knowledge/internal/chunk"
	"nice-wiki/modules/knowledge/internal/extract"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
	"nice-wiki/modules/knowledge/internal/source"
)

type JobExecutionInput = platform.JobExecutionInput
type JobExecutionResult = platform.JobExecutionResult
type EmbeddingPlan struct {
	Profile indexer.ProfileDeclaration `json:"profile"`
	Model   indexer.ModelDeclaration   `json:"model"`
	Batches [][]string                 `json:"batches"`
}

// ExecuteBuild 仅执行持久原批准，免费分词/独立提取/背景/嵌入各阶段保留真实计划与付费结果。
func ExecuteBuild(ctx context.Context, op OperationContext, input JobExecutionInput) (result JobExecutionResult, failure error) {
	defer func() {
		if failure != nil {
			result, failure = indexer.FinishExecutionFailure(ctx, op, input, failure)
		}
	}()
	execution, err := indexer.ReadExecutionRecord(ctx, op, input)
	if err != nil {
		return JobExecutionResult{}, err
	}
	if execution.State == "completed" {
		return JobExecutionResult{State: platform.JobSucceeded, ResultRef: execution.ResultRef, PaidResultRefs: execution.PaidRefs}, nil
	}
	var payload BuildJobInput
	if json.Unmarshal(execution.Input, &payload) != nil || payload.BuildID != execution.ObjectID || payload.Document.DataEpoch != op.DataEpoch {
		return JobExecutionResult{}, platform.NewError(platform.CodeIntegrityError, false, "原构建完整任务输入损坏")
	}
	if input.CheckLease == nil {
		return JobExecutionResult{}, platform.NewError(platform.CodeDependencyUnavailable, false, "原构建缺权威租约检查")
	}
	var approval RebuildPolicy
	approved, err := ReadBuildPlan(ctx, op, payload.BuildID, "rebuild_approval", &approval)
	if err != nil {
		return JobExecutionResult{}, err
	}
	if approved {
		ctx, err = modelruntime.WithModelExpectations(ctx, map[string]modelruntime.ModelExpectation{"knowledge.embed": {RouteVersion: approval.Embedding.RouteVersion, Prices: approval.Embedding.Prices}, "knowledge.context": {RouteVersion: approval.Context.RouteVersion, Prices: approval.Context.Prices}})
		if err != nil {
			return JobExecutionResult{}, err
		}
	}
	ctx, err = modelruntime.WithModelLease(ctx, func(work context.Context) error {
		if err := input.CheckLease(ctx); err != nil {
			return err
		}
		return CheckRebuildApproval(work, op, payload.BuildID, payload.Config)
	})
	if err != nil {
		return JobExecutionResult{}, err
	}
	leaseID := indexer.ExecutionLeaseID(input.JobID, input.FencingToken)
	if err = input.CheckLease(ctx); err != nil {
		return JobExecutionResult{}, err
	}
	runtime, err := indexer.RuntimeFromContext(ctx)
	if err != nil {
		return JobExecutionResult{}, err
	}
	var current bool
	if err = runtime.DB.QueryRowContext(ctx, `SELECT b.generation=w.generation FROM builds b
		JOIN generation_watermarks w ON w.site_id=b.site_id AND w.data_epoch=b.data_epoch AND w.document_id=b.document_id AND w.space_id=b.space_id
		WHERE b.site_id=? AND b.data_epoch=? AND b.build_id=?`, op.Actor.SiteID, op.DataEpoch, payload.BuildID).Scan(&current); err != nil {
		return JobExecutionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "最新请求代数读取失败")
	}
	if !current {
		return retireUnpublishedBuild(ctx, op, payload.BuildID, leaseID)
	}
	if err = SetBuildStage(ctx, op, payload.BuildID, leaseID, "fetching"); err != nil {
		return JobExecutionResult{}, err
	}
	if err = CheckRebuildApproval(ctx, op, payload.BuildID, payload.Config); err != nil {
		return JobExecutionResult{}, err
	}
	fetch := source.FetchPublishedSourceInput{BuildID: payload.BuildID, LeaseID: leaseID}
	content, err := source.FetchPublishedSource(ctx, op, fetch)
	// 读取期间正文有变化时再读一次：只是移动等改了可见性会读到同一版；撤回、删除或换了新版本则答 NOT_FOUND。
	if errorCode(err) == platform.CodeStaleResult {
		content, err = source.FetchPublishedSource(ctx, op, fetch)
	}
	if code := errorCode(err); code == platform.CodeNotFound || code == platform.CodeStaleResult {
		return retireUnpublishedBuild(ctx, op, payload.BuildID, leaseID)
	}
	if err != nil {
		return JobExecutionResult{}, err
	}
	rawChunks := []gen.Chunk{}
	found, err := ReadBuildPlan(ctx, op, payload.BuildID, "raw_chunks", &rawChunks)
	if err != nil {
		return JobExecutionResult{}, err
	}
	var model indexer.ModelDeclaration
	if !found {
		catalog, err := indexer.ReadModelCatalog(ctx, op, runtime)
		if err != nil {
			return JobExecutionResult{}, err
		}
		_, model, err = indexer.EmbeddingProfile(catalog, payload.Config.EmbeddingProfileId, op.CostClass, payload.Config.Space)
		if err != nil {
			return JobExecutionResult{}, err
		}
		if err = SetBuildStage(ctx, op, payload.BuildID, leaseID, "extracting"); err != nil {
			return JobExecutionResult{}, err
		}
		rawChunks, err = PrepareBuildChunks(ctx, op, payload, content, leaseID, model.ModelID)
		if err != nil {
			return JobExecutionResult{}, err
		}
		if err = FreezeBuildPlan(ctx, op, payload.BuildID, leaseID, "raw_chunks", rawChunks); err != nil {
			return JobExecutionResult{}, err
		}
	}
	enriched := []gen.Chunk{}
	found, err = ReadBuildPlan(ctx, op, payload.BuildID, "enriched_chunks", &enriched)
	if err != nil {
		return JobExecutionResult{}, err
	}
	if !found {
		if err = SetBuildStage(ctx, op, payload.BuildID, leaseID, "chunking"); err != nil {
			return JobExecutionResult{}, err
		}
		var memory platform.MemoryContext
		exists, err := ReadBuildPlan(ctx, op, payload.BuildID, "context_memory", &memory)
		if err != nil {
			return JobExecutionResult{}, err
		}
		if !exists {
			memory, err = indexer.ResolveTaskMemory(ctx, op, "knowledge.context", payload.Config.Language)
			if err != nil {
				return JobExecutionResult{}, err
			}
			if err = FreezeBuildPlan(ctx, op, payload.BuildID, leaseID, "context_memory", memory); err != nil {
				return JobExecutionResult{}, err
			}
		}
		// 固定真实embedding模型只承担免费编码，不以目录主模型冒充context实际winning来源。
		catalog, err := indexer.ReadModelCatalog(ctx, op, runtime)
		if err != nil {
			return JobExecutionResult{}, err
		}
		_, model, err = indexer.EmbeddingProfile(catalog, payload.Config.EmbeddingProfileId, op.CostClass, payload.Config.Space)
		if err != nil {
			return JobExecutionResult{}, err
		}
		// 背景短句按章节分批：每批只带全文目录和这批片段所在章节的原文，大小按背景模型窗口算，长文档也能建索引。
		route, err := indexer.ReadTaskRoute(ctx, op, runtime, "knowledge.context")
		if err != nil {
			return JobExecutionResult{}, err
		}
		window := 0
		for _, candidate := range route.Models {
			if window == 0 || candidate.MaximumInputTokens < window {
				window = candidate.MaximumInputTokens
			}
		}
		fixed := []string{chunk.ContextInstruction, memory.Text}
		batches := chunk.PlanContextBatches(content.Source, rawChunks, func(batch []gen.Chunk) int { return chunk.ContextRoom(window, fixed, batch) })
		byBatch := make([][]gen.Chunk, len(batches))
		err = platform.RunParallel(ctx, len(batches), route.Profile.Concurrency, func(work context.Context, index int) (caught error) {
			defer try.Return(&caught)
			try.Check(input.CheckLease(ctx))
			planned := batches[index]
			group := planned.Chunks
			contextResult, err := chunk.EnrichChunkContext(work, op, chunk.EnrichChunkContextInput{BuildID: payload.BuildID, Chunks: group, DocumentText: content.Source, Context: planned.Context, Memory: memory, LeaseID: leaseID})
			try.Check(err)
			byBatch[index], err = chunk.ApplyChunkContext(work, op, group, contextResult, model.ModelID, payload.Config.Space)
			return err
		})
		if err != nil {
			return JobExecutionResult{}, err
		}
		for _, values := range byBatch {
			enriched = append(enriched, values...)
		}
		if err = FreezeBuildPlan(ctx, op, payload.BuildID, leaseID, "enriched_chunks", enriched); err != nil {
			return JobExecutionResult{}, err
		}
	}
	// 文档卡片只是问答路由的辅助：失败时保留旧卡片，索引照常上线，下次发布再补。
	if err = card.RefreshCard(ctx, op, payload.BuildID, payload.Document, rawChunks); err != nil && os.Getenv("NW_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "文档卡片未更新 document=%s err=%v\n", payload.Document.DocumentId, err)
	}
	for start := 0; start < len(enriched); start += 256 {
		if _, err = indexer.WriteStagingChunks(ctx, op, indexer.WriteStagingChunksInput{BuildID: payload.BuildID, Chunks: enriched[start:min(start+256, len(enriched))], LeaseID: leaseID}); err != nil {
			return JobExecutionResult{}, err
		}
	}
	if _, err = indexer.BuildLexicalIndex(ctx, op, indexer.BuildLexicalIndexInput{BuildID: payload.BuildID, Language: payload.Config.Language, LeaseID: leaseID}); err != nil {
		return JobExecutionResult{}, err
	}
	if err = SetBuildStage(ctx, op, payload.BuildID, leaseID, "embedding"); err != nil {
		return JobExecutionResult{}, err
	}
	plan := EmbeddingPlan{}
	found, err = ReadBuildPlan(ctx, op, payload.BuildID, "embedding_batches", &plan)
	if err != nil {
		return JobExecutionResult{}, err
	}
	if !found {
		plan, err = PrepareEmbeddingPlan(ctx, op, payload.Config, enriched, runtime)
		if err != nil {
			return JobExecutionResult{}, err
		}
		if err = FreezeBuildPlan(ctx, op, payload.BuildID, leaseID, "embedding_batches", plan); err != nil {
			return JobExecutionResult{}, err
		}
	}
	err = platform.RunParallel(ctx, len(plan.Batches), plan.Profile.Concurrency, func(work context.Context, index int) (caught error) {
		defer try.Return(&caught)
		ids := plan.Batches[index]
		complete, err := ReuseEmbeddingBatch(work, op, payload.BuildID, leaseID, ids, payload.Config.Space)
		if err != nil || complete {
			return err
		}
		try.Check(input.CheckLease(ctx))
		try.Check(CheckEmbeddingPlan(work, op, payload.BuildID, ids, payload.Config.Space, plan))
		value, err := indexer.RequestEmbeddings(work, op, indexer.RequestEmbeddingsInput{BuildID: payload.BuildID, ChunkIDs: ids, Space: payload.Config.Space, LeaseID: leaseID})
		try.Check(err)
		_, err = indexer.StoreEmbeddings(work, op, indexer.StoreEmbeddingsInput{BuildID: payload.BuildID, ChunkIDs: ids, Vectors: value.Vectors, Space: value.Space, LeaseID: leaseID})
		return err
	})
	if err != nil {
		return JobExecutionResult{}, err
	}
	if err = input.CheckLease(ctx); err != nil {
		return JobExecutionResult{}, err
	}
	if _, err = ValidateBuild(ctx, op, ValidateBuildInput{BuildID: payload.BuildID, LeaseID: leaseID}); err != nil {
		return JobExecutionResult{}, err
	}
	var previous int
	err = runtime.DB.QueryRowContext(ctx, `SELECT generation FROM active_indexes WHERE site_id=? AND data_epoch=? AND document_id=? AND space_id=?`, op.Actor.SiteID, op.DataEpoch, payload.Document.DocumentId, payload.Config.Space.SpaceId).Scan(&previous)
	if err != nil && err != sql.ErrNoRows {
		return JobExecutionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "原活动代数不可读")
	}
	if _, err = ActivateBuild(ctx, op, ActivateBuildInput{BuildID: payload.BuildID, ExpectedActiveGeneration: previous, LeaseID: leaseID}); err != nil {
		return JobExecutionResult{}, err
	}
	completed, err := indexer.ReadExecutionRecord(ctx, op, input)
	if err != nil {
		return JobExecutionResult{}, err
	}
	return JobExecutionResult{State: platform.JobSucceeded, ResultRef: completed.ResultRef, PaidResultRefs: completed.PaidRefs}, nil
}

// PrepareBuildChunks 固定正文与真实资源文字分块；不合并跨块权限，不遗漏续读游标。
func PrepareBuildChunks(ctx context.Context, op OperationContext, payload BuildJobInput, content source.FetchPublishedSourceResult, leaseID, modelID string) (_ []gen.Chunk, caught error) {
	defer try.Return(&caught)
	blocks := []chunk.SourceBlock{}
	var cursor *source.SourceCursor
	for {
		value := try.Value(source.BuildSourceBlocks(ctx, op, source.BuildSourceBlocksInput{Document: payload.Document, Source: content.Source, ModelID: modelID, Space: payload.Config.Space, Cursor: cursor}))
		blocks = append(blocks, value.Blocks...)
		if value.Next == nil {
			break
		}
		cursor = value.Next
	}
	assets := try.Value(source.ListExtractableAssets(ctx, op, source.ListExtractableAssetsInput{Document: payload.Document, Source: content.Source}))
	bytes := len(content.Source)
	for _, origin := range assets.Sources {
		asset := platform.AssetRef{AssetID: origin.Asset.AssetID, SHA256: origin.Asset.SHA256, MediaType: origin.Asset.MediaType, ByteSize: origin.Asset.ByteSize}
		version := "resource-description-v1"
		if asset.MediaType == "application/pdf" {
			version = extract.PDFExtractorVersion
		}
		if asset.MediaType == "video/mp4" || asset.MediaType == "video/webm" {
			version = "video-published-metadata-v1"
		}
		var approved *extract.ExtractionPlan
		var policy RebuildPolicy
		hasApproval, err := ReadBuildPlan(ctx, op, payload.BuildID, "rebuild_approval", &policy)
		try.Check(err)
		if hasApproval {
			for _, resource := range policy.Resources {
				if resource.Source == origin {
					saved := resource.Plan
					approved = &saved
					break
				}
			}
			try.RejectIf(approved == nil && origin.Supported, platform.CodeConflict, false, "资源不在全量重建原明批计划内")
		}
		accepted, err := extract.CreateExtraction(ctx, op, extract.CreateExtractionInput{ApprovedPlan: approved, BuildID: payload.BuildID, LeaseID: leaseID, Asset: asset, Source: origin, ExtractorVersion: version, IDempotencyKey: "source." + platform.HashBytes([]byte(origin.Block.BlockId+asset.SHA256))})
		try.Check(err)
		// 此等待不领取孩子，也不建立本地续租；专用extract平台worker负责独立执行。
		var artifact extract.ExtractionArtifact
		for {
			artifact, err = extract.ReadExtraction(ctx, op, accepted.Extraction.ExtractionID, origin)
			try.Check(err)
			if artifact.Extraction.State == "ready" || artifact.Extraction.State == "unsupported" {
				break
			}
			if artifact.Extraction.State == "failed" {
				state, err := extract.ReadExtractionJobState(ctx, op, accepted.Extraction.ExtractionID)
				try.Check(err)
				switch state {
				case "dead-letter":
					return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "原资源任务已终止，保留原模型引用与结果")
				case "cancelled":
					return nil, platform.NewError(platform.CodeCancelled, false, "原资源任务已权威取消")
				case "succeeded":
					artifact, err = extract.ReadExtraction(ctx, op, accepted.Extraction.ExtractionID, origin)
					try.Check(err)
					try.RejectIf(artifact.Extraction.State != "ready" && artifact.Extraction.State != "unsupported", platform.CodeIntegrityError, false, "原任务成功但提取最终结果不存在")
				}
				if state == "succeeded" {
					break
				}
				// queued/leased/running/retry-wait/cancel-requested/orphan都只等原任务，不另建owner或耗尽父重试。
			}
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		if asset.MediaType == "video/mp4" || asset.MediaType == "video/webm" {
			continue
		} // 题名/简介已有真实正文叶，不重复生成另一份检索文字。
		leaves, err := extract.BindExtractionViews(ctx, op, payload.BuildID, leaseID, origin, artifact)
		try.Check(err)
		for _, leaf := range leaves {
			try.RejectIf(len(leaf.Text) > 16<<20-bytes, platform.CodeBudgetExceeded, false, "完整资源原文超过16MiB构建预算")
			bytes += len(leaf.Text)
			ref := &gen.AssetRef{AssetId: asset.AssetID, Sha256: asset.SHA256, MediaType: asset.MediaType, ByteSize: int(asset.ByteSize)}
			values := try.Value(source.BuildMaterialBlocks(ctx, op, leaf, ref, modelID, payload.Config.Space))
			blocks = append(blocks, values...)
		}
	}
	result := []gen.Chunk{}
	var split *chunk.SplitCursor
	for {
		value := try.Value(chunk.SplitChunks(ctx, op, chunk.SplitChunksInput{BuildID: payload.BuildID, Document: payload.Document, Blocks: blocks, ChunkTokens: payload.Config.ChunkTokens, OverlapTokens: payload.Config.OverlapTokens, Cursor: split}))
		result = append(result, value.Chunks...)
		if value.NextCursor == nil {
			break
		}
		split = value.NextCursor
	}
	return result, nil
}

// retireUnpublishedBuild 处理构建排队或读取期间文档被撤回、删除或换了新版本：这一版已无内容可索引，
// 构建记为已被取代并正常结束任务，不算失败、不进死信；新版本发布时会另起构建。
func retireUnpublishedBuild(ctx context.Context, op OperationContext, buildID, leaseID string) (_ JobExecutionResult, caught error) {
	defer try.Return(&caught)
	work, tx, record, cancel, err := indexer.BeginBuildWrite(ctx, op, buildID, leaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `UPDATE builds SET state='superseded',generation_state='retired',retired_at_ns=? WHERE build_id=?`, time.Now().UTC().UnixNano(), buildID)
	try.IO(err, platform.CodeInternal, false, "过期构建写入失败")
	record.Build.State = gen.IndexBuildState("superseded")
	result, err := indexer.CommitExecutionResult(work, tx, op, "knowledge.build", buildID, leaseID, record.Build)
	try.Check(err)
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "过期构建提交失败")
	return result, nil
}

func errorCode(err error) string {
	var failure *platform.Error
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

// PrepareEmbeddingPlan 固定原模型声明和单块批次，缓存变化不能改组绕过已派发原语义。
func PrepareEmbeddingPlan(ctx context.Context, op OperationContext, config gen.IndexConfig, chunks []gen.Chunk, runtime indexer.Runtime) (_ EmbeddingPlan, caught error) {
	defer try.Return(&caught)
	catalog := try.Value(indexer.ReadModelCatalog(ctx, op, runtime))
	profile, model := try.Pair(indexer.EmbeddingProfile(catalog, config.EmbeddingProfileId, op.CostClass, config.Space))
	try.RejectIf(model.ModelSnapshotHash == "", platform.CodeDependencyUnavailable, false, "嵌入计划缺实际模型目录snapshot证明")
	plan := EmbeddingPlan{Profile: profile, Model: model, Batches: [][]string{}}
	for _, value := range chunks {
		try.RejectIf(value.EmbeddingTokenCount == nil || *value.EmbeddingTokenCount > model.MaximumInputTokens || utf8.RuneCountInString(indexer.RetrievalText(value)) > 4096, platform.CodeBudgetExceeded, false, "完整嵌入文本超过固定模型输入预算")
		plan.Batches = append(plan.Batches, []string{value.ChunkId})
	}
	return plan, nil
}

// ReuseEmbeddingBatch 必须完整命中同检索文字/完整空间才写；部分缓存不改原分组或覆盖已付费向量。
func ReuseEmbeddingBatch(ctx context.Context, op OperationContext, buildID, leaseID string, ids []string, space gen.EmbeddingSpace) (_ bool, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "原付费向量快照不可读")
	vectors := [][]float64{}
	spaceRaw, _ := platform.CanonicalJSON(space)
	for _, id := range ids {
		var targetRaw []byte
		if err = read.QueryRowContext(ctx, `SELECT chunk_json FROM chunks WHERE build_id=? AND chunk_id=?`, buildID, id).Scan(&targetRaw); err != nil {
			read.Rollback()
			return false, platform.NormalizeIOError(err, platform.CodeIntegrityError, false, "嵌入原片段不存在")
		}
		var target gen.Chunk
		if json.Unmarshal(targetRaw, &target) != nil {
			read.Rollback()
			return false, platform.NewError(platform.CodeIntegrityError, false, "嵌入原片段损坏")
		}
		rows, err := read.QueryContext(ctx, `SELECT c.chunk_json,v.vector_json,v.vector_hash FROM vectors v JOIN chunks c ON c.build_id=v.build_id AND c.chunk_id=v.chunk_id JOIN builds b ON b.build_id=v.build_id WHERE b.site_id=? AND b.data_epoch=? AND v.space_json=? AND c.chunk_hash=? ORDER BY CASE WHEN v.build_id=? AND v.chunk_id=? THEN 0 ELSE 1 END,v.build_id,v.chunk_id`, op.Actor.SiteID, op.DataEpoch, spaceRaw, target.ChunkHash, buildID, id)
		if err != nil {
			read.Rollback()
			return false, platform.NormalizeIOError(err, platform.CodeInternal, false, "付费向量缓存不可读")
		}
		var vector []float64
		for rows.Next() {
			var oldRaw, raw []byte
			var hash string
			if err = rows.Scan(&oldRaw, &raw, &hash); err != nil {
				rows.Close()
				read.Rollback()
				return false, platform.NormalizeIOError(err, platform.CodeInternal, false, "付费向量缓存读取失败")
			}
			var old gen.Chunk
			if json.Unmarshal(oldRaw, &old) != nil || platform.HashBytes([]byte(old.Text)) != old.ChunkHash {
				rows.Close()
				read.Rollback()
				return false, platform.NewError(platform.CodeIntegrityError, false, "缓存向量来源片段损坏")
			}
			if indexer.RetrievalText(old) != indexer.RetrievalText(target) {
				continue
			}
			vector, err = indexer.DecodeVector(raw, hash, space.Dimensions)
			if err != nil {
				rows.Close()
				read.Rollback()
				return false, err
			}
			break
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			read.Rollback()
			return false, platform.NormalizeIOError(err, platform.CodeInternal, false, "缓存向量读取失败")
		}
		if vector == nil {
			read.Rollback()
			return false, nil
		}
		vectors = append(vectors, vector)
	}
	_ = read.Rollback()
	_, err = indexer.StoreEmbeddings(ctx, op, indexer.StoreEmbeddingsInput{BuildID: buildID, LeaseID: leaseID, ChunkIDs: ids, Vectors: vectors, Space: space})
	return err == nil, err
}

// CheckEmbeddingPlan 只在没有原模型阶段时核冻结声明，已经派发的原语义仍只找回原key。
func CheckEmbeddingPlan(ctx context.Context, op OperationContext, buildID string, ids []string, space gen.EmbeddingSpace, plan EmbeddingPlan) (caught error) {
	defer try.Return(&caught)
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	binding := strings.Join(ids, "\x00")
	semantic := "embedding." + platform.HashBytes([]byte(binding))
	var existing int
	err = runtime.DB.QueryRowContext(ctx, `SELECT count(*) FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND semantic_key=? AND dispatch_started=1`, op.Actor.SiteID, op.DataEpoch, buildID, semantic).Scan(&existing)
	try.IO(err, platform.CodeInternal, false, "原嵌入语义阶段不可读")
	if existing > 0 {
		return nil
	}
	catalog, err := indexer.ReadModelCatalog(ctx, op, runtime)
	try.Check(err)
	profile, model, err := indexer.EmbeddingProfile(catalog, plan.Profile.ProfileID, op.CostClass, space)
	try.Check(err)
	oldRaw, _ := platform.CanonicalJSON([]any{plan.Profile, plan.Model})
	currentRaw, _ := platform.CanonicalJSON([]any{profile, model})
	try.RejectIf(string(oldRaw) != string(currentRaw), platform.CodeConflict, false, "原嵌入批准模型计划已变化，保留原分组不另开付费")
	return nil
}
