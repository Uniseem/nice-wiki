# media 函数合同

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改；先改合同再重新生成。类型字段见 [types.json](../contracts/types.json)，公共类型见 [common.schema.json](../../../contracts/common.schema.json)。

共 53 个函数：约束 33 个，参考 20 个。约束函数（HTTP 处理、事件转发/订阅/处理、任务执行与启动入口）按合同的名称、签名和行为实现；参考函数是建议拆分，实现时可增删改名，模块交付时同步合同。

实现尺度见 [ADR0006](../../../docs/adr/0006-implementation-scope.md)：各函数输入输出的通用约束句、错误表中的通用错误码与步骤末尾的通用句（schema、截止与取消、dataEpoch 与屏障）是调用链整体保证，由入口与 libs/platform 一次满足，不在每个函数重复实现；只实现函数特有的步骤与授权规则。默认不写测试。

## media.AbortUpload

- 级别：约束
- 文件：`modules/media/internal/blob_repository.go`
- 作用：取消未完成上传释放配额

```go
func AbortUpload(ctx context.Context, op OperationContext, input AbortUploadInput) (AbortUploadResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `AbortUploadInput` | 取消未完成上传释放配额的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `AbortUploadResult` | 取消未完成上传释放配额的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；NOT_FOUND: 资源不存在或在当前主体作用域中不可见 |

**步骤**

1. 限定owner，ready不接受自动删
2. 事务stateaborted与预留释放
3. 只清该receivingtmp；并发complete谁先commit由CAS决定
4. 本轮仅receiving可取消，blocked明确拒绝并持续计入存储预留；不沿忽略unlink错误路径释放blocked配额

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `CONFLICT`：状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：media.upload本人
- 并发：upload mutex
- 幂等：重复abort成功
- 依赖：无

## media.CloseLocalBlobStore

- 级别：参考
- 文件：`modules/media/internal/blob_repository.go`
- 作用：装配失败或HTTP排空后撤下并关闭store

```go
func CloseLocalBlobStore() error
```

**输入**

无

**输出**

无

**步骤**

1. 装配失败或HTTP排空后撤下并关闭store

**错误**

- 无

- 副作用：无
- 授权：受信装配或已授权调用链；入口身份/schema一次，文件/epoch/CAS由本边界负责
- 并发：本域私有store互斥及SQL CAS
- 幂等：原来源及规范摘要绑定，未知失败关闭
- 依赖：无

## media.CommitAssetBlob

- 级别：参考
- 文件：`modules/media/internal/blob_repository.go`
- 作用：将已验证文件提交不可变内容寻址存储

```go
func CommitAssetBlob(ctx context.Context, op OperationContext, input CommitAssetBlobInput) (CommitAssetBlobResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `CommitAssetBlobInput` | 将已验证文件提交不可变内容寻址存储的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CommitAssetBlobResult` | 将已验证文件提交不可变内容寻址存储的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 仅CompleteUpload持锁且完整校验后调用，信任input/op，不重新解析deadline或schema
2. CommitVerifiedBlob复核文件SHA/长度并完成PREPARED、不可变文件持久化及ready/session/receipt/COMMITTED/outbox同事务；未知提交保留字节

**错误**

- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）

- 副作用：不可变blob/提交journal
- 授权：已授权本域CompleteUpload持锁链，HTTP不可直接调用
- 并发：(site,sha)mutex+唯一blobkey
- 幂等：同SHA/bytes复用，异bytes完整性拒绝
- 依赖：无

## media.ConfigureWriteWindow

- 级别：参考
- 文件：`modules/media/internal/blob_repository.go`
- 作用：仅受信装配真实Runtime/WriteWindow，缺回调失败关闭

```go
func ConfigureWriteWindow(config platform.WriteWindowConfig) error
```

**输入**

无

**输出**

无

**步骤**

1. 仅受信装配真实Runtime/WriteWindow，缺回调失败关闭

**错误**

- 无

- 副作用：无
- 授权：受信装配或已授权调用链；入口身份/schema一次，文件/epoch/CAS由本边界负责
- 并发：本域私有store互斥及SQL CAS
- 幂等：原来源及规范摘要绑定，未知失败关闭
- 依赖：无

## media.InstallLocalBlobStore

- 级别：参考
- 文件：`modules/media/internal/blob_repository.go`
- 作用：受信配置安装私有SQLite与opened epoch

```go
func InstallLocalBlobStore(dataRoot string, openedEpoch Identifier) error
```

**输入**

无

**输出**

无

**步骤**

1. 受信配置安装私有SQLite与opened epoch
2. schemaVersion 11启动迁移：校验站点和SHA256后原地重命名旧无后缀blob为SHA256.安全后缀；保持资源ID、字节哈希与已有链接

**错误**

- 无

- 副作用：无
- 授权：受信装配或已授权调用链；入口身份/schema一次，文件/epoch/CAS由本边界负责
- 并发：本域私有store互斥及SQL CAS
- 幂等：原来源及规范摘要绑定，未知失败关闭
- 依赖：无

## media.LocalStorageRecovered

- 级别：参考
- 文件：`modules/media/internal/blob_repository.go`
- 作用：真实blob/chunk恢复完成且epoch匹配才报告journal恢复

```go
func LocalStorageRecovered(epoch Identifier) bool
```

**输入**

无

**输出**

无

**步骤**

1. 真实blob/chunk恢复完成且epoch匹配才报告journal恢复

**错误**

- 无

- 副作用：无
- 授权：受信装配或已授权调用链；入口身份/schema一次，文件/epoch/CAS由本边界负责
- 并发：本域私有store互斥及SQL CAS
- 幂等：原来源及规范摘要绑定，未知失败关闭
- 依赖：无

## media.ReadUpload

- 级别：约束
- 文件：`modules/media/internal/blob_repository.go`
- 作用：查询续传offset

```go
func ReadUpload(ctx context.Context, op OperationContext, input ReadUploadInput) (ReadUploadResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ReadUploadInput` | 查询续传offset的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadUploadResult` | 查询续传offset的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见 |

**步骤**

1. 限定上传者或资源管理功能
2. 一致读取receivedBytes/state/expiry
3. 不返回tmp路径/secret

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）

- 副作用：无
- 授权：media.upload本人或media.manage
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：只读
- 依赖：无

## media.AcquireResourceReferences

- 级别：约束
- 文件：`modules/media/internal/reference_service.go`
- 作用：正文/config提交前保护资源迟到引用

```go
func AcquireResourceReferences(ctx context.Context, op OperationContext, input AcquireResourceReferencesInput) (AcquireResourceReferencesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `AcquireResourceReferencesInput` | 正文/config提交前保护资源迟到引用的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `AcquireResourceReferencesResult` | 正文/config提交前保护资源迟到引用的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；LOCKED: 锁、屏障、删除 fence 或正在处理的互斥操作阻止执行；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布 |

**步骤**

1. 固定注册content/site-config已认证服务；siteId与每个asset权威站点匹配，顶层sourceObjectId/sourceRevisionId/sourceVersion逐一匹配完整references元素，sourceService取caller不取冒名字段
2. 完整引用数组按referenceId、assetId、asset.version、asset.sha256排序，空集合固定[]；用platform.CanonicalJSON编码后SHA256等于referenceDigest；输入pending_pin/confirmed=false/expiresAt=null，媒体自己确定pin到期
3. 按caller/dataEpoch/sourceOperationId先取源互斥，核已绑定所有顶层源字段和digest；明确sealed终止来源返回CONFLICT且不创建pin；未封存的相同成功返回原pinId/原expiresAt不续期，异材料冲突
4. 保持源互斥，先在无asset锁状态展开相交有效人工计划的完整资产集合，再按assetId稳定锁及store互斥；SQL内重核计划代次/集合，已有DELETING或未知delete_pending失败关闭，已知可撤销计划整份cancelled/解除标记与新pin同事务；资源站点/精确版本/hash/长度/MIME及fence完整，CAS fence/generation并保存至少24h原pin，不推测缺失材料
5. 即使references为空也生成绑定源身份的pin，以后confirm推进该对象完整集合并保留旧history；不以空数组跳过提交协议
6. ReferencePin.assets按assetId唯一升序；deletionFence仅为本次逐asset新fence的最大值（空集合0），不是全局删除能力；原pin回放只核原材料/回执不查当前asset状态，不续期、不重复升generation

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `LOCKED`：锁、屏障、删除 fence 或正在处理的互斥操作阻止执行（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `CONFLICT`：同源操作不同材料，或来源已经明确终止封存（不可重试）
- `DEPENDENCY_UNAVAILABLE`：本域存储或运行写窗口不可用（可重试）
- `VERSION_MISMATCH`：操作epoch不同于已打开active代次（不可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：仅已认证content/site-config纯服务，Actor.SubjectID必须等于caller；来源站点来自已绑定input.siteId，不从system服务Actor.SiteID推测
- 并发：源caller/epoch/sourceOperationId互斥先于assetId稳定顺序mutex；Acquire/Confirm/Release同序，最终delete只取asset锁/fence
- 幂等：同源完整材料未sealed时回原pin；sealed检查先于任何旧成功快路径，终止后不再创建或返回可提交pin
- 依赖：无

## media.ConfirmResourceReferences

- 级别：约束
- 文件：`modules/media/internal/reference_service.go`
- 作用：源提交后确认pin为引用

```go
func ConfirmResourceReferences(ctx context.Context, op OperationContext, input ConfirmResourceReferencesInput) (ConfirmResourceReferencesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ConfirmResourceReferencesInput` | 源提交后确认pin为引用的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ConfirmResourceReferencesResult` | 源提交后确认pin为引用的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；STALE_RESULT: 事件/计算针对已过期源版本，拒绝覆盖新状态；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布 |

**步骤**

1. 固定content/site-config纯服务及已打开epoch；从pinId查真实完整来源，caller/源修订/水位必须与原acquire一致，原pin/原资产保护完整；已confirmed只核持久原终局回执，不重复generation
2. 不持source/对象/store/SQL锁回注册源最小决定；严格公共ReferenceSourceDecision schema、当前epoch及全部site/object/revision/version/operation/digest一致，必须committed，404/pending/未知保持pin并失败关闭
3. 回源后先以公共NewWriteContext重新取running窗口；sourceOperation互斥→sourceObject水位互斥→旧current与新pin资产唯一升序锁→store提交互斥→SQL；重读源绑定/原pin/sealed/终局及current水位
4. 同事务持久新完整集合与confirmed原回执，较高sourceVersion推进对象水位并将旧current保留history，较低已提交版本只补history不回退；相同水位不同源材料完整性冲突，空集合仍推进并保留旧history
5. 新引用须精确版本/hash/长度/MIME/站点及fence完整；先在无asset锁状态展开相交计划完整锁集合，SQL内核计划代次/集合并与确认同事务取消已知可撤销计划、恢复ready；未知delete_pending或已DELETING失败关闭。受影响asset fence/generation只提升一次，耗尽LOCKED；confirmed后原pin_assets永久保留供Acquire合法回放，pending保护由source.state决定
6. 来源sealed却源证明COMMITTED是完整性矛盾，保持封存；不因pin到期丢已提交历史；未实现的真实清理计划取消仍不宣称完成

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `STALE_RESULT`：事件/计算针对已过期源版本，拒绝覆盖新状态（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `DEPENDENCY_UNAVAILABLE`：源持久决定未知或依赖失败，保留pin等待恢复（可重试）
- `CONFLICT`：来源材料、pin或终止reason冲突（不可重试）
- `NOT_FOUND`：没有真实来源pin（不可重试）
- `VERSION_MISMATCH`：来源或已打开epoch不同（不可重试）
- `LOCKED`：维护、引用fence/generation耗尽或未知删除状态（可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：service对应source
- 并发：所有RPC不持业务锁；sourceOperation→sourceObject→旧current与新pin资产升序→store→SQL CAS
- 幂等：同pin同revision复用，异源CONFLICT
- 依赖：无

## media.ReleaseResourceReferences

- 级别：约束
- 文件：`modules/media/internal/reference_service.go`
- 作用：明确源未提交后释放或确认无pin并持久封存来源

```go
func ReleaseResourceReferences(ctx context.Context, op OperationContext, input ReleaseResourceReferencesInput) (ReleaseResourceReferencesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ReleaseResourceReferencesInput` | 仅明确源未提交才释放pin的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReleaseResourceReferencesResult` | 仅明确源未提交才释放pin的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 固定content/site-config纯服务和已打开epoch；完整site/object/revision/version/operation/digest规范绑定；已知pinId只核真实原pin一致，不授权也不证明无pin，null仅未知提示
2. 同材料已sealed只核原reason/原终局回执；其他情况不持source/object/store/SQL锁回固定源API，严格共享schema且当前epoch/完整材料一致，必须reason对应aborted/rejected；committed/current/history拒绝，pending/404/未知/到期均保留
3. 回源后先重新公共running窗口，再sourceOperation→sourceObject→原pin资产稳定序→store→SQL；重核来源绑定/confirmed或sealed和终局回执，不能释放确认引用或以调用方hint造出无pin
4. 同事务持久sealed完整来源/reason/原安全回执，并由状态退出pending保护、逐原pin资产generation提升；从未有pin也持久sealed，不查当前asset ready来证明无pin，不造pin；原pin_assets和原acquire快照保留不可变
5. Acquire与Release同source锁与事务CAS，封存后所有迟到Acquire失败；只有事务成功才返回released=true，未知Commit报错并以同完整材料读原回执确认，不删除封存证据

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `CONFLICT`：状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `NOT_FOUND`：没有真实来源pin（不可重试）
- `VERSION_MISMATCH`：来源或已打开epoch不同（不可重试）
- `LOCKED`：维护、引用fence/generation耗尽或未知删除状态（可重试）
- `INTEGRITY_ERROR`：源决定、原材料/回执或引用水位矛盾（不可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：service对应source
- 并发：所有RPC不持业务锁；sourceOperation→sourceObject→asset升序→store→SQL CAS
- 幂等：同源完整材料+终止reason持久封存并重复成功，pinId可null；异材料冲突，无pin也不能省略来源核验
- 依赖：无

## media.ApplyReferenceEvent

- 级别：约束
- 文件：`modules/media/internal/reference_repository.go`
- 作用：消费引用事件防重复/乱序

```go
func ApplyReferenceEvent(ctx context.Context, op OperationContext, input ApplyReferenceEventInput) (ApplyReferenceEventResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ApplyReferenceEventInput` | 消费引用事件防重复/乱序的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ApplyReferenceEventResult` | 消费引用事件防重复/乱序的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布；STALE_RESULT: 事件/计算针对已过期源版本，拒绝覆盖新状态 |

**步骤**

1. 验证jobs信封来自已登记content、事件版本为2且属于活动epoch；用平台校验器核ResourceReferencesChangedPayloadV2与pin相同的完整来源身份和引用schema；payload不含eventId，空集合也必须带sourceService/sourceOperationId/siteId/sourceObjectId/sourceRevisionId/sourceVersion/referenceDigest，eventId只取jobs信封
2. 同一事务调用platform.ClaimInboxBeforeWrite按jobs信封eventId与规范payloadHash隔离去重；sourceVersion低于当前水位只确认不覆写，v1不按v2静默解码
3. 原sourceOperationId已持久为confirmed且规范来源材料（含完整pending_pin引用集合与referenceDigest）逐字相同的事件回放，按对象head水位补齐该pin的reference_entries与必要的reference_heads；没有相交清理计划的纯修复不重复提升reference_generation，低版本只保留history并返回原applied/generation结果；若取消delete_pending清理计划触发真实保护动作，允许该动作推进asset generation；同版本异材料或异digest返回INTEGRITY_ERROR
4. 事务把完整快照写入既有reference_heads/reference_entries并做history分类，提升generation，只取消已经存在的相交人工清理计划
5. 已经明确终止sealed的同源修订不得由迟到事件复活；与持久终止来源矛盾时INTEGRITY_ERROR，保留原引用保护
6. 事件认领为事务首项写入，统一ClaimInboxBeforeWrite只提交冲突隔离，不把业务错误回滚成未隔离。

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `STALE_RESULT`：事件/计算针对已过期源版本，拒绝覆盖新状态（不可重试）

- 副作用：本域inbox与reference_heads/reference_entries同事务；不写删除许可
- 授权：service:jobs可信事件投递
- 并发：sourceOperation→sourceObject→asset升序→store→SQL
- 幂等：jobs信封eventId+payloadHash唯一、sourceVersion单调+已确认完整来源材料回放
- 依赖：无

## media.AttachImageVariants

- 级别：约束
- 文件：`modules/media/internal/worker.go`
- 作用：关联浏览器多宽WebP原图

```go
func AttachImageVariants(ctx context.Context, op OperationContext, input AttachImageVariantsInput) (_ AttachImageVariantsResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `AttachImageVariantsInput` | 关联浏览器多宽WebP原图的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `AttachImageVariantsResult` | 关联浏览器多宽WebP原图的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；VERSION_MISMATCH: expectedRevision、对象版本或 dataEpoch 已改变；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布；FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配 |

**步骤**

1. 核所有ready同site、SHA一致、variant为静态WebP
2. 宽度最多640/1280/1920且不超过原尺寸，动态GIF/WebP/AVIF拒绝variants保持原图
3. 事务关联exact refs，用于srcset；服务不生成/重编码

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `VERSION_MISMATCH`：expectedRevision、对象版本或 dataEpoch 已改变（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：media.upload
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：写请求 operationId+规范请求摘要为唯一键；同键同摘要返回已存结果，同键异摘要 CONFLICT
- 依赖：无

## media.ConsumeEvents

- 级别：约束
- 文件：`modules/media/internal/worker.go`
- 作用：从jobs拉取本域订阅事件，交给events.json登记的处理函数，本地提交后再确认

```go
func ConsumeEvents(ctx context.Context, op OperationContext, input ConsumeEventsInput) (_ ConsumeEventsResult, caught error)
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

1. 进程启动后以服务身份调用jobs:subscribeEvents（durable模式SSE），只订阅本域events.json登记的content.resources.changed@2；断线按Last-Event-ID续传，公共循环负责退避与重连；v1不登记、不解码，需由上游迁移或管理重放到v2
2. 每条事件校验jobs信封、ResourceReferencesChangedPayloadV2与dataEpoch；payload严格拒绝未知字段，eventId只来自信封，sourceObjectId/sourceVersion必须分别匹配信封subjectId/revision；旧代事件按公共循环规则等待或跳过确认
3. 按events.json的handler字段调用本域映射；映射只把v2完整pending_pin数组和来源字段转为ApplyReferenceEventInput，并注入信封eventId，不把条目改成current/confirmed或重算referenceDigest；处理函数在同一本地事务内完成inbox(eventId+payloadHash)去重、subject revision单调检查与业务写入
4. 处理函数成功提交（含重复或低revision的无操作）后才调用jobs:acknowledgeEvent；失败不确认，等jobs确认租约到期重投，连续失败由jobs转dead-letter供管理重放
5. 屏障draining时停止领取新事件，等在途处理完成后报告安全点；维护期间不确认未处理事件

**错误**

- `DEPENDENCY_UNAVAILABLE`：jobs订阅或确认不可用；重连后续传（可重试）
- `VALIDATION`：事件信封或v2载荷不符合登记schema；拒绝按v2解码并交jobs重试或死信（不可重试）
- `INTEGRITY_ERROR`：同eventId异payloadHash；隔离报警（不可重试）

- 副作用：HTTP长连接jobs:subscribeEvents；调用本域登记的事件处理函数；HTTP调用jobs:acknowledgeEvent
- 授权：permission：service；rule：本域后台worker以服务身份调用jobs；不接受外部请求触发
- 并发：每进程一个订阅循环；同subject串行，不同subject最多maxInFlight并发；事务与CAS由处理函数负责
- 幂等：jobs至少一次投递；本域inbox按信封eventId+payloadHash去重，重复投递只重新确认
- 依赖：`media.ApplyReferenceEvent`、`jobs:subscribeEvents`、`jobs:acknowledgeEvent`

## media.NewMediaBackgroundTasks

- 级别：参考
- 文件：`modules/media/internal/worker.go`
- 作用：装配事件消费、事件转发、清理与过期上传回收

```go
func NewMediaBackgroundTasks(op OperationContext, jobs *gen.JobsClient) (_ []platform.BackgroundTask, caught error)
```

**输入**

无

**输出**

无

**步骤**

1. 校验真实jobs客户端、严格确认回执schema与v2事件payload schema；用公共inbox.RunConsumer装配content.resources.changed@2订阅，v1明确拒绝，不在映射层改写pending_pin引用或重算digest
2. 只构造三个可信背景任务：事件消费、平台worker和统一周期调用本域relay单批；事件处理成功提交本域inbox/reference_heads/reference_entries后才确认jobs，未完整装配不启动

**错误**

- 无

- 副作用：无
- 授权：仅受信启动或平台生命周期；不提供HTTP/浏览器入口
- 并发：初始化顺序装配；任务由平台取消/等待，Drain不关库，Shutdown最后关闭
- 幂等：保留原任务/事件/决定；不产生新人工批准，不执行时不产生业务副作用
- 依赖：`media.ConsumeEvents`、`media.RelayOutbox`、`media.RunCleanup`、`media.ExpireUploadSessions`

## media.PublishAssetEvent

- 级别：参考
- 文件：`modules/media/internal/worker.go`
- 作用：资源ready或人工deleted事务写最小outbox，真实generation由调用链提供

```go
func PublishAssetEvent(ctx context.Context, op OperationContext, input PublishAssetEventInput) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `PublishAssetEventInput` | 原子写最小资源状态outbox的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `error` | `Error` | 同事务事件登记失败；业务事务整体回滚 | 无错误才可提交ready事务 |

**步骤**

1. 同业务事务写media.asset.changed最小outbox，ready为0，deleted为原人工批准精确generation，不执行RPC

**错误**

- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：私有assettxn
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：eventId去重
- 依赖：无

## media.RelayOutbox

- 级别：约束
- 文件：`modules/media/internal/worker.go`
- 作用：本域已提交outbox的真实单批转发，机制统一由平台执行

```go
func RelayOutbox(ctx context.Context, op OperationContext, input RelayOutboxInput) (_ RelayOutboxResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 本域后台worker以服务身份构建的操作上下文，含当前dataEpoch | callerService为本域；dataEpoch等于site-config当前active epoch |
| `input` | `RelayOutboxInput` | 单批转发参数 | 必须通过公共schema；batchLimit 1..100 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RelayOutboxResult` | 本批转发计数 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. 仅可信本域media纯服务后台与opened epoch；raw jobs客户端和真实运行/写窗口已装配，不接受HTTP或用户委托触发
2. 将本域私有SQLite outbox、真实gen.JobsClient的publishEvent端口及本域窗口装配给platform.RunRelayBatch；按公共batchLimit 1..100，本函数只执行一批，不自造调度/租约/重试机制
3. 公共机制按已提交行领取、原eventId/dataEpoch幂等真实提交，jobs持久确认后本地标relayed；jobs序号由jobs持久权威保存，不在本域复制。失败保留/退避、冲突隔离、旧epoch处理均由平台统一
4. 持续调度由受信背景注册以平台RunRecoveryLoop每秒串行调用本单批；调度预检窗口和批内逐IO窗口分别建立，任何RPC后本地确认仍重核窗口，不持本域业务锁跨RPC

**错误**

- `FORBIDDEN`：非本域可信纯服务后台（不可重试）
- `DEPENDENCY_UNAVAILABLE`：客户端/存储/窗口或jobs未知，行保留（可重试）
- `VALIDATION`：单批参数或窗口装配不合法（不可重试）
- `INTEGRITY_ERROR`：本域持久outbox材料损坏，未知失败关闭；成功隔离由quarantined计数报告（不可重试）
- `VERSION_MISMATCH`：op不属于opened epoch；公共机制只在合法窗口处理旧代行（不可重试）

- 副作用：单批本域outbox租约/状态推进；仅调用版本化jobs:publishEvent，不执行ready文件删除
- 授权：permission：service；rule：本域后台worker以服务身份调用jobs；不接受外部请求触发
- 并发：每进程一个转发循环；行级租约防多实例重复领取；同subject按outbox序号串行发送
- 幂等：eventId在业务事务内固定；jobs按eventId+payloadHash去重，重复发送返回原确认
- 依赖：`jobs:publishEvent`

## media.BeginUpload

- 级别：约束
- 文件：`modules/media/internal/upload_service.go`
- 作用：开始内容寻址可续传上传

```go
func BeginUpload(ctx context.Context, op OperationContext, input BeginUploadInput) (BeginUploadResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `BeginUploadInput` | 开始内容寻址可续传上传的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BeginUploadResult` | 开始内容寻址可续传上传的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；VERSION_MISMATCH: expectedRevision、对象版本或 dataEpoch 已改变；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 当前media.upload会话和opened epoch先核；kind/caller/actor/site/epoch及原严格输入CanonicalJSON摘要，operationId异材料CONFLICT
2. 配额/名称候选/offset/CAS前核完整旧回执，owner/site/创建epoch一致才返回原UploadSession；旧缺原快照或NULL epoch拒绝，不从mutable会话猜原结果
3. 新操作公共NewWriteContext只允许running；NormalizeOriginalName纯语义，读取site-config版本化配额，生成24小时receiving候选
4. 创建前重核窗口和本域并发/站点配额，普通新临时文件及目录fsync后session/创建epoch/原结果hash同事务，失败不自动重建旧上传

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `CONFLICT`：状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用（不可重试）
- `VERSION_MISMATCH`：expectedRevision、对象版本或 dataEpoch 已改变（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `INTEGRITY_ERROR`：持久原始结果或来源元数据损坏（不可重试）
- `LOCKED`：新操作遇维护或写窗口关闭（可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：上传属于编辑文档功能media.upload；资源库读取/清理media.manage；公开交付仅已公开暴露hash或有效管理员preview
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：actor/caller/site/epoch及原始输入稳定摘要；原成功返回首次快照，旧缺快照/创建epoch不猜
- 依赖：无

## media.CompleteUpload

- 级别：约束
- 文件：`modules/media/internal/upload_service.go`
- 作用：完成hash/MIME验证后发布ready资源

```go
func CompleteUpload(ctx context.Context, op OperationContext, input CompleteUploadInput) (_ CompleteUploadResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `CompleteUploadInput` | 完成hash/MIME验证后发布ready资源的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CompleteUploadResult` | 完成hash/MIME验证后发布ready资源的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；VERSION_MISMATCH: expectedRevision、对象版本或 dataEpoch 已改变；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 当前media.upload本人管理会话与opened epoch先核；kind/caller/actor/site/epoch及原CompleteUploadInput规范摘要，operationId异材料CONFLICT
2. 原完成回执先于新写窗口/revision/expiry读取：来源upload owner/site/创建epoch与hash匹配后，只返回首次Asset快照或首次安全错误；不从当前mutable Asset重建，不要求被同站点去重资源的原creator等于本次上传者
3. 新操作核公共running写窗口、来源同站点owner/创建epoch、receiving/未到期、精确expectedRevision及receivedBytes==expectedBytes；上传互斥边界内先按SQL已提交chunk核前缀/截尾，再HashUpload核完整SHA/长度
4. SniffAssetType验证签名/扩展/类别与有界元数据；ValidateAssetPayload核SVG/scene。确定的VALIDATION/UNSUPPORTED_SCHEMA/UNSUPPORTED_CAPABILITY/INTEGRITY_ERROR用新写窗口和revision CAS，同事务记blocked/revision+1及原安全错误；依赖/取消/未知不猜作校验失败
5. CommitAssetBlob先PREPARED→安全普通暂存复制同时复核SHA/长度→file fsync/rename/两目录fsync；新写窗口再次核epoch/维护，单SQL事务CAS complete/revision、ready元数据、COMMITTED、原成功回执及新资源outbox。Commit未知留所有文件仍报错，同op查回执确认；无文件持久证明不ready

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `CONFLICT`：状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用（不可重试）
- `VERSION_MISMATCH`：expectedRevision、对象版本或 dataEpoch 已改变（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `INTEGRITY_ERROR`：持久回执、来源、字节或元数据损坏（不可重试）
- `UNSUPPORTED_SCHEMA`：画板版本未知（不可重试）
- `UNSUPPORTED_CAPABILITY`：资源格式缺少必需能力（不可重试）
- `LOCKED`：新操作遇维护或屏障（可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：media.upload本人
- 并发：本域upload互斥；完成/拒绝以owner/site/epoch/receiving/revision/字节SQL CAS；每次持久副作用复用公共running窗口
- 幂等：既有upload_receipts中version=1/kind=complete_upload封套绑定固定原成功或安全错误；请求摘要含caller/actor/site/epoch；Begin与Chunk查同一操作绑定，不把封套当Begin结果
- 依赖：`media.CommitAssetBlob`、`media.HashUpload`、`media.NormalizeOriginalName`、`media.PublishAssetEvent`、`media.SniffAssetType`、`media.ValidateAssetPayload`、`media.ValidateDrawingScene`

## media.HashUpload

- 级别：参考
- 文件：`modules/media/internal/upload_service.go`
- 作用：流计算对象真相摘要

```go
func HashUpload(ctx context.Context, op OperationContext, input HashUploadInput) (_ HashUploadResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `HashUploadInput` | 流计算对象真相摘要的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HashUploadResult` | 流计算对象真相摘要的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布；CANCELLED: 请求在持久提交前被取消；已提交则返回原提交回执；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 打开服务生成tmp readonly
2. 固定64KiBbuffer流hash并核长度
3. 取消/期限中止不提交任何ready元数据

**错误**

- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `CANCELLED`：请求在持久提交前被取消；已提交则返回原提交回执（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）

- 副作用：无
- 授权：私有upload完成
- 并发：只在upload完成锁下读
- 幂等：相同bytes同SHA
- 依赖：无

## media.NormalizeOriginalName

- 级别：参考
- 文件：`modules/media/internal/upload_service.go`
- 作用：清理展示文件名而不用于路径

```go
func NormalizeOriginalName(input NormalizeOriginalNameInput) (_ NormalizeOriginalNameResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `input` | `NormalizeOriginalNameInput` | 清理展示文件名而不用于路径的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `NormalizeOriginalNameResult` | 清理展示文件名而不用于路径的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值 |

**步骤**

1. 去路径组件/控制字符/CRLF/双向控制符
2. 保Unicode合法basename，空值拒绝
3. 所有OSpath仍仅服务生成，下载RFC5987编码

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）

- 副作用：无
- 授权：纯函数
- 并发：纯函数，输入视为不可变；可以并发调用
- 幂等：确定性输入产生确定性输出；无持久副作用
- 依赖：无

## media.BuildApplication

- 级别：约束
- 文件：`modules/media/internal/app/wire.go`
- 作用：装配本域存储、客户端、函数路由与worker

```go
func BuildApplication(ctx context.Context, config ServiceConfig) (*Application, error)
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
6. 受信安装opened epoch与真实running写窗口，启动核chunk水位；统一工厂只绑定真实已实现handler，缺其余操作失败并关本地库，不填占位
7. WriteWindow回调第二次runtime读取先核DataEpoch：未知503，已知不等于Build打开epoch为409，再判phase/maintenance；不能只信NewWriteContext第一次view
8. 真实raw jobs客户端同时用于原人工批准CreateJob、公共窄worker适配和v2事件消费适配，生产者响应及content ResourceReferencesChangedPayloadV2 schema由本域规格别名提供；构造事件消费、worker、relay三个背景闭包但只在全量handler/恢复门槛成功后安装，不启动部分应用，循环由平台启动和停止

**错误**

- `VALIDATION` / HTTP 400：配置/缺路由绑定（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：迁移或journal校验失败（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：基础关键依赖、control区或服务身份信任锚不可用（可重试）

- 副作用：打开本域DB/文件资源、注册router和本域worker；失败资源回滚
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：装配单flight；ready前不接受业务；不共享DB或执行外域算法
- 幂等：启动重入按journal和epoch恢复，不新建paid operation
- 依赖：`identity:checkAuthorization`、`media.CloseLocalBlobStore`、`media.ConfigureWriteWindow`、`media.ConsumeEvents`、`media.ExpireUploadSessions`、`media.InstallAssetListingKey`、`media.InstallJobsClient`、`media.InstallLocalBlobStore`、`media.InstallReferenceDecisionClients`、`media.LocalStorageRecovered`、`media.NewMediaBackgroundTasks`、`media.RecoverBlobJournal`、`media.RecoverCleanup`、`media.RecoverUploadChunks`、`media.RelayOutbox`、`media.RunCleanup`
- 其他依赖说明：本域implementation全部x-handler；本域journal恢复函数；site-config.readRuntimeState（本域site-config读取自身权威）

## media.BuildDeliveryManifest

- 级别：约束
- 文件：`modules/media/internal/asset_service.go`
- 作用：给公开/管理员预览返回SHA URLs/srcset/封面

```go
func BuildDeliveryManifest(ctx context.Context, op OperationContext, input BuildDeliveryManifestInput) (_ BuildDeliveryManifestResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `BuildDeliveryManifestInput` | 给公开/管理员预览返回SHA URLs/srcset/封面的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BuildDeliveryManifestResult` | 给公开/管理员预览返回SHA URLs/srcset/封面的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；STALE_RESULT: 事件/计算针对已过期源版本，拒绝覆盖新状态；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 必须公开ref或登录绑定preview二者恰一，content validatePublications/validatePreviewGrant核权威
2. 每assetversion/hash必须ready且属于该精确body/config资源集合，不准任意借preview读文件
3. 公开生成带精确documentId/publishedRevisionId的稳定SHA资源URL，读取仍查当前发布门禁，字节immutable长期缓存；preview独立proofURL/no-store；imagevariants/srcset按exactref

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `STALE_RESULT`：事件/计算针对已过期源版本，拒绝覆盖新状态（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）

- 副作用：无
- 授权：service:public-site；actor/refs必须权威匹配
- 并发：publication验证后传输前再查visible
- 幂等：相同hash公开URL稳定
- 依赖：`content:validatePreviewGrant`、`content:validatePublications`、`media.ReadAsset`

## media.HeadAssetBytes

- 级别：约束
- 文件：`modules/media/internal/asset_service.go`
- 作用：HEAD同GET授权只返header

```go
func HeadAssetBytes(ctx context.Context, op OperationContext, input HeadAssetBytesInput) (HeadAssetBytesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `HeadAssetBytesInput` | HEAD同GET授权只返header的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HeadAssetBytesResult` | HEAD同GET授权只返header的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见 |

**步骤**

1. 执行与GET完全相同scope/state/version校验
2. 不打开全bytes stream
3. 返回ETag/长度/Accept-Ranges/CSP与cachepolicy

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）

- 副作用：无
- 授权：与ReadAssetBytes相同
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：只读
- 依赖：`media.ParseByteRange`

## media.ReadAsset

- 级别：约束
- 文件：`modules/media/internal/asset_service.go`
- 作用：读取资源/variants安全元数据

```go
func ReadAsset(ctx context.Context, op OperationContext, input ReadAssetInput) (ReadAssetResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ReadAssetInput` | 读取资源/variants安全元数据的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadAssetResult` | 读取资源/variants安全元数据的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 仅当前media.read/upload/manage管理会话或静态content/site-config/public-site/localization/knowledge纯服务；域入口当前授权，用户按返回siteId核同站点
2. 核op.dataEpoch与本域受信打开active代次相同；有界读真实assets行，按唯一持久Asset schema校验且索引/id/site/sha/size/type/state一致
3. 只返回ready安全DTO，无路径/内部句柄；deleted/notready为NOT_FOUND，未知持久状态或坏元数据INTEGRITY_ERROR
4. 省略version为当前；提供严格非负Revision且必须等于真实不可变ref.version；当前库仅一版本，不存在历史版本NOT_FOUND，不伪造历史；注册服务调用域仍核返回siteId，不将元数据读取当发布授权

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `INTEGRITY_ERROR`：持久元数据损坏或与索引不符（不可重试）
- `VERSION_MISMATCH`：非当前已打开active代次（不可重试）

- 副作用：无
- 授权：media.read或注册引用/检索service
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：只读
- 依赖：无

## media.ReadAssetBytes

- 级别：约束
- 文件：`modules/media/internal/asset_service.go`
- 作用：鉴权读取immutable bytes和Range

```go
func ReadAssetBytes(ctx context.Context, op OperationContext, input ReadAssetBytesInput) (ReadAssetBytesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ReadAssetBytesInput` | 鉴权读取immutable bytes和Range的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadAssetBytesResult` | 鉴权读取immutable bytes和Range的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布 |

**步骤**

1. 公开请求须带manifest生成的documentId/publishedRevisionId，content当前发布门禁验证visible/matchesCurrent且资产属于该精确body/config引用；草稿仅绑定已登录管理员previewproof，未知关闭
2. AcquireReaderLease与ParseByteRange，读取immutable文件对应offset，保持Content-Length/Range/Accept-Ranges/ETag
3. image/publichash immutable永久缓存；SVG CSP sandbox/nosniff，附件安全Disposition；断开关流释放reader

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）

- 副作用：reader lease/stream
- 授权：anonymous仅绑定仍可见精确发布引用与资源成员关系；管理员preview须已登录主体proof
- 并发：readerlease与final delete共享fence
- 幂等：同version+range确定bytes
- 依赖：`media.HeadAssetBytes`

## media.CancelManualCleanup

- 级别：约束
- 文件：`modules/media/internal/cleanup_service.go`
- 作用：删除前取消人工清理

```go
func CancelManualCleanup(ctx context.Context, op OperationContext, input CancelManualCleanupInput) (_ CancelManualCleanupResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `CancelManualCleanupInput` | 删除前取消人工清理的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CancelManualCleanupResult` | 删除前取消人工清理的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；VERSION_MISMATCH: 活动epoch或扫描/计划水位已改变；INTEGRITY_ERROR: 持久材料、唯一schema、计划摘要、对象fence或来源分页不一致；LOCKED: 资源引用、删除决定、对象水位或未知计划阻止操作；DEPENDENCY_UNAVAILABLE: 权威依赖、完整分页或存储不可用，未知失败关闭；NOT_FOUND: 精确资源或计划不存在 |

**步骤**

1. 核media.manage管理员、已打开epoch及计划同站点；固定actor/site/epoch/planId请求摘要，已存原成功优先，同operationId异材料CONFLICT
2. 无锁取得running窗口，按计划完整资产稳定锁及store互斥，再SQL重读原计划/修订/完整资产，deleted或任一已持久DELETING决定CONFLICT
3. proposed只改cancelled/revision+1；confirmed/waiting要求全部精确delete_pending标记；blocked允许已阻断但仍保留部分本计划标记，逐项核精确对象fence/generation后只恢复本计划pending项，其余项须真实ready或明确属于另一计划；已有DELETING不能取消；plan.revision达公共Revision上限9007199254740991时LOCKED，不收紧逐对象int64水位
4. 计划cancelled和原cancelled=true/hash同事务，原提案回执永久保留；不调用jobs删除，未来任务只能重读已持久取消计划拒绝执行

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `CONFLICT`：状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用（不可重试）
- `VERSION_MISMATCH`：活动epoch或扫描/计划水位已改变（不可重试）
- `INTEGRITY_ERROR`：持久材料、唯一schema、计划摘要、对象fence或来源分页不一致（不可重试）
- `LOCKED`：资源引用、删除决定、对象水位或未知计划阻止操作（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、完整分页或存储不可用，未知失败关闭（可重试）
- `NOT_FOUND`：精确资源或计划不存在（不可重试）

- 副作用：私有事务/文件/receipt/outbox
- 授权：media.manage
- 并发：与executedelete同fence
- 幂等：写请求 operationId+规范请求摘要为唯一键；同键同摘要返回已存结果，同键异摘要 CONFLICT
- 依赖：无

## media.ConfirmManualCleanup

- 级别：约束
- 文件：`modules/media/internal/cleanup_service.go`
- 作用：管理员确认后进入迟到引用保护窗口

```go
func ConfirmManualCleanup(ctx context.Context, op OperationContext, input ConfirmManualCleanupInput) (_ ConfirmManualCleanupResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ConfirmManualCleanupInput` | 管理员确认后进入迟到引用保护窗口的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ConfirmManualCleanupResult` | 管理员确认后进入迟到引用保护窗口的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；VERSION_MISMATCH: expectedRevision、对象版本或 dataEpoch 已改变；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 当前media.manage管理员/同站点与opened epoch后，按同operationId/caller/actor/site/epoch/输入摘要读取独立批准桥接；原waiting成功只返回固定原结果，其他kind占用操作拒绝，不从mutable计划重建
2. 新批准只接受原proposed且expectedRevision/confirmationHash精确匹配；readCleanupPlan复核原扫描摘要、历史风险集合及不可变完整资产，历史非空须明确acknowledgeHistoryLoss
3. 所有RPC无asset/store锁：重新ValidateCleanupSources读取两源完整固定水位与本地pending；快照必须逐字节规范等于原扫描，current/pin出现则原proposed计划CAS blocked且不写批准；其他水位/历史/资产变化拒绝并要求新提案，未知绝不生成授权
4. 重新公共running写窗口，再计划完整assetId稳定序锁→store→SQL，重读原plan/revision/精确扫描及原批准；逐资产核ready、同原fence/generation、无DELETING/任何marks/current entries/pending pins，任何变化失败关闭
5. 同事务提升逐资产fence/generation、写delete_pending及精确manual_cleanup_marks、计划confirmed/revision+1与批准对象；批准对象绑定原输入/批准人/原root/固定UTC confirmedAt及notBefore≥confirmedAt+24h/完整精确marks；manual_cleanup_assets原扫描不覆盖
6. 批准事务提交后释放全部业务锁；独立只读SQL快照重核完整confirmed计划/marks，显式Rollback结束后，按持久原operationId/root/dedupeKey/ObjectRef/notBefore调用jobs:createJob真实延迟入队。任何网络/提交未知保留confirmed及原批准，同键重试，绝不生成新的批准或任务输入
7. 任务成功须唯一jobs CreateJobResult schema、queued及原operationId一致；重新写窗口及完整asset锁→store→SQL核同原批准、完整计划/marks；同事务保存原AcceptedJob并以confirmed修订CAS waiting/revision+1及固定原成功结果。并发Cancel/Acquire已取消时仅保存原任务回执，不复活计划、不返回未完成确认成功
8. 原批准与回执永久保留；执行另核当前waiting/原任务回执/原批准/notBefore/精确marks及最终两源检查，旧对象本身不是删除许可

**错误**

- `FORBIDDEN`：主体没有media.manage或跨站点（不可重试）
- `NOT_FOUND`：原人工计划不存在（不可重试）
- `CONFLICT`：计划非proposed、确认材料/operationId冲突或已取消（不可重试）
- `VERSION_MISMATCH`：原扫描/expectedRevision/asset/source水位或dataEpoch变化（不可重试）
- `LOCKED`：新引用/pending保护/标记/DELETING或水位耗尽阻止确认（不可重试）
- `INTEGRITY_ERROR`：原扫描/批准/标记或任务回执损坏、不符合唯一schema（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖/任务提交/存储未知，不授予删除许可（可重试）

- 副作用：只追加人工批准与任务桥接、plan revision CAS、精确marks/delete_pending；无bytes删除
- 授权：permission：media.manage；rule：当前同站点有media.manage或superadmin的已验证管理员，必须人工明确确认原摘要与历史风险；jobs提交派生固定media纯服务身份且清除原用户委托
- 并发：权威/运行/jobs RPC均无asset/store锁；完整assetId稳定序→store→SQL；plan revision及逐对象fence/generation CAS
- 幂等：一个plan只接受一次持久人工批准；同operationId/原摘要恢复原批准与同jobs dedupe，不重置notBefore；原waiting结果固定
- 依赖：`media.ValidateCleanupSources`、`jobs:createJob`

## media.ListCleanupPlans

- 级别：约束
- 文件：`modules/media/internal/cleanup_service.go`
- 作用：列出待确认、已确认和等待保护窗口的人工清理计划，供后台查看和撤销

```go
func ListCleanupPlans(ctx context.Context, op OperationContext, _ ListCleanupPlansInput) (_ ListCleanupPlansResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ListCleanupPlansInput` | 无参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListCleanupPlansResult` | 还没结束的计划 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 只允许本站持有media.manage的管理员
2. 读取本站本代次state为proposed、confirmed、waiting的计划，按创建时间从新到旧最多100个
3. 逐个核对计划原文摘要与索引字段后返回；损坏的计划报完整性错误，不跳过

**错误**

- `FORBIDDEN`：非当前本站media.manage管理员（不可重试）
- `VERSION_MISMATCH`：opened epoch、本地或引用来源水位改变，须重头分页（可重试）
- `INTEGRITY_ERROR`：持久Asset/索引/fence/generation或权威材料损坏（不可重试）
- `DEPENDENCY_UNAVAILABLE`：存储/密钥/权威来源未知，或风险响应预算超限（可重试）

- 副作用：无，只读
- 授权：当前本站media.manage或superadmin管理员，HTTP仅portal
- 并发：只读
- 幂等：只读
- 依赖：无

## media.ListUnusedAssets

- 级别：约束
- 文件：`modules/media/internal/cleanup_service.go`
- 作用：后台单列当前未引用文件

```go
func ListUnusedAssets(ctx context.Context, op OperationContext, input ListUnusedAssetsInput) (ListUnusedAssetsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ListUnusedAssetsInput` | 后台单列当前未引用文件的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListUnusedAssetsResult` | 后台单列当前未引用文件的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 使用同一真实资产目录和签名分页，保留既有可选kind，当前本站media.manage/同opened epoch；只扫描ready候选，每次最多limit条并读取一条lookahead
2. 本地只读快照显式结束后逐候选ValidateCleanupSources(expectedGeneration)；content/site-config均完整且两个来源全页及跨页固定水位，任一来源未知、分页变化或材料错误直接失败关闭，不输出部分未引用结论
3. current/pending非空排除；pending即使到期或expiry未知仍保护。仅safe候选加入输出，其真实content历史文档ID唯一排序汇总，不静默丢历史风险；超过10000风险响应预算明确要求减小limit
4. 全部回源后独立本地只读快照重核列表水位及完整候选Asset/ref/revision/ready/fence/generation，变化要求从头分页；所有RPC/签名在SQL和业务锁外
5. 游标按最后扫描候选前进，不按最后匹配资产。空匹配页可hasMore=true且nextCursor前进，最终页才hasMore=false；本地完全无候选可直接返回空，不宣称任何实际资产未引用
6. 只展示，不生成批准/计划，不触发模型、任务或删除；后续确认/执行仍须重新完整核源及人工授权

**错误**

- `FORBIDDEN`：非当前本站media.manage管理员（不可重试）
- `VALIDATION`：游标签名/scope/版本或严格查询参数不合法（不可重试）
- `VERSION_MISMATCH`：opened epoch、本地或引用来源水位改变，须重头分页（可重试）
- `INTEGRITY_ERROR`：持久Asset/索引/fence/generation或权威材料损坏（不可重试）
- `DEPENDENCY_UNAVAILABLE`：存储/密钥/权威来源未知，或风险响应预算超限（可重试）
- `NOT_FOUND`：候选资产或权威来源在回源期间消失，不能当作未引用（不可重试）
- `LOCKED`：候选进入不可清理状态或权威源锁定，不能当作未引用（可重试）

- 副作用：无
- 授权：当前本站media.manage或superadmin管理员，HTTP仅portal；每页经平台当前授权，游标仅位置不代替权限
- 并发：本地短只读快照→全部锁外源RPC→独立本地复核→SQL外签名；不用一条长事务跨RPC
- 幂等：按候选稳定keyset，固定本地与两个来源水位，任一变化从头，不缓存删除许可
- 依赖：`media.ValidateCleanupSources`

## media.ProposeManualCleanup

- 级别：约束
- 文件：`modules/media/internal/cleanup_service.go`
- 作用：人工清理前生成精确风险计划

```go
func ProposeManualCleanup(ctx context.Context, op OperationContext, input ProposeManualCleanupInput) (_ ProposeManualCleanupResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ProposeManualCleanupInput` | 人工清理前生成精确风险计划的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ProposeManualCleanupResult` | 人工清理前生成精确风险计划的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；VERSION_MISMATCH: expectedRevision、对象版本或 dataEpoch 已改变；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许；INTEGRITY_ERROR: 持久材料、唯一schema、计划摘要、对象fence或来源分页不一致；LOCKED: 资源引用、删除决定、对象水位或未知计划阻止操作 |

**步骤**

1. 核media.manage管理员、同站点及已打开epoch；固定caller/actor/site/epoch/完整输入规范摘要，同operationId先回原plan结果/hash，不借mutable计划重建
2. 对assetId升序唯一精确资产逐个调用ValidateCleanupSources；仅真实ready且current/pending0、完整源水位，历史文档单独汇总风险；未知失败关闭；单计划原扫描材料合计最多16MiB，超出明确要求分批
3. 无锁回源后先取得新running窗口，再按全部assetId稳定锁及store互斥，在SQL重核asset/ref/fence/generation与pending/current保护；任何扫描后变化拒绝
4. 同事务写proposed plan revision=0、精确资产/逐对象fence/generation/完整source快照、confirmationHash和原结果/hash；notBefore仅提案展示值，未来确认须重定至少24h；不标delete_pending、不删bytes、不自动确认

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `CONFLICT`：状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用（不可重试）
- `VERSION_MISMATCH`：expectedRevision、对象版本或 dataEpoch 已改变（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `INTEGRITY_ERROR`：持久材料、唯一schema、计划摘要、对象fence或来源分页不一致（不可重试）
- `LOCKED`：资源引用、删除决定、对象水位或未知计划阻止操作（不可重试）

- 副作用：人工清理计划metadata
- 授权：media.manage
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：operationId复用精确plan
- 依赖：`media.ValidateCleanupSources`

## media.CreateAssetGroup

- 级别：约束
- 文件：`modules/media/internal/library_service.go`
- 作用：管理本站资源分组，不移动物理文件，不改变字节引用

```go
func CreateAssetGroup(ctx context.Context, op OperationContext, input CreateAssetGroupInput) (CreateAssetGroupResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ListAssetsInput` | 资源库按类别列安全元数据的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListAssetsResult` | 资源库按类别列安全元数据的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值 |

**步骤**

1. 校验当前站点、数据代次与资源管理或读取权限
2. 在本域事务读取或修改资源分组；删除分组时资源移入未分组，不删文件
3. 返回分组或操作结果；不把分组写入公开资源引用

**错误**

- `FORBIDDEN`：非当前本站media.manage管理员（不可重试）
- `VALIDATION`：游标签名/scope/版本或严格查询参数不合法（不可重试）
- `VERSION_MISMATCH`：opened epoch、本地或引用来源水位改变，须重头分页（可重试）
- `INTEGRITY_ERROR`：持久Asset/索引/fence/generation或权威材料损坏（不可重试）
- `DEPENDENCY_UNAVAILABLE`：存储/密钥/权威来源未知，或风险响应预算超限（可重试）

- 副作用：无
- 授权：当前本站media.manage或superadmin管理员，HTTP仅portal；每页经平台当前授权，游标仅位置不代替权限
- 并发：本地短只读一致快照；签名密钥IO在SQL外，无asset/store锁
- 幂等：同查询同水位稳定keyset，无业务写入
- 依赖：无

## media.DeleteAssetGroup

- 级别：约束
- 文件：`modules/media/internal/library_service.go`
- 作用：管理本站资源分组，不移动物理文件，不改变字节引用

```go
func DeleteAssetGroup(ctx context.Context, op OperationContext, input DeleteAssetGroupInput) (DeleteAssetGroupResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ListAssetsInput` | 资源库按类别列安全元数据的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListAssetsResult` | 资源库按类别列安全元数据的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值 |

**步骤**

1. 校验当前站点、数据代次与资源管理或读取权限
2. 在本域事务读取或修改资源分组；删除分组时资源移入未分组，不删文件
3. 返回分组或操作结果；不把分组写入公开资源引用

**错误**

- `FORBIDDEN`：非当前本站media.manage管理员（不可重试）
- `VALIDATION`：游标签名/scope/版本或严格查询参数不合法（不可重试）
- `VERSION_MISMATCH`：opened epoch、本地或引用来源水位改变，须重头分页（可重试）
- `INTEGRITY_ERROR`：持久Asset/索引/fence/generation或权威材料损坏（不可重试）
- `DEPENDENCY_UNAVAILABLE`：存储/密钥/权威来源未知，或风险响应预算超限（可重试）

- 副作用：无
- 授权：当前本站media.manage或superadmin管理员，HTTP仅portal；每页经平台当前授权，游标仅位置不代替权限
- 并发：本地短只读一致快照；签名密钥IO在SQL外，无asset/store锁
- 幂等：同查询同水位稳定keyset，无业务写入
- 依赖：无

## media.InstallAssetListingKey

- 级别：参考
- 文件：`modules/media/internal/library_service.go`
- 作用：装配资源库分页游标的签名密钥

```go
func InstallAssetListingKey(key platform.SigningKey) error
```

**输入**

无

**输出**

无

**步骤**

1. 由可信启动链注入签名密钥
2. 后续分页只使用该密钥验证游标

**错误**

- 无

- 副作用：无
- 授权：由服务入口校验
- 并发：本域私有存储
- 幂等：按原操作标识
- 依赖：无

## media.ListAssetGroups

- 级别：约束
- 文件：`modules/media/internal/library_service.go`
- 作用：管理本站资源分组，不移动物理文件，不改变字节引用

```go
func ListAssetGroups(ctx context.Context, op OperationContext, input ListAssetGroupsInput) (ListAssetGroupsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ListAssetsInput` | 资源库按类别列安全元数据的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListAssetsResult` | 资源库按类别列安全元数据的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值 |

**步骤**

1. 校验当前站点、数据代次与资源管理或读取权限
2. 在本域事务读取或修改资源分组；删除分组时资源移入未分组，不删文件
3. 返回分组或操作结果；不把分组写入公开资源引用

**错误**

- `FORBIDDEN`：非当前本站media.manage管理员（不可重试）
- `VALIDATION`：游标签名/scope/版本或严格查询参数不合法（不可重试）
- `VERSION_MISMATCH`：opened epoch、本地或引用来源水位改变，须重头分页（可重试）
- `INTEGRITY_ERROR`：持久Asset/索引/fence/generation或权威材料损坏（不可重试）
- `DEPENDENCY_UNAVAILABLE`：存储/密钥/权威来源未知，或风险响应预算超限（可重试）

- 副作用：无
- 授权：当前本站media.manage或superadmin管理员，HTTP仅portal；每页经平台当前授权，游标仅位置不代替权限
- 并发：本地短只读一致快照；签名密钥IO在SQL外，无asset/store锁
- 幂等：同查询同水位稳定keyset，无业务写入
- 依赖：无

## media.ListAssets

- 级别：约束
- 文件：`modules/media/internal/library_service.go`
- 作用：资源库按类别列真实安全元数据，引用详情独立读取

```go
func ListAssets(ctx context.Context, op OperationContext, input ListAssetsInput) (ListAssetsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ListAssetsInput` | 资源库按类别列安全元数据的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListAssetsResult` | 资源库按类别列安全元数据的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值 |

**步骤**

1. 当前本站media.manage管理员，cleanupStore核opened epoch，受信启动已装配原服务签名key；输入边界严格limit/kind，缺省limit归一为20
2. 平台VerifyCursor在SQL外校验专用scope绑定caller/actor/site/epoch/session及权限修订/limit/kind/普通或unused类别；严格首版规范载荷、排序位置和int64本地水位，未知或串用拒绝
3. 短只读SQL快照读取独立asset_listing_state与最多limit+1条真实Asset/fence/generation，按kind/createdAt/assetId稳定keyset；当前站点及kind筛选，不从上传会话合成资源。游标水位变化要求从头分页，schema/索引/对象水位损坏失败关闭
4. 只读快照显式结束后平台SignCursor签发下一页；返回原安全Asset，不泄露私有路径/句柄，不增加虚构引用摘要，引用详情独立ReadAssetReferences
5. 不调用模型、批准、worker、清理或写入业务状态，列表从不代替人工删除授权

**错误**

- `FORBIDDEN`：非当前本站media.manage管理员（不可重试）
- `VALIDATION`：游标签名/scope/版本或严格查询参数不合法（不可重试）
- `VERSION_MISMATCH`：opened epoch、本地或引用来源水位改变，须重头分页（可重试）
- `INTEGRITY_ERROR`：持久Asset/索引/fence/generation或权威材料损坏（不可重试）
- `DEPENDENCY_UNAVAILABLE`：存储/密钥/权威来源未知，或风险响应预算超限（可重试）

- 副作用：无
- 授权：当前本站media.manage或superadmin管理员，HTTP仅portal；每页经平台当前授权，游标仅位置不代替权限
- 并发：本地短只读一致快照；签名密钥IO在SQL外，无asset/store锁
- 幂等：同查询同水位稳定keyset，无业务写入
- 依赖：无

## media.SetAssetGroup

- 级别：约束
- 文件：`modules/media/internal/library_service.go`
- 作用：管理本站资源分组，不移动物理文件，不改变字节引用

```go
func SetAssetGroup(ctx context.Context, op OperationContext, input SetAssetGroupInput) (SetAssetGroupResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ListAssetsInput` | 资源库按类别列安全元数据的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ListAssetsResult` | 资源库按类别列安全元数据的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值 |

**步骤**

1. 校验当前站点、数据代次与资源管理或读取权限
2. 在本域事务读取或修改资源分组；删除分组时资源移入未分组，不删文件
3. 返回分组或操作结果；不把分组写入公开资源引用

**错误**

- `FORBIDDEN`：非当前本站media.manage管理员（不可重试）
- `VALIDATION`：游标签名/scope/版本或严格查询参数不合法（不可重试）
- `VERSION_MISMATCH`：opened epoch、本地或引用来源水位改变，须重头分页（可重试）
- `INTEGRITY_ERROR`：持久Asset/索引/fence/generation或权威材料损坏（不可重试）
- `DEPENDENCY_UNAVAILABLE`：存储/密钥/权威来源未知，或风险响应预算超限（可重试）

- 副作用：无
- 授权：当前本站media.manage或superadmin管理员，HTTP仅portal；每页经平台当前授权，游标仅位置不代替权限
- 并发：本地短只读一致快照；签名密钥IO在SQL外，无asset/store锁
- 幂等：同查询同水位稳定keyset，无业务写入
- 依赖：无

## media.ExpireUploadSessions

- 级别：参考
- 文件：`modules/media/internal/maintenance.go`
- 作用：回收超过24小时的未完成上传

```go
func ExpireUploadSessions(ctx context.Context, op OperationContext, input ExpireUploadSessionsInput) (ExpireUploadSessionsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ExpireUploadSessionsInput` | 仅回收过期未完成临时字节的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ExpireUploadSessionsResult` | 仅回收过期未完成临时字节的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 持久化expired与删除意图
2. 删除本域生成的临时文件并记录完成

**错误**

- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）

- 副作用：receiving临时文件删除，ready不自动删除
- 授权：service:media maintenance
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：expired去重
- 依赖：无

## media.Health

- 级别：约束
- 文件：`modules/media/internal/transport/server.go`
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

## media.Ready

- 级别：约束
- 文件：`modules/media/internal/transport/server.go`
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

## media.InstallJobsClient

- 级别：参考
- 文件：`modules/media/internal/store.go`
- 作用：媒体域InstallJobsClient

```go
func InstallJobsClient(client *gen.JobsClient) error
```

**输入**

无

**输出**

无

**步骤**

1. 媒体域InstallJobsClient

**错误**

- 无

- 副作用：无
- 授权：本域受信入口
- 并发：服务私有存储
- 幂等：按原操作标识重入
- 依赖：无

## media.InstallReferenceDecisionClients

- 级别：参考
- 文件：`modules/media/internal/reference_decision_client.go`
- 作用：构造期在已打开store安装生成的固定content/site-config只读源客户端

```go
func InstallReferenceDecisionClients(content *gen.ContentClient, config *gen.SiteConfigClient) error
```

**输入**

无

**输出**

无

**步骤**

1. 构造期在已打开store安装生成的固定content/site-config只读源客户端

**错误**

- 无

- 副作用：无
- 授权：固定来源纯服务已在引用入口核实；schema仅边界/持久与远端材料处核
- 并发：源决定RPC与运行窗口不持业务锁；sourceOperation→sourceObject→asset升序→store→SQL
- 幂等：完整来源绑定与终局原回执，不从mutable状态重建
- 依赖：`content:listResourceReferences`、`content:readReferenceDecision`、`site-config:listResourceReferences`、`site-config:readHomeReferenceDecision`

## media.ParseByteRange

- 级别：参考
- 文件：`modules/media/internal/chunk_writer.go`
- 作用：规范Range支持iOS视频

```go
func ParseByteRange(input ParseByteRangeInput) (ParseByteRangeResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `input` | `ParseByteRangeInput` | 规范Range支持iOS视频的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ParseByteRangeResult` | 规范Range支持iOS视频的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值 |

**步骤**

1. 无range或If-Range不匹配返回完整200
2. 仅单bytes范围支持N-M/N-/-N，归一到总长度，末端截断
3. 多范围/语法错误/不可满足返回VALIDATION映射416和Content-Range bytes */total

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）

- 副作用：无
- 授权：纯函数
- 并发：纯函数，输入视为不可变；可以并发调用
- 幂等：确定性输入产生确定性输出；无持久副作用
- 依赖：无

## media.PutUploadChunk

- 级别：约束
- 文件：`modules/media/internal/chunk_writer.go`
- 作用：顺序原子写有界上传块

```go
func PutUploadChunk(ctx context.Context, op OperationContext, input PutUploadChunkInput) (PutUploadChunkResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `PutUploadChunkInput` | 顺序原子写有界上传块的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PutUploadChunkResult` | 顺序原子写有界上传块的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；VERSION_MISMATCH: expectedRevision、对象版本或 dataEpoch 已改变；CONFLICT: 状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 当前media.upload管理会话、同站点本人且op.dataEpoch等于受信打开active代次；先核同op已绑定的actor/site/epoch/upload/稳定摘要，成功只读返回原UploadSession，不重查当前quota/offset/CAS/不消费reader
2. 新/未完成先由公共NewWriteContext取得真实running窗口，维护直接LOCKED；upload独占下核receiving/expiry/offset/expectedRevision及创建epoch，旧NULL epoch不猜测继续
3. HTTP明确Content-Length 1..8MiB绑定内部io.Reader；有界读length+1，精确长度与SHA一致才fsync私有临时chunk。摘要固定upload/offset/length/sha/expectedRevision，不含reader或新时钟
4. 完整材料/私有stage标识PREPARED先持久，再按SQL权威offset截去未提交尾并追加已核chunk、fsync；确认窗口仍running后offset+revision CAS与COMMITTED原结果/hash同SQL事务
5. 崩溃后或下次写前只按已提交SQL水位截尾，短文件/坏材料失败关闭；未提交prepared/temp保留或隔离，不计数成功，不自动发布ready
6. 整条HTTP链公共硬body预算优先413 BUDGET_EXCEEDED；预算内缺失/未知或不合法Content-Length为400，内部不复制入口schema

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `VERSION_MISMATCH`：expectedRevision、对象版本或 dataEpoch 已改变（不可重试）
- `CONFLICT`：状态冲突、唯一约束冲突或 operationId 被不同请求摘要复用（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `FORBIDDEN`：非当前上传权限或非本人（不可重试）
- `NOT_FOUND`：上传不存在（不可重试）
- `LOCKED`：维护或安全写窗口关闭（可重试）
- `BUDGET_EXCEEDED`：公共HTTP入口body硬预算超限，优先于长度schema错误（不可重试）

- 副作用：本域有界临时chunk、fsync、准备决定、上传offset/CAS和原始操作回执；不发布资源或事件
- 授权：media.upload当前管理会话且仅同站点上传者；当前授权/epoch先于旧成功回放
- 并发：uploadId独占，offset更新同journal事务
- 幂等：operationId绑定actor/site/epoch/upload及稳定业务hash；原成功返回原不可变UploadSession回执，异材料CONFLICT
- 依赖：无

## media.RecoverUploadChunks

- 级别：参考
- 文件：`modules/media/internal/chunk_writer.go`
- 作用：受信启动只按SQL确认水位核前缀/截尾，不自动计数PREPARED；旧NULL epoch保留不可续传

```go
func RecoverUploadChunks(ctx context.Context,op OperationContext) error
```

**输入**

无

**输出**

无

**步骤**

1. 受信启动只按SQL确认水位核前缀/截尾，不自动计数PREPARED；旧NULL epoch保留不可续传

**错误**

- 无

- 副作用：无
- 授权：受信装配或已授权调用链；入口身份/schema一次，文件/epoch/CAS由本边界负责
- 并发：本域私有store互斥及SQL CAS
- 幂等：原来源及规范摘要绑定，未知失败关闭
- 依赖：无

## media.ReadAssetReferences

- 级别：约束
- 文件：`modules/media/internal/reference_reader.go`
- 作用：列哪些文档当前/历史引用资源

```go
func ReadAssetReferences(ctx context.Context, op OperationContext, input ReadAssetReferencesInput) (_ ReadAssetReferencesResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ReadAssetReferencesInput` | 列哪些文档当前/历史引用资源的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadAssetReferencesResult` | 列哪些文档当前/历史引用资源的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | FORBIDDEN: 主体没有所需操作权限，或站点/资源作用域不匹配；NOT_FOUND: 资源不存在或在当前主体作用域中不可见；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许；VERSION_MISMATCH: 活动epoch或扫描/计划水位已改变；INTEGRITY_ERROR: 持久材料、唯一schema、计划摘要、对象fence或来源分页不一致；LOCKED: 资源引用、删除决定、对象水位或未知计划阻止操作 |

**步骤**

1. 核media.manage管理员或本域纯服务worker与已打开epoch，读取真实同站点ready/delete_pending不可变资源及逐对象generation；不把deleted/未知当作空引用
2. 无本地锁按固定content/site-config生成客户端读取assetId过滤的全部分页；派生media纯服务op并清原proof/用户委托，保留epoch/root/deadline；每源所有页面watermark必须一致、cursor前进、分页完整，总集合不得超唯一snapshot预算
3. content保留retained=true的current_draft/current_published映射current、history映射history，blockId作referenceId；site-config只接受对应来源confirmed且expiresAt=null的current/history；每项精确asset相等，重复同材料去重、冲突失败关闭
4. 回源后重新核本地asset/generation未变，合并真实pending pin原材料（过期不擅自释放）；去重身份包含sourceService/sourceObjectId/sourceRevisionId/sourceVersion/referenceId/kind，保留合法不同单调版本，只有同身份异材料才损坏；精确相同draft/published投影可合并；完整引用排序及两个complete水位通过唯一schema，未知/未完整失败关闭
5. content远端pending_pin与本地原pin按完整来源身份（含sourceVersion）去重；两条均未confirmed的pending仅允许expiry投影差异，去expiry后完整规范字段尤其Asset必须一致；任一未知expiry保留nil，两个已知取真实较晚展示；不改写/续期/释放任何原pin，过期仍保护；其他材料矛盾失败关闭，current/history仍严格一致

**错误**

- `FORBIDDEN`：主体没有所需操作权限，或站点/资源作用域不匹配（不可重试）
- `NOT_FOUND`：资源不存在或在当前主体作用域中不可见（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `VERSION_MISMATCH`：活动epoch或扫描/计划水位已改变（不可重试）
- `INTEGRITY_ERROR`：持久材料、唯一schema、计划摘要、对象fence或来源分页不一致（不可重试）
- `LOCKED`：资源引用、删除决定、对象水位或未知计划阻止操作（不可重试）

- 副作用：无
- 授权：media.manage
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：只读
- 依赖：`content:listResourceReferences`、`media.ReadAssetReferences`、`media.ValidateCleanupSources`、`site-config:listResourceReferences`

## media.ValidateCleanupSources

- 级别：参考
- 文件：`modules/media/internal/reference_reader.go`
- 作用：确认所有权威引用源后才认定可清理

```go
func ValidateCleanupSources(ctx context.Context, op OperationContext, input ValidateCleanupSourcesInput) (_ ValidateCleanupSourcesResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ValidateCleanupSourcesInput` | 确认所有权威引用源后才认定可清理的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidateCleanupSourcesResult` | 确认所有权威引用源后才认定可清理的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许；VERSION_MISMATCH: expectedRevision、对象版本或 dataEpoch 已改变 |

**步骤**

1. 调用ReadAssetReferences完整读取content/site-config与本地pending保护，expectedGeneration非null必须等于真实逐对象水位
2. snapshot恰有content/site-config两个complete水位且current集合为空才safeToDelete=true，pending_pin同样阻止；history只保留风险提示，未知/未完整不得返回safe=true

**错误**

- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）
- `VERSION_MISMATCH`：expectedRevision、对象版本或 dataEpoch 已改变（不可重试）

- 副作用：无
- 授权：media私有人工清理流程
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：只读
- 依赖：`media.ReadAssetReferences`

## media.RecoverBlobJournal

- 级别：参考
- 文件：`modules/media/internal/blob_recovery.go`
- 作用：恢复blob完成/删除持久日志

```go
func RecoverBlobJournal(ctx context.Context, op OperationContext, input RecoverBlobJournalInput) (RecoverBlobJournalResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `RecoverBlobJournalInput` | 恢复blob完成/删除持久日志的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RecoverBlobJournalResult` | 恢复blob完成/删除持久日志的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布；DEPENDENCY_UNAVAILABLE: 权威依赖、存储或密钥不可用；不可把未知状态当允许 |

**步骤**

1. 启动exclusive先恢复明确人工批准且同opened epoch的DELETING，未知/跨epoch失败关闭
2. 每条DELETING必须对应完整原执行与终局；COMMITTED ready/delete_pending核真实bytes，deleted核完整原人工终局证明
3. PREPARED孤儿隔离，ready/delete_pending共享bytes保留，不按年龄扫描ready

**错误**

- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `DEPENDENCY_UNAVAILABLE`：权威依赖、存储或密钥不可用；不可把未知状态当允许（可重试）

- 副作用：本域日志与孤儿隔离
- 授权：service:media启动控制
- 并发：exclusive gate
- 幂等：重复不产生新delete授权
- 依赖：无

## media.RecoverCleanup

- 级别：约束
- 文件：`modules/media/internal/cleanup_runner.go`
- 作用：启动前恢复已持久清理决定

```go
func RecoverCleanup(ctx context.Context, op OperationContext) error
```

**输入**

无

**输出**

无

**步骤**

1. 迁移旧版已确认计划
2. 收敛已持久删除决定
3. 保留尚未到期的保护窗口

**错误**

- 无

- 副作用：无
- 授权：本域受信入口
- 并发：服务私有存储
- 幂等：按原操作标识重入
- 依赖：`media.RunCleanup`、`media.RecoverBlobJournal`

## media.RunCleanup

- 级别：约束
- 文件：`modules/media/internal/cleanup_runner.go`
- 作用：到期后在本域执行已人工批准的清理计划

```go
func RunCleanup(ctx context.Context, op OperationContext) error
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 后台取消与截止 | 按运行窗口执行 |
| `op` | `OperationContext` | 本域服务身份与数据代次 | 仅接受media可信后台 |

**输出**

无

**步骤**

1. 读取保护期已结束的waiting计划
2. 重新核对完整引用与下载租约
3. 持久化逐资源删除决定并删除文件，发布终局事件

**错误**

- 无

- 副作用：删除已批准资源
- 授权：仅本域受信后台
- 并发：按资产锁与计划修订串行
- 幂等：已持久删除决定可重入
- 依赖：`media.ConfirmManualCleanup`、`media.RecoverCleanup`

## media.SniffAssetType

- 级别：参考
- 文件：`modules/media/internal/mime_validator.go`
- 作用：从字节识别类型

```go
func SniffAssetType(ctx context.Context, op OperationContext, input SniffAssetTypeInput) (SniffAssetTypeResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `SniffAssetTypeInput` | 从字节识别类型的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `SniffAssetTypeResult` | 从字节识别类型的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布；UNSUPPORTED_CAPABILITY: 当前依赖不提供声明的必需能力 |

**步骤**

1. 已受信上传只经OpenUpload安全普通文件读取；附件一律application/octet-stream下载，忽略claimedMediaType；其他资源签名/类别与扩展不一致明确拒绝
2. PNG/JPEG/GIF/WebP/AVIF只读容器/尺寸/动画声明；单维1..100000，JPEG头读取≤16MiB，容器节点/块≤65536，BMFF box≤16384且嵌套≤12，非媒体载荷元数据≤16MiB；不解码像素或重编码
3. MP4只接受isom/iso2/iso4/iso5/iso6/mp41/mp42/avc1/M4V品牌及H.264/AV1/VP9视频和AAC/Opus样本声明；WebM仅webm DocType与VP8/VP9/AV1及Opus/Vorbis，禁止压缩/加密轨道，未知编码明确提示；不解码帧或调用ffmpeg
4. 返回确证MIME/kind/animated及图片width/height；SVG/scene/视频不伪造尺寸，交后续payload核语义

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）
- `UNSUPPORTED_CAPABILITY`：当前依赖不提供声明的必需能力（不可重试）

- 副作用：无
- 授权：私有payload验证
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：纯读取
- 依赖：无

## media.ValidateAssetPayload

- 级别：参考
- 文件：`modules/media/internal/payload_validator.go`
- 作用：验证SVG/场景/附件/视频安全交付

```go
func ValidateAssetPayload(ctx context.Context, op OperationContext, input ValidateAssetPayloadInput) (ValidateAssetPayloadResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ValidateAssetPayloadInput` | 验证SVG/场景/附件/视频安全交付的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidateAssetPayloadResult` | 验证SVG/场景/附件/视频安全交付的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；UNSUPPORTED_SCHEMA: 版本或块 schema 不受支持；禁止静默丢弃未知属性；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布 |

**步骤**

1. 附件只接受application/octet-stream，后续交付必须attachment+nosniff；非SVG/scene字节类型已由SniffAssetType验证，不重复全链身份/schema
2. SVG≤16MiB、节点≤200000/深度≤128有界XML，拒DTD/entity/处理指令、脚本/事件/foreignObject、未知元素与网络资源；href仅本地片段、受限raster data URL或安全a链接，样式仅本地片段及≤2MiB内嵌woff2，拒混淆/网络载入
3. SVG原字节保持且返回cspSandbox=true，交付必须sandbox+nosniff且不内联；scene≤64MiB按ValidateDrawingScene验证，保留全部受支持字段；服务不处理像素/视频帧或转码

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `UNSUPPORTED_SCHEMA`：版本或块 schema 不受支持；禁止静默丢弃未知属性（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）

- 副作用：无
- 授权：私有payload验证
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：只读
- 依赖：`media.ValidateDrawingScene`

## media.ValidateDrawingScene

- 级别：参考
- 文件：`modules/media/internal/payload_validator.go`
- 作用：校验Excalidraw场景和提取文字

```go
func ValidateDrawingScene(ctx context.Context, op OperationContext, input ValidateDrawingSceneInput) (_ ValidateDrawingSceneResult, caught error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 调用方、委托主体、operationId、期限与 dataEpoch；服务边界验签且禁止浏览器自造 | deadline 未过期；dataEpoch 与 site-config 活动 epoch 一致；权限按资源再次检查 |
| `input` | `ValidateDrawingSceneInput` | 校验Excalidraw场景和提取文字的已声明参数 | 必须通过 types.json 对应 schema；拒绝未知字段；字节/范围/空值按 schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidateDrawingSceneResult` | 校验Excalidraw场景和提取文字的完整成功值 | 无 error 时才有效；满足 types.json schema |
| `error` | `Error` | 失败时 result 无效，返回标准 Problem；已提交但客户端超时必须用相同 operationId 查询/重试 | VALIDATION: 字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值；UNSUPPORTED_SCHEMA: 版本或块 schema 不受支持；禁止静默丢弃未知属性；INTEGRITY_ERROR: 哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布 |

**步骤**

1. 原DrawingScene schema经OpenAPI components引用进入唯一生成PayloadValidationSpec，由平台NewPayloadValidator完整验证；版本只接受2，未知字段/类型/坐标原schema拒绝，files等价additionalProperties值schema+propertyNames模式不改变持久版本
2. Drawing专属语义核文件键原精确^[A-Za-z0-9._:-]{1,128}$与key/id一致、元素ID唯一、frame/bound/container/binding/file存在与类型、frame无环、group无重复、freedraw压力长度与points一致
3. files只受限raster base64 data URL≤32MiB，MIME与签名及元数据一致，禁止SVG/外部URL；元素链接仅http/https/mailto，不执行HTML；按原element顺序收非deleted text，≤1048576字符，不写日志
4. 运行校验仅使用x-runtime-payload-schemas登记并由make gen生成的PayloadValidationSpec自包含闭包，不从已被HTTP prune的GetSwagger读取孤立组件，不手写或复制schema；字段仍唯一来自contracts

**错误**

- `VALIDATION`：字段、枚举、范围、格式或状态前置条件不合法；不记录敏感原值（不可重试）
- `UNSUPPORTED_SCHEMA`：版本或块 schema 不受支持；禁止静默丢弃未知属性（不可重试）
- `INTEGRITY_ERROR`：哈希、引用、覆盖网格或提交日志不一致；隔离并禁止发布（不可重试）

- 副作用：无
- 授权：私有asset验证
- 并发：服务私有事务；检查 expectedRevision 或单调版本；恢复屏障期间拒绝业务写入
- 幂等：纯验证
- 依赖：无

## media.main

- 级别：约束
- 文件：`modules/media/cmd/media/main.go`
- 作用：启动media服务

```go
func main()
```

**输入**

无

**输出**

无

**步骤**

1. 调用公共服务生命周期

**错误**

- 无

- 副作用：无
- 授权：进程启动
- 并发：进程入口
- 幂等：不适用
- 依赖：`media.BuildApplication`
