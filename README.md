# Fluent Wiki

[官网](https://fluentwiki.anylocate.cc/) · [Wiki](https://fluent.anylocate.cc/) · [快速上手](https://fluent.anylocate.cc/zh-Hans/quick-start) · [下载最新版](https://github.com/Uniseem/nice-wiki/releases/latest) · [反馈问题](https://github.com/Uniseem/nice-wiki/issues/new/choose)

Fluent Wiki 是一款采用 Fluent 2 设计的自托管多语言 Wiki 系统。团队可以用一种语言编写产品手册，发布时自动翻译更新过的段落。读者可以搜索全文，也可以向 AI 提问，点击回答中的引用回到原文。

[![Fluent Wiki 阅读页，左侧是文档树，中间是安装手册，右侧是本页目录](https://fluentwiki.anylocate.cc/media/screens/zh-Hans/article.jpg)](https://fluent.anylocate.cc/zh-Hans/overview)

## 用 Docker Compose 启动

准备好 Docker 和 Compose 2.17 或更新版本。在空目录中运行以下命令，下载最新版编排文件并启动站点。

```sh
curl -fsSL https://github.com/Uniseem/nice-wiki/releases/latest/download/compose.yaml -o compose.yaml &&
docker compose up -d --build --wait
```

打开[本机后台](http://127.0.0.1:8080/admin)，注册第一位管理员，设置站点名称和写作语言，再[发布第一篇文档](https://fluent.anylocate.cc/zh-Hans/quick-start)。请在对外开放站点前完成初始化。

默认数据卷 `nice-wiki-data` 保存正文、数据库和密钥。升级前请[停机备份整个数据卷](deploy/docker.md#数据升级与排查)。在源码仓库根目录执行同一条 Compose 启动命令会构建当前源码。

也可以选择 [Linux 或 macOS 单文件版](deploy/single-file.md)、[Docker 单容器](deploy/docker.md#docker-命令行)或[离线镜像](https://fluent.anylocate.cc/zh-Hans/deployment/offline)。将站点部署到服务器时，参阅[反向代理与 HTTPS](https://fluent.anylocate.cc/zh-Hans/deployment/proxy)。

## 使用手册

| 任务 | 从这里开始 |
| --- | --- |
| 编写与发布 | [导入 Markdown、插入图片、恢复历史版本](https://fluent.anylocate.cc/zh-Hans/features/editor) |
| 管理多语言 | [添加语言、配置自动翻译和术语表](https://fluent.anylocate.cc/zh-Hans/features/localization) |
| 阅读与搜索 | [浏览文档树、定位章节、搜索全文](https://fluentwiki.anylocate.cc/zh-Hans/read/) |
| 开启 AI 问答 | [接入模型](https://fluent.anylocate.cc/zh-Hans/ai-qa/models) · [检查回答和引用](https://fluent.anylocate.cc/zh-Hans/ai-qa) |
| 连接外部工具 | [创建 MCP 令牌并设置权限范围](https://fluent.anylocate.cc/zh-Hans/ai-qa/mcp) |
| 维护站点 | [备份与恢复](https://fluent.anylocate.cc/zh-Hans/operations/backup) · [升级与回退](https://fluent.anylocate.cc/zh-Hans/operations/upgrade) · [排查问题](https://fluent.anylocate.cc/zh-Hans/operations/troubleshooting) |

不接入模型也能编辑、发布和阅读文档。自动翻译和 AI 问答需要配置模型，调用可能产生费用。Linux 上的 AI 问答还需要内核启用 Landlock。

## 从源码启动

需要 Go 1.26 或更新版本、Python 3、Node.js 20 或更新版本和 pnpm 9。可以运行 `corepack enable` 启用仓库指定的 pnpm 版本。

```sh
make single
./bin/nice-wiki --listen 127.0.0.1:8080 --data-dir ./nice-wiki-data
```

生成的 `nice-wiki` 可执行文件包含后台和公开站，运行时无需 Node.js 或 Python。启动后访问 [后台](http://127.0.0.1:8080/admin)。仓库、可执行文件和容器镜像沿用 `nice-wiki` 名称。

忘记超级管理员密码时，请按部署方式查看 [Docker 恢复步骤](deploy/docker.md#超级管理员密码恢复)或[单文件恢复步骤](deploy/single-file.md#忘记超级管理员密码)。启用严格模式前请阅读[恢复模式说明](deploy/single-file.md#选择超级管理员恢复模式)。

## 参与开发

请先[搜索现有 Issue](https://github.com/Uniseem/nice-wiki/issues)，再按[贡献指南](CONTRIBUTING.md)提交问题或用草稿 PR 认领任务。

- [当前进度](STATUS.md) · [开发文档](docs/README.md) · [模块合同](contracts/README.md)
- [主题规范](docs/theme-standard.md) · [示例主题](theme-market/example/README.md)

项目采用 [AGPL-3.0](LICENSE)，内嵌组件见[第三方许可](THIRD_PARTY_NOTICES.md)。
