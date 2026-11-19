# 前端界面

视觉基准是旧单机版 `v0.1.53` 和同分支最终归档提交 `435df484`。首页沿用空心欢迎字和双入口，问答沿用字母点阵和磨砂背景，文档沿用目录、正文与本页目录的阅读布局，管理后台沿用品牌侧栏与页头。

| 地址 | 用途 |
| --- | --- |
| `/` | 欢迎页，提供「拥抱未来」和「坚守传统」 |
| `/ask` | 只读 Agent 问答与所有者会话 |
| `/wiki`、`/wiki/:slug` | 已发布的 Wiki 首页与文档正文 |
| `/admin` | 唯一所有者登录、导入资料、指令维护与发布 |

旧的 `/?conversation=…` 会转到对应问答页。文档页只挂载阅读组件。正文、主题和站点首页由维护 Agent 通过版本发布更新。

问答从首页点下时启动点阵铺开，切入问答后同一画布继续绘制，磨砂层随页面进入。工具时间线展示实际检索、图谱与回读结果。访客通过同站浏览器凭据续读会话。

书页标志取自 `435df484:libs/platform/web/ui/mark.svg`，保存在 `src/app/icon.svg`。字母点阵渲染和 Worker 接入改编自同一提交的 `modules/public-site/web/src/field-core.ts` 和 `field.worker.ts`，保存在 `src/components/letter-field/`。随附[原项目许可证](licenses/legacy-frontend-AGPL-3.0.txt)。
