# nice-wiki

nice-wiki 是可自托管的单站文档系统，支持多语言发布、主题、带引用的 AI 问答和外部 MCP。一个可执行文件包含后台、公开站和 AI 运行时。选定平台下载后，在浏览器打开 `/admin` 初始化。 [下载发布版](https://github.com/Uniseem/nice-wiki/releases/latest) · [安装与升级](deploy/single-file.md) · [Docker 部署](deploy/docker.md)

## 用 Docker Compose 启动

在空目录中下载编排文件并启动。只需 Docker 和 Compose 2.17 以上版本。

```sh
curl -fLO https://github.com/Uniseem/nice-wiki/releases/download/v2.0.0/compose.yaml
docker compose up -d --build --wait
```

打开 [后台](http://127.0.0.1:8080/admin) 初始化。默认卷 `nice-wiki-data` 保存正文、数据库和密钥。可用域名或 IP 访问同一端口，反向代理可使用 HTTP 或 HTTPS，不需要登记域名或特定转发头。

## 从源码启动

需要 Go 1.26+、Python 3、Node.js 20+ 和 pnpm 9（装好 Node.js 后运行 `corepack enable`）。Python 只跑构建脚本，Node.js 只用于构建前端，都不进发布文件。AI 问答在 Linux 上依赖内核的 Landlock（5.13 起），把问答进程限制为只读文档目录。

```sh
make single
./bin/nice-wiki --listen 127.0.0.1:8080 --data-dir ./nice-wiki-data
```

在 `http://127.0.0.1:8080/admin` 注册第一位管理员。当前功能和可用配置见 [STATUS.md](STATUS.md)。

当前源码默认使用便捷模式，部署者忘记超级管理员密码时，可通过 [Compose 的 .env](deploy/docker.md#超级管理员密码恢复) 或[一次性文件](deploy/single-file.md#忘记超级管理员密码)重置。需要防止仅凭数据库写权限替换超管密码时，可在部署时选择 `NW_ADMIN_MODE=strict`。严格模式会关闭两种恢复方式，启用前请妥善保存密码并备份整个数据目录。v2.0.0 只支持一次性文件。

## 参与开发

先开 Issue 说明需求或问题，再以草稿 PR 认领。 [贡献指南](CONTRIBUTING.md) · [开发文档](docs/README.md) · [模块合同](contracts/README.md)

想制作站点主题可从[主题规范](docs/theme-standard.md)和[示例主题](theme-market/example/README.md)开始。项目遵循 [AGPL-3.0](LICENSE)，内嵌组件见 [第三方许可](THIRD_PARTY_NOTICES.md)。
