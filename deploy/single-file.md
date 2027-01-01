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

## 忘记超级管理员密码

服务运行时，以服务进程的用户把新密码写进数据目录下的 `data/identity/control/reset-superadmin.txt`，文件权限必须是 `0600`：

```sh
sudo -u nice-wiki sh -c "umask 077 && echo '新密码' > /var/lib/nice-wiki/data/identity/control/reset-superadmin.txt"
```

几秒后文件会被删除，就可以用新密码登录，登录后需要再改一次密码。

## 升级

先按上一节备份数据目录，停机后替换可执行文件，沿用原来的 `--data-dir` 和启动参数。启动后检查健康端点 `/readyz`、后台和已发布文档。

新版容器的 `/data` 对应完整的 `--data-dir`，切换前请先停机备份并核对目录权限。历史分服务 Docker 包、多人版与当前单文件版采用各自的部署和数据目录。跨形态迁移先用独立目录验证导入、身份和内容，再切换流量。分服务部署入口见 [部署编排](README.md)。

## 维护者发版

构建平台、发布流程和附件校验见[发版指南](../RELEASE-GITEA.md)。
