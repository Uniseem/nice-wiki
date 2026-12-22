# 平台公共库（L01）

各服务共用的基础设施实现，Go module `nice-wiki/libs/platform`。决策见 [ADR0005](../../docs/adr/0005-engineering-and-deployment.md)。

只放与业务无关的机制：服务断言与用户委托、可信操作上下文、公共错误输出、outbox 登记与转发、inbox 去重与事件订阅、任务领取循环、模型调用助手、配置加载、运行状态校验、进程模板，以及生成服务密钥的 `nw-keys` 工具。

规则：

- 不含任何业务规则，不访问任何服务的私有数据，不导入服务代码；服务只经本库公开函数使用这些机制。
- 各服务的 RelayOutbox、ConsumeEvents、RunWorker、InvokeModel、main、BuildApplication、Serve 等约束函数只装配本域参数并调用本库。
- 改动本库视为公共契约变更，改完跑 `make build` 确认所有服务仍能编译。

资料：[函数合同](docs/functions.md)、[文件目录](docs/files.md)、[机器合同](contracts/implementation.json)、[类型](contracts/types.json)。

ServiceConfig的可选`masterKeyRef`（环境覆盖`NW_MASTER_KEY_REF`）只传递部署主密钥绝对路径；配置加载不打开密钥，使用域按具体加密操作读取。

## pi 沙盒（pisandbox）

`pisandbox` 在受限子进程里跑原生 pi 会话（[sky-valley/pi](https://github.com/sky-valley/pi) 的 `coding.Session`）。子进程是本程序自身加 `__pi-sandbox <目录>` 子命令：清空环境变量，工作目录设为给定目录，Linux 上用 Landlock 只允许读这个目录、禁止写文件和联网（内核不支持 Landlock 时拒绝运行；macOS 只用于本机开发，不加限制）。只开 read、grep、find、ls 四个只读工具，长对话由 pi 自带的压缩处理。子进程不发网络请求：模型请求按行写到标准输出，父进程经模型网关执行后写回标准输入。每轮结束导出会话（压缩过则导出压缩后的视图），下一轮原样传回。

`GatewayMessage` 支持 assistant `toolCalls` 和 tool `toolCallId`；完整 `ModelOutput` 可携带 `toolCalls` 与 `finishReason`。`ValidateToolConversation` 校验成对历史，`ValidateToolCalls` 拒绝残缺 JSON、非对象参数和重复身份。角色与工具过程须由服务端持久记录重放，不解释访客 JSON 为角色。

## 运行状态与升级

单文件和独立进程通过各模块的 `Service()` 使用同一个应用工厂。服务在打开业务库之前核对站点状态与私有目录。旧版跨服务备份的屏障或恢复未结束时停止启动，必须先用原版本完成维护。启动不改写旧控制记录。业务库迁移、日志恢复、文档历史和账号恢复由各域负责。

业务请求通过 `AdmitBusiness` 校验运行状态与数据代次。需要提交事件或后台写入的服务用同一份 `lifecycle.Admission` 约束写窗口，批次结束即释放。关机先停止接收请求，等待后台任务结束后再关闭各域存储。

## 原模型调用只读观察

标准`modelclient.NewGatewayClient`的`GatewayResponseValidators`必须有`CreateInvocationResult`、`CancelInvocationResult`、`StreamEvent`、`GetInvocationResult`、`LookupInvocationResult`五个真实生产方schema校验器。旧`RawGatewayClient`三方法接口保持；可选`RawLookupGatewayClient.LookupInference(ctx,body)`和`RawCurrentGatewayClient.ReadInference(ctx,id)`提供只读端口。公共可选`InvocationLookupReader.LookupInference(ctx,key,input)`与`CurrentInvocationReader.GetInference(ctx,id)`返回`GatewayInvocationSnapshot{Invocation,Output?}`。

`InvokeModel`先以原完整请求和原幂等键查找。只有可信tracking的专用INVOCATION_NOT_ACCEPTED(404)否证明，且原付费截止仍有效才Create相同原键/原输入；缺tracking、孤立记录或读取失败不当作不存在，不更换键。原付费deadline只约束原Create/执行，过期后仍可用独立5秒的只读RPC截止观察；原owner、actor、root、site、epoch、qa/background费用类别及完整body保持，不重签/续消费permit。取消同原ID也用独立短控制截止，不能把过期付费op直接送去导致取消被拒。

`InvokeModelOutcome.CurrentSnapshot`只保留真实已观察的当前权威，与`Events`独立；错误或取消仍保留已接受ID、最后有效快照和已收事件，调用方不得丢弃这些事实。完整winning output可直接交付；`ModelOutput.Text`指针区分真实空文本与缺失，文本不超过64KiB UTF8，chat/vision/translation与embedding/rerank字段互斥。未知费用不抹去完整结果，也不伪造零账单。

首次历史读取从排他序号0开始，最多4096条，缺号或超限失败而不静默拼接。历史终态、断流及EOF后都读当前权威；过时的StreamError/charge_unknown仍保留在Events，但不作为当前终态回调，不掩盖后来完整结果。不会合成SSE事件。旧完整文本若只有真实持久事件，仍按原序号读完并保留；缺完整证据失败关闭，不将旧付费结果当404重派。当前实际Get/Lookup故障均不能触发新模型费用。

owner恢复查询使用`modelclient.ObserveInvocation(ctx,client,op,knownInvocationId)`或`LookupModelInvocation(ctx,client,op,originalInvokeRequest)`，只读原ID或完整原body/key。二者即使原付费截止仍有效也没有Create、Cancel或模型分支，不调用可创建的InvokeModel，不回调SSE；即使原截止已过也可按原scope获得fresh5秒读取。业务owner必须锁外执行网络观察，再以原持久输入/hash/阶段证明决定本地恢复，不从工具返回推导新的收费许可。

原键查找的普通NOT_FOUND可能为旧部署或路由缺失，绝不作为原调用未接受证明。只有lookup在真实marker和完整原键/body/root/site/epoch核对后产生的`INVOCATION_NOT_ACCEPTED`精确码才允许Invoke在原付费截止有效时Create原键。只读工具保留该精确码，已知ID的Get404仍Integrity。
