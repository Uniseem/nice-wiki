# analytics 函数合同

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改；先改合同再重新生成。类型字段见 [types.json](../contracts/types.json)，公共类型见 [common.schema.json](../../../contracts/common.schema.json)。

共 41 个函数：约束 17 个，参考 24 个。约束函数（HTTP 处理、事件转发/订阅/处理、任务执行与启动入口）按合同的名称、签名和行为实现；参考函数是建议拆分，实现时可增删改名，模块交付时同步合同。

实现尺度见 [ADR0006](../../../docs/adr/0006-implementation-scope.md)：各函数输入输出的通用约束句、错误表中的通用错误码与步骤末尾的通用句（schema、截止与取消、dataEpoch 与屏障）是调用链整体保证，由入口与 libs/platform 一次满足，不在每个函数重复实现；只实现函数特有的步骤与授权规则。默认不写测试。

## analytics.AggregateDaily

- 级别：约束
- 文件：`modules/analytics/internal/aggregation.go`
- 作用：按站点日聚合

```go
func AggregateDaily(ctx context.Context, op OperationContext, in AggregateDailyInput) (AggregateDailyResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `AggregateDailyInput` | 按站点日聚合；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `AggregateDailyResult` | 按站点日聚合成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 唯一可信ReportingTimeZone必须非空且等任务timezone，DST以AddDate日历日完整封闭边界。
2. 可信worker注入真实执行与不可变来源水位；锁外CheckLease/事务内fence及来源CAS，迟到变化新输入不改旧输入。
3. document/locale总UV在所有维度间distinct；source/country维度另表，不SUM维度UV；维度最多100000否则事务失败。
4. 完整替换日总量/维度与原结果/outbox/真实修订；提交前核租约镜像；原明细已过保留而缺原结果不可重建0。

**错误**

- `VALIDATION` / HTTP 400：INVALID_TIMEZONE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：AGGREGATE_INCOMPLETE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：写day派生
- 授权：permission：service；rule：service worker
- 并发：日分界与DST用IANA时区固定配置revision
- 幂等：day/timezone/sourceWatermark幂等
- 依赖：无

## analytics.AggregateHourly

- 级别：约束
- 文件：`modules/analytics/internal/aggregation.go`
- 作用：精确重算封闭小时桶

```go
func AggregateHourly(ctx context.Context, op OperationContext, in AggregateHourlyInput) (AggregateHourlyResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `AggregateHourlyInput` | 精确重算封闭小时桶；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `AggregateHourlyResult` | 精确重算封闭小时桶成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 可信本域worker注入JobExecutionInput与不可变SourceWatermark，HTTP不得自报。
2. 锁外CheckLease，事务内当前epoch/同job/worker/fence/attempt/expiry；当前period来源必须等原输入，改变则STALE_RESULT，新输入另计划。
3. 完整已封闭UTC小时按document/locale count与dailyHash distinct，时延分桶；同事务替换桶/真实水位/outbox/原结果，提交前再核镜像截止。
4. 超过原明细30天且缺原聚合失败关闭，保留历史真实聚合不重建0。

**错误**

- `VERSION_MISMATCH` / HTTP 409：EPOCH_MISMATCH：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：INVALID_HOUR：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：写聚合/watermark/outbox
- 授权：permission：service；rule：service worker
- 并发：关闭小时后保留24h允许补到；事务replace不会累计重复
- 幂等：hour/sourceWatermark幂等
- 依赖：无
- 其他依赖说明：私有SQLite

## analytics.BackgroundOperation

- 级别：参考
- 文件：`modules/analytics/internal/aggregation.go`
- 作用：私有导出/保留期支持：BackgroundOperation

```go
func BackgroundOperation(ctx context.Context, rt *Runtime, duration time.Duration) (context.Context, context.CancelFunc, OperationContext)
```

**输入**

无

**输出**

无

**步骤**

1. 受信启动只装配本域纯服务journal恢复上下文，不继承历史用户证明。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：仅按真实journal/当前epoch执行本域私有状态
- 授权：permission：service；rule：由精确权限路由/可信本域后台调用；下载必须同原主体/epoch/站点/类型且当前权限。
- 并发：本域exportMu或短SQLite事务；文件与SQLite分别持久journal
- 幂等：原操作/输入hash/不可变文件；过期不重造授权
- 依赖：无
- 其他依赖说明：本域私有SQLite/exports对象

## analytics.BucketLatency

- 级别：参考
- 文件：`modules/analytics/internal/aggregation.go`
- 作用：固定时延桶

```go
func BucketLatency(ctx context.Context, op OperationContext, in BucketLatencyInput) (BucketLatencyResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `BucketLatencyInput` | 固定时延桶；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BucketLatencyResult` | 固定时延桶成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 0..99/100..499/500..999/1000..2999/3000+
2. 超60000拒绝

**错误**

- `VALIDATION` / HTTP 400：INVALID_LATENCY：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：内部
- 并发：纯函数
- 幂等：同ms同bucket
- 依赖：无

## analytics.SchedulePageAggregates

- 级别：参考
- 文件：`modules/analytics/internal/aggregation.go`
- 作用：统计任务参考支持：SchedulePageAggregates

```go
func SchedulePageAggregates(ctx context.Context, op OperationContext) error
```

**输入**

无

**输出**

无

**步骤**

1. 每分钟有界扫描真实变动已封闭period及当前应计划空桶；小时封闭5分钟/本地日10分钟后计划，迟到访问新水位产生新不可变输入。
2. 只保存本域业务输入/提交意图，不领取排队；jobs是唯一调度与租约权威。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：按职责更新本域私有元数据；所有任务领取仅jobs
- 授权：permission：service；rule：仅本域可信后台装配，不接受HTTP自报租约。
- 并发：事务精确epoch/fence/CAS；网络租约检查在事务外
- 幂等：不可变任务输入哈希/原回执绑定
- 依赖：无
- 其他依赖说明：私有SQLite

## analytics.AppendAudit

- 级别：约束
- 文件：`modules/analytics/internal/audit_store.go`
- 作用：追加安全审计

```go
func AppendAudit(ctx context.Context, op OperationContext, in AppendAuditInput) (AppendAuditResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `AppendAuditInput` | 追加安全审计；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `AppendAuditResult` | 追加安全审计成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 固定action→producer只允许已验证原owner；历史actorKind/occurredAt/sourceOperationId三字段同现，必须纯服务SubjectID==CallerService，原actorId显式提供。
2. 旧无三字段分支仍actorId==当前可信主体；部分组合拒绝，不复用过期portal proof，不拿服务主体假冒原用户。
3. 严格元数据白名单，V2 canonical涵盖原producer/site/epoch/actorKind/sourceOperation/time与结果；HTTP旧SUCCESS标准化OK，V1旧hash只读不改。
4. 共享appendTrustedAudit在业务事务追加唯一auditId/prevHash/hash；同原事实回原结果，异原事实CONFLICT。生产者异步只能原事务outbox→jobs→消费，不改成直连旁路。

**错误**

- `VALIDATION` / HTTP 400：INVALID_AUDIT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `CONFLICT` / HTTP 409：AUDIT_CONFLICT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：追加audit链
- 授权：permission：service；rule：service指定action生产者
- 并发：单链append事务，禁止更新原审计
- 幂等：auditId+payloadHash幂等
- 依赖：`analytics.ValidateAudit`、`analytics.RedactAuditMetadata`

## analytics.ComputeAuditHash

- 级别：参考
- 文件：`modules/analytics/internal/audit_store.go`
- 作用：计算审计完整性链

```go
func ComputeAuditHash(ctx context.Context, op OperationContext, in ComputeAuditHashInput) (ComputeAuditHashResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ComputeAuditHashInput` | 计算审计完整性链；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ComputeAuditHashResult` | 计算审计完整性链成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. V1固定payload字段auditId/actorId/action/resourceId/resultCode/occurredAt及内部safeMetadata字段metadata（空亦保留）；排除链自身hash和previousHash。
2. SHA256(UTF8(previousHash十六进制串)||canonicalJSON(payload))；纯函数，不含本地链外接收时间。
3. V2额外完整涵盖schemaVersion/siteId/producer/actorKind/sourceOperationId/originEpoch；版本超过2失败，不改V1原链。

**错误**

- `VALIDATION` / HTTP 400：INVALID_AUDIT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：service内部
- 并发：纯函数；链不声称防拥有磁盘和密钥的管理员篡改
- 幂等：同prev/data同hash
- 依赖：无

## analytics.ValidateAudit

- 级别：参考
- 文件：`modules/analytics/internal/audit_store.go`
- 作用：校验审计allowlist

```go
func ValidateAudit(ctx context.Context, op OperationContext, in ValidateAuditInput) (ValidateAuditResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ValidateAuditInput` | 校验审计allowlist；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidateAuditResult` | 校验审计allowlist成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 只接受固定动作/生产者归属，origin仅由已核HTTP或EventEnvelope提供的内部字段，不改op.CallerService。
2. 实时模式原主体必须等于当前可信主体且发生时间±5min；历史允许过去原事实，不允许未来超过5min。
3. 不透明audit/resource/actor引用、成功OK或兼容SUCCESS/公共错误码；不接任意message。

**错误**

- `VALIDATION` / HTTP 400：INVALID_AUDIT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：service鉴权生产者
- 并发：纯函数，不通过日志修复非法payload
- 幂等：同audit同结果
- 依赖：`analytics.AppendAudit`
- 其他依赖说明：根contracts/errors.json

## analytics.BindReportingTimeZone

- 级别：参考
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：匿名统计参考支持：BindReportingTimeZone

```go
func BindReportingTimeZone(ctx context.Context, rt *Runtime, name string, view platform.RuntimeView) error
```

**输入**

无

**输出**

无

**步骤**

1. 当前代次持久固定可信IANA日界线；首次只在running且无无法证明时区的旧匿名明细时绑定，维护或不同已绑定时区失败。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：由已验证本域入口调用；不接受客户端自报信任状态。
- 并发：本域锁/事务与可信窗口
- 幂等：同实际输入保持原事实
- 依赖：无

## analytics.ClassifyCrawler

- 级别：参考
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：内存识别已知爬虫

```go
func ClassifyCrawler(ctx context.Context, op OperationContext, in ClassifyCrawlerInput) (ClassifyCrawlerResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ClassifyCrawlerInput` | 内存识别已知爬虫；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ClassifyCrawlerResult` | 内存识别已知爬虫成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. UA字符串max1024
2. 大小写不敏感登记GPTBot/ChatGPT-User/ClaudeBot/PerplexityBot/Googlebot/Bingbot
3. 返回family后丢弃UA
4. 真人beacon排除knownCrawler

**错误**

- `VALIDATION` / HTTP 400：VALIDATION：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无UA原文存储
- 授权：permission：anonymous；rule：anonymous ingress内部
- 并发：纯函数；UA不是可靠权限身份，仅统计过滤
- 幂等：同UA规则version同结果
- 依赖：无
- 其他依赖说明：内置规则配置

## analytics.FlushBeacons

- 级别：参考
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：批量持久匿名条目

```go
func FlushBeacons(ctx context.Context, op OperationContext, in FlushBeaconsInput) (FlushBeaconsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `FlushBeaconsInput` | 批量持久匿名条目；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `FlushBeaconsResult` | 批量持久匿名条目成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 单flush互斥，每批最多500，insert ignore真实beaconId；只对实际新增行计Persisted。
2. 新增行影响的UTC小时与可信本地日各自更新beacon_period_watermarks，不用全局beacons修订使历史桶失效。
3. 漏数即使空队列也同事务持久；事务失败条目最多内存保留5秒，超期计漏数；不记录payload。

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：STORE_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VERSION_MISMATCH` / HTTP 409：EPOCH_MISMATCH：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：写匿名inbox
- 授权：permission：service；rule：service worker
- 并发：单flush worker lease；不记录丢弃payload
- 幂等：beaconId唯一幂等
- 依赖：无
- 其他依赖说明：私有SQLite

## analytics.IngestBeacon

- 级别：约束
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：匿名HTTP接收

```go
func IngestBeacon(ctx context.Context, op OperationContext, in IngestBeaconInput) (IngestBeaconResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `IngestBeaconInput` | 匿名HTTP接收；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `IngestBeaconResult` | 匿名HTTP接收成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 浏览器公共路由由portal转POST /v1/internal/beacons；固定portal纯服务身份签全部正文，直接analytics公共入口缺可信元数据失败关闭。
2. 原公开正文入口2048字节，内部正文4096字节；严格结构边界一次验证；正文dataEpoch必须等于可信op。
3. ValidateBeacon仅核业务事件/来源域语义；每site当前分钟3000、有界队列4096，超限只计漏数回204。
4. 已知crawler只内存过滤；同一可信ReportingTimeZone日盐hash/离线国家/时延桶后只保允许字段。
5. 不读代理头，不持久原IP/UA；GeoIP缺库未知ZZ；队列满不暴露排队结果。

**错误**

- `VALIDATION` / HTTP 400：INVALID_BEACON：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VERSION_MISMATCH` / HTTP 409：EPOCH_MISMATCH：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：仅写有界内存队列
- 授权：permission：anonymous；rule：anonymous
- 并发：4096队列；每site3000/min入口限制；不影响页面返回
- 幂等：beaconId去重在flush落盘
- 依赖：`analytics.ValidateBeacon`、`analytics.ClassifyCrawler`、`analytics.LookupCountry`、`analytics.BucketLatency`

## analytics.LookupCountry

- 级别：参考
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：离线GeoIP国家

```go
func LookupCountry(ctx context.Context, op OperationContext, in LookupCountryInput) (LookupCountryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `LookupCountryInput` | 离线GeoIP国家；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `LookupCountryResult` | 离线GeoIP国家成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 可信peer内存查询DB-IP本地mmdb
2. 无库/未知返回ZZ
3. 立即丢弃IP
4. 不调用外部定位API

**错误**

- `VALIDATION` / HTTP 400：VALIDATION：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无IP落盘
- 授权：permission：anonymous；rule：anonymous ingress内部
- 并发：本地read-onlyDB，启动读version
- 幂等：同DB版本/IP同结果
- 依赖：无
- 其他依赖说明：离线GeoIP数据库

## analytics.RecordCrawlerAccess

- 级别：约束
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：AI Markdown访问独立计数

```go
func RecordCrawlerAccess(ctx context.Context, op OperationContext, in RecordCrawlerAccessInput) (RecordCrawlerAccessResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `RecordCrawlerAccessInput` | AI Markdown访问独立计数；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RecordCrawlerAccessResult` | AI Markdown访问独立计数成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 固定public-site纯服务身份，family必须登记；成功2xx Markdown读取才计数。
2. 按可信ReportingTimeZone文档/语言/family日计数，与真人PV/UV分离；空时区不可用。
3. subject/function/operation复合幂等，同原输入原回执，异原输入CONFLICT；计数/回执/真实水位同事务。

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：VALIDATION：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：写crawler聚合
- 授权：permission：service；rule：service public-site
- 并发：事务按crawlerBeaconId去重
- 幂等：crawlerBeaconId幂等
- 依赖：无
- 其他依赖说明：public-site Markdown完成响应

## analytics.RedactAuditMetadata

- 级别：参考
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：输出允许元数据

```go
func RedactAuditMetadata(ctx context.Context, op OperationContext, in RedactAuditMetadataInput) (RedactAuditMetadataResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `RedactAuditMetadataInput` | 输出允许元数据；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RedactAuditMetadataResult` | 输出允许元数据成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 动作必须固定registry登记；metadata≤2048字节、严格UTF8 JSON对象。
2. 仅revision/count非负int64和登记状态fromState/toState，拒重复/未知/null/浮点/尾随内容，不取原文摘要。
3. canonical UTF8安全编码；未知或错误返回零SafeMetadata，不输出输入内容。

**错误**

- `FORBIDDEN` / HTTP 403：AUDIT_FIELD_FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：service内部
- 并发：纯函数，≤4096bytes
- 幂等：同metadata白名单同结果
- 依赖：`analytics.ReadAudit`
- 其他依赖说明：审计动作登记表

## analytics.ValidateBeacon

- 级别：参考
- 文件：`modules/analytics/internal/beacon_store.go`
- 作用：严格匿名输入校验

```go
func ValidateBeacon(ctx context.Context, op OperationContext, in ValidateBeaconInput) (ValidateBeaconResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ValidateBeaconInput` | 严格匿名输入校验；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidateBeaconResult` | 严格匿名输入校验成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 原2048字节由公共入口一次控制，不把重编码大小冒充原大小；结构数值范围由严格schema校验。
2. 事件仅page-view/navigation-click；来源仅合法ASCII域名，不含路径、端口、查询、IP或凭据。
3. 已知crawler由服务端内存过滤，无统计cookie。

**错误**

- `VALIDATION` / HTTP 400：INVALID_BEACON：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：anonymous；rule：anonymous
- 并发：纯函数；拒未知message/query/referrer/IP字段
- 幂等：same beacon同结果
- 依赖：无

## analytics.BuildApplication

- 级别：约束
- 文件：`modules/analytics/internal/app/wire.go`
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
5. 启动后按implementation.json backgroundTasks登记的周期运行后台函数，并以服务身份经jobs:createSchedule幂等登记本域系统默认schedule；维护期间暂停业务循环
6. 复用公共LoadServiceIdentity；纯服务严格消费readSiteConfig真实siteId，按epoch打开私有库。ReportingTimeZone只取受信部署，空不假设UTC。只读路由真实接通，其他能力未齐Ready仍失败关闭。
7. model-gateway地址存在时，以apivalidate.NewPayloadValidator(gen.PayloadValidationSpec, AnalyticsUsageStatisticsPageResult)装配UsageGateway.ValidatePage；生成物未包含该登记时失败关闭。

**错误**

- `VALIDATION` / HTTP 400：配置/缺路由绑定（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：迁移或journal校验失败（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：基础关键依赖、control区或服务身份信任锚不可用（可重试）

- 副作用：打开本域DB/文件资源、注册router和本域worker；失败资源回滚
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：装配单flight；ready前不接受业务；不共享DB或执行外域算法
- 幂等：启动重入按journal和epoch恢复，不新建paid operation
- 依赖：`analytics.BackgroundOperation`、`analytics.BindReportingTimeZone`、`analytics.FlushBeacons`、`analytics.OpenStore`、`analytics.PurgeAuditHistory`、`analytics.PurgeBeacons`、`analytics.PurgeExports`、`analytics.RecoverExports`、`analytics.RunPageBackground`、`analytics.RunWorker`、`analytics.SchedulePageAggregates`、`jobs:checkLease`、`jobs:claimJob`、`jobs:completeJob`、`jobs:createJob`、`jobs:createSchedule`、`jobs:failJob`、`jobs:heartbeatJob`、`jobs:startJob`、`platform.NewJobsClient`、`site-config:readSiteConfig`
- 其他依赖说明：本域implementation全部x-handler；本域journal恢复函数；site-config.readRuntimeState（本域site-config读取自身权威）

## analytics.CreateExport

- 级别：约束
- 文件：`modules/analytics/internal/exports.go`
- 作用：受权限保护统计导出

```go
func CreateExport(ctx context.Context, op OperationContext, in CreateExportInput) (CreateExportResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `CreateExportInput` | 受权限保护统计导出；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CreateExportResult` | 受权限保护统计导出成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 原POST statistics:export严格pages|usage且stats.read；专用POST audit-exports严格audits且audit.read，边界即时当前权限，域不重用过期proof。
2. 固定当前SQLite读快照和对应来源水位，最多100000行/32MiB；固定列白名单不含正文/IP/凭据，公式前缀防护和CSV标准转义。
3. preparing原操作输入hash/actor/site/epoch/原24h期限先持久；完整part fsync与目录fsync后prepared存真实ref/result，再rename目录fsync后ready。prepared后重试不查询重算原字节。
4. 重试同操作同输入原结果，异输入CONFLICT，过期GONE要求新操作；保留过期幂等墓碑，不因删文件再授24h。未知旧export记录拒绝静默迁移。

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：EXPORT_LIMIT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：写私有导出文件/run
- 授权：permission：stats.read；rule：stats.read或audit.read
- 并发：内存最多1000行块写；文件temp fsync rename再DB记录
- 幂等：operationId/filterHash/actor幂等
- 依赖：`analytics.ValidateCSVCell`

## analytics.ExportKind

- 级别：参考
- 文件：`modules/analytics/internal/exports.go`
- 作用：私有导出/保留期支持：ExportKind

```go
func ExportKind(ctx context.Context, rt *Runtime, id string) (string, error)
```

**输入**

无

**输出**

无

**步骤**

1. 只读真实存储kind供固定权限路由匹配，不把未知/缺失当pages。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：仅按真实journal/当前epoch执行本域私有状态
- 授权：permission：service；rule：由精确权限路由/可信本域后台调用；下载必须同原主体/epoch/站点/类型且当前权限。
- 并发：本域exportMu或短SQLite事务；文件与SQLite分别持久journal
- 幂等：原操作/输入hash/不可变文件；过期不重造授权
- 依赖：`analytics.OpenExport`
- 其他依赖说明：本域私有SQLite/exports对象

## analytics.OpenExport

- 级别：约束
- 文件：`modules/analytics/internal/exports.go`
- 作用：私有导出/保留期支持：OpenExport

```go
func OpenExport(ctx context.Context, op OperationContext, id, kind string) (*os.File, platform.ObjectRef, error)
```

**输入**

无

**输出**

无

**步骤**

1. 固定stats.read统计路由或audit.read审计路由已即时核权；存储真实kind必须与路由相容，不以未知默认pages。
2. 当前本域site/epoch、原actor、固定24h未过期、ready状态及精确引用ID；完整长度/hash核对后才流出，不能跨主体/任意路径。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：仅按真实journal/当前epoch执行本域私有状态
- 授权：permission：stats.read；rule：由精确权限路由/可信本域后台调用；下载必须同原主体/epoch/站点/类型且当前权限。
- 并发：本域exportMu或短SQLite事务；文件与SQLite分别持久journal
- 幂等：原操作/输入hash/不可变文件；过期不重造授权
- 依赖：`analytics.ExportKind`
- 其他依赖说明：本域私有SQLite/exports对象

## analytics.PurgeExports

- 级别：参考
- 文件：`modules/analytics/internal/exports.go`
- 作用：清理导出临时对象

```go
func PurgeExports(ctx context.Context, op OperationContext, in PurgeExportsInput) (PurgeExportsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `PurgeExportsInput` | 清理导出临时对象；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PurgeExportsResult` | 清理导出临时对象成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 只清真实过期原导出，私有已登记固定对象名，文件删除/目录fsync后标expired并清派生引用。
2. 保留actor/epoch/原操作输入hash/原到期墓碑，旧操作GONE不得重新授24h；每批500有界。

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：STORE_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：删导出文件/状态
- 授权：permission：service；rule：service worker
- 并发：文件/DB非单事务，重启扫描可重复补偿
- 幂等：exportId幂等
- 依赖：无
- 其他依赖说明：私有对象目录

## analytics.RecoverExports

- 级别：参考
- 文件：`modules/analytics/internal/exports.go`
- 作用：私有导出/保留期支持：RecoverExports

```go
func RecoverExports(ctx context.Context, op OperationContext) error
```

**输入**

无

**输出**

无

**步骤**

1. 恢复真实prepared对象，preparing仅清已登记未封存part；ready核完整hash，未知旧记录/目录对象拒绝，不假就绪。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：仅按真实journal/当前epoch执行本域私有状态
- 授权：permission：service；rule：由精确权限路由/可信本域后台调用；下载必须同原主体/epoch/站点/类型且当前权限。
- 并发：本域exportMu或短SQLite事务；文件与SQLite分别持久journal
- 幂等：原操作/输入hash/不可变文件；过期不重造授权
- 依赖：无
- 其他依赖说明：本域私有SQLite/exports对象

## analytics.ValidateCSVCell

- 级别：参考
- 文件：`modules/analytics/internal/exports.go`
- 作用：安全CSV单元格

```go
func ValidateCSVCell(ctx context.Context, op OperationContext, in ValidateCSVCellInput) (ValidateCSVCellResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ValidateCSVCellInput` | 安全CSV单元格；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidateCSVCellResult` | 安全CSV单元格成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 首字符=+@-或tab/CR/LF加单引号；含逗号/引号/换行按CSV双引号包裹并转义，不接受客户端自定义列。

**错误**

- `VALIDATION` / HTTP 400：CELL_TOO_LARGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：export内部
- 并发：纯函数，每cell≤8192bytes
- 幂等：同value同result
- 依赖：`analytics.CreateExport`

## analytics.DrainBeacons

- 级别：参考
- 文件：`modules/analytics/internal/background.go`
- 作用：统计任务参考支持：DrainBeacons

```go
func DrainBeacons(ctx context.Context, rt *Runtime) error
```

**输入**

无

**输出**

无

**步骤**

1. 停止新请求/后台后有界批次排空队列和漏数；仍必须真实平台写窗口，safe后拒普通业务写。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：按职责更新本域私有元数据；所有任务领取仅jobs
- 授权：permission：service；rule：仅本域可信后台装配，不接受HTTP自报租约。
- 并发：事务精确epoch/fence/CAS；网络租约检查在事务外
- 幂等：不可变任务输入哈希/原回执绑定
- 依赖：`analytics.RunPageBackground`
- 其他依赖说明：私有SQLite

## analytics.ReadJobRecovery

- 级别：约束
- 文件：`modules/analytics/internal/background.go`
- 作用：只jobs服务核原聚合任务输入及失效租约后给safeToRetry/pending真实证明

```go
func ReadJobRecovery(ctx context.Context,op OperationContext,input ReadJobRecoveryInput)(ReadJobRecoveryResult,error)
```

**输入**

无

**输出**

无

**步骤**

1. 仅jobs纯服务、本站当前代次；path/body jobId一致，owner固定analytics
2. 按inputRef.objectId读原聚合任务行，核inputRef、root、jobId与原登记一致，缺行或不一致为INTEGRITY_ERROR
3. 本地镜像租约仍有效返回pending；聚合按水位重算整段、无付费调用，否则返回safeToRetry，paidResultRefs为空数组

**错误**

- `INTEGRITY_ERROR` / HTTP 422：（不可重试）
- `VALIDATION` / HTTP 400：（不可重试）
- `FORBIDDEN` / HTTP 403：（不可重试）
- `STALE_RESULT` / HTTP 409：（不可重试）
- `INTERNAL` / HTTP 500：（不可重试）

- 副作用：无
- 授权：permission：service；rule：仅jobs纯服务、本站同代；path/body jobId相同，input.owner固定analytics
- 并发：只读固定快照
- 幂等：只读，同输入同证明
- 依赖：无

## analytics.RunPageBackground

- 级别：参考
- 文件：`modules/analytics/internal/background.go`
- 作用：统计任务参考支持：RunPageBackground

```go
func RunPageBackground(ctx context.Context, rt *Runtime) error
```

**输入**

无

**输出**

无

**步骤**

1. 本域每5秒flush/每分钟计划及公共worker并发装配，取消时等循环退出；快照safe还需公共Manager private cleanup集成，未假就绪。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：按职责更新本域私有元数据；所有任务领取仅jobs
- 授权：permission：service；rule：仅本域可信后台装配，不接受HTTP自报租约。
- 并发：事务精确epoch/fence/CAS；网络租约检查在事务外
- 幂等：不可变任务输入哈希/原回执绑定
- 依赖：`analytics.SchedulePageAggregates`、`analytics.FlushBeacons`、`analytics.RunWorker`、`analytics.RunRetentionBackground`、`analytics.DrainBeacons`
- 其他依赖说明：私有SQLite

## analytics.RunRetentionBackground

- 级别：参考
- 文件：`modules/analytics/internal/background.go`
- 作用：私有导出/保留期支持：RunRetentionBackground

```go
func RunRetentionBackground(ctx context.Context, rt *Runtime) error
```

**输入**

无

**输出**

无

**步骤**

1. 每分钟有限50批过30天明细续清、旧盐擦除；每小时过期导出；每日180天审计前缀，满10000继续下轮，不误称每次500能跟上入口流量。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：仅按真实journal/当前epoch执行本域私有状态
- 授权：permission：service；rule：由精确权限路由/可信本域后台调用；下载必须同原主体/epoch/站点/类型且当前权限。
- 并发：本域exportMu或短SQLite事务；文件与SQLite分别持久journal
- 幂等：原操作/输入hash/不可变文件；过期不重造授权
- 依赖：`analytics.PurgeBeacons`、`analytics.PurgeAuditHistory`、`analytics.PurgeExports`、`analytics.PruneDaySalts`
- 其他依赖说明：本域私有SQLite/exports对象

## analytics.RunWorker

- 级别：约束
- 文件：`modules/analytics/internal/background.go`
- 作用：主动领取并执行本域登记的持久任务

```go
func RunWorker(ctx context.Context, op OperationContext, input WorkerLoopInput) (WorkerLoopResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播；不得携带正文到日志 | 用户取消、进程退出或截止到达即停止新副作用 |
| `op` | `OperationContext` | 可信操作上下文 | 服务边界构建，禁止浏览器自造；dataEpoch等于site-config当前active epoch |
| `input` | `WorkerLoopInput` | 输入 | 必须通过对应schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `WorkerLoopResult` | 结果 | 无error时有效 |
| `error` | `Error` | 失败时result无效，返回标准Problem | 只使用登记错误码；detail不含正文、密钥或IP |

**步骤**

1. 仅装配本域登记jobTypes与platform.RunWorkerLoopWithResult；hour/day真实不可变输入执行，费用聚合/对账尚缺完整权威协议仍失败关闭，整体不得记完整ready。
2. OperationContext精确取原业务输入/operation/root；OnLeaseRenewed真实续租写镜像，OnCancellationObserved撤同fence。
3. completed/failed仅公共jobs完成/失败/取消真实成功回执计数，未知写回不计。

**错误**

- `DEPENDENCY_UNAVAILABLE`：jobs不可用；退避后重试领取（可重试）

- 副作用：HTTP调用jobs租约接口；执行本域登记的任务函数
- 授权：permission：service；rule：本域后台worker以服务身份调用jobs；不接受外部请求触发
- 并发：每进程一个领取循环，并发不超过maxConcurrency；同一任务只由持有有效fence者写回
- 幂等：jobs按jobId与fence去重；执行函数自身按输入引用幂等
- 依赖：`analytics.AggregateHourly`、`analytics.AggregateDaily`

## analytics.Health

- 级别：约束
- 文件：`modules/analytics/internal/transport/server.go`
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

## analytics.Ready

- 级别：约束
- 文件：`modules/analytics/internal/transport/server.go`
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

## analytics.ListVisitors

- 级别：约束
- 文件：`modules/analytics/internal/queries.go`
- 作用：按唯一访客聚合并读取活动明细

```go
func ListVisitors(ctx context.Context, op OperationContext, in ListVisitorsInput) (ListVisitorsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `QueryPageStatisticsInput` | 访问汇总查询；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `QueryPageStatisticsResult` | 访问汇总查询成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 校验当前stats.read、站点、代次和30天内查询范围
2. 以站内随机访客ID去重，在同一只读快照统计区间独立访客与浏览量
3. 按签名游标返回访客或其活动，IP和设备仅返回管理员；不记录日志或公开导出

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：stats.read；rule：stats.read
- 并发：SQLite快照读，最多1000聚合行分页
- 幂等：GET幂等
- 依赖：无

## analytics.QueryAudits

- 级别：约束
- 文件：`modules/analytics/internal/queries.go`
- 作用：审计分页

```go
func QueryAudits(ctx context.Context, op OperationContext, in QueryAuditsInput) (QueryAuditsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `QueryAuditsInput` | 审计分页；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `QueryAuditsResult` | 审计分页成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 生成边界一次核audit.read；limit默认20最大100。
2. 复用平台SignCursor/VerifyCursor固定scope，绑定稳定subject/session及修订/site/epoch/action/limit，不绑每次proof expiry。
3. 首次固定真实seq上界与保留锚；按seq升序keyset，不混入后来追加。锚变化、过期或身份筛选变化STALE_RESULT，不跳过被删页。
4. 可选from/to必须同现，规范UTC固定区间纳入游标绑定与SQL筛选；不每页用当前时刻重算默认日期。

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：INVALID_CURSOR：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：audit.read；rule：audit.read
- 并发：快照读；不跨域查原正文
- 幂等：GET幂等
- 依赖：`analytics.ValidateDateRange`

## analytics.QueryPageStatistics

- 级别：约束
- 文件：`modules/analytics/internal/queries.go`
- 作用：访问汇总查询

```go
func QueryPageStatistics(ctx context.Context, op OperationContext, in QueryPageStatisticsInput) (QueryPageStatisticsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `QueryPageStatisticsInput` | 访问汇总查询；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `QueryPageStatisticsResult` | 访问汇总查询成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 生成边界一次核stats.read，内部只取受信本域runtime。
2. 读取真实SQLite一致快照及已聚合pages水位/真实漏数；hour只完整UTC小时，day只唯一部署报表时区日历桶，缺配置不可用。
3. 默认最近7完整日/168完整UTC小时；显式边界必须对齐，day最多366日历日支持DST；输出实际fromUTC/toUTC/granularity。
4. 日报UV从独立总表读取，不求和source/country维度distinct；上限10000行超预算错误，不截断。

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：stats.read；rule：stats.read
- 并发：SQLite快照读，最多1000聚合行分页
- 幂等：GET幂等
- 依赖：无

## analytics.ReadAudit

- 级别：约束
- 文件：`modules/analytics/internal/queries.go`
- 作用：读取单条审计

```go
func ReadAudit(ctx context.Context, op OperationContext, in ReadAuditInput) (ReadAuditResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ReadAuditInput` | 读取单条审计；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ReadAuditResult` | 读取单条审计成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 生成边界一次核audit.read；同一真实快照读当前安全记录及最近前驱或保留链锚。
2. V1链hash使用UTF8前hash十六进制串拼canonical payload，排除自身hash/previousHash，内部metadata参与hash但不作为原文返回。
3. hash格式损坏INTEGRITY_ERROR；合法格式的hash或前驱不符返回chainValid=false，不修复。
4. 读取真实hash_schema_version及来源事实；先按原始存储payload核链，再只输出严格安全metadata，异常省略并chainValid=false。

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `NOT_FOUND` / HTTP 404：AUDIT_NOT_FOUND：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：audit.read；rule：audit.read
- 并发：只读
- 幂等：GET幂等
- 依赖：`analytics.RedactAuditMetadata`

## analytics.ValidateDateRange

- 级别：参考
- 文件：`modules/analytics/internal/queries.go`
- 作用：规范查询范围

```go
func ValidateDateRange(ctx context.Context, op OperationContext, in ValidateDateRangeInput) (ValidateDateRangeResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ValidateDateRangeInput` | 规范查询范围；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidateDateRangeResult` | 规范查询范围成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. RFC3339含zone转UTC，左闭右开from<to；省略终点使用当前时间，省略起点用终点前7日。
2. MaxDays=0表示366；显式只能1..366，范围超过拒绝，不做整数溢出或静默截断。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：查询内部
- 并发：纯函数
- 幂等：同range同结果
- 依赖：无

## analytics.OpenStore

- 级别：参考
- 文件：`modules/analytics/internal/store.go`
- 作用：本域参考支持：OpenStore

```go
func OpenStore(ctx context.Context, root, siteID, epoch string, key platform.SigningKey) (*Runtime, error)
```

**输入**

无

**输出**

无

**步骤**

1. 本域私有路径平台校验，逐级fsync；SQLite WAL/FULL/FK/busy3000，单连接短事务执行V1至V6连续迁移。
2. 未知高版本或非空未版本化库拒绝；V6升级前旧费用投影/汇总/水位非空则明确拒绝，不猜原来源。绑定真实siteId/epoch，不自己生成站点；inbox/outbox复用平台。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：可信入口已建op；仅执行本域site/epoch/私有存储约束。
- 并发：纯函数
- 幂等：同range同结果
- 依赖：`analytics.WithRuntime`

## analytics.WithRuntime

- 级别：参考
- 文件：`modules/analytics/internal/store.go`
- 作用：本域参考支持：WithRuntime

```go
func WithRuntime(ctx context.Context, runtime *Runtime) context.Context
```

**输入**

无

**输出**

无

**步骤**

1. 只在可信调用链注入本域句柄，不从HTTP反序列化。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：可信入口已建op；仅执行本域site/epoch/私有存储约束。
- 并发：纯函数
- 幂等：同range同结果
- 依赖：`analytics.OpenStore`

## analytics.PruneDaySalts

- 级别：参考
- 文件：`modules/analytics/internal/retention.go`
- 作用：私有导出/保留期支持：PruneDaySalts

```go
func PruneDaySalts(ctx context.Context, rt *Runtime, now time.Time) error
```

**输入**

无

**输出**

无

**步骤**

1. 按可信计数当前日，擦除旧日期独立control盐/内存key，目录fsync；新日首次hash前和每分钟运行，不进快照。

**错误**

- `VALIDATION` / HTTP 400：INVALID_RANGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：仅按真实journal/当前epoch执行本域私有状态
- 授权：permission：service；rule：由精确权限路由/可信本域后台调用；下载必须同原主体/epoch/站点/类型且当前权限。
- 并发：本域exportMu或短SQLite事务；文件与SQLite分别持久journal
- 幂等：原操作/输入hash/不可变文件；过期不重造授权
- 依赖：无
- 其他依赖说明：本域私有SQLite/exports对象

## analytics.PurgeAuditHistory

- 级别：参考
- 文件：`modules/analytics/internal/retention.go`
- 作用：审计保留期清理

```go
func PurgeAuditHistory(ctx context.Context, op OperationContext, in PurgeAuditHistoryInput) (PurgeAuditHistoryResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `PurgeAuditHistoryInput` | 审计保留期清理；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PurgeAuditHistoryResult` | 审计保留期清理成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 默认180最少30，固定analytics纯服务策略或当前system.manage；只删除逐条核payload/hash/previousHash的最老连续过期前缀最多10000，乱序晚到旧事实可更久保留。
2. 同事务写真实最后删除seq/hash锚、删该前缀并追加V2 analytics.retention安全count审计；不按时间删链中间或重算旧hash。
3. 主体/函数/操作原回执幂等，零删除仍记录真实操作事实；原事件inbox保留避免旧事实重新插入。

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `INTERNAL` / HTTP 500：INVALID_RETENTION：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：删除过期audit+写锚点
- 授权：permission：system.manage；rule：system.manage或固定service策略
- 并发：维护事务锁链，不打断链验证
- 幂等：cutoff/anchor幂等
- 依赖：`analytics.ComputeAuditHash`

## analytics.PurgeBeacons

- 级别：参考
- 文件：`modules/analytics/internal/retention.go`
- 作用：清理短期匿名行

```go
func PurgeBeacons(ctx context.Context, op OperationContext, in PurgeBeaconsInput) (PurgeBeaconsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `PurgeBeaconsInput` | 清理短期匿名行；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `PurgeBeaconsResult` | 清理短期匿名行成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 有界500条，仅真实30天前明细；page-view若小时/日派生来源水位未完整匹配，删前真实漏数+1不双计。
2. 同事务删原明细/真实漏数/保留水位；不推进period水位使长期聚合失效，不清真实长期日汇总。
3. 旧日期随机盐新日首次hash前/每分钟独立擦除control，不将原IP/UA或盐进快照。

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：STORE_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：删除匿名行/dayHash
- 授权：permission：service；rule：service worker
- 并发：≤500批事务，不删除未来watermark
- 幂等：重复purge幂等
- 依赖：无
- 其他依赖说明：aggregation_watermarks

## analytics.main

- 级别：约束
- 文件：`modules/analytics/cmd/analytics/main.go`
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
- 依赖：`analytics.BuildApplication`
