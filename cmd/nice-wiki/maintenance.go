package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	portalconfig "nice-wiki/modules/portal/config"
)

type hermesSettings struct {
	AccountName string `json:"accountName"`
	Password    string `json:"password"`
	Model       string `json:"model"`
	BaseURL     string `json:"baseUrl"`
	APIKey      string `json:"apiKey"`
}

func readHermesSettings(path string, allowHTTP bool) (hermesSettings, error) {
	var config hermesSettings
	file, err := os.Open(path)
	if err != nil {
		return config, errors.New("无法打开 Hermes 配置")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return config, errors.New("Hermes 配置使用仅所有者可读写的普通文件")
	}
	if err := maintenance.Decode(io.LimitReader(file, 32768), &config); err != nil {
		return config, errors.New("Hermes 配置格式不合法")
	}
	base, err := url.Parse(config.BaseURL)
	if err != nil || base.User != nil || base.Hostname() == "" || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && (base.Scheme != "http" || !allowHTTP || !loopback(base.Hostname()))) {
		return config, errors.New("Hermes 模型地址应为 HTTPS 或已启用的本机 HTTP")
	}
	if config.AccountName == "" || config.Password == "" || config.Model == "" {
		return config, errors.New("Hermes 配置需要站点维护账号、口令和模型")
	}
	return config, nil
}

func loopback(host string) bool { return host == "localhost" || net.ParseIP(host).IsLoopback() }

func openMaintenance(root string) (*sql.DB, *maintenance.Store, error) {
	path := filepath.Join(root, "data", "maintenance")
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, nil, err
	}
	dbFile := filepath.Join(path, "mailbox.db")
	if file, err := os.OpenFile(dbFile, os.O_CREATE|os.O_RDONLY, 0600); err != nil {
		return nil, nil, err
	} else if err := file.Close(); err != nil {
		return nil, nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: dbFile}).String() + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	store, err := maintenance.NewStore(db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return db, store, nil
}

type wikiClient struct {
	config            hermesSettings
	url, origin, host string
	proxyPeer         string
	client            *http.Client
	mu                sync.Mutex
	cookies           map[string]*http.Cookie
	csrf              string
	signedAt          time.Time
	siteID, epoch     string
}

func newWikiClient(s settings, config hermesSettings) *wikiClient {
	host, port, _ := net.SplitHostPort(s.listen)
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	} else if host == "::" {
		host = "::1"
	}
	origin, _ := url.Parse(s.publicURL)
	var proxyPeer string
	if len(s.trustedProxyCIDRs) > 0 {
		if ip := net.ParseIP(host); ip != nil {
			proxyPeer = ip.String()
		} else if host == "localhost" {
			proxyPeer = "127.0.0.1"
		}
	}
	return &wikiClient{
		config: config, url: "http://" + net.JoinHostPort(host, port), origin: s.publicURL, host: origin.Host, proxyPeer: proxyPeer,
		client: &http.Client{Timeout: 28 * time.Second, Transport: &http.Transport{},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cookies: map[string]*http.Cookie{},
	}
}

func (c *wikiClient) do(ctx context.Context, method, path string, body json.RawMessage, key string) (int, json.RawMessage, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Host = c.host
	request.Header.Set("Origin", c.origin)
	if c.proxyPeer != "" {
		request.Header.Set("X-Forwarded-For", c.proxyPeer)
	}
	request.Header.Set("Accept", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	if len(body) > 0 {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		request.Header.Set("X-CSRF-Token", c.csrf)
	}
	for _, cookie := range c.cookies {
		request.AddCookie(cookie)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	for _, cookie := range response.Cookies() {
		c.cookies[cookie.Name] = cookie
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return 0, nil, err
	}
	return response.StatusCode, raw, nil
}

func (c *wikiClient) updateConfig(config hermesSettings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.config.AccountName != config.AccountName || c.config.Password != config.Password {
		c.cookies = map[string]*http.Cookie{}
		c.csrf = ""
		c.signedAt = time.Time{}
		c.siteID, c.epoch = "", ""
	}
	c.config = config
}

func (c *wikiClient) authenticate(ctx context.Context) error {
	if c.csrf != "" && time.Since(c.signedAt) < 10*time.Minute {
		return nil
	}
	var sessionReply struct {
		Session struct {
			CSRFToken string `json:"csrfToken"`
		} `json:"session"`
	}
	if c.cookies["nw_refresh"] != nil {
		status, reply, err := c.do(ctx, http.MethodPost, "/v1/sessions:refresh", json.RawMessage("{}"), platform.NewIdentifier())
		if err == nil && status == http.StatusOK && json.Unmarshal(reply, &sessionReply) == nil && sessionReply.Session.CSRFToken != "" {
			c.csrf = sessionReply.Session.CSRFToken
			c.signedAt = time.Now()
			return nil
		}
	}
	c.cookies = map[string]*http.Cookie{}
	c.csrf = ""
	raw, _ := json.Marshal(map[string]string{"accountName": c.config.AccountName, "password": c.config.Password, "deviceLabel": "Hermes"})
	status, reply, err := c.do(ctx, http.MethodPost, "/v1/sessions", raw, platform.NewIdentifier())
	if err != nil || status != http.StatusOK || json.Unmarshal(reply, &sessionReply) != nil || sessionReply.Session.CSRFToken == "" {
		return errors.New("Hermes 维护账号登录失败")
	}
	c.csrf = sessionReply.Session.CSRFToken
	c.signedAt = time.Now()
	return nil
}

func (c *wikiClient) call(ctx context.Context, method, path string, body json.RawMessage, key string, pinnedKey bool) (int, json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.authenticate(ctx); err != nil {
		return 0, nil, err
	}
	status, raw, err := c.do(ctx, method, path, body, key)
	if err == nil && status == http.StatusUnauthorized {
		c.cookies = map[string]*http.Cookie{}
		c.csrf = ""
		c.signedAt = time.Time{}
		if authErr := c.authenticate(ctx); authErr == nil {
			retryKey := key
			if !pinnedKey && retryKey != "" {
				retryKey = platform.NewIdentifier()
			}
			status, raw, err = c.do(ctx, method, path, body, retryKey)
		}
	}
	return status, raw, err
}

func (c *wikiClient) scope(ctx context.Context) (maintenance.Scope, error) {
	c.mu.Lock()
	status, raw, err := c.do(ctx, http.MethodGet, "/readyz", nil, "")
	cachedSite, cachedEpoch, signed := c.siteID, c.epoch, !c.signedAt.IsZero()
	c.mu.Unlock()
	var ready struct {
		Epoch                 string `json:"activeDataEpoch"`
		Initialized           bool   `json:"initialized"`
		PublicRequestsAllowed bool   `json:"publicRequestsAllowed"`
	}
	if err != nil || status != 200 || json.Unmarshal(raw, &ready) != nil || !ready.Initialized || !ready.PublicRequestsAllowed {
		return maintenance.Scope{}, errors.New("站点尚未开放维护操作")
	}
	if cachedSite != "" && cachedEpoch == ready.Epoch && signed {
		return maintenance.Scope{SiteID: cachedSite, DataEpoch: ready.Epoch}, nil
	}
	status, raw, err = c.call(ctx, http.MethodGet, "/v1/self", nil, "", false)
	var self struct {
		Account struct {
			SiteID string `json:"siteId"`
		} `json:"account"`
	}
	if err != nil || status != 200 || json.Unmarshal(raw, &self) != nil || self.Account.SiteID == "" {
		if err != nil {
			return maintenance.Scope{}, err
		}
		return maintenance.Scope{}, errors.New("无法核对维护账号的站点")
	}
	c.mu.Lock()
	c.siteID, c.epoch = self.Account.SiteID, ready.Epoch
	c.mu.Unlock()
	return maintenance.Scope{SiteID: self.Account.SiteID, DataEpoch: ready.Epoch}, nil
}

var routeParameter = regexp.MustCompile(`\\\{[^{}]+\\\}`)

type wikiRoute struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Owner       string `json:"owner"`
	OperationID string `json:"operationId"`
	Permission  string `json:"permission"`
}

type hermesBridge struct {
	config        hermesSettings
	home          string
	store         *maintenance.Store
	wiki          *wikiClient
	token         string
	client        *http.Client
	routes        []wikiRoute
	allowed       []*regexp.Regexp
	scopeMu       sync.RWMutex
	scope         maintenance.Scope
	mode          string
	visitorCall   bool
	runID, source string
	modelErr      string
	console       *maintenance.Console
}

func newHermesBridge(settings settings, config hermesSettings, home string, store *maintenance.Store, console *maintenance.Console) *hermesBridge {
	random := make([]byte, 32)
	_, _ = rand.Read(random)
	b := &hermesBridge{config: config, home: home, store: store, console: console, wiki: newWikiClient(settings, config), token: hex.EncodeToString(random),
		client: &http.Client{Timeout: 90 * time.Second, Transport: &http.Transport{},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	var catalog struct {
		Routes []wikiRoute `json:"routes"`
	}
	_ = json.Unmarshal([]byte(portalconfig.Routes), &catalog)
	for _, route := range catalog.Routes {
		if hermesRouteAllowed(route) {
			b.routes = append(b.routes, route)
			pattern := regexp.QuoteMeta(route.Method + " " + route.Path)
			b.allowed = append(b.allowed, regexp.MustCompile("^"+routeParameter.ReplaceAllString(pattern, "[^/]+")+"$"))
		}
	}
	return b
}

// hermesRouteAllowed 同时约束工具目录和实际调用。涉及凭据及其使用地址或不可逆清库的操作显式拦截。
func hermesRouteAllowed(route wikiRoute) bool {
	if !strings.HasPrefix(route.Path, "/v1/") || route.Permission == "" ||
		slices.Contains([]string{"anonymous", "public", "service"}, route.Permission) {
		return false
	}
	switch route.Owner {
	case "model-gateway":
		return slices.Contains([]string{"readAdminCatalog", "readProviderCatalog", "getLedger", "getPriceBook", "queryUsage",
			"putModel", "putProfile", "putTaskAssignment", "discoverProviderModels", "refreshModelCatalog",
			"readFeeBudgetPolicy", "putFeeBudgetPolicy"}, route.OperationID)
	case "identity":
		return slices.Contains([]string{"readSelf", "readPreferences", "updatePreferences", "listAccounts"}, route.OperationID)
	case "portal", "":
		return false
	default:
		return !slices.Contains([]string{"issuePreviewToken", "purgeDocuments", "initializeSite", "abortInitialization"}, route.OperationID)
	}
}

func (b *hermesBridge) setConfig(config hermesSettings) {
	b.scopeMu.Lock()
	b.config = config
	b.scopeMu.Unlock()
	b.wiki.updateConfig(config)
}

func (b *hermesBridge) currentConfig() hermesSettings {
	b.scopeMu.RLock()
	defer b.scopeMu.RUnlock()
	return b.config
}

func (b *hermesBridge) setRun(scope maintenance.Scope, mode, runID, source string) {
	b.scopeMu.Lock()
	b.scope = scope
	b.mode = mode
	b.visitorCall = mode == "visitor"
	b.runID, b.source = runID, source
	if runID != "" {
		b.modelErr = ""
	}
	b.scopeMu.Unlock()
}

func (b *hermesBridge) setModelError(message string) {
	b.scopeMu.Lock()
	b.modelErr = message
	b.scopeMu.Unlock()
}

func (b *hermesBridge) lastModelError() string {
	b.scopeMu.RLock()
	defer b.scopeMu.RUnlock()
	return b.modelErr
}

func (b *hermesBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.token)) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		config := b.currentConfig()
		writeBridge(w, http.StatusOK, map[string]any{"object": "list", "data": []any{map[string]any{"id": config.Model, "object": "model", "context_length": 65536}}})
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if r.URL.Path == "/v1/chat/completions" {
		b.model(w, r)
		return
	}
	b.scopeMu.RLock()
	scope, mode, runID, source := b.scope, b.mode, b.runID, b.source
	b.scopeMu.RUnlock()
	if scope.SiteID == "" || mode != "business" {
		writeBridge(w, http.StatusForbidden, map[string]string{"error": "当前维护轮次只读"})
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/tools/")
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeBridge(w, http.StatusBadRequest, map[string]string{"error": "维护工具请求超出大小限制"})
		return
	}
	trace := maintenance.ConsoleEntry{RunID: runID, Kind: "tool", Source: source, Tool: name, Target: toolTarget(name, raw), State: "running"}
	if hermesTools[name] {
		b.console.Record(scope, trace)
	}
	status := http.StatusOK
	result, err := b.tool(r.Context(), scope, name, bytes.NewReader(raw))
	if err != nil {
		fault := maintenance.FromError("maintenance", "tool", "", err)
		status = platform.ProblemHTTPStatus[fault.Code]
		if status == 0 {
			status = http.StatusInternalServerError
		}
		result = map[string]string{"error": fault.Summary, "code": fault.Code}
	}
	if hermesTools[name] {
		trace.StatusCode = status
		if reply, ok := result.(wikiToolResult); ok {
			trace.StatusCode = reply.Status
		}
		trace.State = "completed"
		if trace.StatusCode >= 400 {
			trace.State = "failed"
		}
		b.console.Record(scope, trace)
	}
	writeBridge(w, status, result)
}

// toolTarget 提取工具的可读目标，正文、查询参数和工具回执留在调用链内。
func toolTarget(name string, raw []byte) string {
	var args struct {
		Method, Path, Name, Action, Category string
	}
	if json.Unmarshal(raw, &args) != nil {
		return ""
	}
	value := ""
	switch name {
	case "wiki_api":
		uri, err := url.ParseRequestURI(args.Path)
		methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
		if err == nil && !uri.IsAbs() && strings.HasPrefix(uri.Path, "/v1/") && slices.Contains(methods, args.Method) {
			value = args.Method + " " + uri.Path
		}
	case "wiki_prompt":
		if args.Action == "list" {
			value = args.Action
		} else if slices.Contains([]string{"read", "draft", "activate"}, args.Action) && slices.Contains(maintenance.PromptNames(), args.Name) {
			value = args.Action + " " + args.Name
		}
	case "inbox_list", "inbox_read", "inbox_update":
		value = args.Category
	}
	if len(value) > 300 {
		return ""
	}
	for _, c := range value {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789/._-: {}", c) {
			return ""
		}
	}
	return value
}

func writeBridge(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (b *hermesBridge) tool(ctx context.Context, scope maintenance.Scope, name string, reader io.Reader) (any, error) {
	switch name {
	case "inbox_list":
		var in struct {
			After, Category        string
			AfterSequence, Through int64
			Limit                  int
		}
		if err := maintenance.Decode(reader, &in); err != nil {
			return nil, err
		}
		if in.Category == "visitor" {
			reviewPath := ""
			if b.home != "" {
				reviewPath = filepath.Join(b.home, "visitor-review.json")
			}
			return b.store.VisitorStatus(ctx, scope, reviewPath)
		}
		if in.Category != "" {
			return b.store.Headers(ctx, scope, in.Category, in.AfterSequence, in.Through, in.Limit)
		}
		return b.store.Groups(ctx, scope, in.After, in.Limit)
	case "inbox_read":
		var in struct {
			Category                 string
			After, Through, Sequence int64
			Limit                    int
		}
		if err := maintenance.Decode(reader, &in); err != nil {
			return nil, err
		}
		return b.store.Read(ctx, scope, in.Category, in.After, in.Through, in.Sequence, in.Limit)
	case "inbox_update":
		var in struct {
			Category, Resolution string
			Through, DeferUntil  int64
		}
		if err := maintenance.Decode(reader, &in); err != nil {
			return nil, err
		}
		count, err := b.store.Resolve(ctx, scope, in.Category, in.Through, in.Resolution, in.DeferUntil)
		return map[string]int64{"updated": count}, err
	case "wiki_prompt":
		var in struct {
			Action, Name, Body string
			Version, Expected  *int
		}
		if err := maintenance.Decode(reader, &in); err != nil {
			return nil, err
		}
		switch in.Action {
		case "list":
			return maintenance.PromptNames(), nil
		case "read":
			return b.store.Prompt(ctx, in.Name, in.Version)
		case "draft":
			return b.store.DraftPrompt(ctx, in.Name, in.Body)
		case "activate":
			if in.Expected != nil && in.Version != nil {
				return b.store.ActivatePrompt(ctx, in.Name, *in.Expected, *in.Version)
			}
		}
		return nil, platform.NewError(platform.CodeValidation, false, "提示词操作或版本参数不完整")
	case "wiki_api":
		var in struct {
			Method, Path, Search string
			Body                 json.RawMessage
			After                int
		}
		if err := maintenance.Decode(reader, &in); err != nil {
			return nil, err
		}
		if in.Path == "" {
			return b.routePage(in.Search, in.After), nil
		}
		return b.callWiki(ctx, in.Method, in.Path, in.Body)
	}
	return nil, platform.NewError(platform.CodeNotFound, false, "维护工具未登记")
}

type wikiRoutePage struct {
	Routes    []wikiRoute `json:"routes"`
	NextAfter int         `json:"nextAfter,omitempty"`
}

type wikiToolResult struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func (b *hermesBridge) routePage(search string, after int) wikiRoutePage {
	result := wikiRoutePage{Routes: []wikiRoute{}}
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(search)))
	for index := max(0, after); index < len(b.routes); index++ {
		route := b.routes[index]
		haystack := strings.ToLower(route.Method + " " + route.Path + " " + route.Owner + " " + route.OperationID + " " + route.Permission)
		matched := true
		for _, term := range terms {
			if !strings.Contains(haystack, term) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		if len(result.Routes) == 30 {
			result.NextAfter = index
			break
		}
		result.Routes = append(result.Routes, route)
	}
	return result
}

func (b *hermesBridge) callWiki(ctx context.Context, method, path string, body json.RawMessage) (any, error) {
	target, err := url.ParseRequestURI(path)
	if err != nil || target.IsAbs() || target.Host != "" || strings.Contains(target.Path, "//") || target.RawPath != "" ||
		filepath.ToSlash(filepath.Clean(target.Path)) != target.Path || !strings.HasPrefix(target.Path, "/v1/") {
		return nil, platform.NewError(platform.CodeValidation, false, "管理工具只接受本站版本化 API 路径")
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return nil, platform.NewError(platform.CodeValidation, false, "管理工具请求方法不合法")
	}
	var operation string
	for index, route := range b.allowed {
		if route.MatchString(method + " " + target.Path) {
			operation = b.routes[index].OperationID
			break
		}
	}
	if operation == "" {
		return nil, platform.NewError(platform.CodeForbidden, false, "此操作由管理员在后台完成")
	}
	key := platform.NewIdentifier()
	pinnedKey := false
	if len(body) > 0 {
		var operation struct {
			ID string `json:"idempotencyKey"`
		}
		if err := json.Unmarshal(body, &operation); err != nil {
			return nil, platform.NewError(platform.CodeValidation, false, "管理请求正文应为 JSON 对象")
		}
		if operation.ID != "" {
			key = operation.ID
			pinnedKey = true
		}
	}
	status, result, err := b.wiki.call(ctx, method, target.RequestURI(), body, key, pinnedKey)
	if err != nil {
		return nil, err
	}
	if !json.Valid(result) {
		result = json.RawMessage("null")
	}
	if operation == "readAdminCatalog" && status == http.StatusOK {
		var catalog struct {
			Providers []struct {
				ProviderID           string `json:"providerId"`
				DisplayName          string `json:"displayName"`
				Enabled              bool   `json:"enabled"`
				CredentialConfigured bool   `json:"credentialConfigured"`
			} `json:"providers"`
			Models          json.RawMessage `json:"models"`
			Profiles        json.RawMessage `json:"profiles"`
			TaskAssignments json.RawMessage `json:"taskAssignments"`
		}
		if json.Unmarshal(result, &catalog) != nil {
			return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "模型配置状态不可读")
		}
		result, _ = json.Marshal(catalog)
	}
	return wikiToolResult{Status: status, Body: result}, nil
}

var hermesTools = map[string]bool{"inbox_list": true, "inbox_read": true, "inbox_update": true, "wiki_prompt": true, "wiki_api": true}

func describeModelHTTPStatus(code int) string {
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Sprintf("维护模型鉴权被拒绝（HTTP %d），请检查 hermes.json 的 apiKey 与模型权限", code)
	case code == http.StatusNotFound:
		return "维护模型或接口地址不存在（HTTP 404），请检查 hermes.json 的 model 与 baseUrl"
	case code == http.StatusTooManyRequests || code == http.StatusPaymentRequired:
		return fmt.Sprintf("维护模型触发限流或额度不足（HTTP %d），请稍后重试", code)
	case code == http.StatusBadRequest || code == http.StatusUnprocessableEntity:
		return fmt.Sprintf("维护模型拒绝请求参数（HTTP %d），请确认所选模型支持 OpenAI 兼容工具调用", code)
	default:
		return fmt.Sprintf("维护模型供应方返回异常（HTTP %d）", code)
	}
}

func writeModelError(w http.ResponseWriter, status int, message string) {
	writeBridge(w, status, map[string]any{"error": map[string]any{"message": message, "type": "bridge_error"}})
}

func (b *hermesBridge) model(w http.ResponseWriter, r *http.Request) {
	var input map[string]json.RawMessage
	var tools []struct{ Function struct{ Name string } }
	if maintenance.Decode(r.Body, &input) != nil ||
		(len(input["tools"]) > 0 && json.Unmarshal(input["tools"], &tools) != nil) {
		writeModelError(w, http.StatusBadRequest, "维护模型请求格式不合法")
		return
	}
	for _, tool := range tools {
		if !hermesTools[tool.Function.Name] {
			writeModelError(w, http.StatusBadRequest, "维护模型请求含未登记工具")
			return
		}
	}
	b.scopeMu.Lock()
	config := b.config
	mode := b.mode
	visitorCall := b.visitorCall
	if mode == "visitor" && visitorCall && len(tools) == 0 {
		b.visitorCall = false
	}
	b.scopeMu.Unlock()
	if mode == "" || (mode == "visitor" && (!visitorCall || len(tools) > 0)) {
		writeModelError(w, http.StatusForbidden, "当前轮次的模型调用权限受限")
		return
	}
	ctx := r.Context()
	if mode == "visitor" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		input["max_tokens"] = json.RawMessage("512")
		delete(input, "max_completion_tokens")
		delete(input, "tool_choice")
		delete(input, "parallel_tool_calls")
		delete(input, "tools")
	}
	input["model"], _ = json.Marshal(config.Model)
	raw, _ := json.Marshal(input)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(config.BaseURL, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		msg := "维护模型地址不合法"
		b.setModelError(msg)
		writeModelError(w, http.StatusBadRequest, msg)
		return
	}
	request.Header.Set("Content-Type", "application/json")
	if config.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+config.APIKey)
	}
	response, err := b.client.Do(request)
	if err != nil {
		msg := "维护模型请求连接失败或超时，请检查 hermes.json 的 baseUrl 与网络"
		b.setModelError(msg)
		writeModelError(w, http.StatusBadGateway, msg)
		return
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		msg := describeModelHTTPStatus(response.StatusCode)
		b.setModelError(msg)
		writeModelError(w, response.StatusCode, msg)
		return
	}
	b.setModelError("")
	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

func serveHermesBridge(ctx context.Context, b *hermesBridge) (string, func(), error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	server := &http.Server{Handler: b, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	return "http://" + listener.Addr().String(), func() { stop(); _ = server.Close() }, nil
}

func validateMaintenance(s settings) (hermesSettings, error) {
	config, err := readHermesSettings(s.hermesConfig, s.localHTTP)
	if err != nil {
		return config, fmt.Errorf("Hermes 配置错误：%w", err)
	}
	return config, nil
}
