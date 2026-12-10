# 主系统（M01）

入口、后台外壳与模块装配；偏好由 identity 拥有，portal 无业务数据仓库。

## 设计索引

- [docs/requirements.md](docs/requirements.md)
- [docs/architecture.md](docs/architecture.md)
- [docs/data.md](docs/data.md)
- [docs/api.md](docs/api.md)
- [docs/workflows.md](docs/workflows.md)
- [docs/files.md](docs/files.md)
- [docs/functions.md](docs/functions.md)
- [docs/operations.md](docs/operations.md)
- [docs/acceptance.md](docs/acceptance.md)

## 机器契约

- [类型与 schema](contracts/types.json)
- [文件与函数实现合同](contracts/implementation.json)
- [OpenAPI 3.1](contracts/openapi.json)
- [事件合同](contracts/events.json)
- [模块工作规则](AGENTS.md)

文件与函数清单及数量见 [docs/files.md](docs/files.md)（由合同生成）。数量只反映登记覆盖，不能视为验收通过。

## 产品来源

- [全局功能保持矩阵](../../docs/product-preservation.md)
- [冻结产品基线](../../docs/product-baseline/README.md)
- [产品来源 admin.md](../../docs/product-baseline/design/admin.md)
- [产品来源 accounts.md](../../docs/product-baseline/design/accounts.md)
- [产品来源 security-ops.md](../../docs/product-baseline/design/security-ops.md)

确认的old功能/默认行为保持，新的服务私有存储/CAS/fencing只改变内部架构。D55优先于先前初始化AI条款。


## 进度与新会话交接

进度见根 [STATUS.md](../../STATUS.md)；有规格不代表已有实现，以代码为准。

## 外部 AI 接入

在后台 **MCP** 页面生成令牌并复制给客户端。服务器地址为站点地址加 `/mcp`，传输使用 Streamable HTTP，请求头为 `Authorization: Bearer <令牌>`。客户端通过 `tools/list` 读取当前权限可用的工具及参数，通过 `wiki://guide` 读取操作说明。后台可以随时撤销令牌。

只读范围可以浏览文档、草稿、发布历史、站点设置、语言和索引状态。读写范围增加文档编辑、移动、发布以及站点、语言和问答设置操作。Hermes 使用自己的维护工具，模型供应方密钥和 MCP 令牌由超管在后台管理。

### HTTPS 反向代理

Wiki 服务监听回环地址，`--public-url` 填客户端实际访问的 HTTPS 地址。反代整个站点时，MCP 地址就是公开站点地址加 `/mcp`。保留客户端的 `Host`、`Authorization` 和 MCP 协议头。

```sh
./nice-wiki --listen 127.0.0.1:8080 --public-url https://wiki.example.com --data-dir ./nice-wiki-data
```

在 Nginx 的 HTTPS 站点中，可以用以下配置转发 Wiki 和 MCP。若已有站点反代，将相关头部和超时配置合并即可。

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Host $http_host;
    proxy_set_header Authorization $http_authorization;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_buffering off;
    proxy_cache off;
    proxy_read_timeout 60s;
}
```

代理重写 `Host` 时，用 `--trusted-proxy-cidr 127.0.0.1/32`（同机代理示例）登记直连代理的网段，并让代理用公开域名和端口**覆盖** `X-Forwarded-Host`，同时转发 `X-Forwarded-For`。这个参数也启用访客限流的真实地址识别。分服务部署可使用入口的 `NW_TRUSTED_PROXY_CIDRS`。令牌在两种代理模式下都通过同一个 `Authorization` 头传递。

### 部署文件

部署管理员可以通过 `--mcp-deployment-manifest ./mcp-files.json` 为单文件实例指定一份文件清单，再签发「读写及部署文件」令牌。

```json
{
  "root": "./deployment",
  "files": ["compose.yaml", "Caddyfile"]
}
```

`root` 相对于清单所在目录，也可使用绝对路径，须与站点数据目录分离。逐个列入打算授权给客户端的现有文本文件。部署工具提供列表、读取和按 SHA-256 版本写入，写入使用原子替换。应用部署变更仍由部署环境负责。
