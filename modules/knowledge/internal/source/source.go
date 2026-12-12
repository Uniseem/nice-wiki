// Package source 只读外域权威，保存绑定构建来源的私有快照。
package source

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/chunk"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
)

type OperationContext = platform.OperationContext
type FetchPublishedSourceInput struct {
	BuildID string `json:"buildId"`
	LeaseID string `json:"leaseId"`
}
type FetchPublishedSourceResult struct {
	Document    gen.PublishedRevisionRef `json:"document"`
	Source      string                   `json:"source"`
	ContentHash string                   `json:"contentHash"`
}

// FetchPublishedSource 返回16MiB内canonical DocumentBody JSON；不把扁平文本伪装成源正文。
func FetchPublishedSource(ctx context.Context, op OperationContext, input FetchPublishedSourceInput) (_ FetchPublishedSourceResult, caught error) {
	defer try.Return(&caught)
	_, read, record, closeRead, err := indexer.BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	_ = read.Rollback()
	closeRead()
	canonical, err := ReadPublishedBody(ctx, op, record.Build.Document)
	try.Check(err)
	work, tx, current, cancel, err := indexer.BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	try.RejectIf(current.Build.Document != record.Build.Document, platform.CodeStaleResult, false, "构建来源已变化")
	document := record.Build.Document
	documentRaw, _ := platform.CanonicalJSON(document)
	var saved []byte
	err = tx.QueryRowContext(work, `SELECT body_json FROM build_sources WHERE build_id=?`, input.BuildID).Scan(&saved)
	if err == nil {
		try.RejectIf(string(saved) != string(canonical), platform.CodeIntegrityError, false, "同源构建快照内容冲突")
	} else if err == sql.ErrNoRows {
		_, err = tx.ExecContext(work, `INSERT INTO build_sources(build_id,document_json,content_hash,body_json,created_at) VALUES(?,?,?,?,?)`, input.BuildID, documentRaw, document.ContentHash, canonical, platform.Now())
		try.IO(err, platform.CodeInternal, false, "私有源快照保存失败")
	} else {
		return FetchPublishedSourceResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "私有源快照读取失败")
	}
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "源快照提交失败")
	return FetchPublishedSourceResult{Document: document, Source: string(canonical), ContentHash: document.ContentHash}, nil
}

// ReadPublishedBody 读取并校验固定发布修订，供构建和层级摘要使用。
func ReadPublishedBody(ctx context.Context, op OperationContext, document gen.PublishedRevisionRef) (_ []byte, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	validate := runtime.Validators["ContentReadPublishedRevisionResult"]
	try.RejectIf(runtime.Content == nil || validate == nil, platform.CodeDependencyUnavailable, false, "正文权威未装配")
	raw := try.Value(runtime.Content.ReadPublishedRevision(platform.WithOperationContext(ctx, op), document.DocumentId, url.Values{"publishedRevisionId": {document.PublishedRevisionId}}))
	try.Check(validate(raw))
	var result struct {
		Reference gen.PublishedRevisionRef `json:"reference"`
		Body      json.RawMessage          `json:"body"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Reference != document, platform.CodeIntegrityError, false, "正文权威引用与发布修订不一致")
	canonical := try.Value(platform.CanonicalJSON(result.Body))
	try.RejectIf(len(canonical) > 16*1024*1024 || platform.HashBytes(canonical) != document.ContentHash, platform.CodeIntegrityError, false, "正文规范字节长度或摘要不匹配")
	return canonical, nil
}

type SourceCursor struct {
	LeafIndex int   `json:"leafIndex"`
	StartByte int64 `json:"startByte"`
}
type BuildSourceBlocksInput struct {
	Document gen.PublishedRevisionRef `json:"document"`
	Source   string                   `json:"source"`
	ModelID  string                   `json:"modelId"`
	Space    gen.EmbeddingSpace       `json:"space"`
	Cursor   *SourceCursor            `json:"cursor,omitempty"`
}
type BuildSourceBlocksResult struct {
	Blocks []chunk.SourceBlock `json:"blocks"`
	Next   *SourceCursor       `json:"next,omitempty"`
}
type SourceLeaf struct {
	Block      gen.BlockRef
	Path       string
	Text       string
	BlockStart int
}

// BuildSourceBlocks 每次只生成一个真实叶片段，避免NFKC膨胀映射积压整个正文。
// 调用方必须续读Next；相同原块多个叶/范围不生成替代块ID。
func BuildSourceBlocks(ctx context.Context, op OperationContext, input BuildSourceBlocksInput) (_ BuildSourceBlocksResult, caught error) {
	defer try.Return(&caught)
	canonical := try.Value(platform.CanonicalJSON(json.RawMessage(input.Source)))
	try.RejectIf(len(canonical) > 16*1024*1024 || input.Document.DataEpoch != op.DataEpoch || platform.HashBytes(canonical) != input.Document.ContentHash, platform.CodeIntegrityError, false, "分词源不属于固定发布修订")
	leaves := try.Value(CollectSourceLeaves(canonical, input.Document))
	cursor := SourceCursor{}
	if input.Cursor != nil {
		cursor = *input.Cursor
	}
	try.RejectIf(cursor.LeafIndex < 0 || cursor.LeafIndex > len(leaves) || cursor.StartByte < 0, platform.CodeValidation, false, "原叶游标不合法")
	result := BuildSourceBlocksResult{Blocks: []chunk.SourceBlock{}}
	if cursor.LeafIndex == len(leaves) {
		try.RejectIf(cursor.StartByte != 0, platform.CodeValidation, false, "结束游标不合法")
		return result, nil
	}
	leaf := leaves[cursor.LeafIndex]
	normalized := try.Value(chunk.NormalizeSource(ctx, op, chunk.NormalizeSourceInput{Source: leaf.Text, PreprocessingVersion: input.Space.PreprocessingVersion, StartByte: cursor.StartByte}))
	tokenized := try.Value(modelruntime.TokenizeSource(ctx, op, modelruntime.TokenizeSourceInput{ModelID: input.ModelID, Space: input.Space, Text: normalized.Normalized}))
	offsets := make([]int, len(normalized.SourceOffsets))
	for i, offset := range normalized.SourceOffsets {
		offsets[i] = leaf.BlockStart + int(offset)
	}
	contextRaw, _ := platform.CanonicalJSON([]any{input.Document, leaf.Block, input.Space.PreprocessingVersion})
	result.Blocks = append(result.Blocks, chunk.SourceBlock{Block: leaf.Block, Normalized: normalized.Normalized, SourceOffsets: offsets, SourceByteStart: leaf.BlockStart + int(normalized.SourceStartByte), SourceByteEnd: leaf.BlockStart + int(normalized.SourceByteEnd), SourcePath: leaf.Path, TokenEnds: tokenized.TokenEnds, ContextVersionHash: platform.HashBytes(contextRaw)})
	next := SourceCursor{LeafIndex: cursor.LeafIndex + 1}
	if normalized.NextByte != nil {
		next = SourceCursor{LeafIndex: cursor.LeafIndex, StartByte: *normalized.NextByte}
	}
	if next.LeafIndex < len(leaves) {
		result.Next = &next
	}
	return result, nil
}

// 合并叶的上限：同一节相邻短块合并到大约这个字节数为止（约一个 512 token 分块），更长的由分块按 token 再切。
const mergedLeafBytes = 1200

// mergedLeafPrefix 标出合并叶的路径，与旧索引按文本节点记下的路径不会撞。
const mergedLeafPrefix = "group:"

// CollectSourceLeaves 给出建索引用的检索原文叶，按文档顺序：
// 同一稳定块里的文字（被加粗、链接等拆开的多个文本节点，以及图片替代文字、视频题名简介）合成一个叶，句子不再被格式拆碎；
// 同一节（到下一个标题为止）里相邻的短块再合并，直到约 mergedLeafBytes，避免短段落、列表项、表格单元格各自成块。
// 合并叶以第一个块为来源块（引用锚点指向它），文字用换行连接，偏移是合并文字内的字节位置。
func CollectSourceLeaves(body []byte, document gen.PublishedRevisionRef) ([]SourceLeaf, error) {
	pieces, headings, err := collectTextNodes(body, document)
	if err != nil {
		return nil, err
	}
	type blockText struct {
		block      gen.BlockRef
		first      string
		last       string
		text       string
		newSection bool
	}
	blocks := []blockText{}
	for _, piece := range pieces {
		if n := len(blocks); n > 0 && blocks[n-1].block.BlockId == piece.Block.BlockId {
			blocks[n-1].text += piece.Text
			blocks[n-1].last = piece.Path
			continue
		}
		blocks = append(blocks, blockText{block: piece.Block, first: piece.Path, last: piece.Path, text: piece.Text, newSection: headings[piece.Block.BlockId]})
	}
	leaves := []SourceLeaf{}
	var group *SourceLeaf
	var groupLast string
	flush := func() {
		if group != nil {
			group.Path = mergedLeafPrefix + group.Path + ".." + groupLast
			leaves = append(leaves, *group)
			group = nil
		}
	}
	for _, block := range blocks {
		if group != nil && (block.newSection || len(group.Text)+1+len(block.text) > mergedLeafBytes) {
			flush()
		}
		if group == nil {
			group = &SourceLeaf{Block: block.block, Path: block.first, Text: block.text}
		} else {
			group.Text += "\n" + block.text
		}
		groupLast = block.last
	}
	flush()
	return leaves, nil
}

// CollectLegacySourceLeaves 是旧索引按文本节点逐个切出的叶；检索核验旧索引时按原路径查找，新索引不再使用。
func CollectLegacySourceLeaves(body []byte, document gen.PublishedRevisionRef) ([]SourceLeaf, error) {
	pieces, _, err := collectTextNodes(body, document)
	return pieces, err
}

// collectTextNodes 原块文本视图为最近稳定块的text、alt及视频题名/简介按固定顺序直接串联，逐个文本节点给出；
// 同时记下哪些块是标题。嵌套稳定块单独起算；sourcePath指向实际JSON字符串，offset不混入JSON转义字节。
func collectTextNodes(body []byte, document gen.PublishedRevisionRef) (_ []SourceLeaf, _ map[string]bool, caught error) {
	defer try.Return(&caught)
	var root map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	try.RejectIf(decoder.Decode(&root) != nil, platform.CodeIntegrityError, false, "源正文树不可读")
	leaves := []SourceLeaf{}
	headings := map[string]bool{}
	positions := map[string]int{}
	var walk func(map[string]any, string, *gen.BlockRef) error
	appendLeaf := func(value any, path string, current *gen.BlockRef) error {
		text, ok := value.(string)
		if !ok || text == "" {
			return nil
		}
		if current == nil || len(text) > 4*1024*1024 || utf8.RuneCountInString(text) > 1<<20 {
			return platform.NewError(platform.CodeIntegrityError, false, "原叶缺稳定块或超过真实分词片段预算")
		}
		leaves = append(leaves, SourceLeaf{Block: *current, Path: path, Text: text, BlockStart: positions[current.BlockId]})
		positions[current.BlockId] += len(text)
		return nil
	}
	walk = func(node map[string]any, path string, current *gen.BlockRef) (caught error) {
		defer try.Return(&caught)
		attrs, _ := node["attrs"].(map[string]any)
		if id, ok := attrs["blockId"].(string); ok {
			raw, _ := platform.CanonicalJSON(node)
			ref := gen.BlockRef{Document: document, BlockId: id, BlockHash: platform.HashBytes(raw)}
			current = &ref
			if node["type"] == "heading" {
				headings[id] = true
			}
		}
		try.Check(appendLeaf(node["text"], path+"/text", current))
		if content, ok := node["content"].([]any); ok {
			for i, child := range content {
				n, ok := child.(map[string]any)
				try.RejectIf(!ok, platform.CodeIntegrityError, false, "原正文节点不可读")
				try.Check(walk(n, path+"/content/"+strconv.Itoa(i), current))
			}
		}
		try.Check(appendLeaf(attrs["alt"], path+"/attrs/alt", current))
		if node["type"] == "video" {
			try.Check(appendLeaf(attrs["title"], path+"/attrs/title", current))
			try.Check(appendLeaf(attrs["description"], path+"/attrs/description", current))
		}
		return nil
	}
	try.Check(walk(root, "", nil))
	return leaves, headings, nil
}

type AssetVersionRef struct {
	AssetID   string `json:"assetId"`
	Version   int64  `json:"version"`
	SHA256    string `json:"sha256"`
	MediaType string `json:"mediaType"`
	ByteSize  int64  `json:"byteSize"`
}
type AssetSource struct {
	Asset     AssetVersionRef `json:"asset"`
	Block     gen.BlockRef    `json:"block"`
	Supported bool            `json:"supported"`
}
type ListExtractableAssetsInput struct {
	Document gen.PublishedRevisionRef `json:"document"`
	Source   string                   `json:"source"`
}
type ListExtractableAssetsResult struct {
	Assets            []platform.AssetRef `json:"assets"`
	UnsupportedAssets []platform.AssetRef `json:"unsupportedAssets"`
	Sources           []AssetSource       `json:"sources"`
}

// ListExtractableAssets 保留精确资源version和原块来源；读取授权不等于引用预留。
func ListExtractableAssets(ctx context.Context, op OperationContext, input ListExtractableAssetsInput) (_ ListExtractableAssetsResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Media == nil || runtime.Validators["MediaReadAssetResult"] == nil, platform.CodeDependencyUnavailable, false, "媒体权威未装配")
	canonical := try.Value(platform.CanonicalJSON(json.RawMessage(input.Source)))
	try.RejectIf(len(canonical) > 16*1024*1024 || platform.HashBytes(canonical) != input.Document.ContentHash || input.Document.DataEpoch != op.DataEpoch, platform.CodeIntegrityError, false, "资源清单不属于固定发布正文")
	sources := try.Value(scanAssetSources(canonical, input.Document))
	result := ListExtractableAssetsResult{Assets: []platform.AssetRef{}, UnsupportedAssets: []platform.AssetRef{}, Sources: sources}
	checked := map[string]bool{}
	for i := range result.Sources {
		source := &result.Sources[i]
		ref := source.Asset
		key := ref.AssetID + ":" + strconv.FormatInt(ref.Version, 10) + ":" + ref.SHA256
		supported := extractableMediaType(ref.MediaType) && ref.ByteSize <= 50*1024*1024
		source.Supported = supported
		if checked[key] {
			continue
		}
		checked[key] = true
		try.RejectIf(len(checked) > 100, platform.CodeValidation, false, "每篇文档最多提取100个资源")
		raw, err := runtime.Media.ReadAsset(platform.WithOperationContext(ctx, op), ref.AssetID, url.Values{"version": {strconv.FormatInt(ref.Version, 10)}})
		try.Check(err)
		err = runtime.Validators["MediaReadAssetResult"](raw)
		try.Check(err)
		var authority struct {
			Asset struct {
				Ref    AssetVersionRef `json:"ref"`
				SiteID string          `json:"siteId"`
				State  string          `json:"state"`
			} `json:"asset"`
		}
		try.RejectIf(json.Unmarshal(raw, &authority) != nil || authority.Asset.Ref != ref || authority.Asset.SiteID != op.Actor.SiteID || authority.Asset.State != "ready", platform.CodeIntegrityError, false, "媒体授权版本或内容引用不一致")
		asset := platform.AssetRef{AssetID: ref.AssetID, SHA256: ref.SHA256, MediaType: ref.MediaType, ByteSize: ref.ByteSize}
		if supported {
			result.Assets = append(result.Assets, asset)
		} else {
			result.UnsupportedAssets = append(result.UnsupportedAssets, asset)
		}
	}
	return result, nil
}

// scanAssetSources 沿已核正文树保留最近稳定块；不从URL、文件名或字符串猜资源。
func scanAssetSources(body []byte, document gen.PublishedRevisionRef) (_ []AssetSource, caught error) {
	defer try.Return(&caught)
	var root any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	try.RejectIf(decoder.Decode(&root) != nil, platform.CodeIntegrityError, false, "正文资源树不可读")
	result := []AssetSource{}
	var walk func(any, *gen.BlockRef) error
	walk = func(value any, current *gen.BlockRef) (caught error) {
		defer try.Return(&caught)
		switch node := value.(type) {
		case map[string]any:
			if attrs, ok := node["attrs"].(map[string]any); ok {
				if id, ok := attrs["blockId"].(string); ok {
					raw, _ := platform.CanonicalJSON(node)
					ref := gen.BlockRef{Document: document, BlockId: id, BlockHash: platform.HashBytes(raw)}
					current = &ref
				}
			}
			if _, asset := node["assetId"]; asset {
				raw, _ := json.Marshal(node)
				var ref AssetVersionRef
				try.RejectIf(json.Unmarshal(raw, &ref) != nil || current == nil || ref.AssetID == "" || ref.SHA256 == "", platform.CodeIntegrityError, false, "资源引用缺精确版本或稳定原块")
				result = append(result, AssetSource{Asset: ref, Block: *current})
				return nil
			}
			// map顺序不作为提取优先级；正文有序content先走，其他固定属性保持确定字典序。
			if content, ok := node["content"]; ok {
				try.Check(walk(content, current))
			}
			keys := make([]string, 0, len(node))
			for key := range node {
				if key != "content" {
					keys = append(keys, key)
				}
			}
			sort.Strings(keys)
			for _, key := range keys {
				try.Check(walk(node[key], current))
			}
		case []any:
			for _, child := range node {
				try.Check(walk(child, current))
			}
		}
		return nil
	}
	try.Check(walk(root, nil))
	return result, nil
}
func extractableMediaType(mediaType string) bool {
	switch mediaType {
	case "application/pdf", "text/plain", "text/markdown", "text/csv", "application/json", "image/png", "image/jpeg", "image/webp", "image/gif", "image/svg+xml", "video/mp4", "video/webm":
		return true
	}
	return false
}

// BuildMaterialBlocks 对已持久的完整机器原文视图按真实NFKC稳定边界续读，原页/描述路径不变。
func BuildMaterialBlocks(ctx context.Context, op OperationContext, leaf SourceLeaf, asset *gen.AssetRef, modelID string, space gen.EmbeddingSpace) (_ []chunk.SourceBlock, caught error) {
	defer try.Return(&caught)
	result := []chunk.SourceBlock{}
	start := int64(0)
	if leaf.Text == "" {
		return result, nil
	}
	for {
		normalized := try.Value(chunk.NormalizeSource(ctx, op, chunk.NormalizeSourceInput{Source: leaf.Text, PreprocessingVersion: space.PreprocessingVersion, StartByte: start}))
		tokenized := try.Value(modelruntime.TokenizeSource(ctx, op, modelruntime.TokenizeSourceInput{ModelID: modelID, Space: space, Text: normalized.Normalized}))
		offsets := make([]int, len(normalized.SourceOffsets))
		for i, value := range normalized.SourceOffsets {
			offsets[i] = leaf.BlockStart + int(value)
		}
		binding, _ := platform.CanonicalJSON([]any{leaf.Block, leaf.Path, space.PreprocessingVersion})
		result = append(result, chunk.SourceBlock{Block: leaf.Block, Normalized: normalized.Normalized, SourceOffsets: offsets, SourceByteStart: leaf.BlockStart + int(normalized.SourceStartByte), SourceByteEnd: leaf.BlockStart + int(normalized.SourceByteEnd), SourcePath: leaf.Path, TokenEnds: tokenized.TokenEnds, ContextVersionHash: platform.HashBytes(binding), Asset: asset})
		if normalized.NextByte == nil {
			return result, nil
		}
		start = *normalized.NextByte
	}
}

// ReadExtractionSourceView 只读同发布/原块/资源hash的不可变机器提取原文；不冒充人工正文。
func ReadExtractionSourceView(ctx context.Context, op OperationContext, value gen.Chunk) (_ SourceLeaf, caught error) {
	defer try.Return(&caught)
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	document, _ := platform.CanonicalJSON(value.Document)
	block, _ := platform.CanonicalJSON(value.Block)
	asset, _ := platform.CanonicalJSON(value.Asset)
	var text, hash string
	var start int
	err = runtime.DB.QueryRowContext(ctx, `SELECT source_text,source_hash,source_start FROM extraction_source_views WHERE site_id=? AND data_epoch=? AND publication_json=? AND block_json=? AND asset_json=? AND source_path=?`, op.Actor.SiteID, op.DataEpoch, document, block, asset, *value.SourcePath).Scan(&text, &hash, &start)
	try.IO(err, platform.CodeNotFound, false, "精确资源提取原文视图不存在")
	try.RejectIf(len(text) > 8<<20 || start < 0 || platform.HashBytes([]byte(text)) != hash, platform.CodeIntegrityError, false, "资源提取原文视图hash或范围损坏")
	return SourceLeaf{Block: value.Block, Path: *value.SourcePath, Text: text, BlockStart: start}, nil
}
