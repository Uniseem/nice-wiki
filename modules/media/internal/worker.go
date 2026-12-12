package media

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/libs/platform/worker"
	"nice-wiki/modules/media/internal/gen"
)

// WorkerLoopInput 的Client只接受受信装配，不从HTTP或任务对象反序列化。
type WorkerLoopInput struct {
	MaxConcurrency int                       `json:"maxConcurrency"`
	Client         platform.WorkerJobsClient `json:"-"`
}
type WorkerLoopResult struct {
	Completed int64 `json:"completed"`
	Failed    int64 `json:"failed"`
}

// cleanupWorkerOperation 以真实批准恢复站点/root，领取时新建期限，不沿用批准请求deadline。
func (s *localBlobStore) cleanupWorkerOperation(ctx context.Context, claimed platform.ClaimedJob) (_ OperationContext, caught error) {
	defer try.Return(&caught)
	approval, found := try.Pair(s.loadCleanupApproval(ctx, s.db, claimed.InputRef.ObjectID))
	try.RejectIf(!found, platform.CodeNotFound, false, "任务人工批准对象不存在")
	a := approval.Approval
	deadline := platform.Timestamp(time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339Nano))
	op := OperationContext{RequestID: platform.NewIdentifier(), OperationID: claimed.OperationID, RootOperationID: claimed.RootOperationID, CallerService: "media", Actor: platform.AuthContext{Kind: "service", SubjectID: "media", SiteID: a.SiteId, ExpiresAt: deadline}, Deadline: deadline, DataEpoch: claimed.DataEpoch, CostClass: platform.CostClassBackground}
	input := platform.JobExecutionInput{JobID: claimed.JobID, JobType: claimed.JobType, InputRef: claimed.InputRef, FencingToken: claimed.FencingToken, Attempt: claimed.Attempt, DataEpoch: claimed.DataEpoch}
	try.Check(checkCleanupJobBinding(op, approval, input))
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "任务不属于本域已打开代次")
	return op, nil
}

// RunWorker 只登记media.cleanup；领取、续租、取消及fence检查全部使用平台循环。
func RunWorker(ctx context.Context, op OperationContext, input WorkerLoopInput) (_ WorkerLoopResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "领取循环仅供本域受信启动")
	s, err := cleanupStore(op, false)
	try.Check(err)
	try.RejectIf(input.Client == nil || s.window == nil, platform.CodeDependencyUnavailable, true, "任务租约客户端或运行权威未装配")
	var completed, failed atomic.Int64
	config := platform.WorkerConfig{Owner: "media", JobTypes: []string{"media.cleanup"}, MaxConcurrency: input.MaxConcurrency, Runtime: s.window, OperationContext: s.cleanupWorkerOperation}
	executors := platform.JobExecutorRegistry{"media.cleanup": func(taskCtx context.Context, job platform.JobExecutionInput) (platform.JobExecutionResult, error) {
		taskOp, ok := platform.OperationContextFrom(taskCtx)
		if !ok {
			failed.Add(1)
			return platform.JobExecutionResult{}, platform.NewError(platform.CodeForbidden, false, "任务缺平台操作上下文")
		}
		approval, found, err := s.loadCleanupApproval(taskCtx, s.db, job.InputRef.ObjectID)
		if err == nil && !found {
			err = platform.NewError(platform.CodeNotFound, false, "任务批准对象缺失")
		}
		if err == nil {
			_, err = ExecuteManualCleanup(taskCtx, taskOp, ExecuteManualCleanupInput{PlanId: job.InputRef.ObjectID, ExpectedGeneration: approval.Approval.Plan.ReferenceGeneration, Job: job})
		}
		if err != nil {
			result, failure := s.cleanupWorkerFailure(taskCtx, taskOp, job, err)
			if result.State == platform.JobSucceeded {
				completed.Add(1)
			} else {
				failed.Add(1)
			}
			return result, failure
		}
		completed.Add(1)
		return platform.JobExecutionResult{State: platform.JobSucceeded}, nil
	}}
	err = worker.RunWorkerLoop(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op), input.Client, config, executors)
	return WorkerLoopResult{completed.Load(), failed.Load()}, err
}

// cleanupWorkerFailure 取消后只做独立有界只读证明，不把未知或已决定删除说成安全取消。
func (s *localBlobStore) cleanupWorkerFailure(ctx context.Context, op OperationContext, job platform.JobExecutionInput, executeErr error) (_ platform.JobExecutionResult, caught error) {
	defer try.Return(&caught)
	cancelled := errors.Is(ctx.Err(), context.Canceled)
	var cause *platform.Error
	if !cancelled && errors.As(context.Cause(ctx), &cause) && cause.Code == platform.CodeCancelled {
		cancelled = true
	}
	if !cancelled {
		return platform.JobExecutionResult{}, executeErr
	}
	// 原任务ctx已取消；此窗口仅证明现有持久事实，不触发RPC或任何写入。
	proofCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(proofCtx, &sql.TxOptions{ReadOnly: true})
	try.Detail(err, mapMediaDBError, "开始安全取消只读证明失败")
	defer tx.Rollback()
	approval, found, err := s.loadCleanupApproval(proofCtx, tx, job.InputRef.ObjectID)
	try.Check(err)
	try.RejectIf(!found, platform.CodeIntegrityError, false, "安全取消证明缺原批准")
	try.Check(checkCleanupJobBinding(op, approval, job))
	if _, err := s.readCleanupPlan(proofCtx, tx, op, job.InputRef.ObjectID); err != nil {
		return platform.JobExecutionResult{}, err
	}
	record, decided, err := s.readCleanupExecution(proofCtx, tx, approval)
	try.Check(err)
	try.Detail(tx.Rollback(), mapMediaDBError, "结束安全取消只读证明失败")
	if decided && record.Result != nil {
		return platform.JobExecutionResult{State: platform.JobSucceeded}, nil
	}
	if decided {
		return platform.JobExecutionResult{}, executeErr
	}
	return platform.JobExecutionResult{State: platform.JobCancelled, ErrorCode: platform.CodeCancelled}, nil
}

// NewCleanupWorkerClient只装配生产方schema，HTTP字段转换和租约机制统一由平台负责。
func NewCleanupWorkerClient(client *gen.JobsClient) (_ platform.WorkerJobsClient, caught error) {
	defer try.Return(&caught)
	try.RejectIf(client == nil, platform.CodeDependencyUnavailable, true, "资源任务真实jobs客户端未装配")
	document := []byte(gen.PayloadValidationSpec)
	validators := make(worker.ResponseValidators, 6)
	for _, name := range []string{"ClaimJobResult", "StartJobResult", "HeartbeatJobResult", "CheckLeaseResult", "CompleteJobResult", "FailJobResult"} {
		validate := try.Value(apivalidate.NewPayloadValidator(document, "Jobs"+name))
		validators[name] = validate
	}
	return worker.NewJobsClient(client, validators)
}

// NewMediaBackgroundTasks仅构造闭包，完整应用门槛失败时不会启动任何业务后台。
func NewMediaBackgroundTasks(op OperationContext, jobs *gen.JobsClient) (_ []platform.BackgroundTask, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "资源后台装配仅接受本域可信启动")
	s := try.Value(cleanupStore(op, false))
	try.RejectIf(jobs == nil || s.cleanupJobs == nil || s.window == nil, platform.CodeDependencyUnavailable, true, "资源后台真实客户端或窗口未装配")
	workerJobs := try.Value(NewCleanupWorkerClient(jobs))
	eventClient := try.Value(newMediaEventConsumer(jobs))
	eventAdmission := newMediaEventAdmission(s.window)
	return []platform.BackgroundTask{
		{Name: "media.ConsumeEvents", Run: func(ctx context.Context) error {
			work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
			_, err := ConsumeEvents(work, op, ConsumeEventsInput{
				Client:        eventClient,
				Runtime:       s.window,
				AdmitBatch:    eventAdmission,
				AdmitDelivery: eventAdmission,
				ConsumerID:    "media",
				MaxInFlight:   4,
			})
			return err
		}},
		{Name: "media.RunWorker", Run: func(ctx context.Context) error {
			_, err := RunWorker(ctx, op, WorkerLoopInput{MaxConcurrency: 2, Client: workerJobs})
			return err
		}},
		{Name: "media.RelayOutbox", Run: func(ctx context.Context) error {
			work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
			return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 1000, Runtime: s.window, Recover: func(batchCtx context.Context) error {
				batchOp, _ := platform.OperationContextFrom(batchCtx)
				_, err := RelayOutbox(batchCtx, batchOp, RelayOutboxInput{BatchLimit: 100})
				return err
			}})
		}},
	}, nil
}

const referenceChangedEvent = "content.resources.changed"

// resourceReferencesChangedPayloadV2 是content v2事件的完整pin材料。
// eventId只存在jobs信封，不能从payload补造或接受。
type resourceReferencesChangedPayloadV2 struct {
	References        []gen.AssetReference `json:"references"`
	SourceService     string               `json:"sourceService"`
	SourceOperationId Identifier           `json:"sourceOperationId"`
	SiteId            Identifier           `json:"siteId"`
	SourceObjectId    Identifier           `json:"sourceObjectId"`
	SourceRevisionId  Identifier           `json:"sourceRevisionId"`
	SourceVersion     gen.Revision         `json:"sourceVersion"`
	ReferenceDigest   Hash                 `json:"referenceDigest"`
}

// ConsumeEventsInput 由受信启动链装配，不接受HTTP或用户输入伪造客户端与运行权威。
type ConsumeEventsInput struct {
	Client        platform.EventConsumerClient                        `json:"-"`
	Runtime       func(context.Context) (platform.RuntimeView, error) `json:"-"`
	AdmitBatch    platform.WorkAdmission                              `json:"-"`
	AdmitDelivery platform.WorkAdmission                              `json:"-"`
	ConsumerID    string                                              `json:"consumerId"`
	MaxInFlight   int                                                 `json:"maxInFlight"`
}

type ConsumeEventsResult = platform.ConsumerRunResult

// ConsumeEvents 使用公共订阅循环处理content资源引用v2事件。
func ConsumeEvents(ctx context.Context, op OperationContext, input ConsumeEventsInput) (_ ConsumeEventsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "引用事件订阅仅供本域受信启动")
	try.RejectIf(input.ConsumerID != "media" || input.Client == nil || input.Runtime == nil || input.AdmitBatch == nil || input.AdmitDelivery == nil, platform.CodeDependencyUnavailable, true, "引用事件订阅依赖未装配")
	validatePayload := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "ContentResourcesChangedPayloadV2"))
	validateEvent := func(eventType string, version int, payload json.RawMessage) error {
		if eventType != referenceChangedEvent || version != 2 {
			return platform.NewError(platform.CodeUnsupportedSchema, false, "引用事件版本未登记")
		}
		return validatePayload(payload)
	}
	config := platform.ConsumerConfig{
		ConsumerID:      input.ConsumerID,
		SiteID:          op.Actor.SiteID,
		Events:          []string{referenceChangedEvent + "@2"},
		MaxInFlight:     input.MaxInFlight,
		Runtime:         input.Runtime,
		AdmitBatch:      input.AdmitBatch,
		AdmitDelivery:   input.AdmitDelivery,
		ValidatePayload: validateEvent,
	}
	handlers := platform.EventHandlerRegistry{referenceChangedEvent: handleReferenceChangedEvent}
	return inbox.RunConsumerWithResult(platform.WithOperationContext(ctx, op), input.Client, config, handlers)
}

// handleReferenceChangedEvent 将jobs信封和v2 payload映射为本域精确事件输入。
func handleReferenceChangedEvent(ctx context.Context, delivery platform.EventDelivery) (caught error) {
	defer try.Return(&caught)
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "引用事件缺少可信操作上下文")
	input, err := decodeReferenceChangedEvent(delivery.Envelope)
	try.Check(err)
	_, err = ApplyReferenceEvent(ctx, op, input)
	return err
}

func decodeReferenceChangedEvent(envelope platform.EventEnvelope) (_ ApplyReferenceEventInput, caught error) {
	defer try.Return(&caught)
	try.RejectIf(envelope.EventType != referenceChangedEvent || envelope.EventVersion != 2, platform.CodeUnsupportedSchema, false, "引用事件版本未登记")
	try.RejectIf(envelope.Producer != "content", platform.CodeIntegrityError, false, "引用事件生产方与事件类型不符")
	var payload resourceReferencesChangedPayloadV2
	decoder := json.NewDecoder(bytes.NewReader(envelope.Payload))
	decoder.DisallowUnknownFields()
	try.RejectIf(decoder.Decode(&payload) != nil, platform.CodeValidation, false, "引用事件v2载荷无法解码")
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return ApplyReferenceEventInput{}, platform.NewError(platform.CodeValidation, false, "引用事件v2载荷包含多余数据")
	}
	try.RejectIf(payload.SourceService != "content", platform.CodeIntegrityError, false, "引用事件来源服务不符")
	try.RejectIf(envelope.SubjectID != payload.SourceObjectId || envelope.Revision != int64(payload.SourceVersion), platform.CodeIntegrityError, false, "引用事件信封水位与来源材料不符")
	return ApplyReferenceEventInput{
		References:        payload.References,
		SourceService:     payload.SourceService,
		SourceOperationId: payload.SourceOperationId,
		SiteId:            payload.SiteId,
		SourceObjectId:    payload.SourceObjectId,
		SourceRevisionId:  payload.SourceRevisionId,
		SourceVersion:     payload.SourceVersion,
		ReferenceDigest:   payload.ReferenceDigest,
		EventId:           envelope.EventID,
	}, nil
}

func newMediaEventConsumer(client *gen.JobsClient) (_ platform.EventConsumerClient, caught error) {
	defer try.Return(&caught)
	try.RejectIf(client == nil, platform.CodeDependencyUnavailable, true, "引用事件jobs客户端未装配")
	validateAck := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "JobsAcknowledgeEventResult"))
	return inbox.NewEventConsumer(client, validateAck)
}

func newMediaEventAdmission(window platform.WriteWindowConfig) platform.WorkAdmission {
	return func(ctx context.Context) (context.Context, func(), error) {
		work, _, cancel, err := lifecycle.NewWriteContext(ctx, window)
		if err != nil {
			return nil, nil, err
		}
		return work, cancel, nil
	}
}

type AttachImageVariantsInput struct {
	AssetId          Identifier
	Original         gen.AssetVersionRef
	Variants         []gen.ImageVariant
	ExpectedRevision gen.Revision
}

type AttachImageVariantsResult struct {
	Asset gen.Asset `json:"asset"`
}

// AttachImageVariants 把浏览器生成并已上传的多宽 WebP 关联到原图；服务端不做图像处理。
func AttachImageVariants(ctx context.Context, op OperationContext, input AttachImageVariantsInput) (_ AttachImageVariantsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || op.Actor.SessionID == "" || (!hasGrant(op.Actor.Grants, "media.upload") && !hasGrant(op.Actor.Grants, "superadmin")), platform.CodeForbidden, false, "没有关联图片尺寸变体的权限")
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体私有存储未装配")
	try.RejectIf(input.Original.AssetId != input.AssetId || len(input.Variants) > 3, platform.CodeValidation, false, "变体请求与资源不一致")
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始变体事务失败")
	defer tx.Rollback()
	asset, err := s.loadReadyAsset(work, tx, op.Actor.SiteID, input.AssetId)
	try.Check(err)
	try.RejectIf(asset.Kind != gen.AssetKind("image") || asset.Animated || asset.Width == nil, platform.CodeValidation, false, "只有静态图片可以有尺寸变体")
	try.RejectIf(asset.Ref != input.Original || asset.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "资源版本已变化")
	for _, variant := range input.Variants {
		child := try.Value(s.loadReadyAsset(work, tx, op.Actor.SiteID, variant.Asset.AssetId))
		try.RejectIf(child.Ref != variant.Asset || child.Kind != gen.AssetKind("image") || variant.Width >= *asset.Width, platform.CodeValidation, false, "变体必须是更小的已就绪图片")
	}
	variants := slices.Clone(input.Variants)
	slices.SortFunc(variants, func(a, b gen.ImageVariant) int { return a.Width - b.Width })
	asset.ImageVariants = variants
	asset.Revision++
	raw, err := platform.CanonicalJSON(asset)
	try.RejectIf(err != nil || s.validateAsset(json.RawMessage(raw)) != nil, platform.CodeIntegrityError, false, "资源元数据无法编码")
	if _, err := tx.ExecContext(work, `UPDATE assets SET asset_json=?,updated_at=? WHERE asset_id=? AND site_id=?`, string(raw), time.Now().UTC().Format(time.RFC3339Nano), asset.Ref.AssetId, op.Actor.SiteID); err != nil {
		return AttachImageVariantsResult{}, mapMediaDBError(err, "写入变体失败")
	}
	if _, err := tx.ExecContext(work, `DELETE FROM asset_variants WHERE parent_asset_id=?`, asset.Ref.AssetId); err != nil {
		return AttachImageVariantsResult{}, mapMediaDBError(err, "写入变体失败")
	}
	for _, variant := range variants {
		if _, err := tx.ExecContext(work, `INSERT OR IGNORE INTO asset_variants(parent_asset_id,variant_asset_id) VALUES(?,?)`, asset.Ref.AssetId, variant.Asset.AssetId); err != nil {
			return AttachImageVariantsResult{}, mapMediaDBError(err, "写入变体失败")
		}
	}
	try.Detail(tx.Commit(), mapMediaDBError, "提交变体失败")
	return AttachImageVariantsResult{Asset: asset}, nil
}

func (s *localBlobStore) loadReadyAsset(ctx context.Context, tx *sql.Tx, siteID, assetID Identifier) (_ gen.Asset, caught error) {
	defer try.Return(&caught)
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT asset_json FROM assets WHERE asset_id=? AND site_id=? AND state='ready'`, assetID, siteID).Scan(&raw)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "资源不存在")
	try.Detail(err, mapMediaDBError, "读取资源失败")
	var asset gen.Asset
	try.RejectIf(json.Unmarshal([]byte(raw), &asset) != nil || asset.Ref.AssetId != assetID, platform.CodeIntegrityError, false, "资源元数据不可读")
	return asset, nil
}

// PublishAssetEventInput 仅由资源提交链提供同一本域事务，不通过HTTP序列化。
type PublishAssetEventInput struct {
	Tx                  *sql.Tx
	Asset               gen.Asset
	EventID             Identifier
	OccurredAt          platform.Timestamp
	ReferenceGeneration int
}

// PublishAssetEvent 在ready或人工deleted事务写入最小事件，转发由RelayOutbox负责。
func PublishAssetEvent(ctx context.Context, op OperationContext, input PublishAssetEventInput) error {
	payload, err := platform.CanonicalJSON(struct {
		SiteID              Identifier          `json:"siteId"`
		Asset               gen.AssetVersionRef `json:"asset"`
		State               string              `json:"state"`
		ReferenceGeneration int                 `json:"referenceGeneration"`
		OccurredAt          platform.Timestamp  `json:"occurredAt"`
	}{input.Asset.SiteId, input.Asset.Ref, string(input.Asset.State), input.ReferenceGeneration, input.OccurredAt})
	if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "资源事件无法编码")
	}
	return outbox.EnqueueEvent(input.Tx, platform.EventEnvelope{EventID: input.EventID, EventType: "media.asset.changed", EventVersion: 1, Producer: "media", SubjectID: input.Asset.Ref.AssetId, Revision: platform.Revision(input.Asset.Revision), OccurredAt: input.OccurredAt, DataEpoch: op.DataEpoch, Payload: payload})
}

// RelayOutboxInput按公共单批合同装配，不接受HTTP任意触发。
type RelayOutboxInput struct {
	BatchLimit int `json:"batchLimit"`
}
type RelayOutboxResult = platform.RelayBatchResult

// RelayOutbox只把本域私有outbox与真实生成客户端交给平台单批机制。
func RelayOutbox(ctx context.Context, op OperationContext, input RelayOutboxInput) (_ RelayOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "资源事件转发仅允许本域可信后台")
	s := try.Value(cleanupStore(op, false))
	try.RejectIf(s.cleanupJobs == nil || s.window == nil, platform.CodeDependencyUnavailable, true, "资源事件转发依赖未装配")
	work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
	return outbox.RunRelayBatch(work, outbox.NewStore(s.db), outbox.NewEventPublisher(s.cleanupJobs), platform.RelayConfig{BatchLimit: input.BatchLimit, PollMillis: 1000, Runtime: s.window})
}
