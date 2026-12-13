# localization 函数合同

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改；先改合同再重新生成。类型字段见 [types.json](../contracts/types.json)，公共类型见 [common.schema.json](../../../contracts/common.schema.json)。

共 45 个函数：约束 29 个，参考 16 个。约束函数（HTTP 处理、事件转发/订阅/处理、任务执行与启动入口）按合同的名称、签名和行为实现；参考函数是建议拆分，实现时可增删改名，模块交付时同步合同。

实现尺度见 [ADR0006](../../../docs/adr/0006-implementation-scope.md)：各函数输入输出的通用约束句、错误表中的通用错误码与步骤末尾的通用句（schema、截止与取消、dataEpoch 与屏障）是调用链整体保证，由入口与 libs/platform 一次满足，不在每个函数重复实现；只实现函数特有的步骤与授权规则。默认不写测试。

## localization.AutoTranslate

- 级别：约束
- 文件：`modules/localization/internal/translation/create.go`
- 作用：恢复未完成译文并为新发布版本安排首次翻译

```go
func AutoTranslate(ctx context.Context, op OperationContext) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 后台取消与截止 | 按运行窗口执行 |
| `op` | `OperationContext` | 本域后台身份与代次 | 仅接受本域可信执行 |

**输出**

无

**步骤**

1. AutoTranslate

**错误**

- 无

- 副作用：无
- 授权：由服务入口校验
- 并发：本域私有存储
- 幂等：按原操作标识
- 依赖：`localization.ExecuteTranslation`、`localization.CreateTranslation`、`localization.ReadPublicTree`

## localization.CancelTranslation

- 级别：约束
- 文件：`modules/localization/internal/translation/create.go`
- 作用：取消翻译子链路

```go
func CancelTranslation(ctx context.Context, op OperationContext, input CancelTranslationInput) (CancelTranslationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `CancelTranslationInput` | 封闭业务输入；逐字段见types $defs/CancelTranslationInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CancelTranslationResult` | 成功结果；逐字段见types $defs/CancelTranslationResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 写取消标志
2. jobs CancelJob
3. MG cancelInference
4. 拒绝所有旧lease写入
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `NOT_FOUND` / HTTP 404：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：保留已有人工作品和已提交机翻；费用由MG处理
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`jobs:cancelJob`、`localization.WriteData`、`model-gateway:cancelInference`

## localization.CreateTranslation

- 级别：约束
- 文件：`modules/localization/internal/translation/create.go`
- 作用：申请源修订翻译

```go
func CreateTranslation(ctx context.Context, op OperationContext, input CreateTranslationInput) (CreateTranslationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `CreateTranslationInput` | 封闭业务输入；逐字段见types $defs/CreateTranslationInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CreateTranslationResult` | 成功结果；逐字段见types $defs/CreateTranslationResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 验证language启用和profile
2. content当前可见
3. 固定术语/memory/human代数
4. source/target/generation唯一排队
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `CONFLICT` / HTTP 409：（不可重试）
- `STALE_RESULT` / HTTP 409：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：创建派生任务不修改正文
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`content:validatePublications`、`jobs:createJob`、`localization.ReadPublicTree`、`localization.ResolvePlanTaskRoute`、`localization.WriteData`、`memory:resolveContext`

## localization.ListTranslationProgress

- 级别：约束
- 文件：`modules/localization/internal/translation/create.go`
- 作用：查看各语言翻译进度

```go
func ListTranslationProgress(ctx context.Context, op OperationContext, input ListTranslationProgressInput) (ListTranslationProgressResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 可信操作上下文 | 服务边界构建，禁止浏览器自造；dataEpoch等于site-config当前active epoch |
| `input` | `ListTranslationProgressInput` | 输入 | 必须通过对应schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListTranslationProgressResult` | 结果 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. localization.manage
2. 按语言汇总完成、排队与待复核单元

**错误**

- `FORBIDDEN`：权限不足（不可重试）

- 副作用：无
- 授权：permission：localization.manage；rule：后台管理员按登记权限
- 并发：只读快照或CAS
- 幂等：读取幂等；写入按operationId
- 依赖：`localization.NormalizeLanguageTag`、`localization.ReadData`、`localization.RequireAdministrator`

## localization.BuildApplication

- 级别：约束
- 文件：`modules/localization/internal/app/wire.go`
- 作用：装配本域存储、客户端、函数路由与worker

```go
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *transport.Application, caught error)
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

1. 验证module/listen/data目录/secretRef；建立本域控制区和业务数据区；portal不虚构业务DB
2. 核对站点运行状态和数据代次，旧版维护或恢复尚未结束时禁止业务写入。
3. 按implementation登记dependencies装配HTTP/JSON/SSE客户端；绑定每个OpenAPI x-handler至本域手写函数；健康路由直接注册，未绑定的操作返回 DEPENDENCY_UNAVAILABLE
4. UI仅加载本域dist静态资源；没有AI渠道仍装配基础文档/初始化能力，不探测模型；失败逆序关闭已打开资源
5. 启动后按implementation.json backgroundTasks登记的周期运行后台函数；维护期间暂停业务循环

**错误**

- `VALIDATION` / HTTP 400：配置/缺路由绑定（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：迁移或journal校验失败（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：基础关键依赖、control区或服务身份信任锚不可用（可重试）

- 副作用：打开本域DB/文件资源、注册router和本域worker；失败资源回滚
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：装配单flight；ready前不接受业务；不共享DB或执行外域算法
- 幂等：启动重入按journal和epoch恢复，不新建paid operation
- 依赖：`localization.LoadRuntime`、`localization.AutoTranslate`、`model-gateway:readInference`、`model-gateway:lookupInference`
- 其他依赖说明：本域implementation全部x-handler；本域journal恢复函数；site-config.readRuntimeState（本域site-config读取自身权威）

## localization.BuildTranslationPrompt

- 级别：参考
- 文件：`modules/localization/internal/translation/execute.go`
- 作用：构造有界翻译请求

```go
func BuildTranslationPrompt(ctx context.Context,op OperationContext,input BuildTranslationPromptInput)(BuildTranslationPromptResult,error)
```

**输入**

无

**输出**

无

**步骤**

1. 同文档按顺序批默认1000预计输出tokens，各批尽量均衡且优先标题边界
2. 整篇原文固定prefix仅本批标签块翻译，模型窗口不足明确缩上下文
3. 前批译文+相邻译文+section title+仅本批出现terms
4. 输出blockId完整和格式标签不变。
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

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
- 其他依赖说明：2026-10-18内部算法实际字段已同步types.json；见workflows第二组，旧缺来源/重试状态不得猜测。

## localization.ExecuteTranslation

- 级别：约束
- 文件：`modules/localization/internal/translation/execute.go`
- 作用：在进程内执行一份译文并按源修订复用已完成批次

```go
func ExecuteTranslation(ctx context.Context, op OperationContext, translationID string)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播 | 取消后停止新模型调用 |
| `op` | `OperationContext` | 本域后台身份与代次 | 仅接受本域可信执行 |
| `translationID` | `Identifier` | 待执行译文标识 | 必须属于本站当前代次 |

**输出**

无

**步骤**

1. 读取固定发布修订并按稳定单元切分
2. 复用原文哈希一致的已完成译文
3. 分批调用模型并校验结构和行内属性
4. 写权威译文对象并更新任务状态，失败写入维护信箱

**错误**

- `STALE_RESULT`：源修订或人工代数已变（不可重试）
- `DEPENDENCY_UNAVAILABLE`：content或网关不可用（可重试）

- 副作用：写译文与进度；模型费用经网关
- 授权：permission：service；rule：本域后台worker以服务身份调用jobs；不接受外部请求触发
- 并发：同document/target一次一个任务；所有写入核lease与代数
- 幂等：按source/target/generation唯一
- 依赖：`localization.SplitTranslationUnits`、`localization.LatestManifest`、`localization.ReadObject`、`localization.WriteObject`、`localization.FetchPublishedSnapshot`、`localization.ResolvePlanTaskRoute`、`localization.BuildTranslationPrompt`、`localization.ValidateTranslationOutput`

## localization.ValidateTranslationOutput

- 级别：参考
- 文件：`modules/localization/internal/translation/execute.go`
- 作用：校验模型输出格式保护

```go
func ValidateTranslationOutput(ctx context.Context,op OperationContext,input ValidateTranslationOutputInput)(ValidateTranslationOutputResult,error)
```

**输入**

无

**输出**

无

**步骤**

1. blockId齐全唯一且没有未知ID
2. 编号inline标签完整有序/数量正确还原原URL及code
3. 足够长原文≥20字译文完全相同且不同语言则失败
4. 失败明确触发对半→逐块降级，最终失败用原文并后台显示。
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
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
- 依赖：`localization.NormalizeLanguageTag`
- 其他依赖说明：2026-10-18内部算法实际字段已同步types.json；见workflows第二组，旧缺来源/重试状态不得猜测。

## localization.CheckPublication

- 级别：参考
- 文件：`modules/localization/internal/runtime/clients.go`
- 作用：本域参考支持 CheckPublication；精确输入输出见实际Go签名。

```go
func CheckPublication(ctx context.Context, op OperationContext, document gen.PublishedRevisionRef, expectedVisibility *int) (int, error)
```

**输入**

无

**输出**

无

**步骤**

1. 按已固定源/目标身份完成本域文本模板、只读投影或版本化HTTP适配；不触发模型或改变保护事实。

**错误**

- `VALIDATION`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `CONFLICT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `VERSION_MISMATCH`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `STALE_RESULT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `FORBIDDEN`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `NOT_FOUND`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTERNAL`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `BUDGET_EXCEEDED`：按来源/水位/预算或私有IO边界失败关闭（不可重试）

- 副作用：无
- 授权：信任已核入口；人工主体、源服务来源与游标稳定身份按所属用例绑定。
- 并发：固定快照；外部IO后复核水位；未知或变化整次失败，不拼装部分成功。
- 幂等：确定性源模板或只读版本投影，不创建独立收费操作。
- 依赖：无

## localization.FetchCurrentPublishedSnapshot

- 级别：参考
- 文件：`modules/localization/internal/runtime/clients.go`
- 作用：本域参考支持 FetchCurrentPublishedSnapshot；精确输入输出见实际Go签名。

```go
func FetchCurrentPublishedSnapshot(ctx context.Context, op OperationContext, documentID string) (PublishedSnapshot, error)
```

**输入**

无

**输出**

无

**步骤**

1. 按已固定源/目标身份完成本域文本模板、只读投影或版本化HTTP适配；不触发模型或改变保护事实。

**错误**

- `VALIDATION`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `CONFLICT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `VERSION_MISMATCH`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `STALE_RESULT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `FORBIDDEN`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `NOT_FOUND`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTERNAL`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `BUDGET_EXCEEDED`：按来源/水位/预算或私有IO边界失败关闭（不可重试）

- 副作用：无
- 授权：信任已核入口；人工主体、源服务来源与游标稳定身份按所属用例绑定。
- 并发：固定快照；外部IO后复核水位；未知或变化整次失败，不拼装部分成功。
- 幂等：确定性源模板或只读版本投影，不创建独立收费操作。
- 依赖：无

## localization.FetchPublishedSnapshot

- 级别：参考
- 文件：`modules/localization/internal/runtime/clients.go`
- 作用：本域参考支持 FetchPublishedSnapshot；精确输入输出见实际Go签名。

```go
func FetchPublishedSnapshot(ctx context.Context, op OperationContext, document gen.PublishedRevisionRef) (PublishedSnapshot, error)
```

**输入**

无

**输出**

无

**步骤**

1. 按已固定源/目标身份完成本域文本模板、只读投影或版本化HTTP适配；不触发模型或改变保护事实。

**错误**

- `VALIDATION`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `CONFLICT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `VERSION_MISMATCH`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `STALE_RESULT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `FORBIDDEN`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `NOT_FOUND`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTERNAL`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `BUDGET_EXCEEDED`：按来源/水位/预算或私有IO边界失败关闭（不可重试）

- 副作用：无
- 授权：信任已核入口；人工主体、源服务来源与游标稳定身份按所属用例绑定。
- 并发：固定快照；外部IO后复核水位；未知或变化整次失败，不拼装部分成功。
- 幂等：确定性源模板或只读版本投影，不创建独立收费操作。
- 依赖：无

## localization.ReadPublicTree

- 级别：参考
- 文件：`modules/localization/internal/runtime/clients.go`
- 作用：读取content公开树并固定完整文档引用集合。

```go
func ReadPublicTree(ctx context.Context, op OperationContext) (PublicTreeSnapshot, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止 | 按实际Go签名与所属调用链边界使用 |
| `op` | `OperationContext` | 可信操作上下文 | 按实际Go签名与所属调用链边界使用 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PublicTreeSnapshot` | 公开树快照 | 成功返回值必须与实际持久快照一致 |
| `error` | `error` | 失败时结果无效 | 使用登记公共错误码 |

**步骤**

1. 纯服务调用并校验生产方schema
2. treeRevision非负、documentId唯一且引用同代

**错误**

- `VALIDATION`：按本函数私有边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：固定快照、引用或回执损坏（不可重试）
- `INTERNAL`：本域私有IO失败（不可重试）

- 副作用：无
- 授权：仅由已核本域入口或其登记调用方在可信OperationContext内调用。
- 并发：复用调用方事务/固定快照；持久CAS或幂等由所属用例落实。
- 幂等：沿所属计划planId、完整输入hash及显式幂等键重放。
- 依赖：无

## localization.ResolvePlanTaskRoute

- 级别：参考
- 文件：`modules/localization/internal/runtime/clients.go`
- 作用：免费读取当前eligible主候选。

```go
func ResolvePlanTaskRoute(ctx context.Context, op OperationContext, taskID string) (PlanTaskRoute, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止 | 按实际Go签名与所属调用链边界使用 |
| `op` | `OperationContext` | 可信操作上下文 | 按实际Go签名与所属调用链边界使用 |
| `taskID` | `string` | AI任务ID | 按实际Go签名与所属调用链边界使用 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PlanTaskRoute` | 主候选快照 | 成功返回值必须与实际持久快照一致 |
| `error` | `error` | 失败时结果无效 | 使用登记公共错误码 |

**步骤**

1. 使用localization纯服务scope
2. 核对task/costClass/profile/routeVersion及主模型快照

**错误**

- `VALIDATION`：按本函数私有边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：固定快照、引用或回执损坏（不可重试）
- `INTERNAL`：本域私有IO失败（不可重试）

- 副作用：无
- 授权：仅由已核本域入口或其登记调用方在可信OperationContext内调用。
- 并发：复用调用方事务/固定快照；持久CAS或幂等由所属用例落实。
- 幂等：沿所属计划planId、完整输入hash及显式幂等键重放。
- 依赖：无

## localization.DeleteGlossaryTerm

- 级别：约束
- 文件：`modules/localization/internal/glossary/glossary.go`
- 作用：删除术语规则

```go
func DeleteGlossaryTerm(ctx context.Context, op OperationContext, input DeleteGlossaryTermInput) (DeleteGlossaryTermResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `DeleteGlossaryTermInput` | 封闭业务输入；逐字段见types $defs/DeleteGlossaryTermInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `DeleteGlossaryTermResult` | 成功结果；逐字段见types $defs/DeleteGlossaryTermResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 校验权限
2. CAS软删除
3. generation++
4. 发布受影响范围
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `NOT_FOUND` / HTTP 404：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：软删除保留审核记录
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.RequireAdministrator`、`localization.WriteData`

## localization.ListGlossary

- 级别：约束
- 文件：`modules/localization/internal/glossary/glossary.go`
- 作用：管理术语列表

```go
func ListGlossary(ctx context.Context, op OperationContext, input ListGlossaryInput) (ListGlossaryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ListGlossaryInput` | 封闭业务输入；逐字段见types $defs/ListGlossaryInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListGlossaryResult` | 成功结果；逐字段见types $defs/ListGlossaryResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 权限检查
2. 按termId稳定分页
3. 固定首屏generation到游标
4. generation改变提示重新查询
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.NormalizeLanguageTag`、`localization.ReadData`、`localization.RequireAdministrator`

## localization.PutGlossaryTerm

- 级别：约束
- 文件：`modules/localization/internal/glossary/glossary.go`
- 作用：人工维护术语

```go
func PutGlossaryTerm(ctx context.Context, op OperationContext, input PutGlossaryTermInput) (PutGlossaryTermResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `PutGlossaryTermInput` | 封闭业务输入；逐字段见types $defs/PutGlossaryTermInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PutGlossaryTermResult` | 成功结果；逐字段见types $defs/PutGlossaryTermResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. BCP47和长度校验
2. 同scope原词唯一
3. CAS并generation++
4. 事件使受影响机翻stale不改protected单元
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VALIDATION` / HTTP 400：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `CONFLICT` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写glossary及glossary.changed
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.RequireAdministrator`、`localization.WriteData`

## localization.RollbackAutomaticGlossaryBatch

- 级别：约束
- 文件：`modules/localization/internal/glossary/glossary.go`
- 作用：整批撤销自动术语

```go
func RollbackAutomaticGlossaryBatch(ctx context.Context, op OperationContext, input RollbackAutomaticGlossaryBatchInput) (RollbackAutomaticGlossaryBatchResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `RollbackAutomaticGlossaryBatchInput` | 封闭业务输入；逐字段见types $defs/RollbackAutomaticGlossaryBatchInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RollbackAutomaticGlossaryBatchResult` | 成功结果；逐字段见types $defs/RollbackAutomaticGlossaryBatchResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. localization.manage
2. CAS generation
3. 仅删除source=auto且仍该batch，已转manual绝不删
4. generation++并失效受影响机翻
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：术语批次撤销及事件
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.RequireAdministrator`、`localization.WriteData`

## localization.EditTranslationUnit

- 级别：约束
- 文件：`modules/localization/internal/translation/editing.go`
- 作用：人工编辑并自动保护

```go
func EditTranslationUnit(ctx context.Context, op OperationContext, input EditTranslationUnitInput) (EditTranslationUnitResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `EditTranslationUnitInput` | 封闭业务输入；逐字段见types $defs/EditTranslationUnitInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `EditTranslationUnitResult` | 成功结果；逐字段见types $defs/EditTranslationUnitResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 权限和插值校验
2. 单元CAS
3. origin=human protected=true humanGeneration++
4. 取消旧待写批次
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写人工内容与generation事件
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.ReadObject`、`localization.RequireAdministrator`、`localization.WriteData`、`localization.WriteObject`

## localization.LatestManifest

- 级别：参考
- 文件：`modules/localization/internal/translation/editing.go`
- 作用：本域参考支持 LatestManifest；精确输入输出见实际Go签名。

```go
func LatestManifest(ctx context.Context,tx *sql.Tx,op OperationContext,document,target string,completedOnly bool)(manifestWatermark,bool,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按已固定源/目标身份完成本域文本模板、只读投影或版本化HTTP适配；不触发模型或改变保护事实。

**错误**

- `VALIDATION`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `CONFLICT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `VERSION_MISMATCH`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `STALE_RESULT`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `FORBIDDEN`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `NOT_FOUND`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `INTERNAL`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按来源/水位/预算或私有IO边界失败关闭（不可重试）
- `BUDGET_EXCEEDED`：按来源/水位/预算或私有IO边界失败关闭（不可重试）

- 副作用：无
- 授权：信任已核入口；人工主体、源服务来源与游标稳定身份按所属用例绑定。
- 并发：固定快照；外部IO后复核水位；未知或变化整次失败，不拼装部分成功。
- 幂等：确定性源模板或只读版本投影，不创建独立收费操作。
- 依赖：无

## localization.ReadTranslation

- 级别：约束
- 文件：`modules/localization/internal/translation/editing.go`
- 作用：公开读取当前译文

```go
func ReadTranslation(ctx context.Context, op OperationContext, input ReadTranslationInput) (ReadTranslationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ReadTranslationInput` | 封闭业务输入；逐字段见types $defs/ReadTranslationInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadTranslationResult` | 成功结果；逐字段见types $defs/ReadTranslationResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. enabled语言和content当前公开源验证
2. 按当前blockId匹配，新译文未就绪显示上一generation译文但标对应源hash
3. 新块无译文显示原文且partial顶栏目标语言提示
4. 人工源变保留译文review，撤回文档全部禁止交付。
5. 返回兼容可选body与bodyHash：完整还原目标树绑定当前source publication/targetLanguage/generation，canonical目标hash另算，目标正文≤16MiB；返回前二次核content visibility及本地manifest/glossary。
6. 人工/保护旧字段按最深真实blockId/rowId/cellId/itemId/columnId、节点类型与节点内部text/alt路径对应；只在固定/可译段形状一致时复用真实旧译值并重编号，固定URL/code取当前源。新增真实子节点原文partial/review并继承父保护，投影不改旧权威对象。归属/段形状无法证明或保护块只能source-only时失败关闭DEPENDENCY_UNAVAILABLE，不以原文冒充旧人工译文。
7. 即时fallback及新投影没有独立权威unit时省略fileRef，不写null或借用旧父对象作证明；持久化单元返回真实fileRef。body/bodyHash绑定本次精确source/target generation。
8. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
9. 公开units最多10000，与完整content树稳定节点上限及拆分一致；completed仅计无原文回退的实际单元，不超过total；partial为存在原文回退，review不等于fallback。
10. 同一稳定anchor内无ID inline字段/数组结构变化或全部可译slot消失时失败关闭，禁止content/0/text误匹配新插入文本。

**错误**

- `STALE_RESULT` / HTTP 409：（不可重试）
- `CONFLICT` / HTTP 409：（不可重试）
- `NOT_FOUND` / HTTP 404：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（不可重试）
- `BUDGET_EXCEEDED` / HTTP 409：（不可重试）
- `INTEGRITY_ERROR` / HTTP 500：（不可重试）

- 副作用：只读不隐式启动翻译
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`content:validatePublications`、`localization.SplitTranslationUnits`、`localization.ReadData`、`localization.ReadObject`、`localization.LatestManifest`、`localization.FetchPublishedSnapshot`、`localization.CheckPublication`

## localization.SetUnitProtection

- 级别：约束
- 文件：`modules/localization/internal/translation/editing.go`
- 作用：显式启停人工保护

```go
func SetUnitProtection(ctx context.Context, op OperationContext, input SetUnitProtectionInput) (SetUnitProtectionResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `SetUnitProtectionInput` | 封闭业务输入；逐字段见types $defs/SetUnitProtectionInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `SetUnitProtectionResult` | 成功结果；逐字段见types $defs/SetUnitProtectionResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 只能人工授权
2. CAS单元
3. humanGeneration++
4. 不自动重翻或覆盖现有文本
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写保护和审核日志
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.ReadObject`、`localization.RequireAdministrator`、`localization.WriteData`、`localization.WriteObject`

## localization.Health

- 级别：约束
- 文件：`modules/localization/internal/transport/server.go`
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

1. 仅读本进程lifecycle与HTTP循环是否存活；不查询远程依赖/模型/数据库
2. 存活且未closed返回200 HealthStatus；closed或server不可用返回503；不泄漏路径、端点或secret

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：进程已closed或服务循环不可用（可重试）

- 副作用：无
- 授权：permission：anonymous；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：无锁或原子读取lifecycle；不进行外部调用
- 幂等：GET只读重复安全
- 依赖：无

## localization.Ready

- 级别：约束
- 文件：`modules/localization/internal/transport/server.go`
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

1. 确认配置/本域schema/journal/control区与服务身份信任锚完整并在lifecycle ready或维护控制ready；返回当前active数据代次与本域恢复回执状态
2. 已初始化时核activeDataEpoch等于runtime目标代次；关键运行权威不可达或旧epoch返回503；site-config本域读取自身权威
3. 未初始化可仅带初始化能力ready，activeDataEpoch=null；无AI渠道不使基础内容能力失败，能力缺项显式呈现

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：关键依赖/本域journal未恢复/epoch未匹配（可重试）

- 副作用：无
- 授权：permission：anonymous；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：有界只读快照；依赖请求总deadline1500ms，禁止模型探测
- 幂等：GET只读重复安全
- 依赖：无
- 其他依赖说明：site-config.readRuntimeState（site-config本域自身读取）

## localization.ListLanguages

- 级别：约束
- 文件：`modules/localization/internal/language/config.go`
- 作用：读取语言列表

```go
func ListLanguages(ctx context.Context, op OperationContext, input ListLanguagesInput) (ListLanguagesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ListLanguagesInput` | 封闭业务输入；逐字段见types $defs/ListLanguagesInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListLanguagesResult` | 成功结果；逐字段见types $defs/ListLanguagesResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 公共只启用语言
2. includeDisabled需localization.manage
3. 默认语言先其余tag排序
4. 禁止返回模型密钥
5. 读取前核op.dataEpoch等于site-config当前active epoch和本域水位；维护阶段或local_barrier非released拒绝。public-site纯服务仅允许includeDisabled=false；站点缺失或为system时失败关闭，不自报未签名站点
6. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
7. HTTP includeDisabled query默认false；public-site已验证纯服务仅允许false只读，管理员仍需原语言管理权限，未知状态503，不把缺译当语言未启用

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）

- 副作用：无
- 授权：权限 anonymous；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：无

## localization.NormalizeLanguageTag

- 级别：参考
- 文件：`modules/localization/internal/language/config.go`
- 作用：规范语言标识

```go
func NormalizeLanguageTag(ctx context.Context,op OperationContext,input NormalizeLanguageTagInput)(NormalizeLanguageTagResult,error)
```

**输入**

无

**输出**

无

**步骤**

1. 拒空、长度>35和下划线；使用已批准x/text/language解析BCP47，拒解析错误
2. 返回标准大小写/脚本/私用规范表示，规范结果仍限35字节
3. 方向按规范主子标签ar/he/fa/ur为rtl其余ltr；配置展示原文不改写

**错误**

- `VALIDATION` / HTTP 400：（不可重试）
- `UNSUPPORTED_SCHEMA` / HTTP 422：（不可重试）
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

## localization.PutLanguage

- 级别：约束
- 文件：`modules/localization/internal/language/config.go`
- 作用：更新语言启用配置

```go
func PutLanguage(ctx context.Context, op OperationContext, input PutLanguageInput) (PutLanguageResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `PutLanguageInput` | 封闭业务输入；逐字段见types $defs/PutLanguageInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PutLanguageResult` | 成功结果；逐字段见types $defs/PutLanguageResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 拒绝空标签与长度>35；不改写大小写、脚本或私用段。第一个连字符前的原文与ar/he/fa/ur逐字相同则方向必须为rtl，其余标签必须为ltr
2. 使用NormalizeLanguageTag校验但保持原文展示/存储；拒另一原文键代表同一规范语言。HTTP平台入口即时核权限，内部只落实admin特殊主体要求。
3. profile只核标识声明，不探测模型，不调用档位目录
4. 创建语言时自动启用，非基准语言默认开启自动翻译；更新时基准语言不能停用
5. 按expectedVersion做CAS保存；同事务写7天原回执与localization.language.changed，不创建翻译任务
6. 写入前核op.dataEpoch等于site-config当前active epoch和本域runtime_meta水位；local_barrier非released拒绝。缺少已核本站失败关闭，不用system代替
7. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VALIDATION` / HTTP 400：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `CONFLICT` / HTTP 409：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）

- 副作用：语言配置事件；不直接发翻译任务
- 授权：权限 localization.languages；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.NormalizeLanguageTag`、`localization.WriteData`

## localization.PutLanguageSuggestionPolicy

- 级别：约束
- 文件：`modules/localization/internal/language/config.go`
- 作用：当前管理员明确启停，expectedVersion CAS与七天原回执同事务。

```go
func PutLanguageSuggestionPolicy(ctx context.Context, op OperationContext, input PutLanguageSuggestionPolicyInput) (LanguageSuggestionPolicy, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `PutLanguageSuggestionPolicyInput` | 封闭业务输入；逐字段见types $defs/ListLanguagesInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `LanguageSuggestionPolicy` | 成功结果；逐字段见types $defs/ListLanguagesResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 当前管理员明确启停，expectedVersion CAS与七天原回执同事务。
2. 每个变更生成新approvalId与固定site/epoch/approvedAt，记录真实approvedBy/permissionRevision/root；原批准行只追加，当前指针CAS更新。
3. 停用或恢复新dataEpoch后旧批准不再有效；不自动开通、不创建模型或费用任务。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）

- 副作用：本域批准历史与当前开关CAS、幂等回执同事务
- 授权：permission：localization.manage；rule：管理员操作只portal当前localization.manage；批准只model-gateway纯服务，不能接受访客自报开关。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.RequireAdministrator`、`localization.WriteData`

## localization.ReadLanguageSuggestionApproval

- 级别：约束
- 文件：`modules/localization/internal/language/config.go`
- 作用：仅model-gateway纯服务读取当前同site/epoch的精确approvalId，旧版本/未知404，返回真实enabled/version/approvedAt，供新attempt失败关闭。

```go
func ReadLanguageSuggestionApproval(ctx context.Context, op OperationContext, input ReadLanguageSuggestionApprovalInput) (ReadLanguageSuggestionApprovalResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ReadLanguageSuggestionApprovalInput` | 封闭业务输入；逐字段见types $defs/ListLanguagesInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadLanguageSuggestionApprovalResult` | 成功结果；逐字段见types $defs/ListLanguagesResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 仅model-gateway纯服务读取当前同site/epoch的精确approvalId，旧版本/未知404，返回真实enabled/version/approvedAt，供新attempt失败关闭。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `NOT_FOUND` / HTTP 404：（不可重试）

- 副作用：无
- 授权：permission：service；rule：管理员操作只portal当前localization.manage；批准只model-gateway纯服务，不能接受访客自报开关。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.ReadData`

## localization.ReadLanguageSuggestionPolicy

- 级别：约束
- 文件：`modules/localization/internal/language/config.go`
- 作用：当前管理员读取本域同site/epoch持久付费建议开关，无配置明确disabled/version0，不造批准ID。

```go
func ReadLanguageSuggestionPolicy(ctx context.Context, op OperationContext, input ReadLanguageSuggestionPolicyInput) (LanguageSuggestionPolicy, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ReadLanguageSuggestionPolicyInput` | 封闭业务输入；逐字段见types $defs/ListLanguagesInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `LanguageSuggestionPolicy` | 成功结果；逐字段见types $defs/ListLanguagesResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 当前管理员读取本域同site/epoch持久付费建议开关，无配置明确disabled/version0，不造批准ID。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）

- 副作用：无
- 授权：permission：localization.manage；rule：管理员操作只portal当前localization.manage；批准只model-gateway纯服务，不能接受访客自报开关。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.ReadData`、`localization.RequireAdministrator`

## localization.SetLanguageEnabled

- 级别：约束
- 文件：`modules/localization/internal/language/config.go`
- 作用：启停公开语言

```go
func SetLanguageEnabled(ctx context.Context, op OperationContext, input SetLanguageEnabledInput) (SetLanguageEnabledResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `SetLanguageEnabledInput` | 封闭业务输入；逐字段见types $defs/SetLanguageEnabledInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `SetLanguageEnabledResult` | 成功结果；逐字段见types $defs/SetLanguageEnabledResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 默认语言停用拒绝
2. enabled保存状态
3. disabled只把本域该语言queued/running/review任务标为cancelled；不删除人工译文，不调用模型
4. 保留人工译文历史
5. 同事务写7天原回执与localization.language.changed；核代次水位和local_barrier，缺少已核本站失败关闭
6. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
7. 启用后automatic决定是否参与自动翻译

**错误**

- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `CONFLICT` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（可重试）

- 副作用：配置变化事件；本域未完成任务改为cancelled；不删除人工文本，不调用jobs
- 授权：权限 localization.languages；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.WriteData`

## localization.ListTranslationTitles

- 级别：约束
- 文件：`modules/localization/internal/translation/split.go`
- 作用：列出某语言各文档已完成译文的标题，供公开站点在导航与面包屑里显示译文标题

```go
func ListTranslationTitles(ctx context.Context, op OperationContext, input ListTranslationTitlesInput) (ListTranslationTitlesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 可信操作上下文 | 服务边界构建，禁止浏览器自造；dataEpoch等于site-config当前active epoch |
| `input` | `ListTranslationTitlesInput` | 输入 | 必须通过对应schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListTranslationTitlesResult` | 结果 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. 仅公开站点服务可读
2. 按文档取该语言最新就绪译文对象的标题

**错误**

- `FORBIDDEN`：调用方不是公开站点服务（不可重试）

- 副作用：无
- 授权：permission：service；rule：仅 public-site 服务身份
- 并发：只读快照或CAS
- 幂等：读取幂等；写入按operationId
- 依赖：`localization.ReadData`

## localization.ReadTranslationUnits

- 级别：约束
- 文件：`modules/localization/internal/translation/split.go`
- 作用：按块对齐读取原文与译文供对照编辑

```go
func ReadTranslationUnits(ctx context.Context, op OperationContext, input ReadTranslationUnitsInput) (ReadTranslationUnitsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 可信操作上下文 | 服务边界构建，禁止浏览器自造；dataEpoch等于site-config当前active epoch |
| `input` | `ReadTranslationUnitsInput` | 输入 | 必须通过对应schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadTranslationUnitsResult` | 结果 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. localization.manage
2. 经content:readPublishedRevision读取当前源块，与本域译文按blockId对齐
3. 标注人工保护与需复核单元；编辑经EditTranslationUnit提交
4. 平台签名keyset游标固定稳定actor/site/epoch/current source/target generation/glossary/limit，10分钟独立到期，不绑定变化的proof ExpiresAt；远程IO后精确水位复核，未知/变化STALE_RESULT。

**错误**

- `FORBIDDEN`：权限不足（不可重试）

- 副作用：无
- 授权：permission：localization.manage；rule：后台管理员按登记权限
- 并发：只读快照或CAS
- 幂等：读取幂等；写入按operationId
- 依赖：`content:readPublishedRevision`、`localization.SplitTranslationUnits`、`localization.ReadData`、`localization.RequireAdministrator`、`localization.ReadObject`、`localization.FetchCurrentPublishedSnapshot`、`localization.CheckPublication`

## localization.SplitTranslationUnits

- 级别：参考
- 文件：`modules/localization/internal/translation/split.go`
- 作用：确定性切分翻译单元

```go
func SplitTranslationUnits(ctx context.Context,op OperationContext,input SplitTranslationUnitsInput)(SplitTranslationUnitsResult,error)
```

**输入**

无

**输出**

无

**步骤**

1. 输入来自严格生产方响应或本域已核hash对象；不重复结构schema。保留16MiB完整源，单元65536字符，超大table只按真实rowId拆并保parentBlockId，其他超大块source-only+fallbackBlockIds，不编造ID。
2. 沿用content稳定blockId与完整块树
3. inline粗体/链接/代码转编号标签，URL/code值保留在本服务不发模型
4. code块/公式/嵌入不翻译但image alt/caption翻译
5. 单块超预算仅table按行拆并保留父blockId，最终还原树。
6. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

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
- 依赖：`localization.NormalizeLanguageTag`

## localization.LoadRuntime

- 级别：参考
- 文件：`modules/localization/internal/runtime/bootstrap.go`
- 作用：启动本地化服务

```go
func LoadRuntime(ctx context.Context, op OperationContext, input LoadRuntimeInput) (LoadRuntimeResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `LoadRuntimeInput` | 封闭业务输入；逐字段见types $defs/LoadRuntimeInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `LoadRuntimeResult` | 成功结果；逐字段见types $defs/LoadRuntimeResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 检查语言字典schema
2. 校验默认语言唯一
3. 加载术语代数
4. 注册旧租约恢复
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数30000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VALIDATION` / HTTP 400：（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：打开私有存储不自动翻译
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数30000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：无

## localization.PutInterfaceString

- 级别：约束
- 文件：`modules/localization/internal/interface/interface.go`
- 作用：人工编辑界面文本

```go
func PutInterfaceString(ctx context.Context, op OperationContext, input PutInterfaceStringInput) (PutInterfaceStringResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `PutInterfaceStringInput` | 封闭业务输入；逐字段见types $defs/PutInterfaceStringInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PutInterfaceStringResult` | 成功结果；逐字段见types $defs/PutInterfaceStringResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 校验固定key/placeholder
2. CAS
3. origin=human protected=true
4. 更新catalog generation与事件
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写UI字典不重编译业务JS
- 授权：权限 localization.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.RequireAdministrator`、`localization.WriteData`

## localization.ReadInterfaceCatalog

- 级别：约束
- 文件：`modules/localization/internal/interface/interface.go`
- 作用：读取运行界面字典

```go
func ReadInterfaceCatalog(ctx context.Context, op OperationContext, input ReadInterfaceCatalogInput) (ReadInterfaceCatalogResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ReadInterfaceCatalogInput` | 封闭业务输入；逐字段见types $defs/ReadInterfaceCatalogInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadInterfaceCatalogResult` | 成功结果；逐字段见types $defs/ReadInterfaceCatalogResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. language启用
2. 按key合并目标与默认builtin
3. 插值缺失视INTEGRITY
4. 版本相同返回空strings/notModified
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `CONFLICT` / HTTP 409：（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 anonymous；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`localization.ReadData`

## localization.RequestInterfaceTranslation

- 级别：约束
- 文件：`modules/localization/internal/interface/interface.go`
- 作用：手动补译界面字符串缺项

```go
func RequestInterfaceTranslation(ctx context.Context, op OperationContext, input RequestInterfaceTranslationInput) (RequestInterfaceTranslationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 可信操作上下文 | 服务边界构建，禁止浏览器自造；dataEpoch等于site-config当前active epoch |
| `input` | `RequestInterfaceTranslationInput` | 输入 | 必须通过对应schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RequestInterfaceTranslationResult` | 结果 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. localization.manage权限且语言已启用、localization.ui档位已配置
2. 创建localization.ui任务（按language/catalog generation去重）

**错误**

- `UNSUPPORTED_CAPABILITY`：未配置翻译模型（不可重试）
- `VALIDATION`：语言未启用（不可重试）

- 副作用：创建翻译任务
- 授权：permission：localization.manage；rule：翻译管理员
- 并发：同语言同generation一个任务
- 幂等：去重键language+generation
- 依赖：`jobs:createJob`

## localization.ReadData

- 级别：参考
- 文件：`modules/localization/internal/language/guard.go`
- 作用：本域参考支持 ReadData；精确输入输出以实际Go签名为准。

```go
func ReadData(ctx context.Context,op OperationContext,read func(*sql.Tx)error)error
```

**输入**

无

**输出**

无

**步骤**

1. 复用本域现有事务、原回执、代数及固定快照，不修改外域私有数据；错误仅使用安全ID与状态。

**错误**

- `VALIDATION`：按用例边界或私有IO失败关闭（不可重试）
- `CONFLICT`：按用例边界或私有IO失败关闭（不可重试）
- `VERSION_MISMATCH`：按用例边界或私有IO失败关闭（不可重试）
- `INTEGRITY_ERROR`：按用例边界或私有IO失败关闭（不可重试）
- `FORBIDDEN`：按用例边界或私有IO失败关闭（不可重试）
- `NOT_FOUND`：按用例边界或私有IO失败关闭（不可重试）
- `INTERNAL`：按用例边界或私有IO失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按用例边界或私有IO失败关闭（不可重试）

- 副作用：无
- 授权：功能权限由平台入口建立，内部仅落实本函数人工主体与命令来源特有规则。
- 并发：固定调用方事务/快照；失败回滚。
- 幂等：沿用所属用例原回执或不可变输入，不创建独立付费操作。
- 依赖：无

## localization.RequireAdministrator

- 级别：参考
- 文件：`modules/localization/internal/language/guard.go`
- 作用：本域参考支持 RequireAdministrator；精确输入输出以实际Go签名为准。

```go
func RequireAdministrator(op OperationContext)error
```

**输入**

无

**输出**

无

**步骤**

1. 复用本域现有事务、原回执、代数及固定快照，不修改外域私有数据；错误仅使用安全ID与状态。

**错误**

- `VALIDATION`：按用例边界或私有IO失败关闭（不可重试）
- `CONFLICT`：按用例边界或私有IO失败关闭（不可重试）
- `VERSION_MISMATCH`：按用例边界或私有IO失败关闭（不可重试）
- `INTEGRITY_ERROR`：按用例边界或私有IO失败关闭（不可重试）
- `FORBIDDEN`：按用例边界或私有IO失败关闭（不可重试）
- `NOT_FOUND`：按用例边界或私有IO失败关闭（不可重试）
- `INTERNAL`：按用例边界或私有IO失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按用例边界或私有IO失败关闭（不可重试）

- 副作用：无
- 授权：功能权限由平台入口建立，内部仅落实本函数人工主体与命令来源特有规则。
- 并发：固定调用方事务/快照；失败回滚。
- 幂等：沿用所属用例原回执或不可变输入，不创建独立付费操作。
- 依赖：无

## localization.WriteData

- 级别：参考
- 文件：`modules/localization/internal/language/guard.go`
- 作用：在本域代次和已释放屏障下执行内部写事务。

```go
func WriteData(ctx context.Context, op OperationContext, write TxWriter) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止 | 按实际Go签名与所属调用链边界使用 |
| `op` | `OperationContext` | 可信操作上下文 | 按实际Go签名与所属调用链边界使用 |
| `write` | `TxWriter` | 事务写回调 | 按实际Go签名与所属调用链边界使用 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `error` | `error` | 失败时结果无效 | 使用登记公共错误码 |

**步骤**

1. 打开语言事务并核屏障
2. 回调成功后提交，失败整体回滚

**错误**

- `VALIDATION`：按本函数私有边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：固定快照、引用或回执损坏（不可重试）
- `INTERNAL`：本域私有IO失败（不可重试）

- 副作用：无
- 授权：仅由已核本域入口或其登记调用方在可信OperationContext内调用。
- 并发：复用调用方事务/固定快照；持久CAS或幂等由所属用例落实。
- 幂等：沿所属计划planId、完整输入hash及显式幂等键重放。
- 依赖：无

## localization.ReadObject

- 级别：参考
- 文件：`modules/localization/internal/translation/store.go`
- 作用：本域参考支持 ReadObject；精确输入输出以实际Go签名为准。

```go
func ReadObject(ctx context.Context,tx *sql.Tx,op OperationContext,id string)(TranslationObject,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按已固定来源和调用方事务处理本域正文/元数据或纯算法；保留公开错误，不创建隐式模型调用。

**错误**

- `VALIDATION`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `CONFLICT`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `VERSION_MISMATCH`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `FORBIDDEN`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `NOT_FOUND`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `INTERNAL`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）

- 副作用：无
- 授权：信任已核入口，特殊人工保护/任务记忆/模型费用及来源约束由所属用例执行。
- 并发：复用固定快照/事务；权威文件先落盘、元数据CAS后激活，失败回滚；取消由ctx传IO。
- 幂等：本域原回执、代数或不可变引用；不自动创建收费重算。
- 依赖：无

## localization.WriteObject

- 级别：参考
- 文件：`modules/localization/internal/translation/store.go`
- 作用：本域参考支持 WriteObject；精确输入输出以实际Go签名为准。

```go
func WriteObject(ctx context.Context,tx *sql.Tx,op OperationContext,object TranslationObject,previousGeneration int)(TranslationObject,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按已固定来源和调用方事务处理本域正文/元数据或纯算法；保留公开错误，不创建隐式模型调用。

**错误**

- `VALIDATION`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `CONFLICT`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `VERSION_MISMATCH`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `INTEGRITY_ERROR`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `FORBIDDEN`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `NOT_FOUND`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `INTERNAL`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）
- `DEPENDENCY_UNAVAILABLE`：按本用例来源、CAS或私有IO边界失败关闭（不可重试）

- 副作用：无
- 授权：信任已核入口，特殊人工保护/任务记忆/模型费用及来源约束由所属用例执行。
- 并发：复用固定快照/事务；权威文件先落盘、元数据CAS后激活，失败回滚；取消由ctx传IO。
- 幂等：本域原回执、代数或不可变引用；不自动创建收费重算。
- 依赖：`localization.SplitTranslationUnits`

## localization.SaveLanguagePreference

- 级别：约束
- 文件：`modules/localization/internal/suggestion/preference.go`
- 作用：保存显式访客语言偏好

```go
func SaveLanguagePreference(ctx context.Context, op OperationContext, input SaveLanguagePreferenceInput) (SaveLanguagePreferenceResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `SaveLanguagePreferenceInput` | 封闭业务输入；逐字段见types $defs/SaveLanguagePreferenceInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `SaveLanguagePreferenceResult` | 成功结果；逐字段见types $defs/SaveLanguagePreferenceResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 核对可信actor.kind=visitor且subjectId等于visitorSubject；不接受服务身份代写任意伪名。
2. 在当前dataEpoch/屏障与本地事务内核对目标语言已启用，按BCP47规范标签保存，不改写语言配置显示原文。
3. 保存expiresAt=首次成功事务时刻+30天；幂等重放返回原值/原到期时刻，不读取或持久化国家、时区、浏览器列表、IP或浏览轨迹。
4. 偏好与七天同主体/函数/幂等键回执同事务写入；未知/禁用语言VALIDATION，SQL故障回滚。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `CONFLICT` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：（不可重试）
- `INTEGRITY_ERROR` / HTTP 500：（不可重试）

- 副作用：写偏好
- 授权：权限 anonymous；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：无

## localization.SuggestLanguage

- 级别：约束
- 文件：`modules/localization/internal/suggestion/select.go`
- 作用：给访客语言建议

```go
func SuggestLanguage(ctx context.Context, op OperationContext, input SuggestLanguageInput) (SuggestLanguageResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `SuggestLanguageInput` | 封闭业务输入；逐字段见types $defs/SuggestLanguageInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `SuggestLanguageResult` | 成功结果；逐字段见types $defs/SuggestLanguageResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. explicitPreference或previouslyRejected返回none
2. key=browserLanguages/timeZone/country+enabledLanguageGeneration缓存
3. miss根task localization.suggest使用fast最多500output token且总5秒，timeout规则fallback
4. confidence≥0.8且建议语言不同才提示，不存IP。
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `VALIDATION` / HTTP 400：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无存储、无模型、无强制跳转
- 授权：权限 anonymous；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：无

## localization.main

- 级别：约束
- 文件：`modules/localization/cmd/localization/main.go`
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
- 依赖：`localization.BuildApplication`
