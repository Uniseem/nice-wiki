# M09 Agent 问答、引用与记录

负责访客对话、主 Agent 自主查阅与逐事件流式回答，保留公开过程、引用、反馈和隔离诊断。问答记录默认保留 15 天，到期清除正文与工具历史；不提供共享答案缓存或前置模型判定。

主循环是本进程内的 pi Agent 循环（`libs/platform/piagent`），只开放两个只读工具：`search_documents` 按关键词查找 PageIndex 章节，`read_document` 查看章节树和正文；文档目录和全站概括在提问前作为背景注入。使用路由首选模型的默认窗口，历史超窗时从最早的轮次丢起；策略里的最大模型轮数和工具调用数限制每轮问答。本轮工具消息保存在问答私有记录中，跨轮重放前核对公开来源版本。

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
