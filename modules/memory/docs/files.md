# memory 未来文件目录

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改。仅登记未来实现位置，尚未创建这些源码；函数行为见 [functions.md](functions.md)。

文件 29 个：手写 16、UI 1、生成 4、配置 6、迁移 2。函数 43 个：约束 13，参考 30。入口、契约、配置和部署文件按清单建立；internal/ 与界面 src/ 下的拆分属于参考，实现时可调整并在交付时同步合同。

| 未来路径 | 类别 | 职责 | 函数 |
|---|---|---|---|
| `modules/memory/internal/runtime/bootstrap.go` | 手写 | 启动记忆服务所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.LoadRuntime`（参考）、`memory.OpenStore`（参考）、`memory.validateEntries`（参考） |
| `modules/memory/internal/entry/validate.go` | 手写 | 验证记忆内容与预算所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.ValidateEntry`（参考）、`memory.ContainsPrivateMaterial`（参考） |
| `modules/memory/internal/entry/write.go` | 手写 | 创建人工记忆条目所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.CreateEntry`、`memory.UpdateEntry`、`memory.ArchiveEntry`、`memory.RestoreEntry`、`memory.PersistVersion`（参考） |
| `modules/memory/internal/entry/read.go` | 手写 | 读取人工记忆或历史所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.ReadEntry`、`memory.ListEntries`、`memory.sameFilter`（参考） |
| `modules/memory/internal/entry/history.go` | 手写 | 读取不可变记忆历史所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.ListEntryRevisions` |
| `modules/memory/internal/context/select.go` | 手写 | 按范围确定注入候选所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.SelectContextEntries`（参考） |
| `modules/memory/internal/context/render.go` | 手写 | 生成防混淆记忆上下文所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.RenderText`（参考）、`memory.ApplyContextBudget`（参考） |
| `modules/memory/internal/context/service.go` | 手写 | 跨服务取得版本化记忆上下文所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.ResolveContext` |
| `modules/memory/internal/context/preflight.go` | 手写 | 保存前完整投影注入预算所属未来实现文件；Go包，禁止直接访问其他域私有存储。 | `memory.EmitContextChanged`（参考） |
| `modules/memory/deploy/service.config.json` | 配置 | 未来非敏感配置：serviceId、listenAddress、privateDataDirectory、dependency URLs、timeout；secret仅部署引用；本阶段不创建。；启动职责：ServiceConfig默认值/严格字段及CLI>env>file>defaults覆盖；现有配置文件扩展基础启动字段而不重复维护；secret仅ref | 无 |
| `modules/memory/migrations/001_initial.sql` | 迁移 | schemaVersion1建本域active业务表与唯一约束；nw_outbox/nw_inbox由平台EnsureSchema建立不在此重复；control库迁移见control/0001_control.sql，不属于业务恢复。 | 无 |
| `modules/memory/migrations/migrations.go` | 手写 | 内嵌本域只追加SQL迁移（ADR0005）作为运行时唯一来源，校验编号从1起连续；另内嵌control区控制库迁移 | `memory.All`（参考）、`memory.Control`（参考） |
| `modules/memory/migrations/control/0001_control.sql` | 迁移 | control区控制库初始迁移：control_state（屏障与安全点单例）、restore_receipts与schema_migrations；不随恢复换目录替换 | 无 |
| `modules/memory/cmd/memory/main.go` | 手写 | 本域唯一Go可执行入口；不放产品算法 | `memory.main` |
| `modules/memory/internal/app/wire.go` | 手写 | 本域依赖装配和完整HTTP路由绑定；不共享存储 | `memory.BuildApplication` |
| `modules/memory/internal/transport/server.go` | 手写 | HTTP/worker生命周期、优雅关闭、匿名健康与就绪 | `memory.Health`、`memory.Ready`、`memory.NewApplication`（参考） |
| `modules/memory/go.mod` | 配置 | 独立module nice-wiki/modules/memory；固定Go工具链和本域实际库依赖，不能import另一服务internal或用latest浮动依赖 | 无 |
| `modules/memory/go.sum` | 生成 | go.mod依赖校验锁；由go mod download生成，纳入版本以可重现构建 | 无 |
| `modules/memory/Dockerfile` | 配置 | 本域多阶段独立镜像：按go.mod工具链构建./cmd/memory；如有UI根先pnpm frozen-lockfile构建dist；运行只带server/config/dist，以非root用户挂本域独占data卷，HTTP由反代提供HTTPS | 无 |
| `modules/memory/Makefile` | 配置 | generate校验并生成合同绑定；build执行go build ./cmd/memory与本域UI build；run传配置；verify核编译和合同引用。无共享业务启动器，不创建测试样例 | 无 |
| `modules/memory/deploy/manifest.json` | 配置 | 唯一服务slug/image/command/http端口/本域data卷/外部secret refs/所需dependency endpoints/healthz-readyz探针；不塞真实主机凭证 | 无 |
| `modules/memory/web/src/gen/api.gen.ts` | 生成 | make gen由openapi-typescript从本域openapi.json生成浏览器类型，配合openapi-fetch经portal同源调用；不手改 | 无 |
| `modules/memory/internal/runtime/business.go` | 手写 | 本域实际业务实现与受信装配辅助；仅访问本域私有数据。 | `memory.Configure`（参考）、`memory.ReadSnapshot`（参考）、`memory.Write`（参考）、`memory.RequireManager`（参考）、`memory.DBError`（参考）、`memory.ReadEntryObject`（参考）、`memory.decodeEntry`（参考）、`memory.SaveEntryObject`（参考）、`memory.InsertEntryVersion`（参考）、`memory.Emit`（参考）、`memory.ReadAllEntries`（参考）、`memory.NormalizeLineEndings`（参考）、`memory.RelayBatch`（参考） |
| `modules/memory/internal/transport/business.go` | 手写 | 本域实际业务实现与受信装配辅助；仅访问本域私有数据。 | `memory.operationHandlers`（参考）、`memory.jsonOperation`（参考）、`memory.matchPath`（参考） |
| `modules/memory/migrations/002_business.sql` | 手写 | 业务回执、提交manifest、派生清单及助手固定输入的只追加迁移。 | 无 |
| `modules/memory/web/src/index.tsx` | UI | 长期记忆：记忆条目的新建、编辑、归档与恢复 | `memory.MemoryPage` |
| `modules/memory/internal/gen/openapi.gen.go` | 生成 | memory HTTP规格生成类型与内嵌校验规格。 | 无 |
| `modules/memory/internal/gen/oapi-codegen.yaml` | 配置 | oapi-codegen配置。 | 无 |
| `modules/memory/internal/gen/clients.gen.go` | 生成 | 由 make gen 从模块合同生成，不手改。 | 无 |
