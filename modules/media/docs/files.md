# media 未来文件目录

本文件由 `make docs` 从 [implementation.json](../contracts/implementation.json) 生成，不手改。仅登记未来实现位置，尚未创建这些源码；函数行为见 [functions.md](functions.md)。

文件 22 个：手写 20、生成 2。函数 53 个：约束 33，参考 20。入口、契约、配置和部署文件按清单建立；internal/ 与界面 src/ 下的拆分属于参考，实现时可调整并在交付时同步合同。

| 未来路径 | 类别 | 职责 | 函数 |
|---|---|---|---|
| `modules/media/internal/blob_repository.go` | 手写 | media模块业务实现 | `media.AbortUpload`、`media.CloseLocalBlobStore`（参考）、`media.CommitAssetBlob`（参考）、`media.ConfigureWriteWindow`（参考）、`media.InstallLocalBlobStore`（参考）、`media.LocalStorageRecovered`（参考）、`media.ReadUpload` |
| `modules/media/internal/reference_service.go` | 手写 | media模块业务实现 | `media.AcquireResourceReferences`、`media.ConfirmResourceReferences`、`media.ReleaseResourceReferences` |
| `modules/media/internal/reference_repository.go` | 手写 | media模块业务实现 | `media.ApplyReferenceEvent` |
| `modules/media/internal/worker.go` | 手写 | media模块业务实现 | `media.AttachImageVariants`、`media.ConsumeEvents`、`media.NewMediaBackgroundTasks`（参考）、`media.PublishAssetEvent`（参考）、`media.RelayOutbox` |
| `modules/media/internal/upload_service.go` | 手写 | media模块业务实现 | `media.BeginUpload`、`media.CompleteUpload`、`media.HashUpload`（参考）、`media.NormalizeOriginalName`（参考） |
| `modules/media/internal/app/wire.go` | 手写 | media模块业务实现 | `media.BuildApplication` |
| `modules/media/internal/asset_service.go` | 手写 | media模块业务实现 | `media.BuildDeliveryManifest`、`media.HeadAssetBytes`、`media.ReadAsset`、`media.ReadAssetBytes` |
| `modules/media/internal/cleanup_service.go` | 手写 | media模块业务实现 | `media.CancelManualCleanup`、`media.ConfirmManualCleanup`、`media.ListCleanupPlans`、`media.ListUnusedAssets`、`media.ProposeManualCleanup` |
| `modules/media/internal/library_service.go` | 手写 | media模块业务实现 | `media.CreateAssetGroup`、`media.DeleteAssetGroup`、`media.InstallAssetListingKey`（参考）、`media.ListAssetGroups`、`media.ListAssets`、`media.SetAssetGroup` |
| `modules/media/internal/maintenance.go` | 手写 | media模块业务实现 | `media.ExpireUploadSessions`（参考） |
| `modules/media/internal/transport/server.go` | 手写 | media模块业务实现 | `media.Health`、`media.Ready` |
| `modules/media/internal/store.go` | 手写 | media模块业务实现 | `media.InstallJobsClient`（参考） |
| `modules/media/internal/reference_decision_client.go` | 手写 | media模块业务实现 | `media.InstallReferenceDecisionClients`（参考） |
| `modules/media/internal/chunk_writer.go` | 手写 | media模块业务实现 | `media.ParseByteRange`（参考）、`media.PutUploadChunk`、`media.RecoverUploadChunks`（参考） |
| `modules/media/internal/reference_reader.go` | 手写 | media模块业务实现 | `media.ReadAssetReferences`、`media.ValidateCleanupSources`（参考） |
| `modules/media/internal/blob_recovery.go` | 手写 | media模块业务实现 | `media.RecoverBlobJournal`（参考） |
| `modules/media/internal/cleanup_runner.go` | 手写 | media模块业务实现 | `media.RecoverCleanup`、`media.RunCleanup` |
| `modules/media/internal/mime_validator.go` | 手写 | media模块业务实现 | `media.SniffAssetType`（参考） |
| `modules/media/internal/payload_validator.go` | 手写 | media模块业务实现 | `media.ValidateAssetPayload`（参考）、`media.ValidateDrawingScene`（参考） |
| `modules/media/internal/gen/openapi.gen.go` | 生成 | 媒体接口类型与内嵌校验规格 | 无 |
| `modules/media/internal/gen/clients.gen.go` | 生成 | 媒体服务依赖客户端与载荷校验规格 | 无 |
| `modules/media/cmd/media/main.go` | 手写 | media独立进程与单文件版启动入口 | `media.main` |
