package answer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

// Library 是导出给 pi 读的已发布文档目录：每篇文档一个 .md，按文档树分文件夹，根目录 README.md 是总目录。
// 每个正文块前有一行 <!-- cite:citation.<64位hash> -->，回答里照抄这个标识就是段落级引用。
type Library struct {
	Dir       string
	Citations map[string]gen.Citation
	Titles    []string
	Paths     map[string]string // 文档ID → 目录里的相对路径
}

var (
	libraryMu    sync.Mutex
	libraryCache = map[string]*Library{}
)

// PrepareLibrary 读公开文档树和每篇已发布正文，按“树水位 + 各篇内容 hash”导出到 root 下的一个目录；内容没变就复用上次的目录。
// 导出只读已发布内容，不调模型。旧目录在新目录写好后删掉。
func PrepareLibrary(ctx context.Context, op platform.OperationContext, root string) (_ *Library, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Content == nil, platform.CodeDependencyUnavailable, false, "正文权威未装配")
	raw := try.Value(runtime.Content.ReadPublicTree(qaruntime.ServiceReadContext(ctx, op)))
	var tree struct {
		Nodes []struct {
			DocumentID string                   `json:"documentId"`
			ParentID   *string                  `json:"parentId"`
			Title      string                   `json:"title"`
			Segment    string                   `json:"pathSegment"`
			Reference  gen.PublishedRevisionRef `json:"reference"`
		} `json:"nodes"`
		Revision int `json:"treeRevision"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "ContentReadPublicTreeResult", raw, &tree))
	fingerprint, _ := json.Marshal(tree)
	version := platform.HashBytes(append([]byte(op.DataEpoch+":"), fingerprint...))[:16]
	libraryMu.Lock()
	defer libraryMu.Unlock()
	if cached := libraryCache[root]; cached != nil && filepath.Base(cached.Dir) == version {
		if _, err := os.Stat(cached.Dir); err == nil {
			return cached, nil
		}
	}
	dir := filepath.Join(root, version)
	_ = os.RemoveAll(dir)
	try.RejectIf(os.MkdirAll(dir, 0o755) != nil, platform.CodeInternal, false, "建立问答文档目录失败")
	library := &Library{Dir: dir, Citations: map[string]gen.Citation{}, Paths: map[string]string{}}
	paths := library.Paths
	var index strings.Builder
	index.WriteString("# 文档目录\n\n本目录是站点全部已发布文档，每篇一个 Markdown 文件，文件夹层级就是站点的文档树。\n\n")
	for _, node := range tree.Nodes {
		parent := ""
		depth := 0
		if node.ParentID != nil {
			parent = strings.TrimSuffix(paths[*node.ParentID], ".md")
			depth = strings.Count(parent, "/") + 1
		}
		path := filepath.ToSlash(filepath.Join(parent, safeSegment(node.Segment, node.DocumentID))) + ".md"
		paths[node.DocumentID] = path
		document, err := qaruntime.ReadPublishedDocument(ctx, op, node.Reference)
		if err != nil {
			continue // 刚撤回或换了修订的文档下次再导出
		}
		title := strings.TrimSpace(document.Metadata.Title)
		if title == "" {
			title = node.Title
		}
		library.Titles = append(library.Titles, title)
		index.WriteString(strings.Repeat("  ", depth) + "- [" + title + "](" + path + ")\n")
		target := filepath.Join(dir, filepath.FromSlash(path))
		try.RejectIf(os.MkdirAll(filepath.Dir(target), 0o755) != nil, platform.CodeInternal, false, "建立问答文档目录失败")
		try.RejectIf(os.WriteFile(target, []byte(renderLibraryDocument(document, title, library.Citations)), 0o644) != nil, platform.CodeInternal, false, "写出问答文档失败")
	}
	try.RejectIf(os.WriteFile(filepath.Join(dir, "README.md"), []byte(index.String()), 0o644) != nil, platform.CodeInternal, false, "写出问答文档目录失败")
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if entry.Name() != version {
				_ = os.RemoveAll(filepath.Join(root, entry.Name()))
			}
		}
	}
	libraryCache[root] = library
	return library, nil
}

var unsafeSegment = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// safeSegment 把路径段限制为安全字符；README 和 pi 会当作项目指令读取的文件名（AGENTS、CLAUDE）加后缀避开。
func safeSegment(segment, fallback string) string {
	segment = strings.Trim(unsafeSegment.ReplaceAllString(segment, "-"), "-.")
	if segment == "" {
		segment = strings.Trim(unsafeSegment.ReplaceAllString(fallback, "-"), "-.")
	}
	switch strings.ToLower(segment) {
	case "readme", "agents", "agents.override", "claude":
		segment += "-doc"
	}
	return segment
}

// renderLibraryDocument 把正文树写成 Markdown，每个带 blockId 的块前加引用标记，并登记这条引用。
func renderLibraryDocument(document qaruntime.PublishedDocument, title string, citations map[string]gen.Citation) string {
	var out strings.Builder
	out.WriteString("# " + title + "\n\n")
	var root pageNode
	if json.Unmarshal(document.Body, &root) != nil {
		return out.String()
	}
	var visit func(pageNode)
	visit = func(node pageNode) {
		if id, _ := node.Attrs["blockId"].(string); id != "" {
			hash, ok := document.Blocks[id]
			var text strings.Builder
			writePageText(&text, node, "")
			body := strings.TrimSpace(text.String())
			if !ok || body == "" {
				return
			}
			citationID := "citation." + platform.HashBytes([]byte(document.Reference.PublishedRevisionId+":"+id))
			citations[citationID] = gen.Citation{CitationId: citationID, Document: document.Reference,
				Block: gen.BlockRef{Document: document.Reference, BlockId: id, BlockHash: hash}, ChunkId: "block." + id,
				ExcerptHash: platform.HashBytes([]byte(body)), Title: title, VisibilityRevision: document.VisibilityRevision}
			out.WriteString("<!-- cite:" + citationID + " -->\n" + body + "\n\n")
			return
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	visit(root)
	return out.String()
}
