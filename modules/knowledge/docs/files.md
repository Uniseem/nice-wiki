# knowledge 未来文件目录

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改。仅登记未来实现位置，尚未创建这些源码；函数行为见 [functions.md](functions.md)。

文件 26 个：手写 14、UI 1、生成 4、配置 6、迁移 1。函数 77 个：约束 17，参考 60。入口、契约、配置和部署文件按清单建立；internal/ 与界面 src/ 下的拆分属于参考，实现时可调整并在交付时同步合同。

| 未来路径 | 类别 | 职责 | 函数 |
|---|---|---|---|
| `modules/knowledge/internal/app/wire.go` | 手写 | 装配知识库服务：存储、客户端、路由和后台循环。 | `knowledge.BuildApplication`、`knowledge.serviceOperation`（参考）、`knowledge.assembleBackgroundTasks`（参考） |
| `modules/knowledge/internal/transport/server.go` | 手写 | HTTP映射与健康、就绪。 | `knowledge.Health`、`knowledge.Ready`、`knowledge.NewApplication`（参考）、`knowledge.NewOperationHandlers`（参考） |
| `modules/knowledge/internal/index/store.go` | 手写 | 本域SQLite、写窗口、事件收件箱和运行时装配。 | `knowledge.NewRuntime`（参考）、`knowledge.WithRuntime`（参考）、`knowledge.RuntimeFromContext`（参考）、`knowledge.storageError`（参考）、`knowledge.OpenRepository`（参考）、`knowledge.BeginWrite`（参考）、`knowledge.ConsumeInbox`（参考）、`knowledge.ServiceOperation`（参考） |
| `modules/knowledge/internal/index/route.go` | 手写 | 读取模型网关任务路由。 | `knowledge.ReadTaskRoute`（参考） |
| `modules/knowledge/internal/model/client.go` | 手写 | 经模型网关调用知识库模型，幂等复用已付费结果。 | `knowledge.NewModelRuntime`（参考）、`knowledge.WithModelRuntime`（参考）、`knowledge.InvokeModel`（参考） |
| `modules/knowledge/internal/model/journal.go` | 手写 | 模型步骤日志：同一语义键只付费一次。 | `knowledge.WithModelOwner`（参考）、`knowledge.beginModelWrite`（参考）、`knowledge.BeginModelStep`（参考）、`knowledge.SaveModelProgress`（参考）、`knowledge.CompleteModelStep`（参考）、`knowledge.RecordModelObservation`（参考）、`knowledge.MarkModelDispatch`（参考）、`knowledge.WinningModelSnapshot`（参考）、`knowledge.HasCompleteResult`（参考）、`knowledge.CompletedText`（参考）、`knowledge.ModelObservationState`（参考） |
| `modules/knowledge/internal/events/events.go` | 手写 | 订阅content发布事件、转发outbox。 | `knowledge.ConsumeEvents`、`knowledge.PublishOutbox`、`knowledge.HandlePublication`、`knowledge.HandleWithdrawal`、`knowledge.advanceWatermark`（参考） |
| `modules/knowledge/internal/overview/overview.go` | 手写 | 由各文档PageIndex描述合成全站概括。 | `knowledge.ReadSiteOverview`、`knowledge.RefreshSiteOverview`、`knowledge.RequestRefresh`（参考）、`knowledge.TickOverview`（参考）、`knowledge.refreshOverview`（参考）、`knowledge.overviewOperation`（参考） |
| `modules/knowledge/internal/tree/build.go` | 手写 | 发布后用开源PageIndex给文档建章节树，章节摘要经模型网关knowledge.summary。 | `knowledge.MarkPending`（参考）、`knowledge.Remove`（参考）、`knowledge.RequestRebuild`（参考）、`knowledge.TickTrees`（参考）、`knowledge.syncPublished`（参考）、`knowledge.buildTree`（参考）、`knowledge.saveFailure`（参考）、`knowledge.completePrompt`（参考）、`knowledge.describePrompt`（参考）、`knowledge.outlineOnly`（参考）、`knowledge.firstNonEmpty`（参考）、`knowledge.treeOperation`（参考）、`knowledge.PublishedTree`（参考）、`knowledge.readPublished`（参考）、`knowledge.loadTree`（参考） |
| `modules/knowledge/internal/tree/read.go` | 手写 | 读章节树、章节正文和关键词检索。 | `knowledge.requireQA`（参考）、`knowledge.ReadDocumentTree`、`knowledge.publicNodes`（参考）、`knowledge.sections`（参考）、`knowledge.blocksIn`（参考）、`knowledge.Tokenize`（参考）、`knowledge.SearchDocuments`、`knowledge.scoreTerms`（参考）、`knowledge.excerpt`（参考）、`knowledge.sectionText`（参考） |
| `modules/knowledge/internal/tree/guide.go` | 手写 | 文档目录视图与分层阅读导航。 | `knowledge.Descriptions`（参考）、`knowledge.ReadDocumentIndex`、`knowledge.renderAgentGuide`（参考）、`knowledge.guideQuote`（参考） |
| `modules/knowledge/internal/tree/admin.go` | 手写 | 知识库后台管理接口与旧任务恢复答复。 | `knowledge.AuthorizeAdmin`（参考）、`knowledge.ListDocumentTrees`、`knowledge.runtimeAvailable`（参考）、`knowledge.RebuildDocumentTrees`、`knowledge.ReadJobRecovery` |
| `modules/knowledge/cmd/knowledge/main.go` | 手写 | 独立进程入口。 | `knowledge.main` |
| `modules/knowledge/deploy/service.config.json` | 配置 | 实际非敏感部署默认配置：knowledge监听8106、独占dataRoot、严格ServiceConfig与外部secret refs；CLI>env>file>defaults由平台统一加载，不含凭据或业务运行数据 | 无 |
| `modules/knowledge/go.mod` | 配置 | 独立module nice-wiki/modules/knowledge；固定Go工具链和本域实际库依赖，不能import另一服务internal或用latest浮动依赖 | 无 |
| `modules/knowledge/go.sum` | 生成 | go.mod依赖校验锁；由go mod download生成，纳入版本以可重现构建 | 无 |
| `modules/knowledge/Dockerfile` | 配置 | Node22真实独立UI frozen锁类型检查和构建、Go1.25 readonly多阶段镜像；只带二进制/非敏感配置/UI dist，以10008非root与本域独占卷运行；完整app仍按代码缺口失败关闭 | 无 |
| `modules/knowledge/Makefile` | 配置 | 本域GitLab编译/readonly vet/gofmt与Node22既有UI类型检查/构建入口；generate委托根唯一gen；不新增测试或样例 | 无 |
| `modules/knowledge/deploy/manifest.json` | 配置 | 唯一服务slug/image/command/http端口/本域data卷/外部secret refs/所需dependency endpoints/healthz-readyz探针；不塞真实主机凭证 | 无 |
| `modules/knowledge/internal/gen/openapi.gen.go` | 生成 | make gen 按本域 OpenAPI 生成代码引用的 DTO 和完整的运行时校验规格；不手改 | 无 |
| `modules/knowledge/internal/gen/clients.gen.go` | 生成 | make gen 按本域依赖生成客户端，平台统一附加服务断言；不手改 | 无 |
| `modules/knowledge/internal/gen/oapi-codegen.yaml` | 配置 | oapi-codegen 的本域模型与内嵌规格生成配置 | 无 |
| `modules/knowledge/web/src/gen/api.gen.ts` | 生成 | make gen由openapi-typescript从本域openapi.json生成浏览器类型，配合openapi-fetch经portal同源调用；不手改 | 无 |
| `modules/knowledge/migrations/migrations.go` | 手写 | 内嵌唯一迁移来源，不读取仓库路径 | 无 |
| `modules/knowledge/web/src/index.tsx` | UI | 知识索引：入库配置、为已发布文档建立索引、索引任务进度与取消 | `knowledge.KnowledgePage` |
| `modules/knowledge/migrations/` | 迁移 | 只追加SQLite迁移；019起为PageIndex章节树，旧向量索引表保留不再使用。 | 无 |
