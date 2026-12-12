package search

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	"nice-wiki/modules/knowledge/internal/source"
)

// ValidateSectionSources 回读本域保存的精确发布原文视图，不取latest，也不把机器背景当引文。
func ValidateSectionSources(ctx context.Context, op OperationContext, chunks []gen.Chunk) (caught error) {
	defer try.Return(&caught)
	views := map[string]map[string]source.SourceLeaf{}
	for _, value := range chunks {
		if value.SourcePath == nil {
			continue
		} // 旧无path索引沿原证据映射兼容，不猜新叶路径。
		if value.Asset != nil {
			leaf, err := source.ReadExtractionSourceView(ctx, op, value)
			try.Check(err)
			err = ValidateSourceRange(value, leaf)
			try.Check(err)
			continue
		}
		key := publicationKey(value.Document)
		leaves, found := views[key]
		if !found {
			runtime, err := indexer.RuntimeFromContext(ctx)
			try.Check(err)
			documentRaw, _ := platform.CanonicalJSON(value.Document)
			var body []byte
			err = runtime.DB.QueryRowContext(ctx, `SELECT s.body_json FROM build_sources s JOIN builds b ON b.build_id=s.build_id WHERE b.site_id=? AND b.data_epoch=? AND b.document_json=? ORDER BY b.generation DESC LIMIT 1`, op.Actor.SiteID, op.DataEpoch, documentRaw).Scan(&body)
			try.IO(err, platform.CodeIntegrityError, false, "精确证据源快照不可读")
			try.RejectIf(len(body) > 16<<20 || platform.HashBytes(body) != value.Document.ContentHash, platform.CodeIntegrityError, false, "证据原文hash不一致")
			original, err := source.CollectSourceLeaves(body, value.Document)
			try.Check(err)
			// 旧索引按文本节点逐个切叶，路径与合并叶不重叠，两种都能查到。
			legacy, err := source.CollectLegacySourceLeaves(body, value.Document)
			try.Check(err)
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
