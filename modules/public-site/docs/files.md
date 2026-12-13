# public-site 未来文件目录

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改。仅登记未来实现位置，尚未创建这些源码；函数行为见 [functions.md](functions.md)。

文件 20 个：手写 16、生成 3、配置 1。函数 39 个：约束 20，参考 19。入口、契约、配置和部署文件按清单建立；internal/ 与界面 src/ 下的拆分属于参考，实现时可调整并在交付时同步合同。

| 未来路径 | 类别 | 职责 | 函数 |
|---|---|---|---|
| `modules/public-site/cmd/public-site/main.go` | 手写 | public-site模块业务实现 | `public-site.main` |
| `modules/public-site/internal/app/wire.go` | 手写 | public-site模块业务实现 | `public-site.BuildApplication` |
| `modules/public-site/internal/appearance.go` | 手写 | public-site模块业务实现 | `public-site.RenderAnnouncement`（参考）、`public-site.ServeThemeFile` |
| `modules/public-site/internal/ask_shell.go` | 手写 | public-site模块业务实现 | `public-site.HandleAskShell` |
| `modules/public-site/internal/clients.go` | 手写 | public-site模块业务实现 | `public-site.ResolvePublicMedia`（参考）、`public-site.LoadPublishedBundle`（参考） |
| `modules/public-site/internal/html.go` | 手写 | public-site模块业务实现 | `public-site.ComposeHTML`（参考） |
| `modules/public-site/internal/http_llms.go` | 手写 | public-site模块业务实现 | `public-site.BuildLLMsIndex`（参考）、`public-site.HandleLLMsIndex`、`public-site.HandleLLMsRoot`、`public-site.HandleLLMsFull` |
| `modules/public-site/internal/http_page.go` | 手写 | public-site模块业务实现 | `public-site.HandlePage`、`public-site.HandleHome`、`public-site.CheckPublication`（参考）、`public-site.HandleRootRedirect` |
| `modules/public-site/internal/http_sitemap.go` | 手写 | public-site模块业务实现 | `public-site.HandleRobots`、`public-site.HandleLanguageSitemap`、`public-site.HandleSitemapIndex`、`public-site.BuildSitemapEntries`（参考）、`public-site.HandleSitemapShard` |
| `modules/public-site/internal/links.go` | 手写 | public-site模块业务实现 | `public-site.RewriteInternalLinks`（参考）、`public-site.ResolvePublishedLink` |
| `modules/public-site/internal/navigation.go` | 手写 | public-site模块业务实现 | `public-site.BuildBreadcrumbs`（参考）、`public-site.BuildNavigation`（参考）、`public-site.HandleNavigation`、`public-site.BuildTOC`（参考） |
| `modules/public-site/internal/preview.go` | 手写 | public-site模块业务实现 | `public-site.ValidatePreviewToken`（参考）、`public-site.HandlePreview`、`public-site.IssuePreviewToken`、`public-site.RenderPreview`（参考） |
| `modules/public-site/internal/seo.go` | 手写 | public-site模块业务实现 | `public-site.SelectLocale`（参考）、`public-site.BuildCanonical`（参考） |
| `modules/public-site/internal/tiptap.go` | 手写 | public-site模块业务实现 | `public-site.RenderTiptapHTML`（参考）、`public-site.RenderTiptapMarkdown`（参考）、`public-site.ParseTiptapDocument`（参考） |
| `modules/public-site/internal/transport/server.go` | 手写 | public-site模块业务实现 | `public-site.Health`、`public-site.Ready` |
| `modules/public-site/internal/gen/openapi.gen.go` | 生成 | make gen由oapi-codegen从本域contracts/openapi.json（含types.json与公共schema引用）生成DTO与严格服务端接口；不手改 | 无 |
| `modules/public-site/internal/gen/clients.gen.go` | 生成 | make gen由oapi-codegen按本域dependencies中的生产方operation生成调用客户端，自动附platform服务断言；不手改 | 无 |
| `modules/public-site/internal/gen/oapi-codegen.yaml` | 配置 | oapi-codegen配置：输出包gen、strict-server、只生成本域与所需生产方operation | 无 |
| `modules/public-site/web/src/gen/api.gen.ts` | 生成 | make gen由openapi-typescript从本域openapi.json生成浏览器类型，配合openapi-fetch经portal同源调用；不手改 | 无 |
| `modules/public-site/internal/crawler.go` | 手写 | 公开Markdown的匿名爬虫访问统计 | `public-site.CrawlerFamily`（参考） |
