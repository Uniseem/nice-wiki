// Package card 维护文档卡片（每篇已发布文档的概括），并按预算把卡片和文档树压缩成文档索引视图（index.md）。
package card

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
)

type OperationContext = platform.OperationContext

// Card 是一篇文档的站点基准语言导航概括。
type Card struct {
	Language   string   `json:"language"`
	Title      string   `json:"title"`
	Summary    string   `json:"summary"`
	Topics     []string `json:"topics"`
	Questions  []string `json:"questions"`
	sourceHash string
}

// cardTextRunes 是写卡片时给模型的正文上限。
const cardTextRunes = 12000

const cardInstruction = "从下一条消息的文档资料提炼导航卡片。用语言代码 %s 对应的语言写标题、摘要、主题与问题，保留产品名和配置键原样。" +
	`按此结构返回单个 JSON 对象 {"title":"文档标题","summary":"用一两句概括文档涵盖的内容","topics":["最多八个关键词"],"questions":["最多三个本文档能回答的问题"]}。`

// RefreshCard 在正文或卡片语言变化时用快速文本模型更新文档卡片。
// 卡片只是路由辅助，调用方忽略它的失败，索引照常上线。
func RefreshCard(ctx context.Context, op OperationContext, buildID string, document gen.PublishedRevisionRef, chunks []gen.Chunk) (caught error) {
	defer try.Return(&caught)
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	var sourceHash, raw string
	err = runtime.DB.QueryRowContext(ctx, `SELECT source_hash,card_json FROM document_cards WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, document.DocumentId).Scan(&sourceHash, &raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "文档卡片不可读")
	}
	var stored Card
	if sourceHash == document.ContentHash && json.Unmarshal([]byte(raw), &stored) == nil && stored.usableIn(runtime.BaseLanguage) {
		return nil
	}
	title, err := documentTitle(ctx, op, runtime, document.DocumentId)
	try.Check(err)
	text := documentText(chunks)
	ctx, err = modelruntime.WithModelOwner(ctx, buildID)
	try.Check(err)
	generated, err := writeCard(ctx, op, runtime, document, title, text)
	try.Check(err)
	return saveCard(ctx, op, runtime, buildID, document, generated, "generated")
}

func (card Card) usableIn(language string) bool {
	return card.Language == language && card.Language != "" && card.Title != ""
}

// documentText 把分块原文按文内顺序拼回正文，截到模型预算以内。
func documentText(chunks []gen.Chunk) string {
	var text strings.Builder
	for _, chunk := range chunks {
		if utf8.RuneCountInString(text.String()) >= cardTextRunes {
			break
		}
		text.WriteString(chunk.Text)
		text.WriteString("\n")
	}
	return clip(text.String(), cardTextRunes)
}

func clip(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit])
}

// writeCard 用文本模型读正文写卡片。
func writeCard(ctx context.Context, op OperationContext, runtime indexer.Runtime, document gen.PublishedRevisionRef, title, text string) (_ Card, caught error) {
	defer try.Return(&caught)
	route := try.Value(indexer.ReadTaskRoute(ctx, op, runtime, "knowledge.summary"))
	payload, _ := json.Marshal(struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	}{title, text})
	key := "card." + platform.HashBytes([]byte(runtime.BaseLanguage+"\x00"+document.ContentHash))
	outcome := try.Value(modelruntime.InvokeModel(ctx, op, modelruntime.InvokeModelInput{SemanticKey: key, Request: platform.CreateInvocationInput{
		TaskID: "knowledge.summary", ProfileID: platform.Identifier(route.Profile.ProfileID), ExpectedRouteVersion: platform.Hash(route.RouteVersion), Capability: platform.CapabilityChat,
		MaximumOutputTokens: 600, IDempotencyKey: key,
		Messages: []platform.GatewayMessage{{Role: "system", Content: fmt.Sprintf(cardInstruction, runtime.BaseLanguage)}, {Role: "user", Content: string(payload)}},
	}}))
	reply := try.Value(modelruntime.CompletedText(outcome, 16384))
	reply = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(reply), "```json"), "```"))
	var card Card
	try.RejectIf(json.Unmarshal([]byte(reply), &card) != nil || strings.TrimSpace(card.Summary) == "", platform.CodeUnsupportedSchema, false, "文档卡片不是约定的JSON")
	card.Language = runtime.BaseLanguage
	card.Title = clip(strings.TrimSpace(card.Title), 200)
	if card.Title == "" {
		card.Title = title
	}
	card.Summary = clip(strings.TrimSpace(card.Summary), 600)
	card.Topics = trimList(card.Topics, 8, 60)
	card.Questions = trimList(card.Questions, 3, 200)
	return card, nil
}

func trimList(values []string, count, runes int) []string {
	result := make([]string, 0, min(len(values), count))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" && len(result) < count {
			result = append(result, clip(value, runes))
		}
	}
	return result
}

func saveCard(ctx context.Context, op OperationContext, runtime indexer.Runtime, buildID string, document gen.PublishedRevisionRef, card Card, origin string) error {
	raw, err := platform.CanonicalJSON(card)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "文档卡片无法编码")
	}
	_, err = runtime.DB.ExecContext(ctx, `INSERT INTO document_cards(site_id,data_epoch,document_id,source_hash,card_json,card_hash,origin,updated_at)
 SELECT b.site_id,b.data_epoch,b.document_id,?,?,?,?,? FROM builds b
 JOIN generation_watermarks w ON w.site_id=b.site_id AND w.data_epoch=b.data_epoch AND w.document_id=b.document_id AND w.space_id=b.space_id AND w.generation=b.generation
 WHERE b.site_id=? AND b.data_epoch=? AND b.document_id=? AND b.build_id=?
 ON CONFLICT(site_id,data_epoch,document_id) DO UPDATE SET source_hash=excluded.source_hash,card_json=excluded.card_json,card_hash=excluded.card_hash,origin=excluded.origin,updated_at=excluded.updated_at`,
		document.ContentHash, string(raw), platform.HashBytes(raw), origin, platform.Now(), op.Actor.SiteID, op.DataEpoch, document.DocumentId, buildID)
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "文档卡片保存失败")
}

type ReadDocumentIndexInput = gen.ReadDocumentIndexInput
type ReadDocumentIndexResult = gen.ReadDocumentIndexResult

// treeNode 是发布树里的一篇文档（前序）。
type treeNode struct {
	DocumentID    string                   `json:"documentId"`
	ParentID      *string                  `json:"parentId"`
	Title         string                   `json:"title"`
	CanonicalPath string                   `json:"canonicalPath"`
	Reference     gen.PublishedRevisionRef `json:"reference"`
}

func publishedTree(ctx context.Context, op OperationContext, runtime indexer.Runtime) (_ []treeNode, caught error) {
	defer try.Return(&caught)
	try.RejectIf(runtime.Content == nil || runtime.Validators["ContentReadPublicTreeResult"] == nil, platform.CodeDependencyUnavailable, false, "发布树权威未装配")
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	raw, err := runtime.Content.ReadPublicTree(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service))
	try.Check(err)
	err = runtime.Validators["ContentReadPublicTreeResult"](raw)
	try.Check(err)
	var tree struct {
		Nodes []treeNode `json:"nodes"`
	}
	try.RejectIf(json.Unmarshal(raw, &tree) != nil, platform.CodeIntegrityError, false, "发布树不可读")
	return tree.Nodes, nil
}

// TreeNode 是发布树里的一篇文档（前序），供层级摘要使用。
type TreeNode = treeNode

// PublishedTree 读 content 的发布树（前序）。
func PublishedTree(ctx context.Context, op OperationContext, runtime indexer.Runtime) ([]TreeNode, error) {
	return publishedTree(ctx, op, runtime)
}

func documentTitle(ctx context.Context, op OperationContext, runtime indexer.Runtime, documentID string) (string, error) {
	nodes, err := publishedTree(ctx, op, runtime)
	if err != nil {
		return "", err
	}
	for _, node := range nodes {
		if node.DocumentID == documentID {
			return node.Title, nil
		}
	}
	return "", nil
}

// entry 是视图里的一个选项：一篇文档（三级细节之一）或一个折叠后的分区。
type entry struct {
	node     treeNode
	depth    int
	order    int
	weight   int
	card     *Card
	level    int      // 文档：2 详细、1 摘要、0 只有主题；分区为 -1
	children []string // 分区包含的文档
	section  string   // 分区选项的说明
}

func (e *entry) text() string {
	if e.level < 0 {
		return e.section
	}
	if e.card == nil {
		return e.node.Title
	}
	parts := []string{e.card.Title}
	if e.level >= 1 {
		parts = append(parts, "Summary: "+e.card.Summary)
	}
	if e.level != 1 && len(e.card.Topics) > 0 {
		parts = append(parts, "Topics: "+strings.Join(e.card.Topics, ", "))
	}
	if e.level == 2 && len(e.card.Questions) > 0 {
		parts = append(parts, "Answers: "+strings.Join(e.card.Questions, "; "))
	}
	return strings.Join(parts, "\n")
}

func cost(text string) int { return platform.EstimateInputTokens(len(text), 1) }

// ReadDocumentIndex 按预算把卡片和发布树压缩成文档索引视图，不调模型：
// 先全部用详细卡片；超预算时按重要度从低到高降到摘要、再降到只剩主题；还超预算或选项太多，就从最深、文档最多的子树开始折叠成分区选项。
// rootDocumentId 指定时只看这篇文档及其子文档（展开分区）。另给一份 L1 的全量 Markdown（index.md）。
func ReadDocumentIndex(ctx context.Context, op OperationContext, input ReadDocumentIndexInput) (_ ReadDocumentIndexResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || op.CallerService != "qa", platform.CodeForbidden, false, "文档索引只给问答服务读取")
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	nodes, err := publishedTree(ctx, op, runtime)
	try.Check(err)
	cards, err := readCards(ctx, op, runtime)
	try.Check(err)
	for _, node := range nodes {
		if value := cards[node.DocumentID]; value != nil && value.sourceHash != node.Reference.ContentHash {
			delete(cards, node.DocumentID)
		}
	}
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
			if current == string(*input.RootDocumentId) {
				return true
			}
		}
		return false
	}
	weights := map[string]int{}
	if input.Importance != nil {
		for _, item := range *input.Importance {
			weights[string(item.DocumentId)] = item.Weight
		}
	}
	entries := []*entry{}
	guideOnly := input.GuideOnly != nil && *input.GuideOnly
	version := []string{}
	markdown := strings.Builder{}
	for order, node := range nodes {
		card := cards[node.DocumentID]
		title, summary := node.Title, ""
		if card != nil {
			title, summary = card.Title, ": "+card.Summary
		}
		if !guideOnly {
			markdown.WriteString(strings.Repeat("  ", depth[node.DocumentID]) + "- [" + title + "](" + node.CanonicalPath + ")" + summary + "\n")
		}
		identity, _ := platform.CanonicalJSON(struct {
			Node treeNode
			Card *Card
		}{node, card})
		version = append(version, string(identity))
		if !guideOnly && inScope(node.DocumentID) {
			entries = append(entries, &entry{node: node, depth: depth[node.DocumentID], order: order, weight: weights[node.DocumentID], card: card, level: 2})
		}
	}
	budget, options := 12000, 200
	if input.BudgetTokens != nil {
		budget = *input.BudgetTokens
	}
	if input.MaxOptions != nil {
		options = *input.MaxOptions
	}
	total := func() int {
		sum := 0
		for _, e := range entries {
			sum += cost(e.text())
		}
		return sum
	}
	// 降级：重要度低、层级深、排在后面的先降。
	byPriority := append([]*entry{}, entries...)
	sort.SliceStable(byPriority, func(i, j int) bool {
		a, b := byPriority[i], byPriority[j]
		if a.weight != b.weight {
			return a.weight < b.weight
		}
		if a.depth != b.depth {
			return a.depth > b.depth
		}
		return a.order > b.order
	})
	for level := 1; level >= 0 && total() > budget; level-- {
		for _, e := range byPriority {
			if total() <= budget {
				break
			}
			e.level = level
		}
	}
	// 折叠：从最深、包含文档最多的子树开始，换成一个分区选项。
	for total() > budget || len(entries) > options {
		folded := foldDeepest(entries, parent)
		if folded == nil {
			break
		}
		entries = folded
	}
	// 平铺的大站折叠不动时，只留最重要的文档。
	if len(entries) > options {
		kept := append([]*entry{}, entries...)
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].weight > kept[j].weight })
		keep := map[*entry]bool{}
		for _, e := range kept[:options] {
			keep[e] = true
		}
		entries = entries[:0]
		for _, e := range kept {
			if keep[e] {
				entries = append(entries, e)
			}
		}
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].order < entries[j].order })
	}
	result := ReadDocumentIndexResult{VersionHash: platform.HashBytes([]byte(strings.Join(version, "\n"))), Markdown: markdown.String(), Entries: []gen.DocumentIndexEntry{}}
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
	result.AgentsMarkdown, result.NextGuideOffset, err = renderAgentGuide(nodes, cards, root, offset, limit)
	try.Check(err)
	for _, e := range entries {
		kind := gen.DocumentIndexEntryKind("document")
		ids := []string{e.node.DocumentID}
		if e.level < 0 {
			kind = "section"
			ids = append(ids, e.children...)
		}
		result.Entries = append(result.Entries, gen.DocumentIndexEntry{Kind: kind, DocumentId: e.node.DocumentID, DocumentIds: ids, Title: e.node.Title, Path: e.node.CanonicalPath, Text: e.text(), Level: e.level})
	}
	return result, nil
}

// foldDeepest 把一棵子树（根和所有后代）换成一个分区选项；没有可折叠的子树时返回 nil。
func foldDeepest(entries []*entry, parent map[string]string) []*entry {
	descendants := map[string][]*entry{}
	for _, e := range entries {
		for up := parent[e.node.DocumentID]; up != ""; up = parent[up] {
			descendants[up] = append(descendants[up], e)
		}
	}
	var root *entry
	for _, e := range entries {
		if len(descendants[e.node.DocumentID]) == 0 || e.level < 0 {
			continue
		}
		if root == nil || e.depth > root.depth || (e.depth == root.depth && len(descendants[e.node.DocumentID]) > len(descendants[root.node.DocumentID])) {
			root = e
		}
	}
	if root == nil {
		return nil
	}
	folded := map[*entry]bool{}
	titles := []string{}
	topics := []string{}
	for _, child := range descendants[root.node.DocumentID] {
		folded[child] = true
		root.children = append(root.children, child.node.DocumentID)
		root.children = append(root.children, child.children...)
		if child.card != nil {
			titles = append(titles, child.card.Title)
			topics = append(topics, child.card.Topics...)
		} else {
			titles = append(titles, child.node.Title)
		}
	}
	name := root.node.Title
	if root.card != nil {
		name = root.card.Title
	}
	text := "Section: " + name + "\nContains: " + clip(strings.Join(titles, "; "), 400)
	if root.card != nil {
		text += "\nSummary: " + root.card.Summary
	}
	if len(topics) > 0 {
		text += "\nTopics: " + clip(strings.Join(topics, ", "), 300)
	}
	root.section = text
	root.level = -1
	root.card = nil
	result := make([]*entry, 0, len(entries)-len(folded))
	for _, e := range entries {
		if !folded[e] {
			result = append(result, e)
		}
	}
	return result
}

func readCards(ctx context.Context, op OperationContext, runtime indexer.Runtime) (_ map[string]*Card, caught error) {
	defer try.Return(&caught)
	rows, err := runtime.DB.QueryContext(ctx, `SELECT document_id,source_hash,card_json FROM document_cards WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch)
	try.IO(err, platform.CodeInternal, false, "文档卡片不可读")
	defer rows.Close()
	cards := map[string]*Card{}
	for rows.Next() {
		var id, hash, raw string
		try.IO(rows.Scan(&id, &hash, &raw), platform.CodeInternal, false, "文档卡片不可读")
		// 没有基准语言卡片时，导航直接使用发布原文的标题。
		var card Card
		if json.Unmarshal([]byte(raw), &card) == nil && card.usableIn(runtime.BaseLanguage) {
			card.sourceHash = hash
			cards[id] = &card
		}
	}
	return cards, platform.NormalizeIOError(rows.Err(), platform.CodeInternal, false, "文档卡片不可读")
}

// renderAgentGuide 由当前发布树和同内容版本的卡片维护分层AGENTS.md；不调模型、不写文章。
func renderAgentGuide(nodes []treeNode, cards map[string]*Card, root string, offset, limit int) (_ string, _ *int, caught error) {
	defer try.Return(&caught)
	try.RejectIf(offset < 0 || limit < 1 || limit > 128, platform.CodeValidation, false, "阅读指南分页参数不合法")
	byID := map[string]treeNode{}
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
	out.WriteString("这份阅读导航列出当前发布的文档和摘要。沿标题与摘要定位文章，用 read_document 返回的发布正文核对事实和引用。\n\n")
	out.WriteString("## 查阅方式\n\n- read_guide：进入文档分区或续读本层目录；下一页以 nextGuideOffset 为准。\n- read_document：先用 outlineOnly 浏览文章章节；按章节 offset 和 endOffset 阅读对应正文。有 nextOffset 时可续读。\n\n")
	if root != "" {
		node := byID[root]
		fmt.Fprintf(&out, "## 当前分区\n\n- 文档ID：`%s`\n- 标题：%s\n- 路径：%s\n", root, guideQuote(node.Title, 240), guideQuote(node.CanonicalPath, 512))
		if card := cards[root]; card != nil {
			fmt.Fprintf(&out, "- 内容概况：%s\n", guideQuote(card.Summary, 500))
		}
		out.WriteString("\n当前分区自身也有正文，可直接 read_document；子文档另列如下。\n\n")
	}
	direct := []treeNode{}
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
		if card := cards[node.DocumentID]; card != nil {
			fmt.Fprintf(&out, "  - 概况：%s\n", guideQuote(card.Summary, 500))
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
	return strconv.Quote(clip(strings.Join(strings.Fields(text), " "), limit))
}
