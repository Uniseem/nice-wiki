package translation

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gmfast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"nice-wiki/libs/platform"
)

var markdownParser = goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()

type markdownNode struct {
	kind       ast.NodeKind
	entering   bool
	attributes string
}

// checkMarkdownStructure 对比片段的结构和固定内容，正文仍由编辑器源树重建。
func checkMarkdownStructure(source, target string) error {
	if source == target {
		return nil
	}
	want, got := markdownNodes([]byte(source)), markdownNodes([]byte(target))
	for index := range max(len(want), len(got)) {
		if index >= len(want) || index >= len(got) || want[index] != got[index] {
			expected, actual := "末尾", "末尾"
			if index < len(want) {
				expected = want[index].kind.String()
			}
			if index < len(got) {
				actual = got[index].kind.String()
			}
			if expected == actual {
				return platform.NewError(platform.CodeIntegrityError, false, "沿用原文 Markdown %s 节点的格式、层级及固定内容", expected)
			}
			return platform.NewError(platform.CodeIntegrityError, false, "保持原文 Markdown 节点 %s 的层级和顺序。当前译文节点为 %s", expected, actual)
		}
	}
	return nil
}

func markdownNodes(source []byte) []markdownNode {
	var nodes []markdownNode
	root := markdownParser.Parse(text.NewReader(source))
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		switch node.Kind() {
		case ast.KindDocument, ast.KindText, ast.KindString:
			return ast.WalkContinue, nil
		}
		shape := markdownNode{kind: node.Kind(), entering: entering}
		if entering {
			switch node := node.(type) {
			case *ast.Heading:
				shape.attributes = strconv.Itoa(node.Level)
			case *ast.List:
				shape.attributes = fmt.Sprintf("%t:%d", node.IsOrdered(), node.Start)
			case *ast.Link:
				shape.attributes = string(node.Destination)
			case *ast.Image:
				shape.attributes = string(node.Destination)
			case *ast.AutoLink:
				shape.attributes = string(node.URL(source))
			case *ast.FencedCodeBlock:
				shape.attributes = string(node.Language(source)) + "\x00" + string(node.Text(source))
			case *ast.CodeBlock, *ast.CodeSpan, *ast.HTMLBlock, *ast.RawHTML:
				shape.attributes = string(node.Text(source))
			case *ast.Emphasis:
				shape.attributes = strconv.Itoa(node.Level)
			case *gmfast.TableCell:
				shape.attributes = node.Alignment.String() + ":" + strconv.FormatBool(strings.TrimSpace(string(node.Text(source))) != "")
			case *gmfast.TaskCheckBox:
				shape.attributes = strconv.FormatBool(node.IsChecked)
			}
		}
		nodes = append(nodes, shape)
		return ast.WalkContinue, nil
	})
	return nodes
}
