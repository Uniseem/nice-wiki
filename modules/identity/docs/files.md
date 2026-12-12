# identity 未来文件目录

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改。仅登记未来实现位置，尚未创建这些源码；函数行为见 [functions.md](functions.md)。

文件 39 个：手写 23、UI 1、生成 4、配置 6、迁移 5。函数 155 个：约束 34，参考 121。入口、契约、配置和部署文件按清单建立；internal/ 与界面 src/ 下的拆分属于参考，实现时可调整并在交付时同步合同。

| 未来路径 | 类别 | 职责 | 函数 |
|---|---|---|---|
| `modules/identity/internal/registration_service.go` | 手写 | 决定后台显示首次注册或登录 | `identity.ReadRegistrationState`、`identity.RegisterFirstSuperadmin`、`identity.WithRegistrationRuntime`（参考）、`identity.registrationRuntimeFromContext`（参考）、`identity.ReadInitializationStatus`（参考）、`identity.readBootstrapClaim`（参考）、`identity.reserveBootstrap`（参考）、`identity.markBootstrapCommitted`（参考）、`identity.recoverBootstrapClaim`（参考） |
| `modules/identity/internal/account_service.go` | 手写 | 超管创建子账号并标记强改 | `identity.CreateAccount`、`identity.ReadSelf`、`identity.ListAccounts`、`identity.SetAccountStatus`、`identity.SetAccountPermissions`、`identity.ResetAccountPassword`、`identity.readAccount`（参考）、`identity.readActorAccount`（参考）、`identity.insertAccount`（参考）、`identity.selectedPermissionNames`（参考）、`identity.privateIdentityDigest`（参考）、`identity.readIdentityReceipt`（参考）、`identity.saveIdentityReceipt`（参考）、`identity.commitAccountWrite`（参考）、`identity.syncAccountIndex`（参考）、`identity.recoverAccountIndex`（参考）、`identity.identityDBError`（参考）、`identity.hasGrant`（参考）、`identity.beginAccountManagement`（参考）、`identity.closeAccountManagement`（参考）、`identity.requireAccountManagement`（参考）、`identity.replayAccountManagement`（参考）、`identity.commitAccountManagement`（参考）、`identity.readManagedAccount`（参考） |
| `modules/identity/internal/account_validator.go` | 手写 | 规范不可变账号名 | `identity.NormalizeAccountName`（参考）、`identity.AssertSuperadminImmutable`（参考） |
| `modules/identity/internal/permission_mapping.go` | 手写 | 将已确认功能勾选映射成服务权限 | `identity.MapFunctionGrants`（参考） |
| `modules/identity/internal/credential_service.go` | 手写 | 生成Argon2id口令哈希 | `identity.HashPassword`（参考）、`identity.VerifyPassword`（参考）、`identity.ValidatePasswordChange`（参考）、`identity.ChangePassword`、`identity.sensitiveReplayError`（参考） |
| `modules/identity/internal/session_service.go` | 手写 | 账号名口令登录 | `identity.CreateSession`、`identity.IssueSessionTokens`（参考）、`identity.RefreshSession`、`identity.ReadSessions`、`identity.WithSessionCursorKey`（参考）、`identity.WithSessionRuntime`（参考）、`identity.sessionRuntimeFromContext`（参考）、`identity.WithLoginRuntime`（参考）、`identity.beginIdentityLogin`（参考）、`identity.finishIdentityLogin`（参考）、`identity.insertSession`（参考）、`identity.anonymousIdentityOperation`（参考） |
| `modules/identity/internal/session_revocation.go` | 手写 | 退出当前或指定自身登录 | `identity.RevokeSession`、`identity.RevokeSessionFamily`（参考）、`identity.RevokeAllSessions`（参考）、`identity.RevokeOtherSessions`（参考） |
| `modules/identity/internal/csrf_service.go` | 手写 | portal内部核对CSRF | `identity.VerifySessionCSRF` |
| `modules/identity/internal/authorization_service.go` | 手写 | 按最新账号功能权限授权 | `identity.CheckAuthorization`、`identity.readSessionSnapshot`（参考）、`identity.validateSessionSnapshot`（参考）、`identity.sessionAuthContext`（参考）、`identity.verifySessionAccess`（参考） |
| `modules/identity/internal/preference_service.go` | 手写 | 在当前本人授权快照读写后台偏好与完整安全回执 | `identity.ReadPreferences`、`identity.UpdatePreferences`、`identity.readPreferenceRecord`（参考）、`identity.validatePreferenceSelection`（参考） |
| `modules/identity/internal/server_recovery.go` | 手写 | 服务器运维查明文账号索引，并消费固定超管重置文件 | `identity.ReadServerAccountIndex`（参考）、`identity.WriteAccountIndex`（参考）、`identity.ObserveSuperadminResetFile`（参考）、`identity.ApplySuperadminReset`（参考）、`identity.readSuperadminResetFile`（参考）、`identity.readUniqueSuperadmin`（参考）、`identity.consumeSuperadminResetFile`（参考）、`identity.readAccountAuthorityQuery`（参考）、`identity.encodeAccountIndex`（参考）、`identity.NewBackgroundTasks`（参考）、`identity.runSuperadminResetObserver`（参考）、`identity.runOutboxRelay`（参考）、`identity.waitForIdentitySite`（参考）、`identity.identityBackgroundOperation`（参考） |
| `modules/identity/internal/operation_repository.go` | 手写 | 装配受信私有存储上下文与既有仓库调用前置 | `identity.WithIdentityStore`（参考）、`identity.identityStoreFromContext`（参考）、`identity.checkIdentityRepositoryContext`（参考） |
| `modules/identity/internal/outbox_repository.go` | 手写 | 与身份提交原子登记事件并装配可靠转发循环 | `identity.PublishIdentityEvent`（参考）、`identity.RelayOutbox`、`identity.WithRelayRuntime`（参考） |
| `modules/identity/internal/restore_security.go` | 手写 | 恢复数据后使备份登录失效 | `identity.InvalidateRestoredSessions`（参考）、`identity.WithIdentityRestoreID`（参考） |
| `modules/identity/internal/barrier_service.go` | 手写 | 取得可恢复的数据屏障 | `identity.AcquireBarrier`、`identity.ReleaseBarrier`、`identity.requireProtectionService`（参考）、`identity.barrierMode`（参考）、`identity.snapshotSealProof`（参考）、`identity.barrierStatus`（参考）、`identity.barrierStatusValue`（参考） |
| `modules/identity/internal/snapshot_service.go` | 手写 | 导出屏障水位的一致快照 | `identity.ExportSnapshot`、`identity.StageSnapshot`、`identity.DiscardSnapshot`、`identity.WithSnapshotManager`（参考）、`identity.WithSnapshotRuntime`（参考）、`identity.WithRestoreArchiveClient`（参考）、`identity.snapshotManagerFromContext`（参考）、`identity.snapshotRuntimeFromContext`（参考）、`identity.restoreArchiveClientFromContext`（参考）、`identity.snapshotRefToLifecycle`（参考）、`identity.snapshotRefFromLifecycle`（参考）、`identity.NewSnapshotManager`（参考）、`identity.beginIdentityDrain`（参考）、`identity.drainIdentityWork`（参考）、`identity.observeIdentityWork`（参考）、`identity.readIdentityWorkRevision`（参考）、`identity.readIdentityPendingWorkQuery`（参考）、`identity.identityWatermark`（参考）、`identity.sealIdentityWork`（参考）、`identity.resumeIdentityWork`（参考）、`identity.captureIdentitySnapshot`（参考）、`identity.validateIdentitySnapshotManifest`（参考）、`identity.identityStageBudget`（参考）、`identity.migrateIdentityStage`（参考）、`identity.validateIdentityStaged`（参考）、`identity.openIdentitySnapshotDB`（参考）、`identity.migrateIdentitySnapshotDB`（参考）、`identity.validateIdentitySnapshotDatabase`（参考） |
| `modules/identity/internal/storage.go` | 手写 | 打开active区业务库（WAL/foreign_keys/busy_timeout=3000ms）、执行只追加迁移并恢复control区决定日志 | `identity.OpenDatabase`（参考）、`identity.RunMigrations`（参考）、`identity.RecoverJournal`（参考）、`identity.openIdentityControl`（参考）、`identity.AppendDecision`（参考）、`identity.CompleteDecision`（参考）、`identity.readJournal`（参考）、`identity.EnsureOutbox`（参考） |
| `modules/identity/migrations/migrations.go` | 手写 | 内嵌本域只追加SQL迁移（ADR0005），校验编号从1起连续 | `identity.All`（参考）、`identity.ControlSchema`（参考） |
| `modules/identity/migrations/0001_domain.sql` | 迁移 | 初始权威表：accounts（唯一超管部分唯一索引）、credentials、account_permissions、sessions、preferences、operation_receipts、schema_migrations；nw_outbox/nw_inbox由平台EnsureSchema创建不在此登记 | 无 |
| `modules/identity/cmd/identity/main.go` | 手写 | 本域唯一Go可执行入口；不放产品算法 | `identity.main` |
| `modules/identity/internal/app/wire.go` | 手写 | 本域依赖装配和完整HTTP路由绑定；不共享存储 | `identity.BuildApplication`、`identity.restoreIdentityAfterSwap`（参考） |
| `modules/identity/internal/transport/server.go` | 手写 | HTTP/worker生命周期、后台任务、优雅关闭、匿名健康与就绪 | `identity.Serve`、`identity.Shutdown`、`identity.Health`、`identity.Ready`、`identity.NewApplication`（参考）、`identity.identityContext`（参考）、`identity.authorizeOperation`（参考）、`identity.operationHandlers`（参考）、`identity.SnapshotManager`（参考）、`identity.BackgroundTasks`（参考）、`identity.InstallBackgroundTasks`（参考）、`identity.jsonOperation`（参考） |
| `modules/identity/go.mod` | 配置 | 独立module nice-wiki/modules/identity；固定Go工具链和本域实际库依赖，不能import另一服务internal或用latest浮动依赖 | 无 |
| `modules/identity/go.sum` | 生成 | go.mod依赖校验锁；由go mod download生成，纳入版本以可重现构建 | 无 |
| `modules/identity/Dockerfile` | 配置 | 本域多阶段独立镜像：按go.mod工具链构建./cmd/identity；如有UI根先pnpm frozen-lockfile构建dist；运行只带server/config/dist，以非root用户挂本域独占data卷，HTTP由反代提供HTTPS | 无 |
| `modules/identity/Makefile` | 配置 | generate校验并生成合同绑定；build执行go build ./cmd/identity与本域UI build；run传配置；verify核编译和合同引用。无共享业务启动器，不创建测试样例 | 无 |
| `modules/identity/config/service.defaults.json` | 配置 | ServiceConfig默认值/严格字段及CLI>env>file>defaults覆盖；现有配置文件扩展基础启动字段而不重复维护；secret仅ref | 无 |
| `modules/identity/deploy/manifest.json` | 配置 | 唯一服务slug/image/command/http端口/本域data卷/外部secret refs/所需dependency endpoints/healthz-readyz探针；不塞真实主机凭证 | 无 |
| `modules/identity/internal/gen/openapi.gen.go` | 生成 | make gen 按本域 OpenAPI 生成代码引用的 DTO 和完整的运行时校验规格；不手改 | 无 |
| `modules/identity/internal/gen/clients.gen.go` | 生成 | make gen 按本域依赖生成客户端，平台统一附加服务断言；不手改 | 无 |
| `modules/identity/internal/gen/permission_groups.gen.go` | 生成 | make gen由根contracts/permission-groups.json生成功能开关到技术权限的固定Go表；MapFunctionGrants只读此表，不手改 | 无 |
| `modules/identity/internal/gen/oapi-codegen.yaml` | 配置 | oapi-codegen 的本域模型与内嵌规格生成配置 | 无 |
| `modules/identity/migrations/0002_session_revocation.sql` | 迁移 | 为自有撤销事务追加完整结果回执列，并建立自身会话键集分页索引；不变更旧会话或预埋未确认签发协议 | 无 |
| `modules/identity/migrations/0003_session_tokens.sql` | 迁移 | 只追加认证代次、会话族及已消费refresh摘要权威表，旧会话不生成可用凭据 | 无 |
| `modules/identity/migrations/0004_private_operation_receipts.sql` | 迁移 | 追加私有口令操作HMAC keyId，不保存普通口令SHA或raw cookie | 无 |
| `modules/identity/migrations/control/0001_bootstrap.sql` | 迁移 | 独立control schema1与不可逆bootstrap决定；不随active恢复替换 | 无 |
| `modules/identity/internal/snapshot_archive.go` | 手写 | 受控读取已完成域快照归档流 | `identity.ReadSnapshotArchive`、`identity.validSuperadminDelegation`（参考） |
| `modules/identity/web/src/index.tsx` | UI | 账号与权限：子账号的新建、功能权限、停用/恢复/删除、重置口令 | `identity.AccountsPage` |
| `modules/identity/internal/mcp_tokens.go` | 手写 | 站点 MCP 密钥签发与当前授权。 | `identity.ListMCPTokens`、`identity.CreateMCPToken`、`identity.RevokeMCPToken` |
