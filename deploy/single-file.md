# 单文件部署与发布

## 安装

从 [GitHub Releases](https://github.com/Uniseem/nice-wiki/releases/latest) 下载匹配系统和架构的 `nice-wiki-<版本>-<系统>-<架构>` 及 `SHA256SUMS`。发布目标为 Linux x86-64（`linux-amd64`）、Linux ARM64（`linux-arm64`）和 Apple 芯片 Mac（`darwin-arm64`）。Linux 运行时使用 glibc。Intel Mac 需等待 Hermes 锁定依赖提供兼容的运行时。

以 Linux amd64 为例，先核对摘要，再启动。将示例版本号换成实际下载的版本。

```sh
artifact=nice-wiki-v0.3.0-linux-amd64
grep "  ${artifact}$" SHA256SUMS | sha256sum -c -
chmod +x "./$artifact"
"./$artifact" --listen 127.0.0.1:8080 --data-dir ./nice-wiki-data
```

macOS 将 `sha256sum -c -` 换成 `shasum -a 256 -c -`。打开 `http://127.0.0.1:8080/admin`，注册管理员后按向导初始化。反向代理到公网时，用 `--public-url https://wiki.example.com` 填访客访问的地址。参数说明见 `--help`，运行时许可见 `--licenses`。

## 升级

已有单文件实例可先在后台创建备份，停机后替换可执行文件，沿用原来的 `--data-dir` 和启动参数。启动后检查健康端点 `/readyz`、后台和已发布文档。

旧 Docker 包、多人版与当前单文件版采用各自的部署和数据目录。跨形态迁移先用独立目录验证导入、身份和内容，再切换流量。分服务部署入口见 [部署编排](README.md)。

## 维护者发版

1. 从 `main` 的待发布提交本地运行 `make build`、`make check` 和 `pnpm typecheck`。用独立测试目录启动，检查初始化、文档和本次变化的功能。
2. 确定新版本号，写中文发布说明和升级要点。为每个发布目标构建可执行文件。例如运行 `python3 scripts/build_single.py --goos linux --goarch amd64 --output dist/nice-wiki-v0.3.0-linux-amd64`。生成覆盖所有附件的 `SHA256SUMS`，校验文件，并保留受测构建用于上传。
3. 给同一提交创建附注标签，标签正文使用发布说明。同步 `main` 后推送标签。在 GitHub Releases 创建草稿并上传可执行文件与 `SHA256SUMS`，核对完整后发布。也可在 Actions 手动运行「发版」并填写已推送的标签，由工作流构建及发布。
4. 确认发布版显示预期标签和附件。旧版本继续用各自发布页的文档升级。
