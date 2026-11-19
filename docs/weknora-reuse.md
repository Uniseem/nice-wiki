# WeKnora 源码复用清单

复用基线为 Tencent/WeKnora 提交 [`53ce747b5ca4c5b1b8e001a3d93769fd331eada8`](https://github.com/Tencent/WeKnora/tree/53ce747b5ca4c5b1b8e001a3d93769fd331eada8)。复杂文档解析器直接集成 Python 源码。独立检索算法移植到 TypeScript。Agent 和 Wiki 模块复用工具、证据与版本化思路，接入 nice-wiki 的任务与发布模型。

每项引入记录上游提交、原始文件、本地去向和适用许可。复制源码或测试样例时保留相应声明。运行依赖按各自许可和锁定版本管理。[WeKnora 许可证](https://github.com/Tencent/WeKnora/blob/53ce747/LICENSE) · [上游 Python 依赖](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/pyproject.toml)

## 文档解析

计划放在 `vendor/weknora/docreader/`。按实际导入关系拷贝解析器、辅助模块与代表性测试。nice-wiki 自己编写本地进程入口和输入输出适配。Python 侧负责解析，Worker 将正文、资源、原文位置与诊断写入资料版本。

| 能力 | 上游源码 | 集成方式 |
| --- | --- | --- |
| 公共协议与格式分派 | `parser/base_parser.py`、`parser/chain_parser.py`、`parser/parser.py`、`parser/registry.py`、`models/document.py` | 复制公共模型及依赖，根据实际文件类型和可用解析能力加载对应模块。保留文件头识别、引擎回退和资源清单。[分派](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/parser/parser.py) · [注册表](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/parser/registry.py) |
| PDF | `pdf_parser.py` 的 `PDFParser`、`PDFScannedParser`，以及 `source_locator.py`、`stream.py` | 直接复用文字层、扫描页、内嵌图及坐标处理。Worker 对扫描页调用 OCR，并按页合回原文。用 PDF 路由和位置样例核对。[解析器](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/parser/pdf_parser.py#L2181) · [路由测试](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/tests/test_pdf_router.py) |
| Word | `doc_parser.py`、`docx2_parser.py`、`docx_merge.py` | 直接复用样式、段落、表格和合并单元格处理，旧版格式的本地转换依赖随解析能力交付。[解析器目录](https://github.com/Tencent/WeKnora/tree/53ce747/docreader/parser) · [合并单元格测试](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/tests/test_docx_merge.py) |
| Excel | `excel_parser.py`、`excel_convert.py`、`xlsx_merge.py`、`xlsx_repair.py` | 直接复用工作表、合并单元格、百分比和文件修整逻辑。[解析器](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/parser/excel_parser.py) · [百分比测试](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/tests/test_xlsx_percent_format.py) |
| PPT | `markitdown_parser.py`、`ppt_convert.py`、`pptx_media.py` | 直接复用 MarkItDown 适配、旧版 PPT 转换和幻灯片媒体处理。[MarkItDown](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/parser/markitdown_parser.py) · [PPT 转换](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/parser/ppt_convert.py) |
| HTML、MHTML、EPUB、XMind 与网页 | `html_parser.py`、`mhtml_parser.py`、`epub_parser.py`、`xmind_parser.py`、`web_parser.py` 的 `StdWebParser.scrape` | 直接复用正文、章节、资源和可选的 WebKit 渲染。网址抓取边界和快照版本由 nice-wiki 管理。静态抓取提供网页渲染失败时的解析来源。[解析器目录](https://github.com/Tencent/WeKnora/tree/53ce747/docreader/parser) · [网页解析器](https://github.com/Tencent/WeKnora/blob/53ce747/docreader/parser/web_parser.py#L154) |
| 图片、Markdown、TXT、CSV、JSON | `image_parser.py`、`markdown_parser.py`、Go 的 `SimpleFormatReader` | 复用图片及 Markdown 解析。移植文本编码识别和简单格式转换。OCR 调度参考上游 `image_multimodal.go`。[简单格式读取](https://github.com/Tencent/WeKnora/blob/53ce747/internal/infrastructure/docparser/builtin_converter.go) · [图片处理](https://github.com/Tencent/WeKnora/blob/53ce747/internal/application/service/image_multimodal.go) |
| Office 原文位置 | `internal/sourceloc/office.go`、`assign.go`、`internal/types/source_locator.go` | 移植核心区间映射，保留段落、幻灯片、工作表行或文本范围。按位置选少量精度用例对照。[Office 映射](https://github.com/Tencent/WeKnora/blob/53ce747/internal/sourceloc/office.go) · [位置模型](https://github.com/Tencent/WeKnora/blob/53ce747/internal/types/source_locator.go) |

扫描 PDF 的页图由 Python 解析器输出，OCR 调用由 Worker 编排。旧 Office、动态网页和增强 PDF 版面分析的依赖重量不同，采用各自的本地解析能力配置。[上游解析流程](https://github.com/Tencent/WeKnora/blob/53ce747/website-docs/03-features/03-document-parsing.md)

## 分块、检索和图谱

| 能力 | 上游符号 | 集成方式 |
| --- | --- | --- |
| 标题分块与父子映射 | `splitByHeadingsImpl`、`SplitParentChild`、`mapChildrenToSource`、`enforceChunkBudget` | 移植边界、章节路径及预算，保留 CRLF、emoji、重复表格行的偏移语义。[分块入口](https://github.com/Tencent/WeKnora/blob/53ce747/internal/infrastructure/chunker/strategy.go#L143) · [父子块偏移测试](https://github.com/Tencent/WeKnora/blob/53ce747/internal/infrastructure/chunker/parent_child_offsets_test.go) |
| 中文关键词 | SQLite 检索的 `tokenizeCJKBigram`、`sanitizeFTS5Query` | 移植中文切词和 FTS 查询构造，入库与查询共用同一词法。[SQLite 检索](https://github.com/Tencent/WeKnora/blob/53ce747/internal/application/repository/retriever/sqlite/repository.go#L923) |
| 排名融合 | `fuseWithRRF`、`bestRanks` | 移植按排名融合和稳定排序，复用少量独立排名与去重用例。[RRF 源码](https://github.com/Tencent/WeKnora/blob/53ce747/internal/application/service/knowledgebase_search_fusion.go#L171) · [融合测试](https://github.com/Tencent/WeKnora/blob/53ce747/internal/application/service/knowledgebase_search_fusion_test.go) |
| 重排与去冗 | `CleanPassage`、`SelectMMR` | 移植保护代码围栏的清洗与 MMR 去冗。[清洗](https://github.com/Tencent/WeKnora/blob/53ce747/internal/reranking/passage.go#L65) · [MMR](https://github.com/Tencent/WeKnora/blob/53ce747/internal/reranking/mmr.go#L17) |
| 图谱抽取 | `extract_graph`、`extract_entity`、`graph_extraction.yaml`、`selectGraphChunks` | 改写提示词与样例，按我们的结构化契约要求边级原文证据。[配置](https://github.com/Tencent/WeKnora/blob/53ce747/config/config.yaml#L52) · [示例](https://github.com/Tencent/WeKnora/blob/53ce747/config/prompt_templates/graph_extraction.yaml) · [抽取范围](https://github.com/Tencent/WeKnora/blob/53ce747/internal/application/service/knowledge_post_process.go#L704) |
| 图谱回读 | `search_entity.go`、`queryGraph`、`relationsBackedBy` | 复用证据校验与关系回读做法，用本地 SQLite 有向边实现一跳查询。[回读](https://github.com/Tencent/WeKnora/blob/53ce747/internal/application/service/chat_pipeline/search_entity.go#L119) · [证据校验](https://github.com/Tencent/WeKnora/blob/53ce747/internal/agent/tools/query_knowledge_graph.go#L836) |

## Agent、引用和 Wiki

| 能力 | 上游符号 | 集成方式 |
| --- | --- | --- |
| 多轮搜索与回读 | `search_knowledge.go`、`read_document.go` 的 `readAroundChunk`、`readByQuery` | 沿用工具语义与结果预算，工具适配到本地检索模块。[搜索](https://github.com/Tencent/WeKnora/blob/53ce747/internal/agent/tools/search_knowledge.go#L189) · [回读](https://github.com/Tencent/WeKnora/blob/53ce747/internal/agent/tools/read_document.go#L349) |
| 引用 | `ProtocolPrompt`、`ExpandText`、`StreamDecoder.Feed/Flush` | 移植本轮证据句柄、拆帧解码和持久引用。由 nice-wiki 校验访问范围及资料版本。[引用协议](https://github.com/Tencent/WeKnora/blob/53ce747/internal/modelcontext/citations.go) · [流式解码](https://github.com/Tencent/WeKnora/blob/53ce747/internal/modelcontext/stream.go#L238) |
| Agent 循环 | `executeLoop`、`runReActIteration` | 参考上游工具调用与结果回填语义，由 TypeScript AI SDK 执行多步工具调用，任务和权限交给本地应用。[执行循环](https://github.com/Tencent/WeKnora/blob/53ce747/internal/agent/engine.go#L705) |
| Wiki 改写与恢复 | `wiki_write_page.go`、`wiki_replace_text.go`、`RevertPageToVersion` | 参考整页写入、精确替换和以新版本恢复。跨页、首页、导航和主题作为本项目的站点变更单统一发布。[页面写入](https://github.com/Tencent/WeKnora/blob/53ce747/internal/agent/tools/wiki_write_page.go#L92) · [精确替换](https://github.com/Tencent/WeKnora/blob/53ce747/internal/agent/tools/wiki_replace_text.go#L75) · [版本恢复](https://github.com/Tencent/WeKnora/blob/53ce747/internal/application/service/wiki_page.go#L418) |

## 问答工具时间线

沿用上游提交 `53ce747b5ca4c5b1b8e001a3d93769fd331eada8` 的 `frontend/src/composables/useChatStreamHandler.ts` 和 `frontend/src/views/chat/components/AgentStreamDisplay.vue` 中以调用 ID 合并 `tool_call` 与 `tool_result`、待完成状态和展开结果的做法。React 对应实现位于 `src/components/agent-steps.ts` 和 `src/components/ask.tsx`，接入本地持久化 SSE。访客工具条目随已授权的答案交付。
