# M15 data-protection

在全域维护安全点创建一致备份、校验并恢复统一代次；把各域已有历史投影成 data git 版本镜像并管理远程同步。

- [需求与边界](docs/requirements.md)
- [架构与依赖](docs/architecture.md)
- [存储与迁移](docs/data.md)
- [私有分片加密格式](docs/crypto-format.md)
- [HTTP/SSE协议](docs/api.md)
- [流程和状态机](docs/workflows.md)
- [未来文件目录](docs/files.md)
- [函数输入输出与行为](docs/functions.md)
- [运维及恢复](docs/operations.md)
- [未来行为验收](docs/acceptance.md)

- [types](contracts/types.json)
- [implementation](contracts/implementation.json)
- [openapi](contracts/openapi.json)
- [events](contracts/events.json)

文件与函数清单及数量见 [docs/files.md](docs/files.md)（由合同生成）。启动入口、装配、HTTP 生命周期和部署配置已经按登记路径创建；其余业务文件仍未实现。共用规则见 [根文档标准](../../docs/documentation-standard.md)、[一致性](../../docs/consistency.md)。

## 进度与新会话交接

进度见根 [STATUS.md](../../STATUS.md)；有规格不代表已有实现，以代码为准。

### 远端归档与单文件恢复

安装 [rclone](https://rclone.org/)，用它创建 S3 或 WebDAV 存储，再创建指向该存储的 [crypt 加密远端](https://rclone.org/crypt/)。以运行 Wiki 的账号保存 rclone 配置。在启动 Wiki 时设置 `RCLONE_CONFIG` 为私有配置文件路径，设置 `NW_BACKUP_RCLONE_REMOTE=wiki-crypt:wiki` 为远端和目录。手动和每日备份完成后，rclone 以归档编号为文件名传输。备份列表显示远端同步结果。部署者管理 rclone 凭据和加密口令。

从远端恢复时先用 rclone 取回归档，再解包到一个新目录。没有包含密钥的归档需要原站点的密钥目录。

```sh
rclone lsf wiki-crypt:wiki
rclone copyto wiki-crypt:wiki/BACKUP_ID.tar.gz ./backup.tar.gz
./nice-wiki --restore-archive ./backup.tar.gz --data-dir ./restored-wiki --restore-secrets-dir ./original-wiki/secrets
./nice-wiki --listen 127.0.0.1:8080 --data-dir ./restored-wiki
```
