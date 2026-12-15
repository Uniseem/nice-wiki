package transport

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/mcpauth"
	"nice-wiki/libs/platform/try"
	portalconfig "nice-wiki/modules/portal/config"
	portal "nice-wiki/modules/portal/internal"
)

type mcpPrincipalContextKey struct{}

var mcpPathParameter = regexp.MustCompile(`\{([a-zA-Z][a-zA-Z0-9]*)\}`)

type mcpToolSchema struct {
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type mcpToolArguments struct {
	Path    map[string]string          `json:"path"`
	Query   map[string]json.RawMessage `json:"query"`
	Headers map[string]string          `json:"headers"`
	Body    json.RawMessage            `json:"body"`
}

func (a *Application) MountMCP(mux *http.ServeMux) (caught error) {
	defer try.Return(&caught)
	schemas := map[string]mcpToolSchema{}
	try.RejectIf(json.Unmarshal([]byte(portalconfig.MCPTools), &schemas) != nil, platform.CodeIntegrityError, false, "MCP 工具合同不可读")
	origin := a.config.PublicBaseURL
	public := try.Value(url.Parse(origin))
	origin = public.Scheme + "://" + public.Host
	servers := make(map[string]*mcp.Server, 3)
	for _, scope := range []string{mcpauth.Read, mcpauth.Write, mcpauth.Deployment} {
		server := mcp.NewServer(&mcp.Implementation{Name: "nice-wiki", Version: moduleVersion}, &mcp.ServerOptions{Instructions: mcpGuide})
		for _, route := range a.registry.Definitions {
			action := route.Owner + ":" + route.UpstreamOperationID
			if !mcpauth.Allows(scope, action) {
				continue
			}
			schema, ok := schemas[action]
			try.RejectIf(!ok, platform.CodeIntegrityError, false, "MCP 缺少工具输入合同")
			server.AddTool(&mcp.Tool{
				Name:  strings.ReplaceAll(route.Owner, "-", "_") + "_" + route.UpstreamOperationID,
				Title: schema.Description, Description: schema.Description + "。站点接口 " + route.Method + " " + route.PathTemplate,
				InputSchema: schema.InputSchema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: route.Method == http.MethodGet},
			}, a.mcpWikiTool(route, origin, public.Host))
		}
		server.AddResource(&mcp.Resource{URI: "wiki://guide", Name: "nice-wiki-guide", Title: "Wiki 使用指南", MIMEType: "text/markdown"},
			func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "wiki://guide", MIMEType: "text/markdown", Text: mcpGuide}}}, nil
			})
		if scope != mcpauth.Read {
			server.AddPrompt(&mcp.Prompt{Name: "edit_wiki_document", Title: "编辑 Wiki 文档"},
				func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
					return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: documentEditGuide}}}}, nil
				})
		}
		if scope == mcpauth.Deployment && len(a.config.MCPDeploymentFiles) > 0 {
			a.addMCPDeploymentTools(server)
		}
		servers[scope] = server
	}
	stream := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		principal, _ := r.Context().Value(mcpPrincipalContextKey{}).(portal.MCPPrincipal)
		return servers[principal.Scope]
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxProxyBody, DisableLocalhostProtection: true})
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		origins := r.Header.Values("Origin")
		requestOrigin := origin
		if len(origins) > 0 {
			requestOrigin = origins[0]
		}
		var originErr error
		if len(origins) > 0 || !isDirectLoopbackMCP(r) {
			_, originErr = portal.AssertSameOrigin(portal.AssertSameOriginInput{
				Origin: requestOrigin, Host: portal.PublicRequestHost(r, a.config.TrustedProxyCIDRs), ConfiguredOrigins: []string{origin},
			})
		}
		if r.URL.RawQuery != "" || len(origins) > 1 || originErr != nil {
			http.Error(w, "MCP 请求来源不受信任", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "MCP 使用 Streamable HTTP POST", http.StatusMethodNotAllowed)
			return
		}
		if !a.Host.Ready() {
			http.Error(w, "站点入口正在关闭", http.StatusServiceUnavailable)
			return
		}
		token, ok := mcpBearer(r.Header.Get("Authorization"))
		if !ok {
			mcpUnauthorized(w)
			return
		}
		resolver, ok := a.authResolver.(interface {
			ResolveMCP(context.Context, string) (portal.MCPPrincipal, error)
		})
		if !ok {
			http.Error(w, "MCP 身份服务暂不可用", http.StatusServiceUnavailable)
			return
		}
		site := a.currentSite(r.Context())
		id := platform.NewIdentifier()
		deadline := time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano)
		op := platform.OperationContext{
			RequestID: id, OperationID: id, RootOperationID: id, CallerService: moduleName,
			DataEpoch: a.openedEpoch, Deadline: deadline,
			Actor: platform.AuthContext{Kind: "service", SubjectID: moduleName, SiteID: site, ExpiresAt: deadline, Grants: []string{}},
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		principal, err := resolver.ResolveMCP(platform.WithOperationContext(ctx, op), token)
		if err != nil {
			var failure *platform.Error
			if errors.As(err, &failure) && (failure.Code == platform.CodeUnauthenticated || failure.Code == platform.CodeForbidden) {
				mcpUnauthorized(w)
			} else {
				http.Error(w, "MCP 身份服务暂不可用", http.StatusServiceUnavailable)
			}
			return
		}
		if site == "" || principal.Auth.SiteID != site || servers[principal.Scope] == nil {
			mcpUnauthorized(w)
			return
		}
		request := r.Clone(context.WithValue(ctx, mcpPrincipalContextKey{}, principal))
		request.Header.Del("Authorization")
		stream.ServeHTTP(mcpResponseWriter{w}, request)
	}))
	return nil
}

// mcpResponseWriter 在 SDK 写出结果时保留站点的缓存策略。
type mcpResponseWriter struct{ http.ResponseWriter }

func (w mcpResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w mcpResponseWriter) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.ResponseWriter.WriteHeader(status)
}

func (w mcpResponseWriter) Write(data []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	return w.ResponseWriter.Write(data)
}

func mcpBearer(value string) (string, bool) {
	scheme, token, ok := strings.Cut(value, " ")
	encoded, prefixed := strings.CutPrefix(token, "nw_mcp_")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !prefixed || len(encoded) != 43 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	return token, err == nil && len(raw) == 32
}

func mcpUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="nice-wiki-mcp"`)
	http.Error(w, "请提供有效的 MCP 令牌", http.StatusUnauthorized)
}

func isDirectLoopbackMCP(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-Host") != "" || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" {
		return false
	}
	peerHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peerHost = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(peerHost, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	reqHost := r.Host
	if h, _, splitErr := net.SplitHostPort(r.Host); splitErr == nil {
		reqHost = h
	}
	reqHost = strings.ToLower(strings.Trim(reqHost, "[]"))
	if reqHost == "localhost" {
		return true
	}
	hostIP := net.ParseIP(reqHost)
	return hostIP != nil && hostIP.IsLoopback()
}

func validMCPPathSegment(value string) bool {
	if value == "" || len(value) > 256 || value == "." || value == ".." || !utf8.ValidString(value) {
		return false
	}
	if strings.ContainsAny(value, "/\\%?#") {
		return false
	}
	return strings.IndexFunc(value, unicode.IsControl) < 0
}

func (a *Application) mcpWikiTool(route portal.RouteDefinition, origin, host string) mcp.ToolHandler {
	return func(ctx context.Context, rpc *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		principal, ok := ctx.Value(mcpPrincipalContextKey{}).(portal.MCPPrincipal)
		if !ok || !mcpauth.Allows(principal.Scope, route.Owner+":"+route.UpstreamOperationID) {
			return mcpToolError("MCP 令牌无该工具权限"), nil
		}
		var args mcpToolArguments
		if len(rpc.Params.Arguments) > 0 {
			dec := json.NewDecoder(bytes.NewReader(rpc.Params.Arguments))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&args); err != nil {
				return mcpToolError("工具参数格式不合法"), nil
			}
		}
		request, err := wikiToolRequest(ctx, route, origin, host, args)
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		rec := httptest.NewRecorder()
		a.proxyHandler(rec, request.WithContext(portal.WithMCPPrincipal(ctx, principal)))
		if rec.Body.Len() > maxProxyBody || (rec.Body.Len() > 0 && !json.Valid(rec.Body.Bytes())) {
			return mcpToolError("工具响应无法以 JSON 返回"), nil
		}
		body := json.RawMessage("null")
		if rec.Body.Len() > 0 {
			body = rec.Body.Bytes()
		}
		value := map[string]any{"status": rec.Code, "body": body}
		return mcpJSONResult(value, rec.Code >= 400), nil
	}
}

func wikiToolRequest(ctx context.Context, route portal.RouteDefinition, origin, host string, args mcpToolArguments) (*http.Request, error) {
	path := route.PathTemplate
	params := mcpPathParameter.FindAllStringSubmatch(path, -1)
	if len(params) != len(args.Path) {
		return nil, errors.New("请提供合同要求的路径参数")
	}
	for _, param := range params {
		value := args.Path[param[1]]
		if !validMCPPathSegment(value) {
			return nil, errors.New("路径参数不合法")
		}
		path = strings.Replace(path, param[0], url.PathEscape(value), 1)
	}
	query := url.Values{}
	for key, raw := range args.Query {
		var values []json.RawMessage
		if len(raw) > 0 && raw[0] == '[' {
			if err := json.Unmarshal(raw, &values); err != nil {
				return nil, errors.New("查询参数数组不合法")
			}
		} else {
			values = []json.RawMessage{raw}
		}
		for _, value := range values {
			decoder := json.NewDecoder(bytes.NewReader(value))
			decoder.UseNumber()
			var scalar any
			if err := decoder.Decode(&scalar); err != nil {
				return nil, errors.New("查询参数不合法")
			}
			switch v := scalar.(type) {
			case string:
				query.Add(key, v)
			case json.Number:
				query.Add(key, v.String())
			case bool:
				query.Add(key, strconv.FormatBool(v))
			default:
				return nil, errors.New("查询参数应为字符串、数字、布尔值或其数组")
			}
		}
	}
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var body io.Reader
	if len(args.Body) > 0 {
		body = bytes.NewReader(args.Body)
	}
	r, err := http.NewRequestWithContext(ctx, route.Method, path, body)
	if err != nil {
		return nil, errors.New("工具请求路径不合法")
	}
	r.Host = host
	r.Header.Set("Origin", origin)
	r.Header.Set("Accept", "application/json")
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	} else {
		r.Body = http.NoBody
	}
	for key, value := range args.Headers {
		switch http.CanonicalHeaderKey(key) {
		case "If-Match", "Idempotency-Key":
			r.Header.Set(key, value)
		default:
			return nil, errors.New("工具请求头不在合同允许范围")
		}
	}
	if r.Header.Get("Idempotency-Key") == "" && body != nil {
		var command struct {
			ID string `json:"idempotencyKey"`
		}
		if json.Unmarshal(args.Body, &command) == nil && command.ID != "" {
			r.Header.Set("Idempotency-Key", command.ID)
		}
	}
	if route.Method != http.MethodGet && r.Header.Get("Idempotency-Key") == "" {
		r.Header.Set("Idempotency-Key", platform.NewIdentifier())
	}
	return r, nil
}

func mcpToolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

func mcpJSONResult(value any, failed bool) *mcp.CallToolResult {
	data, _ := json.Marshal(value)
	return &mcp.CallToolResult{StructuredContent: value, IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}
}

const mcpGuide = `使用 tools/list 查看当前令牌可调用的工具。工具按 Wiki 服务命名，参数直接来自站点接口合同。结果包含 HTTP 状态和业务数据。写入沿用 Wiki 的草稿、发布、编辑锁和版本历史。`
const documentEditGuide = `先列出文档并读取当前草稿，获取编辑锁，沿用现有 blockId 保存草稿并释放锁。需要对访客可见时再执行发布；发布后本站触发现有检查、翻译和索引流程。`

const maxDeploymentFile = 1 << 20

type deploymentFiles struct {
	directory string
	names     []string
	mu        sync.Mutex
}

type deploymentFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	SHA256  string `json:"sha256"`
}

type readDeploymentInput struct {
	Name string `json:"name" jsonschema:"清单中的文件名"`
}

type writeDeploymentInput struct {
	Name           string `json:"name" jsonschema:"清单中的文件名"`
	ExpectedSHA256 string `json:"expectedSha256" jsonschema:"最近读取的文件 SHA-256"`
	Content        string `json:"content" jsonschema:"文件的新完整文本"`
}

func (a *Application) addMCPDeploymentTools(server *mcp.Server) {
	files := &deploymentFiles{directory: a.config.MCPDeploymentRoot, names: a.config.MCPDeploymentFiles}
	mcp.AddTool(server, &mcp.Tool{Name: "deployment_list_files", Description: "列出部署清单里可由 AI 管理的文件。", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string][]string, error) {
			if err := requireDeploymentScope(ctx); err != nil {
				return nil, nil, err
			}
			return nil, map[string][]string{"files": files.names}, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "deployment_read_file", Description: "读取部署清单中的文件文本与当前 SHA-256。", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *mcp.CallToolRequest, input readDeploymentInput) (*mcp.CallToolResult, deploymentFile, error) {
			if err := requireDeploymentScope(ctx); err != nil {
				return nil, deploymentFile{}, err
			}
			result, err := files.read(input.Name)
			return nil, result, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "deployment_write_file", Description: "用读取时的 SHA-256 更新指定部署文件。"},
		func(ctx context.Context, _ *mcp.CallToolRequest, input writeDeploymentInput) (*mcp.CallToolResult, deploymentFile, error) {
			if err := requireDeploymentScope(ctx); err != nil {
				return nil, deploymentFile{}, err
			}
			result, err := files.write(ctx, input)
			return nil, result, err
		})
}

func requireDeploymentScope(ctx context.Context) error {
	principal, _ := ctx.Value(mcpPrincipalContextKey{}).(portal.MCPPrincipal)
	if principal.Scope != mcpauth.Deployment {
		return errors.New("此令牌没有部署文件权限")
	}
	return nil
}

func (f *deploymentFiles) open(name string) (*os.Root, error) {
	if !slices.Contains(f.names, name) {
		return nil, errors.New("部署文件未登记")
	}
	root, err := os.OpenRoot(f.directory)
	if err != nil {
		return nil, errors.New("部署文件目录不可读")
	}
	return root, nil
}

func (f *deploymentFiles) read(name string) (_ deploymentFile, caught error) {
	defer try.Return(&caught)
	root := try.Value(f.open(name))
	defer root.Close()
	entry, _, err := readDeploymentFile(root, name)
	return entry, err
}

func readDeploymentFile(root *os.Root, name string) (deploymentFile, os.FileMode, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return deploymentFile{}, 0, errors.New("部署文件不可读")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return deploymentFile{}, 0, errors.New("部署文件需要是独立的普通文件")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxDeploymentFile+1))
	if err != nil || len(raw) > maxDeploymentFile {
		return deploymentFile{}, 0, errors.New("部署文件读取失败或超过 1 MiB")
	}
	if !utf8.Valid(raw) {
		return deploymentFile{}, 0, errors.New("部署文件需要是 UTF-8 文本")
	}
	return deploymentFile{Name: name, Content: string(raw), SHA256: platform.HashBytes(raw)}, info.Mode().Perm(), nil
}

func (f *deploymentFiles) write(ctx context.Context, input writeDeploymentInput) (_ deploymentFile, caught error) {
	defer try.Return(&caught)
	f.mu.Lock()
	defer f.mu.Unlock()
	root := try.Value(f.open(input.Name))
	defer root.Close()
	current, mode := try.Pair(readDeploymentFile(root, input.Name))
	if current.SHA256 != input.ExpectedSHA256 {
		return deploymentFile{}, errors.New("文件版本已变化，请重新读取")
	}
	raw := []byte(input.Content)
	if len(raw) > maxDeploymentFile || (filepath.Ext(input.Name) == ".json" && !json.Valid(raw)) {
		return deploymentFile{}, errors.New("部署文件超过 1 MiB 或 JSON 格式不合法")
	}
	temporary := ".mcp-" + platform.NewIdentifier()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return deploymentFile{}, errors.New("部署文件暂时无法写入")
	}
	defer root.Remove(temporary)
	defer file.Close()
	if _, err = file.Write(raw); err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return deploymentFile{}, errors.New("部署文件暂时无法写入")
	}
	try.Check(ctx.Err())
	latest, _, err := readDeploymentFile(root, input.Name)
	if err != nil || latest.SHA256 != current.SHA256 {
		return deploymentFile{}, errors.New("文件版本已变化，请重新读取")
	}
	if err := root.Rename(temporary, input.Name); err != nil {
		return deploymentFile{}, errors.New("部署文件暂时无法写入")
	}
	return deploymentFile{Name: input.Name, Content: input.Content, SHA256: platform.HashBytes(raw)}, nil
}
