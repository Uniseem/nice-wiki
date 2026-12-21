# 第三方声明

新main的R1起开始使用以下第三方依赖，选型与许可经ADR0005确认；未复制其源码进仓库。

- oapi-codegen v2.5.1 与 oapi-codegen/runtime v1.1.2（Apache-2.0）：make gen从各域openapi.json生成本域DTO与严格服务端接口，`go run`按固定版本调用；生成物重生成即可整体替换。
- openapi-typescript 7.10.1（MIT）：make gen生成浏览器API类型，`pnpm dlx`按固定版本调用。
- kin-openapi v0.133.0（Apache-2.0，匹配oapi-codegen v2.5.1依赖图）：生成代码的嵌入spec加载与请求/响应校验；自R1-01起随各域go.mod作为库依赖引入，libs/platform的apivalidate用其openapi3filter做入口请求校验；间接依赖以其go.mod为准（gorilla/mux等仅为其测试依赖，只记go.sum校验和，不编入程序）。
- modernc.org/sqlite v1.59.0（BSD-3，ADR0005已批准的纯Go SQLite驱动）：各域私有业务库存储引擎（identity、site-config、jobs、content、media、traffic-guard、localization、memory、model-gateway、knowledge、qa）；自R1-01私有持久化工作包起引入，间接依赖以其go.mod为准。
- golang.org/x/crypto v0.55.0（BSD-3-Clause）：identity口令规则使用Argon2id；仅通过模块依赖引用，不复制源码。
- golang.org/x/text v0.41.0（BSD-3-Clause，ADR0005已批准）：identity账号名NFC规范化、knowledge与qa文本NFKC规范化、qa语言标签BCP 47解析；仅通过模块依赖引用，不复制源码。

- 前端工程（React，界面组件由 libs/platform/web/ui/kit 封装 Fluent UI React v9 与 react-aria-components）：仓库根一个 pnpm 工程，版本以根目录 `pnpm-lock.yaml` 为准，只作依赖打包，不复制源码。
  - react / react-dom 19.3.1（MIT，Copyright (c) Meta Platforms, Inc. and affiliates），来源 https://github.com/facebook/react 。
  - react-aria、react-aria-components、@react-aria/ssr、@react-aria/utils、@internationalized/date（Apache-2.0，Copyright Adobe）：后台与公开页自建组件（libs/platform/web/ui/kit）的交互与无障碍行为，只作依赖打包，来源 https://github.com/adobe/react-spectrum 。
  - tailwindcss、@tailwindcss/vite 4.3.3（MIT，Copyright Tailwind Labs, Inc.）与 tw-animate-css 1.4.0（MIT）：样式构建。
  - @fluentui/react-components 9.75.3（MIT，Copyright (c) Microsoft Corporation）：Fluent 2 设计体系的界面组件与主题，只作依赖打包，来源 https://github.com/microsoft/fluentui ，见 [MIT 许可](docs/licenses/Fluent-UI-React-MIT.txt)。
  - @fluentui/react-icons 2.0.348（MIT，Copyright (c) Microsoft Corporation）：Fluent System Icons 界面图标，只作依赖打包，来源 https://github.com/microsoft/fluentui-system-icons 。
  - GitHub 标志：Fluent 图标不含品牌标志，公开菜单与后台菜单编辑沿用 Gravity UI Icons 2.22.0 的 LogoGithub 路径（MIT，Copyright (c) 2022 YANDEX LLC，见 [MIT 许可](docs/licenses/Gravity-Icons-MIT.txt)），不再依赖该图标包。
  - Tiptap 3.32.0（MIT，Copyright Tiptap GmbH）：@tiptap/core、react、starter-kit、extensions、extension-link、extension-table、extension-task-list、extension-task-item、extension-highlight、pm；文档编辑器。
  - react-markdown 10.1.0（MIT，Copyright (c) Espen Hovlandsdal）与 remark-gfm 4.0.1（MIT，Copyright (c) Titus Wormer）：公开页 AI 问答回答的 Markdown 渲染（含表格），不渲染 HTML，来源 https://github.com/remarkjs/react-markdown 、https://github.com/remarkjs/remark-gfm 。
  - vite 7.3.7、@vitejs/plugin-react 5.2.0（MIT）与 typescript 6.0.3（Apache-2.0，Microsoft）：构建与类型检查，只在构建时使用。

OpenAPI、JSON Schema、RFC等链接是协议参考，未复制其实现。设计提及Go/Vue等技术不代表已安装依赖；实施前逐项确认版本、许可、版权与复制范围，新增借用项目取得用户确认，再记录到本文件。GPL代码只参考，不复制；Docmost社区版编辑器扩展是唯一例外（AGENTS与ADR0005）。

- golang.org/x/net v0.58.0 / idna（BSD-3-Clause，Copyright 2009 The Go Authors）：平台公开地址IDNA Lookup规范化，仅模块引用、不复制代码。实施时读取官方Go模块原LICENSE核对；该版本为当前Go1.25可兼容的最高发布版，较新版本要求更高工具链。传递依赖由VPS go命令锁定，不手写go.sum。

- github.com/alecthomas/chroma/v2 v2.20.0（MIT，ADR0005已选）：公开代码高亮，来源 https://github.com/alecthomas/chroma/tree/v2.20.0 ，仅依赖不复制业务代码。
- katex 0.16.22（MIT，Copyright (c) 2013-2020 Khan Academy and other contributors）：公开页公式渲染与编辑器里的公式预览，来源 https://github.com/KaTeX/KaTeX/tree/v0.16.22 ，随 portal 静态文件（/_site/katex/）分发其脚本、样式、字体，不改动源码。

- github.com/tiktoken-go/tokenizer v0.7.0（MIT，Copyright (c) 2023 tiktoken-go）：经2026-10-18用户明确批准，用于模型网关显式绑定编码的离线BPE；固定来源 https://github.com/tiktoken-go/tokenizer/tree/v0.7.0 ，原许可 https://github.com/tiktoken-go/tokenizer/blob/v0.7.0/LICENSE 。仅Go模块依赖，不复制实现；发布程序保留依赖原LICENSE。
- github.com/ledongthuc/pdf v0.0.0-20260907135840-6c8c28e0e8a0（BSD-3-Clause，Copyright 2009 The Go Authors）：同次用户批准的PDF项目，实际固定版本为BSD三条款，非最初提问误称的MIT。来源 https://github.com/ledongthuc/pdf/tree/6c8c28e0e8a0 ，原许可 https://github.com/ledongthuc/pdf/blob/6c8c28e0e8a0/LICENSE 。用于有界隔离提取，仅模块依赖；保留原版权、许可与免责声明，不复制业务实现。

本仓保留新批准依赖的固定原许可全文：[tokenizer MIT](docs/licenses/tiktoken-go-tokenizer-v0.7.0.LICENSE)、[PDF BSD三条款](docs/licenses/ledongthuc-pdf-6c8c28e0e8a0.LICENSE)。随二进制分发本声明和这些原许可，不以链接替代应保留文本。

- github.com/oschwald/maxminddb-golang v1.13.1（ISC，ADR0005/D51已确认）：analytics只读取可信部署提供的本地MaxMind数据库，不下载数据库、不发送原始地址；libs/platform/geoip 用同一版本给 portal 查访客国家（语言建议的信号），只转国家代码，地址不出入口；固定来源 https://github.com/oschwald/maxminddb-golang/tree/v1.13.1 ，许可原文 https://github.com/oschwald/maxminddb-golang/blob/v1.13.1/LICENSE 。仅Go模块依赖，不复制源码；数据库内容不属于该库许可，仍由部署方自行提供合法数据。go.sum由GitLab Go工具生成。

## DB-IP Lite Country（IP 国家数据）

经用户 2026-10-21 确认，语言建议的 IP 国家信号使用 DB-IP 的免费 IP to Country Lite 数据库（MMDB 格式，按月更新），许可 CC BY 4.0（https://creativecommons.org/licenses/by/4.0/），署名要求为 “IP Geolocation by DB-IP”（https://db-ip.com）。数据文件不进仓库：本地由 `scripts/dev.py` 从 https://download.db-ip.com/free/ 下载当月版本，部署时由运维放置并在 portal 配置 `geoipCountryDBRef` 指向它；只在入口内存里查询国家代码，不保存地址。

## opencode（设计参考，未复制代码）

模型网关的“接入供应方 / 添加模型”流程参照 opencode 的做法：供应方和模型来自 models.dev 目录，接入时只填密钥，模型从目录带出名称、上下文和模态，热门供应方排前。来源 https://github.com/anomalyco/opencode （提交 4d5965762ec5e0d1a0b14630553fc62b51a11fba），许可 MIT，Copyright (c) 2025 opencode。用户于 2026-10-21 要求参考其实现、按许可自行决定照写或复制；opencode 的 MIT 比本仓库的 AGPL-3.0 宽松，本仓库用 Go 与 React 重写，未复制其源码或数据文件，因此无需随附其许可全文。

## models.dev 公开模型目录数据

用户于2026-10-18明确批准仅引入MIT公开目录JSON，未复制业务代码。来源[models.dev API](https://models.dev/api.json)，固定内容版本`sha256:80a19a3c78de1a7b0eb0a72e13e44df21180f0681d6cdf1dbd4c4c345fae3fb6`，原始5806411字节，取回时间2026-10-18T07:44:00.690256Z。API数据版本以实际内容hash固定，不声称某开发分支commit生成该数据。版权Copyright (c) 2025 models.dev，许可MIT，原文见[登记许可](docs/licenses/models-dev-MIT.txt)及内置目录LICENSE，source.json保留来源与ETag。

## go-git v5.16.3

ADR0005已批准的版本镜像依赖，固定github.com/go-git/go-git/v5 v5.16.3，Apache-2.0；Copyright 2018 Sourced Technologies, S.L.。原许可见[固定版本许可](docs/licenses/go-git-v5.16.3-Apache-2.0.txt)，源为[官方tag](https://github.com/go-git/go-git/tree/v5.16.3)。数据保护独立WIP拟通过依赖API使用，不复制业务实现；本次main尚未引入该依赖，保留固定版本许可登记，未执行远程业务镜像同步。

## Excalidraw 与 React（后台编辑器画板）

后台内容编辑器的画板块使用 @excalidraw/excalidraw 0.18.1（MIT，Copyright (c) 2020 Excalidraw），与后台共用 react / react-dom 19.3.1。来源 https://github.com/excalidraw/excalidraw/tree/v0.18.1 ；仅作为 npm 依赖打包进后台应用，由根目录 pnpm-lock.yaml 固定，不复制其源码；画板代码只在用户打开画板时懒加载。画板用到的字体（Excalifont、Virgil、Cascadia Code、Comic Shanns、Liberation Sans、Lilita One、Nunito、小赖字体等，均随 @excalidraw/excalidraw 包分发，各自按 SIL OFL 或同类宽松许可发布）在构建时原样复制到后台静态目录（/_admin/excalidraw/），不改动、不单独再分发。

## ZCode 工具活动界面与 Lucide 图标

用户要求沿用 [ZCode 官方开源仓库](https://github.com/zai-org/ZCode) 的工具加载链与图标。参考版本为仓库 `package.json` 标示的 3.16.2（main 源码，无同名 tag）。旧版问答工具摘要改编自 `packages/ui/src/ToolCallBlocks/ToolSummaryRow.tsx`、`ToolLayout.tsx` 及 read/search/explore 渲染器：保留静态搜索图标、运行文字扫光、悬停展开箭头及行内摘要；接入本站 SSE 与 HeroUI 主题，参数、分页和耗时在详情中展开。Copyright 2026 Z.AI Co., Ltd，Apache-2.0；原许可见 [ZCode Apache-2.0](docs/licenses/ZCode-Apache-2.0.txt)，适用声明见 [ZCode NOTICE 摘录](docs/licenses/ZCode-NOTICE.txt)。新版使用本站自建的工具调用列表展示问答进度。

图标通过 `lucide-react` 1.17.0 依赖使用，与上述 ZCode 源码声明的版本一致；使用其 Search、Wrench、ChevronRight 及对话操作图标。Copyright (c) 2026 Lucide Icons and Contributors，ISC；源自 Feather 的图标另受 MIT 许可约束，Copyright (c) 2013-present Cole Bemis。来源 [Lucide 官方仓库](https://github.com/lucide-icons/lucide)，完整许可见 [Lucide / Feather 许可](docs/licenses/lucide-react-1.17.0-LICENSE.txt)。上述许可与声明随公开站静态资源分发。

## ZCode 原生运行时

M16 采用同一 3.16.2 main 源码中的 `@zcode/core`、`contracts`、`dynamic-workflow`、`shared-types`、`shared`、`model-option-map` 与公开 `zcode-cua` 占位包，存于 `libs/platform/zcode/upstream`。保留原始源码、版权和 Apache-2.0 许可，省略测试及不参与运行的模块说明；原生 AgentRuntime、工具注册/执行、上下文和压缩机制直接调用上游实现。宿主适配在 `worker.mjs` 与平台 Go 包中：把模型及只读文档工具交回问答服务，移除产品无关的终端、桌面及账号接入，不修改上游源码。Copyright 2026 Z.AI Co., Ltd；适用许可仍见上述 ZCode 原许可，原始完整声明见 [运行时 NOTICE](docs/licenses/ZCode-runtime-NOTICE.txt)。

实际打包的运行依赖由 pnpm 锁定：diff 9.0.0（BSD-3-Clause）、ipaddr.js 1.9.1（MIT）、marked 16.4.2（MIT）、meriyah 7.4.0（ISC）、TypeScript 5.9.3（Apache-2.0）、unbash 4.0.1（ISC）、yaml 2.9.1（ISC）、zod-to-json-schema 3.25.2（ISC）、zod 3.25.76 与 4.6.5（MIT）。这些包通过 npm 工作区依赖打包，不复制修改源码。构建器使用 esbuild 0.25.12（MIT）。`pnpm build:agent` 按真实打包清单收集各包的完整 LICENSE、NOTICE 和 TypeScript 第三方声明，随 `agent-dist/licenses`、运行文件及镜像一起分发；不以此处的许可名称替代原文。

上游另包含两处派生源码：`core/src/tool/handlers/generated/bash-command-registry.ts` 来自 Fig autocomplete 2.692.3 的生成数据（原始仓库 MIT、npm 元数据 ISC，Copyright (c) 2021 Hercules Labs Inc. (Fig)），保留 [Fig 原始 MIT](docs/licenses/Fig-autocomplete-MIT.txt)；`shared/src/zcode-protocol-v4/wire-codec.ts` 源于 Visual Studio Code IPC/common 工具（MIT，Copyright (c) Microsoft Corporation），保留 [VS Code 原始 MIT](docs/licenses/VSCode-MIT.txt)。原许可文本取自 ZCode 对应源码快照的第三方声明，亦随原生服务分发。

## PageIndex 0.8.13

- 知识库服务内嵌 [PageIndex 0.8.13](https://pypi.org/project/pageindex/0.8.13/)（[源码](https://github.com/VectifyAI/PageIndex)）原版发行包：文档发布后把正文转成 Markdown，用其 `md_to_tree` 建章节树和章节摘要；摘要的模型请求经本机临时接口转给 Wiki 模型网关。未修改上游源码。Copyright (c) 2025 Vectify AI，MIT。见 [PageIndex 原始许可](docs/licenses/PageIndex-MIT.txt)。
- 问答服务的文章章节树移植了 [PageIndex 0.8.9 的 Markdown 章节建树函数](https://github.com/VectifyAI/PageIndex/blob/v0.8.9/pageindex/page_index_md.py)，以 Wiki 发布正文的字符偏移替代 Markdown 行号，供 Agent 逐层浏览并定位正文。
- PageIndex 的 Python 依赖（LiteLLM、OpenAI SDK、tiktoken、PyYAML 等）由 `libs/platform/pageindex/requirements.lock` 带哈希锁定，与 Hermes 共用下文的 CPython 运行时。发布文件在 `licenses/pageindex-*` 下保留各发行包附带的原版许可，可用 `nice-wiki --licenses` 查看。

## Node.js 24.22.3

单文件发布内嵌对应平台的 [Node.js 24.22.3 官方二进制](https://nodejs.org/dist/v24.22.3/)，用于运行 ZCode Worker。Copyright Node.js contributors，MIT。发行包中的 Node.js 许可及随附依赖的完整声明可通过 `nice-wiki --licenses` 读取。见 [Node.js 原始许可](https://github.com/nodejs/node/blob/v24.22.3/LICENSE)。

## Goldmark 1.8.7

本地化服务使用 [Goldmark 1.8.7](https://github.com/yuin/goldmark/tree/v1.8.7) 的 CommonMark 与 GFM 语法树校验译文，检查嵌套结构和固定内容。Copyright (c) 2019 Yusuke Inuzuka，MIT。见 [Goldmark 原始许可](docs/licenses/Goldmark-MIT.txt)。

## Hermes Agent 和 Python 运行时

- [Hermes Agent v2026.9.24](https://github.com/NousResearch/hermes-agent/releases/tag/v2026.9.24)，MIT，Copyright (c) 2025 Nous Research。单文件内置原生 Agent，Wiki 通过其 Python 接口注册站内维护工具。Python 依赖由上游锁文件确定，发布文件保留原版许可和发行包附带的许可。
- [CPython 3.12.16](https://www.python.org/downloads/release/python-31216/)，Python Software Foundation License，使用 [Astral Python Build Standalone 20261208](https://github.com/astral-sh/python-build-standalone/releases/tag/20261208) 的平台发行包。发布文件保留解释器和底层依赖的原版许可。

## 文档树拖放和远端备份

- [dnd-kit](https://github.com/clauderic/dnd-kit) 的 `@dnd-kit/core` 6.3.1 用于后台文档树的指针拖放、拖动预览和滚动。Copyright (c) 2021 Claudéric Demers，MIT，见 [dnd-kit MIT](docs/licenses/dnd-kit-MIT.txt)。
- [rclone](https://github.com/rclone/rclone) 作为部署时可选的独立传输程序。用 `copyto` 和 crypt 将归档保存到 S3 或 WebDAV。许可 MIT，Copyright (c) 2012 Nick Craig-Wood。Wiki 发布文件调用本机 rclone，安装和许可随 rclone 单独提供。

## 菜单与编辑交互参考

公开菜单按 [VitePress 导航](https://vitepress.dev/reference/default-theme-nav) 和 [Docusaurus 导航栏](https://docusaurus.io/docs/api/themes/configuration#navbar) 的思路组织文字、图标和链接。编辑器从 [ArcMD v0.8.4 的自动配对代码](https://github.com/Ciao1019/ArcMD/blob/v0.8.4/internal/editor/autopair.go) 移植括号和引号配对逻辑到 ProseMirror，并参考 ArcMD 的高亮、表格着色、长代码折叠和图片放大交互。ArcMD Copyright (c) 2026 ArcMD contributors，使用 [MIT 许可](docs/licenses/ArcMD-MIT.txt)。

编辑器的更多格式、选区工具栏和右键菜单按 ArcMD v0.8.4 的 [tools.go](https://github.com/Ciao1019/ArcMD/blob/v0.8.4/internal/editor/tools.go)、[menus.go](https://github.com/Ciao1019/ArcMD/blob/v0.8.4/internal/editor/menus.go) 与 [contextmenu.go](https://github.com/Ciao1019/ArcMD/blob/v0.8.4/internal/editor/contextmenu.go) 移植交互。十二种手绘笔触及其配色取自该版 [annotate.go](https://github.com/Ciao1019/ArcMD/blob/v0.8.4/internal/editor/annotate.go) 和 [mdstyle.go](https://github.com/Ciao1019/ArcMD/blob/v0.8.4/internal/editor/mdstyle.go)，笔触路径源自 Opensource UI AnnotatedText，Copyright (c) 2026 Bidyut Kundu，见 [MIT 许可](docs/licenses/Opensource-UI-MIT.txt)。

## Flowise 访客限流配置

访客 Token 限流沿用 Flowise 3.1.4 的按网络统计窗口、开关和限流提示配置，接入 nice-wiki 的模型网关，用 Go 与 SQLite 计量模型 Token。来源为 [Flowise 限流设置](https://github.com/FlowiseAI/Flowise/blob/flowise%403.1.4/packages/ui/src/ui-component/extended/RateLimit.jsx) 和 [限流源码](https://github.com/FlowiseAI/Flowise/blob/flowise%403.1.4/packages/server/src/utils/rateLimit.ts)。Copyright (c) 2023-present FlowiseAI, Inc.，Apache-2.0，参见[上游许可](https://github.com/FlowiseAI/Flowise/blob/flowise%403.1.4/LICENSE.md)。

## Cherry Studio 模型配置流程

模型接入参考 Cherry Studio 社区版 v2.2.8 的供应方管理、模型同步、多密钥轮询和指定密钥连接测试流程。界面使用本站自建组件，使用本站模型网关保存配置和执行测试。上游以 AGPL-3.0 发布，资料见 [模型配置文档](https://cherryai.com/docs/en/pre-basic/settings/providers/) 和 [Cherry Studio v2.2.8](https://github.com/CherryHQ/cherry-studio/releases/tag/v2.2.8)。

## Model Context Protocol Go SDK

外部 AI 接入使用 [Model Context Protocol Go SDK v1.9.1](https://github.com/modelcontextprotocol/go-sdk/tree/v1.9.1)。上游许可文本涵盖 Apache-2.0 和许可转换期间保留的 MIT 贡献。Copyright (c) 2024–2025 Model Context Protocol a Series of LF Projects, LLC。许可随单文件发布包提供，见 [MCP Go SDK 许可](docs/licenses/MCP-Go-SDK.txt)。
