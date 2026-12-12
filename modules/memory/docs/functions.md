# memory 函数合同

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改；先改合同再重新生成。类型字段见 [types.json](../contracts/types.json)，公共类型见 [common.schema.json](../../../contracts/common.schema.json)。

共 43 个函数：约束 13 个，参考 30 个。约束函数（HTTP 处理、事件转发/订阅/处理、任务执行与启动入口）按合同的名称、签名和行为实现；参考函数是建议拆分，实现时可增删改名，模块交付时同步合同。

实现尺度见 [ADR0006](../../../docs/adr/0006-implementation-scope.md)：各函数输入输出的通用约束句、错误表中的通用错误码与步骤末尾的通用句（schema、截止与取消、dataEpoch 与屏障）是调用链整体保证，由入口与 libs/platform 一次满足，不在每个函数重复实现；只实现函数特有的步骤与授权规则。默认不写测试。

## memory.LoadRuntime

- 级别：参考
- 文件：`modules/memory/internal/runtime/bootstrap.go`
- 作用：启动记忆服务

```go
func LoadRuntime(ctx context.Context, dataDirectory string, dataEpoch platform.Identifier) (*Store, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 启动取消与截止 | 不可为空。 |
| `dataDirectory` | `string` | 本域绝对数据目录 | 由启动配置提供。 |
| `dataEpoch` | `platform.Identifier` | 当前站点数据代次 | 必须与已打开运行权威一致。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `store` | `*runtime.Store` | 已迁移并完成条目对象核验的存储 | 失败时关闭已打开资源。 |
| `error` | `error` | 启动错误 | 不包含正文或路径。 |

**步骤**

1. 打开私有存储并执行只追加迁移。
2. 核对全部记忆Markdown对象与索引摘要。
3. 安装当前存储供业务入口使用。

**错误**

- `VALIDATION` / HTTP 400：（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：打开私有存储无自动模型调用
- 授权：权限 service；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数30000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.OpenStore`、`memory.validateEntries`

## memory.OpenStore

- 级别：参考
- 文件：`modules/memory/internal/runtime/bootstrap.go`
- 作用：本域参考级辅助 OpenStore；精确参数与返回见签名，调用边界随所属用例固定。

```go
func OpenStore(ctx context.Context, dataDirectory string, dataEpoch platform.Identifier) (*Store, error)
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.All`、`memory.Control`、`memory.DBError`

## memory.validateEntries

- 级别：参考
- 文件：`modules/memory/internal/runtime/bootstrap.go`
- 作用：本域参考级辅助 validateEntries；精确参数与返回见签名，调用边界随所属用例固定。

```go
func validateEntries(ctx context.Context,s *Store,siteID platform.Identifier)error
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.ReadEntryObject`

## memory.ValidateEntry

- 级别：参考
- 文件：`modules/memory/internal/entry/validate.go`
- 作用：验证记忆内容与预算

```go
func ValidateEntry(e gen.MemoryEntry)(gen.MemoryEntry,error)
```

**输入**

无

**输出**

无

**步骤**

1. NFC/LF/frontmatter合法，正文≤entry.maximumBytes默认1536
2. description/title/tag范围检查
3. 内容视作可公开，拒密钥/内部客户信息
4. readonly只约束助手，人工直接编辑仍可。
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
- 依赖：`memory.ContainsPrivateMaterial`、`memory.NormalizeLineEndings`
- 其他依赖说明：参考级实际输入输出以本次精确Go签名为准；数据字段继续复用MemoryEntry/TaskMapping/TaskBudget与本域事务，不再建立独立读取事务。

## memory.ContainsPrivateMaterial

- 级别：参考
- 文件：`modules/memory/internal/entry/validate.go`
- 作用：本域参考级辅助 ContainsPrivateMaterial；精确参数与返回见签名，调用边界随所属用例固定。

```go
func ContainsPrivateMaterial(text string)bool
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.CreateEntry

- 级别：约束
- 文件：`modules/memory/internal/entry/write.go`
- 作用：创建人工记忆条目

```go
func CreateEntry(ctx context.Context, op OperationContext, input CreateEntryInput) (CreateEntryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `CreateEntryInput` | 封闭业务输入；逐字段见types $defs/CreateEntryInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CreateEntryResult` | 成功结果；逐字段见types $defs/CreateEntryResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. ValidateEntry并人工授权
2. 投影所有受影响task注入量默认≤5120bytes否则VALIDATION并列taskId
3. CAS版本后写私有temp/fsync/rename权威Markdown并记录commit manifest，失败恢复旧指针
4. 数据库revision索引及outbox提交，人工编辑project overview后autoUpdateEnabled=false。
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `CONFLICT` / HTTP 409：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：entry/revision/outbox新增
- 授权：权限 memory.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`identity:checkAuthorization`、`memory.ValidateEntry`、`memory.PersistVersion`、`memory.Write`、`memory.RequireManager`、`memory.DBError`

## memory.UpdateEntry

- 级别：约束
- 文件：`modules/memory/internal/entry/write.go`
- 作用：人工更新记忆

```go
func UpdateEntry(ctx context.Context, op OperationContext, input UpdateEntryInput) (UpdateEntryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `UpdateEntryInput` | 封闭业务输入；逐字段见types $defs/UpdateEntryInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `UpdateEntryResult` | 成功结果；逐字段见types $defs/UpdateEntryResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. ValidateEntry并人工授权
2. 投影所有受影响task注入量默认≤5120bytes否则VALIDATION并列taskId
3. CAS版本后写私有temp/fsync/rename权威Markdown并记录commit manifest，失败恢复旧指针
4. 数据库revision索引及outbox提交，人工编辑project overview后autoUpdateEnabled=false。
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

- 副作用：更新entry并保存revision/outbox
- 授权：权限 memory.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.ValidateEntry`、`memory.PersistVersion`、`memory.Write`、`memory.RequireManager`、`memory.ReadEntryObject`

## memory.ArchiveEntry

- 级别：约束
- 文件：`modules/memory/internal/entry/write.go`
- 作用：归档停止未来注入

```go
func ArchiveEntry(ctx context.Context, op OperationContext, input ArchiveEntryInput) (ArchiveEntryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ArchiveEntryInput` | 封闭业务输入；逐字段见types $defs/ArchiveEntryInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ArchiveEntryResult` | 成功结果；逐字段见types $defs/ArchiveEntryResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 权限CAS
2. state archived
3. revision记录
4. context版本改变且已有快照可追溯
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

- 副作用：写归档与上下文失效事件
- 授权：权限 memory.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.PersistVersion`、`memory.Write`、`memory.RequireManager`、`memory.ReadEntryObject`

## memory.RestoreEntry

- 级别：约束
- 文件：`modules/memory/internal/entry/write.go`
- 作用：恢复归档记忆

```go
func RestoreEntry(ctx context.Context, op OperationContext, input RestoreEntryInput) (RestoreEntryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `RestoreEntryInput` | 封闭业务输入；逐字段见types $defs/RestoreEntryInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RestoreEntryResult` | 成功结果；逐字段见types $defs/RestoreEntryResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 读取archived
2. CAS
3. active新version不复写旧revision
4. 更新memoryGeneration
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `CONFLICT` / HTTP 409：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：写新版本及事件
- 授权：权限 memory.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.ValidateEntry`、`memory.PersistVersion`、`memory.Write`、`memory.RequireManager`、`memory.ReadEntryObject`

## memory.PersistVersion

- 级别：参考
- 文件：`modules/memory/internal/entry/write.go`
- 作用：本域参考级辅助 PersistVersion；精确参数与返回见签名，调用边界随所属用例固定。

```go
func PersistVersion(ctx context.Context,s *memoryruntime.Store,tx *sql.Tx, op OperationContext,e gen.MemoryEntry,previous *int)(gen.MemoryEntry,error)
```

**输入**

无

**输出**

无

**步骤**

1. 规范化并校验人工正文。
2. 写入不可变Markdown对象、版本索引和current指针。
3. 递增记忆代数，并同事务写入条目变化和上下文变化事件。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.ValidateEntry`、`memory.SaveEntryObject`、`memory.InsertEntryVersion`、`memory.Emit`、`memory.DBError`、`memory.EmitContextChanged`

## memory.ReadEntry

- 级别：约束
- 文件：`modules/memory/internal/entry/read.go`
- 作用：读取人工记忆或历史

```go
func ReadEntry(ctx context.Context, op OperationContext, input ReadEntryInput) (ReadEntryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ReadEntryInput` | 封闭业务输入；逐字段见types $defs/ReadEntryInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadEntryResult` | 成功结果；逐字段见types $defs/ReadEntryResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. memory.manage
2. 缺version取current
3. 历史只读
4. body不写访问日志
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `NOT_FOUND` / HTTP 404：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：只读，记录脱敏审计
- 授权：权限 memory.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.ReadSnapshot`、`memory.RequireManager`、`memory.ReadEntryObject`

## memory.ListEntries

- 级别：约束
- 文件：`modules/memory/internal/entry/read.go`
- 作用：管理条目列表

```go
func ListEntries(ctx context.Context, op OperationContext, input ListEntriesInput) (ListEntriesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ListEntriesInput` | 封闭业务输入；逐字段见types $defs/ListEntriesInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListEntriesResult` | 成功结果；逐字段见types $defs/ListEntriesResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 权限
2. 稳定entryId keyset
3. limit默认20
4. 返回hash及正文仅管理会话
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 memory.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.sameFilter`、`memory.ReadSnapshot`、`memory.RequireManager`、`memory.DBError`、`memory.ReadEntryObject`

## memory.sameFilter

- 级别：参考
- 文件：`modules/memory/internal/entry/read.go`
- 作用：本域参考级辅助 sameFilter；精确参数与返回见签名，调用边界随所属用例固定。

```go
func sameFilter(a,b *string)bool
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.ListEntryRevisions

- 级别：约束
- 文件：`modules/memory/internal/entry/history.go`
- 作用：读取不可变记忆历史

```go
func ListEntryRevisions(ctx context.Context, op OperationContext, input ListEntryRevisionsInput) (ListEntryRevisionsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ListEntryRevisionsInput` | 封闭业务输入；逐字段见types $defs/ListEntryRevisionsInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListEntryRevisionsResult` | 成功结果；逐字段见types $defs/ListEntryRevisionsResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 权限
2. version降序
3. 各bodyHash校验
4. 不允许历史修改
5. 业务写入前校验op.dataEpoch等于site-config当前active epoch；维护期间拒绝新业务写入。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：权限 memory.manage；HTTP入口identity:checkAuthorization校验服务/访客/管理员身份，actor.siteId一致且对象owner验证；costClass/rootOperationId仅可信op传递。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.ReadSnapshot`、`memory.RequireManager`、`memory.DBError`、`memory.ReadEntryObject`

## memory.SelectContextEntries

- 级别：参考
- 文件：`modules/memory/internal/context/select.go`
- 作用：按范围确定注入候选

```go
func SelectContextEntries(entries []gen.MemoryEntry) []gen.MemoryEntry
```

**输入**

无

**输出**

无

**步骤**

1. 筛选启用条目，按优先级降序、条目ID升序排列。

**错误**

- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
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
- 其他依赖说明：参考级实际输入输出以本次精确Go签名为准；数据字段继续复用MemoryEntry/TaskMapping/TaskBudget与本域事务，不再建立独立读取事务。

## memory.RenderText

- 级别：参考
- 文件：`modules/memory/internal/context/render.go`
- 作用：本域参考级辅助 RenderText；精确参数与返回见签名，调用边界随所属用例固定。

```go
func RenderText(entries []gen.MemoryEntry)string
```

**输入**

无

**输出**

无

**步骤**

1. 为每条正文加入包含ID、版本、标题和说明的稳定边界。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.ApplyContextBudget

- 级别：参考
- 文件：`modules/memory/internal/context/render.go`
- 作用：确定性截选完整条目

```go
func ApplyContextBudget(entries []gen.MemoryEntry) []gen.MemoryEntry
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ApplyContextBudgetInput` | 封闭业务输入；逐字段见types $defs/ApplyContextBudgetInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ApplyContextBudgetResult` | 成功结果；逐字段见types $defs/ApplyContextBudgetResult | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 渲染正文超过256KiB时移除末尾低优先级条目，否则全部保留。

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
- 依赖：`memory.RenderText`

## memory.ResolveContext

- 级别：约束
- 文件：`modules/memory/internal/context/service.go`
- 作用：跨服务取得版本化记忆上下文

```go
func ResolveContext(ctx context.Context, op OperationContext, input ResolveContextInput) (MemoryContext, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | Go取消与截止控制 | 不可nil；与op.deadline取最早截止。 |
| `op` | `OperationContext` | 可信执行元数据 | 公共schema；入口验证来源、权限、dataEpoch、rootOperationId和costClass继承。 |
| `input` | `ResolveContextInput` | 封闭业务输入；逐字段见types $defs/ResolveContextInput | required字段不得省略，额外字段/null拒绝；UTF8字节限制另按步骤检查。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `MemoryContext` | 成功结果；逐字段见types $defs/MemoryContext | 仅全部成功校验/提交后返回；未产生字段用schema允许的缺失，不返回null。 |
| `err` | `error` | nil表示成功；非nil映射公共Problem与本函数错误集合 | 只能返回errors登记code；无prompt/secret/IP/原请求体；失败结果零值不得被调用方使用。 |

**步骤**

1. 在同一只读快照核对数据代次。
2. 读取全部启用记忆，按优先级和ID稳定排序。
3. 正常情况全部注入，异常超过256KiB时从低优先级末尾截断。
4. 按任务、语言和完整渲染正文生成版本hash。

**错误**

- `FORBIDDEN` / HTTP 403：（不可重试）
- `VERSION_MISMATCH` / HTTP 409：（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `UNAUTHENTICATED` / HTTP 401：（不可重试）
- `LOCKED` / HTTP 409：（不可重试）
- `CANCELLED` / HTTP 409：（不可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：只读，可内容寻址记录manifest；不调模型
- 授权：permission：service；rule：仅qa、knowledge、localization、content纯服务身份，且站点与当前代次一致。
- 并发：本服务资源行锁及expectedVersion/expectedRevision CAS；lease绑定owner与到期时间，30秒租约每10秒续约；只读固定快照；业务写入前校验op.dataEpoch等于site-config当前active epoch；本地屏障非released拒绝新业务写。截止=min(ctx deadline,op.deadline,本函数5000ms)，每一外部调用/批次/提交前检查取消；失败事务回滚。
- 幂等：有idempotencyKey时按siteId+actorId+函数ID+key唯一，保留7天；同规范输入SHA256返回原结果，不同hash为CONFLICT；无key的纯读取/计算可重复，后台写入以对象/版本/lease/eventId唯一防重复。
- 依赖：`memory.ReadSnapshot`、`memory.DBError`、`memory.ReadAllEntries`、`memory.SelectContextEntries`、`memory.ApplyContextBudget`、`memory.RenderText`

## memory.EmitContextChanged

- 级别：参考
- 文件：`modules/memory/internal/context/preflight.go`
- 作用：本域参考级辅助 EmitContextChanged；精确参数与返回见签名，调用边界随所属用例固定。

```go
func EmitContextChanged(ctx context.Context, tx *sql.Tx, op OperationContext) error
```

**输入**

无

**输出**

无

**步骤**

1. 读取本条事务内的最新记忆代数，写入memory.context.changed事件。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.Emit`

## memory.All

- 级别：参考
- 文件：`modules/memory/migrations/migrations.go`
- 作用：按编号升序返回本域业务库全部内嵌迁移并校验编号连续

```go
func All() ([]Migration, error)
```

**输入**

无

**输出**

无

**步骤**

1. go:embed读取NNNN_name.sql（既有NNN_name.sql兼容）；文件名或编号不合法、编号不连续即报错

**错误**

- `INTERNAL` / HTTP 500：打开/迁移/恢复失败（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：库损坏、schema未知或存在未完成决定（不可重试）

- 副作用：只读内嵌迁移内容；执行由本域存储装配在事务中完成
- 授权：permission：service；rule：进程启动装配，不对外暴露
- 并发：纯读取，可并发调用
- 幂等：确定性输出
- 依赖：无

## memory.Control

- 级别：参考
- 文件：`modules/memory/migrations/migrations.go`
- 作用：按编号升序返回control区控制库全部内嵌迁移并校验编号连续

```go
func Control() ([]Migration, error)
```

**输入**

无

**输出**

无

**步骤**

1. go:embed读取NNNN_name.sql（既有NNN_name.sql兼容）；文件名或编号不合法、编号不连续即报错

**错误**

- `INTERNAL` / HTTP 500：打开/迁移/恢复失败（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：库损坏、schema未知或存在未完成决定（不可重试）

- 副作用：只读内嵌迁移内容；执行由本域存储装配在事务中完成
- 授权：permission：service；rule：进程启动装配，不对外暴露
- 并发：纯读取，可并发调用
- 幂等：确定性输出
- 依赖：无

## memory.main

- 级别：约束
- 文件：`modules/memory/cmd/memory/main.go`
- 作用：独立进程可执行入口

```go
func main()
```

**输入**

无

**输出**

无

**步骤**

1. 加载本域配置并运行统一服务生命周期。

**错误**

- `VALIDATION` / HTTP 400：配置未知字段/越界目录/非法端点（不可重试）
- `INTERNAL` / HTTP 500：装配或HTTP运行失败（不可重试）

- 副作用：打开本域资源、监听HTTP；关闭按持久安全点
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：一个进程一个Application；OS信号处理只触发一次drain
- 幂等：进程重启先journal恢复；不重放已付费任务
- 依赖：`memory.BuildApplication`、`platform.RunService`

## memory.BuildApplication

- 级别：约束
- 文件：`modules/memory/internal/app/wire.go`
- 作用：装配本域存储、客户端、函数路由与worker

```go
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*Application, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 进程/请求取消和deadline | Go标准库；不携敏感正文到日志 |
| `config` | `platform.ServiceConfig` | 已严格解析配置 | module固定本域；secret只ref；依赖只HTTP |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `application` | `*transport.Application` | 只返回完整装配后的内部容器 | 失败返回nil，已打开资源逆序关闭 |
| `error` | `error` | 成功nil；失败公共Problem或进程安全退出原因 | 不把secret/路径凭证/IP写detail |

**步骤**

1. 校验本域配置与必需依赖。
2. 打开运行权威和私有存储。
3. 装配公共运行窗口、jobs事件客户端和HTTP容器。

**错误**

- `VALIDATION` / HTTP 400：配置/缺路由绑定（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：迁移或journal校验失败（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：基础关键依赖、control区或服务身份信任锚不可用（可重试）

- 副作用：打开私有SQLite和权威Markdown目录；启动outbox后台转发。
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：装配单flight；ready前不接受业务；不共享DB或执行外域算法
- 幂等：启动重入按journal和epoch恢复，不新建paid operation
- 依赖：`memory.LoadRuntime`、`memory.Configure`、`memory.NewApplication`、`jobs:publishEvent`、`memory.RelayBatch`
- 其他依赖说明：本域implementation全部x-handler；本域journal恢复函数；site-config.readRuntimeState（本域site-config读取自身权威）

## memory.Health

- 级别：约束
- 文件：`modules/memory/internal/transport/server.go`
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

## memory.Ready

- 级别：约束
- 文件：`modules/memory/internal/transport/server.go`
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

## memory.NewApplication

- 级别：参考
- 文件：`modules/memory/internal/transport/server.go`
- 作用：本域参考级辅助 NewApplication；精确参数与返回见签名，调用边界随所属用例固定。

```go
func NewApplication(config platform.ServiceConfig, anchors platform.TrustAnchors, runtimeAuthority platform.SiteConfigClient, openedEpoch platform.Identifier, authorize func(context.Context,platform.OperationContext,string,string)error, store *Store) (*Application,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.operationHandlers`、`memory.RelayBatch`

## memory.Configure

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：装配公共运行窗口和jobs事件客户端。

```go
func Configure(window platform.WriteWindowConfig, jobs *gen.JobsClient) error
```

**输入**

无

**输出**

无

**步骤**

1. 固定公共安全写窗口和jobs事件客户端。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.ReadSnapshot

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 ReadSnapshot；精确参数与返回见签名，调用边界随所属用例固定。

```go
func ReadSnapshot(ctx context.Context, fn func(*Store,*sql.Tx) error) error
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.DBError`

## memory.Write

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 Write；精确参数与返回见签名，调用边界随所属用例固定。

```go
func Write(ctx context.Context,op platform.OperationContext,functionID,key string,input,result any,fn func(*Store,*sql.Tx) error) error
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.DBError`

## memory.RequireManager

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 RequireManager；精确参数与返回见签名，调用边界随所属用例固定。

```go
func RequireManager(op platform.OperationContext) error
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.DBError

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 DBError；精确参数与返回见签名，调用边界随所属用例固定。

```go
func DBError(err error) error
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.ReadEntryObject

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 ReadEntryObject；精确参数与返回见签名，调用边界随所属用例固定。

```go
func (s *Store) ReadEntryObject(ctx context.Context,q Queryer,siteID,id string,version *int)(gen.MemoryEntry,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.decodeEntry`、`memory.DBError`

## memory.decodeEntry

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 decodeEntry；精确参数与返回见签名，调用边界随所属用例固定。

```go
func decodeEntry(raw []byte)(gen.MemoryEntry,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.SaveEntryObject

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 SaveEntryObject；精确参数与返回见签名，调用边界随所属用例固定。

```go
func (s *Store) SaveEntryObject(ctx context.Context,q Queryer,site string,entry gen.MemoryEntry)(gen.MemoryEntry,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.DBError`

## memory.InsertEntryVersion

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 InsertEntryVersion；精确参数与返回见签名，调用边界随所属用例固定。

```go
func InsertEntryVersion(ctx context.Context,tx *sql.Tx,op platform.OperationContext,e gen.MemoryEntry,previous *int)error
```

**输入**

无

**输出**

无

**步骤**

1. 写入条目元数据、修订和current指针。
2. 按previous做CAS并递增记忆代数。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.DBError`

## memory.Emit

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 Emit；精确参数与返回见签名，调用边界随所属用例固定。

```go
func Emit(tx *sql.Tx,op platform.OperationContext,eventType,subject string,revision int,payload any)error
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`platform.EnqueueEvent`

## memory.ReadAllEntries

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 ReadAllEntries；精确参数与返回见签名，调用边界随所属用例固定。

```go
func (s *Store) ReadAllEntries(ctx context.Context,q Queryer,site string)([]gen.MemoryEntry,error)
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.ReadEntryObject`、`memory.DBError`

## memory.NormalizeLineEndings

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：本域参考级辅助 NormalizeLineEndings；精确参数与返回见签名，调用边界随所属用例固定。

```go
func NormalizeLineEndings(s string)string
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.RelayBatch

- 级别：参考
- 文件：`modules/memory/internal/runtime/business.go`
- 作用：在公共运行窗口内领取并转交本批outbox事件。

```go
func (s *Store) RelayBatch(ctx context.Context) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 后台循环上下文 | 包含本域可信操作上下文。 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `error` | `error` | 转发错误 | 不包含正文或凭据。 |

**步骤**

1. 调用平台RunRelayBatch领取、转交jobs并确认本批事件。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`platform.RunRelayBatch`、`platform.NewEventPublisher`

## memory.operationHandlers

- 级别：参考
- 文件：`modules/memory/internal/transport/business.go`
- 作用：本域参考级辅助 operationHandlers；精确参数与返回见签名，调用边界随所属用例固定。

```ts
func(a *Application)operationHandlers()map[string]http.Handler
```

**输入**

无

**输出**

无

**步骤**

1. 绑定健康、就绪、条目管理和上下文解析入口。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：`memory.Health`、`memory.Ready`、`memory.jsonOperation`、`memory.matchPath`、`memory.CreateEntry`、`memory.UpdateEntry`、`memory.ArchiveEntry`、`memory.RestoreEntry`、`memory.ReadEntry`、`memory.ListEntries`、`memory.ListEntryRevisions`、`memory.ResolveContext`

## memory.jsonOperation

- 级别：参考
- 文件：`modules/memory/internal/transport/business.go`
- 作用：本域参考级辅助 jsonOperation；精确参数与返回见签名，调用边界随所属用例固定。

```go
func jsonOperation[I,R any](fn func(context.Context,platform.OperationContext,I)(R,error),status int,bind ...func(*I,*http.Request)error)http.Handler
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.matchPath

- 级别：参考
- 文件：`modules/memory/internal/transport/business.go`
- 作用：本域参考级辅助 matchPath；精确参数与返回见签名，调用边界随所属用例固定。

```go
func matchPath(body,path string)error
```

**输入**

无

**输出**

无

**步骤**

1. 按调用方已验证输入执行本域私有存储、纯规则或协议装配；保留错误，不输出正文或凭据。

**错误**

- `INTERNAL`：本域私有IO失败（不可重试）
- `VALIDATION`：登记的边界不合法（不可重试）
- `DEPENDENCY_UNAVAILABLE`：受信运行依赖未装配（可重试）
- `INTEGRITY_ERROR`：持久摘要或引用不一致（不可重试）

- 副作用：无
- 授权：内部调用信任入口授权；管理与模型权限不得由浏览器覆盖。
- 并发：复用调用方事务、固定快照及平台取消上下文；未提交失败回滚。
- 幂等：按所属用例持久回执或不可变引用执行，不创建独立收费操作。
- 依赖：无

## memory.MemoryPage

- 级别：约束
- 文件：`modules/memory/web/src/index.tsx`
- 作用：长期记忆：记忆条目的新建、编辑、归档与恢复

```ts
export default function MemoryPage(): React.JSX.Element
```

**输入**

无

**输出**

无

**步骤**

1. 按状态分页读取人工记忆条目。
2. 新建、编辑、归档和恢复条目。

**错误**

- 无

- 副作用：浏览器内调用同源版本化接口
- 授权：页面可见性只是少展示；每个接口仍由服务端按当前授权校验
- 并发：单页面实例；切换页面时取消未完成的读取
- 幂等：写操作带 Idempotency-Key 与版本前提
- 依赖：无
