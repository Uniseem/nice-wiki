package publicsite

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"sync"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/public-site/internal/gen"
)

// TiptapDocument 保留生产方节点和属性；渲染只读，不改写正文文件。
type TiptapDocument struct {
	SchemaVersion int          `json:"schemaVersion"`
	Type          string       `json:"type"`
	Content       []TiptapNode `json:"content"`
}
type TiptapNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Text    string         `json:"text,omitempty"`
	Content []TiptapNode   `json:"content,omitempty"`
	Marks   []TiptapMark   `json:"marks,omitempty"`
}
type TiptapMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}
type AssetVersionRef struct {
	AssetID   string `json:"assetId"`
	Version   int    `json:"version"`
	SHA256    string `json:"sha256"`
	MediaType string `json:"mediaType"`
	ByteSize  int64  `json:"byteSize"`
}
type ParseTiptapDocumentInput struct {
	Document json.RawMessage
	MaxBytes int64
}
type ParseTiptapDocumentResult struct {
	Document  TiptapDocument
	Headings  []Heading
	MediaRefs []AssetVersionRef
}

var documentValidator = sync.OnceValues(func() (func(json.RawMessage) error, error) {
	return apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "PublishedDocumentBody")
})

// ParseTiptapDocument 在正文边界按 content 唯一 schema 验证一次，并核树深度及稳定标识。
func ParseTiptapDocument(ctx context.Context, op platform.OperationContext, in ParseTiptapDocumentInput) (_ ParseTiptapDocumentResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(int64(len(in.Document)) > in.MaxBytes, platform.CodeValidation, false, "BODY_TOO_LARGE")
	validate, err := documentValidator()
	try.Check(err)
	err = validate(in.Document)
	try.Check(err)
	var document TiptapDocument
	err = json.Unmarshal(in.Document, &document)
	try.RejectIf(err != nil, platform.CodeValidation, false, "INVALID_DOCUMENT")
	headings := make([]Heading, 0)
	assets := make([]AssetVersionRef, 0)
	seenIDs := make(map[string]bool)
	seenAssets := make(map[string]bool)
	var collectAsset func(any) error
	collectAsset = func(value any) (caught error) {
		defer try.Return(&caught)
		switch item := value.(type) {
		case map[string]any:
			if id, ok := item["assetId"].(string); ok {
				raw, err := json.Marshal(item)
				try.Check(err)
				var asset AssetVersionRef
				err = json.Unmarshal(raw, &asset)
				try.Check(err)
				key := id + ":" + asset.SHA256
				if !seenAssets[key] {
					seenAssets[key] = true
					assets = append(assets, asset)
				}
				return nil
			}
			for _, child := range item {
				try.Check(collectAsset(child))
			}
		case []any:
			for _, child := range item {
				try.Check(collectAsset(child))
			}
		}
		return nil
	}
	var visit func(TiptapNode, int, bool) error
	visit = func(node TiptapNode, depth int, inColumns bool) (caught error) {
		defer try.Return(&caught)
		try.RejectIf(depth > 64, platform.CodeValidation, false, "DOCUMENT_TOO_DEEP")
		for _, key := range []string{"blockId", "columnId", "cellId"} {
			if id := attrString(node.Attrs, key); id != "" {
				try.RejectIf(seenIDs[id], platform.CodeIntegrityError, false, "DUPLICATE_BLOCK_ID")
				seenIDs[id] = true
			}
		}
		if node.Type == "heading" {
			headings = append(headings, Heading{Level: attrInt(node.Attrs, "level"), Text: nodeText(node), BlockID: attrString(node.Attrs, "blockId")})
		}
		try.RejectIf(node.Type == "columns" && inColumns, platform.CodeValidation, false, "NESTED_COLUMNS")
		try.Check(collectAsset(node.Attrs))
		for _, child := range node.Content {
			try.Check(visit(child, depth+1, inColumns || node.Type == "columns"))
		}
		return nil
	}
	for _, node := range document.Content {
		err = visit(node, 1, false)
		try.Check(err)
	}
	return ParseTiptapDocumentResult{document, headings, assets}, nil
}

func attrString(attrs map[string]any, key string) string {
	value, _ := attrs[key].(string)
	return value
}
func attrInt(attrs map[string]any, key string) int {
	value, _ := attrs[key].(float64)
	return int(value)
}
func nodeText(node TiptapNode) string {
	result := node.Text
	if node.Type == "inlineMath" || node.Type == "mathBlock" {
		result += attrString(node.Attrs, "latex")
	}
	for _, child := range node.Content {
		result += nodeText(child)
	}
	return result
}
func assetFrom(value any) (AssetVersionRef, bool) {
	raw, err := json.Marshal(value)
	if err != nil {
		return AssetVersionRef{}, false
	}
	var asset AssetVersionRef
	if json.Unmarshal(raw, &asset) != nil || asset.AssetID == "" {
		return AssetVersionRef{}, false
	}
	return asset, true
}

const attachmentIcon = `<svg class="size-4 shrink-0 text-muted" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m13.5 7.5-5.3 5.3a3.25 3.25 0 0 1-4.6-4.6l5.6-5.6a2.1 2.1 0 0 1 3 3L6.6 11.2a1 1 0 0 1-1.4-1.4L10.5 4.5"/></svg>`

type RenderTiptapHTMLInput struct {
	Document TiptapDocument
	Locale   string
	Assets   []PublicAsset
	Links    map[string]string
}
type RenderTiptapHTMLResult struct {
	SafeHTML     string
	ContainsMath bool
}

// HTML 和 Markdown 都用 ArcMD 的标注属性，样式由 Wiki 的阅读页绘制。
func annotationSpan(text string, attrs map[string]any) string {
	color := attrString(attrs, "color")
	ink := ""
	if color != "" {
		ink = ` data-mark-color="` + html.EscapeString(color) + `"`
	}
	return `<span data-mark="` + html.EscapeString(attrString(attrs, "variant")) + `"` + ink + `>` + text + `</span>`
}

func alignmentAttribute(attrs map[string]any) string {
	switch align := attrString(attrs, "align"); align {
	case "left", "center", "right":
		return ` style="text-align:` + align + `"`
	}
	return ""
}

// RenderTiptapHTML 完整呈现所有已登记块；平台播放器只输出本地封面及点击入口。
func RenderTiptapHTML(ctx context.Context, op platform.OperationContext, in RenderTiptapHTMLInput) (_ RenderTiptapHTMLResult, caught error) {
	defer try.Return(&caught)
	assets := make(map[string]PublicAsset)
	for _, asset := range in.Assets {
		assets[asset.Asset.AssetID+":"+asset.Asset.SHA256] = asset
	}
	containsMath := false
	// 正文里少量固定提示（目标不可用、播放入口等）按页面语言显示，和页面外壳用同一套界面文字。
	catalog := loadUIStrings(ctx, in.Locale)
	tr := func(key string) string { return uiText(in.Locale, catalog, key) }
	var render func(TiptapNode) (string, error)
	var children func(TiptapNode) (string, error)
	children = func(node TiptapNode) (string, error) {
		var output strings.Builder
		for _, child := range node.Content {
			markup, err := render(child)
			if err != nil {
				return "", err
			}
			output.WriteString(markup)
		}
		return output.String(), nil
	}
	// 图注是行内内容数组，和正文行内节点一样渲染；显示宽度与编辑器一致，作为最大宽度。
	figure := func(node TiptapNode, inner string) (string, error) {
		style := ""
		if width := attrInt(node.Attrs, "widthPercent"); width > 0 && width < 100 {
			style = fmt.Sprintf(" style=\"max-width:%d%%\"", width)
		}
		caption := ""
		if items, ok := node.Attrs["caption"].([]any); ok && len(items) > 0 {
			var inline []TiptapNode
			if raw, err := json.Marshal(items); err == nil && json.Unmarshal(raw, &inline) == nil {
				markup, err := children(TiptapNode{Content: inline})
				if err != nil {
					return "", err
				}
				if markup != "" {
					caption = "<figcaption>" + markup + "</figcaption>"
				}
			}
		}
		if node.Type == "video" && caption == "" {
			if title := attrString(node.Attrs, "title"); title != "" {
				caption = "<figcaption>" + html.EscapeString(title) + "</figcaption>"
			}
		}
		return "<figure" + style + ">" + inner + caption + "</figure>", nil
	}
	media := func(value any) (PublicAsset, bool) {
		asset, ok := assetFrom(value)
		if !ok {
			return PublicAsset{}, false
		}
		delivery, ok := assets[asset.AssetID+":"+asset.SHA256]
		return delivery, ok && safeLink(delivery.URL)
	}
	render = func(node TiptapNode) (_ string, caught error) {
		defer try.Return(&caught)
		id := attrString(node.Attrs, "blockId")
		idAttribute := ""
		if id != "" {
			idAttribute = " id=\"" + html.EscapeString(id) + "\""
		}
		if node.Type == "text" {
			text := html.EscapeString(node.Text)
			for _, mark := range node.Marks {
				tag := ""
				switch mark.Type {
				case "bold":
					tag = "strong"
				case "italic":
					tag = "em"
				case "underline":
					tag = "u"
				case "annotation":
					text = annotationSpan(text, mark.Attrs)
					continue
				case "strike":
					tag = "s"
				case "code":
					tag = "code"
				case "highlight":
					tag = "mark"
					if color := attrString(mark.Attrs, "color"); hexColor.MatchString(color) {
						text = "<mark data-color=\"" + color + "\" style=\"--nw-annotation-color:" + color + "\">" + text + "</mark>"
						continue
					}
				case "link":
					href := markHref(mark, in.Links)
					if href != "" {
						text = "<a href=\"" + html.EscapeString(href) + "\"" + externalLinkAttributes(href) + ">" + text + "</a>"
					} else {
						text = "<span class=\"link-unavailable\" title=\"" + html.EscapeString(tr("目标暂不可用")) + "\">" + text + "</span>"
					}
					continue
				default:
					return "", platform.NewError(platform.CodeValidation, false, "UNSUPPORTED_MARK")
				}
				text = "<" + tag + ">" + text + "</" + tag + ">"
			}
			return text, nil
		}
		if node.Type == "inlineMath" || node.Type == "mathBlock" {
			containsMath = true
			tag := "span"
			if node.Type == "mathBlock" {
				tag = "div"
			}
			return "<" + tag + idAttribute + " class=\"math-source\">" + html.EscapeString(attrString(node.Attrs, "latex")) + "</" + tag + ">", nil
		}
		if node.Type == "codeBlock" {
			var output strings.Builder
			language := attrString(node.Attrs, "language")
			if language == "" {
				language = "plaintext"
			}
			lexer := lexers.Get(language)
			if lexer == nil {
				lexer = lexers.Fallback
			}
			iterator, err := lexer.Tokenise(nil, nodeText(node))
			if err == nil {
				// 用类名输出，配色（浅色 github / 深色 github-dark）由页面头部按明暗主题提供。
				err = chromahtml.New(chromahtml.WithClasses(true)).Format(&output, styles.Get("github"), iterator)
			}
			try.RejectIf(err != nil, platform.CodeInternal, false, "CODE_HIGHLIGHT_FAILED")
			return "<div" + idAttribute + " class=\"code-block\" data-language=\"" + html.EscapeString(language) + "\">" + output.String() + "</div>", nil
		}
		if node.Type == "image" || node.Type == "drawing" || node.Type == "attachment" || node.Type == "video" {
			value := node.Attrs["asset"]
			label := attrString(node.Attrs, "alt")
			if node.Type == "drawing" {
				value = node.Attrs["lightSVG"]
				label = tr("画板")
			}
			if node.Type == "attachment" {
				label = attrString(node.Attrs, "displayName")
			}
			if node.Type == "video" {
				label = attrString(node.Attrs, "title")
				source, _ := node.Attrs["source"].(map[string]any)
				value = source["asset"]
			}
			delivery, ok := media(value)
			if node.Type == "video" {
				source, _ := node.Attrs["source"].(map[string]any)
				if attrString(source, "kind") == "platform" {
					poster, hasPoster := media(node.Attrs["poster"])
					picture := ""
					if hasPoster {
						picture = "<img loading=\"lazy\" src=\"" + html.EscapeString(poster.URL) + "\" alt=\"" + html.EscapeString(label) + "\">"
					}
					snapshot, _ := source["snapshot"].(map[string]any)
					href := attrString(snapshot, "canonicalURL")
					link := ""
					if safeLink(href) {
						link = "<a href=\"" + html.EscapeString(href) + "\" target=\"_blank\" rel=\"noopener noreferrer\">" + html.EscapeString(tr("打开视频")) + "</a>"
					}
					embed := attrString(snapshot, "embedURL")
					if safeLink(embed) && strings.HasPrefix(embed, "https://") {
						link = "<button type=\"button\" data-embed=\"" + html.EscapeString(embed) + "\" data-title=\"" + html.EscapeString(label) + "\">" + html.EscapeString(tr("点击播放")) + "</button>" + link
					}
					return "<figure" + idAttribute + " class=\"platform-video\">" + picture + "<figcaption>" + html.EscapeString(label) + "</figcaption>" + link + "</figure>", nil
				}
			}
			if !ok {
				notice := tr("资源暂不可用")
				if label != "" {
					notice = label + " · " + notice
				}
				return "<div" + idAttribute + " class=\"media-unavailable\" style=\"width:640px;max-width:100%;min-height:180px\">" + html.EscapeString(notice) + "</div>", nil
			}
			if node.Type == "attachment" {
				return "<p><a" + idAttribute + " class=\"attachment\" href=\"" + html.EscapeString(delivery.URL) + "\" download>" + attachmentIcon + html.EscapeString(label) + "</a></p>", nil
			}
			if node.Type == "video" {
				poster, _ := media(node.Attrs["poster"])
				posterAttr, description := "", ""
				if poster.URL != "" {
					posterAttr = " poster=\"" + html.EscapeString(poster.URL) + "\""
				}
				if text := attrString(node.Attrs, "description"); text != "" {
					description = "<p>" + html.EscapeString(text) + "</p>"
				}
				video, err := figure(node, "<video"+idAttribute+" controls playsinline preload=\"metadata\" src=\""+html.EscapeString(delivery.URL)+"\""+posterAttr+"></video>")
				return video + description, err
			}
			if label == "" {
				label = delivery.Alt
			}
			var srcset strings.Builder
			for _, variant := range delivery.Srcset {
				if !safeLink(variant.URL) {
					continue
				}
				if srcset.Len() > 0 {
					srcset.WriteString(", ")
				}
				fmt.Fprintf(&srcset, "%s %dw", html.EscapeString(variant.URL), variant.Width)
			}
			dimensions := ""
			if delivery.Width > 0 && delivery.Height > 0 {
				dimensions = fmt.Sprintf(" width=\"%d\" height=\"%d\"", delivery.Width, delivery.Height)
			}
			responsive := ""
			if srcset.Len() > 0 {
				responsive = " srcset=\"" + srcset.String() + "\" sizes=\"(max-width:900px) 100vw, 760px\""
			}
			image := "<img" + idAttribute + " loading=\"lazy\" src=\"" + html.EscapeString(delivery.URL) + "\" alt=\"" + html.EscapeString(label) + "\"" + responsive + dimensions + ">"
			if node.Type == "drawing" {
				// 浅色与深色两张图都输出，按页面的明暗主题（而不是系统设置）显示其中一张。
				image = "<img" + idAttribute + " class=\"drawing drawing-light\" loading=\"lazy\" src=\"" + html.EscapeString(delivery.URL) + "\" alt=\"" + html.EscapeString(label) + "\">"
				if dark, available := media(node.Attrs["darkSVG"]); available {
					image += "<img class=\"drawing drawing-dark\" loading=\"lazy\" src=\"" + html.EscapeString(dark.URL) + "\" alt=\"" + html.EscapeString(label) + "\">"
				}
			}
			return figure(node, image)
		}
		text := try.Value(children(node))
		tag := ""
		attributes := idAttribute
		switch node.Type {
		case "paragraph":
			tag = "p"
			attributes += alignmentAttribute(node.Attrs)
		case "heading":
			tag = fmt.Sprintf("h%d", attrInt(node.Attrs, "level"))
			attributes += alignmentAttribute(node.Attrs)
		case "blockquote":
			tag = "blockquote"
		case "horizontalRule":
			return "<hr" + attributes + ">", nil
		case "hardBreak":
			return "<br>", nil
		case "bulletList":
			tag = "ul"
		case "orderedList":
			tag = "ol"
			attributes += fmt.Sprintf(" start=\"%d\"", attrInt(node.Attrs, "start"))
		case "taskList":
			tag = "ul"
			attributes += " class=\"task-list\""
		case "listItem":
			tag = "li"
		case "taskItem":
			tag = "li"
			checked := ""
			if value, _ := node.Attrs["checked"].(bool); value {
				checked = " checked"
			}
			// 正文包一层 div：任务项可含多段和嵌套子任务，竖排在勾选框右侧（与编辑器结构一致）。
			text = "<input type=\"checkbox\" disabled" + checked + "><div>" + text + "</div>"
		case "callout":
			tag = "aside"
			attributes += " class=\"callout " + html.EscapeString(attrString(node.Attrs, "kind")) + "\""
		case "table":
			tag = "table"
		case "tableRow":
			tag = "tr"
		case "tableCell", "tableHeader":
			tag = "td"
			if node.Type == "tableHeader" {
				tag = "th"
			}
			attributes += fmt.Sprintf(" colspan=\"%d\" rowspan=\"%d\"", attrInt(node.Attrs, "colspan"), attrInt(node.Attrs, "rowspan"))
			var style strings.Builder
			if color := attrString(node.Attrs, "backgroundColor"); hexColor.MatchString(color) {
				attributes += " data-background=\"" + color + "\""
				style.WriteString("--nw-annotation-color:" + color + ";")
			}
			if values, ok := node.Attrs["colwidth"].([]any); ok {
				width := 0
				for _, value := range values {
					if px, ok := value.(float64); ok && px >= 40 && px <= 1200 {
						width += int(px)
					}
				}
				if width > 0 {
					fmt.Fprintf(&style, "width:%dpx;", width)
				}
			}
			if style.Len() > 0 {
				attributes += " style=\"" + style.String() + "\""
			}
		case "columns":
			tag = "div"
			var columns strings.Builder
			if values, ok := node.Attrs["widthRatios"].([]any); ok {
				for _, value := range values {
					if ratio, ok := value.(float64); ok {
						fmt.Fprintf(&columns, "%gfr ", ratio)
					}
				}
			}
			attributes += " class=\"columns\" style=\"grid-template-columns:" + columns.String() + "\""
		case "column":
			tag = "div"
			attributes += " class=\"column\""
		default:
			return "", platform.NewError(platform.CodeValidation, false, "UNSUPPORTED_NODE")
		}
		if tag == "table" {
			// 宽表格在窄屏上横向滚动，不撑破版面。
			return "<div class=\"table-wrap\"><table" + attributes + ">" + text + "</table></div>", nil
		}
		return "<" + tag + attributes + ">" + text + "</" + tag + ">", nil
	}
	markup := try.Value(children(TiptapNode{Content: in.Document.Content}))
	try.RejectIf(len(markup) > publishedBodyLimit, platform.CodeValidation, false, "BODY_TOO_LARGE")
	return RenderTiptapHTMLResult{markup, containsMath}, nil
}

type PublicAsset struct {
	Asset  AssetVersionRef `json:"asset"`
	URL    string          `json:"url"`
	Width  int             `json:"width"`
	Height int             `json:"height"`
	Alt    string          `json:"alt"`
	Srcset []ImageSource   `json:"srcset"`
}
type ImageSource struct {
	Width int    `json:"width"`
	URL   string `json:"url"`
}
type RenderTiptapMarkdownInput struct {
	Document TiptapDocument
	Locale   string
	Assets   []PublicAsset
	Links    map[string]string
}
type RenderTiptapMarkdownResult struct{ Markdown string }

// RenderTiptapMarkdown 不运行模型；未知资源只显示文字，不输出未经 manifest 授权的地址。
func RenderTiptapMarkdown(ctx context.Context, op platform.OperationContext, in RenderTiptapMarkdownInput) (_ RenderTiptapMarkdownResult, caught error) {
	defer try.Return(&caught)
	assets := make(map[string]PublicAsset)
	for _, asset := range in.Assets {
		assets[asset.Asset.AssetID+":"+asset.Asset.SHA256] = asset
	}
	var render func(TiptapNode) (string, error)
	var children func(TiptapNode) (string, error)
	children = func(node TiptapNode) (string, error) {
		var output strings.Builder
		for _, child := range node.Content {
			text, err := render(child)
			if err != nil {
				return "", err
			}
			output.WriteString(text)
		}
		return output.String(), nil
	}
	render = func(node TiptapNode) (_ string, caught error) {
		defer try.Return(&caught)
		if node.Type == "text" {
			text := markdownEscape(node.Text)
			for _, mark := range node.Marks {
				switch mark.Type {
				case "bold":
					text = "**" + text + "**"
				case "italic":
					text = "*" + text + "*"
				case "strike":
					text = "~~" + text + "~~"
				case "code":
					fence := codeFence(node.Text, "`")
					text = fence + " " + node.Text + " " + fence
				case "underline":
					text = "<u>" + text + "</u>"
				case "annotation":
					text = annotationSpan(text, mark.Attrs)
				case "highlight":
					text = "==" + text + "=="
				case "link":
					href := markHref(mark, in.Links)
					if href != "" {
						text = "[" + text + "](" + markdownDestination(href) + ")"
					}
				default:
					return "", platform.NewError(platform.CodeValidation, false, "UNSUPPORTED_MARK")
				}
			}
			return text, nil
		}
		if node.Type == "codeBlock" {
			text := nodeText(node)
			fence := codeFence(text, "`")
			if len(fence) < 3 {
				fence = "```"
			}
			return fence + attrString(node.Attrs, "language") + "\n" + text + "\n" + fence + "\n\n", nil
		}
		if node.Type == "inlineMath" {
			return "$" + attrString(node.Attrs, "latex") + "$", nil
		}
		if node.Type == "mathBlock" {
			return "$$\n" + attrString(node.Attrs, "latex") + "\n$$\n\n", nil
		}
		if node.Type == "image" || node.Type == "attachment" || node.Type == "drawing" || node.Type == "video" {
			value := node.Attrs["asset"]
			label := attrString(node.Attrs, "displayName")
			description := ""
			// 图片和画板的图注（行内内容）以纯文本跟在图后面，和视频描述一样。
			if items, ok := node.Attrs["caption"].([]any); ok {
				for _, item := range items {
					if inline, ok := item.(map[string]any); ok {
						description += attrString(inline, "text")
					}
				}
			}
			switch node.Type {
			case "image":
				label = attrString(node.Attrs, "alt")
			case "drawing":
				value = node.Attrs["lightSVG"]
				label = uiText(in.Locale, nil, "画板") // 内置译文即可，不为 Markdown 再读界面字典
			case "video":
				value = node.Attrs["poster"]
				label = attrString(node.Attrs, "title")
				description = attrString(node.Attrs, "description")
			}
			asset, ok := assetFrom(value)
			if !ok {
				return markdownLabel(label) + "\n\n", nil
			}
			delivery, ok := assets[asset.AssetID+":"+asset.SHA256]
			if !ok || !safeLink(delivery.URL) {
				return markdownLabel(label) + "\n\n", nil
			}
			if label == "" {
				label = delivery.Alt
			}
			prefix := "!"
			if node.Type == "attachment" {
				prefix = ""
			}
			return prefix + "[" + markdownLabel(label) + "](" + markdownDestination(delivery.URL) + ")\n" + markdownEscape(description) + "\n\n", nil
		}
		if node.Type == "table" {
			var out strings.Builder
			for i, row := range node.Content {
				out.WriteString("|")
				for _, cell := range row.Content {
					text := try.Value(children(cell))
					out.WriteString(" " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "<br>") + " |")
				}
				out.WriteString("\n")
				if i == 0 {
					out.WriteString("|")
					for range row.Content {
						out.WriteString(" --- |")
					}
					out.WriteString("\n")
				}
			}
			return out.String() + "\n", nil
		}
		text := try.Value(children(node))
		switch node.Type {
		case "paragraph":
			return text + "\n\n", nil
		case "heading":
			return strings.Repeat("#", attrInt(node.Attrs, "level")) + " " + text + "\n\n", nil
		case "hardBreak":
			return "  \n", nil
		case "horizontalRule":
			return "---\n\n", nil
		case "blockquote":
			return "> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ") + "\n\n", nil
		case "callout":
			return "> [!" + strings.ToUpper(attrString(node.Attrs, "kind")) + "]\n> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ") + "\n\n", nil
		case "bulletList", "orderedList", "taskList":
			var out strings.Builder
			for i, child := range node.Content {
				value := try.Value(children(child))
				prefix := "- "
				if node.Type == "orderedList" {
					prefix = fmt.Sprintf("%d. ", i+attrInt(node.Attrs, "start"))
				}
				if node.Type == "taskList" {
					prefix = "- [ ] "
					if checked, _ := child.Attrs["checked"].(bool); checked {
						prefix = "- [x] "
					}
				}
				out.WriteString(prefix + strings.ReplaceAll(strings.TrimSpace(value), "\n", "\n    ") + "\n")
			}
			return out.String() + "\n", nil
		case "listItem", "taskItem", "columns", "column", "tableRow", "tableCell", "tableHeader":
			return text, nil
		default:
			return "", platform.NewError(platform.CodeValidation, false, "UNSUPPORTED_NODE")
		}
	}
	root := TiptapNode{Content: in.Document.Content}
	markdown := try.Value(children(root))
	try.RejectIf(len(markdown) > publishedBodyLimit, platform.CodeValidation, false, "BODY_TOO_LARGE")
	return RenderTiptapMarkdownResult{strings.TrimSpace(markdown) + "\n"}, nil
}

func markdownEscape(value string) string {
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "#", "\\#", "<", "&lt;", ">", "&gt;", "|", "\\|", "~", "\\~", "`", "\\`").Replace(value)
}
func markdownDestination(value string) string {
	return "<" + strings.NewReplacer("<", "%3C", ">", "%3E", "\n", "%0A", "\r", "%0D").Replace(value) + ">"
}
func codeFence(value, character string) string {
	longest, current := 0, 0
	for _, r := range value {
		if string(r) == character {
			current++
			if current > longest {
				longest = current
			}
		} else {
			current = 0
		}
	}
	return strings.Repeat(character, longest+1)
}
func markHref(mark TiptapMark, links map[string]string) string {
	target, _ := mark.Attrs["target"].(map[string]any)
	if target == nil {
		return ""
	}
	kind, _ := target["kind"].(string)
	if kind == "external" {
		href, _ := target["href"].(string)
		if safeLink(href) {
			return href
		}
		return ""
	}
	document, _ := target["documentId"].(string)
	block, _ := target["blockId"].(string)
	return links[document+"#"+block]
}
