package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

type referenceLock struct {
	mu    sync.Mutex
	users int
}

func (s *localBlobStore) lockReferenceKey(key string) func() {
	s.referenceLocksMu.Lock()
	if s.referenceLocks == nil {
		s.referenceLocks = make(map[string]*referenceLock)
	}
	entry := s.referenceLocks[key]
	if entry == nil {
		entry = &referenceLock{}
		s.referenceLocks[key] = entry
	}
	entry.users++
	s.referenceLocksMu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.referenceLocksMu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(s.referenceLocks, key)
		}
		s.referenceLocksMu.Unlock()
	}
}

func (s *localBlobStore) lockReferenceAssets(assets []gen.AssetVersionRef) func() {
	releases := make([]func(), 0, len(assets))
	for _, asset := range assets {
		releases = append(releases, s.lockReferenceKey("asset\x00"+asset.AssetId))
	}
	return func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
}

func (s *localBlobStore) readReferenceSource(ctx context.Context, q sqlExecer, op OperationContext, input AcquireResourceReferencesInput, bindingHash Hash) (AcquireResourceReferencesResult, bool, error) {
	var site, object, revision, digest, storedBinding, state string
	var version int
	var rawInput, rawResult, pinID, expires, rawHash sql.NullString
	var createdAt string
	err := q.QueryRowContext(ctx, `SELECT site_id,source_object_id,source_revision_id,source_version,reference_digest,binding_hash,state,CASE WHEN length(CAST(input_json AS BLOB))<=16777216 THEN input_json ELSE NULL END,pin_id,expires_at,CASE WHEN length(CAST(result_json AS BLOB))<=16777216 THEN result_json ELSE NULL END,result_hash,created_at FROM reference_sources WHERE source_service=? AND data_epoch=? AND source_operation_id=?`, op.CallerService, op.DataEpoch, input.SourceOperationId).Scan(&site, &object, &revision, &version, &digest, &storedBinding, &state, &rawInput, &pinID, &expires, &rawResult, &rawHash, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AcquireResourceReferencesResult{}, false, nil
	}
	if err != nil {
		return AcquireResourceReferencesResult{}, false, mapMediaDBError(err, "读取引用来源绑定失败")
	}
	if site != input.SiteId || object != input.SourceObjectId || revision != input.SourceRevisionId || version != input.SourceVersion || digest != input.ReferenceDigest || storedBinding != bindingHash {
		return AcquireResourceReferencesResult{}, true, platform.NewError(platform.CodeConflict, false, "来源操作已经绑定其他完整材料")
	}
	if state == "sealed" {
		return AcquireResourceReferencesResult{}, true, platform.NewError(platform.CodeConflict, false, "来源已明确终止封存")
	}
	expectedInput, err := platform.CanonicalJSON(input)
	if err != nil {
		return AcquireResourceReferencesResult{}, true, err
	}
	var result AcquireResourceReferencesResult
	if (state != "pending" && state != "confirmed") || !rawInput.Valid || rawInput.String != string(expectedInput) || !pinID.Valid || !expires.Valid || !rawResult.Valid || !rawHash.Valid || platform.HashBytes([]byte(rawResult.String)) != rawHash.String || s.validatePin == nil || s.validatePin(json.RawMessage(rawResult.String)) != nil || json.Unmarshal([]byte(rawResult.String), &result) != nil || result.Pin.PinId != pinID.String || result.Pin.ExpiresAt.UTC().Format(time.RFC3339Nano) != expires.String {
		return result, true, platform.NewError(platform.CodeIntegrityError, false, "引用原回执或来源材料损坏")
	}
	created, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil || result.Pin.ExpiresAt.Before(created.Add(24*time.Hour)) {
		return result, true, platform.NewError(platform.CodeIntegrityError, false, "原pin期限不足保护窗口")
	}
	_, _, assets, err := canonicalReferenceInput(op, input)
	if err != nil {
		return result, true, err
	}
	if !slices.Equal(result.Pin.Assets, assets) {
		return result, true, platform.NewError(platform.CodeIntegrityError, false, "引用原pin资产集合与来源不符")
	}
	var count, maximumFence int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(deletion_fence),0) FROM reference_pin_assets WHERE pin_id=?`, result.Pin.PinId).Scan(&count, &maximumFence); err != nil {
		return result, true, mapMediaDBError(err, "读取原pin对象保护失败")
	}
	if count != len(assets) || maximumFence != result.Pin.DeletionFence {
		return result, true, platform.NewError(platform.CodeIntegrityError, false, "原pin对象保护不完整")
	}
	for _, asset := range assets {
		var fence int
		err := q.QueryRowContext(ctx, `SELECT deletion_fence FROM reference_pin_assets WHERE pin_id=? AND asset_id=?`, result.Pin.PinId, asset.AssetId).Scan(&fence)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && fence <= 0) {
			return result, true, platform.NewError(platform.CodeIntegrityError, false, "原pin缺逐资产保护")
		}
		if err != nil {
			return result, true, mapMediaDBError(err, "读取原pin逐资产保护失败")
		}
	}
	return result, true, nil
}

func (s *localBlobStore) readReferenceAsset(ctx context.Context, q sqlExecer, siteID Identifier, expected gen.AssetVersionRef) (_ int, caught error) {
	defer try.Return(&caught)
	var site, sha, mediaType, state string
	var size int
	var raw sql.NullString
	var fence, generation sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT a.site_id,a.sha256,a.byte_size,a.media_type,a.state,CASE WHEN length(CAST(a.asset_json AS BLOB))<=16777216 THEN a.asset_json ELSE NULL END,r.deletion_fence,r.reference_generation FROM assets a LEFT JOIN reference_objects r ON r.asset_id=a.asset_id WHERE a.asset_id=?`, expected.AssetId).Scan(&site, &sha, &size, &mediaType, &state, &raw, &fence, &generation)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "被引用资源不存在")
	try.Detail(err, mapMediaDBError, "读取被引用资源失败")
	try.RejectIf(site != siteID, platform.CodeForbidden, false, "引用资源不属于来源站点")
	var asset gen.Asset
	try.RejectIf(!raw.Valid || s.validateAsset(json.RawMessage(raw.String)) != nil || json.Unmarshal([]byte(raw.String), &asset) != nil || asset.Ref.AssetId != expected.AssetId || asset.SiteId != site || asset.Ref.Sha256 != sha || asset.Ref.ByteSize != size || asset.Ref.MediaType != mediaType || string(asset.State) != state || !fence.Valid || fence.Int64 < 0 || !generation.Valid || generation.Int64 < 0, platform.CodeIntegrityError, false, "引用资源元数据或删除fence损坏")
	try.RejectIf(fence.Int64 == math.MaxInt64 || generation.Int64 == math.MaxInt64, platform.CodeLocked, false, "资源删除fence或引用generation已耗尽")
	try.RejectIf(asset.State != gen.AssetStateReady, platform.CodeLocked, false, "资源尚非ready或已经进入删除保护")
	try.RejectIf(asset.Ref != expected, platform.CodeIntegrityError, false, "引用资源版本、哈希或安全元数据不符")
	return int(fence.Int64), nil
}

func (s *localBlobStore) acquireReferencePin(ctx context.Context, op OperationContext, input AcquireResourceReferencesInput, bindingHash Hash, assets, locked []gen.AssetVersionRef, plans []Identifier) (_ AcquireResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	s.mu.Lock()
	defer s.mu.Unlock()
	original, found, err := s.readReferenceSource(ctx, s.db, op, input, bindingHash)
	if err != nil || found {
		return original, err
	}
	work, cancel, err := s.mediaWriteContext(ctx, op)
	try.Check(err)
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始引用预留事务失败")
	defer tx.Rollback()
	original, found, err = s.readReferenceSource(work, tx, op, input, bindingHash)
	if err != nil || found {
		return original, err
	}
	try.Check(s.cancelReferenceCleanupPlans(work, tx, op, input.SiteId, assets, locked, plans))
	fences := make([]int, len(assets))
	maximumFence := 0
	for i, asset := range assets {
		fence := try.Value(s.readReferenceAsset(work, tx, input.SiteId, asset))
		changed, err := tx.ExecContext(work, `UPDATE reference_objects SET deletion_fence=deletion_fence+1,reference_generation=reference_generation+1 WHERE asset_id=? AND deletion_fence=? AND reference_generation<9223372036854775807`, asset.AssetId, fence)
		try.Detail(err, mapMediaDBError, "更新引用保护fence失败")
		count, err := changed.RowsAffected()
		try.RejectIf(err != nil || count != 1, platform.CodeLocked, false, "引用保护fence发生竞争或generation耗尽")
		fences[i] = fence + 1
		maximumFence = max(maximumFence, fences[i])
	}
	now := time.Now().UTC()
	result := AcquireResourceReferencesResult{Pin: gen.ReferencePin{PinId: platform.NewIdentifier(), Assets: assets, ExpiresAt: now.Add(24 * time.Hour), DeletionFence: maximumFence}}
	inputRaw, err := platform.CanonicalJSON(input)
	try.Check(err)
	resultRaw, err := platform.CanonicalJSON(result)
	try.Check(err)
	_, err = tx.ExecContext(work, `INSERT INTO reference_sources(source_service,data_epoch,source_operation_id,site_id,source_object_id,source_revision_id,source_version,reference_digest,binding_hash,input_json,state,pin_id,expires_at,result_json,result_hash,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,'pending',?,?,?,?,?)`, op.CallerService, op.DataEpoch, input.SourceOperationId, input.SiteId, input.SourceObjectId, input.SourceRevisionId, input.SourceVersion, input.ReferenceDigest, bindingHash, string(inputRaw), result.Pin.PinId, result.Pin.ExpiresAt.Format(time.RFC3339Nano), string(resultRaw), platform.HashBytes(resultRaw), now.Format(time.RFC3339Nano))
	try.Detail(err, mapMediaDBError, "保存完整引用来源及原pin失败")
	for i, asset := range assets {
		if _, err := tx.ExecContext(work, `INSERT INTO reference_pin_assets(pin_id,asset_id,deletion_fence) VALUES(?,?,?)`, result.Pin.PinId, asset.AssetId, fences[i]); err != nil {
			return AcquireResourceReferencesResult{}, mapMediaDBError(err, "保存逐资源pin保护失败")
		}
	}
	try.Detail(tx.Commit(), mapMediaDBError, "提交引用预留失败")
	return result, nil
}

// referenceRecord 只承载本域持久来源，不从远端payload推测pin存在性。
type referenceRecord struct {
	Material    AcquireResourceReferencesInput
	Input       *AcquireResourceReferencesInput
	BindingHash Hash
	State       string
	PinID       Identifier
	Reason      string
	Assets      []gen.AssetVersionRef
}

func (s *localBlobStore) readReferenceRecord(ctx context.Context, q sqlExecer, op OperationContext, sourceOperationID Identifier) (referenceRecord, bool, error) {
	record := referenceRecord{Material: AcquireResourceReferencesInput{SourceOperationId: sourceOperationID}, Assets: []gen.AssetVersionRef{}}
	var raw, pin, reason sql.NullString
	err := q.QueryRowContext(ctx, `SELECT site_id,source_object_id,source_revision_id,source_version,reference_digest,binding_hash,state,pin_id,sealed_reason,CASE WHEN length(CAST(input_json AS BLOB))<=16777216 THEN input_json ELSE NULL END FROM reference_sources WHERE source_service=? AND data_epoch=? AND source_operation_id=?`, op.CallerService, op.DataEpoch, sourceOperationID).Scan(&record.Material.SiteId, &record.Material.SourceObjectId, &record.Material.SourceRevisionId, &record.Material.SourceVersion, &record.Material.ReferenceDigest, &record.BindingHash, &record.State, &pin, &reason, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return record, false, nil
	}
	if err != nil {
		return record, false, mapMediaDBError(err, "读取持久引用来源失败")
	}
	expected, err := referenceBindingHash(op, record.Material)
	if err != nil {
		return record, true, err
	}
	if expected != record.BindingHash || (record.State != "pending" && record.State != "confirmed" && record.State != "sealed") {
		return record, true, platform.NewError(platform.CodeIntegrityError, false, "持久引用来源绑定损坏")
	}
	if pin.Valid {
		record.PinID = pin.String
	}
	if reason.Valid {
		record.Reason = reason.String
	}
	if record.State == "sealed" {
		if record.Reason != "source_aborted" && record.Reason != "source_rejected" {
			return record, true, platform.NewError(platform.CodeIntegrityError, false, "来源封存缺明确终止原因")
		}
	} else if reason.Valid || !pin.Valid || !raw.Valid {
		return record, true, platform.NewError(platform.CodeIntegrityError, false, "引用来源状态与pin材料不符")
	}
	if !pin.Valid {
		if raw.Valid || record.State != "sealed" {
			return record, true, platform.NewError(platform.CodeIntegrityError, false, "无pin来源未被完整封存")
		}
		return record, true, nil
	}
	var input AcquireResourceReferencesInput
	if !raw.Valid || s.validateReferenceInput == nil || s.validateReferenceInput(json.RawMessage(raw.String)) != nil || json.Unmarshal([]byte(raw.String), &input) != nil {
		return record, true, platform.NewError(platform.CodeIntegrityError, false, "持久引用完整输入损坏")
	}
	canonical, binding, assets, err := canonicalReferenceInput(op, input)
	if err != nil {
		return record, true, err
	}
	encoded, err := platform.CanonicalJSON(canonical)
	if err != nil {
		return record, true, err
	}
	if binding != record.BindingHash || string(encoded) != raw.String {
		return record, true, platform.NewError(platform.CodeIntegrityError, false, "持久引用输入与来源绑定不符")
	}
	record.Input = &canonical
	record.Assets = assets
	if record.State != "sealed" {
		original, found, err := s.readReferenceSource(ctx, q, op, canonical, binding)
		if err != nil {
			return record, true, err
		}
		if !found || original.Pin.PinId != record.PinID {
			return record, true, platform.NewError(platform.CodeIntegrityError, false, "持久来源与原pin回执不符")
		}
	}
	return record, true, nil
}

func readReferenceResolution(ctx context.Context, q sqlExecer, op OperationContext, record referenceRecord, kind string) (caught error) {
	defer try.Return(&caught)
	var raw, digest, resolved sql.NullString
	try.Detail(q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(resolution_json AS BLOB))<=1024 THEN resolution_json ELSE NULL END,resolution_hash,resolved_at FROM reference_sources WHERE source_service=? AND data_epoch=? AND source_operation_id=?`, op.CallerService, op.DataEpoch, record.Material.SourceOperationId).Scan(&raw, &digest, &resolved), mapMediaDBError, "读取引用终局原回执失败")
	expected := `{"confirmed":true}`
	if kind == "release" {
		expected = `{"released":true}`
	}
	try.RejectIf(!raw.Valid || raw.String != expected || !digest.Valid || platform.HashBytes([]byte(raw.String)) != digest.String || !resolved.Valid || (kind == "confirm" && record.State != "confirmed") || (kind == "release" && record.State != "sealed"), platform.CodeIntegrityError, false, "引用终局原回执缺失或损坏")
	if _, err := time.Parse(time.RFC3339Nano, resolved.String); err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "引用终局原回执时刻损坏")
	}
	return nil
}

func writeReferenceResolution(ctx context.Context, tx *sql.Tx, op OperationContext, record referenceRecord, kind string) (caught error) {
	defer try.Return(&caught)
	var value any = ConfirmResourceReferencesResult{Confirmed: true}
	state := "confirmed"
	if kind == "release" {
		value = ReleaseResourceReferencesResult{Released: true}
		state = "sealed"
	}
	raw := try.Value(platform.CanonicalJSON(value))
	changed, err := tx.ExecContext(ctx, `UPDATE reference_sources SET resolution_json=?,resolution_hash=?,resolved_at=? WHERE source_service=? AND data_epoch=? AND source_operation_id=? AND state=? AND resolution_json IS NULL AND resolution_hash IS NULL AND resolved_at IS NULL`, string(raw), platform.HashBytes(raw), platform.Now(), op.CallerService, op.DataEpoch, record.Material.SourceOperationId, state)
	try.Detail(err, mapMediaDBError, "写入引用终局原回执失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeIntegrityError, false, "引用终局原回执发生竞争或材料不完整")
	return nil
}

func (s *localBlobStore) referenceObjectAssets(ctx context.Context, op OperationContext, input AcquireResourceReferencesInput, assets []gen.AssetVersionRef) (_ []gen.AssetVersionRef, caught error) {
	defer try.Return(&caught)
	byID := make(map[string]gen.AssetVersionRef)
	for _, asset := range assets {
		byID[asset.AssetId] = asset
	}
	var operationID, revisionID, digest string
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT source_operation_id,source_revision_id,source_version,reference_digest FROM reference_heads WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=?`, op.CallerService, op.DataEpoch, input.SiteId, input.SourceObjectId).Scan(&operationID, &revisionID, &version, &digest)
	hasHead := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, mapMediaDBError(err, "读取旧当前引用水位失败")
	}
	var currentCount int
	try.Detail(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_entries e JOIN reference_sources s ON s.pin_id=e.pin_id WHERE s.source_service=? AND s.data_epoch=? AND s.site_id=? AND s.source_object_id=? AND e.kind='current'`, op.CallerService, op.DataEpoch, input.SiteId, input.SourceObjectId).Scan(&currentCount), mapMediaDBError, "读取旧当前引用完整性失败")
	if hasHead {
		head, found := try.Pair(s.readReferenceRecord(ctx, s.db, op, operationID))
		repairHeadEntries := false
		if found && head.State == "confirmed" && head.Input != nil && operationID == input.SourceOperationId {
			match := try.Value(referenceInputsEqual(*head.Input, input))
			repairHeadEntries = match
		}
		try.RejectIf(!found || head.State != "confirmed" || head.Input == nil || head.Material.SiteId != input.SiteId || head.Material.SourceObjectId != input.SourceObjectId || head.Material.SourceRevisionId != revisionID || head.Material.SourceVersion != version || head.Material.ReferenceDigest != digest || (!repairHeadEntries && currentCount != len(head.Input.References)), platform.CodeIntegrityError, false, "旧当前引用水位或完整集合损坏")
		try.Check(readReferenceResolution(ctx, s.db, op, head, "confirm"))
		if !repairHeadEntries {
			for _, ref := range head.Input.References {
				var kind string
				err := s.db.QueryRowContext(ctx, `SELECT kind FROM reference_entries WHERE pin_id=? AND reference_id=? AND asset_id=?`, head.PinID, ref.ReferenceId, ref.Asset.AssetId).Scan(&kind)
				try.RejectIf(errors.Is(err, sql.ErrNoRows) || (err == nil && kind != "current"), platform.CodeIntegrityError, false, "旧当前引用缺少完整原集合")
				try.Detail(err, mapMediaDBError, "读取旧当前引用项失败")
			}
		}
		for _, asset := range head.Assets {
			if _, found := byID[asset.AssetId]; !found {
				byID[asset.AssetId] = asset
			}
		}
	} else if currentCount != 0 {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "没有对象水位却存在当前引用")
	}
	result := make([]gen.AssetVersionRef, 0, len(byID))
	for _, asset := range byID {
		result = append(result, asset)
	}
	slices.SortFunc(result, func(a, b gen.AssetVersionRef) int { return strings.Compare(a.AssetId, b.AssetId) })
	return result, nil
}

func referenceInputsEqual(left, right AcquireResourceReferencesInput) (_ bool, caught error) {
	defer try.Return(&caught)
	leftRaw := try.Value(platform.CanonicalJSON(left))
	rightRaw := try.Value(platform.CanonicalJSON(right))
	return string(leftRaw) == string(rightRaw), nil
}

func advanceReferenceGeneration(ctx context.Context, tx *sql.Tx, assetID Identifier, bumpFence bool) (caught error) {
	defer try.Return(&caught)
	var fence, generation int64
	err := tx.QueryRowContext(ctx, `SELECT deletion_fence,reference_generation FROM reference_objects WHERE asset_id=?`, assetID).Scan(&fence, &generation)
	try.RejectIf(errors.Is(err, sql.ErrNoRows) || (err == nil && (fence < 0 || generation < 0)), platform.CodeIntegrityError, false, "引用对象保护水位缺失或损坏")
	try.Detail(err, mapMediaDBError, "读取引用对象水位失败")
	try.RejectIf(generation == math.MaxInt64 || (bumpFence && fence == math.MaxInt64), platform.CodeLocked, false, "引用对象保护水位已耗尽")
	increment := 0
	if bumpFence {
		increment = 1
	}
	changed, err := tx.ExecContext(ctx, `UPDATE reference_objects SET deletion_fence=deletion_fence+?,reference_generation=reference_generation+1 WHERE asset_id=? AND deletion_fence=? AND reference_generation=?`, increment, assetID, fence, generation)
	try.Detail(err, mapMediaDBError, "更新引用对象保护水位失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeLocked, false, "引用对象保护CAS冲突")
	return nil
}

func (s *localBlobStore) confirmReferencePin(ctx context.Context, op OperationContext, record referenceRecord) (_ ConfirmResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	material := record.Material
	releaseSource := s.lockReferenceKey("source\x00" + op.CallerService + "\x00" + op.DataEpoch + "\x00" + material.SourceOperationId)
	defer releaseSource()
	releaseObject := s.lockReferenceKey("object\x00" + op.CallerService + "\x00" + op.DataEpoch + "\x00" + material.SiteId + "\x00" + material.SourceObjectId)
	defer releaseObject()
	affected := try.Value(s.referenceObjectAssets(ctx, op, material, record.Assets))
	locked, plans := try.Pair(s.referenceCleanupAssets(ctx, op, material.SiteId, record.Assets, affected))
	releaseAssets := s.lockReferenceAssets(locked)
	defer releaseAssets()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	try.Detail(err, mapMediaDBError, "开始引用确认事务失败")
	defer tx.Rollback()
	current, found, err := s.readReferenceRecord(ctx, tx, op, material.SourceOperationId)
	try.Check(err)
	try.RejectIf(!found || current.BindingHash != record.BindingHash || current.PinID != record.PinID, platform.CodeIntegrityError, false, "确认期间来源绑定改变")
	try.RejectIf(current.State == "sealed", platform.CodeIntegrityError, false, "封存来源与已核COMMITTED决定矛盾")
	if current.State == "confirmed" {
		try.Check(readReferenceResolution(ctx, tx, op, current, "confirm"))
		return ConfirmResourceReferencesResult{Confirmed: true}, nil
	}
	try.RejectIf(current.Input == nil, platform.CodeIntegrityError, false, "待确认来源缺完整引用集合")
	try.Check(s.cancelReferenceCleanupPlans(ctx, tx, op, material.SiteId, current.Assets, locked, plans))
	for _, asset := range current.Assets {
		if _, err := s.readReferenceAsset(ctx, tx, material.SiteId, asset); err != nil {
			return ConfirmResourceReferencesResult{}, err
		}
	}
	var headOperation, headRevision, headDigest, sourceState, sourceSite, sourceObject, sourceRevision, sourceDigest string
	var headVersion, sourceVersion int
	err = tx.QueryRowContext(ctx, `SELECT h.source_operation_id,h.source_revision_id,h.source_version,h.reference_digest,s.state,s.site_id,s.source_object_id,s.source_version,s.source_revision_id,s.reference_digest FROM reference_heads h JOIN reference_sources s ON s.source_service=h.source_service AND s.data_epoch=h.data_epoch AND s.source_operation_id=h.source_operation_id WHERE h.source_service=? AND h.data_epoch=? AND h.site_id=? AND h.source_object_id=?`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId).Scan(&headOperation, &headRevision, &headVersion, &headDigest, &sourceState, &sourceSite, &sourceObject, &sourceVersion, &sourceRevision, &sourceDigest)
	hasHead := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ConfirmResourceReferencesResult{}, mapMediaDBError(err, "读取对象当前引用水位失败")
	}
	try.RejectIf(hasHead && (sourceState != "confirmed" || sourceSite != material.SiteId || sourceObject != material.SourceObjectId || sourceVersion != headVersion || sourceRevision != headRevision || sourceDigest != headDigest || headVersion < 0), platform.CodeIntegrityError, false, "对象当前引用水位与持久来源矛盾")
	try.RejectIf(hasHead && headVersion == material.SourceVersion, platform.CodeIntegrityError, false, "同一对象水位绑定了不同确认来源")
	kind := "history"
	advancing := !hasHead || material.SourceVersion > headVersion
	if advancing {
		kind = "current"
		if _, err := tx.ExecContext(ctx, `UPDATE reference_entries SET kind='history' WHERE kind='current' AND pin_id IN (SELECT pin_id FROM reference_sources WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=?)`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId); err != nil {
			return ConfirmResourceReferencesResult{}, mapMediaDBError(err, "保留旧当前引用为历史失败")
		}
	}
	var existingEntries int
	try.Detail(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_entries WHERE pin_id=?`, current.PinID).Scan(&existingEntries), mapMediaDBError, "读取待确认引用完整性失败")
	try.RejectIf(existingEntries != 0, platform.CodeIntegrityError, false, "待确认来源已经存在确认引用")
	for _, ref := range current.Input.References {
		if _, err := tx.ExecContext(ctx, `INSERT INTO reference_entries(pin_id,reference_id,asset_id,kind) VALUES(?,?,?,?)`, current.PinID, ref.ReferenceId, ref.Asset.AssetId, kind); err != nil {
			return ConfirmResourceReferencesResult{}, mapMediaDBError(err, "保存完整确认引用集合失败")
		}
	}
	changedAssets := current.Assets
	if advancing {
		changedAssets = affected
	}
	for _, asset := range changedAssets {
		try.Check(advanceReferenceGeneration(ctx, tx, asset.AssetId, true))
	}
	changed, err := tx.ExecContext(ctx, `UPDATE reference_sources SET state='confirmed' WHERE source_service=? AND data_epoch=? AND source_operation_id=? AND binding_hash=? AND state='pending'`, op.CallerService, op.DataEpoch, material.SourceOperationId, current.BindingHash)
	try.Detail(err, mapMediaDBError, "确认来源CAS失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "来源确认状态已改变")
	if advancing {
		if !hasHead {
			_, err = tx.ExecContext(ctx, `INSERT INTO reference_heads(source_service,data_epoch,site_id,source_object_id,source_operation_id,source_revision_id,source_version,reference_digest) VALUES(?,?,?,?,?,?,?,?)`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId, material.SourceOperationId, material.SourceRevisionId, material.SourceVersion, material.ReferenceDigest)
		} else {
			var updated sql.Result
			updated, err = tx.ExecContext(ctx, `UPDATE reference_heads SET source_operation_id=?,source_revision_id=?,source_version=?,reference_digest=? WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=? AND source_version=? AND source_operation_id=?`, material.SourceOperationId, material.SourceRevisionId, material.SourceVersion, material.ReferenceDigest, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId, headVersion, headOperation)
			if err == nil {
				matched, scanErr := updated.RowsAffected()
				try.RejectIf(scanErr != nil || matched != 1, platform.CodeConflict, false, "对象引用水位CAS冲突")
			}
		}
		try.Detail(err, mapMediaDBError, "推进对象完整引用水位失败")
	}
	try.Check(writeReferenceResolution(ctx, tx, op, current, "confirm"))
	try.Detail(tx.Commit(), mapMediaDBError, "提交引用确认失败")
	return ConfirmResourceReferencesResult{Confirmed: true}, nil
}

func (s *localBlobStore) releaseReferencePin(ctx context.Context, op OperationContext, input ReleaseResourceReferencesInput, material AcquireResourceReferencesInput, bindingHash Hash) (_ ReleaseResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	releaseSource := s.lockReferenceKey("source\x00" + op.CallerService + "\x00" + op.DataEpoch + "\x00" + material.SourceOperationId)
	defer releaseSource()
	releaseObject := s.lockReferenceKey("object\x00" + op.CallerService + "\x00" + op.DataEpoch + "\x00" + material.SiteId + "\x00" + material.SourceObjectId)
	defer releaseObject()
	record, found := try.Pair(s.readReferenceRecord(ctx, s.db, op, material.SourceOperationId))
	try.RejectIf(found && record.BindingHash != bindingHash, platform.CodeConflict, false, "释放来源完整材料冲突")
	try.RejectIf(input.PinId != nil && (!found || record.PinID != *input.PinId), platform.CodeConflict, false, "释放已知pin与真实来源不符")
	releaseAssets := s.lockReferenceAssets(record.Assets)
	defer releaseAssets()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	try.Detail(err, mapMediaDBError, "开始来源封存事务失败")
	defer tx.Rollback()
	current, present, err := s.readReferenceRecord(ctx, tx, op, material.SourceOperationId)
	try.Check(err)
	try.RejectIf(present != found || (present && (current.BindingHash != bindingHash || current.PinID != record.PinID)), platform.CodeConflict, false, "来源封存期间绑定改变")
	try.RejectIf(present && current.State == "confirmed", platform.CodeConflict, false, "已确认的当前或历史引用不得释放")
	if present && current.State == "sealed" {
		try.RejectIf(current.Reason != string(input.Reason), platform.CodeConflict, false, "来源终止原因冲突")
		try.Check(readReferenceResolution(ctx, tx, op, current, "release"))
		return ReleaseResourceReferencesResult{Released: true}, nil
	}
	if present {
		var entries int
		try.Detail(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_entries WHERE pin_id=?`, current.PinID).Scan(&entries), mapMediaDBError, "读取来源确认引用失败")
		try.RejectIf(entries != 0, platform.CodeIntegrityError, false, "待释放来源已存在确认引用，保留保护")
		for _, asset := range current.Assets {
			try.Check(advanceReferenceGeneration(ctx, tx, asset.AssetId, false))
		}
		changed, err := tx.ExecContext(ctx, `UPDATE reference_sources SET state='sealed',sealed_reason=? WHERE source_service=? AND data_epoch=? AND source_operation_id=? AND binding_hash=? AND state='pending'`, input.Reason, op.CallerService, op.DataEpoch, material.SourceOperationId, bindingHash)
		try.Detail(err, mapMediaDBError, "封存来源CAS失败")
		count, err := changed.RowsAffected()
		try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "来源封存状态竞争")
	} else {
		current = referenceRecord{Material: material, BindingHash: bindingHash, State: "sealed", Reason: string(input.Reason)}
		if _, err := tx.ExecContext(ctx, `INSERT INTO reference_sources(source_service,data_epoch,source_operation_id,site_id,source_object_id,source_revision_id,source_version,reference_digest,binding_hash,state,sealed_reason,created_at) VALUES(?,?,?,?,?,?,?,?,?,'sealed',?,?)`, op.CallerService, op.DataEpoch, material.SourceOperationId, material.SiteId, material.SourceObjectId, material.SourceRevisionId, material.SourceVersion, material.ReferenceDigest, bindingHash, input.Reason, platform.Now()); err != nil {
			return ReleaseResourceReferencesResult{}, mapMediaDBError(err, "持久封存无pin来源失败")
		}
	}
	try.Check(writeReferenceResolution(ctx, tx, op, current, "release"))
	try.Detail(tx.Commit(), mapMediaDBError, "提交来源封存失败")
	return ReleaseResourceReferencesResult{Released: true}, nil
}

// ApplyReferenceEventInput 与 pin 使用同一套来源键，并保留事件去重标识。
type ApplyReferenceEventInput struct {
	References        []gen.AssetReference `json:"references"`
	SourceService     string               `json:"sourceService"`
	SourceOperationId Identifier           `json:"sourceOperationId"`
	SiteId            Identifier           `json:"siteId"`
	SourceObjectId    Identifier           `json:"sourceObjectId"`
	SourceRevisionId  Identifier           `json:"sourceRevisionId"`
	SourceVersion     gen.Revision         `json:"sourceVersion"`
	ReferenceDigest   Hash                 `json:"referenceDigest"`
	EventId           Identifier           `json:"eventId"`
}

// ApplyReferenceEventResult 只表示本域引用水位是否被这次投递推进。
type ApplyReferenceEventResult struct {
	Applied    bool         `json:"applied"`
	Generation gen.Revision `json:"generation"`
}

type referenceHeadView struct {
	OperationID Identifier
	RevisionID  Identifier
	Version     int
	Digest      Hash
}

// ApplyReferenceEvent 把v2完整来源快照写入既有 reference_heads/reference_entries。
// eventId由订阅映射从jobs信封注入，references保留content提交时的pending_pin材料。
func ApplyReferenceEvent(ctx context.Context, op OperationContext, input ApplyReferenceEventInput) (_ ApplyReferenceEventResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeReferenceEvent(op, input))
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "引用事件存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeStaleResult, false, "引用事件不属于已打开数据代次")
	sourceOp := op
	sourceOp.CallerService = input.SourceService
	material, binding, assets := try.Triple(prepareReferenceEvent(s, sourceOp, input))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	releaseSource := s.lockReferenceKey("source\x00" + sourceOp.CallerService + "\x00" + sourceOp.DataEpoch + "\x00" + material.SourceOperationId)
	defer releaseSource()
	releaseObject := s.lockReferenceKey("object\x00" + sourceOp.CallerService + "\x00" + sourceOp.DataEpoch + "\x00" + material.SiteId + "\x00" + material.SourceObjectId)
	defer releaseObject()
	affected := try.Value(s.referenceObjectAssets(work, sourceOp, material, assets))
	locked, plans := try.Pair(s.referenceCleanupAssets(work, sourceOp, material.SiteId, assets, affected))
	releaseAssets := s.lockReferenceAssets(locked)
	defer releaseAssets()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitReferenceEvent(work, sourceOp, input, material, binding, assets, affected, locked, plans)
}

func authorizeReferenceEvent(op OperationContext, input ApplyReferenceEventInput) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "引用事件只接受本域受信的jobs投递")
	try.RejectIf(input.SourceService != "content", platform.CodeForbidden, false, "引用事件生产方不是已登记的content")
	try.RejectIf(!platform.ValidIdentifier(input.EventId), platform.CodeValidation, false, "引用事件标识不合法")
	return nil
}

func prepareReferenceEvent(s *localBlobStore, op OperationContext, input ApplyReferenceEventInput) (AcquireResourceReferencesInput, Hash, []gen.AssetVersionRef, error) {
	material := AcquireResourceReferencesInput{References: append([]gen.AssetReference{}, input.References...), SourceOperationId: input.SourceOperationId, SiteId: input.SiteId, SourceObjectId: input.SourceObjectId, SourceRevisionId: input.SourceRevisionId, SourceVersion: input.SourceVersion, ReferenceDigest: input.ReferenceDigest}
	raw, err := platform.CanonicalJSON(material)
	if err != nil {
		return material, "", nil, err
	}
	if s.validateReferenceInput == nil {
		return material, "", nil, platform.NewError(platform.CodeDependencyUnavailable, true, "引用事件schema校验器未装配")
	}
	if err := s.validateReferenceInput(json.RawMessage(raw)); err != nil {
		return material, "", nil, err
	}
	return canonicalReferenceInput(op, material)
}

func (s *localBlobStore) commitReferenceEvent(ctx context.Context, op OperationContext, input ApplyReferenceEventInput, material AcquireResourceReferencesInput, binding Hash, assets, affected, locked []gen.AssetVersionRef, plans []Identifier) (_ ApplyReferenceEventResult, caught error) {
	defer try.Return(&caught)
	payload := try.Value(platform.CanonicalJSON(resourceReferencesChangedPayloadV2{
		References:        material.References,
		SourceService:     input.SourceService,
		SourceOperationId: input.SourceOperationId,
		SiteId:            input.SiteId,
		SourceObjectId:    input.SourceObjectId,
		SourceRevisionId:  input.SourceRevisionId,
		SourceVersion:     input.SourceVersion,
		ReferenceDigest:   input.ReferenceDigest,
	}))
	// OccurredAt只满足信封格式；ClaimInbox的去重哈希只覆盖规范后的消费者输入。
	envelope := platform.EventEnvelope{EventID: input.EventId, EventType: "content.resources.changed", EventVersion: 2, Producer: input.SourceService, SubjectID: input.SourceObjectId, Revision: int64(input.SourceVersion), OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: json.RawMessage(payload)}
	tx, err := s.db.BeginTx(ctx, nil)
	try.Detail(err, mapMediaDBError, "开始引用事件事务失败")
	defer tx.Rollback()
	fresh, err := inbox.ClaimInboxBeforeWrite(ctx, tx, envelope, tx.Commit)
	try.Check(err)
	record, found, err := s.readReferenceRecord(ctx, tx, op, material.SourceOperationId)
	try.Check(err)
	try.RejectIf(found && record.BindingHash != binding, platform.CodeIntegrityError, false, "来源操作已经绑定其他完整材料")
	if found && record.Input != nil {
		match := try.Value(referenceInputsEqual(*record.Input, material))
		try.RejectIf(!match, platform.CodeIntegrityError, false, "来源操作已经绑定其他规范引用集合")
	}
	if !fresh && (!found || record.State != "confirmed") {
		generation := try.Value(objectReferenceGeneration(ctx, tx, op, material.SiteId, material.SourceObjectId))
		try.Detail(tx.Commit(), mapMediaDBError, "确认重复引用事件失败")
		return ApplyReferenceEventResult{Applied: false, Generation: generation}, nil
	}
	head, hasHead, err := readReferenceHead(ctx, tx, op, material.SiteId, material.SourceObjectId)
	try.Check(err)
	var currentCount int
	try.Detail(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_entries e JOIN reference_sources s ON s.pin_id=e.pin_id WHERE s.source_service=? AND s.data_epoch=? AND s.site_id=? AND s.source_object_id=? AND e.kind='current'`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId).Scan(&currentCount), mapMediaDBError, "读取当前引用完整性失败")
	try.RejectIf(!hasHead && currentCount != 0, platform.CodeIntegrityError, false, "没有对象水位却存在当前引用")
	sealed, err := referenceRevisionSealed(ctx, tx, op, material.SiteId, material.SourceObjectId, material.SourceRevisionId)
	try.Check(err)
	apply, repair, err := referenceEventDecision(record, found, head, hasHead, sealed, material.SourceVersion)
	try.Check(err)
	if repair {
		try.Check(s.repairConfirmedReferenceEvent(ctx, tx, op, material, record, assets, locked, plans, hasHead, head))
	} else if apply {
		try.Check(s.writeReferenceEventSnapshot(ctx, tx, op, material, binding, assets, affected, locked, plans, record, found, hasHead, head))
	}
	generation, err := objectReferenceGeneration(ctx, tx, op, material.SiteId, material.SourceObjectId)
	try.Check(err)
	try.Detail(tx.Commit(), mapMediaDBError, "提交引用事件失败")
	return ApplyReferenceEventResult{Applied: apply, Generation: generation}, nil
}

func referenceEventDecision(record referenceRecord, found bool, head referenceHeadView, hasHead, sealed bool, version int) (_ bool, _ bool, caught error) {
	defer try.Return(&caught)
	if hasHead && head.Version > version {
		if found && record.State == "confirmed" {
			return false, true, nil
		}
		return false, false, nil
	}
	if hasHead && head.Version == version {
		if found && record.State == "confirmed" && head.OperationID == record.Material.SourceOperationId && head.RevisionID == record.Material.SourceRevisionId && head.Digest == record.Material.ReferenceDigest {
			return false, true, nil
		}
		return false, false, platform.NewError(platform.CodeIntegrityError, false, "同一对象水位绑定了不同确认来源")
	}
	try.RejectIf(sealed || (found && record.State == "sealed"), platform.CodeIntegrityError, false, "已封存的同源修订不能被迟到事件复活")
	if found && record.State == "confirmed" {
		return true, true, nil
	}
	try.RejectIf(found && record.State != "pending", platform.CodeIntegrityError, false, "引用来源状态不能接受事件快照")
	return true, false, nil
}

func (s *localBlobStore) repairConfirmedReferenceEvent(ctx context.Context, tx *sql.Tx, op OperationContext, material AcquireResourceReferencesInput, record referenceRecord, assets, locked []gen.AssetVersionRef, plans []Identifier, hasHead bool, head referenceHeadView) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(record.State != "confirmed" || record.Input == nil || record.PinID == "", platform.CodeIntegrityError, false, "已确认来源缺完整引用材料")
	match := try.Value(referenceInputsEqual(*record.Input, material))
	try.RejectIf(!match, platform.CodeIntegrityError, false, "已确认来源与事件规范引用集合不符")
	try.Check(readReferenceResolution(ctx, tx, op, record, "confirm"))
	try.RejectIf(hasHead && head.Version == material.SourceVersion && (head.OperationID != material.SourceOperationId || head.RevisionID != material.SourceRevisionId || head.Digest != material.ReferenceDigest), platform.CodeIntegrityError, false, "同一对象水位绑定了不同确认来源")
	advancing := !hasHead || material.SourceVersion > head.Version
	kind := "current"
	if hasHead && material.SourceVersion < head.Version {
		kind = "history"
		advancing = false
	}
	try.Check(s.cancelReferenceCleanupPlans(ctx, tx, op, material.SiteId, assets, locked, plans))
	if kind == "current" && hasHead && material.SourceVersion == head.Version {
		try.Check(validateReferenceCurrentOwner(ctx, tx, op, material.SiteId, material.SourceObjectId, record.PinID))
	}
	if advancing {
		if _, err := tx.ExecContext(ctx, `UPDATE reference_entries SET kind='history' WHERE kind='current' AND pin_id IN (SELECT pin_id FROM reference_sources WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=?)`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId); err != nil {
			return mapMediaDBError(err, "保留旧当前引用为历史失败")
		}
	}
	try.Check(ensureReferenceEntries(ctx, tx, material, record.PinID, kind))
	if advancing {
		try.Check(upsertReferenceHead(ctx, tx, op, material, hasHead, head))
	}
	return nil
}

func validateReferenceCurrentOwner(ctx context.Context, q sqlExecer, op OperationContext, siteID, objectID, pinID Identifier) (caught error) {
	defer try.Return(&caught)
	rows, err := q.QueryContext(ctx, `SELECT e.pin_id FROM reference_entries e JOIN reference_sources s ON s.pin_id=e.pin_id WHERE s.source_service=? AND s.data_epoch=? AND s.site_id=? AND s.source_object_id=? AND e.kind='current'`, op.CallerService, op.DataEpoch, siteID, objectID)
	try.Detail(err, mapMediaDBError, "读取当前引用来源失败")
	defer rows.Close()
	for rows.Next() {
		var currentPin Identifier
		try.Detail(rows.Scan(&currentPin), mapMediaDBError, "读取当前引用来源身份失败")
		try.RejectIf(currentPin != pinID, platform.CodeIntegrityError, false, "当前引用集合属于其他确认来源")
	}
	try.Detail(rows.Err(), mapMediaDBError, "遍历当前引用来源失败")
	return nil
}

func ensureReferenceEntries(ctx context.Context, tx *sql.Tx, material AcquireResourceReferencesInput, pinID Identifier, kind string) (caught error) {
	defer try.Return(&caught)
	expected := make(map[string]struct{}, len(material.References))
	for _, ref := range material.References {
		expected[ref.ReferenceId+"\x00"+ref.Asset.AssetId] = struct{}{}
	}
	rows, err := tx.QueryContext(ctx, `SELECT reference_id,asset_id,kind FROM reference_entries WHERE pin_id=?`, pinID)
	try.Detail(err, mapMediaDBError, "读取确认引用集合失败")
	defer rows.Close()
	actual := make(map[string]string, len(expected))
	for rows.Next() {
		var referenceID, assetID, storedKind string
		try.Detail(rows.Scan(&referenceID, &assetID, &storedKind), mapMediaDBError, "读取确认引用项失败")
		key := referenceID + "\x00" + assetID
		if _, ok := expected[key]; !ok {
			return platform.NewError(platform.CodeIntegrityError, false, "确认引用集合包含未知引用项")
		}
		if _, ok := actual[key]; ok {
			return platform.NewError(platform.CodeIntegrityError, false, "确认引用集合包含重复引用项")
		}
		actual[key] = storedKind
	}
	try.Detail(rows.Err(), mapMediaDBError, "遍历确认引用集合失败")
	try.Detail(rows.Close(), mapMediaDBError, "关闭确认引用集合读取失败")
	try.RejectIf(len(actual) > len(expected), platform.CodeIntegrityError, false, "确认引用集合数量损坏")
	for key := range actual {
		if _, ok := expected[key]; !ok {
			return platform.NewError(platform.CodeIntegrityError, false, "确认引用集合材料损坏")
		}
	}
	for _, ref := range material.References {
		result, err := tx.ExecContext(ctx, `UPDATE reference_entries SET kind=? WHERE pin_id=? AND reference_id=? AND asset_id=?`, kind, pinID, ref.ReferenceId, ref.Asset.AssetId)
		try.Detail(err, mapMediaDBError, "修复确认引用项失败")
		matched, err := result.RowsAffected()
		try.Detail(err, mapMediaDBError, "读取确认引用修复结果失败")
		if matched == 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO reference_entries(pin_id,reference_id,asset_id,kind) VALUES(?,?,?,?)`, pinID, ref.ReferenceId, ref.Asset.AssetId, kind); err != nil {
				return mapMediaDBError(err, "补齐确认引用项失败")
			}
		}
	}
	return nil
}

func readReferenceHead(ctx context.Context, q sqlExecer, op OperationContext, siteID, objectID Identifier) (referenceHeadView, bool, error) {
	var head referenceHeadView
	var sourceState, sourceSite, sourceObject, sourceRevision, sourceDigest string
	var sourceVersion int
	err := q.QueryRowContext(ctx, `SELECT h.source_operation_id,h.source_revision_id,h.source_version,h.reference_digest,s.state,s.site_id,s.source_object_id,s.source_version,s.source_revision_id,s.reference_digest FROM reference_heads h JOIN reference_sources s ON s.source_service=h.source_service AND s.data_epoch=h.data_epoch AND s.source_operation_id=h.source_operation_id WHERE h.source_service=? AND h.data_epoch=? AND h.site_id=? AND h.source_object_id=?`, op.CallerService, op.DataEpoch, siteID, objectID).Scan(&head.OperationID, &head.RevisionID, &head.Version, &head.Digest, &sourceState, &sourceSite, &sourceObject, &sourceVersion, &sourceRevision, &sourceDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return head, false, nil
	}
	if err != nil {
		return head, false, mapMediaDBError(err, "读取对象当前引用水位失败")
	}
	if sourceState != "confirmed" || sourceSite != siteID || sourceObject != objectID || sourceVersion != head.Version || sourceRevision != head.RevisionID || sourceDigest != head.Digest || head.Version < 0 {
		return head, true, platform.NewError(platform.CodeIntegrityError, false, "对象当前引用水位与持久来源矛盾")
	}
	return head, true, nil
}

func referenceRevisionSealed(ctx context.Context, q sqlExecer, op OperationContext, siteID, objectID, revisionID Identifier) (bool, error) {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_sources WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=? AND source_revision_id=? AND state='sealed'`, op.CallerService, op.DataEpoch, siteID, objectID, revisionID).Scan(&count); err != nil {
		return false, mapMediaDBError(err, "读取已封存来源修订失败")
	}
	return count > 0, nil
}

func objectReferenceGeneration(ctx context.Context, q sqlExecer, op OperationContext, siteID, objectID Identifier) (_ int, caught error) {
	defer try.Return(&caught)
	var generation sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT MAX(o.reference_generation) FROM reference_entries e JOIN reference_sources s ON s.pin_id=e.pin_id JOIN reference_objects o ON o.asset_id=e.asset_id WHERE s.source_service=? AND s.data_epoch=? AND s.site_id=? AND s.source_object_id=?`, op.CallerService, op.DataEpoch, siteID, objectID).Scan(&generation)
	try.Detail(err, mapMediaDBError, "读取对象引用水位失败")
	if !generation.Valid {
		return 0, nil
	}
	try.RejectIf(generation.Int64 < 0 || generation.Int64 > int64(math.MaxInt), platform.CodeIntegrityError, false, "对象引用水位损坏")
	return int(generation.Int64), nil
}

func (s *localBlobStore) writeReferenceEventSnapshot(ctx context.Context, tx *sql.Tx, op OperationContext, material AcquireResourceReferencesInput, binding Hash, assets, affected, locked []gen.AssetVersionRef, plans []Identifier, record referenceRecord, found, hasHead bool, head referenceHeadView) error {
	if err := s.cancelReferenceCleanupPlans(ctx, tx, op, material.SiteId, assets, locked, plans); err != nil {
		return err
	}
	if found {
		return s.confirmPendingReferenceEvent(ctx, tx, op, material, record, assets, affected, hasHead, head)
	}
	return s.insertReferenceEventSource(ctx, tx, op, material, binding, assets, affected, hasHead, head)
}

func (s *localBlobStore) confirmPendingReferenceEvent(ctx context.Context, tx *sql.Tx, op OperationContext, material AcquireResourceReferencesInput, record referenceRecord, assets, affected []gen.AssetVersionRef, hasHead bool, head referenceHeadView) (caught error) {
	defer try.Return(&caught)
	for _, asset := range assets {
		if _, err := s.readReferenceAsset(ctx, tx, material.SiteId, asset); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reference_entries SET kind='history' WHERE kind='current' AND pin_id IN (SELECT pin_id FROM reference_sources WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=?)`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId); err != nil {
		return mapMediaDBError(err, "保留旧当前引用为历史失败")
	}
	var existingEntries int
	try.Detail(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_entries WHERE pin_id=?`, record.PinID).Scan(&existingEntries), mapMediaDBError, "读取待确认引用完整性失败")
	try.RejectIf(existingEntries != 0, platform.CodeIntegrityError, false, "待确认来源已经存在确认引用")
	for _, ref := range material.References {
		if _, err := tx.ExecContext(ctx, `INSERT INTO reference_entries(pin_id,reference_id,asset_id,kind) VALUES(?,?,?,'current')`, record.PinID, ref.ReferenceId, ref.Asset.AssetId); err != nil {
			return mapMediaDBError(err, "保存完整确认引用集合失败")
		}
	}
	for _, asset := range affected {
		try.Check(advanceReferenceGeneration(ctx, tx, asset.AssetId, true))
	}
	changed, err := tx.ExecContext(ctx, `UPDATE reference_sources SET state='confirmed' WHERE source_service=? AND data_epoch=? AND source_operation_id=? AND binding_hash=? AND state='pending'`, op.CallerService, op.DataEpoch, material.SourceOperationId, record.BindingHash)
	try.Detail(err, mapMediaDBError, "确认来源CAS失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "来源确认状态已改变")
	try.Check(upsertReferenceHead(ctx, tx, op, material, hasHead, head))
	return writeReferenceResolution(ctx, tx, op, record, "confirm")
}

func (s *localBlobStore) insertReferenceEventSource(ctx context.Context, tx *sql.Tx, op OperationContext, material AcquireResourceReferencesInput, binding Hash, assets, affected []gen.AssetVersionRef, hasHead bool, head referenceHeadView) (caught error) {
	defer try.Return(&caught)
	fences := make([]int, len(assets))
	for i, asset := range assets {
		fence := try.Value(s.readReferenceAsset(ctx, tx, material.SiteId, asset))
		fences[i] = fence
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reference_entries SET kind='history' WHERE kind='current' AND pin_id IN (SELECT pin_id FROM reference_sources WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=?)`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId); err != nil {
		return mapMediaDBError(err, "保留旧当前引用为历史失败")
	}
	for _, asset := range affected {
		try.Check(advanceReferenceGeneration(ctx, tx, asset.AssetId, true))
	}
	maximumFence := 0
	for i := range fences {
		fences[i]++
		maximumFence = max(maximumFence, fences[i])
	}
	now := time.Now().UTC()
	result := AcquireResourceReferencesResult{Pin: gen.ReferencePin{PinId: platform.NewIdentifier(), Assets: assets, ExpiresAt: now.Add(24 * time.Hour), DeletionFence: maximumFence}}
	inputRaw := try.Value(platform.CanonicalJSON(material))
	resultRaw := try.Value(platform.CanonicalJSON(result))
	try.RejectIf(s.validatePin == nil, platform.CodeDependencyUnavailable, true, "引用事件原pin校验器未装配")
	try.Check(s.validatePin(json.RawMessage(resultRaw)))
	if _, err := tx.ExecContext(ctx, `INSERT INTO reference_sources(source_service,data_epoch,source_operation_id,site_id,source_object_id,source_revision_id,source_version,reference_digest,binding_hash,input_json,state,pin_id,expires_at,result_json,result_hash,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,'confirmed',?,?,?,?,?)`, op.CallerService, op.DataEpoch, material.SourceOperationId, material.SiteId, material.SourceObjectId, material.SourceRevisionId, material.SourceVersion, material.ReferenceDigest, binding, string(inputRaw), result.Pin.PinId, result.Pin.ExpiresAt.Format(time.RFC3339Nano), string(resultRaw), platform.HashBytes(resultRaw), now.Format(time.RFC3339Nano)); err != nil {
		return mapMediaDBError(err, "保存引用事件来源失败")
	}
	for i, asset := range assets {
		if _, err := tx.ExecContext(ctx, `INSERT INTO reference_pin_assets(pin_id,asset_id,deletion_fence) VALUES(?,?,?)`, result.Pin.PinId, asset.AssetId, fences[i]); err != nil {
			return mapMediaDBError(err, "保存引用事件逐资产保护失败")
		}
	}
	for _, ref := range material.References {
		if _, err := tx.ExecContext(ctx, `INSERT INTO reference_entries(pin_id,reference_id,asset_id,kind) VALUES(?,?,?,'current')`, result.Pin.PinId, ref.ReferenceId, ref.Asset.AssetId); err != nil {
			return mapMediaDBError(err, "保存引用事件完整集合失败")
		}
	}
	try.Check(upsertReferenceHead(ctx, tx, op, material, hasHead, head))
	return writeReferenceResolution(ctx, tx, op, referenceRecord{Material: material}, "confirm")
}

func upsertReferenceHead(ctx context.Context, tx *sql.Tx, op OperationContext, material AcquireResourceReferencesInput, hasHead bool, head referenceHeadView) (caught error) {
	defer try.Return(&caught)
	if !hasHead {
		if _, err := tx.ExecContext(ctx, `INSERT INTO reference_heads(source_service,data_epoch,site_id,source_object_id,source_operation_id,source_revision_id,source_version,reference_digest) VALUES(?,?,?,?,?,?,?,?)`, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId, material.SourceOperationId, material.SourceRevisionId, material.SourceVersion, material.ReferenceDigest); err != nil {
			return mapMediaDBError(err, "推进对象完整引用水位失败")
		}
		return nil
	}
	updated, err := tx.ExecContext(ctx, `UPDATE reference_heads SET source_operation_id=?,source_revision_id=?,source_version=?,reference_digest=? WHERE source_service=? AND data_epoch=? AND site_id=? AND source_object_id=? AND source_version=? AND source_operation_id=?`, material.SourceOperationId, material.SourceRevisionId, material.SourceVersion, material.ReferenceDigest, op.CallerService, op.DataEpoch, material.SiteId, material.SourceObjectId, head.Version, head.OperationID)
	try.Detail(err, mapMediaDBError, "推进对象完整引用水位失败")
	matched, err := updated.RowsAffected()
	try.RejectIf(err != nil || matched != 1, platform.CodeConflict, false, "对象引用水位CAS冲突")
	return nil
}
