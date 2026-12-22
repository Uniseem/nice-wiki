# M09 Agent 问答、引用与记录

负责访客对话、主 Agent 自主查阅与逐事件流式回答，保留公开过程、引用、反馈和隔离诊断。问答记录默认保留 15 天，到期清除正文与工具历史；不提供共享答案缓存或前置模型判定。

回答直接跑原生 pi 会话（`libs/platform/pisandbox`）。提问前把全部已发布文档导出成 Markdown 目录（数据目录下 `active/library/<版本>`，每篇一个 .md，按文档树分文件夹，`README.md` 是总目录；内容没变就复用），每个正文块前有一行 `<!-- cite:citation.<id> -->`，回答照抄这个标识就是段落级引用。pi 在只能读这个目录的子进程里用 read、grep、find、ls 自己查阅；访客所在页面作为提示附在问题后。每个会话保存 pi 导出的会话记录，下一轮原样恢复；上下文快占满回答模型窗口时由 pi 自带的压缩把较早的轮次写成摘要（问答策略里可关）。策略里的最大模型轮数和工具调用数限制每轮问答。⌘K 全文检索直接在已发布正文块里按关键词匹配。

- [requirements](docs/requirements.md)
- [architecture](docs/architecture.md)
- [data](docs/data.md)
- [api](docs/api.md)
- [workflows](docs/workflows.md)
- [files](docs/files.md)
- [functions](docs/functions.md)
- [operations](docs/operations.md)
- [product-matrix](docs/product-matrix.md)
- [acceptance](docs/acceptance.md)

- [types.json](contracts/types.json)
- [implementation.json](contracts/implementation.json)
- [openapi.json](contracts/openapi.json)
- [events.json](contracts/events.json)

依赖：[根文档标准](../../docs/documentation-standard.md)、[公共类型](../../contracts/common.schema.json)、[权限](../../contracts/permissions.json)、[唯一AI任务目录](../../contracts/ai-tasks.json)、[产品保持原则](../../docs/product-preservation.md)、[AI上下文与缓存](../../docs/ai-context-and-cache.md)。

## 进度与新会话交接

进度见根 [STATUS.md](../../STATUS.md)；有规格不代表已有实现，以代码为准。
