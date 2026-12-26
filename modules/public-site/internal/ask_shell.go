package publicsite

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

type HandleAskShellInput struct {
	Locale, DataEpoch string
}

type HandleAskShellResult struct {
	Status         int
	HTML, Location string
}

type askPage struct {
	shell
	Tree []treeNode
}

// HandleAskShell 独立问答页：页面外壳（导航、页头、页脚）加一块问答区，与文档页右下角的问答面板共用同一个会话。
// 公开问答没开放时回到当前语言的文档入口。
func HandleAskShell(ctx context.Context, op platform.OperationContext, in HandleAskShellInput) (_ HandleAskShellResult, caught error) {
	defer try.Return(&caught)
	if !qaAvailable(ctx, op) {
		return HandleAskShellResult{Status: http.StatusFound, Location: "/" + in.Locale + "/"}, nil
	}
	navigation := try.Value(BuildNavigation(ctx, op, BuildNavigationInput{in.Locale, in.DataEpoch, 10000}))
	tree := try.Value(buildTree(navigation.Tree, ""))
	meta := loadSiteMeta(ctx)
	footerHTML, sourceURL := loadFooter(ctx, op)
	catalog := loadUIStrings(ctx, in.Locale)
	title := meta.pageTitle(uiText(in.Locale, catalog, "AI 问答"))
	indexingDisabled := false
	if indexing, policyErr := readIndexingPolicy(ctx); policyErr == nil && !indexing {
		indexingDisabled = true
	}
	page := askPage{shell: newShell(ComposeHTMLInput{
		Metadata: "<title>" + html.EscapeString(title) + "</title><meta name=\"robots\" content=\"noindex\">" + meta.headTags(title, "", "", ""),
		Locale:   in.Locale, Announcement: loadAnnouncement(ctx, op, in.Locale, catalog), Languages: languageLinks(ctx, "/"+in.Locale+"/ask", in.Locale), Footer: footerHTML, SourceCodeURL: sourceURL,
		SiteName: meta.Name, HeaderLinks: meta.Home.HeaderLinks, LogoURL: meta.Logo.url(), ThemeColor: meta.ThemeColor, Theme: meta.Theme, AIEnabled: true, IndexingDisabled: indexingDisabled, AskURL: "/" + in.Locale + "/ask", UIStrings: catalog,
	}, "ask"), Tree: tree}
	// 引导来自同一份公开导航，不生成额外模型调用。
	topics := []map[string]string{}
	var collect func([]treeNode)
	collect = func(nodes []treeNode) {
		for _, node := range nodes {
			if len(topics) >= 4 {
				return
			}
			if node.URL != "" {
				topics = append(topics, map[string]string{"title": node.Title, "href": node.URL})
			}
			collect(node.Children)
		}
	}
	collect(tree)
	var config map[string]any
	_ = json.Unmarshal([]byte(page.Config), &config)
	suggestions := []PublicSuggestion{}
	if directory, err := directoryFrom(ctx); err == nil {
		suggestions = append(suggestions, directory.QA.Suggestions(ctx, op, in.Locale)...)
	}
	config["doc"] = map[string]any{"tree": tree}
	config["welcome"] = map[string]any{"name": page.SiteName, "description": meta.Description, "topics": topics, "suggestions": suggestions}
	raw, _ := json.Marshal(config)
	page.Config = string(raw)
	page.HasNav = len(tree) > 0
	rendered, err := render("ask", page)
	return HandleAskShellResult{Status: http.StatusOK, HTML: rendered}, err
}

// QAProbe 询问 qa 当前是否对访客开放问答；结果缓存 30 秒，qa 不可达时按"未开放"处理，不影响页面。
type QAProbe struct {
	base   string
	client *http.Client
	mu     sync.Mutex
	at     time.Time
	ok     bool
	// 今天的推荐问题（qa 每天定点更新），按语言缓存一分钟。
	suggested map[string]suggestedCache
}

type suggestedCache struct {
	at    time.Time
	items []PublicSuggestion
}

// PublicSuggestion 是问答服务缓存好回答的推荐问题。
type PublicSuggestion struct {
	SuggestionID string          `json:"suggestionId"`
	Question     string          `json:"question"`
	SourceTitle  string          `json:"sourceTitle"`
	SourceHref   string          `json:"sourceHref"`
	Answer       string          `json:"answer"`
	Citations    json.RawMessage `json:"citations"`
}

func NewQAProbe(base, issuer string, key platform.SigningKey) *QAProbe {
	if base == "" {
		return nil
	}
	return &QAProbe{base: strings.TrimRight(base, "/"), client: &http.Client{Transport: serviceauth.SigningTransport(issuer, "qa", key, nil), Timeout: 3 * time.Second}}
}

// Suggestions 读取今天已缓存回答的推荐问题；qa 不可达时返回空，不影响页面。
func (p *QAProbe) Suggestions(ctx context.Context, op platform.OperationContext, locale string) []PublicSuggestion {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.suggested == nil {
		p.suggested = map[string]suggestedCache{}
	}
	if entry, ok := p.suggested[locale]; ok && time.Since(entry.at) < time.Minute {
		return entry.items
	}
	path := "/v1/suggestions"
	if locale != "" {
		path += "?language=" + url.QueryEscape(locale)
	}
	raw, ok := p.get(ctx, op, path)
	var result struct {
		Items []PublicSuggestion `json:"items"`
	}
	entry := p.suggested[locale]
	entry.at = time.Now()
	if ok && json.Unmarshal(raw, &result) == nil {
		entry.items = result.Items
	}
	p.suggested[locale] = entry
	return entry.items
}

// get 以本服务身份向 qa 发一个只读请求。
func (p *QAProbe) get(ctx context.Context, op platform.OperationContext, path string) ([]byte, bool) {
	deadline := time.Now().UTC().Add(3 * time.Second)
	id := platform.NewIdentifier()
	probeOp := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: "public-site", Deadline: deadline.Format(time.RFC3339Nano), DataEpoch: op.DataEpoch,
		Actor: platform.AuthContext{Kind: "service", SubjectID: "public-site", SiteID: op.Actor.SiteID, ExpiresAt: deadline.Format(time.RFC3339Nano), Grants: []string{}}}
	work, cancel := context.WithDeadline(platform.WithPortalProof(ctx, ""), deadline)
	defer cancel()
	request, err := http.NewRequestWithContext(platform.WithOperationContext(work, probeOp), http.MethodGet, p.base+path, nil)
	if err != nil {
		return nil, false
	}
	request.Header.Set("Accept", "application/json")
	response, err := p.client.Do(request)
	if err != nil {
		return nil, false
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 512<<10))
	return raw, response.StatusCode == http.StatusOK
}

func (p *QAProbe) Available(ctx context.Context, op platform.OperationContext) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.at) < 30*time.Second {
		return p.ok
	}
	p.at, p.ok = time.Now(), false
	deadline := time.Now().UTC().Add(3 * time.Second)
	id := platform.NewIdentifier()
	probeOp := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: "public-site", Deadline: deadline.Format(time.RFC3339Nano), DataEpoch: op.DataEpoch,
		Actor: platform.AuthContext{Kind: "service", SubjectID: "public-site", SiteID: op.Actor.SiteID, ExpiresAt: deadline.Format(time.RFC3339Nano), Grants: []string{}}}
	work, cancel := context.WithDeadline(platform.WithPortalProof(ctx, ""), deadline)
	defer cancel()
	request, err := http.NewRequestWithContext(platform.WithOperationContext(work, probeOp), http.MethodGet, p.base+"/v1/public-capabilities", nil)
	if err != nil {
		return false
	}
	request.Header.Set("Accept", "application/json")
	response, err := p.client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 16<<10))
	var result struct {
		Available bool `json:"available"`
	}
	if response.StatusCode == http.StatusOK && json.Unmarshal(raw, &result) == nil {
		p.ok = result.Available
	}
	return p.ok
}
