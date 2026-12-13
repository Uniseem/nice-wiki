package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

// AssetPageRequest 由严格HTTP查询转换，省略limit时归一为20。
type AssetPageRequest struct {
	Limit  int    `json:"limit" query:"limit"`
	Cursor string `json:"cursor" query:"cursor"`
}
type ListAssetsInput struct {
	GroupID *string          `json:"groupId,omitempty" query:"groupId"`
	Page    AssetPageRequest `json:"page"`
	Kind    *gen.AssetKind   `json:"kind" query:"kind"`
}
type ListAssetsResult = gen.ListAssetsResult

type assetListingSources struct {
	Content gen.Revision `json:"content"`
	Config  gen.Revision `json:"siteConfig"`
}
type assetListingCursor struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	LocalRevision  int64                `json:"localRevision"`
	AfterKind      string               `json:"afterKind"`
	AfterCreatedAt string               `json:"afterCreatedAt"`
	AfterAssetId   Identifier           `json:"afterAssetId"`
	Sources        *assetListingSources `json:"sources"`
}
type listedAsset struct {
	Asset             gen.Asset
	Fence, Generation int
	CreatedAt         string
}
type assetListingPage struct {
	Revision int64
	Assets   []listedAsset
	HasMore  bool
}

// InstallAssetListingKey 只由已验证密钥的可信启动链装配，不把密钥引用持久化。
func InstallAssetListingKey(key platform.SigningKey) error {
	s, ok := currentBlobStore().(*localBlobStore)
	if !ok {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "资源列表私有存储未装配")
	}
	s.listingKey = &key
	return nil
}

func assetListingStore(op platform.OperationContext) (_ *localBlobStore, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || op.Actor.SessionID == "" || (!slices.Contains(op.Actor.Grants, "media.read") && !slices.Contains(op.Actor.Grants, "media.manage") && !slices.Contains(op.Actor.Grants, "media.upload") && !slices.Contains(op.Actor.Grants, "superadmin")), platform.CodeForbidden, false, "没有读取资源库的权限")
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "媒体存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "资源读取代次不匹配")
	try.RejectIf(s.listingKey == nil, platform.CodeDependencyUnavailable, true, "资源列表签名密钥未装配")
	return s, nil
}

func (s *localBlobStore) readAssetListingCursor(op platform.OperationContext, input ListAssetsInput, unused bool) (_ assetListingCursor, _ string, caught error) {
	defer try.Return(&caught)
	material := try.Value(platform.CanonicalJSON(struct {
		Caller, ActorKind, Actor, Site, Epoch, Session string
		SessionRevision, PermissionRevision            int64
		Limit                                          int
		Kind                                           *gen.AssetKind
		GroupID                                        *string
		Unused                                         bool
	}{op.CallerService, op.Actor.Kind, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, op.Actor.SessionID, op.Actor.SessionRevision, op.Actor.PermissionRevision, input.Page.Limit, input.Kind, input.GroupID, unused}))
	scope := "media.assets.v2:" + platform.HashBytes(material)
	position := assetListingCursor{SchemaVersion: 1}
	if input.Page.Cursor != "" {
		raw, err := serviceauth.VerifyCursor(*s.listingKey, scope, input.Page.Cursor)
		if err != nil {
			return position, "", err
		}
		if json.Unmarshal(raw, &position) != nil {
			return position, "", platform.NewError(platform.CodeValidation, false, "资源分页位置不可读")
		}
		canonical, err := platform.CanonicalJSON(position)
		_, timeErr := time.Parse(time.RFC3339Nano, position.AfterCreatedAt)
		if err != nil || string(canonical) != string(raw) || position.SchemaVersion != 1 || position.LocalRevision < 1 || !platform.ValidIdentifier(position.AfterAssetId) || position.AfterKind == "" || timeErr != nil || (unused && position.Sources == nil) || (!unused && position.Sources != nil) || (position.Sources != nil && (position.Sources.Content < 0 || position.Sources.Config < 0)) {
			return position, "", platform.NewError(platform.CodeValidation, false, "资源分页位置或版本不合法")
		}
	}
	return position, scope, nil
}

func readAssetListingRevision(ctx context.Context, q sqlExecer) (_ int64, caught error) {
	defer try.Return(&caught)
	var revision int64
	err := q.QueryRowContext(ctx, `SELECT revision FROM asset_listing_state WHERE singleton=1`).Scan(&revision)
	try.RejectIf(errors.Is(err, sql.ErrNoRows) || (err == nil && revision < 1), platform.CodeIntegrityError, false, "资源列表权威水位缺失或损坏")
	try.Detail(err, mapMediaDBError, "读取资源列表水位失败")
	return revision, nil
}

// readAssetListingPage 在单一短只读快照读水位和有界候选（按上传时间从新到旧），结束事务后才允许回源/签名。
func (s *localBlobStore) readAssetListingPage(ctx context.Context, op platform.OperationContext, input ListAssetsInput, position assetListingCursor, unused bool) (_ assetListingPage, caught error) {
	defer try.Return(&caught)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Detail(err, mapMediaDBError, "开始资源列表快照失败")
	defer tx.Rollback()
	revision := try.Value(readAssetListingRevision(ctx, tx))
	try.RejectIf(input.Page.Cursor != "" && position.LocalRevision != revision, platform.CodeVersionMismatch, true, "资源列表水位已变化，请从第一页重新读取")
	kind := ""
	if input.Kind != nil {
		kind = string(*input.Kind)
	}
	group := ""
	if input.GroupID != nil {
		group = *input.GroupID
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.asset_id,a.site_id,a.sha256,a.byte_size,a.media_type,a.state,CASE WHEN length(CAST(a.asset_json AS BLOB))<=16777216 THEN a.asset_json ELSE NULL END,r.deletion_fence,r.reference_generation,json_extract(a.asset_json,'$.createdAt') FROM assets a LEFT JOIN reference_objects r ON r.asset_id=a.asset_id WHERE a.site_id=? AND (?=0 OR COALESCE(json_extract(a.asset_json,'$.groupId'),'')=?) AND (?='' OR json_extract(a.asset_json,'$.kind')=?) AND (?=0 OR a.state='ready') AND (?='' OR (json_extract(a.asset_json,'$.createdAt'),a.asset_id)<(?,?)) ORDER BY json_extract(a.asset_json,'$.createdAt') DESC,a.asset_id DESC LIMIT ?`, op.Actor.SiteID, input.GroupID != nil, group, kind, kind, unused, position.AfterAssetId, position.AfterCreatedAt, position.AfterAssetId, input.Page.Limit+1)
	try.Detail(err, mapMediaDBError, "读取资源列表候选失败")
	page := assetListingPage{Revision: revision, Assets: make([]listedAsset, 0, input.Page.Limit+1)}
	for rows.Next() {
		var id, site, sha, mediaType, state string
		var size int
		var raw sql.NullString
		var fence, generation sql.NullInt64
		var listed listedAsset
		if err := rows.Scan(&id, &site, &sha, &size, &mediaType, &state, &raw, &fence, &generation, &listed.CreatedAt); err != nil {
			rows.Close()
			return page, mapMediaDBError(err, "读取资源列表材料失败")
		}
		asset := &listed.Asset
		if !raw.Valid || json.Unmarshal([]byte(raw.String), asset) != nil || !raw.Valid || asset.SiteId != op.Actor.SiteID || !fence.Valid || fence.Int64 < 0 || !generation.Valid || generation.Int64 < 0 {
			rows.Close()
			return page, platform.NewError(platform.CodeIntegrityError, false, "资源列表元数据、索引或对象水位不一致")
		}
		name := s.libraryFileName(asset.SiteId, asset.Ref.Sha256)
		asset.FileName = &name
		listed.Fence, listed.Generation = int(fence.Int64), int(generation.Int64)
		page.Assets = append(page.Assets, listed)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return page, mapMediaDBError(err, "读取资源列表候选集合失败")
	}
	if err := tx.Rollback(); err != nil {
		return page, mapMediaDBError(err, "结束资源列表快照失败")
	}
	page.HasMore = len(page.Assets) > input.Page.Limit
	if page.HasMore {
		page.Assets = page.Assets[:input.Page.Limit]
	}
	return page, nil
}

func (s *localBlobStore) assetListingPageInfo(scope string, position assetListingCursor, page assetListingPage) (gen.PageInfo, error) {
	info := gen.PageInfo{HasMore: page.HasMore}
	if page.HasMore {
		last := page.Assets[len(page.Assets)-1]
		position.LocalRevision = page.Revision
		position.AfterKind = string(last.Asset.Kind)
		position.AfterCreatedAt = last.CreatedAt
		position.AfterAssetId = last.Asset.Ref.AssetId
		raw, err := platform.CanonicalJSON(position)
		if err != nil {
			return info, err
		}
		cursor, err := serviceauth.SignCursor(*s.listingKey, scope, raw)
		if err != nil {
			return info, err
		}
		info.NextCursor = &cursor
	}
	return info, nil
}

// ListAssets 只读本站真实安全元数据；引用详情通过独立ReadAssetReferences读取。
func ListAssets(ctx context.Context, op platform.OperationContext, input ListAssetsInput) (_ ListAssetsResult, caught error) {
	defer try.Return(&caught)
	s, err := assetListingStore(op)
	try.Check(err)
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	position, scope := try.Pair(s.readAssetListingCursor(op, input, false))
	page := try.Value(s.readAssetListingPage(ctx, op, input, position, false))
	result := ListAssetsResult{Assets: make([]gen.Asset, 0, len(page.Assets))}
	for _, listed := range page.Assets {
		result.Assets = append(result.Assets, listed.Asset)
	}
	result.PageInfo, err = s.assetListingPageInfo(scope, position, page)
	try.Check(err)
	return result, nil
}

type AssetGroup struct {
	GroupID    string `json:"groupId"`
	Name       string `json:"name"`
	AssetCount int64  `json:"assetCount"`
}
type ListAssetGroupsInput struct{}
type ListAssetGroupsResult struct {
	Groups []AssetGroup `json:"groups"`
}
type CreateAssetGroupInput struct {
	Name string `json:"name"`
}
type CreateAssetGroupResult struct {
	Group AssetGroup `json:"group"`
}
type DeleteAssetGroupInput struct {
	GroupID string `json:"groupId" path:"groupId"`
}
type DeleteAssetGroupResult struct {
	Deleted bool `json:"deleted"`
}
type SetAssetGroupInput struct {
	AssetID string `json:"assetId"`
	GroupID string `json:"groupId" path:"groupId"`
}
type SetAssetGroupResult struct {
	Updated bool `json:"updated"`
}

func ListAssetGroups(ctx context.Context, op platform.OperationContext, input ListAssetGroupsInput) (result ListAssetGroupsResult, caught error) {
	defer try.Return(&caught)
	result = ListAssetGroupsResult{Groups: []AssetGroup{}}
	s := try.Value(assetListingStore(op))
	rows, err := s.db.QueryContext(ctx, `SELECT g.group_id,g.name,(SELECT COUNT(*) FROM assets a WHERE a.site_id=g.site_id AND a.state<>'deleted' AND json_extract(a.asset_json,'$.groupId')=g.group_id) FROM asset_groups g WHERE g.site_id=? ORDER BY g.created_at,g.group_id LIMIT 200`, op.Actor.SiteID)
	try.Detail(err, mapMediaDBError, "读取资源分组失败")
	defer rows.Close()
	for rows.Next() {
		var g AssetGroup
		try.Detail(rows.Scan(&g.GroupID, &g.Name, &g.AssetCount), mapMediaDBError, "读取分组失败")
		result.Groups = append(result.Groups, g)
	}
	return result, mapMediaDBError(rows.Err(), "读取分组失败")
}

func CreateAssetGroup(ctx context.Context, op platform.OperationContext, input CreateAssetGroupInput) (_ CreateAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	input.Name = strings.TrimSpace(input.Name)
	try.RejectIf(utf8.RuneCountInString(input.Name) < 1 || utf8.RuneCountInString(input.Name) > 100, platform.CodeValidation, false, "分组名称须为1至100字")
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始分组事务失败")
	defer tx.Rollback()
	var count int
	try.Detail(tx.QueryRowContext(work, `SELECT COUNT(*) FROM asset_groups WHERE site_id=?`, op.Actor.SiteID).Scan(&count), mapMediaDBError, "读取分组数量失败")
	try.RejectIf(count >= 200, platform.CodeBudgetExceeded, false, "最多200个资源分组")
	g := AssetGroup{GroupID: platform.NewIdentifier(), Name: input.Name}
	try.Detail(platform.Exec(work, tx, `INSERT INTO asset_groups VALUES(?,?,?,?) ON CONFLICT(site_id,name) DO NOTHING`, g.GroupID, op.Actor.SiteID, g.Name, platform.Now()), mapMediaDBError, "创建资源分组失败")
	try.Detail(tx.QueryRowContext(work, `SELECT group_id FROM asset_groups WHERE site_id=? AND name=?`, op.Actor.SiteID, g.Name).Scan(&g.GroupID), mapMediaDBError, "读取新分组失败")
	try.Detail(tx.Commit(), mapMediaDBError, "提交分组失败")
	return CreateAssetGroupResult{Group: g}, nil
}

func DeleteAssetGroup(ctx context.Context, op platform.OperationContext, input DeleteAssetGroupInput) (_ DeleteAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始删除分组失败")
	defer tx.Rollback()
	try.Detail(platform.Exec(work, tx, `UPDATE assets SET asset_json=json_remove(asset_json,'$.groupId') WHERE site_id=? AND json_extract(asset_json,'$.groupId')=?`, op.Actor.SiteID, input.GroupID), mapMediaDBError, "移出分组失败")
	try.Detail(platform.Exec(work, tx, `DELETE FROM asset_groups WHERE site_id=? AND group_id=?`, op.Actor.SiteID, input.GroupID), mapMediaDBError, "删除分组失败")
	try.Detail(tx.Commit(), mapMediaDBError, "提交删除分组失败")
	return DeleteAssetGroupResult{Deleted: true}, nil
}

func SetAssetGroup(ctx context.Context, op platform.OperationContext, input SetAssetGroupInput) (_ SetAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始移动资源失败")
	defer tx.Rollback()
	if input.GroupID != "" {
		var found int
		try.Detail(tx.QueryRowContext(work, `SELECT COUNT(*) FROM asset_groups WHERE site_id=? AND group_id=?`, op.Actor.SiteID, input.GroupID).Scan(&found), mapMediaDBError, "读取目标分组失败")
		try.RejectIf(found == 0, platform.CodeNotFound, false, "目标分组不存在")
	}
	result, err := tx.ExecContext(work, `UPDATE assets SET asset_json=CASE WHEN ?='' THEN json_remove(asset_json,'$.groupId') ELSE json_set(asset_json,'$.groupId',?) END WHERE site_id=? AND asset_id=? AND state='ready'`, input.GroupID, input.GroupID, op.Actor.SiteID, input.AssetID)
	try.Detail(err, mapMediaDBError, "移动资源失败")
	changed, _ := result.RowsAffected()
	try.RejectIf(changed == 0, platform.CodeNotFound, false, "资源不存在或不可移动")
	try.Detail(tx.Commit(), mapMediaDBError, "提交移动资源失败")
	return SetAssetGroupResult{Updated: true}, nil
}
