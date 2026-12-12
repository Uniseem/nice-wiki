package publicsite

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/try"
)

type IssuePreviewTokenInput struct {
	DocumentID      string `json:"documentId"`
	DraftRevisionID string `json:"draftRevisionId"`
	Revision        *int   `json:"revision,omitempty"`
}
type IssuePreviewTokenResult struct {
	PreviewID string    `json:"previewId"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}
type ValidatePreviewTokenInput struct {
	PreviewID string
	Token     string
}
type PreviewMetadata struct {
	DocumentID      string `json:"documentId"`
	DraftRevisionID string `json:"draftRevisionId"`
	Title           string `json:"title"`
	SourceLanguage  string `json:"sourceLanguage"`
}
type ValidatePreviewTokenResult struct {
	Body     json.RawMessage `json:"body"`
	Metadata PreviewMetadata `json:"metadata"`
}

// IssuePreviewToken 直接返回content的grant，保留旧revision字段但不用于选取草稿或授权。
func IssuePreviewToken(ctx context.Context, op platform.OperationContext, in IssuePreviewTokenInput) (_ IssuePreviewTokenResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || op.Actor.SessionID == "", platform.CodeUnauthenticated, false, "需要当前后台会话")
	directory, err := directoryFrom(ctx)
	try.Check(err)
	if directory.Identity == nil {
		return IssuePreviewTokenResult{}, dependency("即时授权客户端未装配")
	}
	authorize := apivalidate.NewIdentityAuthorizer(directory.Identity)
	err = authorize(ctx, op, "content.preview", "public-site:issuePreviewToken")
	try.Check(err)
	raw, err := directory.Content.CreatePreviewGrant(ctx, map[string]any{"documentId": in.DocumentID, "draftRevisionId": in.DraftRevisionID})
	try.Check(err)
	var result struct {
		Grant *struct {
			PreviewID       string    `json:"previewId"`
			DocumentID      string    `json:"documentId"`
			DraftRevisionID string    `json:"draftRevisionId"`
			HolderAccountID string    `json:"holderAccountId"`
			Token           string    `json:"token"`
			ExpiresAt       time.Time `json:"expiresAt"`
		} `json:"grant"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Grant == nil || !platform.ValidIdentifier(result.Grant.PreviewID) || len(result.Grant.Token) < 32 || len(result.Grant.Token) > 4096 || result.Grant.ExpiresAt.IsZero() || result.Grant.DocumentID != in.DocumentID || result.Grant.DraftRevisionID != in.DraftRevisionID || result.Grant.HolderAccountID != string(op.Actor.SubjectID) {
		return IssuePreviewTokenResult{}, dependency("预览授权来源无法核验")
	}
	return IssuePreviewTokenResult{result.Grant.PreviewID, result.Grant.Token, result.Grant.ExpiresAt}, nil
}

// ValidatePreviewToken 每次均由content重验本人、会话、epoch、expiry及精确草稿，不消费刷新许可。
func ValidatePreviewToken(ctx context.Context, op platform.OperationContext, in ValidatePreviewTokenInput) (_ ValidatePreviewTokenResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || op.Actor.SessionID == "", platform.CodeUnauthenticated, false, "需要当前后台会话")
	try.RejectIf(!platform.ValidIdentifier(in.PreviewID) || len(in.Token) < 32 || len(in.Token) > 4096, platform.CodeValidation, false, "INVALID_PREVIEW_TOKEN")
	directory := try.Value(directoryFrom(ctx))
	raw := try.Value(directory.Content.ValidatePreviewGrant(ctx, map[string]any{"previewId": in.PreviewID, "token": in.Token, "accountId": op.Actor.SubjectID}))
	var result ValidatePreviewTokenResult
	if json.Unmarshal(raw, &result) != nil || len(result.Body) == 0 || result.Metadata.DocumentID == "" || result.Metadata.DraftRevisionID == "" {
		return ValidatePreviewTokenResult{}, dependency("预览正文权威不完整")
	}
	return result, nil
}

type HandlePreviewInput struct {
	PreviewID string
	Token     string
}
type HandlePreviewResult struct {
	Status  int
	Headers []Header
	HTML    string
}

// HandlePreview 每次刷新重新验证本人草稿权限，绝不把预览写入公开cache。
// 只放行同源脚本（公开页的交互岛与 KaTeX），预览看到的公式、代码复制等与访客一致。
func HandlePreview(ctx context.Context, op platform.OperationContext, in HandlePreviewInput) (_ HandlePreviewResult, caught error) {
	defer try.Return(&caught)
	snapshot := try.Value(ValidatePreviewToken(ctx, op, ValidatePreviewTokenInput{in.PreviewID, in.Token}))
	rendered := try.Value(RenderPreview(ctx, op, RenderPreviewInput{in.PreviewID, in.Token, snapshot}))
	current := try.Value(ValidatePreviewToken(ctx, op, ValidatePreviewTokenInput{in.PreviewID, in.Token}))
	try.RejectIf(current.Metadata != snapshot.Metadata || !bytes.Equal(current.Body, snapshot.Body), platform.CodeStaleResult, false, "预览草稿在渲染期间发生变化")
	return HandlePreviewResult{200, []Header{{"Cache-Control", "no-store, private"}, {"X-Robots-Tag", "noindex, nofollow"}, {"Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' https:; media-src 'self'; frame-src https:; frame-ancestors 'self'; base-uri 'none'"}, {"Referrer-Policy", "no-referrer"}}, rendered.HTML}, nil
}

// previewNotice 预览页顶部的提示条：提醒这是草稿，访客看不到（按页面语言显示）。
func previewNotice(locale string) string {
	return `<aside class="border-b border-warning/30 bg-warning-soft px-4 py-2 text-center text-sm text-foreground">` + html.EscapeString(uiText(locale, nil, "草稿预览：访客看不到这个页面，发布后才会公开。")) + `</aside>`
}

type RenderPreviewInput struct {
	PreviewID    string
	PreviewToken string
	Snapshot     ValidatePreviewTokenResult
}
type RenderPreviewResult struct{ HTML string }

// RenderPreview 只消费本次已由content验证的草稿快照，受保护资源仍以原grant向media请求。
func RenderPreview(ctx context.Context, op platform.OperationContext, in RenderPreviewInput) (_ RenderPreviewResult, caught error) {
	defer try.Return(&caught)
	parsed := try.Value(ParseTiptapDocument(ctx, op, ParseTiptapDocumentInput{in.Snapshot.Body, publishedBodyLimit}))
	assets := []PublicAsset{}
	if len(parsed.MediaRefs) > 0 {
		directory := try.Value(directoryFrom(ctx))
		if directory.Media == nil {
			return RenderPreviewResult{}, dependency("受保护预览资源未装配")
		}
		raw := try.Value(directory.Media.BuildDeliveryManifest(ctx, map[string]any{"assets": parsed.MediaRefs, "publishedReference": nil, "previewId": in.PreviewID, "previewToken": in.PreviewToken}))
		var manifest struct {
			Manifest *struct {
				PreviewID *string `json:"previewId"`
				Items     []struct {
					Asset       AssetVersionRef `json:"asset"`
					URL         string          `json:"url"`
					CachePolicy string          `json:"cachePolicy"`
				} `json:"items"`
			} `json:"manifest"`
		}
		if json.Unmarshal(raw, &manifest) != nil || manifest.Manifest == nil || manifest.Manifest.PreviewID == nil || *manifest.Manifest.PreviewID != in.PreviewID {
			return RenderPreviewResult{}, dependency("受保护资源来源无法核验")
		}
		requested := map[AssetVersionRef]bool{}
		for _, asset := range parsed.MediaRefs {
			requested[asset] = true
		}
		for _, item := range manifest.Manifest.Items {
			try.RejectIf(!requested[item.Asset] || item.CachePolicy != "private_no_store" || !safeLink(item.URL), platform.CodeIntegrityError, false, "PREVIEW_MANIFEST_MISMATCH")
			assets = append(assets, PublicAsset{Asset: item.Asset, URL: item.URL, Srcset: []ImageSource{}})
		}
	}
	targets := collectInternalLinks(parsed.Document)
	links := map[string]string{}
	if len(targets) > 0 {
		// 公开导航是访客可见的数据，用本服务身份读：预览请求带着管理员委托，content 的公开树只接受服务身份。
		resolved := try.Value(RewriteInternalLinks(platform.WithPortalProof(ctx, ""), op, RewriteInternalLinksInput{targets, in.Snapshot.Metadata.SourceLanguage, string(op.DataEpoch)}))
		links = resolved.Rewritten
	}
	rendered := try.Value(RenderTiptapHTML(ctx, op, RenderTiptapHTMLInput{parsed.Document, in.Snapshot.Metadata.SourceLanguage, assets, links}))
	toc := try.Value(BuildTOC(ctx, op, BuildTOCInput{parsed.Headings, 4}))
	// 页头的站名、站标和主题色与公开页一致，预览看到的就是发布后的样子。
	meta := loadSiteMeta(ctx)
	page := try.Value(ComposeHTML(ctx, op, ComposeHTMLInput{
		SafeHTML: rendered.SafeHTML, Title: in.Snapshot.Metadata.Title, TOC: toc.Items, Navigation: []NavigationNode{},
		Metadata: "<title>" + html.EscapeString(meta.pageTitle(in.Snapshot.Metadata.Title)) + "</title><meta name=\"robots\" content=\"noindex,nofollow\">",
		Locale:   in.Snapshot.Metadata.SourceLanguage, DocumentID: in.Snapshot.Metadata.DocumentID, Announcement: previewNotice(in.Snapshot.Metadata.SourceLanguage),
		SiteName: meta.Name, HeaderLinks: meta.Home.HeaderLinks, LogoURL: meta.Logo.url(), ThemeColor: meta.ThemeColor, Theme: meta.Theme,
	}))
	return RenderPreviewResult{page.HTML}, nil
}

func collectInternalLinks(document TiptapDocument) []InternalLinkTarget {
	targets := make([]InternalLinkTarget, 0)
	seen := map[string]bool{}
	var visit func(TiptapNode)
	visit = func(node TiptapNode) {
		for _, mark := range node.Marks {
			if mark.Type != "link" {
				continue
			}
			target, _ := mark.Attrs["target"].(map[string]any)
			if attrString(target, "kind") != "internal" {
				continue
			}
			id := attrString(target, "documentId")
			block := attrString(target, "blockId")
			key := id + "#" + block
			if seen[key] {
				continue
			}
			seen[key] = true
			var blockID *string
			if block != "" {
				value := block
				blockID = &value
			}
			targets = append(targets, InternalLinkTarget{id, blockID})
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	for _, node := range document.Content {
		visit(node)
	}
	return targets
}
