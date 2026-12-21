# M08 知识库（PageIndex）

文档发布后，把 content 的权威发布正文转成 Markdown，交给内嵌的开源 [PageIndex](https://github.com/VectifyAI/PageIndex) 建章节树；章节摘要、文档描述和全站概括由知识库模型（任务 `knowledge.summary`）经模型网关生成。问答读章节树、按关键词检索章节、读全站概括和分层目录导航。不使用嵌入模型和向量索引。

- 建树：`internal/tree/build.go`（后台循环逐篇建树，PageIndex 子进程见 `libs/platform/pageindex`）。
- 读取与检索：`internal/tree/read.go`、`internal/tree/guide.go`；全站概括：`internal/overview`。
- 旧版向量索引的数据表保留不再使用；`docs/` 下部分设计文档仍描述旧的分块与向量方案，以代码和合同为准。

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
