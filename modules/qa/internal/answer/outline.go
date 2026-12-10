package answer

import (
	"encoding/json"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/modules/qa/internal/gen"
)

type pageIndexHeading struct {
	outline agentOutline
	level   int
	block   int
}

type pageIndexNode struct {
	heading  pageIndexHeading
	children []*pageIndexNode
}

// 章节建树移植自 PageIndex 0.8.9 的 build_tree_from_nodes。
// Copyright (c) 2025 Vectify AI。MIT 许可见 docs/licenses/PageIndex-MIT.txt。
// Wiki 使用发布正文的字符偏移代替 Markdown 行号，并保留子树结束位置供按章读取。
func buildPageIndexTree(headings []pageIndexHeading, end int) ([]*pageIndexNode, map[int]*pageIndexNode) {
	var stack, roots []*pageIndexNode
	byOffset := make(map[int]*pageIndexNode, len(headings))
	for _, heading := range headings {
		heading.outline.EndOffset = end
		node := &pageIndexNode{heading: heading}
		for len(stack) > 0 && stack[len(stack)-1].heading.level >= heading.level {
			stack[len(stack)-1].heading.outline.EndOffset = heading.outline.Offset
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			roots = append(roots, node)
		} else {
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, node)
		}
		stack = append(stack, node)
		byOffset[heading.outline.Offset] = node
	}
	return roots, byOffset
}

func renderPageIndexOutline(page agentDocumentPage, headings []pageIndexHeading, blocks []agentSourceBlock, arguments agentDocumentArguments, maximumBytes int) (agentDocumentPage, []gen.Citation, error) {
	nodes, byOffset := buildPageIndexTree(headings, page.Total)
	if arguments.BranchOffset != nil {
		branch := byOffset[*arguments.BranchOffset]
		if branch == nil {
			return page, nil, platform.NewError(platform.CodeValidation, false, "章节起点不在当前文章目录中")
		}
		nodes = branch.children
	}
	if arguments.OutlineOffset > len(nodes) {
		return page, nil, platform.NewError(platform.CodeValidation, false, "章节分页起点超过当前分支")
	}
	page.Outline = []agentOutline{}
	for index := arguments.OutlineOffset; index < min(len(nodes), arguments.OutlineOffset+20); index++ {
		node := nodes[index]
		outline := node.heading.outline
		outline.HasChildren = len(node.children) > 0
		if next := node.heading.block + 1; next < len(blocks) && blocks[next].Offset < outline.EndOffset && byOffset[blocks[next].Offset] == nil {
			text := blocks[next].Text
			outline.Preview = strings.Join(strings.Fields(string(text[:min(180, len(text))])), " ")
		}
		page.Outline = append(page.Outline, outline)
	}
	for {
		next := arguments.OutlineOffset + len(page.Outline)
		page.NextOutlineOffset = nil
		if next < len(nodes) {
			page.NextOutlineOffset = &next
		}
		raw, _ := json.Marshal(page)
		if len(raw) <= maximumBytes && (next == len(nodes) || len(page.Outline) > 0) {
			return page, nil, nil
		}
		if len(page.Outline) == 0 {
			return page, nil, platform.NewError(platform.CodeBudgetExceeded, false, "章节目录超出当前窗口")
		}
		page.Outline = page.Outline[:len(page.Outline)-1]
	}
}
