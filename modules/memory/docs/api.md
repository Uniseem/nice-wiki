# 长期记忆、任务映射与记忆助手 HTTP契约

<!-- openapi:start -->
## 接口清单

本节由 `make docs` 从 [openapi.json](../contracts/openapi.json) 生成，不手改；节外说明为手写。

| 方法与路径 | operationId | 处理函数 | 权限 | 请求 → 成功响应 | 说明 | 错误 |
|---|---|---|---|---|---|---|
| GET `/v1/entries` | `listEntries` | `memory.ListEntries` | `memory.manage` | `—` → 200 `ListEntriesResult` | 管理条目列表 | `HTTP 403`、`HTTP 400`、`HTTP 401`、`HTTP 409`、`HTTP 504`、`HTTP 500`、`HTTP default` |
| POST `/v1/entries` | `createEntry` | `memory.CreateEntry` | `memory.manage` | `CreateEntryInput` → 201 `CreateEntryResult` | 创建人工记忆条目 | `HTTP 409`、`HTTP 400`、`HTTP 401`、`HTTP 403`、`HTTP 504`、`HTTP 500`、`HTTP default` |
| GET `/v1/entries/{entryId}` | `readEntry` | `memory.ReadEntry` | `memory.manage` | `—` → 200 `ReadEntryResult` | 读取人工记忆或历史 | `HTTP 403`、`HTTP 404`、`HTTP 401`、`HTTP 409`、`HTTP 504`、`HTTP 500`、`HTTP default` |
| PUT `/v1/entries/{entryId}` | `updateEntry` | `memory.UpdateEntry` | `memory.manage` | `UpdateEntryInput` → 200 `UpdateEntryResult` | 人工更新记忆 | `HTTP 409`、`HTTP 404`、`HTTP 401`、`HTTP 403`、`HTTP 504`、`HTTP 500`、`HTTP default` |
| POST `/v1/entries/{entryId}/archive` | `archiveEntry` | `memory.ArchiveEntry` | `memory.manage` | `ArchiveEntryInput` → 200 `ArchiveEntryResult` | 归档停止未来注入 | `HTTP 409`、`HTTP 404`、`HTTP 401`、`HTTP 403`、`HTTP 504`、`HTTP 500`、`HTTP default` |
| GET `/v1/entries/{entryId}/revisions` | `listEntryRevisions` | `memory.ListEntryRevisions` | `memory.manage` | `—` → 200 `ListEntryRevisionsResult` | 读取不可变记忆历史 | `HTTP 403`、`HTTP 422`、`HTTP 401`、`HTTP 409`、`HTTP 504`、`HTTP 500`、`HTTP default` |
| POST `/v1/context:resolve` | `resolveContext` | `memory.ResolveContext` | `service` | `ResolveContextInput` → 200 `MemoryContext` | 跨服务取得版本化记忆上下文 | `HTTP 403`、`HTTP 409`、`HTTP 422`、`HTTP 401`、`HTTP 504`、`HTTP 500`、`HTTP default` |
| GET `/healthz` | `health` | `memory.Health` | `anonymous` | `—` → 200 `HealthStatus` | 本域进程存活 | `HTTP 503` |
| GET `/readyz` | `ready` | `memory.Ready` | `anonymous` | `—` → 200 `ServiceReadiness` | 本域启动/恢复就绪 | `HTTP 503` |
| POST `/v1/entries/{entryId}/restore` | `restoreEntry` | `memory.RestoreEntry` | `memory.manage` | `RestoreEntryInput` → 200 `RestoreEntryResult` | 恢复已归档记忆 | `NOT_FOUND`、`VERSION_MISMATCH` |
<!-- openapi:end -->

完整字段、requestBody/query/path/header、错误HTTP状态和security见openapi.json。请求JSON上限1MiB，UTF8，Content-Type=application/json，拒绝额外字段/null。私网所有请求服务认证；管理写请求Origin/CSRF检查。HTTP202只确认持久接受，后续状态/账单以事件和读取操作为准。

SSE：id严格递增，重连从Last-Event-ID排他续读；15秒comment heartbeat；终态completed/error/cancelled后关闭。读流不重启业务；超过保留期410，不自动补跑模型。

控制API：superadmin委托和service身份双验证；备份恢复只用barrier/export/stage/discard，切换在进程重启时完成（ADR0003）。
