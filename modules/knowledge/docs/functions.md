# knowledge 函数合同

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改；先改合同再重新生成。类型字段见 [types.json](../contracts/types.json)，公共类型见 [common.schema.json](../../../contracts/common.schema.json)。

共 77 个函数：约束 17 个，参考 60 个。约束函数（HTTP 处理、事件转发/订阅/处理、任务执行与启动入口）按合同的名称、签名和行为实现；参考函数是建议拆分，实现时可增删改名，模块交付时同步合同。

实现尺度见 [ADR0006](../../../docs/adr/0006-implementation-scope.md)：各函数输入输出的通用约束句、错误表中的通用错误码与步骤末尾的通用句（schema、截止与取消、dataEpoch 与屏障）是调用链整体保证，由入口与 libs/platform 一次满足，不在每个函数重复实现；只实现函数特有的步骤与授权规则。默认不写测试。

## knowledge.BuildApplication

- 级别：约束
- 文件：`modules/knowledge/internal/app/wire.go`
- 作用：装配本域存储、客户端、函数路由与worker

```go
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*transport.Application, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 进程/请求取消和deadline | Go标准库；不携敏感正文到日志 |
| `config` | `ServiceConfig` | 已严格解析配置 | module固定本域；secret只ref；依赖只HTTP |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `application` | `*Application` | 只返回完整装配后的内部容器 | 失败返回nil，已打开资源逆序关闭 |
| `error` | `error` | 成功nil；失败公共Problem或进程安全退出原因 | 不把secret/路径凭证/IP写detail |

**步骤**

1. 校验module、服务身份和必需依赖地址；打开站点运行权威并读取站点基准语言
2. 打开本域SQLite并执行只追加迁移，核index_identity站点与代次
3. 装配模型网关、jobs、content客户端与PageIndex运行时目录；绑定全部OpenAPI x-handler
4. 登记后台任务：事件订阅、outbox转发、PageIndex建树循环、全站概括循环

**错误**

- `VALIDATION` / HTTP 400：配置/缺路由绑定（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：迁移或journal校验失败（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：基础关键依赖、control区或服务身份信任锚不可用（可重试）

- 副作用：打开本域DB、注册路由和后台循环；失败逆序关闭
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：装配单flight；ready前不接受业务；不共享DB或执行外域算法
- 幂等：启动重入按journal和epoch恢复，不新建paid operation
- 依赖：`platform.LoadServiceIdentity`、`platform.NewSiteConfigClient`、`platform.ReadRuntime`、`platform.NewPayloadValidator`、`platform.NewIdentityAuthorizer`、`site-config:readSiteConfig`、`identity:checkAuthorization`、`knowledge.OpenRepository`、`knowledge.NewRuntime`、`knowledge.NewModelRuntime`、`knowledge.WithRuntime`、`knowledge.WithModelRuntime`、`knowledge.assembleBackgroundTasks`、`knowledge.serviceOperation`、`knowledge.NewApplication`、`knowledge.ConsumeEvents`、`knowledge.PublishOutbox`、`knowledge.TickTrees`、`knowledge.TickOverview`、`platform.NewJobsClient`
- 其他依赖说明：本域implementation全部x-handler；本域journal恢复函数；site-config.readRuntimeState（本域site-config读取自身权威）

## knowledge.serviceOperation

- 级别：参考
- 文件：`modules/knowledge/internal/app/wire.go`
- 作用：生成本域后台服务身份操作上下文

```go
func serviceOperation(ctx context.Context, siteID, epoch string) platform.OperationContext
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |

**输出**

无

**步骤**

1. 截止取30秒与ctx截止较早者，costClass为background

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.assembleBackgroundTasks

- 级别：参考
- 文件：`modules/knowledge/internal/app/wire.go`
- 作用：登记后台任务

```go
func assembleBackgroundTasks(bind func(context.Context) context.Context, siteID, epoch string, window platform.WriteWindowConfig) []platform.BackgroundTask
```

**输入**

无

**输出**

无

**步骤**

1. 事件与outbox用平台恢复循环；建树与概括用独立定时循环，不受30秒窗口限制，故障每分钟归并报告

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.ConsumeEvents`、`knowledge.PublishOutbox`、`knowledge.TickTrees`、`knowledge.TickOverview`、`platform.RunRecoveryLoop`

## knowledge.Health

- 级别：约束
- 文件：`modules/knowledge/internal/transport/server.go`
- 作用：GET /healthz普通HTTP存活检查

```go
func Health(ctx context.Context, app *Application) (HealthStatus, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 进程/请求取消和deadline | Go标准库；不携敏感正文到日志 |
| `app` | `*Application` | 本域已装配应用句柄 | x-internal；HTTP不能提供或序列化 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `status` | `HealthStatus` | 公共liveness安全字段 | 仅module/version/status/capabilities |
| `error` | `error` | 成功nil；失败公共Problem或进程安全退出原因 | 不把secret/路径凭证/IP写detail |

**步骤**

1. 匿名只报knowledge版本、存活/排空与基础管理能力，不虚构模型或数据库业务成功

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：进程已closed或服务循环不可用（可重试）

- 副作用：无
- 授权：permission：anonymous；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：无锁或原子读取lifecycle；不进行外部调用
- 幂等：GET只读重复安全
- 依赖：无

## knowledge.Ready

- 级别：约束
- 文件：`modules/knowledge/internal/transport/server.go`
- 作用：GET /readyz普通HTTP就绪检查

```go
func Ready(ctx context.Context, app *Application) (ServiceReadiness, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 进程/请求取消和deadline | Go标准库；不携敏感正文到日志 |
| `app` | `*Application` | 本域已装配应用句柄 | x-internal；HTTP不能提供或序列化 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `readiness` | `ServiceReadiness` | 本域启动/恢复就绪与公开门禁状态 | ready不等于维护已解除，publicRequestsAllowed必须显式false |
| `error` | `error` | 成功nil；失败公共Problem或进程安全退出原因 | 不把secret/路径凭证/IP写detail |

**步骤**

1. 读取当前runtime和实际DB可用性，核opened epoch与prepared/draining，完整未装配拒就绪
2. 公开允许严格要求非维护/running，同站已初始化与LoadRuntime完成才组装容器；真实备份safePoint控制未装配保持false，Ready仍partial

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：关键依赖/本域journal未恢复/epoch未匹配（可重试）

- 副作用：无
- 授权：permission：anonymous；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：有界只读快照；依赖请求总deadline1500ms，禁止模型探测
- 幂等：GET只读重复安全
- 依赖：`knowledge.Health`、`platform.ReadRuntime`
- 其他依赖说明：site-config.readRuntimeState（site-config本域自身读取）

## knowledge.NewApplication

- 级别：参考
- 文件：`modules/knowledge/internal/transport/server.go`
- 作用：完整HTTP合同/固定caller策略/必要后台入口门禁，缺任一真实handler或worker拒绝容器

```go
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, authority platform.SiteConfigClient, epoch string, db *sql.DB, bind func(context.Context) context.Context, authorize func(context.Context, platform.OperationContext, string, string) error, tasks []platform.BackgroundTask) (*Application, error)
```

**输入**

无

**输出**

无

**步骤**

1. 绑定全部处理函数与健康、就绪路由，经平台NewServiceHandler校验调用方
2. 核对四个后台任务均已装配

**错误**

- 无

- 副作用：无
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：`knowledge.NewOperationHandlers`、`knowledge.Health`、`knowledge.Ready`、`platform.NewServiceHandler`

## knowledge.NewOperationHandlers

- 级别：参考
- 文件：`modules/knowledge/internal/transport/server.go`
- 作用：NewOperationHandlers的本域内部实现助手

```go
func NewOperationHandlers(bind func(context.Context)context.Context) map[string]http.Handler
```

**输入**

无

**输出**

无

**步骤**

1. 把每个operationId映射到本域处理函数

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`knowledge.ReadJobRecovery`、`knowledge.ReadDocumentTree`、`knowledge.SearchDocuments`、`knowledge.ReadDocumentIndex`、`knowledge.ReadSiteOverview`、`knowledge.RefreshSiteOverview`、`knowledge.ListDocumentTrees`、`knowledge.RebuildDocumentTrees`

## knowledge.NewRuntime

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：补齐上游响应校验器

```go
func NewRuntime(runtime Runtime) (Runtime, error)
```

**输入**

无

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 从内嵌规格构造路由、确认、正文、发布树和事件载荷校验器

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`platform.NewPayloadValidator`

## knowledge.WithRuntime

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：把运行时放进ctx

```go
func WithRuntime(ctx context.Context, runtime Runtime) context.Context
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |

**输出**

无

**步骤**

1. context.WithValue

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.RuntimeFromContext

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：从ctx取运行时

```go
func RuntimeFromContext(ctx context.Context) (Runtime, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 缺失返回DEPENDENCY_UNAVAILABLE

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.storageError

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：归一存储错误

```go
func storageError(err error) error
```

**输入**

无

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. NormalizeIOError

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.OpenRepository

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：打开本域库并迁移

```go
func OpenRepository(ctx context.Context, dataRoot, site, epoch string) (*sql.DB, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 打开active/knowledge.db，按文件名顺序执行未执行的迁移
2. 建outbox/inbox表，核index_identity站点与代次

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.storageError`

## knowledge.BeginWrite

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：取平台写窗口并开事务

```go
func BeginWrite(ctx context.Context, op OperationContext) (context.Context, *sql.Tx, context.CancelFunc, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 代次与op不一致返回STALE_RESULT

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.RuntimeFromContext`、`knowledge.storageError`

## knowledge.ConsumeInbox

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：在业务事务里登记content发布事件

```go
func ConsumeInbox(ctx context.Context, op OperationContext, event platform.EventEnvelope, tx *sql.Tx) (bool, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 只接受content发布/撤回事件v1且代次一致；返回是否首次

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`platform.RunConsumer`

## knowledge.ServiceOperation

- 级别：参考
- 文件：`modules/knowledge/internal/index/store.go`
- 作用：以本域服务身份调用上游

```go
func ServiceOperation(ctx context.Context, op OperationContext) context.Context
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

无

**步骤**

1. 替换actor为knowledge服务身份

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.ReadTaskRoute

- 级别：参考
- 文件：`modules/knowledge/internal/index/route.go`
- 作用：读任务当前档位与路由版本

```go
func ReadTaskRoute(ctx context.Context, op OperationContext, runtime Runtime, taskID string) (TaskRoute, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 调用model-gateway解析任务路由并核任务ID与费用类别

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`model-gateway:resolveTaskRoute`、`knowledge.ServiceOperation`

## knowledge.NewModelRuntime

- 级别：参考
- 文件：`modules/knowledge/internal/model/client.go`
- 作用：NewModelRuntime的本域内部实现助手

```go
func NewModelRuntime(raw *gen.ModelGatewayClient, db *sql.DB, window platform.WriteWindowConfig) (ModelRuntime, error)
```

**输入**

无

**输出**

无

**步骤**

1. 按精确Go签名处理已校验输入和可信依赖
2. 具体分支、固定参数与共同规则见本域data及实现注释
3. NewGatewayClient严格生产校验器五项：CreateInvocationResult/CancelInvocationResult/StreamEvent/GetInvocationResult/LookupInvocationResult；原key只读观察经公共客户端，不复制HTTP/SSE机制
4. 严格GatewayQueryUsageResult生产schema用于恢复完整根费用终局证明

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`platform.NewGatewayClient`、`platform.NewPayloadValidator`、`model-gateway:readInference`、`model-gateway:lookupInference`

## knowledge.WithModelRuntime

- 级别：参考
- 文件：`modules/knowledge/internal/model/client.go`
- 作用：WithModelRuntime的本域内部实现助手

```go
func WithModelRuntime(ctx context.Context,runtime ModelRuntime) context.Context
```

**输入**

无

**输出**

无

**步骤**

1. 按精确Go签名处理已校验输入和可信依赖
2. 具体分支、固定参数与共同规则见本域data及实现注释

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：无

## knowledge.InvokeModel

- 级别：参考
- 文件：`modules/knowledge/internal/model/client.go`
- 作用：经模型网关执行一次调用并读取到终态

```go
func InvokeModel(ctx context.Context, op OperationContext, input InvokeModelInput) (InvokeModelResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 可信操作上下文 | 服务边界构建，禁止浏览器自造；dataEpoch等于site-config当前active epoch |
| `input` | `InvokeModelInput` | 输入 | 必须通过对应schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `InvokeModelResult` | 结果 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. 本域先持久原请求规范摘要/原op/key，完整已保存终态原样复用，无论成功/失败/费用未知都不另建调用
2. 公共InvokeModel真实调用与续读机制不复制；强制内部事件回调先保存真实invocationId再转可选UI事件，授权许可不保存
3. 返回前完整终态及hash持久；网络/取消/崩溃未知保留dispatching/running及原key，后续仅原MG幂等键找回，不换操作或重扣
4. 内部非序列化SemanticKey来自原chunk/batch/资源阶段身份，不能包含可变配置本身；原MG key/op在本域持久，Root内独立QA查询以规范查询身份区分
5. 平台返回错误也保留实际InvocationID/CurrentSnapshot；短控制窗口只保存原观察；已保留完整结果不因新观察缺失而丢失，原费用未知仍由MG对账
6. 本域原意图先prepared（dispatch_started=0），真实租约门禁后、平台RPC前原子转dispatching/1；旧记录默认1保守unknown，不能用无InvocationID推零费用
7. 原全量明批ModelExpectation按task注入expectedRouteVersion/expectedPriceSnapshots，并纳入稳定原请求hash/去凭据DTO；任一版本漂移MG原子拒绝，不自动重估或新owner

**错误**

- `BUDGET_EXCEEDED`：网关额度不足（不可重试）
- `CANCELLED`：调用被取消（不可重试）
- `DEPENDENCY_UNAVAILABLE`：网关不可用或调用失败（可重试）
- `UNSUPPORTED_CAPABILITY`：任务未配置模型（不可重试）

- 副作用：HTTP调用model-gateway推理接口；模型费用由网关记账
- 授权：permission：service；rule：以本服务身份调用网关，费用类别继承可信op
- 并发：每次调用独立；同一根操作的子调用共享网关费用作用域
- 幂等：幂等键固定，重试返回原invocation
- 依赖：`knowledge.BeginModelStep`、`knowledge.CompleteModelStep`、`knowledge.HasCompleteResult`、`knowledge.MarkModelDispatch`、`knowledge.ModelObservationState`、`knowledge.RecordModelObservation`、`knowledge.SaveModelProgress`、`model-gateway:cancelInference`、`model-gateway:createInference`、`model-gateway:resumeInference`、`platform.InvokeModel`

## knowledge.WithModelOwner

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：请求独立绑定真实构建拥有者供取消/恢复/GC保护

```go
func WithModelOwner(ctx context.Context, ownerID string) (context.Context, error)
```

**输入**

无

**输出**

无

**步骤**

1. 请求独立绑定真实构建拥有者供取消/恢复/GC保护

**错误**

- 无

- 副作用：本域model_steps原结果与不可变引用
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：无

## knowledge.beginModelWrite

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：当前平台写窗口与本站同代私有身份核对

```go
func beginModelWrite(ctx context.Context, op OperationContext, runtime ModelRuntime) (context.Context, *sql.Tx, context.CancelFunc, error)
```

**输入**

无

**输出**

无

**步骤**

1. 当前平台写窗口与本站同代私有身份核对

**错误**

- 无

- 副作用：本域model_steps原结果与不可变引用
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：`platform.NewWriteContext`

## knowledge.BeginModelStep

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：外部付费前持久原输入hash和原op/key，完整原结果hash核对后复用

```go
func BeginModelStep(ctx context.Context, op OperationContext, runtime ModelRuntime, key, semantic string, request platform.CreateInvocationInput) (string, InvokeModelResult, bool, error)
```

**输入**

无

**输出**

无

**步骤**

1. owner+稳定semantic_key唯一记录原MG key/op和实际去凭据请求hash，调用方临时hash/许可token不入实际请求语义
2. 同语义改输入/配置/记忆或原op不符CONFLICT，绝不新造key绕旧unknown；完整原结果核hash后复用
3. 旧空semantic记录仅在原op与完整原请求hash相同时绑定原MG key；其他旧阶段不能证明则拒新付费，保留引用和原结果
4. unknown没有真实完整结果时仅原key再观察，不永久冻结为终态；有真实完整结果保留使用，费用仍由MG持有未知预留
5. 只已知failed/cancelled或完整completed本地结果直接复用；running/pending/unknown（即使有ID）经平台原key只读观察，不能永远返回不完整旧unknown
6. 全新稳定语义准备状态prepared/dispatch_started0只证明尚未进行RPC；不覆盖旧dispatching/unknown。实际外发标记由MarkModelDispatch在真实租约门禁后提交
7. 仅background且明确owner首次prepared/0时冻结完整去凭据原Create DTO，实际RPC字段使用持久resolved key；QA正文/permit永不持久；重放原语义输入漂移CONFLICT

**错误**

- 无

- 副作用：本域model_steps原结果与不可变引用
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：`knowledge.beginModelWrite`、`knowledge.HasCompleteResult`

## knowledge.SaveModelProgress

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：真实网关事件引用与root/费用类别核对并持久，不保存许可或prompt

```go
func SaveModelProgress(ctx context.Context, op OperationContext, runtime ModelRuntime, key string, event platform.StreamEvent) error
```

**输入**

无

**输出**

无

**步骤**

1. 真实网关事件引用与root/费用类别核对并持久，不保存许可或prompt

**错误**

- 无

- 副作用：本域model_steps原结果与不可变引用
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：`knowledge.beginModelWrite`

## knowledge.CompleteModelStep

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：完整所有终态原结果≤16MiB及hash保存，拒不同原结果，不重算费用未知

```go
func CompleteModelStep(ctx context.Context, op OperationContext, runtime ModelRuntime, key string, outcome InvokeModelResult) error
```

**输入**

无

**输出**

无

**步骤**

1. 完整所有终态原结果≤16MiB及hash保存，拒不同原结果，不重算费用未知
2. 原unknown观察可推进，已完整有效原输出不可覆盖，对账须保持原winning快照；不是新attempt
3. 不完整原观察可推进到同ID真实新观察；已经完整paid输出按winner opaque hash及真实完整Text/结构Output核不变，原结果字节保留；最新真实费用终态仅投影state，不伪造费用或事件
4. 完整paid输出字节/hash不可变；最新真实CurrentSnapshot观察另列/hash保存，费用state由真实Invocation和全部attempt投影，不能用Outcome.completed当结算

**错误**

- 无

- 副作用：本域model_steps原结果与不可变引用
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：`knowledge.CompletedText`、`knowledge.HasCompleteResult`、`knowledge.ModelObservationState`、`knowledge.WinningModelSnapshot`、`knowledge.beginModelWrite`

## knowledge.RecordModelObservation

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：取消/截止后的实际接受ID及当前对象只以短控制窗口持久观察，不续期付费、不重新模型

```go
func RecordModelObservation(ctx context.Context,op OperationContext,runtime ModelRuntime,key string,outcome InvokeModelResult)error
```

**输入**

无

**输出**

无

**步骤**

1. 取消/截止后的实际接受ID及当前对象只以短控制窗口持久观察，不续期付费、不重新模型

**错误**

- 无

- 副作用：无
- 授权：permission：service；rule：只原已授权模型调用结果消费/保留，不新增批准
- 并发：固定原调用/site/epoch/root，完整结果只读或原scope短元数据窗口
- 幂等：原invocation/key不变，付费输出不可变，费用状态只投影真实观察
- 依赖：`knowledge.CompleteModelStep`

## knowledge.MarkModelDispatch

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：真实租约门禁后、平台RPC前持久原模型外发事实，旧未知不按无ID当零费

```go
func MarkModelDispatch(ctx context.Context,op OperationContext,runtime ModelRuntime,key string)error
```

**输入**

无

**输出**

无

**步骤**

1. 真实租约门禁后、平台RPC前持久原模型外发事实，旧未知不按无ID当零费
2. 同原key再次继续时清除旧时点负证明，dispatch_started保持1，不伪装从未外发

**错误**

- 无

- 副作用：无
- 授权：permission：service；rule：仅已授权原本域任务内部组合，不新增模型批准
- 并发：原site/epoch/owner/op/fence CAS；失败元数据使用短控制窗口，原业务截止不变
- 幂等：原job/key/完整结果不变；未知保留原引用
- 依赖：`knowledge.beginModelWrite`

## knowledge.WinningModelSnapshot

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：只用真实resultAttemptId在原Invocation找opaque快照hash，不按费用状态猜winning，旧缺证明失败关闭

```go
func WinningModelSnapshot(outcome InvokeModelResult) (string, error)
```

**输入**

无

**输出**

无

**步骤**

1. 只用真实resultAttemptId在原Invocation找opaque快照hash，不按费用状态猜winning，旧缺证明失败关闭
2. 真实CurrentSnapshot优先于历史SSE Invocation，只按其resultAttemptId精确取opaque模型证明；无当前对象才兼容原真实事件

**错误**

- 无

- 副作用：无
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：无

## knowledge.HasCompleteResult

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：完整真实结果与费用状态分离，unknown必须真实完整结果及winning证明

```go
func HasCompleteResult(outcome InvokeModelResult) bool
```

**输入**

无

**输出**

无

**步骤**

1. 完整真实结果与费用状态分离，unknown必须真实完整结果及winning证明
2. 完整当前Output与真实winning证明可消费，不要求伪造completed SSE；旧真实completed事件仅作兼容分支

**错误**

- 无

- 副作用：无
- 授权：permission：service；rule：仅已授权本域流程组合调用，不扩大服务权限
- 并发：只读固定权威声明，无跨域业务表
- 幂等：只读，无模型调用或费用
- 依赖：`knowledge.WinningModelSnapshot`

## knowledge.CompletedText

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：只消费真实完整Output.Text指针；旧无snapshot已保存completed真实事件兼容，不造SSE，不把部分delta补成当前全文

```go
func CompletedText(outcome InvokeModelResult,maximumBytes int)(string,error)
```

**输入**

无

**输出**

无

**步骤**

1. 只消费真实完整Output.Text指针；旧无snapshot已保存completed真实事件兼容，不造SSE，不把部分delta补成当前全文

**错误**

- 无

- 副作用：无
- 授权：permission：service；rule：只原已授权模型调用结果消费/保留，不新增批准
- 并发：固定原调用/site/epoch/root，完整结果只读或原scope短元数据窗口
- 幂等：原invocation/key不变，付费输出不可变，费用状态只投影真实观察
- 依赖：`knowledge.HasCompleteResult`

## knowledge.ModelObservationState

- 级别：参考
- 文件：`modules/knowledge/internal/model/journal.go`
- 作用：只从真实Invocation及每个attempt投影费用副作用状态，Outcome.completed仅表示完整结果可消费

```go
func ModelObservationState(outcome InvokeModelResult)string
```

**输入**

无

**输出**

无

**步骤**

1. 只从真实Invocation及每个attempt投影费用副作用状态，Outcome.completed仅表示完整结果可消费

**错误**

- 无

- 副作用：无
- 授权：permission：service；rule：仅原已授权结果内部纯投影
- 并发：真实固定对象纯计算
- 幂等：相同真实对象相同输出
- 依赖：无

## knowledge.ConsumeEvents

- 级别：约束
- 文件：`modules/knowledge/internal/events/events.go`
- 作用：从jobs拉取本域订阅事件，交给events.json登记的处理函数，本地提交后再确认

```go
func ConsumeEvents(ctx context.Context, op OperationContext, input ConsumeEventsInput) (ConsumeEventsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 本域后台worker以服务身份构建的操作上下文，含当前dataEpoch | callerService为本域；dataEpoch等于site-config当前active epoch |
| `input` | `ConsumeEventsInput` | 订阅循环参数 | 必须通过公共schema；consumerId等于本域slug |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ConsumeEventsResult` | 循环退出时的累计计数 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. 只装配knowledge后台及events.json两种content发布事件，SiteID来自可信op
2. 复用平台NewEventConsumer适配真实gen.JobsClient订阅与严格AckResult，不伪造worker方法
3. ValidatePayload仅在公共订阅边界按生产schema校验一次；handler接原完整信封，dataEpoch/runtime/维护/过期上下文由公共循环控制
4. 本地handler提交后才确认，重复/业务skipped返回公共ErrEventSkipped；失败不确认，不伪填零统计
5. 复用RunConsumerWithResult返回实际Acknowledged/Skipped/Failed，不复制SSE/重连/并发/确认循环

**错误**

- `DEPENDENCY_UNAVAILABLE`：jobs订阅或确认不可用；重连后续传（可重试）
- `VALIDATION`：事件信封或载荷不符合登记schema；隔离并确认（不可重试）
- `INTEGRITY_ERROR`：同eventId异payloadHash；隔离报警（不可重试）

- 副作用：HTTP长连接jobs:subscribeEvents；调用本域登记的事件处理函数；HTTP调用jobs:acknowledgeEvent
- 授权：permission：service；rule：本域后台worker以服务身份调用jobs；不接受外部请求触发
- 并发：每进程一个订阅循环；同subject串行，不同subject最多maxInFlight并发；事务与CAS由处理函数负责
- 幂等：jobs至少一次投递；本域inbox按eventId+payloadHash去重，重复投递只重新确认
- 依赖：`jobs:subscribeEvents`、`jobs:acknowledgeEvent`、`platform.NewEventConsumer`、`platform.RunConsumerWithResult`、`knowledge.HandlePublication`、`knowledge.HandleWithdrawal`、`knowledge.RuntimeFromContext`

## knowledge.PublishOutbox

- 级别：约束
- 文件：`modules/knowledge/internal/events/events.go`
- 作用：发布索引生命周期事件

```go
func PublishOutbox(ctx context.Context, op OperationContext, input PublishOutboxInput) (PublishOutboxResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `PublishOutboxInput` | 封闭业务输入；逐字段见types $defs/PublishOutboxInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PublishOutboxResult` | 成功结果；逐字段见types $defs/PublishOutboxResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 只接受知识后台，以当前runtime和同代DB装配平台NewEventPublisher/RunRelayBatch
2. 每批最多100，租约、原eventId发布、退避/隔离/确认及旧代清理由公共relay实现，不复制循环
3. 运行权威epoch变化时拒绝旧DB写入；结果published/pending仅为该批真实计数，workerId保留兼容不冒充租约身份

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：at-least-once持久事件
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数10000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`knowledge.RuntimeFromContext`、`platform.NewEventPublisher`、`platform.RunRelayBatch`

## knowledge.HandlePublication

- 级别：约束
- 文件：`modules/knowledge/internal/events/events.go`
- 作用：接受权威发布事件

```go
func HandlePublication(ctx context.Context, op OperationContext, input HandlePublicationInput) (HandlePublicationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `HandlePublicationInput` | 封闭业务输入；逐字段见types $defs/HandlePublicationInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandlePublicationResult` | 成功结果；逐字段见types $defs/HandlePublicationResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 核eventId/document/site/epoch/visibility与payload及信封逐字段一致
2. 写窗口事务内先ConsumeInbox，重复无操作；可见水位不前进则只提交inbox
3. 标记文档章节树待建，并推进全站概括请求代数，同事务提交

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：（不可重试）
- `STALE_RESULT` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写inbox、水位、章节树待建标记
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`knowledge.BeginWrite`、`knowledge.ConsumeInbox`、`knowledge.advanceWatermark`、`knowledge.MarkPending`、`knowledge.RequestRefresh`

## knowledge.HandleWithdrawal

- 级别：约束
- 文件：`modules/knowledge/internal/events/events.go`
- 作用：接受权威撤回事件

```go
func HandleWithdrawal(ctx context.Context, op OperationContext, input HandleWithdrawalInput) (HandleWithdrawalResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `HandleWithdrawalInput` | 撤回事件输入 | 公共订阅边界已按生产schema校验原信封。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleWithdrawalResult` | 是否删除 | 失败时零值不得使用。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 核撤回载荷与信封一致
2. 写窗口事务内先ConsumeInbox；水位不前进只提交inbox
3. 删除文档章节树并推进全站概括请求代数

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：（不可重试）
- `STALE_RESULT` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写inbox、水位，删除章节树
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`knowledge.BeginWrite`、`knowledge.ConsumeInbox`、`knowledge.advanceWatermark`、`knowledge.Remove`、`knowledge.RequestRefresh`

## knowledge.advanceWatermark

- 级别：参考
- 文件：`modules/knowledge/internal/events/events.go`
- 作用：按可见性版本丢弃乱序旧事件

```go
func advanceWatermark(ctx context.Context, tx *sql.Tx, op OperationContext, documentID string, revision int, withdrawn bool) (bool, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 已知版本不小于本事件返回false，否则写入新水位

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.ReadSiteOverview

- 级别：约束
- 文件：`modules/knowledge/internal/overview/overview.go`
- 作用：读取全站概括

```go
func ReadSiteOverview(ctx context.Context, op OperationContext, input ReadSiteOverviewInput) (ReadSiteOverviewResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ReadSiteOverviewInput` | 封闭业务输入；逐字段见types $defs/ReadSiteOverviewInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadSiteOverviewResult` | 成功结果；逐字段见types $defs/ReadSiteOverviewResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 只允许qa服务读取
2. 返回最近一次生成的全站概括

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）

- 副作用：无
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`knowledge.RuntimeFromContext`

## knowledge.RefreshSiteOverview

- 级别：约束
- 文件：`modules/knowledge/internal/overview/overview.go`
- 作用：立即重算全站概括

```go
func RefreshSiteOverview(ctx context.Context, op OperationContext, input RefreshSiteOverviewInput) (RefreshSiteOverviewResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `RefreshSiteOverviewInput` | 封闭业务输入；逐字段见types $defs/RefreshSiteOverviewInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RefreshSiteOverviewResult` | 成功结果；逐字段见types $defs/RefreshSiteOverviewResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 管理员授权
2. 推进全站概括请求代数，由后台循环重算

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）

- 副作用：无
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`knowledge.AuthorizeAdmin`、`knowledge.BeginWrite`、`knowledge.RequestRefresh`

## knowledge.RequestRefresh

- 级别：参考
- 文件：`modules/knowledge/internal/overview/overview.go`
- 作用：推进全站概括请求代数

```go
func RequestRefresh(ctx context.Context, tx *sql.Tx, op OperationContext) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 插入或递增requested_generation

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.TickOverview

- 级别：参考
- 文件：`modules/knowledge/internal/overview/overview.go`
- 作用：全站概括后台循环一轮

```go
func (Runner) Tick(ctx context.Context, op OperationContext) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 有新请求或满30分钟时重算；仍有待建文档时先等待
2. 输入哈希不变不调模型；写回概括和完成代数

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：可能调用knowledge.summary模型一次
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.RuntimeFromContext`、`knowledge.refreshOverview`、`knowledge.BeginWrite`、`knowledge.overviewOperation`

## knowledge.refreshOverview

- 级别：参考
- 文件：`modules/knowledge/internal/overview/overview.go`
- 作用：汇总发布树与文档描述并调用知识库模型

```go
func refresh(ctx context.Context, op OperationContext, runtime indexer.Runtime, previous string) (string, string, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 前三层文档标题、路径、描述组成输入；哈希不变直接返回
2. 未配置知识库模型时保持原样

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.PublishedTree`、`knowledge.Descriptions`、`knowledge.ReadTaskRoute`、`knowledge.WithModelOwner`、`knowledge.InvokeModel`、`knowledge.CompletedText`

## knowledge.overviewOperation

- 级别：参考
- 文件：`modules/knowledge/internal/overview/overview.go`
- 作用：给概括计算10分钟截止

```go
func backgroundOperation(op OperationContext) platform.OperationContext
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

无

**步骤**

1. 生成新操作号

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.MarkPending

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：标记文档待建

```go
func MarkPending(ctx context.Context, tx *sql.Tx, op OperationContext, reference gen.PublishedRevisionRef) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 正文哈希未变且已建好时保持ready

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.Remove

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：删除文档章节树

```go
func Remove(ctx context.Context, tx *sql.Tx, op OperationContext, documentID string) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 按文档ID删除

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.RequestRebuild

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：重新排队建树

```go
func RequestRebuild(ctx context.Context, tx *sql.Tx, op OperationContext, documentIDs []string) (int, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 指定文档或全部重置为pending并清零失败次数

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.TickTrees

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：建树后台循环一轮

```go
func (Runner) Tick(ctx context.Context, op OperationContext) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 先同步发布树与记录
2. 取一篇待建文档建树，失败交维护报告

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：运行PageIndex子进程，可能多次调用knowledge.summary模型
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.RuntimeFromContext`、`knowledge.syncPublished`、`knowledge.buildTree`、`knowledge.treeOperation`

## knowledge.syncPublished

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：补齐漏掉的发布与撤回

```go
func syncPublished(ctx context.Context, op OperationContext, runtime indexer.Runtime) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 发布树中哈希不同的标待建，已不公开的删除

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.PublishedTree`、`knowledge.BeginWrite`、`knowledge.MarkPending`、`knowledge.Remove`

## knowledge.buildTree

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：建一篇文档的章节树

```go
func build(ctx context.Context, op OperationContext, runtime indexer.Runtime, documentID, revision, hash string) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 读发布正文转Markdown
2. 有知识库模型时让PageIndex经本地桥生成章节摘要，再生成文档描述；没有时只按标题建树
3. 写回ready并请求重算全站概括；失败记录原因与次数

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.readPublished`、`knowledge.ReadTaskRoute`、`knowledge.WithModelOwner`、`knowledge.completePrompt`、`knowledge.describePrompt`、`knowledge.BeginWrite`、`knowledge.saveFailure`

## knowledge.saveFailure

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：记录建树失败

```go
func saveFailure(ctx context.Context, op OperationContext, runtime indexer.Runtime, documentID, hash string, cause error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 正文已变不计次数；连续3次标failed

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.BeginWrite`

## knowledge.completePrompt

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：用知识库模型执行一条PageIndex提示

```go
func complete(ctx context.Context, op OperationContext, route indexer.TaskRoute, prompt string) (string, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 语义键为提示哈希，已付费结果复用

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.InvokeModel`、`knowledge.CompletedText`

## knowledge.describePrompt

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：生成文档描述提示

```go
func describePrompt(title string, tree pageindex.Tree) string
```

**输入**

无

**输出**

无

**步骤**

1. 沿用PageIndex generate_doc_description提示

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.outlineOnly`

## knowledge.outlineOnly

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：提取标题与摘要大纲

```go
func outlineOnly(nodes []pageindex.Node) []map[string]any
```

**输入**

无

**输出**

无

**步骤**

1. 递归

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.firstNonEmpty`

## knowledge.firstNonEmpty

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：取第一个非空值

```go
func firstNonEmpty(values ...string) string
```

**输入**

无

**输出**

无

**步骤**

1. 顺序检查

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.treeOperation

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：给建树20分钟截止

```go
func backgroundOperation(op OperationContext) platform.OperationContext
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

无

**步骤**

1. 生成新操作号

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.PublishedTree

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：读content公开发布树

```go
func PublishedTree(ctx context.Context, op OperationContext, runtime indexer.Runtime) ([]TreeNode, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 校验响应后返回前序节点

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`content:readPublicTree`、`knowledge.ServiceOperation`

## knowledge.readPublished

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：读指定发布修订正文

```go
func readPublished(ctx context.Context, op OperationContext, runtime indexer.Runtime, documentID, revision string) (published, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 校验响应并核文档ID

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`content:readPublishedRevision`、`knowledge.ServiceOperation`

## knowledge.loadTree

- 级别：参考
- 文件：`modules/knowledge/internal/tree/build.go`
- 作用：读一篇章节树记录

```go
func load(ctx context.Context, op OperationContext, runtime indexer.Runtime, documentID string) (stored, bool, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 不存在返回false

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.requireQA

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：只允许qa服务

```go
func requireQA(op OperationContext) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 核actor与调用方

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.ReadDocumentTree

- 级别：约束
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：返回文档PageIndex章节树（不含正文）

```go
func ReadDocumentTree(ctx context.Context, op OperationContext, input ReadDocumentTreeInput) (ReadDocumentTreeResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |
| `input` | `ReadDocumentTreeInput` | 业务输入；逐字段见types $defs/ReadDocumentTreeInput | 生成的服务端校验已核字段。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadDocumentTreeResult` | 成功结果；逐字段见types $defs/ReadDocumentTreeResult | 失败时零值不得使用。 |
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 只允许qa
2. 无记录返回missing

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 service；只允许qa服务身份调用。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.requireQA`、`knowledge.RuntimeFromContext`、`knowledge.loadTree`、`knowledge.publicNodes`

## knowledge.publicNodes

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：转成接口节点

```go
func publicNodes(nodes []pageindex.Node) []gen.TreeNode
```

**输入**

无

**输出**

无

**步骤**

1. 递归

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.firstNonEmpty`

## knowledge.sections

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：计算节点行区间

```go
func sections(tree pageindex.Tree) []section
```

**输入**

无

**输出**

无

**步骤**

1. 到下一同级或更高级标题为止

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.blocksIn

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：区间内的块

```go
func blocksIn(lines []string, blocks []pageindex.Block, first, last int) []gen.SectionBlock
```

**输入**

无

**输出**

无

**步骤**

1. 按行范围相交

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.Tokenize

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：检索分词

```go
func Tokenize(value string) []string
```

**输入**

无

**输出**

无

**步骤**

1. 小写英文词与中文二元组

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.SearchDocuments

- 级别：约束
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：在全部章节里关键词检索

```go
func SearchDocuments(ctx context.Context, op OperationContext, input SearchDocumentsInput) (SearchDocumentsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |
| `input` | `SearchDocumentsInput` | 业务输入；逐字段见types $defs/SearchDocumentsInput | 生成的服务端校验已核字段。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `SearchDocumentsResult` | 成功结果；逐字段见types $defs/SearchDocumentsResult | 失败时零值不得使用。 |
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 分词（英文词、中文二元组）
2. 标题×6、摘要×2、正文×1打分，返回摘录和块ID

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 service；只允许qa服务身份调用。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.requireQA`、`knowledge.RuntimeFromContext`、`knowledge.Tokenize`、`knowledge.sections`、`knowledge.blocksIn`、`knowledge.scoreTerms`、`knowledge.excerpt`、`knowledge.sectionText`

## knowledge.scoreTerms

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：按词频打分

```go
func scoreTerms(query map[string]bool, value string, weight float32) float32
```

**输入**

无

**输出**

无

**步骤**

1. 每词最多计5次

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.Tokenize`

## knowledge.excerpt

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：生成摘录

```go
func excerpt(body string, query map[string]bool) string
```

**输入**

无

**输出**

无

**步骤**

1. 取第一个命中附近

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.sectionText

- 级别：参考
- 文件：`modules/knowledge/internal/tree/read.go`
- 作用：截取行区间

```go
func text(lines []string, first, last int) string
```

**输入**

无

**输出**

无

**步骤**

1. 拼接

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.Descriptions

- 级别：参考
- 文件：`modules/knowledge/internal/tree/guide.go`
- 作用：读与当前正文同哈希的文档描述

```go
func Descriptions(ctx context.Context, op OperationContext, runtime indexer.Runtime, nodes []TreeNode) (map[string]string, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 只取ready且哈希一致

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.ReadDocumentIndex

- 级别：约束
- 文件：`modules/knowledge/internal/tree/guide.go`
- 作用：读取文档索引视图

```go
func ReadDocumentIndex(ctx context.Context, op OperationContext, input ReadDocumentIndexInput) (ReadDocumentIndexResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ReadDocumentIndexInput` | 封闭业务输入；逐字段见types $defs/ReadDocumentIndexInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadDocumentIndexResult` | 成功结果；逐字段见types $defs/ReadDocumentIndexResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 只允许qa
2. 读发布树与同哈希的PageIndex文档描述
3. 生成index.md、路由选项和分层AGENTS.md导航，不调模型

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）

- 副作用：无
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`knowledge.RuntimeFromContext`、`knowledge.PublishedTree`、`knowledge.Descriptions`、`knowledge.renderAgentGuide`

## knowledge.renderAgentGuide

- 级别：参考
- 文件：`modules/knowledge/internal/tree/guide.go`
- 作用：生成当前层AGENTS.md

```go
func renderAgentGuide(nodes []TreeNode, summaries map[string]string, root string, offset, limit int) (string, *int, error)
```

**输入**

无

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 列直接子文档标题、路径与描述，分页

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.guideQuote`

## knowledge.guideQuote

- 级别：参考
- 文件：`modules/knowledge/internal/tree/guide.go`
- 作用：压缩并加引号

```go
func guideQuote(text string, limit int) string
```

**输入**

无

**输出**

无

**步骤**

1. strconv.Quote

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.AuthorizeAdmin

- 级别：参考
- 文件：`modules/knowledge/internal/tree/admin.go`
- 作用：核管理员权限

```go
func AuthorizeAdmin(op OperationContext) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 门户转发且含knowledge.manage

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.ListDocumentTrees

- 级别：约束
- 文件：`modules/knowledge/internal/tree/admin.go`
- 作用：列出建树状态和全站概括

```go
func ListDocumentTrees(ctx context.Context, op OperationContext, input ListDocumentTreesInput) (ListDocumentTreesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |
| `input` | `ListDocumentTreesInput` | 业务输入；逐字段见types $defs/ListDocumentTreesInput | 生成的服务端校验已核字段。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListDocumentTreesResult` | 成功结果；逐字段见types $defs/ListDocumentTreesResult | 失败时零值不得使用。 |
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 管理员授权
2. 按发布树顺序合并记录；报告是否内嵌PageIndex运行时

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 knowledge.manage；门户转发的管理员。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.AuthorizeAdmin`、`knowledge.RuntimeFromContext`、`knowledge.PublishedTree`、`knowledge.runtimeAvailable`

## knowledge.runtimeAvailable

- 级别：参考
- 文件：`modules/knowledge/internal/tree/admin.go`
- 作用：PageIndex运行时是否存在

```go
func runtimeAvailable(root string) bool
```

**输入**

无

**输出**

无

**步骤**

1. 检查worker文件

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：本域内部函数；调用方已完成边界校验。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：无

## knowledge.RebuildDocumentTrees

- 级别：约束
- 文件：`modules/knowledge/internal/tree/admin.go`
- 作用：重新排队建树

```go
func RebuildDocumentTrees(ctx context.Context, op OperationContext, input RebuildDocumentTreesInput) (RebuildDocumentTreesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch。 |
| `input` | `RebuildDocumentTreesInput` | 业务输入；逐字段见types $defs/RebuildDocumentTreesInput | 生成的服务端校验已核字段。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RebuildDocumentTreesResult` | 成功结果；逐字段见types $defs/RebuildDocumentTreesResult | 失败时零值不得使用。 |
| `err` | `error` | nil表示成功 | 只返回登记错误码。 |

**步骤**

1. 管理员授权
2. 指定文档或全部重置为待建

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写章节树状态
- 授权：权限 knowledge.manage；门户转发的管理员。
- 并发：SQLite单写连接；写入前取平台写窗口并核dataEpoch。
- 幂等：读取可重复；写入按文档ID/内容哈希幂等。
- 依赖：`knowledge.AuthorizeAdmin`、`knowledge.BeginWrite`、`knowledge.RequestRebuild`

## knowledge.ReadJobRecovery

- 级别：约束
- 文件：`modules/knowledge/internal/tree/admin.go`
- 作用：只jobs服务核原完整来源及失效租约后给completed/safeToRetry/pending/unknown真实证明

```go
func ReadJobRecovery(ctx context.Context,op OperationContext,input ReadJobRecoveryInput)(ReadJobRecoveryResult,error)
```

**输入**

无

**输出**

无

**步骤**

1. 只允许jobs服务
2. 知识库不再派发任务；旧任务一律返回unknown，由jobs结束

**错误**

- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `BUDGET_EXCEEDED`：网关额度不足（不可重试）
- `CONFLICT` / HTTP 409：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（不可重试）
- `STALE_RESULT` / HTTP 409：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：permission：service；rule：仅jobs纯服务、本站同代；path/body jobId相同，input.owner固定knowledge
- 并发：本站同代原输入/原拥有者/fence与安全窗口；只读固定快照
- 幂等：原输入/hash/语义身份不变，未知不换key
- 依赖：无

## knowledge.main

- 级别：约束
- 文件：`modules/knowledge/cmd/knowledge/main.go`
- 作用：独立进程可执行入口

```go
func main()
```

**输入**

无

**输出**

无

**步骤**

1. 独立入口与单文件版复用本模块的 Service 装配，交由平台加载配置、启动服务及安全关闭。

**错误**

- `VALIDATION` / HTTP 400：配置未知字段/越界目录/非法端点（不可重试）
- `INTERNAL` / HTTP 500：装配或HTTP运行失败（不可重试）

- 副作用：打开本域资源、监听HTTP；关闭按持久安全点
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：一个进程一个Application；OS信号处理只触发一次drain
- 幂等：进程重启先journal恢复；不重放已付费任务
- 依赖：`knowledge.BuildApplication`、`platform.RunService`

## knowledge.KnowledgePage

- 级别：约束
- 文件：`modules/knowledge/web/src/index.tsx`
- 作用：知识索引：入库配置、为已发布文档建立索引、索引任务进度与取消

```ts
export default function KnowledgePage(): React.JSX.Element
```

**输入**

无

**输出**

无

**步骤**

1. 读取索引选项、配置与任务
2. 建立索引前确认费用；有任务进行时定时刷新

**错误**

- 无

- 副作用：浏览器内调用同源版本化接口
- 授权：页面可见性只是少展示；每个接口仍由服务端按当前授权校验
- 并发：单页面实例；切换页面时取消未完成的读取
- 幂等：写操作带 Idempotency-Key 与版本前提
- 依赖：无
