package siteconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

type ResolveConfigOperationInput struct {
	OperationId gen.Identifier `json:"operationId"`
	RequestHash gen.Hash       `json:"requestHash"`
}

type ResolveConfigOperationResult struct {
	State          string        `json:"state"`
	ResultRevision *gen.Revision `json:"resultRevision"`
}

// ResolveConfigOperation 按原始actor/site/op读取回执；重放不能换请求或主体。
func ResolveConfigOperation(ctx context.Context, op platform.OperationContext, input ResolveConfigOperationInput) (_ ResolveConfigOperationResult, caught error) {
	defer try.Return(&caught)
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	var actorID, siteID, epoch, requestHash, state string
	var revision sql.NullInt64
	err := store.db.QueryRowContext(ctx, `SELECT actor_id,site_id,data_epoch,request_hash,state,result_revision FROM config_operations WHERE operation_id=?`, input.OperationId).Scan(&actorID, &siteID, &epoch, &requestHash, &state, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ResolveConfigOperationResult{State: "absent"}, nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "读取配置操作回执失败")
	try.RejectIf(actorID != op.Actor.SubjectID || siteID != op.Actor.SiteID || requestHash != input.RequestHash, platform.CodeConflict, false, "配置operationId被不同请求或主体复用")
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "配置操作属于其他dataEpoch")
	result := ResolveConfigOperationResult{State: state}
	if revision.Valid {
		value := gen.Revision(revision.Int64)
		result.ResultRevision = &value
	}
	return result, nil
}

// configCandidate 是未完成普通配置操作的固定恢复材料，不是正式配置。
type configCandidate struct {
	Config     gen.SiteConfig
	RevisionID gen.Identifier
}

func (s *ActiveStore) readConfigCandidate(ctx context.Context, q ReadTransaction, operationID, kind string) (_ configCandidate, caught error) {
	defer try.Return(&caught)
	var storedKind, hash, revisionID string
	var raw sql.NullString
	var revision int
	err := q.QueryRowContext(ctx, `SELECT m.kind,m.config_hash,CASE WHEN length(CAST(m.config_json AS BLOB))<=? THEN m.config_json ELSE NULL END,m.config_revision,o.revision_id FROM config_operation_materials m JOIN config_operations o ON o.operation_id=m.operation_id WHERE m.operation_id=?`, maxConfigFileBytes, operationID).Scan(&storedKind, &hash, &raw, &revision, &revisionID)
	try.RejectIf(err != nil || !raw.Valid || storedKind != kind || platform.HashBytes([]byte(raw.String)) != hash, platform.CodeIntegrityError, false, "配置操作候选材料缺失或hash不一致")
	object := gen.ObjectRef{Owner: "site-config", ObjectId: revisionID, Version: revision, Sha256: hash, ByteSize: len(raw.String), MediaType: "application/json"}
	config, err := decodeConfigDocument([]byte(raw.String), object)
	try.Check(err)
	return configCandidate{Config: config, RevisionID: revisionID}, nil
}

func (s *ActiveStore) reserveConfigCandidate(ctx context.Context, op platform.OperationContext, kind, requestHash string, config gen.SiteConfig) (_ configCandidate, caught error) {
	defer try.Return(&caught)
	tx, err := s.db.BeginTx(ctx, nil)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开配置候选事务失败")
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE site_config_state SET singleton=singleton WHERE singleton=1`); err != nil {
		return configCandidate{}, platform.NewError(platform.CodeDependencyUnavailable, true, "取得配置候选写锁失败")
	}
	var actorID, siteID, epoch, hash string
	err = tx.QueryRowContext(ctx, `SELECT actor_id,site_id,data_epoch,request_hash FROM config_operations WHERE operation_id=?`, op.OperationID).Scan(&actorID, &siteID, &epoch, &hash)
	if err == nil {
		try.RejectIf(actorID != op.Actor.SubjectID || siteID != op.Actor.SiteID || epoch != op.DataEpoch || hash != requestHash, platform.CodeConflict, false, "配置operationId被不同请求或主体复用")
		return s.readConfigCandidate(ctx, tx, op.OperationID, kind)
	}
	try.RejectIf(!errors.Is(err, sql.ErrNoRows), platform.CodeDependencyUnavailable, true, "读取配置候选回执失败")
	siteID, current, _, err := s.readConfigWatermark(ctx, op, tx)
	try.Check(err)
	try.RejectIf(siteID != config.SiteId || current+1 != config.Revision, platform.CodeVersionMismatch, false, "配置候选CAS已变化")
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return configCandidate{}, err
	}
	raw, err := canonicalConfigJSON(configDocument{SchemaVersion: configSchemaVersion, Config: config})
	try.Check(err)
	try.RejectIf(len(raw) > maxConfigFileBytes, platform.CodeValidation, false, "配置候选材料超过16MiB上限")
	revisionID := configRevisionID(op.DataEpoch, config.SiteId, op.OperationID)
	if _, err := tx.ExecContext(ctx, `INSERT INTO config_operations(operation_id,actor_id,site_id,data_epoch,request_hash,state,revision_id) VALUES(?,?,?,?,?,'in_progress',?)`, op.OperationID, op.Actor.SubjectID, config.SiteId, op.DataEpoch, requestHash, revisionID); err != nil {
		return configCandidate{}, platform.NewError(platform.CodeDependencyUnavailable, true, "持久化配置原始操作失败")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO config_operation_materials(operation_id,kind,config_json,config_hash,config_revision) VALUES(?,?,?,?,?)`, op.OperationID, kind, string(raw), platform.HashBytes(raw), config.Revision); err != nil {
		return configCandidate{}, platform.NewError(platform.CodeDependencyUnavailable, true, "持久化配置候选材料失败")
	}
	if kind == "home" || kind == "branding" {
		try.Check(saveReferenceIntent(ctx, op, tx, kind, config, revisionID))
	}
	try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "提交配置候选材料失败")
	return configCandidate{Config: config, RevisionID: revisionID}, nil
}

type WriteTransaction = *sql.Tx

type ConfigChanged struct {
	SiteId          gen.Identifier  `json:"siteId"`
	ConfigRevision  gen.Revision    `json:"configRevision"`
	BaseLanguage    gen.LanguageTag `json:"baseLanguage"`
	HomeRevision    gen.Revision    `json:"homeRevision"`
	ChangedSections []string        `json:"changedSections"`
	OccurredAt      time.Time       `json:"occurredAt"`
}

type PublishConfigEventInput struct {
	Event   ConfigChanged  `json:"event"`
	EventId gen.Identifier `json:"eventId"`
}

type PublishConfigEventResult struct {
	Queued bool `json:"queued"`
}

type RelayOutboxInput struct {
	BatchLimit int `json:"batchLimit"`
}

type RelayOutboxResult = platform.RelayBatchResult

// RelayRuntime 复用当前服务的业务准入和任务客户端。
// 单批函数本身不接受请求或自行建立第二套租约。
type RelayRuntime struct {
	Store          *outbox.Store
	Publisher      platform.EventPublisher
	Runtime        func(context.Context) (platform.RuntimeView, error)
	AdmitBatch     platform.WorkAdmission
	BindEventScope func(context.Context, platform.OutboxRow) (context.Context, func(), error)
}

type relayRuntimeKey struct{}

func WithRelayRuntime(ctx context.Context, runtime RelayRuntime) context.Context {
	return context.WithValue(ctx, relayRuntimeKey{}, runtime)
}

// RelayOutbox 只把已装配的真实Store、publisher和scope交给平台单批转发。
func RelayOutbox(ctx context.Context, op platform.OperationContext, input RelayOutboxInput) (_ RelayOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "site-config" || op.Actor.Kind != "service" || op.Actor.SubjectID != "site-config", platform.CodeForbidden, false, "配置事件转发仅允许本域可信后台")
	runtime, ok := ctx.Value(relayRuntimeKey{}).(RelayRuntime)
	try.RejectIf(!ok || runtime.Store == nil || runtime.Publisher == nil || runtime.Runtime == nil || runtime.AdmitBatch == nil || runtime.BindEventScope == nil, platform.CodeDependencyUnavailable, true, "配置事件转发依赖未装配")
	work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
	return outbox.RunRelayBatch(work, runtime.Store, runtime.Publisher, platform.RelayConfig{
		AdmitBatch:     runtime.AdmitBatch,
		BindEventScope: runtime.BindEventScope,
		BatchLimit:     input.BatchLimit,
		PollMillis:     1000,
		Runtime:        runtime.Runtime,
	})
}

// PublishConfigEvent 仅在配置提交方持有的业务事务内登记平台outbox。
func PublishConfigEvent(ctx context.Context, op platform.OperationContext, tx WriteTransaction, input PublishConfigEventInput) (_ PublishConfigEventResult, caught error) {
	defer try.Return(&caught)
	raw, err := json.Marshal(input.Event)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "配置事件无法序列化")
	envelope := platform.EventEnvelope{
		EventID: input.EventId, EventType: "site.config.changed", EventVersion: 1,
		Producer: "site-config", SubjectID: input.Event.SiteId,
		Revision: platform.Revision(input.Event.ConfigRevision), DataEpoch: op.DataEpoch,
		OccurredAt: platform.Timestamp(input.Event.OccurredAt.UTC().Format(time.RFC3339Nano)), Payload: raw,
	}
	try.Check(outbox.EnqueueEvent(tx, envelope))
	return PublishConfigEventResult{Queued: true}, nil
}

type ResourceReferencePageRequest struct {
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor,omitempty"`
}

type ListResourceReferencesInput struct {
	AssetID *gen.Identifier              `json:"assetId"`
	Page    ResourceReferencePageRequest `json:"page"`
}

type ListResourceReferencesResult = gen.ListResourceReferencesResult

type ResourceReferenceCursor struct {
	Watermark gen.Revision              `json:"watermark"`
	After     ResourceReferencePosition `json:"after"`
}

type ResourceReferencePosition struct {
	SourceVersion    gen.Revision   `json:"sourceVersion"`
	SourceRevisionID gen.Identifier `json:"sourceRevisionId"`
	ReferenceID      gen.Identifier `json:"referenceId"`
	AssetID          gen.Identifier `json:"assetId"`
	AssetVersion     gen.Revision   `json:"assetVersion"`
	AssetSHA256      gen.Hash       `json:"assetSha256"`
}

// ListResourceReferences 从同一活动 epoch 的 COMMITTED 历史生成完整引用页。
// 来源标识复用首页持久 pin 的规则，媒体只需消费当前页并在分页未完成时继续读取。
func ListResourceReferences(ctx context.Context, op platform.OperationContext, input ListResourceReferencesInput) (_ ListResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeResourceReferenceRead(op))
	limit := input.Page.Limit
	if limit == 0 {
		limit = 20
	}
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	key := try.Value(store.historyCursorKey())

	store.configMu.Lock()
	defer store.configMu.Unlock()
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开资源引用事务失败")
	defer tx.Rollback()

	siteID, watermark, currentRevisionID, err := store.readConfigWatermark(ctx, op, tx)
	try.Check(err)
	try.RejectIf(op.Actor.SiteID != siteID, platform.CodeForbidden, false, "资源引用站点与受信主体不一致")
	if _, _, err := store.readConfigAtWatermark(ctx, op, tx, siteID, watermark, currentRevisionID); err != nil {
		return ListResourceReferencesResult{}, err
	}

	revisions, err := store.listCommittedRevisions(siteID, op.DataEpoch)
	try.Check(err)
	references := make([]gen.AssetReference, 0)
	for _, historical := range revisions {
		try.RejectIf(historical.ConfigRevision > watermark, platform.CodeIntegrityError, false, "资源引用历史超过当前水位")
		try.RejectIf(historical.ConfigRevision == watermark && historical.RevisionId != currentRevisionID, platform.CodeIntegrityError, false, "资源引用当前修订存在歧义")
		config, record, _ := try.Triple(store.readIndexedConfig(ctx, tx, historical.RevisionId))
		try.RejectIf(record.RevisionID != historical.RevisionId || record.Object.Version != historical.ConfigRevision || record.DataEpoch != op.DataEpoch, platform.CodeIntegrityError, false, "资源引用历史与配置索引不一致")
		kind := gen.AssetReferenceKind("history")
		if record.RevisionID == currentRevisionID {
			kind = gen.AssetReferenceKind("current")
		}
		homeRefs, _ := try.Pair(homeReferenceMaterial(config, record.RevisionID))
		brandingRefs, _ := try.Pair(brandingReferenceMaterial(config, record.RevisionID))
		for _, reference := range append(homeRefs, brandingRefs...) {
			references = append(references, gen.AssetReference{
				SourceService:    gen.AssetReferenceSourceService(reference.SourceService),
				SourceObjectId:   gen.Identifier(reference.SourceObjectID),
				SourceRevisionId: gen.Identifier(reference.SourceRevisionID),
				SourceVersion:    gen.Revision(reference.SourceVersion),
				ReferenceId:      gen.Identifier(reference.ReferenceID),
				Asset:            reference.Asset,
				Kind:             kind,
				Confirmed:        true,
				ExpiresAt:        nil,
			})
		}
	}
	sort.Slice(references, func(i, j int) bool {
		left, right := references[i], references[j]
		if left.SourceVersion != right.SourceVersion {
			return left.SourceVersion > right.SourceVersion
		}
		if left.SourceRevisionId != right.SourceRevisionId {
			return left.SourceRevisionId > right.SourceRevisionId
		}
		if left.ReferenceId != right.ReferenceId {
			return left.ReferenceId < right.ReferenceId
		}
		if left.Asset.AssetId != right.Asset.AssetId {
			return left.Asset.AssetId < right.Asset.AssetId
		}
		if left.Asset.Version != right.Asset.Version {
			return left.Asset.Version < right.Asset.Version
		}
		return left.Asset.Sha256 < right.Asset.Sha256
	})
	if input.AssetID != nil {
		references = slices.DeleteFunc(references, func(reference gen.AssetReference) bool {
			return reference.Asset.AssetId != *input.AssetID
		})
	}
	positionOf := func(reference gen.AssetReference) ResourceReferencePosition {
		return ResourceReferencePosition{
			SourceVersion:    reference.SourceVersion,
			SourceRevisionID: reference.SourceRevisionId,
			ReferenceID:      reference.ReferenceId,
			AssetID:          reference.Asset.AssetId,
			AssetVersion:     reference.Asset.Version,
			AssetSHA256:      reference.Asset.Sha256,
		}
	}

	filter := ""
	if input.AssetID != nil {
		filter = string(*input.AssetID)
	}
	binding, err := platform.CanonicalJSON(struct {
		Caller    string `json:"caller"`
		Actor     string `json:"actor"`
		SiteID    string `json:"siteId"`
		DataEpoch string `json:"dataEpoch"`
		AssetID   string `json:"assetId"`
		Limit     int    `json:"limit"`
	}{op.CallerService, op.Actor.SubjectID, siteID, op.DataEpoch, filter, limit})
	try.Check(err)
	cursorScope := "site-config.resource-references.v1:" + string(platform.HashBytes(binding))
	offset := 0
	if input.Page.Cursor != "" {
		raw := try.Value(serviceauth.VerifyCursor(key, cursorScope, input.Page.Cursor))
		var cursor ResourceReferenceCursor
		try.RejectIf(decodeConfigJSON(raw, &cursor) != nil, platform.CodeValidation, false, "资源引用游标载荷不合法")
		try.RejectIf(cursor.Watermark < 1, platform.CodeValidation, false, "资源引用游标水位不合法")
		try.RejectIf(cursor.Watermark != watermark, platform.CodeVersionMismatch, false, "资源引用游标水位已变化")
		position := cursor.After
		try.RejectIf(position.SourceVersion < 1 ||
			!platform.ValidIdentifier(string(position.SourceRevisionID)) ||
			!platform.ValidIdentifier(string(position.ReferenceID)) ||
			!platform.ValidIdentifier(string(position.AssetID)) ||
			position.AssetVersion < 1 || !platform.ValidHash(position.AssetSHA256), platform.CodeValidation, false, "资源引用游标载荷不合法")
		found := -1
		for i, reference := range references {
			if positionOf(reference) == position {
				found = i
				break
			}
		}
		try.RejectIf(found < 0, platform.CodeVersionMismatch, false, "资源引用游标位置已失效")
		offset = found + 1
	}
	end := offset + limit
	if end > len(references) {
		end = len(references)
	}
	page := append([]gen.AssetReference(nil), references[offset:end]...)
	if page == nil {
		page = []gen.AssetReference{}
	}
	pageInfo := gen.PageInfo{HasMore: end < len(references)}
	if pageInfo.HasMore {
		next, err := json.Marshal(ResourceReferenceCursor{Watermark: watermark, After: positionOf(references[end-1])})
		try.RejectIf(err != nil, platform.CodeInternal, false, "资源引用游标无法编码")
		token, err := serviceauth.SignCursor(key, cursorScope, next)
		try.Check(err)
		pageInfo.NextCursor = &token
	}
	return ListResourceReferencesResult{References: page, Watermark: watermark, PageInfo: pageInfo}, nil
}

func authorizeResourceReferenceRead(op platform.OperationContext) error {
	if op.Actor.Kind == "service" {
		if slices.Contains([]string{"media"}, op.CallerService) && op.Actor.SiteID != "" && op.Actor.SiteID != "system" {
			return nil
		}
	} else if op.Actor.Kind == "admin" && op.Actor.SessionID != "" && op.Actor.SiteID != "" && op.Actor.SubjectID != "" &&
		(slices.Contains(op.Actor.Grants, "site.manage") || slices.Contains(op.Actor.Grants, "superadmin")) {
		return nil
	}
	return platform.NewError(platform.CodeForbidden, false, "没有读取站点资源引用的权限")
}
