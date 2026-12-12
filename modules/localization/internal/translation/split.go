package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gmfast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	interfacecatalog "nice-wiki/modules/localization/internal/interface"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

type InlineSlot struct {
	Index int      `json:"index"`
	Path  []string `json:"path"`
	Value string   `json:"value"`
	Fixed bool     `json:"fixed"`
}
type UnitTemplate struct {
	UnitId        string        `json:"unitId"`
	ParentBlockId string        `json:"parentBlockId"`
	Slots         []InlineSlot  `json:"slots"`
	Rows          []TemplateRow `json:"rows,omitempty"`
}

// TemplateRow 是整表单元里一行占用的编号段 [Start, End)：整表仍存成一个单元（已有译文照常读取），翻译时按行分开交给模型。
type TemplateRow struct {
	RowId string `json:"rowId"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}
type SplitTranslationUnitsInput struct {
	Document       gen.PublishedRevisionRef `json:"document"`
	Source         string                   `json:"source"`
	TargetLanguage string                   `json:"targetLanguage"`
}
type SplitTranslationUnitsResult struct {
	Units            []gen.TranslationUnit `json:"units"`
	Templates        []UnitTemplate        `json:"templates"`
	SourceTree       json.RawMessage       `json:"sourceTree"`
	ModelText        string                `json:"modelText"`
	FallbackBlockIds []string              `json:"fallbackBlockIds"`
}

var errUnitFragmentTooLarge = errors.New("单元编号文本超过允许大小")
var protectedURLPattern = regexp.MustCompile(`(?i)(https?://|mailto:)[^\s<>]+`)

// SplitTranslationUnits 保留完整树和真实块/行身份；外部值只在本地模板中保存。
func SplitTranslationUnits(ctx context.Context, op OperationContext, input SplitTranslationUnitsInput) (_ SplitTranslationUnitsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!utf8.ValidString(input.Source), platform.CodeIntegrityError, false, "翻译源不是UTF8")
	try.RejectIf(len([]byte(input.Source)) > 16<<20, platform.CodeBudgetExceeded, false, "翻译源超过content的16MiB正文上限")
	var tree map[string]any
	decoder := json.NewDecoder(strings.NewReader(input.Source))
	decoder.UseNumber()
	try.RejectIf(decoder.Decode(&tree) != nil, platform.CodeIntegrityError, false, "发布正文不是完整JSON树")
	version, versionOK := tree["schemaVersion"].(json.Number)
	try.RejectIf(!versionOK || string(version) != strconv.Itoa(input.Document.SchemaVersion), platform.CodeIntegrityError, false, "源正文schemaVersion与发布引用不匹配")
	canonical, err := platform.CanonicalJSON(tree)
	try.RejectIf(err != nil || platform.HashBytes(canonical) != input.Document.ContentHash, platform.CodeIntegrityError, false, "源树摘要与发布引用不一致")
	target, err := language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: input.TargetLanguage})
	try.Check(err)
	result := SplitTranslationUnitsResult{Units: []gen.TranslationUnit{}, Templates: []UnitTemplate{}, SourceTree: canonical, FallbackBlockIds: []string{}}
	ids := map[string]bool{}
	fallback := map[string]bool{}
	addFallback := func(id string) {
		if !fallback[id] {
			fallback[id] = true
			result.FallbackBlockIds = append(result.FallbackBlockIds, id)
		}
	}
	addUnit := func(node map[string]any, path []string, id, parent string) (bool, error) {
		template := UnitTemplate{UnitId: id, ParentBlockId: parent, Slots: []InlineSlot{}}
		var model strings.Builder
		if err := CollectSlots(node, path, &template.Slots, &model); err != nil {
			if errors.Is(err, errUnitFragmentTooLarge) {
				addFallback(parent)
				return false, nil
			}
			return false, err
		}
		text := model.String()
		translatable := false
		for _, slot := range template.Slots {
			if !slot.Fixed && strings.TrimSpace(slot.Value) != "" {
				translatable = true
				break
			}
		}
		if text == "" || !translatable {
			return true, nil
		}
		if utf8.RuneCountInString(text) > 65536 {
			addFallback(parent)
			return false, nil
		}
		if ids[id] {
			return false, platform.NewError(platform.CodeIntegrityError, false, "翻译源块或表格行ID重复")
		}
		ids[id] = true
		raw, _ := platform.CanonicalJSON(WithoutSourceIDs(node))
		sourceHash := platform.HashBytes(raw)
		unit := gen.TranslationUnit{UnitId: id, Document: input.Document, TargetLanguage: target.Tag, SourceHash: sourceHash, SourceText: &text, TargetText: text, TargetHash: platform.HashBytes([]byte(text)), Origin: "machine", Protected: false, Version: 0, HumanGeneration: 0, Status: "fallback", ParentBlockId: &parent}
		result.Units = append(result.Units, unit)
		result.Templates = append(result.Templates, template)
		return true, nil
	}
	var walk func(map[string]any, []string) error
	walk = func(node map[string]any, path []string) (caught error) {
		defer try.Return(&caught)
		kind, _ := node["type"].(string)
		attrs, _ := node["attrs"].(map[string]any)
		blockID, _ := attrs["blockId"].(string)
		switch kind {
		case "codeBlock", "mathBlock", "horizontalRule", "attachment", "drawing", "video":
			return nil
		case "paragraph", "heading", "image":
			_, err := addUnit(node, path, blockID, blockID)
			return err
		case "table":
			// 只对超大表格按生产方真实稳定rowId分组；其他节点从不编造子ID。
			probe := []InlineSlot{}
			var text strings.Builder
			probeErr := CollectSlots(node, path, &probe, &text)
			rows, _ := node["content"].([]any)
			if probeErr == nil && utf8.RuneCountInString(text.String()) <= 65536 {
				before := len(result.Templates)
				_, err := addUnit(node, path, blockID, blockID)
				if err == nil && len(result.Templates) > before && len(rows) > 1 {
					result.Templates[before].Rows = tableRows(rows, path)
				}
				return err
			}
			for i, value := range rows {
				row := value.(map[string]any)
				rowAttrs, _ := row["attrs"].(map[string]any)
				rowID, _ := rowAttrs["rowId"].(string)
				try.RejectIf(rowID == "", platform.CodeIntegrityError, false, "超大表格缺少稳定行标识")
				if _, err := addUnit(row, AppendPath(path, "content", strconv.Itoa(i)), rowID, blockID); err != nil {
					return err
				}
			}
			return nil
		}
		children, _ := node["content"].([]any)
		for index, value := range children {
			try.Check(walk(value.(map[string]any), AppendPath(path, "content", strconv.Itoa(index))))
		}
		return nil
	}
	err = walk(tree, []string{})
	try.Check(err)
	var contextText strings.Builder
	for _, u := range result.Units {
		contextText.WriteString(u.UnitId)
		contextText.WriteString(":\n")
		contextText.WriteString(*u.SourceText)
		contextText.WriteByte('\n')
	}
	result.ModelText = contextText.String()
	try.RejectIf(len(canonical)+len([]byte(result.ModelText))*3 > 64<<20, platform.CodeBudgetExceeded, false, "翻译源与候选聚合对象超过64MiB预算")
	return result, nil
}
func AppendPath(path []string, parts ...string) []string {
	result := append([]string{}, path...)
	return append(result, parts...)
}

// CollectSlots 对每个文本节点编号；代码、公式、URL与换行只留下值标签。
func CollectSlots(node map[string]any, path []string, slots *[]InlineSlot, text *strings.Builder) (caught error) {
	defer try.Return(&caught)
	kind, _ := node["type"].(string)
	if kind == "codeBlock" || kind == "mathBlock" || kind == "video" || kind == "attachment" || kind == "drawing" {
		return nil
	}
	if kind == "inlineMath" || kind == "hardBreak" {
		return AppendSlot(slots, text, nil, "", true)
	}
	if kind == "text" {
		value, _ := node["text"].(string)
		fixed := false
		marks, _ := node["marks"].([]any)
		for _, mark := range marks {
			if mark.(map[string]any)["type"] == "code" {
				fixed = true
			}
		}
		if fixed {
			return AppendSlot(slots, text, AppendPath(path, "text"), value, true)
		}
		return AppendTextSlots(slots, text, AppendPath(path, "text"), value)
	}
	if kind == "image" {
		attrs, _ := node["attrs"].(map[string]any)
		if alt, ok := attrs["alt"].(string); ok && alt != "" {
			try.Check(AppendTextSlots(slots, text, AppendPath(path, "attrs", "alt"), alt))
		}
		caption, _ := attrs["caption"].([]any)
		for i, n := range caption {
			try.Check(CollectSlots(n.(map[string]any), AppendPath(path, "attrs", "caption", strconv.Itoa(i)), slots, text))
		}
		return nil
	}
	children, _ := node["content"].([]any)
	for i, n := range children {
		try.Check(CollectSlots(n.(map[string]any), AppendPath(path, "content", strconv.Itoa(i)), slots, text))
	}
	return nil
}
func AppendTextSlots(slots *[]InlineSlot, text *strings.Builder, path []string, value string) (caught error) {
	defer try.Return(&caught)
	matches := protectedURLPattern.FindAllStringIndex(value, -1)
	position := 0
	for _, at := range matches {
		if at[0] > position {
			try.Check(AppendSlot(slots, text, path, value[position:at[0]], false))
		}
		try.Check(AppendSlot(slots, text, path, value[at[0]:at[1]], true))
		position = at[1]
	}
	if position < len(value) {
		return AppendSlot(slots, text, path, value[position:], false)
	}
	return nil
}

// tableRows 按行数出整表编号段的分界；整表的编号段已收集成功，逐行再收一遍不会出错。
func tableRows(rows []any, path []string) []TemplateRow {
	result := make([]TemplateRow, 0, len(rows))
	start := 0
	for i, value := range rows {
		row := value.(map[string]any)
		attrs, _ := row["attrs"].(map[string]any)
		id, _ := attrs["rowId"].(string)
		slots := []InlineSlot{}
		var text strings.Builder
		_ = CollectSlots(row, AppendPath(path, "content", strconv.Itoa(i)), &slots, &text)
		result = append(result, TemplateRow{RowId: id, Start: start, End: start + len(slots)})
		start += len(slots)
	}
	return result
}

// SlotText 按编号段重建送给模型的原文，编码与 AppendSlot 一致。
func SlotText(slots []InlineSlot) string {
	var text strings.Builder
	for _, slot := range slots {
		number := strconv.Itoa(slot.Index)
		if slot.Fixed {
			text.WriteString("<v" + number + "/>")
		} else {
			text.WriteString("<i" + number + ">" + html.EscapeString(slot.Value) + "</i" + number + ">")
		}
	}
	return text.String()
}

func AppendSlot(slots *[]InlineSlot, text *strings.Builder, path []string, value string, fixed bool) error {
	index := len(*slots) + 1
	number := strconv.Itoa(index)
	encoded := "<v" + number + "/>"
	if !fixed {
		encoded = "<i" + number + ">" + html.EscapeString(value) + "</i" + number + ">"
	}
	// 最多四字节一个Unicode字符；先限制收集内存，再做精确65536字符判断。
	if text.Len()+len(encoded) > 65536*4 {
		return errUnitFragmentTooLarge
	}
	*slots = append(*slots, InlineSlot{Index: index, Path: append([]string{}, path...), Value: value, Fixed: fixed})
	text.WriteString(encoded)
	return nil
}

// WithoutSourceIDs 让相同内容跨新块身份命中TM，URL/代码/结构仍参与源hash。
func WithoutSourceIDs(value any) any {
	switch v := value.(type) {
	case map[string]any:
		result := map[string]any{}
		for key, item := range v {
			if key == "attrs" {
				if attrs, ok := item.(map[string]any); ok {
					clean := map[string]any{}
					for attr, datum := range attrs {
						if attr == "blockId" || attr == "rowId" || attr == "cellId" || attr == "itemId" || attr == "columnId" {
							continue
						}
						clean[attr] = WithoutSourceIDs(datum)
					}
					result[key] = clean
					continue
				}
			}
			result[key] = WithoutSourceIDs(item)
		}
		return result
	case []any:
		result := make([]any, 0, len(v))
		for _, item := range v {
			result = append(result, WithoutSourceIDs(item))
		}
		return result
	default:
		return value
	}
}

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

type PageRequest struct {
	Limit  int     `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}
type ReadTranslationUnitsInput struct {
	TranslationId string      `json:"translationId"`
	Page          PageRequest `json:"page"`
}
type AdminTranslationUnit struct {
	UnitId      string `json:"unitId"`
	BlockId     string `json:"blockId"`
	Source      string `json:"source"`
	Target      string `json:"target"`
	Origin      string `json:"origin"`
	Protected   bool   `json:"protected"`
	NeedsReview bool   `json:"needsReview"`
}
type ReadTranslationUnitsResult struct {
	Units    []AdminTranslationUnit `json:"units"`
	PageInfo gen.PageInfo           `json:"pageInfo"`
}
type unitsCursor struct {
	Last      string `json:"last"`
	ExpiresAt int64  `json:"expiresAt"`
}

func ReadTranslationUnits(ctx context.Context, op OperationContext, input ReadTranslationUnitsInput) (_ ReadTranslationUnitsResult, caught error) {
	defer try.Return(&caught)
	try.Check(language.RequireAdministrator(op))
	limit := input.Page.Limit
	if limit == 0 {
		limit = 20
	}
	var object TranslationObject
	var glossary int
	err := language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		hasOutput := false
		var documentJSON string
		row := tx.QueryRowContext(ctx, `SELECT file_ref IS NOT NULL,publication_ref,target_language,generation,state
			FROM translation_manifests WHERE translation_id=? AND data_epoch=?`, input.TranslationId, op.DataEpoch)
		err := row.Scan(&hasOutput, &documentJSON, &object.Translation.TargetLanguage, &object.Translation.Generation, &object.Translation.State)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "译文不存在")
		try.Map(err, language.StorageError)
		if hasOutput {
			object, err = ReadObject(ctx, tx, op, input.TranslationId)
			try.Check(err)
		} else if json.Unmarshal([]byte(documentJSON), &object.Translation.Document) != nil {
			return platform.NewError(platform.CodeIntegrityError, false, "译文来源索引损坏")
		}
		return language.StorageError(tx.QueryRowContext(ctx, `SELECT glossary_generation FROM domain_versions WHERE singleton=1`).Scan(&glossary))
	})
	try.Check(err)
	source, err := localizationruntime.FetchCurrentPublishedSnapshot(ctx, op, object.Translation.Document.DocumentId)
	try.Check(err)
	split, err := SplitTranslationUnits(ctx, op, SplitTranslationUnitsInput{Document: source.Reference, Source: string(source.Body), TargetLanguage: object.Translation.TargetLanguage})
	try.Check(err)
	binding := struct {
		Site, Subject, Session, Epoch, Translation, Target string
		SessionRevision, PermissionRevision                int64
		Source                                             gen.PublishedRevisionRef
		Generation, Glossary, Limit                        int
	}{op.Actor.SiteID, op.Actor.SubjectID, op.Actor.SessionID, op.DataEpoch, input.TranslationId, object.Translation.TargetLanguage, op.Actor.SessionRevision, op.Actor.PermissionRevision, source.Reference, object.Translation.Generation, glossary, limit}
	bindingBytes, _ := platform.CanonicalJSON(binding)
	scope := "localization.units.v1:" + platform.HashBytes(bindingBytes)
	key, err := localizationruntime.CursorKey()
	try.Check(err)
	cursor := unitsCursor{ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Unix()}
	start := 0
	if input.Page.Cursor != nil {
		raw, verifyErr := serviceauth.VerifyCursor(key, scope, *input.Page.Cursor)
		try.RejectIf(verifyErr != nil || json.Unmarshal(raw, &cursor) != nil || cursor.ExpiresAt <= time.Now().UTC().Unix(), platform.CodeStaleResult, false, "译文分页游标未知、过期或水位已变化")
		found := false
		for i, u := range split.Units {
			if u.UnitId == cursor.Last {
				start = i + 1
				found = true
				break
			}
		}
		try.RejectIf(!found, platform.CodeStaleResult, false, "译文分页位置已不属于固定源树")
	}
	current := map[string]gen.TranslationUnit{}
	wholeProtected := map[string]bool{}
	rowProtected := map[string]bool{}
	for _, u := range object.Units {
		current[u.UnitId] = u
		if u.Protected || u.Origin == "human" {
			parent := u.UnitId
			if u.ParentBlockId != nil {
				parent = *u.ParentBlockId
			}
			if parent == u.UnitId {
				wholeProtected[parent] = true
			} else {
				rowProtected[parent] = true
			}
		}
	}
	result := ReadTranslationUnitsResult{Units: []AdminTranslationUnit{}}
	stop := start + limit
	if stop > len(split.Units) {
		stop = len(split.Units)
	}
	for _, candidate := range split.Units[start:stop] {
		view := AdminTranslationUnit{UnitId: candidate.UnitId, BlockId: candidate.UnitId, Origin: "machine"}
		if candidate.ParentBlockId != nil {
			view.BlockId = *candidate.ParentBlockId
		}
		if candidate.SourceText != nil {
			view.Source = *candidate.SourceText
		}
		if wholeProtected[view.BlockId] || (candidate.UnitId == view.BlockId && rowProtected[view.BlockId]) {
			view.Protected = true
			view.NeedsReview = true
		}
		if stored, found := current[candidate.UnitId]; found {
			view.Origin = string(stored.Origin)
			view.Protected = stored.Protected
			view.NeedsReview = stored.Status == "review" || stored.SourceHash != candidate.SourceHash
			if stored.Status != "fallback" {
				view.Target = stored.TargetText
			}
			if stored.PreviousTargetText != nil {
				// 人工旧译套不进新原文时，给管理员看旧译作为重新对齐的起点。
				view.Target = *stored.PreviousTargetText
			}
		}
		result.Units = append(result.Units, view)
	}
	result.PageInfo.HasMore = stop < len(split.Units)
	if result.PageInfo.HasMore {
		cursor.Last = split.Units[stop-1].UnitId
		raw, _ := platform.CanonicalJSON(cursor)
		next := try.Value(serviceauth.SignCursor(key, scope, raw))
		result.PageInfo.NextCursor = &next
	}
	_, err = localizationruntime.CheckPublication(ctx, op, source.Reference, &source.VisibilityRevision)
	try.Check(err)
	err = language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var generation, g int
		var state string
		try.Map(tx.QueryRowContext(ctx, `SELECT generation,state FROM translation_manifests WHERE translation_id=?`, input.TranslationId).Scan(&generation, &state), language.StorageError)
		try.Map(tx.QueryRowContext(ctx, `SELECT glossary_generation FROM domain_versions WHERE singleton=1`).Scan(&g), language.StorageError)
		try.RejectIf(generation != object.Translation.Generation || g != glossary || state != string(object.Translation.State), platform.CodeStaleResult, false, "译文分页期间目标或术语状态变化")
		return nil
	})
	try.Check(err)
	return result, nil
}

type ListTranslationTitlesInput struct {
	TargetLanguage string `json:"targetLanguage"`
}
type ListTranslationTitlesResult = gen.ListTranslationTitlesResult

// ListTranslationTitles 列出某语言各文档最新已完成译文的标题和搜索摘要（连同它对应的发布修订），
// 供公开站点在导航、面包屑和首页卡片里显示译文。只返回有标题译文的文档；调用方要核对发布修订，修订不一致就沿用原文。
func ListTranslationTitles(ctx context.Context, op OperationContext, input ListTranslationTitlesInput) (ListTranslationTitlesResult, error) {
	if op.CallerService != "public-site" || op.Actor.Kind != "service" || op.Actor.SubjectID != "public-site" {
		return ListTranslationTitlesResult{}, platform.NewError(platform.CodeForbidden, false, "译文标题只接受公开站点服务读取")
	}
	type titleItem = struct {
		Description         *string        `json:"description,omitempty"`
		DocumentId          gen.Identifier `json:"documentId"`
		PublishedRevisionId gen.Identifier `json:"publishedRevisionId"`
		Title               string         `json:"title"`
	}
	result := ListTranslationTitlesResult{Titles: []titleItem{}}
	err := language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		target := try.Value(interfacecatalog.EnabledLanguage(ctx, tx, input.TargetLanguage))
		rows, err := tx.QueryContext(ctx, `SELECT translation_id,publication_ref FROM translation_manifests WHERE target_language=? AND data_epoch=? AND file_ref IS NOT NULL AND file_ref<>'' AND state IN('ready','review','stale') ORDER BY generation DESC,translation_id DESC LIMIT 2000`, target, op.DataEpoch)
		try.Map(err, language.StorageError)
		type candidate struct{ id, ref string }
		var list []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.ref); err != nil {
				rows.Close()
				return language.StorageError(err)
			}
			list = append(list, c)
		}
		rows.Close()
		seen := map[string]bool{}
		for _, c := range list {
			var ref gen.PublishedRevisionRef
			if json.Unmarshal([]byte(c.ref), &ref) != nil || seen[ref.DocumentId] {
				continue
			}
			seen[ref.DocumentId] = true
			object, err := ReadObject(ctx, tx, op, c.id)
			if err != nil || object.Title == "" {
				continue
			}
			item := titleItem{DocumentId: ref.DocumentId, PublishedRevisionId: ref.PublishedRevisionId, Title: object.Title}
			if object.Description != "" {
				description := object.Description
				item.Description = &description
			}
			result.Titles = append(result.Titles, item)
			if len(result.Titles) >= 1000 {
				break
			}
		}
		return nil
	})
	return result, err
}
