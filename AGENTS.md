# 助手约定

nice-wiki 是从零重建的微服务文档站。旧实现在 old 分支，只参考其产品设计和上下文/缓存思路，不复制旧代码。界面、文档、注释、提交说明用中文，标识符用英文。

2026-10-21 起流程以效率为先。本文件优先于 ADR、docs/plan.md 和模块文档里的流程性要求（编译方式、记录、授权门槛、并行分工）；ADR 和合同里的技术设计仍然有效。

## 工作方式

- 目标是让站点尽快真正跑起来，不是把记录写完整。
- 社区贡献按 [CONTRIBUTING.md](CONTRIBUTING.md) 提 Issue、用草稿 PR 认领和提交评审。
- 开工前只读 [STATUS.md](STATUS.md) 和要改模块的 README.md、contracts/；其余文档按需查，不要通读。
- 单会话、顺序推进，在 main 上小步提交。不开 worktree、不拆子代理、不建集成/CI 候选分支，除非用户要求。
- 技术细节按最简单可行的方案自己决定，不停下来等授权；只有产品取舍、范围增减、花钱或对外的操作才问用户。
- 不写过程记录：任何文档都不记 SHA、pipeline/job 号、补丁哈希、"证据"、交接流水。git log 就是历史。
- 做完一件事，只更新 STATUS.md 里"现在能用什么 / 下一步"，保持一页以内。

## 本地编译、调试与测试

- 优先在本机编译、检查、调试、测试和运行冒烟实例。需要其他平台或本机资源不足时，可用有权限的编译机；连接方式与工作区约定见机器管理仓库。
- `make build`：全部 Go 模块 build/vet/gofmt，约 30 秒。改了 Go 就跑。
- `make check`：合同结构、链接、隐私，约 2 秒。改了合同或文档就跑。
- 改 OpenAPI/合同后跑 `make gen`、`make docs`；生成目录不手改，go.sum 和 pnpm lock 只由 go/pnpm 命令生成。
- 冒烟使用独立的测试实例和端口，只监听 `127.0.0.1`，用 curl 或浏览器验证。模型联调可接 OpenRouter 的免费模型（`:free`），只给问答档位，后台任务用假供应方。用完删掉实例里的密钥数据。
- 日常开发以本地检查为主，Gitea Actions 提供补充检查。正式发版按本文件的发版约定执行。

## 合同

- 每模块 contracts/openapi.json 是 HTTP 唯一来源；改接口先改 OpenAPI 再 `make gen`。服务间只走版本化 API/事件。
- implementation.json 只对约束级函数有约束力（HTTP 处理、事件处理、任务执行、启动入口）：照签名和行为实现。
- 参考级函数（内部辅助）可以随意增删、改名、拆分，不用登记，也不用回写合同。
- 合同与能跑通的实现冲突时，改合同中被调用方真正依赖的部分，然后继续；不要为了让合同完整而写代码。

## 架构底线

- 服务之间不导入对方内部代码，不共享可写目录或业务表。
- 事件经 jobs 中转（outbox → jobs → inbox）。服务身份、outbox/inbox、任务循环、模型调用这类公共机制只在 libs/platform 实现，不在各域复制。
- 每个服务在服务端校验服务身份和用户权限；隐藏菜单不能代替授权。
- 块 ID 稳定唯一，复制时生成新 ID；格式变化升 schemaVersion 并写迁移。
- 草稿保存不调模型；只有发布和用户批准的操作才触发付费任务，付费结果按哈希复用。
- 正文文件是权威数据。
- 配置、账号、密钥不进 git；日志不记录密码、模型密钥、提问正文、原始访客 IP。

## 实现尺度

- 边界只校验一次（生成的服务端校验 + libs/platform 入口），内部函数信任输入。
- 不写不可能发生的分支，也不写"以防万一"的重试、降级、兜底。
- 先打通主链路，恢复、封口、快照、屏障这类横切机制放在后面。服务能启动优先：未完成的接口返回 DEPENDENCY_UNAVAILABLE，不要因此让整个 BuildApplication 失败。
- 默认不新增测试文件、fixture、mock；需要时先问用户。已有测试可以运行。
- 真实模型调用、真实付费接口、部署到服务器，都需要用户当次同意。

## 界面

- 后台和公开站的界面一律用 Fluent 2 React v9 原生组件，封装在 `libs/platform/web/ui/kit`；不手写仿 Fluent 的控件，也不引入其他组件库。颜色只取 `palette.css` / 主题包变量，明暗两套都要看。
- 组件自带的文字走 `kit/strings.ts` 注入的翻译；后台新增或修改的中文文案要在对应 `web/i18n.json` 补齐 14 种语言（`make check` 会查）。

## Git、隐私和外部代码

- 只在用户要求时推送，不强推。推送时双推：`git push origin HEAD && git push gitea HEAD`。
- 保持用户的 Git 身份（GitHub 代用邮箱），不改 git 配置。AI 合著者如实署名：GPT-6 用 noreply@openai.com，Claude 用 noreply@anthropic.com，GLM 用 noreply@z.ai。
- 提交前跑 `make privacy`。禁止出现真实邮箱、姓名、地址、电话、本机用户路径、真实 IP、密钥和访客数据；示例只用保留域名和文档地址。
- 私有机器的连接信息只在 machine-management 仓库，不复制进本仓库。
- 借用外部代码先核许可，标注出处、版本和版权，并登记 THIRD_PARTY_NOTICES.md。GPL 项目只参考不复制，唯一例外是 Docmost 社区版编辑器扩展（AGPL-3.0）。

## Uniseem 发版约定

- **macOS** 在维护者自己的 Mac 上本地构建、打包，按需在本机签名和公证。macOS 发版全程不走 CI/CD。
- **其他平台** 由[自建 Gitea 项目](https://gitea.anylocate.cc/anylocate/nice-wiki) 的 Gitea Actions 构建并打包。发版前核对流水线和标签触发条件，避免旧工作流重复构建。
- **GitHub Releases** 只分发成品。从 Gitea 下载对应版本的发布产物，连同本地生成的 macOS 包，核对提交、版本和架构后原样上传。不要在 GitHub Actions 上重新构建或重新打包。
