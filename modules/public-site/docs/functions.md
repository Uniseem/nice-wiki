# public-site 函数合同

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改；先改合同再重新生成。类型字段见 [types.json](../contracts/types.json)，公共类型见 [common.schema.json](../../../contracts/common.schema.json)。

共 39 个函数：约束 20 个，参考 19 个。约束函数（HTTP 处理、事件转发/订阅/处理、任务执行与启动入口）按合同的名称、签名和行为实现；参考函数是建议拆分，实现时可增删改名，模块交付时同步合同。

实现尺度见 [ADR0006](../../../docs/adr/0006-implementation-scope.md)：各函数输入输出的通用约束句、错误表中的通用错误码与步骤末尾的通用句（schema、截止与取消、dataEpoch 与屏障）是调用链整体保证，由入口与 libs/platform 一次满足，不在每个函数重复实现；只实现函数特有的步骤与授权规则。默认不写测试。

## public-site.main

- 级别：约束
- 文件：`modules/public-site/cmd/public-site/main.go`
- 作用：独立进程可执行入口

```go
func main()
```

**输入**

无

**输出**

无

**步骤**

1. 读取--config/--data-dir/--listen及环境覆盖，严格解析ServiceConfig；配置错误安全stderr后exit2
2. signal.NotifyContext注册SIGINT/SIGTERM；调用BuildApplication，失败exit1且只输出errorCode
3. 调用Serve；正常关闭或signal后以30秒context调用Shutdown；安全退出0，无法安全关闭exit1且保留journal

**错误**

- `VALIDATION` / HTTP 400：配置未知字段/越界目录/非法端点（不可重试）
- `INTERNAL` / HTTP 500：装配或HTTP运行失败（不可重试）

- 副作用：打开本域资源、监听HTTP；关闭按持久安全点
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：一个进程一个Application；OS信号处理只触发一次drain
- 幂等：进程重启先journal恢复；不重放已付费任务
- 依赖：`public-site.BuildApplication`、`platform.RunService`

## public-site.BuildApplication

- 级别：约束
- 文件：`modules/public-site/internal/app/wire.go`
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

1. 验证module/listen/data目录/secretRef；建立本域控制区和业务数据区；portal不虚构业务DB
2. 先读control区恢复日志与site-config runtime：phase为restore_switching且本域有该restoreId的staged目录、尚未换入时，把active改名为restore/<restoreId>/before、staged改名为active并fsync父目录后写control日志；phase为restore_rolling_back且已换入时反向换回；换目录后丢弃旧dataEpoch未转发outbox、租约与可重建缓存。随后打开active区DB运行schema迁移与文件journal恢复；control区不随恢复替换
3. 按implementation登记dependencies装配HTTP/JSON/SSE客户端；绑定每个OpenAPI x-handler至本域手写函数；健康路由直接注册，缺任何handler则启动失败
4. 读取runtime epoch/maintenance；维护期间只开放健康/就绪与控制管理接口、不启动worker；本次启动完成换目录或换回时调用site-config:registerActivation登记回执；注册本域主动claim worker，有登记生产/消费事件时启动本域outbox转发与事件订阅循环，并配置停止新副作用/安全点机制
5. UI仅加载本域dist静态资源；没有AI渠道仍装配基础文档/初始化能力，不探测模型；失败逆序关闭已打开资源
6. public-site装配public-site.ConsumeEvents为受lifecycle取消控制的订阅循环，Shutdown等待在途事件提交后停止，维护不写业务投影
7. 启动后按implementation.json backgroundTasks登记的周期运行后台函数；维护期间暂停业务循环
8. POST /v1/public-links:resolve真实绑定ResolvePublishedLink；静态AllowedCallers仅site-config且限纯服务主体；未实现时不得用stub或忽略缺handler启动
9. 完整装配须把同一SnapshotManager的AdmitBusiness/WriteWindow接真实HTTP、事件、worker与后台整在途scope；回调或清理/跨域封口未齐仍拒绝完整启动，不能仅计HTTP冒安全。

**错误**

- `VALIDATION` / HTTP 400：配置/缺路由绑定（不可重试）
- `INTEGRITY_ERROR` / HTTP 422：迁移或journal校验失败（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：基础关键依赖、control区或服务身份信任锚不可用（可重试）

- 副作用：打开本域DB/文件资源、注册router和本域worker；失败资源回滚
- 授权：permission：service；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：装配单flight；ready前不接受业务；不共享DB或执行外域算法
- 幂等：启动重入按journal和epoch恢复，不新建paid operation
- 依赖：`public-site.ResolvePublishedLink`、`analytics:recordCrawlerAccess`
- 其他依赖说明：本域implementation全部x-handler；本域journal恢复函数；site-config.readRuntimeState（本域site-config读取自身权威）

## public-site.RenderAnnouncement

- 级别：参考
- 文件：`modules/public-site/internal/appearance.go`
- 作用：公告翻译横幅

```go
func RenderAnnouncement(ctx context.Context, op platform.OperationContext, in RenderAnnouncementInput) (RenderAnnouncementResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `RenderAnnouncementInput` | 公告翻译横幅；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RenderAnnouncementResult` | 公告翻译横幅成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 按[start,end)窗口
2. 输出当前语言text安全link
3. 关闭按钮localStorage存announcementId，同一条不再显示
4. 无统计cookie

**错误**

- `VALIDATION` / HTTP 400：VALIDATION：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：客户端仅localStorage关闭标志
- 授权：permission：anonymous；rule：anonymous
- 并发：配置revision绑定rendercache
- 幂等：同公告/时间窗口同结果
- 依赖：无

## public-site.ServeThemeFile

- 级别：约束
- 文件：`modules/public-site/internal/appearance.go`
- 作用：提供外观样式表、预览图与资源

```go
func ServeThemeFile(ctx context.Context, w http.ResponseWriter, digest string, name string)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 取消与截止传播 | 截止到达即停止 |
| `w` | `http.ResponseWriter` | 响应 | 只写允许对外的文件 |
| `digest` | `string` | 外观包摘要 | SHA-256 十六进制 |
| `name` | `string` | 包内文件名 | theme.css、preview.*、assets/* |

**输出**

无

**步骤**

1. 按摘要取本站可用的外观包
2. 只提供可对外的文件
3. 不可变长期缓存

**错误**

- 无

- 副作用：无
- 授权：anonymous；只在本站当前可用的外观包里取
- 并发：单站点 SQLite 事务；外观包按摘要去重
- 幂等：同一外观包或同一选择重复提交结果相同
- 依赖：`site-config:readThemePackage`、`site-config:readPublicAppearance`、`public-site.CrawlerFamily`

## public-site.HandleAskShell

- 级别：约束
- 文件：`modules/public-site/internal/ask_shell.go`
- 作用：独立问答页面外壳

```go
func HandleAskShell(ctx context.Context, op OperationContext, in HandleAskShellInput) (HandleAskShellResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleAskShellInput` | 独立问答页面外壳；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleAskShellResult` | 独立问答页面外壳成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. Go输出可访问语言外壳
2. 挂载qa同一会话Vue岛
3. 文档浮窗和独立页共享qa会话/当前块引用
4. 未配置AI显示缺项不调用模型

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：DEPENDENCY_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无本域对话存储
- 授权：permission：anonymous；rule：anonymous
- 并发：qa拥有会话，不创建第二份会话
- 幂等：GET幂等
- 依赖：`public-site.BuildNavigation`、`site-config:readSiteConfig`、`site-config:readConfigObject`、`localization:readInterfaceCatalog`、`qa:readPublicCapability`、`qa:listPublicSuggestions`
- 其他依赖说明：浏览器问答岛经portal调用qa公开接口

## public-site.ResolvePublicMedia

- 级别：参考
- 文件：`modules/public-site/internal/clients.go`
- 作用：取得公开资源清单

```go
func ResolvePublicMedia(ctx context.Context, op platform.OperationContext, in ResolvePublicMediaInput) (ResolvePublicMediaResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ResolvePublicMediaInput` | 取得公开资源清单；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ResolvePublicMediaResult` | 取得公开资源清单成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 携完整PublishedRevisionRef与完整AssetVersionRef请求公开manifest
2. 未知media不可达时只返回空清单，由渲染器固定占位，不构造URL；其他错误保持失败
3. 核manifest的精确发布来源、资源身份、immutable_public与安全URL
4. 原图尺寸/alt和变体URL未在生产方manifest提供，本函数完整PublicAsset投影仍partial，不虚构尺寸或URL

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：MEDIA_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：MEDIA_NOT_PUBLIC：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：site.read；rule：public-site.read-public
- 并发：4 并发，缺图输出尺寸占位且禁止私有 URL
- 幂等：同引用修订可缓存元数据；授权仍逐响应检查
- 依赖：`media:buildDeliveryManifest`

## public-site.LoadPublishedBundle

- 级别：参考
- 文件：`modules/public-site/internal/clients.go`
- 作用：取得同一发布修订完整包

```go
func LoadPublishedBundle(ctx context.Context, op platform.OperationContext, in LoadPublishedBundleInput) (LoadPublishedBundleResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `LoadPublishedBundleInput` | 取得同一发布修订完整包；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `LoadPublishedBundleResult` | 取得同一发布修订完整包成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 携完整PublishedRevisionRef读取精确已发布正文，核hash/schema与2MiB限制
2. 原样保留Tiptap结构、标题、元数据与完整AssetVersionRef
3. 安全可用子集：仅原本一个无marks纯text的paragraph/heading可使用同源译文targetText替换；其他富文本保留原文并登记untranslatedBlockIds，不删除格式和链接
4. 旧译或缺失译文仍保留显式语言URL；复杂译文映射与翻译SEO优先规则缺口使本函数整体仍partial，不计完整ready
5. 返回前再次读取content公开权威并精确匹配同一ref

**错误**

- `VERSION_MISMATCH` / HTTP 409：REVISION_CHANGED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `NOT_FOUND` / HTTP 404：NOT_PUBLISHED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：BODY_TOO_LARGE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：site.read；rule：服务身份 public-site.read-public
- 并发：content token 只绑定单修订；失配至多重走一次检查
- 幂等：读取无写；不能回退旧正文
- 依赖：`content:readPublishedRevision`、`localization:readTranslation`、`public-site.ParseTiptapDocument`、`public-site.CheckPublication`

## public-site.ComposeHTML

- 级别：参考
- 文件：`modules/public-site/internal/html.go`
- 作用：构成完整响应文档

```go
func ComposeHTML(ctx context.Context, op platform.OperationContext, in ComposeHTMLInput) (ComposeHTMLResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ComposeHTMLInput` | 构成完整响应文档；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ComposeHTMLResult` | 构成完整响应文档成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 输出完整Go三栏HTML、当前文档父分支展开导航、正文和右侧TOC；正文标题不折叠
2. 手机文档树与TOC使用按钮展开抽屉，正文无JavaScript仍完整
3. 输出面包屑、文末上下篇及页脚源代码链接；AI未配置显示条件
4. 增强主题切换、复制Markdown与平台点击加载，问答岛标记复用qa同会话；不在服务器代浏览器重复统计

**错误**

- `VALIDATION` / HTTP 400：INVALID_TEMPLATE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：渲染内部调用
- 并发：模板启动时编译；每请求独立缓冲
- 幂等：同输入与 themeRevision 同输出结构
- 依赖：无

## public-site.BuildLLMsIndex

- 级别：参考
- 文件：`modules/public-site/internal/http_llms.go`
- 作用：生成模型可读公开索引

```go
func BuildLLMsIndex(ctx context.Context, op platform.OperationContext, in BuildLLMsIndexInput) (BuildLLMsIndexResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `BuildLLMsIndexInput` | 生成模型可读公开索引；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BuildLLMsIndexResult` | 生成模型可读公开索引成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 权威枚举并携精确publishedRevisionId读公开SEO摘要
2. 按导航稳定DFS输出标题、摘要和.md链接，输出超过maxBytes拒绝
3. 最终重读并比较每个公开引用与树水位，不出现草稿元数据

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：EXPORT_LIMIT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：可写派生文本缓存
- 授权：permission：site.read；rule：public-site.read-public
- 并发：每项在输出前批量 authority 校验
- 幂等：同公开修订集合可复用缓存
- 依赖：`public-site.BuildNavigation`

## public-site.HandleLLMsIndex

- 级别：约束
- 文件：`modules/public-site/internal/http_llms.go`
- 作用：llms.txt HTTP

```go
func HandleLLMsIndex(ctx context.Context, op OperationContext, in HandleLLMsIndexInput) (HandleLLMsIndexResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleLLMsIndexInput` | llms.txt HTTP；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleLLMsIndexResult` | llms.txt HTTP成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 读取SiteConfig.indexingEnabled；停用时404
2. 生成同次已授权公开索引
3. 发送前再次读取索引开关，停用时404

**错误**

- `VALIDATION` / HTTP 400：INDEX_DISABLED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：anonymous；rule：anonymous
- 并发：权威批量校验不使用过期索引安全结论
- 幂等：GET 幂等
- 依赖：`public-site.BuildLLMsIndex`、`site-config:readSiteConfig`

## public-site.HandleLLMsRoot

- 级别：约束
- 文件：`modules/public-site/internal/http_llms.go`
- 作用：根llms语言索引

```go
func HandleLLMsRoot(ctx context.Context, op OperationContext, in HandleLLMsRootInput) (HandleLLMsRootResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleLLMsRootInput` | 根llms语言索引；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleLLMsRootResult` | 根llms语言索引成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 读取当前启用语言，逐语言列出llms.txt和llms-full.txt
2. 使用可信publicBaseURL，不混合正文，不输出停用语言
3. 返回前重核配置与语言水位

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：DEPENDENCY_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：anonymous；rule：anonymous
- 并发：公开配置revision一致
- 幂等：GET幂等
- 依赖：`site-config:readSiteConfig`、`localization:listLanguages`

## public-site.HandleLLMsFull

- 级别：约束
- 文件：`modules/public-site/internal/http_llms.go`
- 作用：输出合并正文或分片索引

```go
func HandleLLMsFull(ctx context.Context, op OperationContext, in HandleLLMsFullInput) (HandleLLMsFullResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleLLMsFullInput` | 输出合并正文或分片索引；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleLLMsFullResult` | 输出合并正文或分片索引成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 权威枚举并读取固定修订
2. 累计 8MiB 时返回分片链接索引
3. 最终批量验证每项仍 published

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VERSION_MISMATCH` / HTTP 409：REVISION_CHANGED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：派生文本缓存
- 授权：permission：anonymous；rule：anonymous
- 并发：不得边读边发送；总时限 5s，超限 503
- 幂等：不产生付费调用
- 依赖：`public-site.BuildNavigation`、`public-site.LoadPublishedBundle`、`public-site.RenderTiptapMarkdown`、`site-config:readSiteConfig`

## public-site.HandlePage

- 级别：约束
- 文件：`modules/public-site/internal/http_page.go`
- 作用：页面 HTTP 入口

```go
func HandlePage(ctx context.Context, op OperationContext, in HandlePageInput) (HandlePageResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandlePageInput` | 页面 HTTP 入口；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandlePageResult` | 页面 HTTP 入口成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 解析路由。当前语言下没有名为 docs 的文档且存在已发布文档时，/docs 返回 302 到首篇文档
2. render 并最终权威校验
3. 校验成功且 etag 相等才 304，否则完整 200
4. 不存在或已删除时输出RenderNotFound（404）或410；页面访问统计由浏览器sendBeacon上报，服务端不重复计数
5. 按站点外观（site-config 当前外观与外观包）生成版式开关和内联样式，读不到时用默认外观

**错误**

- `VALIDATION` / HTTP 400：INVALID_ROUTE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `NOT_FOUND` / HTTP 404：NOT_PUBLISHED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：非阻塞匿名 beacon；不存请求 IP
- 授权：permission：anonymous；rule：anonymous
- 并发：请求缓冲到最终授权完成；不可先写 header
- 幂等：GET 可重复；statusCode 不缓存安全结论
- 依赖：`public-site.BuildNavigation`、`public-site.LoadPublishedBundle`、`public-site.ResolvePublicMedia`、`public-site.RewriteInternalLinks`、`public-site.RenderTiptapHTML`、`public-site.RenderTiptapMarkdown`、`public-site.ComposeHTML`、`public-site.BuildBreadcrumbs`、`site-config:readSiteConfig`、`analytics:recordCrawlerAccess`、`site-config:readPublicAppearance`、`site-config:readConfigObject`、`localization:readInterfaceCatalog`、`qa:readPublicCapability`

## public-site.HandleHome

- 级别：约束
- 文件：`modules/public-site/internal/http_page.go`
- 作用：站点首页

```go
func HandleHome(ctx context.Context, op OperationContext, in HandleHomeInput) (HandleHomeResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleHomeInput` | 站点首页；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleHomeResult` | 站点首页成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 公开问答关闭或不可用时直接进入当前语言的首篇已发布文档，未发布时显示空文档页。问答可用时按入口设置和主题显示内置首页或直接阅读文档。
2. 读取当前语言可见的公开目录，确定第一篇已发布文档入口；打开首页不调用模型
3. 提供“拥抱未来 / 使用 Agent 阅读 wiki”和“坚守传统 / 自己阅读 wiki”两种入口，分别前往整页问答与文档，两种跳转均有切换动画并尊重减少动态效果设置
4. 保留站点品牌、语言、主题与自定义页头链接；无脚本时入口仍可正常跳转，无公开文档时不生成无效阅读链接

**错误**

- `VALIDATION` / HTTP 400：SITE_NOT_INITIALIZED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：DEPENDENCY_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：可写首页派生缓存
- 授权：permission：anonymous；rule：anonymous
- 并发：主题配置 revision 绑定 cacheKey
- 幂等：GET 幂等
- 依赖：`public-site.BuildNavigation`、`public-site.ComposeHTML`、`site-config:readSiteConfig`、`site-config:readPublicHome`、`public-site.RenderAnnouncement`、`site-config:readConfigObject`、`qa:readPublicCapability`、`qa:listPublicSuggestions`

## public-site.CheckPublication

- 级别：参考
- 文件：`modules/public-site/internal/http_page.go`
- 作用：执行正文公开权威检查

```go
func CheckPublication(ctx context.Context, op platform.OperationContext, in CheckPublicationInput) (CheckPublicationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `CheckPublicationInput` | 执行正文公开权威检查；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `CheckPublicationResult` | 执行正文公开权威检查成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 比较本次dataEpoch；读取content同一公开树中的精确PublishedRevisionRef
2. 可空expectedRevision为null时读取当前引用，非null必须精确匹配；不签发或缓存第二份公开token
3. 调用validatePublications核visible/matchesCurrent/visibilityRevision和精确ref；撤回返回NOT_FOUND，未知503

**错误**

- `VERSION_MISMATCH` / HTTP 409：EPOCH_MISMATCH：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `NOT_FOUND` / HTTP 404：NOT_PUBLISHED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：site.read；rule：服务身份 public-site.read-public
- 并发：每 HTTP 请求执行，不能跨请求复用状态 TTL
- 幂等：只读，重试至请求总 deadline
- 依赖：`content:readPublicTree`、`content:validatePublications`

## public-site.HandleRootRedirect

- 级别：约束
- 文件：`modules/public-site/internal/http_page.go`
- 作用：根语言选择HTTP

```go
func HandleRootRedirect(ctx context.Context, op OperationContext, in HandleRootRedirectInput) (HandleRootRedirectResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleRootRedirectInput` | 根语言选择HTTP；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleRootRedirectResult` | 根语言选择HTTP成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 仅根路径读取当前启用语言与基准语言，按cookie→Accept-Language→基准选择
2. 返回302及当前basePath下语言首页；Vary为Accept-Language, Cookie；Cache-Control为no-store
3. 返回前重核配置和启用语言水位；带前缀页不调用

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：DEPENDENCY_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：功能语言cookie读取，不写统计cookie
- 授权：permission：anonymous；rule：anonymous
- 并发：只读配置
- 幂等：GET幂等
- 依赖：`site-config:readSiteConfig`、`localization:listLanguages`、`public-site.SelectLocale`

## public-site.HandleRobots

- 级别：约束
- 文件：`modules/public-site/internal/http_sitemap.go`
- 作用：机器人规则

```go
func HandleRobots(ctx context.Context, op OperationContext, in HandleRobotsInput) (HandleRobotsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleRobotsInput` | 机器人规则；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleRobotsResult` | 机器人规则成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 读取SiteConfig.indexingEnabled作为站点统一索引策略
2. 启用时明确Allow GPTBot/ChatGPT-User/ClaudeBot/PerplexityBot，并禁止basePath下admin和v1私有路径；停用时全部Disallow
3. 输出总sitemap及每启用语言sitemap，不产生统计cookie；返回前核配置/语言水位

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：SITE_CONFIG_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：anonymous；rule：anonymous
- 并发：配置不可达返回 503 禁止旧配置承诺
- 幂等：GET 幂等
- 依赖：`site-config:readSiteConfig`、`localization:listLanguages`

## public-site.HandleLanguageSitemap

- 级别：约束
- 文件：`modules/public-site/internal/http_sitemap.go`
- 作用：每语言sitemap

```go
func HandleLanguageSitemap(ctx context.Context, op OperationContext, in HandleLanguageSitemapInput) (HandleLanguageSitemapResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleLanguageSitemapInput` | 每语言sitemap；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleLanguageSitemapResult` | 每语言sitemap成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 读取当前语言规范URL并最终权威校验
2. 不超过10000项返回urlset；更多返回仅该语言的固定分片index
3. 撤回不保留旧URL，XML输出点转义

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：DEPENDENCY_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：anonymous；rule：anonymous
- 并发：同公开修订集合稳定分片
- 幂等：GET幂等
- 依赖：`public-site.BuildSitemapEntries`、`site-config:readSiteConfig`

## public-site.HandleSitemapIndex

- 级别：约束
- 文件：`modules/public-site/internal/http_sitemap.go`
- 作用：sitemap 索引 HTTP

```go
func HandleSitemapIndex(ctx context.Context, op OperationContext, in HandleSitemapIndexInput) (HandleSitemapIndexResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleSitemapIndexInput` | sitemap 索引 HTTP；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleSitemapIndexResult` | sitemap 索引 HTTP成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 读取启用语言并生成当前公开条目集
2. 每10000项固定分片，只为存在公开内容的语言输出当前epoch分片地址
3. 返回前核配置与语言水位，XML输出点转义

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：可写派生 XML 缓存
- 授权：permission：anonymous；rule：anonymous
- 并发：不使用已撤回分片清单
- 幂等：GET 幂等
- 依赖：`public-site.BuildSitemapEntries`、`site-config:readSiteConfig`、`localization:listLanguages`

## public-site.BuildSitemapEntries

- 级别：参考
- 文件：`modules/public-site/internal/http_sitemap.go`
- 作用：生成规范 sitemap 项

```go
func BuildSitemapEntries(ctx context.Context, op platform.OperationContext, in BuildSitemapEntriesInput) (BuildSitemapEntriesResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `BuildSitemapEntriesInput` | 生成规范 sitemap 项；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BuildSitemapEntriesResult` | 生成规范 sitemap 项成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 权威枚举当前公开导航，携精确publishedRevisionId读发布元数据
2. lastmod仅使用lastPublishedAt，不使用缓存时间；canonical URL采用可信publicBaseURL及完整公开路径
3. 最终重读并比较整份公开树和配置水位，再按loc字典排序

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：site.read；rule：public-site.read-public
- 并发：最终批量 authority 校验
- 幂等：同公开集合同分片边界
- 依赖：`public-site.BuildNavigation`、`site-config:readSiteConfig`

## public-site.HandleSitemapShard

- 级别：约束
- 文件：`modules/public-site/internal/http_sitemap.go`
- 作用：单分片 sitemap

```go
func HandleSitemapShard(ctx context.Context, op OperationContext, in HandleSitemapShardInput) (HandleSitemapShardResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleSitemapShardInput` | 单分片 sitemap；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleSitemapShardResult` | 单分片 sitemap成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 拒绝负shard，读取当前稳定并最终权威校验的公开条目
2. 每10000项切片，越界404；XML输出点转义

**错误**

- `VALIDATION` / HTTP 400：INVALID_SHARD：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：anonymous；rule：anonymous
- 并发：每响应权威校验所含条目
- 幂等：GET 幂等
- 依赖：`public-site.BuildSitemapEntries`、`site-config:readSiteConfig`

## public-site.RewriteInternalLinks

- 级别：参考
- 文件：`modules/public-site/internal/links.go`
- 作用：解析跨文档链接

```go
func RewriteInternalLinks(ctx context.Context, op platform.OperationContext, in RewriteInternalLinksInput) (RewriteInternalLinksResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `RewriteInternalLinksInput` | 解析跨文档链接；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RewriteInternalLinksResult` | 解析跨文档链接成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 输入为稳定documentId与可空blockId目标；按同次权威公开导航解析，未知目标不输出路径
2. 非空blockId读取精确发布正文核hash/schema与锚点
3. 最终再次读取并逐引用比较公开导航；变化返回STALE_RESULT，输出映射键documentId#blockId

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VERSION_MISMATCH` / HTTP 409：EPOCH_MISMATCH：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：site.read；rule：public-site.read-public
- 并发：每批 100 目标，4 并发，总 deadline 2500ms
- 幂等：读取无副作用
- 依赖：`public-site.BuildNavigation`

## public-site.ResolvePublishedLink

- 级别：约束
- 文件：`modules/public-site/internal/links.go`
- 作用：为site-config按稳定文档及块ID提供当前安全公开相对URL

```go
func ResolvePublishedLink(ctx context.Context, op OperationContext, input ResolvePublishedLinkInput) (ResolvePublishedLinkResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 沿调用链传播取消和截止 | 外部IO使用调用ctx，不创建独立重试窗口 |
| `op` | `platform.OperationContext` | 入口建立的site-config纯服务上下文和当前固定dataEpoch | 仅callerService=site-config且actor.kind=service，不接受用户委托或浏览器自声明scope |
| `input` | `ResolvePublishedLinkInput` | documentId/language/blockId全部必填，blockId可null；language已按调用方baseLanguage补齐 | 严格schema在边界一次验证，函数内不重解析服务断言/期限或重做字段schema |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ResolvePublishedLinkResult` | 当前请求安全公开链接判断；false无标题/metadata/draft/旧路径 | true才href/publication/resolvedLanguage非null且available；false三项全null；resolvedLanguage=request.language，不授予后续读取授权 |
| `error` | `error` | 失败仅公共Problem，不返回半结果 | 依赖未知返回503；权威水位变化返回公共错误表的STALE_RESULT/409，不能从旧缓存制造visible=false |

**步骤**

1. 入口静态限制仅已认证site-config纯服务调用，固定当前op.dataEpoch；公共边界一次建立服务断言、caller、严格schema和deadline，拒绝用户委托
2. 通过site-config:readSiteConfig读取已提交安全配置及revision/baseLanguage/publicBaseURL，绝不调用readPublicHome或其主页解析链，避免递归；localization:listLanguages(includeDisabled=false)提供当前启用语言权威
3. 通过content:readPublicTree的同一公开树快照按documentId取精确PublishedRevisionRef、visibilityRevision与权威canonicalPath；不存在/未公开/撤回/删除统一false/unavailable且三项null，不读取草稿或管理metadata
4. canonicalPath须由content同一公开快照提供完整分段URL编码路径，不含语言/basePath/query/fragment，正确保留被公开导航隐藏祖先的路径；不得按裁剪parentId/pathSegment自行拼slug，也不用渲染cache或事件投影替代公开权威
5. 公开目标的language未启用或已停用才false/language_unavailable；已启用语言译文暂缺继续按M06-R006显示旧译/原文，URL保留请求language，resolvedLanguage=request.language，不调用模型或创建翻译
6. blockId非null时携精确publishedRevisionId调用content:readPublishedRevision，只读当前公开正文并按LoadPublishedBundle既有hash/schema及稳定块ID规则核验；锚点不存在候选为false/anchor_missing，不偷偷退到文档顶部，不因缺译判锚点不存在
7. 复用本域BuildCanonical规范机制，将可信publicBaseURL的basePath、请求language和content权威canonicalPath恰好拼接一次，清除全部query；从原始规范URL取得同源相对路径，附已存在稳定blockId的URL编码片段，不在JSON接口写HTML属性转义串或外部origin
8. 返回公开目标的任何路径/锚点/语言候选前，以content:resolvePublicPath(canonicalPath)重核仍指同documentId和当前发布ref，以content:validatePublications核同精确ref的visible、matchesCurrent和visibilityRevision；配置/启用语言仍须保持已读revision/version及epoch。当前已知撤回只false/unavailable；仍公开但修订/路径/配置/语言水位变化直接STALE_RESULT/409，权威未知保持DEPENDENCY_UNAVAILABLE/503，不自动重算或重试
9. 成功响应no-store；true仅href/current publication/request language/available，false仅封闭reason与三项null。解析结果不授予公开正文读取权限，实际页面每次仍执行既有content最终门禁
10. 允许qa用于引用href解析，仍是当前公开发布来源；不得返回草稿或预览链接

**错误**

- `VALIDATION` / HTTP 400：严格输入schema不满足（不可重试）
- `UNAUTHENTICATED` / HTTP 401：服务断言缺失或失效（不可重试）
- `FORBIDDEN` / HTTP 403：不是site-config纯服务主体或夹带用户委托（不可重试）
- `VERSION_MISMATCH` / HTTP 409：请求dataEpoch非当前权威代次（不可重试）
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：content/配置/启用语言权威未知或不可达，不能从旧缓存推定不可见（可重试）
- `STALE_RESULT` / HTTP 409：公开引用/规范路径/visibility/config/language水位变化，不交付不一致URL（可重试）
- `DEADLINE_EXCEEDED` / HTTP 504：调用链截止到达（可重试）

- 副作用：无
- 授权：permission：service；rule：仅site-config或qa纯服务身份；只解析当前公开发布的精确文档/语言/块，返回publication供调用方再核对
- 并发：总deadline=min(ctx/op,2500ms)；外域只读快照与最终ref/path/config/language门禁，不宣称跨域单事务；水位变化直接STALE_RESULT/409，不重试
- 幂等：只读无持久副作用；同输入仅在同权威修订集合下同结果；无需Idempotency-Key，不缓存为后续授权
- 依赖：`site-config:readSiteConfig`、`content:readPublicTree`、`content:readPublishedRevision`、`content:resolvePublicPath`、`content:validatePublications`、`localization:listLanguages`、`public-site.BuildCanonical`
- 其他依赖说明：content.PublicTreeNode.required canonicalPath由根同步producer；裁剪公开树parentId不能代替完整规范路径；冻结i18n/site/editor设计及M06-R006：翻译缺失不改变显式语言URL；已绑定真实ResolvePublishedLink；正文hash按content CanonicalizeBody的键排序、mark类型升序、platform.CanonicalJSON与SHA-256，并受本域2MiB限制。水位变化的HTTP状态以公共错误表409为准。源码未编译

## public-site.BuildBreadcrumbs

- 级别：参考
- 文件：`modules/public-site/internal/navigation.go`
- 作用：生成面包屑

```go
func BuildBreadcrumbs(ctx context.Context, op platform.OperationContext, in BuildBreadcrumbsInput) (BuildBreadcrumbsResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `BuildBreadcrumbsInput` | 公开树与当前语言homeURL；字段见types.json | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BuildBreadcrumbsResult` | 生成面包屑成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 定位公开树父链并检测重复与环；未知目标拒绝
2. 使用调用方明确的homeURL输出首页与原始规范链接，不从树节点猜语言首页

**错误**

- `INTEGRITY_ERROR` / HTTP 422：公开树重复/缺父/环（不可重试）
- `NOT_FOUND` / HTTP 404：目标节点不存在（不可重试）

- 副作用：无
- 授权：permission：service；rule：渲染内部调用
- 并发：纯函数，父链最多 32
- 幂等：同树修订同结果
- 依赖：无

## public-site.BuildNavigation

- 级别：参考
- 文件：`modules/public-site/internal/navigation.go`
- 作用：构建可访问公开导航树

```go
func BuildNavigation(ctx context.Context, op platform.OperationContext, in BuildNavigationInput) (BuildNavigationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `BuildNavigationInput` | 构建可访问公开导航树；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BuildNavigationResult` | 构建可访问公开导航树成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 读取当前安全站点配置、启用语言与content权威公开树；停用语言拒绝
2. 只对同epoch公开树节点按sortKey稳定DFS排序，使用content完整canonicalPath，不从缺失祖先拼路径
3. 按100项精确PublishedRevisionRef批量核验visible/matchesCurrent及visibilityRevision
4. 返回前重读配置、语言与treeRevision水位，变化返回STALE_RESULT；未知依赖返回503

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：NAV_LIMIT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：更新派生导航投影
- 授权：permission：site.read；rule：public-site.read-public
- 并发：投影修订 CAS，不覆盖新修订
- 幂等：以 epoch/locale/sourceRevision 去重
- 依赖：`content:readPublicTree`、`content:validatePublications`、`site-config:readSiteConfig`、`localization:listLanguages`、`localization:listTranslationTitles`

## public-site.HandleNavigation

- 级别：约束
- 文件：`modules/public-site/internal/navigation.go`
- 作用：公开导航 HTTP

```go
func HandleNavigation(ctx context.Context, op OperationContext, in HandleNavigationInput) (HandleNavigationResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandleNavigationInput` | 公开导航 HTTP；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandleNavigationResult` | 公开导航 HTTP成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 读取当前权威导航并最终核验每个精确发布引用
2. 按公开树序列及水位生成SHA-256 ETag，HTTP绑定只在本函数成功之后处理If-None-Match

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：NAV_LIMIT：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：更新投影
- 授权：permission：anonymous；rule：anonymous
- 并发：不能只返回历史投影
- 幂等：GET 幂等
- 依赖：`public-site.BuildNavigation`

## public-site.BuildTOC

- 级别：参考
- 文件：`modules/public-site/internal/navigation.go`
- 作用：生成稳定锚点目录

```go
func BuildTOC(ctx context.Context, op platform.OperationContext, in BuildTOCInput) (BuildTOCResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `BuildTOCInput` | 生成稳定锚点目录；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BuildTOCResult` | 生成稳定锚点目录成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 标题H1不进入右侧目录
2. 正文H2-H4逐项使用原稳定blockId锚点
3. 同锚点冲突拒INTEGRITY_ERROR
4. 目录包含所有标题且正文不折叠

**错误**

- `VALIDATION` / HTTP 400：INVALID_TOC_DEPTH：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `INTEGRITY_ERROR` / HTTP 422：INTEGRITY_ERROR：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：渲染内部调用
- 并发：纯函数；最多 512 项
- 幂等：同 headings 同锚点
- 依赖：无

## public-site.ValidatePreviewToken

- 级别：参考
- 文件：`modules/public-site/internal/preview.go`
- 作用：每次重验拥有者草稿预览授权，不消费刷新许可

```go
func ValidatePreviewToken(ctx context.Context, op platform.OperationContext, in ValidatePreviewTokenInput) (ValidatePreviewTokenResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ValidatePreviewTokenInput` | 原子消费预览 token；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ValidatePreviewTokenResult` | 原子消费预览 token成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 仅当前admin会话可调用，核previewId与token格式大小
2. 携previewId/token及可信op.actor.subjectId调用content.validatePreviewGrant，重验本人/epoch/expiry/精确草稿
3. 仅在本次内部调用链返回已授权body与所需metadata投影；不消费一次性状态，不持久化token

**错误**

- `STALE_RESULT` / HTTP 409：TOKEN_EXPIRED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：签入身份必须一致
- 并发：SQLite CAS；重放不可通过
- 幂等：同token/actor在有效期内重复验证只读安全
- 依赖：`content:validatePreviewGrant`

## public-site.HandlePreview

- 级别：约束
- 文件：`modules/public-site/internal/preview.go`
- 作用：预览 HTTP 入口

```go
func HandlePreview(ctx context.Context, op OperationContext, in HandlePreviewInput) (HandlePreviewResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `HandlePreviewInput` | 预览 HTTP 入口；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `HandlePreviewResult` | 预览 HTTP 入口成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 从当前登录上下文与token路径/必填previewId查询建立预览输入
2. ValidatePreviewToken重验本人草稿许可，再RenderPreview输出同样式完整HTML
3. 发送前再次由content验证同grant，快照发生变化拒绝STALE_RESULT
4. 返回CSP/noindex/no-store/private与no-referrer；刷新不消费许可，不把token写日志或公开缓存

**错误**

- `STALE_RESULT` / HTTP 409：TOKEN_EXPIRED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无本域token消费状态
- 授权：permission：service；rule：identity session + token
- 并发：不允许 CDN 缓存，content 不可达返回 503
- 幂等：GET同actor/token在有效期重复只读安全
- 依赖：`public-site.RenderPreview`、`public-site.ValidatePreviewToken`

## public-site.IssuePreviewToken

- 级别：约束
- 文件：`modules/public-site/internal/preview.go`
- 作用：签发草稿预览授权

```go
func IssuePreviewToken(ctx context.Context, op OperationContext, in IssuePreviewTokenInput) (IssuePreviewTokenResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `IssuePreviewTokenInput` | 签发草稿预览授权；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `IssuePreviewTokenResult` | 签发草稿预览授权成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 即时核当前admin会话content.preview权限
2. 只以documentId和明确draftRevisionId调用content.createPreviewGrant；旧revision可选弃用，不用于授权或ID映射
3. 核拥有者返回grant的本人、文档与精确草稿，直接返回previewId/token/expiresAt；不造第二份授权真相
4. 同operationId重试由content返回同grant，有效期内刷新可重复本人预览

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `NOT_FOUND` / HTTP 404：REVISION_NOT_FOUND：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：content拥有预览grant，本域不存token原文
- 授权：permission：content.preview；rule：identity session + content.preview
- 并发：随机 256-bit token；每 token 一次消费
- 幂等：同operationId由content拥有者返回同grant，不本地签发新token。
- 依赖：`identity:checkAuthorization`、`content:createPreviewGrant`

## public-site.RenderPreview

- 级别：参考
- 文件：`modules/public-site/internal/preview.go`
- 作用：渲染受保护修订

```go
func RenderPreview(ctx context.Context, op platform.OperationContext, in RenderPreviewInput) (RenderPreviewResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `RenderPreviewInput` | 本次已验证的内部snapshot与原previewId/token，不从HTTP请求接收snapshot。 | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RenderPreviewResult` | 渲染受保护修订成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 仅接收HandlePreview本次经content验证的内部snapshot，按生产方唯一schema解析
2. 资源携原previewId/token向media请求private_no_store manifest；核精确资源身份，不进入公开缓存
3. 正文沿同一HTML块渲染和公开样式输出，标题不折叠；内部ID目标只链接当前公开目标
4. 输出noindex元数据，受保护资源依赖失败保持503，不转公开URL

**错误**

- `FORBIDDEN` / HTTP 403：FORBIDDEN：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `NOT_FOUND` / HTTP 404：REVISION_NOT_FOUND：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `DEPENDENCY_UNAVAILABLE` / HTTP 503：CONTENT_UNAVAILABLE：在步骤中的对应校验或依赖失败（可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无公开缓存写入
- 授权：permission：content.preview；rule：content.preview
- 并发：独立预览缓冲；禁用公开导航/private 标题混入
- 幂等：只读重渲染无需模型
- 依赖：`public-site.ParseTiptapDocument`、`public-site.RenderTiptapHTML`、`public-site.BuildTOC`、`public-site.ComposeHTML`、`public-site.RewriteInternalLinks`、`media:buildDeliveryManifest`

## public-site.SelectLocale

- 级别：参考
- 文件：`modules/public-site/internal/seo.go`
- 作用：确定展示语言

```go
func SelectLocale(ctx context.Context, op platform.OperationContext, in SelectLocaleInput) (SelectLocaleResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `SelectLocaleInput` | 确定展示语言；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `SelectLocaleResult` | 确定展示语言成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 已带语言前缀严格保留该语言
2. 根路径优先显式cookie
3. 解析Accept-Language q排序，zh-TW/HK→zh-Hant、zh-CN/SG→zh-Hans、pt-BR→pt
4. 无匹配基准语言
5. 翻译缺块使用旧译或原文并显式顶部提示

**错误**

- `VALIDATION` / HTTP 400：LOCALE_UNSUPPORTED：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：anonymous；rule：公开请求
- 并发：纯函数
- 幂等：相同语言集合同结果
- 依赖：无

## public-site.BuildCanonical

- 级别：参考
- 文件：`modules/public-site/internal/seo.go`
- 作用：生成规范地址

```go
func BuildCanonical(ctx context.Context, op platform.OperationContext, in BuildCanonicalInput) (BuildCanonicalResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `BuildCanonicalInput` | 生成规范地址；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `BuildCanonicalResult` | 生成规范地址成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 只信任site-config安全配置publicBaseURL，basePath与调用方语言规范路径恰好组合一次
2. 移除全部query，返回原始规范URL；HTML属性转义仅在HTML输出点执行，不污染JSON链接解析结果

**错误**

- `VALIDATION` / HTTP 400：INVALID_BASE_URL：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `VALIDATION` / HTTP 400：INVALID_ROUTE：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：渲染内部调用
- 并发：纯函数
- 幂等：相同输入同结果
- 依赖：无
- 其他依赖说明：调用方传入已读取的publicBaseURL；输入没有配置对象ID，本函数不调用readConfigObject

## public-site.RenderTiptapHTML

- 级别：参考
- 文件：`modules/public-site/internal/tiptap.go`
- 作用：按节点输出完整HTML

```go
func RenderTiptapHTML(ctx context.Context, op platform.OperationContext, in RenderTiptapHTMLInput) (RenderTiptapHTMLResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `RenderTiptapHTMLInput` | 按节点输出完整HTML；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RenderTiptapHTMLResult` | 按节点输出完整HTML成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 按生产方节点与marks转义渲染段落、标题、引用、分割、列表、任务、表格、callout与多栏
2. chroma v2.20.0高亮代码；公式只输出LaTeX源码标记containsMath
3. 资源只输出media manifest明确授权URL；未知资源固定占位，图片lazy/srcset、附件下载、画板亮暗SVG
4. 上传视频使用controls/playsinline及封面；平台只本地封面并在点击后加载拥有者快照的embedURL，页面不预取第三方播放器
5. 内部ID链接仅使用同次RewriteInternalLinks映射，未知节点或mark拒绝，不静默丢弃

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：UNSUPPORTED_SCHEMA：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `INTEGRITY_ERROR` / HTTP 422：INTEGRITY_ERROR：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：content.preview；rule：published或preview授权
- 并发：纯函数，危险href拒绝，平台iframe仅白名单
- 幂等：同document/assets/renderer版本同输出
- 依赖：`public-site.ParseTiptapDocument`、`public-site.BuildNavigation`
- 其他依赖说明：media公开元数据

## public-site.RenderTiptapMarkdown

- 级别：参考
- 文件：`modules/public-site/internal/tiptap.go`
- 作用：Tiptap输出AI可读Markdown

```go
func RenderTiptapMarkdown(ctx context.Context, op platform.OperationContext, in RenderTiptapMarkdownInput) (RenderTiptapMarkdownResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `RenderTiptapMarkdownInput` | Tiptap输出AI可读Markdown；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `RenderTiptapMarkdownResult` | Tiptap输出AI可读Markdown成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 按生产方块顺序输出段落、标题、嵌套列表、表格、代码、LaTeX与callout类型；多栏依序输出
2. 正文和链接转义，代码围栏大于原文最长连续反引号，保留原文
3. 资源只使用明确授权manifest；画板/视频用图片及已有说明，不临时生成描述
4. 内部ID链接使用同次RewriteInternalLinks映射；未知节点或mark失败，不静默丢弃

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：UNSUPPORTED_SCHEMA：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `INTEGRITY_ERROR` / HTTP 422：INTEGRITY_ERROR：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：service；rule：公开authoritative检查完成
- 并发：纯函数
- 幂等：同revision同Markdown
- 依赖：`public-site.ParseTiptapDocument`、`public-site.RewriteInternalLinks`
- 其他依赖说明：media公开元数据

## public-site.ParseTiptapDocument

- 级别：参考
- 文件：`modules/public-site/internal/tiptap.go`
- 作用：校验权威Tiptap渲染输入

```go
func ParseTiptapDocument(ctx context.Context, op platform.OperationContext, in ParseTiptapDocumentInput) (ParseTiptapDocumentResult, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 调用取消与deadline；不得携带正文到日志 | Go标准库context；用户取消/超时即停止新副作用 |
| `op` | `platform.OperationContext` | 经可信鉴权中间件构建的操作上下文；含epoch与可选恢复授权 | 公开入口actor=visitor；服务身份与delegation不接受客户端自声明；deadline不超过上游 |
| `in` | `ParseTiptapDocumentInput` | 校验权威Tiptap渲染输入；字段见本域types.json对应$defs | 严格schema，拒未知字段；字段约束与默认参数见types/requirements |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `ParseTiptapDocumentResult` | 校验权威Tiptap渲染输入成功结果；字段见types.json | 成功时满足全部required字段；失败返回零值且不泄漏半结果 |
| `error` | `error` | Go error转公共Problem；TypeScript拒绝Promise携带Problem | 成功nil；失败仅登记公共code，detail不含IP/提问/密钥 |

**步骤**

1. 在正文输入边界使用gen.PayloadValidationSpec中PublishedDocumentBody生产方自包含schema严格校验一次
2. 拒绝超出maxBytes、层级64、重复blockId/columnId/cellId及嵌套columns
3. 原样保留生产方节点与marks；收集标题和完整AssetVersionRef，不做有损归一化

**错误**

- `UNSUPPORTED_SCHEMA` / HTTP 422：UNSUPPORTED_SCHEMA：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策
- `INTEGRITY_ERROR` / HTTP 422：INTEGRITY_ERROR：在步骤中的对应校验或依赖失败（不可重试）；未完成写入回滚事务/删除临时文件；已有持久提交按本函数恢复日志继续，不倒退已提交恢复决策

- 副作用：无
- 授权：permission：content.preview；rule：published或preview已授权
- 并发：纯函数
- 幂等：同JSON/hash同结果
- 依赖：无
- 其他依赖说明：content.types.TiptapDocument

## public-site.Health

- 级别：约束
- 文件：`modules/public-site/internal/transport/server.go`
- 作用：GET /healthz普通HTTP存活检查

```go
func Health(ctx context.Context, app *Application) (httpservice.HealthStatus, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 进程/请求取消和deadline | Go标准库；不携敏感正文到日志 |
| `app` | `*transport.Application` | 本域已装配应用句柄 | x-internal；HTTP不能提供或序列化 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `status` | `httpservice.HealthStatus` | 公共liveness安全字段 | 仅module/version/status/capabilities |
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

## public-site.Ready

- 级别：约束
- 文件：`modules/public-site/internal/transport/server.go`
- 作用：GET /readyz普通HTTP就绪检查

```go
func Ready(ctx context.Context, app *Application) (httpservice.ServiceReadiness, error)
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `ctx` | `context.Context` | 进程/请求取消和deadline | Go标准库；不携敏感正文到日志 |
| `app` | `*transport.Application` | 本域已装配应用句柄 | x-internal；HTTP不能提供或序列化 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `readiness` | `httpservice.ServiceReadiness` | 本域启动/恢复就绪与公开门禁状态 | ready不等于维护已解除，publicRequestsAllowed必须显式false |
| `error` | `error` | 成功nil；失败公共Problem或进程安全退出原因 | 不把secret/路径凭证/IP写detail |

**步骤**

1. 确认配置/本域schema/journal/control区与服务身份信任锚完整并在lifecycle ready或维护控制ready；返回当前active数据代次与本域恢复回执状态
2. 已初始化时核activeDataEpoch等于runtime目标代次；关键运行权威不可达或旧epoch返回503；site-config本域读取自身权威
3. 维护中本域已换入目标数据可返回200 control-ready但publicRequestsAllowed=false，使全域回执检查不会和维护门禁互相等待；所有域完成后runtime解除维护才开放
4. 未初始化可仅带初始化能力ready，activeDataEpoch=null；无AI渠道不使基础内容能力失败，能力缺项显式呈现

**错误**

- `DEPENDENCY_UNAVAILABLE` / HTTP 503：关键依赖/本域journal未恢复/epoch未匹配（可重试）

- 副作用：无
- 授权：permission：anonymous；rule：进程启动控制面；Health/Ready为匿名安全状态；业务路由仍各自鉴权，初始化不调用模型
- 并发：有界只读快照；依赖请求总deadline1500ms，禁止模型探测
- 幂等：GET只读重复安全
- 依赖：`platform.ReadRuntime`
- 其他依赖说明：site-config.readRuntimeState（site-config本域自身读取）

## public-site.CrawlerFamily

- 级别：参考
- 文件：`modules/public-site/internal/crawler.go`
- 作用：识别固定AI搜索引擎类别

```go
func CrawlerFamily(userAgent string) string
```

**输入**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `userAgent` | `string` | 访客User-Agent，仅内存使用 | 不记录原文 |

**输出**

| 名称 | 类型 | 说明 | 约束 |
|---|---|---|---|
| `result` | `string` | 固定爬虫类别；未知返回空 | 固定枚举 |

**步骤**

1. 匹配已知爬虫名称
2. 返回固定类别或空

**错误**

- 无

- 副作用：无
- 授权：anonymous
- 并发：纯函数
- 幂等：同输入同结果
- 依赖：无
