package media

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

// NewMediaBackgroundTasks仅构造闭包，完整应用门槛失败时不会启动任何业务后台。
func NewMediaBackgroundTasks(op platform.OperationContext, jobs *serviceclient.JobsClient) (_ []platform.BackgroundTask, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "资源后台装配仅接受本域可信启动")
	s := try.Value(mediaStore(op))
	try.RejectIf(jobs == nil || s.jobs == nil || s.window == nil, platform.CodeDependencyUnavailable, true, "资源后台真实客户端或窗口未装配")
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
		{Name: "media.RelayOutbox", Run: func(ctx context.Context) error {
			work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
			return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 1000, Runtime: s.window, Recover: func(batchCtx context.Context) error {
				batchOp, _ := platform.OperationContextFrom(batchCtx)
				_, err := RelayOutbox(batchCtx, batchOp, RelayOutboxInput{BatchLimit: 100})
				return err
			}})
		}},
		{Name: "media.RunCleanup", Run: func(ctx context.Context) error {
			work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
			return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 60000, Runtime: s.window, Recover: func(batchCtx context.Context) error {
				batchOp, _ := platform.OperationContextFrom(batchCtx)
				return RunCleanup(batchCtx, batchOp)
			}})
		}},
		{Name: "media.ExpireUploadSessions", Run: func(ctx context.Context) error {
			work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
			return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 60000, Runtime: s.window, Recover: func(batchCtx context.Context) error {
				batchOp, _ := platform.OperationContextFrom(batchCtx)
				_, err := ExpireUploadSessions(batchCtx, batchOp, ExpireUploadSessionsInput{Now: time.Now().UTC()})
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
func ConsumeEvents(ctx context.Context, op platform.OperationContext, input ConsumeEventsInput) (_ ConsumeEventsResult, caught error) {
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
	input := try.Value(decodeReferenceChangedEvent(delivery.Envelope))
	_, err := ApplyReferenceEvent(ctx, op, input)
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

func newMediaEventConsumer(client *serviceclient.JobsClient) (_ platform.EventConsumerClient, caught error) {
	defer try.Return(&caught)
	try.RejectIf(client == nil, platform.CodeDependencyUnavailable, true, "引用事件jobs客户端未装配")
	validateAck := try.Value(apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "JobsAcknowledgeEventResult"))
	return inbox.NewEventConsumer(client, validateAck)
}

func newMediaEventAdmission(window platform.WriteWindowConfig) platform.WorkAdmission {
	return func(ctx context.Context) (_ context.Context, _ func(), caught error) {
		defer try.Return(&caught)
		work, _, cancel := try.Triple(lifecycle.NewWriteContext(ctx, window))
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
func AttachImageVariants(ctx context.Context, op platform.OperationContext, input AttachImageVariantsInput) (_ AttachImageVariantsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || op.Actor.SessionID == "" || (!slices.Contains(op.Actor.Grants, "media.upload") && !slices.Contains(op.Actor.Grants, "superadmin")), platform.CodeForbidden, false, "没有关联图片尺寸变体的权限")
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体私有存储未装配")
	try.RejectIf(input.Original.AssetId != input.AssetId || len(input.Variants) > 3, platform.CodeValidation, false, "变体请求与资源不一致")
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始变体事务失败")
	defer tx.Rollback()
	asset := try.Value(s.loadReadyAsset(work, tx, op.Actor.SiteID, input.AssetId))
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
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "资源元数据无法编码")
	try.Detail(platform.Exec(work, tx, `UPDATE assets SET asset_json=?,updated_at=? WHERE asset_id=? AND site_id=?`, string(raw), time.Now().UTC().Format(time.RFC3339Nano), asset.Ref.AssetId, op.Actor.SiteID), mapMediaDBError, "写入变体失败")
	try.Detail(platform.Exec(work, tx, `DELETE FROM asset_variants WHERE parent_asset_id=?`, asset.Ref.AssetId), mapMediaDBError, "写入变体失败")
	for _, variant := range variants {
		try.Detail(platform.Exec(work, tx, `INSERT OR IGNORE INTO asset_variants(parent_asset_id,variant_asset_id) VALUES(?,?)`, asset.Ref.AssetId, variant.Asset.AssetId), mapMediaDBError, "写入变体失败")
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
func PublishAssetEvent(ctx context.Context, op platform.OperationContext, input PublishAssetEventInput) error {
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
func RelayOutbox(ctx context.Context, op platform.OperationContext, input RelayOutboxInput) (_ RelayOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "资源事件转发仅允许本域可信后台")
	s := try.Value(mediaStore(op))
	try.RejectIf(s.jobs == nil || s.window == nil, platform.CodeDependencyUnavailable, true, "资源事件转发依赖未装配")
	work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
	return outbox.RunRelayBatch(work, outbox.NewStore(s.db), outbox.NewEventPublisher(s.jobs), platform.RelayConfig{BatchLimit: input.BatchLimit, PollMillis: 1000, Runtime: s.window})
}
