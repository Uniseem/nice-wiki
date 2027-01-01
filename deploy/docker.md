# Docker 与 Docker Compose

[Compose 图文教程](https://fluent.anylocate.cc/zh-Hans/deployment/docker-compose) · [单容器教程](https://fluent.anylocate.cc/zh-Hans/deployment/docker) · [离线部署](https://fluent.anylocate.cc/zh-Hans/deployment/offline)

一个 Linux 容器包含后台、公开站和全部业务模块，支持 x86-64 和 ARM64。准备好 Docker 后，任选一种方式启动。第一次打开 [后台](http://127.0.0.1:8080/admin) 注册管理员并初始化。请在向其他人开放端口之前完成注册。

## Docker Compose

在一个空目录下载编排文件。使用 Docker Compose 2.17 或更新版本。下面的命令会下载对应架构的发布文件，核对 SHA-256，再构建镜像。

```sh
curl -fLO https://github.com/Uniseem/nice-wiki/releases/download/v2.0.1/compose.yaml
docker compose up -d --build --wait
docker compose ps
```

在源码仓库根目录执行同一条启动命令会编译当前源码。使用发布页的 `nice-wiki-v2.0.1-docker.tar.gz` 时，解压后在包含 `compose.yaml` 的目录执行即可。已拉取或导入镜像时，用 `docker compose up -d --no-build --pull never --wait`。

## Docker 命令行

以 v2.0.1 为例，下载 [Docker 安装包](https://github.com/Uniseem/nice-wiki/releases/download/v2.0.1/nice-wiki-v2.0.1-docker.tar.gz)，在空目录中执行以下命令。

```sh
tar -xzf nice-wiki-v2.0.1-docker.tar.gz
docker build -t ghcr.io/uniseem/nice-wiki:v2.0.1 .
docker run -d --name nice-wiki --restart unless-stopped \
  -p 127.0.0.1:8080:8080 -v nice-wiki-data:/data \
  ghcr.io/uniseem/nice-wiki:v2.0.1
```

也可以先用 `docker pull ghcr.io/uniseem/nice-wiki:v2.0.1` 获取镜像，或下载匹配架构的离线镜像及 `SHA256SUMS`。导入后直接执行上面的 `docker run`。

```sh
# ARM64 将 amd64 换成 arm64
image=nice-wiki-v2.0.1-linux-amd64.docker.tar.gz
grep "  $image$" SHA256SUMS | sha256sum -c -
docker load -i "$image"
```

## 端口与反向代理

默认映射到宿主机的 `127.0.0.1:8080`。同机代理直接转发到 `http://127.0.0.1:8080`。使用 HTTP 或在代理上终止 HTTPS 均可，允许多个域名和 IP，代理可以改写 Host，无需设置转发头。代理应保留正常的登录 Cookie、业务请求头和 MCP 的 Authorization。关闭代理缓冲可以及时显示问答流。跨公网传输密码和令牌时请使用 HTTPS。

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_buffering off;
    proxy_read_timeout 300s;
}
```

代理和 Wiki 在同一个 Docker 网络时可直接访问 `http://nice-wiki:8080`。要让其他机器连接宿主机端口，可把以下内容写入编排文件旁的 `.env`，再执行 `docker compose up -d`。命令行方式相应改用 `-p 8090:8080`。

```dotenv
NW_BIND=0.0.0.0
NW_PORT=8090
```

`NW_PUBLIC_URL` 可选，仅为新站设置站点地图和分享链接的初始地址。已有站点在后台的站点设置中改。`TZ` 控制定时任务的时区，默认 `Asia/Shanghai`。如果需要按真实访客地址限流，给程序传入 `--trusted-proxy-cidr`，限定为直连代理的地址范围，并让代理覆盖 `X-Forwarded-For`。默认按直连地址计数。

## 数据、升级与排查

- 数据库、正文和密钥都在 `/data`，默认卷名为 `nice-wiki-data`。两种方式可共用这个卷，切换前先停止旧容器。第二个站点要指定另一个 `NW_VOLUME` 及宿主机端口，使用不同的 Compose 项目名。挂载已有单文件数据目录时，容器用户 `10001:10001` 要有读写权限。历史分服务版的卷不能直接混用。
- 升级前停机备份整个卷。将 `NW_VERSION` 设为目标版本，在发布版编排目录执行 `docker compose up -d --build --wait`。用 Docker 命令行时，先 `docker stop -t 45 nice-wiki`、`docker rm nice-wiki`，再用新镜像挂载原卷。不要执行 `docker compose down -v`，它会删除站点卷。
- 备份示例在下方。归档含密钥，请妥善保管。回退版本时同时恢复对应备份，解压到空卷并保留文件属主。

```sh
docker compose stop
docker run --rm -v nice-wiki-data:/data:ro alpine:3.23 tar -C /data -czf - . > nice-wiki-data.tar.gz
docker compose start
```

访问 `/readyz` 检查就绪状态，`docker compose logs --tail=100` 查看日志。AI 问答需要 Docker 所在的 Linux 内核开启 Landlock。无需特权容器或关闭默认安全配置。
