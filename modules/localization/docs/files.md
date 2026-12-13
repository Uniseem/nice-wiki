# localization 未来文件目录

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改。仅登记未来实现位置，尚未创建这些源码；函数行为见 [functions.md](functions.md)。

文件 29 个：手写 16、UI 1、生成 4、配置 6、迁移 2。函数 45 个：约束 29，参考 16。入口、契约、配置和部署文件按清单建立；internal/ 与界面 src/ 下的拆分属于参考，实现时可调整并在交付时同步合同。

| 未来路径 | 类别 | 职责 | 函数 |
|---|---|---|---|
| `modules/localization/internal/translation/create.go` | 手写 | localization模块业务实现 | `localization.AutoTranslate`、`localization.CancelTranslation`、`localization.CreateTranslation`、`localization.ListTranslationProgress` |
| `modules/localization/internal/app/wire.go` | 手写 | localization模块业务实现 | `localization.BuildApplication` |
| `modules/localization/internal/translation/execute.go` | 手写 | localization模块业务实现 | `localization.BuildTranslationPrompt`（参考）、`localization.ExecuteTranslation`、`localization.ValidateTranslationOutput`（参考） |
| `modules/localization/internal/runtime/clients.go` | 手写 | localization模块业务实现 | `localization.CheckPublication`（参考）、`localization.FetchCurrentPublishedSnapshot`（参考）、`localization.FetchPublishedSnapshot`（参考）、`localization.ReadPublicTree`（参考）、`localization.ResolvePlanTaskRoute`（参考） |
| `modules/localization/internal/glossary/glossary.go` | 手写 | localization模块业务实现 | `localization.DeleteGlossaryTerm`、`localization.ListGlossary`、`localization.PutGlossaryTerm`、`localization.RollbackAutomaticGlossaryBatch` |
| `modules/localization/internal/translation/editing.go` | 手写 | localization模块业务实现 | `localization.EditTranslationUnit`、`localization.LatestManifest`（参考）、`localization.ReadTranslation`、`localization.SetUnitProtection` |
| `modules/localization/internal/transport/server.go` | 手写 | localization模块业务实现 | `localization.Health`、`localization.Ready` |
| `modules/localization/internal/language/config.go` | 手写 | localization模块业务实现 | `localization.ListLanguages`、`localization.NormalizeLanguageTag`（参考）、`localization.PutLanguage`、`localization.PutLanguageSuggestionPolicy`、`localization.ReadLanguageSuggestionApproval`、`localization.ReadLanguageSuggestionPolicy`、`localization.SetLanguageEnabled` |
| `modules/localization/internal/translation/split.go` | 手写 | localization模块业务实现 | `localization.ListTranslationTitles`、`localization.ReadTranslationUnits`、`localization.SplitTranslationUnits`（参考） |
| `modules/localization/internal/runtime/bootstrap.go` | 手写 | localization模块业务实现 | `localization.LoadRuntime`（参考） |
| `modules/localization/internal/interface/interface.go` | 手写 | localization模块业务实现 | `localization.PutInterfaceString`、`localization.ReadInterfaceCatalog`、`localization.RequestInterfaceTranslation` |
| `modules/localization/internal/language/guard.go` | 手写 | localization模块业务实现 | `localization.ReadData`（参考）、`localization.RequireAdministrator`（参考）、`localization.WriteData`（参考） |
| `modules/localization/internal/translation/store.go` | 手写 | localization模块业务实现 | `localization.ReadObject`（参考）、`localization.WriteObject`（参考） |
| `modules/localization/internal/suggestion/preference.go` | 手写 | localization模块业务实现 | `localization.SaveLanguagePreference` |
| `modules/localization/internal/suggestion/select.go` | 手写 | localization模块业务实现 | `localization.SuggestLanguage` |
| `modules/localization/cmd/localization/main.go` | 手写 | localization模块业务实现 | `localization.main` |
| `modules/localization/deploy/service.config.json` | 配置 | 未来非敏感配置：serviceId、listenAddress、privateDataDirectory、dependency URLs、timeout；secret仅部署引用；本阶段不创建。；启动职责：ServiceConfig默认值/严格字段及CLI>env>file>defaults覆盖；现有配置文件扩展基础启动字段而不重复维护；secret仅ref | 无 |
| `modules/localization/migrations/001_initial.sql` | 迁移 | schemaVersion1建本域表与唯一约束；nw_outbox/nw_inbox由平台EnsureSchema建立不在此重复；control区决定日志独立且不属于业务恢复。 | 无 |
| `modules/localization/migrations/002_language_config.sql` | 迁移 | 只追加语言配置原回执、代次水位和本地屏障读侧；不播种语言、费用或翻译任务。初始屏障为released，不实现AcquireBarrier。 | 无 |
| `modules/localization/go.mod` | 配置 | 独立module nice-wiki/modules/localization；固定Go工具链和本域实际库依赖，不能import另一服务internal或用latest浮动依赖 | 无 |
| `modules/localization/go.sum` | 生成 | go.mod依赖校验锁；由go mod download生成，纳入版本以可重现构建 | 无 |
| `modules/localization/Dockerfile` | 配置 | 本域多阶段独立镜像：按go.mod工具链构建./cmd/localization；如有UI根先pnpm frozen-lockfile构建dist；运行只带server/config/dist，以非root用户挂本域独占data卷，HTTP由反代提供HTTPS | 无 |
| `modules/localization/Makefile` | 配置 | generate校验并生成合同绑定；build执行go build ./cmd/localization与本域UI build；run传配置；verify核编译和合同引用。无共享业务启动器，不创建测试样例 | 无 |
| `modules/localization/deploy/manifest.json` | 配置 | 唯一服务slug/image/command/http端口/本域data卷/外部secret refs/所需dependency endpoints/healthz-readyz探针；不塞真实主机凭证 | 无 |
| `modules/localization/web/src/gen/api.gen.ts` | 生成 | make gen由openapi-typescript从本域openapi.json生成浏览器类型，配合openapi-fetch经portal同源调用；不手改 | 无 |
| `modules/localization/web/src/index.tsx` | UI | 多语言：添加/启用语言、自动翻译、界面文字翻译、文档译文进度与取消 | 无 |
| `modules/localization/internal/gen/openapi.gen.go` | 生成 | localization HTTP规格生成类型与内嵌校验规格。 | 无 |
| `modules/localization/internal/gen/oapi-codegen.yaml` | 配置 | oapi-codegen配置。 | 无 |
| `modules/localization/internal/gen/clients.gen.go` | 生成 | 由 make gen 从模块合同生成，不手改。 | 无 |
