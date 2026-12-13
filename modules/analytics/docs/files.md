# analytics 未来文件目录

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改。仅登记未来实现位置，尚未创建这些源码；函数行为见 [functions.md](functions.md)。

文件 24 个：手写 11、UI 1、生成 4、配置 6、迁移 2。函数 41 个：约束 17，参考 24。入口、契约、配置和部署文件按清单建立；internal/ 与界面 src/ 下的拆分属于参考，实现时可调整并在交付时同步合同。

| 未来路径 | 类别 | 职责 | 函数 |
|---|---|---|---|
| `modules/analytics/internal/aggregation.go` | 手写 | analytics模块业务实现 | `analytics.AggregateDaily`、`analytics.AggregateHourly`、`analytics.BackgroundOperation`（参考）、`analytics.BucketLatency`（参考）、`analytics.SchedulePageAggregates`（参考） |
| `modules/analytics/internal/audit_store.go` | 手写 | analytics模块业务实现 | `analytics.AppendAudit`、`analytics.ComputeAuditHash`（参考）、`analytics.ValidateAudit`（参考） |
| `modules/analytics/internal/beacon_store.go` | 手写 | analytics模块业务实现 | `analytics.BindReportingTimeZone`（参考）、`analytics.ClassifyCrawler`（参考）、`analytics.FlushBeacons`（参考）、`analytics.IngestBeacon`、`analytics.LookupCountry`（参考）、`analytics.RecordCrawlerAccess`、`analytics.RedactAuditMetadata`（参考）、`analytics.ValidateBeacon`（参考） |
| `modules/analytics/internal/app/wire.go` | 手写 | analytics模块业务实现 | `analytics.BuildApplication` |
| `modules/analytics/internal/exports.go` | 手写 | analytics模块业务实现 | `analytics.CreateExport`、`analytics.ExportKind`（参考）、`analytics.OpenExport`、`analytics.PurgeExports`（参考）、`analytics.RecoverExports`（参考）、`analytics.ValidateCSVCell`（参考） |
| `modules/analytics/internal/background.go` | 手写 | analytics模块业务实现 | `analytics.DrainBeacons`（参考）、`analytics.ReadJobRecovery`、`analytics.RunPageBackground`（参考）、`analytics.RunRetentionBackground`（参考）、`analytics.RunWorker` |
| `modules/analytics/internal/transport/server.go` | 手写 | analytics模块业务实现 | `analytics.Health`、`analytics.Ready` |
| `modules/analytics/internal/queries.go` | 手写 | analytics模块业务实现 | `analytics.ListVisitors`、`analytics.QueryAudits`、`analytics.QueryPageStatistics`、`analytics.ReadAudit`、`analytics.ValidateDateRange`（参考） |
| `modules/analytics/internal/store.go` | 手写 | analytics模块业务实现 | `analytics.OpenStore`（参考）、`analytics.WithRuntime`（参考） |
| `modules/analytics/internal/retention.go` | 手写 | analytics模块业务实现 | `analytics.PruneDaySalts`（参考）、`analytics.PurgeAuditHistory`（参考）、`analytics.PurgeBeacons`（参考） |
| `modules/analytics/cmd/analytics/main.go` | 手写 | analytics模块业务实现 | `analytics.main` |
| `modules/analytics/config/defaults.json` | 配置 | 首版默认参数与环境覆盖允许列表；禁止secret原文，secret仅外部ref；启动职责：ServiceConfig默认值/严格字段及CLI>env>file>defaults覆盖；现有配置文件扩展基础启动字段而不重复维护；secret仅ref | 无 |
| `modules/analytics/migrations/0001_domain.sql` | 迁移 | 创建data.md登记私有SQLite表/索引/版本；迁移通过隔离验证后升级，失败不切活跃指针 | 无 |
| `modules/analytics/go.mod` | 配置 | 独立module nice-wiki/modules/analytics；固定Go工具链和本域实际库依赖，不能import另一服务internal或用latest浮动依赖 | 无 |
| `modules/analytics/go.sum` | 生成 | go.mod依赖校验锁；由go mod download生成，纳入版本以可重现构建 | 无 |
| `modules/analytics/Dockerfile` | 配置 | 本域多阶段独立镜像：按go.mod工具链构建./cmd/analytics；如有UI根先pnpm frozen-lockfile构建dist；运行只带server/config/dist，以非root用户挂本域独占data卷，HTTP由反代提供HTTPS | 无 |
| `modules/analytics/Makefile` | 配置 | generate校验并生成合同绑定；build执行go build ./cmd/analytics与本域UI build；run传配置；verify核编译和合同引用。无共享业务启动器，不创建测试样例 | 无 |
| `modules/analytics/deploy/manifest.json` | 配置 | 唯一服务slug/image/command/http端口/本域data卷/外部secret refs/所需dependency endpoints/healthz-readyz探针；不塞真实主机凭证 | 无 |
| `modules/analytics/internal/gen/openapi.gen.go` | 生成 | make gen 按本域 OpenAPI 生成代码引用的 DTO、完整的校验规格和 HTTP 路由；不手改 | 无 |
| `modules/analytics/internal/gen/clients.gen.go` | 生成 | make gen 按本域依赖生成客户端，平台统一附加服务断言；不手改 | 无 |
| `modules/analytics/internal/gen/oapi-codegen.yaml` | 配置 | oapi-codegen 的本域模型与内嵌规格生成配置 | 无 |
| `modules/analytics/web/src/gen/api.gen.ts` | 生成 | make gen由openapi-typescript从本域openapi.json生成浏览器类型，配合openapi-fetch经portal同源调用；不手改 | 无 |
| `modules/analytics/migrations/0002_origins_and_periods.sql` | 迁移 | V2来源事实/hash版本与计数策略/period水位；旧V1 hash不改。 | 无 |
| `modules/analytics/web/src/index.tsx` | UI | 访问统计：区间访问与费用投影、按文档/按小时明细、CSV 导出、管理审计与链校验 | 无 |
