# Docker 与 Docker Compose

[Compose 图文教程](https://fluent.anylocate.cc/zh-Hans/deployment/docker-compose) · [单容器教程](https://fluent.anylocate.cc/zh-Hans/deployment/docker) · [离线部署](https://fluent.anylocate.cc/zh-Hans/deployment/offline)

一个 Linux 容器包含后台、公开站和全部业务模块，支持 x86-64 和 ARM64。准备好 Docker 后，任选一种方式启动。第一次打开 [后台](http://127.0.0.1:8080/admin) 注册管理员并初始化。请在向其他人开放端口之前完成注册。

## Docker Compose

在一个空目录下载编排文件。使用 Docker Compose 2.17 或更新版本。下面的命令会下载对应架构的发布文件，核对 SHA-256，再构建镜像。

```sh
curl -fLO https://github.com/Uniseem/nice-wiki/releases/download/v2.0.2/compose.yaml
docker compose up -d --build --wait
docker compose ps
```

在源码仓库根目录执行同一条启动命令会编译当前源码。使用发布页的 `nice-wiki-v2.0.2-docker.tar.gz` 时，解压后在包含 `compose.yaml` 的目录执行即可。已拉取或导入镜像时，用 `docker compose up -d --no-build --pull never --wait`。

## Docker 命令行

以 v2.0.2 为例，下载 [Docker 安装包](https://github.com/Uniseem/nice-wiki/releases/download/v2.0.2/nice-wiki-v2.0.2-docker.tar.gz)，在空目录中执行以下命令。

```sh
tar -xzf nice-wiki-v2.0.2-docker.tar.gz
docker build -t ghcr.io/uniseem/nice-wiki:v2.0.2 .
docker run -d --name nice-wiki --restart unless-stopped \
  -p 127.0.0.1:8080:8080 -v nice-wiki-data:/data \
  ghcr.io/uniseem/nice-wiki:v2.0.2
```

也可以从 [v2.0.2 发布页](https://github.com/Uniseem/nice-wiki/releases/tag/v2.0.2) 下载对应架构的离线镜像及 `SHA256SUMS`，校验并导入后执行上面的 `docker run`。命令中的 `ghcr.io/uniseem/nice-wiki:v2.0.2` 是本地镜像标签。

```sh
# ARM64 将 amd64 换成 arm64
image=nice-wiki-v2.0.2-linux-amd64.docker.tar.gz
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

## 超级管理员密码恢复

**先确认版本。** v2.0.0 和 v2.0.1 的程序和编排只支持下面的一次性文件。从 v2.0.2 起，使用两种模式需要同时更新程序和编排。用当前源码时，在仓库根目录执行 `docker compose up -d --build --wait`。已有站点先按下文停机备份，沿用原数据卷，确认 `compose.yaml` 向容器传递了 `NW_ADMIN_MODE` 和 `NW_ADMIN_RESET_PASSWORD`。运行以下命令应看到 `-admin-mode string`。

```sh
docker compose exec -T nice-wiki nice-wiki --help 2>&1 | grep -F -- '-admin-mode'
```

| 部署选择 | 忘记密码时 | 适用场景 |
| --- | --- | --- |
| 便捷模式 `standard`（默认） | 部署者通过一次性文件或环境变量设置临时密码 | 由可信的人管理主机和容器，需要随时恢复登录 |
| 严格模式 `strict` | 禁用上述两种方式，改密需要原密码 | 需要阻止只有数据库写权限的工具替换超管密码，可自行保管密码和完整备份 |

两种模式都用 Argon2id 保存密码哈希，数据库不能提供原密码。普通子账号忘记密码，请联系超级管理员在后台重置。

### 用 .env 重置已有站点的密码

1. 在 `compose.yaml` 所在目录执行 `touch .env && chmod 600 .env`。用编辑器保留原来的卷名、端口及其他配置，新增一行 `NW_ADMIN_RESET_PASSWORD=`，在等号后填写密码管理器生成的全新临时密码。建议用至少 20 位随机字母和数字，允许 8 到 256 个字符且不能换行。不要同时放置重置文件。首次建站仍需先在 `/admin` 注册。
2. 执行下方命令重建容器，等待服务就绪。仅执行 `docker compose restart` 不会加载新的环境变量。重置会注销超管的全部会话，并使该账号原有的 MCP 令牌失效。
3. 几秒后用原账号和临时密码登录 `/admin`，按提示换成新的长期密码。删除 `.env` 中的 `NW_ADMIN_RESET_PASSWORD` 整行，再执行一遍下方命令。用长期密码重新登录，按需重新签发 MCP 令牌。

```sh
docker compose up -d --no-build --pull never --force-recreate --wait
```

同一个值重复部署只生效一次。再次忘记密码时请生成新值。Docker 管理员可以查看容器环境，保留临时值期间不要分享 `.env`、完整的 Compose 配置输出或容器检查结果。不要将这些文件交给外部 AI 或提交到仓库。

单独使用 `docker run` 时，可在启动命令的镜像名之前加入 `--env-file /受保护目录/wiki.env`，文件内只放需要传入的变量。先停止并移除旧容器，重建时挂载原数据卷。改密后去掉该变量并再次重建。使用当前源码构建镜像时，先在仓库根目录执行 `docker build -t nice-wiki:dev .`，启动命令中的镜像名相应改为 `nice-wiki:dev`。

### 用一次性文件重置，无需重建容器

在站点运行时用 Bash 执行以下命令。容器内的服务用户会建立权限为 `0600` 的文件。输入新的临时密码时屏幕不回显。若文件已存在，请先查清上次重置为何未完成。

```bash
read -r -s -p '临时密码 ' pw && printf '\n' &&
  printf '%s' "$pw" | docker compose exec -T nice-wiki sh -ec '
    cd /data/data/identity/control
    umask 077
    set -C
    cat > reset-superadmin.txt
  '
unset pw
```

单独用 Docker 时，把 `docker compose exec -T nice-wiki` 换成 `docker exec -i nice-wiki`。约 5 秒后检查文件是否消失，随后用临时密码登录并更换密码。若文件仍在，核对模式、容器、路径、文件权限和密码长度。严格模式不读取或删除该文件，误放时请自行移除。

### 启用严格模式

新站在首次启动前，在编排旁的 `.env` 写入 `NW_ADMIN_MODE=strict`。已有站点先确认能正常登录、当前数据库可信，停机备份整个卷，移除所有临时重置配置，再设置该变量并重建容器。首次启用以当前超管凭据为准。可以用以下命令检查锁定标志和校验记录是否存在。

```sh
docker compose exec -T nice-wiki sh -ec '
  cd /data/data/identity/control
  test -f strict-admin.lock && test -s strict-admin.json && echo 已启用严格模式
'
```

严格模式随原卷保留。删除模式变量仍保持严格模式，显式设置 `standard` 或传入临时密码会拒绝启动。校验记录缺失或与数据库不匹配时，停机恢复同一时间点的完整备份。只恢复数据库可能导致无法登录。备份只能恢复当时的密码状态，无法取回忘记的密码。

严格模式只保护超管凭据。能替换程序、控制宿主机或改写整个数据卷的人仍能改变站点行为。请限制 Docker 管理权限，单独保管备份，不要把数据卷或部署配置开放给外部工具。

## 数据、升级与排查

- 数据库、正文和密钥都在 `/data`，默认卷名为 `nice-wiki-data`。两种方式可共用这个卷，切换前先停止旧容器。第二个站点要指定另一个 `NW_VOLUME` 及宿主机端口，使用不同的 Compose 项目名。挂载已有单文件数据目录时，容器用户 `10001:10001` 要有读写权限。历史分服务版的卷不能直接混用。
- 升级前停机备份整个卷。用目标版本的 `compose.yaml` 替换旧编排，保留原来的 `.env` 并检查其中的 `NW_VERSION`，在发布版编排目录执行 `docker compose up -d --build --wait`。用 Docker 命令行时，先 `docker stop -t 45 nice-wiki`、`docker rm nice-wiki`，再用新镜像挂载原卷。不要执行 `docker compose down -v`，它会删除站点卷。
- 备份示例在下方。归档含密钥，请妥善保管。回退版本时同时恢复对应备份，解压到空卷并保留文件属主。

```sh
docker compose stop
docker run --rm -v nice-wiki-data:/data:ro alpine:3.23 tar -C /data -czf - . > nice-wiki-data.tar.gz
docker compose start
```

访问 `/readyz` 检查就绪状态，`docker compose logs --tail=100` 查看日志。AI 问答需要 Docker 所在的 Linux 内核开启 Landlock。无需特权容器或关闭默认安全配置。
