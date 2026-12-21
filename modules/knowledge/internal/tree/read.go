package tree

import (
	"context"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/pageindex"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

type ReadDocumentTreeInput = gen.ReadDocumentTreeInput
type ReadDocumentTreeResult = gen.ReadDocumentTreeResult
type SearchDocumentsInput = gen.SearchDocumentsInput
type SearchDocumentsResult = gen.SearchDocumentsResult

func requireQA(op platform.OperationContext) error {
	if op.Actor.Kind != "service" || op.CallerService != "qa" {
		return platform.NewError(platform.CodeForbidden, false, "章节树只给问答服务读取")
	}
	return nil
}

// ReadDocumentTree 返回一篇文档的 PageIndex 章节树（不含正文）。
func ReadDocumentTree(ctx context.Context, op platform.OperationContext, input ReadDocumentTreeInput) (_ ReadDocumentTreeResult, caught error) {
	defer try.Return(&caught)
	try.Check(requireQA(op))
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	row, found := try.Pair(load(ctx, op, runtime, input.DocumentId))
	result := ReadDocumentTreeResult{DocumentId: input.DocumentId, State: "missing", Nodes: []gen.TreeNode{}}
	if !found {
		return result, nil
	}
	result.State = gen.ReadDocumentTreeResultState(row.State)
	result.Title, result.Description, result.LineCount = row.Title, row.Description, row.Tree.LineCount
	if row.Reference.DocumentId != "" {
		reference := row.Reference
		result.Reference = &reference
	}
	result.Nodes = publicNodes(row.Tree.Structure)
	return result, nil
}

func publicNodes(nodes []pageindex.Node) []gen.TreeNode {
	result := make([]gen.TreeNode, 0, len(nodes))
	for _, node := range nodes {
		result = append(result, gen.TreeNode{NodeId: node.NodeID, Title: node.Title, LineNum: max(node.LineNum, 1), Summary: firstNonEmpty(node.Summary, node.PrefixSummary), Nodes: publicNodes(node.Nodes)})
	}
	return result
}

// section 是一个节点在 Markdown 里覆盖的行区间：从标题行到下一同级或更高级标题之前。
type section struct {
	node        pageindex.Node
	first, last int
}

// sections 前序列出全部节点及其行区间。
func sections(tree pageindex.Tree) []section {
	var result []section
	var walk func(nodes []pageindex.Node, end int)
	walk = func(nodes []pageindex.Node, end int) {
		for i, node := range nodes {
			last := end
			if i+1 < len(nodes) {
				last = nodes[i+1].LineNum - 1
			}
			result = append(result, section{node: node, first: node.LineNum, last: last})
			walk(node.Nodes, last)
		}
	}
	walk(tree.Structure, max(tree.LineCount, 1))
	return result
}

// text 取 Markdown 的行区间（含首尾）。
func text(lines []string, first, last int) string {
	first, last = max(first, 1), min(last, len(lines))
	if first > last {
		return ""
	}
	return strings.TrimSpace(strings.Join(lines[first-1:last], "\n"))
}

// blocksIn 列出与行区间相交的原文块，用于引用。
func blocksIn(lines []string, blocks []pageindex.Block, first, last int) []gen.SectionBlock {
	result := []gen.SectionBlock{}
	for _, block := range blocks {
		if block.LastLine < first || block.FirstLine > last {
			continue
		}
		result = append(result, gen.SectionBlock{BlockId: block.ID, Text: text(lines, block.FirstLine, block.LastLine)})
	}
	return result
}

// Tokenize 是检索用的分词：代码标识符保留原样，中日韩连续文字切成双字词。
func Tokenize(value string) []string {
	terms := []string{}
	var word strings.Builder
	var cjk []rune
	flushWord := func() {
		if word.Len() != 0 {
			terms = append(terms, strings.ToLower(word.String()))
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
	for _, r := range value {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			flushCJK()
			word.WriteRune(r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return terms
}

// SearchDocuments 在已建好的章节树里按关键词检索章节：标题命中权重最高，摘要次之，正文按词频计分。
func SearchDocuments(ctx context.Context, op platform.OperationContext, input SearchDocumentsInput) (_ SearchDocumentsResult, caught error) {
	defer try.Return(&caught)
	try.Check(requireQA(op))
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	query := map[string]bool{}
	for _, term := range Tokenize(input.Query) {
		query[term] = true
	}
	result := SearchDocumentsResult{Hits: []gen.SearchHit{}}
	if len(query) == 0 {
		return result, nil
	}
	only := map[string]bool{}
	if input.DocumentIds != nil {
		for _, id := range *input.DocumentIds {
			only[string(id)] = true
		}
	}
	limit := 8
	if input.Limit != nil {
		limit = *input.Limit
	}
	ids := []string{}
	for rows, queryErr := range platform.Rows(runtime.DB.QueryContext(ctx, `SELECT document_id FROM pageindex_trees WHERE site_id=? AND data_epoch=? AND state='ready' ORDER BY document_id`, op.Actor.SiteID, op.DataEpoch)) {
		try.IO(queryErr, platform.CodeInternal, false, "章节树不可读")
		var id string
		try.IO(rows.Scan(&id), platform.CodeInternal, false, "章节树不可读")
		if len(only) == 0 || only[id] {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		row, found := try.Pair(load(ctx, op, runtime, id))
		if !found {
			continue
		}
		lines := strings.Split(row.Markdown, "\n")
		for _, item := range sections(row.Tree) {
			// 只按本节自己的正文计分（到第一个子章节为止），父章节不重复吃子章节的分。
			own := item.last
			if len(item.node.Nodes) > 0 {
				own = item.node.Nodes[0].LineNum - 1
			}
			body := text(lines, item.first, own)
			score := scoreTerms(query, item.node.Title, 6) + scoreTerms(query, firstNonEmpty(item.node.Summary, item.node.PrefixSummary), 2) + scoreTerms(query, body, 1)
			if score == 0 {
				continue
			}
			result.Hits = append(result.Hits, gen.SearchHit{DocumentId: id, Reference: row.Reference, Title: row.Title, NodeId: item.node.NodeID, Section: item.node.Title,
				Excerpt: excerpt(body, query), Blocks: blocksIn(lines, row.Blocks, item.first, own), Score: score})
		}
	}
	sort.SliceStable(result.Hits, func(i, j int) bool { return result.Hits[i].Score > result.Hits[j].Score })
	if len(result.Hits) > limit {
		result.Hits = result.Hits[:limit]
	}
	return result, nil
}

// scoreTerms 统计查询词在文字里出现的情况：每个命中的词按出现次数（最多 5 次）乘权重计分。
func scoreTerms(query map[string]bool, value string, weight float32) float32 {
	if value == "" {
		return 0
	}
	counts := map[string]int{}
	for _, term := range Tokenize(value) {
		if query[term] {
			counts[term]++
		}
	}
	var score float32
	for _, count := range counts {
		score += float32(min(count, 5)) * weight
	}
	return score
}

// excerpt 取第一处命中前后的一段文字。
func excerpt(body string, query map[string]bool) string {
	runes := []rune(strings.Join(strings.Fields(body), " "))
	lower := strings.ToLower(string(runes))
	at := -1
	for term := range query {
		if index := strings.Index(lower, term); index >= 0 && (at < 0 || index < at) {
			at = index
		}
	}
	start := 0
	if at > 0 {
		start = max(utf8.RuneCountInString(lower[:at])-60, 0)
	}
	end := min(start+240, len(runes))
	value := string(runes[start:end])
	if start > 0 {
		value = "…" + value
	}
	if end < len(runes) {
		value += "…"
	}
	return value
}
