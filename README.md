# nice-wiki

nice-wiki 是单用户知识站。所有者通过后台指令交给 Agent 维护 Wiki 的正文、首页、导航和主题。读者浏览已发布的站点版本，也可以通过 RAG 和 Agent 问答查看资料依据。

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
