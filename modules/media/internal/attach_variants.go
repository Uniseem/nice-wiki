package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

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
