package tree

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

type ReadDocumentIndexInput = gen.ReadDocumentIndexInput
type ReadDocumentIndexResult = gen.ReadDocumentIndexResult

// Descriptions 读每篇已建好文档的 PageIndex 文档描述，只保留与当前发布正文同哈希的。
func Descriptions(ctx context.Context, op platform.OperationContext, runtime indexer.Runtime, nodes []TreeNode) (_ map[string]string, caught error) {
	defer try.Return(&caught)
	current := map[string]string{}
	for _, node := range nodes {
		current[node.DocumentID] = node.Reference.ContentHash
	}
	result := map[string]string{}
	for rows, queryErr := range platform.Rows(runtime.DB.QueryContext(ctx, `SELECT document_id,content_hash,description FROM pageindex_trees WHERE site_id=? AND data_epoch=? AND state='ready'`, op.Actor.SiteID, op.DataEpoch)) {
		try.IO(queryErr, platform.CodeInternal, false, "文档描述不可读")
		var id, hash, description string
		try.IO(rows.Scan(&id, &hash, &description), platform.CodeInternal, false, "文档描述不可读")
		if current[id] == hash && strings.TrimSpace(description) != "" {
			result[id] = description
		}
	}
	return result, nil
}

// ReadDocumentIndex 用发布树和 PageIndex 文档描述生成目录视图和分层 AGENTS.md 导航，不调模型。
func ReadDocumentIndex(ctx context.Context, op platform.OperationContext, input ReadDocumentIndexInput) (_ ReadDocumentIndexResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.CallerService != "qa", platform.CodeForbidden, false, "文档索引只给问答服务读取")
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	nodes := try.Value(PublishedTree(ctx, op, runtime))
	summaries := try.Value(Descriptions(ctx, op, runtime, nodes))
	depth := map[string]int{}
	parent := map[string]string{}
	for _, node := range nodes {
		if node.ParentID != nil {
			parent[node.DocumentID] = *node.ParentID
			depth[node.DocumentID] = depth[*node.ParentID] + 1
		}
	}
	inScope := func(id string) bool {
		if input.RootDocumentId == nil {
			return true
		}
		for current := id; current != ""; current = parent[current] {
			if current == *input.RootDocumentId {
				return true
			}
		}
		return false
	}
	guideOnly := input.GuideOnly != nil && *input.GuideOnly
	options := 200
	if input.MaxOptions != nil {
		options = *input.MaxOptions
	}
	version := []string{}
	markdown := strings.Builder{}
	result := ReadDocumentIndexResult{Entries: []gen.DocumentIndexEntry{}}
	for _, node := range nodes {
		summary := summaries[node.DocumentID]
		version = append(version, node.DocumentID+"\x00"+node.Reference.ContentHash+"\x00"+node.Title+"\x00"+summary)
		if guideOnly {
			continue
		}
		line := strings.Repeat("  ", depth[node.DocumentID]) + "- [" + node.Title + "](" + node.CanonicalPath + ")"
		if summary != "" {
			line += ": " + summary
		}
		markdown.WriteString(line + "\n")
		if inScope(node.DocumentID) && len(result.Entries) < options {
			text, level := node.Title, 0
			if summary != "" {
				text, level = node.Title+"\nSummary: "+summary, 1
			}
			result.Entries = append(result.Entries, gen.DocumentIndexEntry{Kind: "document", DocumentId: node.DocumentID, DocumentIds: []string{node.DocumentID}, Title: node.Title, Path: node.CanonicalPath, Text: text, Level: level})
		}
	}
	result.VersionHash = platform.HashBytes([]byte(strings.Join(version, "\n")))
	result.Markdown = markdown.String()
	root, offset, limit := "", 0, 40
	if input.RootDocumentId != nil {
		root = *input.RootDocumentId
	}
	if input.GuideOffset != nil {
		offset = *input.GuideOffset
	}
	if input.GuideLimit != nil {
		limit = *input.GuideLimit
	}
	result.AgentsMarkdown, result.NextGuideOffset = try.Pair(renderAgentGuide(nodes, summaries, root, offset, limit))
	return result, nil
}

// renderAgentGuide 生成当前层的 AGENTS.md 导航：直接子文档的标题、路径和 PageIndex 文档描述。
func renderAgentGuide(nodes []TreeNode, summaries map[string]string, root string, offset, limit int) (_ string, _ *int, caught error) {
	defer try.Return(&caught)
	try.RejectIf(offset < 0 || limit < 1 || limit > 128, platform.CodeValidation, false, "阅读指南分页参数不合法")
	byID := map[string]TreeNode{}
	children := map[string]int{}
	for _, node := range nodes {
		byID[node.DocumentID] = node
		if node.ParentID != nil {
			children[*node.ParentID]++
		}
	}
	if _, exists := byID[root]; root != "" && !exists {
		return "", nil, platform.NewError(platform.CodeNotFound, false, "指南分区不是当前公开文档")
	}
	var out strings.Builder
	path := "/AGENTS.md"
	if root != "" {
		path = "/" + root + "/AGENTS.md"
	}
	fmt.Fprintf(&out, "# %s\n\n", path)
	out.WriteString("这份阅读导航列出当前发布的文档和概况。沿标题与概况定位文章，用 read_document 返回的发布正文核对事实和引用。\n\n")
	out.WriteString("## 查阅方式\n\n- read_guide：进入文档分区或续读本层目录；下一页以 nextGuideOffset 为准。\n- read_document：先用 outlineOnly 浏览文章章节树（含章节摘要）；按章节 offset 和 endOffset 阅读对应正文。有 nextOffset 时可续读。\n- search_documents：按关键词在全部章节里检索。\n\n")
	if root != "" {
		node := byID[root]
		fmt.Fprintf(&out, "## 当前分区\n\n- 文档ID：`%s`\n- 标题：%s\n- 路径：%s\n", root, guideQuote(node.Title, 240), guideQuote(node.CanonicalPath, 512))
		if summary := summaries[root]; summary != "" {
			fmt.Fprintf(&out, "- 内容概况：%s\n", guideQuote(summary, 500))
		}
		out.WriteString("\n当前分区自身也有正文，可直接 read_document；子文档另列如下。\n\n")
	}
	direct := []TreeNode{}
	for _, node := range nodes {
		parent := ""
		if node.ParentID != nil {
			if _, visible := byID[*node.ParentID]; visible {
				parent = *node.ParentID
			}
		}
		if parent == root {
			direct = append(direct, node)
		}
	}
	try.RejectIf(offset > len(direct), platform.CodeValidation, false, "阅读指南起点超过本层目录")
	fmt.Fprintf(&out, "## 本层目录（共%d篇，当前%d—%d）\n\n", len(direct), min(offset+1, len(direct)), min(offset+limit, len(direct)))
	for _, node := range direct[offset:min(offset+limit, len(direct))] {
		fmt.Fprintf(&out, "- 文档ID：`%s`；标题：%s；路径：%s\n", node.DocumentID, guideQuote(node.Title, 240), guideQuote(node.CanonicalPath, 512))
		if summary := summaries[node.DocumentID]; summary != "" {
			fmt.Fprintf(&out, "  - 概况：%s\n", guideQuote(summary, 500))
		} else {
			out.WriteString("  - 阅读正文可了解内容概况。\n")
		}
		if children[node.DocumentID] > 0 {
			fmt.Fprintf(&out, "  - 另有%d篇直接子文档，可 read_guide 进入此文档ID。\n", children[node.DocumentID])
		}
	}
	if len(direct) == 0 {
		out.WriteString("本层没有子文档。\n")
	}
	if next := offset + limit; next < len(direct) {
		fmt.Fprintf(&out, "\n本层尚未读完。继续使用相同 rootDocumentId 和 guideOffset=%d。\n", next)
		return out.String(), &next, nil
	}
	return out.String(), nil, nil
}

func guideQuote(text string, limit int) string {
	return strconv.Quote(platform.Clip(strings.Join(strings.Fields(text), " "), limit))
}
