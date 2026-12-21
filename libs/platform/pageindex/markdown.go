package pageindex

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Block 是正文里一个带 blockId 的块在 Markdown 里的位置（从 1 开始的行号区间）。
type Block struct {
	ID        string `json:"blockId"`
	FirstLine int    `json:"firstLine"`
	LastLine  int    `json:"lastLine"`
}

type bodyNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Content []bodyNode     `json:"content"`
	Marks   []struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	} `json:"marks"`
}

// BodyMarkdown 把发布正文（Tiptap JSON）写成交给 PageIndex 的 Markdown：
// 标题用 #，列表用 -，代码块加围栏，块之间空一行；同时记下每个 blockId 落在哪几行，
// 让 PageIndex 按行号给出的章节能对回原文块，用于引用。
func BodyMarkdown(body []byte) (string, []Block, error) {
	var root bodyNode
	if err := json.Unmarshal(body, &root); err != nil {
		return "", nil, err
	}
	w := &markdownWriter{}
	w.visit(root)
	return strings.TrimRight(w.out.String(), "\n") + "\n", w.blocks, nil
}

type markdownWriter struct {
	out    strings.Builder
	blocks []Block
}

func (w *markdownWriter) line() int { return strings.Count(w.out.String(), "\n") + 1 }

func (w *markdownWriter) visit(node bodyNode) {
	if id, _ := node.Attrs["blockId"].(string); id != "" {
		first := w.line()
		var text strings.Builder
		writeText(&text, node, "")
		value := strings.TrimSpace(text.String())
		if value == "" {
			return
		}
		w.out.WriteString(value + "\n\n")
		w.blocks = append(w.blocks, Block{ID: id, FirstLine: first, LastLine: w.line() - 2})
		return
	}
	for _, child := range node.Content {
		w.visit(child)
	}
}

func writeText(out *strings.Builder, node bodyNode, indent string) {
	switch node.Type {
	case "text":
		text := node.Text
		for _, mark := range node.Marks {
			switch mark.Type {
			case "link":
				if href, ok := mark.Attrs["href"].(string); ok && href != "" {
					text = "[" + text + "](" + href + ")"
				}
			case "code":
				text = "`" + text + "`"
			case "strike":
				text = "~~" + text + "~~"
			}
		}
		out.WriteString(text)
		return
	case "hardBreak":
		out.WriteString("\n" + indent)
		return
	case "heading":
		level, _ := node.Attrs["level"].(float64)
		out.WriteString(strings.Repeat("#", min(max(int(level), 1), 6)) + " ")
		// 标题文字压成一行，PageIndex 只认单行标题。
		var inner strings.Builder
		writeChildren(&inner, node, "")
		out.WriteString(strings.Join(strings.Fields(inner.String()), " "))
		return
	case "codeBlock":
		language, _ := node.Attrs["language"].(string)
		out.WriteString("```" + language + "\n")
		writeChildren(out, node, indent)
		out.WriteString("\n```")
		return
	case "bulletList", "orderedList", "taskList":
		for index, item := range node.Content {
			marker := "- "
			if node.Type == "orderedList" {
				marker = strconv.Itoa(index+1) + ". "
			}
			out.WriteString(indent + marker)
			for i, child := range item.Content {
				if i > 0 {
					out.WriteString("\n" + indent + "  ")
				}
				writeText(out, child, indent+"  ")
			}
			out.WriteString("\n")
		}
		return
	case "tableRow":
		for _, cell := range node.Content {
			var inner strings.Builder
			writeChildren(&inner, cell, "")
			out.WriteString("| " + strings.Join(strings.Fields(inner.String()), " ") + " ")
		}
		out.WriteString("|\n")
		return
	case "image":
		alt, _ := node.Attrs["alt"].(string)
		caption, _ := node.Attrs["caption"].(string)
		out.WriteString("[图片：" + strings.TrimSpace(alt+" "+caption) + "]")
		return
	case "inlineMath", "blockMath", "mathInline", "mathBlock":
		formula, _ := node.Attrs["latex"].(string)
		if formula == "" {
			formula, _ = node.Attrs["formula"].(string)
		}
		out.WriteString("$" + formula + "$")
		return
	case "video", "attachment", "file":
		out.WriteString("[媒体/附件")
		for _, key := range []string{"title", "fileName", "name", "caption"} {
			if value, _ := node.Attrs[key].(string); value != "" {
				out.WriteString(" " + value)
			}
		}
		out.WriteString("]")
		return
	case "paragraph":
		writeChildren(out, node, indent)
		return
	}
	writeChildren(out, node, indent)
}

func writeChildren(out *strings.Builder, node bodyNode, indent string) {
	for _, child := range node.Content {
		writeText(out, child, indent)
	}
}
