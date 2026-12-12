package media

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

type AcquireResourceReferencesInput = gen.AcquireResourceReferencesInput
type AcquireResourceReferencesResult = gen.AcquireResourceReferencesResult

// AcquireResourceReferences 将完整源材料与原 pin 同事务绑定；空集合也保护来源。
func AcquireResourceReferences(ctx context.Context, op OperationContext, input AcquireResourceReferencesInput) (_ AcquireResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	try.Check(validateReferenceSource(op))
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体引用存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "引用预留不属于已打开数据代次")
	canonical, bindingHash, assets := try.Triple(canonicalReferenceInput(op, input))
	releaseSource := s.lockReferenceKey("source\x00" + op.CallerService + "\x00" + op.DataEpoch + "\x00" + input.SourceOperationId)
	defer releaseSource()
	result, found, err := s.readReferenceSource(ctx, s.db, op, canonical, bindingHash)
	if err != nil || found {
		return result, err
	}
	locked, plans, err := s.referenceCleanupAssets(ctx, op, input.SiteId, assets, assets)
	try.Check(err)
	releaseAssets := s.lockReferenceAssets(locked)
	defer releaseAssets()
	return s.acquireReferencePin(ctx, op, canonical, bindingHash, assets, locked, plans)
}

func validateReferenceSource(op OperationContext) error {
	if (op.CallerService != "content" && op.CallerService != "site-config") || op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService {
		return platform.NewError(platform.CodeForbidden, false, "引用协议仅接受对应来源纯服务")
	}
	return nil
}

func canonicalReferenceInput(op OperationContext, input AcquireResourceReferencesInput) (AcquireResourceReferencesInput, Hash, []gen.AssetVersionRef, error) {
	input.References = append(make([]gen.AssetReference, 0, len(input.References)), input.References...)
	slices.SortFunc(input.References, func(a, b gen.AssetReference) int {
		if c := cmp.Compare(a.ReferenceId, b.ReferenceId); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Asset.AssetId, b.Asset.AssetId); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Asset.Version, b.Asset.Version); c != 0 {
			return c
		}
		return cmp.Compare(a.Asset.Sha256, b.Asset.Sha256)
	})
	assetsByID := make(map[string]gen.AssetVersionRef)
	for i, ref := range input.References {
		if string(ref.SourceService) != op.CallerService || ref.SourceObjectId != input.SourceObjectId || ref.SourceRevisionId != input.SourceRevisionId || ref.SourceVersion != input.SourceVersion || ref.Kind != gen.PendingPin || ref.Confirmed || ref.ExpiresAt != nil {
			return input, "", nil, platform.NewError(platform.CodeIntegrityError, false, "引用项与完整来源或预提交状态不符")
		}
		if i > 0 {
			previous := input.References[i-1]
			if previous.ReferenceId == ref.ReferenceId && previous.Asset.AssetId == ref.Asset.AssetId && previous.Asset.Version == ref.Asset.Version {
				return input, "", nil, platform.NewError(platform.CodeIntegrityError, false, "同一来源引用重复或材料冲突")
			}
		}
		if previous, found := assetsByID[ref.Asset.AssetId]; found && previous != ref.Asset {
			return input, "", nil, platform.NewError(platform.CodeIntegrityError, false, "同一资源的不可变引用材料冲突")
		}
		assetsByID[ref.Asset.AssetId] = ref.Asset
	}
	referenceBytes, err := platform.CanonicalJSON(input.References)
	if err != nil {
		return input, "", nil, err
	}
	if platform.HashBytes(referenceBytes) != input.ReferenceDigest {
		return input, "", nil, platform.NewError(platform.CodeIntegrityError, false, "完整引用集合摘要不符")
	}
	bindingHash, err := referenceBindingHash(op, input)
	if err != nil {
		return input, "", nil, err
	}
	assets := make([]gen.AssetVersionRef, 0, len(assetsByID))
	for _, asset := range assetsByID {
		assets = append(assets, asset)
	}
	slices.SortFunc(assets, func(a, b gen.AssetVersionRef) int { return cmp.Compare(a.AssetId, b.AssetId) })
	return input, bindingHash, assets, nil
}

func referenceBindingHash(op OperationContext, input AcquireResourceReferencesInput) (Hash, error) {
	raw, err := platform.CanonicalJSON(struct {
		SourceService string       `json:"sourceService"`
		DataEpoch     Identifier   `json:"dataEpoch"`
		SiteID        Identifier   `json:"siteId"`
		ObjectID      Identifier   `json:"sourceObjectId"`
		RevisionID    Identifier   `json:"sourceRevisionId"`
		OperationID   Identifier   `json:"sourceOperationId"`
		Version       gen.Revision `json:"sourceVersion"`
		Digest        Hash         `json:"referenceDigest"`
	}{op.CallerService, op.DataEpoch, input.SiteId, input.SourceObjectId, input.SourceRevisionId, input.SourceOperationId, input.SourceVersion, input.ReferenceDigest})
	if err != nil {
		return "", err
	}
	return platform.HashBytes(raw), nil
}

type ConfirmResourceReferencesInput = gen.ConfirmResourceReferencesInput
type ConfirmResourceReferencesResult = gen.ConfirmResourceReferencesResult
type ReleaseResourceReferencesInput = gen.ReleaseResourceReferencesInput
type ReleaseResourceReferencesResult = gen.ReleaseResourceReferencesResult

// ConfirmResourceReferences 先无锁核源COMMITTED，再提交本域完整引用集合。
func ConfirmResourceReferences(ctx context.Context, op OperationContext, input ConfirmResourceReferencesInput) (_ ConfirmResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	try.Check(validateReferenceSource(op))
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "引用存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "引用确认不属于活动代次")
	var sourceOperationID string
	err := s.db.QueryRowContext(ctx, `SELECT source_operation_id FROM reference_sources WHERE source_service=? AND data_epoch=? AND pin_id=?`, op.CallerService, op.DataEpoch, input.PinId).Scan(&sourceOperationID)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "来源pin不存在")
	try.Detail(err, mapMediaDBError, "读取pin来源失败")
	record, found, err := s.readReferenceRecord(ctx, s.db, op, sourceOperationID)
	try.Check(err)
	try.RejectIf(!found || record.PinID != input.PinId || record.Material.SourceRevisionId != input.SourceRevisionId || record.Material.SourceVersion != input.SourceVersion, platform.CodeConflict, false, "确认pin与原来源修订或水位不符")
	if record.State == "confirmed" {
		try.Check(readReferenceResolution(ctx, s.db, op, record, "confirm"))
		return ConfirmResourceReferencesResult{Confirmed: true}, nil
	}
	decision, err := s.readReferenceDecision(ctx, op, record.Material)
	try.Check(err)
	try.RejectIf(string(decision.State) != "committed", platform.CodeDependencyUnavailable, true, "来源尚无可确认COMMITTED决定，保留pin")
	try.RejectIf(record.State == "sealed", platform.CodeIntegrityError, false, "已封存来源与COMMITTED决定矛盾")
	work, cancel, err := s.mediaWriteContext(ctx, op)
	try.Check(err)
	defer cancel()
	return s.confirmReferencePin(work, op, record)
}

// ReleaseResourceReferences 仅凭完整、明确的源终止决定封存；无pin也要持久化。
func ReleaseResourceReferences(ctx context.Context, op OperationContext, input ReleaseResourceReferencesInput) (_ ReleaseResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	try.Check(validateReferenceSource(op))
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "引用存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "引用释放不属于活动代次")
	material := AcquireResourceReferencesInput{SiteId: input.SiteId, SourceObjectId: input.SourceObjectId, SourceRevisionId: input.SourceRevisionId, SourceVersion: input.SourceVersion, SourceOperationId: input.SourceOperationId, ReferenceDigest: input.ReferenceDigest}
	bindingHash := try.Value(referenceBindingHash(op, material))
	record, found := try.Pair(s.readReferenceRecord(ctx, s.db, op, input.SourceOperationId))
	try.RejectIf(found && record.BindingHash != bindingHash, platform.CodeConflict, false, "释放来源已绑定其他完整材料")
	try.RejectIf(input.PinId != nil && (!found || record.PinID != *input.PinId), platform.CodeConflict, false, "已知pin不属于完整来源")
	try.RejectIf(found && record.State == "confirmed", platform.CodeConflict, false, "已确认引用不能释放")
	if found && record.State == "sealed" {
		try.RejectIf(record.Reason != string(input.Reason), platform.CodeConflict, false, "来源已绑定其他终止原因")
		try.Check(readReferenceResolution(ctx, s.db, op, record, "release"))
		return ReleaseResourceReferencesResult{Released: true}, nil
	}
	decision := try.Value(s.readReferenceDecision(ctx, op, material))
	try.RejectIf(string(decision.State) == "committed", platform.CodeConflict, false, "已提交来源不得释放")
	expectedState := "aborted"
	if input.Reason == gen.SourceRejected {
		expectedState = "rejected"
	}
	try.RejectIf(string(decision.State) != expectedState, platform.CodeDependencyUnavailable, true, "来源尚无匹配的明确终止决定，保留pin")
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	return s.releaseReferencePin(work, op, input, material, bindingHash)
}

type ReadAssetReferencesInput struct {
	AssetId Identifier `json:"assetId"`
}
type ReadAssetReferencesResult = gen.ReadAssetReferencesResult

// ReadAssetReferences 只把两个权威源的完整同水位快照和真实本地pending保护合并。
func ReadAssetReferences(ctx context.Context, op OperationContext, input ReadAssetReferencesInput) (_ ReadAssetReferencesResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, false))
	asset, _, generation := try.Triple(s.readCleanupAsset(ctx, s.db, op.Actor.SiteID, input.AssetId))
	content, contentWatermark := try.Pair(s.readSourceReferences(ctx, op, asset.Ref, "content"))
	config, configWatermark := try.Pair(s.readSourceReferences(ctx, op, asset.Ref, "site-config"))
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	try.Detail(err, mapMediaDBError, "开始引用快照读取失败")
	defer tx.Rollback()
	current, _, actualGeneration, err := s.readCleanupAsset(ctx, tx, op.Actor.SiteID, input.AssetId)
	try.Check(err)
	try.RejectIf(current.Ref != asset.Ref || actualGeneration != generation, platform.CodeVersionMismatch, false, "回源期间资源引用水位改变")
	pending, err := s.pendingAssetReferences(ctx, tx, op, asset.Ref)
	try.Check(err)
	snapshot := gen.ReferenceSnapshot{AssetId: input.AssetId, CurrentReferences: []gen.AssetReference{}, HistoryReferences: []gen.AssetReference{}, ReferenceGeneration: generation}
	// 水位仅为本次完整权威读取的证明，不能作为未来删除时跳过回源的授权。
	snapshot.SourceWatermarks = append(snapshot.SourceWatermarks, struct {
		Complete      bool         `json:"complete"`
		SourceService string       `json:"sourceService"`
		Watermark     gen.Revision `json:"watermark"`
	}{true, "content", contentWatermark}, struct {
		Complete      bool         `json:"complete"`
		SourceService string       `json:"sourceService"`
		Watermark     gen.Revision `json:"watermark"`
	}{true, "site-config", configWatermark})
	// 远端pending只证明源操作未决；本地pin补充展示期限，二者均持续保护。
	merged := make(map[string]gen.AssetReference)
	for _, ref := range append(append(content, config...), pending...) {
		key := string(ref.SourceService) + "\x00" + ref.SourceObjectId + "\x00" + ref.SourceRevisionId + "\x00" + strconv.Itoa(ref.SourceVersion) + "\x00" + ref.ReferenceId + "\x00" + string(ref.Kind)
		if previous, found := merged[key]; found {
			before, current := previous, ref
			pendingPair := ref.Kind == gen.PendingPin && !ref.Confirmed && !previous.Confirmed
			if pendingPair {
				before.ExpiresAt, current.ExpiresAt = nil, nil
			}
			a := try.Value(platform.CanonicalJSON(before))
			b := try.Value(platform.CanonicalJSON(current))
			try.RejectIf(string(a) != string(b), platform.CodeIntegrityError, false, "同一引用身份存在冲突材料")
			if pendingPair {
				if previous.ExpiresAt == nil || ref.ExpiresAt == nil {
					ref.ExpiresAt = nil
				} else if previous.ExpiresAt.After(*ref.ExpiresAt) {
					ref.ExpiresAt = previous.ExpiresAt
				}
				merged[key] = ref
			}
			continue
		}
		merged[key] = ref
	}
	for _, ref := range merged {
		if ref.Kind == gen.History {
			snapshot.HistoryReferences = append(snapshot.HistoryReferences, ref)
		} else {
			snapshot.CurrentReferences = append(snapshot.CurrentReferences, ref)
		}
	}
	for _, refs := range [][]gen.AssetReference{snapshot.CurrentReferences, snapshot.HistoryReferences} {
		slices.SortFunc(refs, func(a, b gen.AssetReference) int {
			x, _ := platform.CanonicalJSON(a)
			y, _ := platform.CanonicalJSON(b)
			return strings.Compare(string(x), string(y))
		})
	}
	raw, err := platform.CanonicalJSON(snapshot)
	try.Check(err)
	try.RejectIf(s.validateSnapshot(raw) != nil, platform.CodeDependencyUnavailable, true, "完整引用快照超出登记预算")
	return ReadAssetReferencesResult{Snapshot: snapshot}, nil
}

// readSourceReferences 使用生产方唯一schema验证后才解码本域投影；不依赖裁剪后的生成DTO。
func (s *localBlobStore) readSourceReferences(ctx context.Context, op OperationContext, asset gen.AssetVersionRef, source string) (_ []gen.AssetReference, _ gen.Revision, caught error) {
	defer try.Return(&caught)
	try.RejectIf(s.contentDecisions == nil || s.configDecisions == nil || s.validateContentPage == nil || s.validateConfigPage == nil, platform.CodeDependencyUnavailable, true, "完整引用源客户端未装配")
	readOp := op
	readOp.CallerService = "media"
	readOp.Actor = platform.AuthContext{Kind: "service", SubjectID: "media", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline}
	readCtx := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), readOp)
	result := []gen.AssetReference{}
	cursor := ""
	seen := make(map[string]bool)
	watermark := -1
	rowCount := 0
	for {
		query := url.Values{"assetId": {asset.AssetId}, "limit": {"100"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var raw json.RawMessage
		var err error
		validate := s.validateContentPage
		if source == "content" {
			raw, err = s.contentDecisions.ListResourceReferences(readCtx, query)
		} else {
			validate = s.validateConfigPage
			raw, err = s.configDecisions.ListResourceReferences(readCtx, query)
		}
		try.Check(err)
		var page struct {
			References []json.RawMessage `json:"references"`
			Watermark  gen.Revision      `json:"watermark"`
			PageInfo   gen.PageInfo      `json:"pageInfo"`
		}
		try.RejectIf(validate(raw) != nil || json.Unmarshal(raw, &page) != nil, platform.CodeIntegrityError, false, "引用源分页不符合唯一schema")
		if watermark < 0 {
			watermark = page.Watermark
		} else if watermark != page.Watermark {
			return nil, 0, platform.NewError(platform.CodeDependencyUnavailable, true, "引用源分页水位变化，不能认定完整")
		}
		rowCount += len(page.References)
		try.RejectIf(rowCount > 20000, platform.CodeDependencyUnavailable, true, "引用源分页总量超出登记扫描预算")
		for _, rawRef := range page.References {
			var ref gen.AssetReference
			if source == "content" {
				var item struct {
					SourceService    string              `json:"sourceService"`
					DocumentId       Identifier          `json:"documentId"`
					SourceRevisionId Identifier          `json:"sourceRevisionId"`
					SourceVersion    gen.Revision        `json:"sourceVersion"`
					Kind             string              `json:"kind"`
					BlockId          Identifier          `json:"blockId"`
					Asset            gen.AssetVersionRef `json:"asset"`
					Retained         bool                `json:"retained"`
				}
				try.RejectIf(json.Unmarshal(rawRef, &item) != nil || item.SourceService != source || item.Asset != asset, platform.CodeIntegrityError, false, "文档引用源或不可变资产不匹配")
				try.RejectIf(item.Kind == "pending_pin" && !item.Retained, platform.CodeIntegrityError, false, "待提交引用必须保留保护")
				if !item.Retained {
					continue
				}
				ref = gen.AssetReference{SourceService: gen.AssetReferenceSourceService(source), SourceObjectId: item.DocumentId, SourceRevisionId: item.SourceRevisionId, SourceVersion: item.SourceVersion, ReferenceId: item.BlockId, Asset: item.Asset, Kind: gen.Current, Confirmed: true}
				switch item.Kind {
				case "current_draft", "current_published":
				case "history":
					ref.Kind = gen.History
				case "pending_pin":
					ref.Kind = gen.PendingPin
					ref.Confirmed = false
				default:
					return nil, 0, platform.NewError(platform.CodeIntegrityError, false, "文档引用源kind未登记")
				}
			} else if json.Unmarshal(rawRef, &ref) != nil || string(ref.SourceService) != source || ref.Asset != asset || !ref.Confirmed || ref.ExpiresAt != nil || (ref.Kind != gen.Current && ref.Kind != gen.History) {
				return nil, 0, platform.NewError(platform.CodeIntegrityError, false, "配置引用来源、终局或资产不匹配")
			}
			result = append(result, ref)
			try.RejectIf(len(result) > 20000, platform.CodeDependencyUnavailable, true, "引用源完整集合超出登记预算")
		}
		if !page.PageInfo.HasMore {
			try.RejectIf(page.PageInfo.NextCursor != nil && *page.PageInfo.NextCursor != "", platform.CodeIntegrityError, false, "引用末页仍声明下一游标")
			break
		}
		try.RejectIf(len(page.References) == 0 || page.PageInfo.NextCursor == nil || *page.PageInfo.NextCursor == "" || seen[*page.PageInfo.NextCursor], platform.CodeDependencyUnavailable, true, "引用源分页未完整或游标未前进")
		cursor = *page.PageInfo.NextCursor
		seen[cursor] = true
	}
	return result, watermark, nil
}

func (s *localBlobStore) pendingAssetReferences(ctx context.Context, q sqlExecer, op OperationContext, asset gen.AssetVersionRef) (_ []gen.AssetReference, caught error) {
	defer try.Return(&caught)
	rows, err := q.QueryContext(ctx, `SELECT s.source_service,s.source_operation_id FROM reference_sources s JOIN reference_pin_assets p ON p.pin_id=s.pin_id WHERE p.asset_id=? AND s.data_epoch=? AND s.site_id=? AND s.state='pending' ORDER BY s.source_service,s.source_operation_id`, asset.AssetId, op.DataEpoch, op.Actor.SiteID)
	try.Detail(err, mapMediaDBError, "读取待提交引用保护失败")
	type sourceKey struct{ service, operation string }
	keys := []sourceKey{}
	for rows.Next() {
		var key sourceKey
		if err := rows.Scan(&key.service, &key.operation); err != nil {
			rows.Close()
			return nil, mapMediaDBError(err, "读取待提交来源失败")
		}
		keys = append(keys, key)
	}
	err = rows.Err()
	rows.Close()
	try.Detail(err, mapMediaDBError, "遍历待提交来源失败")
	result := []gen.AssetReference{}
	for _, key := range keys {
		sourceOp := op
		sourceOp.CallerService = key.service
		record, found := try.Pair(s.readReferenceRecord(ctx, q, sourceOp, key.operation))
		try.RejectIf(!found || record.State != "pending" || record.Input == nil, platform.CodeIntegrityError, false, "待提交保护缺完整来源")
		original, _ := try.Pair(s.readReferenceSource(ctx, q, sourceOp, *record.Input, record.BindingHash))
		for _, ref := range record.Input.References {
			if ref.Asset.AssetId == asset.AssetId {
				try.RejectIf(ref.Asset != asset, platform.CodeIntegrityError, false, "待提交保护不可变资产不匹配")
				expires := original.Pin.ExpiresAt
				ref.ExpiresAt = &expires
				result = append(result, ref)
			}
		}
	}
	return result, nil
}

// ReferenceSourceDecision 仅是公共唯一schema的本域解码投影；读取前严格验证原JSON。
type ReferenceSourceDecision struct {
	State             string       `json:"state"`
	SiteId            Identifier   `json:"siteId"`
	SourceOperationId Identifier   `json:"sourceOperationId"`
	SourceObjectId    Identifier   `json:"sourceObjectId"`
	SourceRevisionId  Identifier   `json:"sourceRevisionId"`
	SourceVersion     gen.Revision `json:"sourceVersion"`
	ReferenceDigest   Hash         `json:"referenceDigest"`
	DataEpoch         Identifier   `json:"dataEpoch"`
}

// InstallReferenceDecisionClients 只在构造期装配固定生成客户端。
func InstallReferenceDecisionClients(content *gen.ContentClient, config *gen.SiteConfigClient) error {
	s, ok := currentBlobStore().(*localBlobStore)
	if !ok || content == nil || config == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "引用源决定客户端未完整装配")
	}
	s.contentDecisions = content
	s.configDecisions = config
	return nil
}

func (s *localBlobStore) readReferenceDecision(ctx context.Context, op OperationContext, material AcquireResourceReferencesInput) (_ ReferenceSourceDecision, caught error) {
	defer try.Return(&caught)
	try.RejectIf(s.contentDecisions == nil || s.configDecisions == nil || s.validateDecision == nil, platform.CodeDependencyUnavailable, true, "引用源决定读取未装配")
	source := op.CallerService
	readOp := op
	readOp.CallerService = "media"
	readOp.Actor = platform.AuthContext{Kind: "service", SubjectID: "media", SiteID: material.SiteId, ExpiresAt: op.Deadline}
	readCtx := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), readOp)
	var raw json.RawMessage
	var err error
	if source == "content" {
		raw, err = s.contentDecisions.ReadReferenceDecision(readCtx, material.SourceOperationId)
	} else {
		raw, err = s.configDecisions.ReadHomeReferenceDecision(readCtx, material.SourceOperationId)
	}
	if err != nil {
		var failure *platform.Error
		try.RejectIf(errors.As(err, &failure) && failure.Code == platform.CodeNotFound, platform.CodeDependencyUnavailable, true, "引用源决定尚不可确认")
		return ReferenceSourceDecision{}, err
	}
	var decision ReferenceSourceDecision
	if s.validateDecision(raw) != nil || json.Unmarshal(raw, &decision) != nil {
		return decision, platform.NewError(platform.CodeIntegrityError, false, "引用源决定不符合公共schema")
	}
	if decision.DataEpoch != op.DataEpoch {
		return decision, platform.NewError(platform.CodeVersionMismatch, false, "引用源决定不属于当前活动代次")
	}
	if decision.SiteId != material.SiteId || decision.SourceOperationId != material.SourceOperationId || decision.SourceObjectId != material.SourceObjectId || decision.SourceRevisionId != material.SourceRevisionId || decision.SourceVersion != material.SourceVersion || decision.ReferenceDigest != material.ReferenceDigest {
		return decision, platform.NewError(platform.CodeIntegrityError, false, "引用源决定与完整预留材料不符")
	}
	return decision, nil
}
