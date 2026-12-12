package publicsite

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/public-site/internal/gen"
)

type NavigationNode struct {
	DocumentID    string                   `json:"documentId"`
	ParentID      *string                  `json:"parentId"`
	Title         string                   `json:"title"`
	CanonicalPath string                   `json:"canonicalPath"`
	SortKey       string                   `json:"sortKey"`
	Publication   gen.PublishedRevisionRef `json:"publication"`
	// 来自同一公开树快照：sitemap 的 lastmod 和 llms 摘要直接用，不逐篇读正文。
	LastPublishedAt time.Time `json:"lastPublishedAt"`
	SEODescription  string    `json:"seoDescription"`
}
type BuildNavigationInput struct {
	Locale    string
	DataEpoch string
	MaxNodes  int64
}
type BuildNavigationResult struct {
	Tree     []NavigationNode `json:"tree"`
	Revision int              `json:"revision"`
}

// BuildNavigation 不使用异步投影授予公开权限，返回前重新核对树水位和每个精确发布引用。
func BuildNavigation(ctx context.Context, op platform.OperationContext, in BuildNavigationInput) (_ BuildNavigationResult, caught error) {
	defer try.Return(&caught)
	directory, err := directoryFrom(ctx)
	try.Check(err)
	site, err := readSiteSnapshot(ctx, directory.SiteConfig)
	try.Check(err)
	languages, err := readLanguageSnapshot(ctx, directory.Localization)
	try.Check(err)
	if _, ok := languages.versions[in.Locale]; !ok {
		return BuildNavigationResult{}, platform.NewError(platform.CodeValidation, false, "LOCALE_UNSUPPORTED")
	}
	raw, err := directory.Content.ReadPublicTree(ctx)
	try.Check(err)
	var tree struct {
		Nodes []struct {
			DocumentID         string                   `json:"documentId"`
			ParentID           *string                  `json:"parentId"`
			Title              string                   `json:"title"`
			CanonicalPath      string                   `json:"canonicalPath"`
			OrderKey           string                   `json:"orderKey"`
			Reference          gen.PublishedRevisionRef `json:"reference"`
			VisibilityRevision int                      `json:"visibilityRevision"`
			LastPublishedAt    time.Time                `json:"lastPublishedAt"`
			SEODescription     *string                  `json:"seoDescription"`
		}
		TreeRevision int `json:"treeRevision"`
	}
	if err = json.Unmarshal(raw, &tree); err != nil || tree.Nodes == nil {
		return BuildNavigationResult{}, dependency("公开树权威不完整")
	}
	try.RejectIf(int64(len(tree.Nodes)) > in.MaxNodes, platform.CodeValidation, false, "NAVIGATION_LIMIT")
	nodes := make([]NavigationNode, 0, len(tree.Nodes))
	refs := make([]gen.PublishedRevisionRef, 0, len(tree.Nodes))
	for _, node := range tree.Nodes {
		try.RejectIf(string(node.Reference.DataEpoch) != in.DataEpoch || in.DataEpoch != string(op.DataEpoch), platform.CodeVersionMismatch, false, "EPOCH_MISMATCH")
		href := try.Value(relativeLink(ctx, op, site.publicBaseURL, in.Locale, node.CanonicalPath, ""))
		summary := ""
		if node.SEODescription != nil {
			summary = *node.SEODescription
		}
		nodes = append(nodes, NavigationNode{node.DocumentID, node.ParentID, node.Title, href, node.OrderKey, node.Reference, node.LastPublishedAt, summary})
		refs = append(refs, node.Reference)
	}
	// 非基准语言：有标题译文且对应的发布修订没变的文档，导航里显示译文标题和搜索摘要译文；
	// 摘要还没译出时不显示原文摘要（首页卡片、llms 摘要宁可留空也不混入另一种语言）。
	if in.Locale != site.baseLanguage {
		translations := loadTranslatedTitles(ctx, in.Locale)
		for j := range nodes {
			translated, ok := translations[nodes[j].DocumentID]
			if ok && string(nodes[j].Publication.PublishedRevisionId) == translated.revision {
				nodes[j].Title, nodes[j].SEODescription = translated.title, translated.description
			} else {
				nodes[j].SEODescription = ""
			}
		}
	}
	ordered, err := navigationOrder(nodes)
	try.Check(err)
	for start := 0; start < len(refs); start += 100 {
		end := start + 100
		if end > len(refs) {
			end = len(refs)
		}
		raw, err = directory.Content.ValidatePublications(ctx, map[string]any{"refs": refs[start:end]})
		try.Check(err)
		var result struct {
			Validations []struct {
				Reference          gen.PublishedRevisionRef `json:"reference"`
				Visible            bool                     `json:"visible"`
				MatchesCurrent     bool                     `json:"matchesCurrent"`
				VisibilityRevision int                      `json:"visibilityRevision"`
			} `json:"validations"`
		}
		if err = json.Unmarshal(raw, &result); err != nil || len(result.Validations) != end-start {
			return BuildNavigationResult{}, dependency("公开引用权威不完整")
		}
		for i, item := range result.Validations {
			if !item.Visible || !item.MatchesCurrent || !samePublication(item.Reference, refs[start+i]) || item.VisibilityRevision != tree.Nodes[start+i].VisibilityRevision {
				return BuildNavigationResult{}, stale()
			}
		}
	}
	err = confirmWatermarks(ctx, directory, site, languages)
	try.Check(err)
	again, err := readTree(ctx, directory.Content)
	try.Check(err)
	if again.revision != tree.TreeRevision {
		return BuildNavigationResult{}, stale()
	}
	return BuildNavigationResult{ordered, tree.TreeRevision}, nil
}

// navigationOrder 只整理已由 content 过滤的公开节点，不拼接可能缺失祖先的路径。
// content 按文档树先序给出节点：父级是草稿时子文档提升到上层，位置仍在原父级处，
// 它的排序键却属于原来那一层，不能再按排序键重排，同级保持给出的先后即可。
func navigationOrder(nodes []NavigationNode) (_ []NavigationNode, caught error) {
	defer try.Return(&caught)
	byID := make(map[string]NavigationNode, len(nodes))
	children := make(map[string][]NavigationNode)
	for _, node := range nodes {
		if _, exists := byID[node.DocumentID]; exists {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "DUPLICATE_DOCUMENT")
		}
		byID[node.DocumentID] = node
	}
	for _, node := range nodes {
		parent := ""
		if node.ParentID != nil {
			parent = *node.ParentID
			if _, ok := byID[parent]; !ok {
				return nil, platform.NewError(platform.CodeIntegrityError, false, "MISSING_PARENT")
			}
		}
		children[parent] = append(children[parent], node)
	}
	result := make([]NavigationNode, 0, len(nodes))
	seen := make(map[string]bool)
	var visit func(string) error
	visit = func(parent string) (caught error) {
		defer try.Return(&caught)
		for _, node := range children[parent] {
			try.RejectIf(seen[node.DocumentID], platform.CodeIntegrityError, false, "TREE_CYCLE")
			seen[node.DocumentID] = true
			result = append(result, node)
			try.Check(visit(node.DocumentID))
		}
		return nil
	}
	try.Check(visit(""))
	try.RejectIf(len(result) != len(nodes), platform.CodeIntegrityError, false, "TREE_CYCLE")
	return result, nil
}

type Breadcrumb struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}
type BuildBreadcrumbsInput struct {
	DocumentID string
	Tree       []NavigationNode
	HomeURL    string
}
type BuildBreadcrumbsResult struct{ Items []Breadcrumb }

// BuildBreadcrumbs 沿公开父链返回首页、祖先与当前文档，绝不按标题重建路径。
func BuildBreadcrumbs(ctx context.Context, op platform.OperationContext, in BuildBreadcrumbsInput) (_ BuildBreadcrumbsResult, caught error) {
	defer try.Return(&caught)
	nodes := make(map[string]NavigationNode, len(in.Tree))
	for _, node := range in.Tree {
		if _, ok := nodes[node.DocumentID]; ok {
			return BuildBreadcrumbsResult{}, platform.NewError(platform.CodeIntegrityError, false, "DUPLICATE_DOCUMENT")
		}
		nodes[node.DocumentID] = node
	}
	chain := make([]Breadcrumb, 0)
	seen := make(map[string]bool)
	id := in.DocumentID
	for id != "" {
		try.RejectIf(seen[id], platform.CodeIntegrityError, false, "TREE_CYCLE")
		seen[id] = true
		node, ok := nodes[id]
		try.RejectIf(!ok, platform.CodeNotFound, false, "NODE_NOT_FOUND")
		chain = append(chain, Breadcrumb{node.Title, node.CanonicalPath})
		id = ""
		if node.ParentID != nil {
			id = *node.ParentID
		}
	}
	items := make([]Breadcrumb, 0, len(chain)+1)
	items = append(items, Breadcrumb{"首页", in.HomeURL})
	for i := len(chain) - 1; i >= 0; i-- {
		items = append(items, chain[i])
	}
	return BuildBreadcrumbsResult{items}, nil
}

// Heading 是 AST 标题节点。目录锚点取 BlockID，标签取 Text。
type Heading struct {
	Level   int
	Text    string
	Anchor  string
	BlockID string
}

// TOCItem 是正文目录项。
type TOCItem struct {
	Level  int
	Label  string
	Anchor string
}

// BuildTOCInput 是生成稳定锚点目录的输入。
type BuildTOCInput struct {
	Headings []Heading
	MaxDepth int64
}

// BuildTOCResult 是生成稳定锚点目录的成功结果。失败时返回零值。
type BuildTOCResult struct {
	Items []TOCItem
}

// BuildTOC 按输入顺序生成 H2–H4 目录。
// maxDepth 不是 4，或标题级别不是 1–4 时，返回 INVALID_TOC_DEPTH。
// 级别 1 不进入目录。任意重复 blockId 在级别均合法时返回 INTEGRITY_ERROR。
func BuildTOC(ctx context.Context, op platform.OperationContext, in BuildTOCInput) (_ BuildTOCResult, caught error) {
	defer try.Return(&caught)
	_ = ctx
	_ = op
	try.RejectIf(in.MaxDepth != 4, platform.CodeValidation, false, "INVALID_TOC_DEPTH")
	seen := make(map[string]struct{}, len(in.Headings))
	invalidLevel := false
	duplicate := false
	for _, heading := range in.Headings {
		if heading.Level < 1 || heading.Level > 4 {
			invalidLevel = true
		}
		if _, ok := seen[heading.BlockID]; ok {
			duplicate = true
			continue
		}
		seen[heading.BlockID] = struct{}{}
	}
	try.RejectIf(invalidLevel, platform.CodeValidation, false, "INVALID_TOC_DEPTH")
	try.RejectIf(duplicate, platform.CodeIntegrityError, false, "INTEGRITY_ERROR")
	items := make([]TOCItem, 0)
	for _, heading := range in.Headings {
		if heading.Level == 1 {
			continue
		}
		items = append(items, TOCItem{
			Level:  heading.Level,
			Label:  heading.Text,
			Anchor: heading.BlockID,
		})
	}
	return BuildTOCResult{Items: items}, nil
}

type HandleNavigationInput struct {
	Locale    string
	DataEpoch string
}
type HandleNavigationResult struct {
	Status int              `json:"status"`
	Tree   []NavigationNode `json:"tree"`
	ETag   string           `json:"etag"`
}

// HandleNavigation 每次都读取权威；HTTP 绑定可在此完成之后处理 If-None-Match。
func HandleNavigation(ctx context.Context, op platform.OperationContext, in HandleNavigationInput) (_ HandleNavigationResult, caught error) {
	defer try.Return(&caught)
	navigation := try.Value(BuildNavigation(ctx, op, BuildNavigationInput{in.Locale, in.DataEpoch, 10000}))
	encoded, err := json.Marshal(navigation)
	try.RejectIf(err != nil, platform.CodeInternal, false, "NAVIGATION_ENCODING_FAILED")
	return HandleNavigationResult{200, navigation.Tree, fmt.Sprintf("\"%s\"", platform.HashBytes(encoded))}, nil
}
