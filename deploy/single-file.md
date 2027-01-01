# 单文件部署与发布

[Linux 安装](https://fluent.anylocate.cc/zh-Hans/deployment/linux) · [macOS 安装](https://fluent.anylocate.cc/zh-Hans/deployment/macos) · [长期运行与维护](https://fluent.anylocate.cc/zh-Hans/deployment/production-ops)

## 安装

从 [GitHub Releases](https://github.com/Uniseem/nice-wiki/releases/latest) 下载匹配系统和架构的 `nice-wiki-<版本>-<系统>-<架构>` 及 `SHA256SUMS`。发布目标为 Linux x86-64（`linux-amd64`）、Linux ARM64（`linux-arm64`）、Apple 芯片 Mac（`darwin-arm64`）和 Intel Mac（`darwin-amd64`）。也可以使用 [Docker 和 Docker Compose](docker.md)。AI 问答需要内核开启 Landlock（5.13 起，Debian 12+、Ubuntu 22.04+ 默认开启），问答进程靠它限制为只读文档目录，内核不支持时问答会失败，其余功能不受影响。

以 Linux amd64 为例，先核对摘要，再启动。将示例版本号换成实际下载的版本。

```sh
artifact=nice-wiki-v2.0.1-linux-amd64
grep "  ${artifact}$" SHA256SUMS | sha256sum -c -
chmod +x "./$artifact"
"./$artifact" --listen 127.0.0.1:8080 --data-dir ./nice-wiki-data
```

macOS 将 `sha256sum -c -` 换成 `shasum -a 256 -c -`。打开 `http://127.0.0.1:8080/admin`，注册管理员后按向导初始化。同一端口支持多个域名或 IP，HTTP 和代理终止的 HTTPS 都可以，不要求保留 Host 或指定转发头。参数说明见 `--help`，运行时许可见 `--licenses`。

## 放到服务器上

以 Linux、systemd 和 Caddy 为例，把 `wiki.example.com` 换成自己的域名。nice-wiki 只监听本机，HTTPS 交给 Caddy。

1. 建专用用户，把可执行文件放到 `/opt/nice-wiki/nice-wiki`：`useradd --system --home /var/lib/nice-wiki nice-wiki`。
2. 写 `/etc/systemd/system/nice-wiki.service`，`StateDirectory` 会建好归该用户所有的 `/var/lib/nice-wiki`：

   ```ini
   [Unit]
   Description=nice-wiki
   After=network-online.target
   Wants=network-online.target

   [Service]
   User=nice-wiki
   StateDirectory=nice-wiki
   ExecStart=/opt/nice-wiki/nice-wiki --listen 127.0.0.1:8080 --data-dir /var/lib/nice-wiki --public-url https://wiki.example.com --trusted-proxy-cidr 127.0.0.1/32
   Restart=on-failure

   [Install]
   WantedBy=multi-user.target
   ```

   `--trusted-proxy-cidr` 让 nice-wiki 采用 Caddy 转发的访客地址。不填时所有访客都算成代理所在的本机地址，提问限流会互相牵连。
3. Caddyfile 只需一段，证书由 Caddy 自动申请：

   ```text
   wiki.example.com {
   	reverse_proxy 127.0.0.1:8080
   }
   ```

4. `systemctl daemon-reload && systemctl enable --now nice-wiki`，再打开 `https://wiki.example.com/admin` 初始化。第一位注册的人就是超级管理员，对外开放后请马上完成这一步。`journalctl -u nice-wiki` 查看启动输出。

`--public-url` 可选，只用来设置新站的公开链接。已有站点要更换站点地图和分享卡片的地址，直接在后台“站点设置”修改即可。这个地址不限制访问。代理到 HTTPS 时浏览器登录会话使用 Secure Cookie。

## 备份与恢复

数据目录里是数据库、正文文件和密钥，备份就是复制整个目录。停机复制最稳妥：

```sh
systemctl stop nice-wiki
tar czf nice-wiki-data-$(date +%F).tar.gz -C /var/lib nice-wiki
systemctl start nice-wiki
```

恢复时停机，把备份解压回原路径并保持属主，再启动。备份里含密钥，按密钥的级别保管。

## 选择超级管理员恢复模式

v2.0.0 和 v2.0.1 支持下文的一次性文件。模式开关和环境变量需要包含此功能的程序。使用当前源码时先运行 `make single`，在 `./bin/nice-wiki --help` 中确认有 `-admin-mode`。容器用户参阅 [Docker 部署](docker.md#超级管理员密码恢复)。

- **便捷模式**为默认选项，无需配置。也可显式指定 `--admin-mode standard`。忘记密码时可用一次性文件或部署环境变量恢复。
- **严格模式**可在启动命令中加 `--admin-mode strict`，或向运行进程传入 `NW_ADMIN_MODE=strict`。使用上面的 systemd 服务时，在 `[Service]` 下加入 `Environment=NW_ADMIN_MODE=strict`，执行 `sudo systemctl daemon-reload && sudo systemctl restart nice-wiki`。

启用严格模式前，先确认现有账号和数据库可信，保存好密码，停机备份整个数据目录。新站首次注册后也要备份。身份服务会在 `data/identity/control/` 下保存 `strict-admin.lock` 和 `strict-admin.json`。仅替换数据库里的超管凭据会使校验失败。登录、会话刷新和授权都会校验，启动时若记录缺失或不匹配，服务会拒绝启动。恢复时必须使用同一份完整备份。

严格模式禁用两种部署重置方式。移除启动选项会保持严格模式，显式切回 `standard` 会拒绝启动。正常改密仍需原密码。两种模式的数据库都只保存 Argon2id 密码哈希。若没有原密码，也没有知道密码时的备份，严格模式无法提供密码找回。请限制主机、程序和控制目录的写权限，严格模式无法抵御这些权限被接管。

## 忘记超级管理员密码

以下操作适用于便捷模式、v2.0.0 或 v2.0.1。子账号请联系超级管理员在后台重置。恢复超管密码会注销该账号的全部会话，并使原 MCP 令牌失效。

服务运行时，在 Bash 中执行以下命令。示例沿用上面的服务用户和目录。输入全新的 8 到 256 位临时密码，屏幕不回显。文件权限为 `0600`，已有文件不会被覆盖。

```bash
sudo -v && read -r -s -p '临时密码 ' pw && printf '\n' &&
  printf '%s' "$pw" | sudo -u nice-wiki sh -ec '
    cd /var/lib/nice-wiki/data/identity/control
    umask 077
    set -C
    cat > reset-superadmin.txt
  '
unset pw
```

直接运行单文件时，以启动程序的账号写入 `--data-dir` 下的 `data/identity/control/reset-superadmin.txt`。通常 5 秒内程序会删除文件。用原账号和临时密码登录 `/admin`，按提示改密，再用新密码验证登录。若文件一直保留，检查运行模式、目录、文件属主、权限和密码长度，勿清空身份库。

也可在当前源码版启动前将 `NW_ADMIN_RESET_PASSWORD` 设为新生成的临时密码。程序不会自动读取旁边的 `.env`。使用 systemd 时可用 `EnvironmentFile=` 指向仅管理员能读取的文件，更新服务配置后重载并重启。站点须已注册，不能同时使用一次性文件。改密后立即移除该变量并再次重启，避免临时密码留在部署环境里。重复部署同一值不会再次重置。

## 升级

先按上一节备份数据目录，停机后替换可执行文件，沿用原来的 `--data-dir` 和启动参数。启动后检查健康端点 `/readyz`、后台和已发布文档。

新版容器的 `/data` 对应完整的 `--data-dir`，切换前请先停机备份并核对目录权限。历史分服务 Docker 包、多人版与当前单文件版采用各自的部署和数据目录。跨形态迁移先用独立目录验证导入、身份和内容，再切换流量。分服务部署入口见 [部署编排](README.md)。

## 维护者发版

1. 从 `main` 的待发布提交本地运行 `make build`、`make check` 和 `pnpm typecheck`。用独立测试目录启动，检查初始化、文档和本次变化的功能。
2. 在已检查的提交上创建带中文说明的附注标签，同步主分支及标签。用本机的 Apple 芯片 Mac 构建 `nice-wiki-<版本>-darwin-arm64`，检查启动和升级，创建同名 GitHub 发布草稿并上传该文件。
3. 手动运行 GitHub Actions 的“发版”工作流，填写标签及本机 Mac 文件的 SHA-256。工作流核对草稿中的文件，构建 Intel Mac、Linux amd64 和 arm64 的可执行文件、离线镜像和 Compose 编排，推送 GHCR 双架构镜像，发布草稿并更新 `latest`。
4. 确认发布版显示预期标签和附件。旧版本继续用各自发布页的文档升级。
