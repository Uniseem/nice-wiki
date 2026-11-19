# nice-wiki

nice-wiki 是单用户知识站。所有者通过后台指令交给 Agent 维护 Wiki 的正文、首页、导航和主题。读者浏览已发布的站点版本，也可以通过 RAG 和 Agent 问答查看资料依据。

首页有两个入口。「拥抱未来」打开独立问答页，「坚守传统」打开文档目录与正文。访客能否使用各入口取决于独立的阅读与问答开关。界面沿用旧单机版的设计，参见 [界面来源](docs/frontend.md)。

在后台「文档语言」勾选要提供的译文语言。发布后 Agent 自动翻译，阅读页可按浏览器语言跳转，也可手动切换。任务状态与手动重试入口在同一区域。

应用使用 Next.js App Router、React 和 TypeScript。后端在同一个应用包内运行。检索和图谱使用 SQLite，复杂文档解析采用集成进仓库的 WeKnora Python 解析器。

## 仓库入口

| 文件 | 用途 |
| --- | --- |
| [STATUS.md](STATUS.md) | 当前已经能用的能力和最近一个交付目标 |
| [PLAN.md](PLAN.md) | 建设顺序与各阶段验收条件 |
| [架构设计](docs/architecture.md) | 模块、数据、执行流程与发布边界 |
| [WeKnora 复用清单](docs/weknora-reuse.md) | 固定的上游提交、源码文件及集成方式 |
| [AGENTS.md](AGENTS.md) | 开发约定、注释和测试要求 |
| [PUSH-LOG.md](PUSH-LOG.md) | 成功推送到远程的版本记录 |

当前开发状态见 [STATUS.md](STATUS.md)。

## 本机运行

使用 [固定的 Node 版本](.node-version)、pnpm 11 和 [固定的 Python 版本](.python-version)。当前本机可用的 Node、pnpm 和 uv 放在忽略的 `.local/bin`，也可以使用系统中相同版本的工具。

```sh
export PATH="$PWD/.local/bin:$PATH"
pnpm install --frozen-lockfile
uv venv
uv pip sync requirements.txt
pnpm doctor
pnpm dev
```

打开 `http://127.0.0.1:3000/admin`，首次设置后台密码。应用默认监听本机回环地址。配置 OpenRouter 时，将密钥单行写入忽略的 `openrouter-key.txt`，或者设置环境变量 `OPENROUTER_API_KEY`。其他设置见 [环境变量示例](.env.example)。

内置 PDF、Office、图片 OCR 和文档解析依赖由 Python 环境提供。旧版 Office 使用 `soffice`，增强 PDF 版面使用 Java，应用会优先从 `.local/bin` 查找这些程序。网页渲染需在本机安装 WebKit。

```sh
PLAYWRIGHT_BROWSERS_PATH="$PWD/.local/playwright" .venv/bin/python -m playwright install webkit
```

从网址导入时，应用限定为公开地址并检查跳转。系统 DNS 返回代理使用的合成地址时，应用用 Cloudflare 公共 DNS 解析真实目标后重新校验。设 `NICE_WIKI_DOH_ON_FAKE_IP=0` 可关闭这项回退。

生产构建和启动均在本机运行。

```sh
pnpm typecheck
pnpm build
pnpm start
```

## 验证与交付

使用隔离数据目录运行一条端到端测试。测试会对合成资料调用已配置的 OpenRouter 模型。需要两个终端。

```sh
NICE_WIKI_DATA_DIR="$(mktemp -d)" PORT=3123 NICE_WIKI_PUBLIC_READING=1 NICE_WIKI_PUBLIC_ASK=1 pnpm start
```

```sh
NICE_WIKI_SMOKE_PUBLIC_ASK=1 .venv/bin/python scripts/smoke.py
PYTHONPATH=vendor/weknora:vendor/weknora/test .venv/bin/python -m unittest \
  test_pdf_router.PDFRouterIntegrationTest.test_image_only_pdf_routes_to_scanned \
  test_excel_parser.ExcelSourceBlocksTest
```

`pnpm release` 将当前生产构建和锁定的依赖清单打包到 `dist/`。解包后按本机运行步骤准备依赖，再用 `pnpm start` 启动。

```sh
pnpm backup .data/backups/wiki-snapshot
NICE_WIKI_DATA_DIR=.data/restored pnpm restore .data/backups/wiki-snapshot
```

恢复使用一个新的数据目录。使用非默认数据目录时，备份与启动命令也指定相同的 `NICE_WIKI_DATA_DIR`。
