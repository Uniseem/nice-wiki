# 贡献指南

使用或安装遇到问题时，可以先查阅 [Wiki](https://fluent.anylocate.cc/) 和[故障排查指南](https://fluent.anylocate.cc/zh-Hans/operations/troubleshooting)。开发环境与模块职责见[开发文档](docs/README.md)。

## 提 Issue、认领、提交 PR

1. 在 [Issues](https://github.com/Uniseem/nice-wiki/issues) 搜索相关讨论，再提交 [问题报告或功能提案](https://github.com/Uniseem/nice-wiki/issues/new/choose)。问题报告请附版本、操作步骤、预期和实际结果。功能提案请写清使用场景和验收条件。涉及产品行为、数据格式或跨模块接口时，先在 Issue 确认范围。
2. 认领前查看 Issue 的负责人和关联 PR。在 Issue 留言「我来做」，简述打算改的范围，然后从自己的 Fork 创建分支，提交第一份改动并打开指向 `main` 的草稿 PR。正文填写 `Refs #123`，替换成实际 Issue 编号。维护者会在 Issue 确认认领。需要交还任务时，请在 Issue 留言并更新草稿 PR。
3. 完成验证后，将草稿转为待评审 PR。若本次改动完整解决 Issue，把 `Refs #123` 改为 `Closes #123`，合并后 GitHub 会自动关闭 Issue。分批实施时保留 `Refs`，等最后一个 PR 再关闭。评审期间若范围扩大，回 Issue 更新验收条件。

主题作者在自己的仓库维护并发布主题。主题收录按[独立市场仓库模板](theme-market/registry/README.md)的流程提交。

## 本地开发与验证

准备 Go、Python 3、Node.js 和 `package.json` 指定版本的 pnpm。首次构建需要下载依赖和内嵌运行时。

```sh
make single
./bin/nice-wiki --listen 127.0.0.1:8080 --data-dir ./nice-wiki-data
```

打开 `http://127.0.0.1:8080/admin` 初始化。已有站点时，另选回环端口和测试数据目录。分服务开发用 `python3 scripts/dev.py up`。模型流程优先用 `scripts/dev_fake_provider.py` 和 `scripts/dev_ai_setup.py` 联调。

| 改动 | 提交前的验证 |
| --- | --- |
| Go | `make build`。在受影响模块运行已有的 `go test ./...`，并从实际入口验证改动 |
| 前端 | `pnpm install --frozen-lockfile`、`pnpm typecheck`、`pnpm build`。界面使用 `libs/platform/web/ui/kit` 封装的 Fluent UI React v9 组件，检查明暗两套、常用窗口尺寸与相关状态 |
| HTTP、事件或公共合同 | 先改对应 `contracts/`，再运行 `make gen`、`make docs`、`make check`，一并提交生成结果 |
| 文档 | `make check` |
| 所有提交 | 暂存改动后运行 `make privacy` 和 `git diff --cached --check` |

## 代码与评审约定

- 界面、文档、注释和提交说明使用中文，标识符使用英文。一个 PR 对应一个可独立评审的改动。变更界面时附截图，说明验证过的操作。
- HTTP 以模块的 OpenAPI 为准。模块间通过版本化 API 和事件协作。公共机制在 `libs/platform`，授权在服务端校验。正文文件是权威数据，区块 ID 保持稳定，格式变更须处理已有数据的迁移。
- 生成目录由工具更新。Go、pnpm 依赖通过对应工具更新锁文件。引入第三方源码时核对许可和版本，在 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) 记录来源。
- 复现和截图使用测试数据，提交前清理密钥、凭据、访客信息和机器路径。GitHub 提交邮箱使用账号的代用邮箱。
- PR 写清改动和已运行的验证，有数据迁移、配置变化或发布行为变化时补操作说明。维护者根据 Issue 的验收条件、评审反馈和 CI 结果合并。版本标签和发布由维护者处理，见[发布流程](deploy/single-file.md)。
