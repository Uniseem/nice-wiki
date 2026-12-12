package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

type ReadAssetInput struct {
	AssetId Identifier    `json:"assetId"`
	Version *gen.Revision `json:"version"`
}
type ReadAssetResult = gen.ReadAssetResult

// ReadAsset 只读当前真实ready元数据；指定版本不存在时不构造历史。
func ReadAsset(ctx context.Context, op OperationContext, input ReadAssetInput) (_ ReadAssetResult, caught error) {
	defer try.Return(&caught)
	service := op.Actor.Kind == "service" && slices.Contains([]string{"content", "site-config", "public-site", "localization", "knowledge", "model-gateway"}, op.CallerService)
	try.RejectIf(!service && (op.Actor.Kind != "admin" || op.Actor.SessionID == "" || (!hasGrant(op.Actor.Grants, "media.read") && !hasGrant(op.Actor.Grants, "media.upload") && !hasGrant(op.Actor.Grants, "media.manage") && !hasGrant(op.Actor.Grants, "superadmin"))), platform.CodeForbidden, false, "没有读取资源元数据的权限")
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体私有存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "媒体读取不属于已打开数据代次")
	var raw sql.NullString
	var id, site, sha, kind, state string
	var size int
	err := s.db.QueryRowContext(ctx, `SELECT asset_id,site_id,sha256,byte_size,media_type,state,CASE WHEN length(CAST(asset_json AS BLOB))<=16777216 THEN asset_json ELSE NULL END FROM assets WHERE asset_id=?`, input.AssetId).Scan(&id, &site, &sha, &size, &kind, &state, &raw)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "资源不存在")
	try.Detail(err, mapMediaDBError, "读取资源元数据失败")
	try.RejectIf(!service && site != op.Actor.SiteID, platform.CodeForbidden, false, "资源不属于当前站点")
	try.RejectIf(!raw.Valid || s.validateAsset == nil || s.validateAsset(json.RawMessage(raw.String)) != nil, platform.CodeIntegrityError, false, "资源持久元数据不符合唯一schema")
	var asset gen.Asset
	try.RejectIf(json.Unmarshal([]byte(raw.String), &asset) != nil || asset.Ref.AssetId != id || asset.SiteId != site || asset.Ref.Sha256 != sha || asset.Ref.ByteSize != size || asset.Ref.MediaType != kind || string(asset.State) != state, platform.CodeIntegrityError, false, "资源元数据与索引不符")
	try.RejectIf(asset.State != gen.AssetStateReady || (input.Version != nil && *input.Version != asset.Ref.Version), platform.CodeNotFound, false, "指定ready资源版本不存在")
	name := s.libraryFileName(asset.SiteId, asset.Ref.Sha256)
	asset.FileName = &name
	return ReadAssetResult{Asset: asset}, nil
}

// AssetPageRequest 由严格HTTP查询转换，省略limit时归一为20。
type AssetPageRequest struct {
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor"`
}
type ListAssetsInput struct {
	GroupID *string          `json:"groupId,omitempty"`
	Page    AssetPageRequest `json:"page"`
	Kind    *gen.AssetKind   `json:"kind"`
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
	Asset      gen.Asset
	Fence      int
	Generation int
	CreatedAt  string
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

func assetListingStore(op OperationContext) (_ *localBlobStore, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || op.Actor.SessionID == "" || (!hasGrant(op.Actor.Grants, "media.read") && !hasGrant(op.Actor.Grants, "media.manage") && !hasGrant(op.Actor.Grants, "media.upload") && !hasGrant(op.Actor.Grants, "superadmin")), platform.CodeForbidden, false, "没有读取资源库的权限")
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "媒体存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "资源读取代次不匹配")
	try.RejectIf(s.listingKey == nil, platform.CodeDependencyUnavailable, true, "资源列表签名密钥未装配")
	return s, nil
}

func (s *localBlobStore) readAssetListingCursor(op OperationContext, input ListAssetsInput, unused bool) (assetListingCursor, string, error) {
	material, err := platform.CanonicalJSON(struct {
		Caller, ActorKind, Actor, Site, Epoch, Session string
		SessionRevision, PermissionRevision            int64
		Limit                                          int
		Kind                                           *gen.AssetKind
		GroupID                                        *string
		Unused                                         bool
	}{op.CallerService, op.Actor.Kind, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, op.Actor.SessionID, op.Actor.SessionRevision, op.Actor.PermissionRevision, input.Page.Limit, input.Kind, input.GroupID, unused})
	if err != nil {
		return assetListingCursor{}, "", err
	}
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
func (s *localBlobStore) readAssetListingPage(ctx context.Context, op OperationContext, input ListAssetsInput, position assetListingCursor, unused bool) (_ assetListingPage, caught error) {
	defer try.Return(&caught)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Detail(err, mapMediaDBError, "开始资源列表快照失败")
	defer tx.Rollback()
	revision, err := readAssetListingRevision(ctx, tx)
	try.Check(err)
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
		if !raw.Valid || s.validateAsset(json.RawMessage(raw.String)) != nil || json.Unmarshal([]byte(raw.String), asset) != nil || asset.Ref.AssetId != id || asset.SiteId != site || asset.Ref.Sha256 != sha || asset.Ref.ByteSize != size || asset.Ref.MediaType != mediaType || string(asset.State) != state || !fence.Valid || fence.Int64 < 0 || !generation.Valid || generation.Int64 < 0 {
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
func ListAssets(ctx context.Context, op OperationContext, input ListAssetsInput) (_ ListAssetsResult, caught error) {
	defer try.Return(&caught)
	s, err := assetListingStore(op)
	try.Check(err)
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	position, scope, err := s.readAssetListingCursor(op, input, false)
	try.Check(err)
	page, err := s.readAssetListingPage(ctx, op, input, position, false)
	try.Check(err)
	result := ListAssetsResult{Assets: make([]gen.Asset, 0, len(page.Assets))}
	for _, listed := range page.Assets {
		result.Assets = append(result.Assets, listed.Asset)
	}
	result.PageInfo, err = s.assetListingPageInfo(scope, position, page)
	try.Check(err)
	return result, nil
}

// openAssetBytes 按下载规则打开不可变原文件：
// 管理员（media.read / superadmin）可读本站任一就绪资源；知识库/模型网关按版本读已确认引用的资源；
// 其余调用方必须带正确的 sha，且这个版本出现过在已发布页面上，或正被站点配置使用。草稿引用不算公开。
// public 表示这个版本按公开规则可读、可以进共享缓存；管理员读到的若是还没发布的草稿资源则为 false，只能 no-store。
func openAssetBytes(r *http.Request, op OperationContext, assetID Identifier) (_ *os.File, _ gen.AssetVersionRef, _ bool, caught error) {
	defer try.Return(&caught)
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "资源不属于已打开数据代次")
	var site, sha, mediaType, state string
	var size, version int
	err := s.db.QueryRowContext(r.Context(), `SELECT site_id,sha256,byte_size,media_type,state,json_extract(asset_json,'$.ref.version') FROM assets WHERE asset_id=?`, assetID).Scan(&site, &sha, &size, &mediaType, &state, &version)
	try.RejectIf(errors.Is(err, sql.ErrNoRows) || (err == nil && (site != op.Actor.SiteID || state != "ready")), platform.CodeNotFound, false, "资源不存在")
	try.Detail(err, mapMediaDBError, "读取资源失败")
	admin := op.Actor.Kind == "admin" && op.Actor.SessionID != "" && (hasGrant(op.Actor.Grants, "media.read") || hasGrant(op.Actor.Grants, "superadmin"))
	// 知识库与模型网关以服务身份读取已发布资源：按版本核对，不需要公开地址里的 sha。
	service := op.Actor.Kind == "service" && (op.CallerService == "knowledge" || op.CallerService == "model-gateway")
	if !admin {
		if service {
			if wanted := r.URL.Query().Get("version"); wanted != "" && wanted != strconv.Itoa(version) {
				return nil, gen.AssetVersionRef{}, false, platform.NewError(platform.CodeNotFound, false, "资源不存在")
			}
		} else if r.URL.Query().Get("sha") != sha {
			return nil, gen.AssetVersionRef{}, false, platform.NewError(platform.CodeNotFound, false, "资源不存在")
		}
	}
	var public bool
	if service {
		err = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM reference_pin_assets p JOIN reference_sources rs ON rs.pin_id=p.pin_id WHERE p.asset_id=? AND rs.state='confirmed')`, assetID).Scan(&public)
	} else {
		// 管理员也按公开规则判定：真公开的版本才能进共享缓存，草稿资源只能 no-store，下次访问仍要过当前权限。
		err = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM public_assets WHERE asset_id=? AND sha256=?) OR EXISTS(SELECT 1 FROM reference_pin_assets p JOIN reference_sources rs ON rs.pin_id=p.pin_id WHERE p.asset_id=? AND rs.state='confirmed' AND rs.source_service='site-config')`, assetID, sha, assetID).Scan(&public)
	}
	try.Detail(err, mapMediaDBError, "核对资源引用失败")
	try.RejectIf(!admin && !public, platform.CodeNotFound, false, "资源不存在")
	file, err := os.Open(s.blobPath(site, sha))
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "资源文件缺失")
	return file, gen.AssetVersionRef{AssetId: assetID, Version: version, Sha256: sha, MediaType: mediaType, ByteSize: size}, public, nil
}

// ServeAssetBytes 输出不可变资源字节，支持单个 Range；head 为 true 时只写响应头。
func ServeAssetBytes(w http.ResponseWriter, r *http.Request, op OperationContext, assetID Identifier, head bool) error {
	file, ref, public, err := openAssetBytes(r, op, assetID)
	if err != nil {
		return err
	}
	defer file.Close()
	etag := `"` + ref.Sha256 + `"`
	byteRange := ByteRange{Start: 0, End: int64(ref.ByteSize) - 1, Total: int64(ref.ByteSize)}
	if header := r.Header.Get("Range"); header != "" {
		var ifRange *string
		if value := r.Header.Get("If-Range"); value != "" {
			ifRange = &value
		}
		parsed, parseErr := ParseByteRange(ParseByteRangeInput{Header: &header, Total: int64(ref.ByteSize), IfRange: ifRange, Etag: etag})
		if parseErr != nil {
			w.Header().Set("Content-Range", "bytes */"+strconv.Itoa(ref.ByteSize))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return nil
		}
		byteRange = parsed.Range
	}
	headers := w.Header()
	headers.Set("Content-Type", ref.MediaType)
	headers.Set("ETag", etag)
	headers.Set("Accept-Ranges", "bytes")
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	switch {
	case r.URL.Query().Get("sha") == "":
		headers.Set("Cache-Control", "private, no-store")
	case public:
		headers.Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		headers.Set("Cache-Control", "private, no-store")
	}
	if r.Header.Get("If-None-Match") == etag && !byteRange.Partial {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	length := byteRange.End - byteRange.Start + 1
	headers.Set("Content-Length", strconv.FormatInt(length, 10))
	if byteRange.Partial {
		headers.Set("Content-Range", "bytes "+strconv.FormatInt(byteRange.Start, 10)+"-"+strconv.FormatInt(byteRange.End, 10)+"/"+strconv.FormatInt(byteRange.Total, 10))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	if head {
		return nil
	}
	_, _ = io.Copy(w, io.NewSectionReader(file, byteRange.Start, length))
	return nil
}

type BuildDeliveryManifestInput struct {
	Assets             []gen.AssetVersionRef     `json:"assets"`
	PublishedReference *gen.PublishedRevisionRef `json:"publishedReference"`
	PreviewId          *Identifier               `json:"previewId"`
	PreviewToken       *string                   `json:"previewToken"`
}
type BuildDeliveryManifestResult = gen.BuildDeliveryManifestResult

// BuildDeliveryManifest 给公开页返回按 sha 寻址的不可变资源地址；资源必须就绪且与引用的 sha/版本一致。
func BuildDeliveryManifest(r *http.Request, op OperationContext, input BuildDeliveryManifestInput) (_ BuildDeliveryManifestResult, caught error) {
	defer try.Return(&caught)
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体存储未装配")
	// 草稿预览的资源不进任何缓存（合同：带 hash 的发布资源永久缓存，草稿 preview no-store）。
	policy := gen.ImmutablePublic
	if input.PreviewId != nil {
		policy = gen.PrivateNoStore
	}
	items := make([]gen.DeliveryItem, 0, len(input.Assets))
	for _, ref := range input.Assets {
		var site, sha, state, assetJSON string
		err := s.db.QueryRowContext(r.Context(), `SELECT site_id,sha256,state,asset_json FROM assets WHERE asset_id=?`, ref.AssetId).Scan(&site, &sha, &state, &assetJSON)
		try.RejectIf(errors.Is(err, sql.ErrNoRows) || (err == nil && (site != op.Actor.SiteID || state != "ready" || sha != ref.Sha256)), platform.CodeStaleResult, false, "引用的资源不存在或已变化")
		try.Detail(err, mapMediaDBError, "读取资源失败")
		item := gen.DeliveryItem{Asset: ref, Url: "/v1/assets/" + ref.AssetId + "/bytes?sha=" + sha, CachePolicy: policy, ContentDisposition: gen.DeliveryItemContentDisposition("inline"), Variants: []gen.ImageVariant{}}
		var asset gen.Asset
		if json.Unmarshal([]byte(assetJSON), &asset) == nil && !asset.Animated {
			item.Width, item.Height = asset.Width, asset.Height
			if asset.ImageVariants != nil {
				item.Variants = asset.ImageVariants
			}
		}
		items = append(items, item)
	}
	// 公开站为已发布页面要的清单：登记这些版本（连同变体）已经公开，匿名读取才放行。
	if input.PublishedReference != nil && input.PreviewId == nil && op.Actor.Kind == "service" && op.CallerService == "public-site" {
		try.Check(s.markPublic(r.Context(), items))
	}
	return BuildDeliveryManifestResult{Manifest: gen.DeliveryManifest{Items: items, PublishedReference: input.PublishedReference, PreviewId: input.PreviewId, ExpiresAt: time.Now().UTC().Add(10 * time.Minute)}}, nil
}

func (s *localBlobStore) markPublic(ctx context.Context, items []gen.DeliveryItem) (caught error) {
	defer try.Return(&caught)
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	try.Detail(err, mapMediaDBError, "开始登记公开资源失败")
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, item := range items {
		refs := []gen.AssetVersionRef{item.Asset}
		for _, variant := range item.Variants {
			refs = append(refs, variant.Asset)
		}
		for _, ref := range refs {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO public_assets(asset_id,sha256,first_public_at) VALUES(?,?,?)`, ref.AssetId, ref.Sha256, now); err != nil {
				return mapMediaDBError(err, "登记公开资源失败")
			}
		}
	}
	try.Detail(tx.Commit(), mapMediaDBError, "提交公开资源失败")
	return nil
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
	GroupID string `json:"groupId"`
}
type DeleteAssetGroupResult struct {
	Deleted bool `json:"deleted"`
}
type SetAssetGroupInput struct {
	AssetID string `json:"assetId"`
	GroupID string `json:"groupId"`
}
type SetAssetGroupResult struct {
	Updated bool `json:"updated"`
}

func ListAssetGroups(ctx context.Context, op OperationContext, input ListAssetGroupsInput) (ListAssetGroupsResult, error) {
	result := ListAssetGroupsResult{Groups: []AssetGroup{}}
	s, err := assetListingStore(op)
	if err != nil {
		return result, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT g.group_id,g.name,(SELECT COUNT(*) FROM assets a WHERE a.site_id=g.site_id AND a.state<>'deleted' AND json_extract(a.asset_json,'$.groupId')=g.group_id) FROM asset_groups g WHERE g.site_id=? ORDER BY g.created_at,g.group_id LIMIT 200`, op.Actor.SiteID)
	if err != nil {
		return result, mapMediaDBError(err, "读取资源分组失败")
	}
	defer rows.Close()
	for rows.Next() {
		var g AssetGroup
		if err = rows.Scan(&g.GroupID, &g.Name, &g.AssetCount); err != nil {
			return result, mapMediaDBError(err, "读取分组失败")
		}
		result.Groups = append(result.Groups, g)
	}
	return result, mapMediaDBError(rows.Err(), "读取分组失败")
}

func CreateAssetGroup(ctx context.Context, op OperationContext, input CreateAssetGroupInput) (_ CreateAssetGroupResult, caught error) {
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
	err = tx.QueryRowContext(work, `SELECT COUNT(*) FROM asset_groups WHERE site_id=?`, op.Actor.SiteID).Scan(&count)
	try.Detail(err, mapMediaDBError, "读取分组数量失败")
	try.RejectIf(count >= 200, platform.CodeBudgetExceeded, false, "最多200个资源分组")
	g := AssetGroup{GroupID: platform.NewIdentifier(), Name: input.Name}
	_, err = tx.ExecContext(work, `INSERT INTO asset_groups VALUES(?,?,?,?) ON CONFLICT(site_id,name) DO NOTHING`, g.GroupID, op.Actor.SiteID, g.Name, platform.Now())
	try.Detail(err, mapMediaDBError, "创建资源分组失败")
	err = tx.QueryRowContext(work, `SELECT group_id FROM asset_groups WHERE site_id=? AND name=?`, op.Actor.SiteID, g.Name).Scan(&g.GroupID)
	try.Detail(err, mapMediaDBError, "读取新分组失败")
	err = tx.Commit()
	try.Detail(err, mapMediaDBError, "提交分组失败")
	return CreateAssetGroupResult{Group: g}, nil
}

func DeleteAssetGroup(ctx context.Context, op OperationContext, input DeleteAssetGroupInput) (_ DeleteAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始删除分组失败")
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `UPDATE assets SET asset_json=json_remove(asset_json,'$.groupId') WHERE site_id=? AND json_extract(asset_json,'$.groupId')=?`, op.Actor.SiteID, input.GroupID)
	try.Detail(err, mapMediaDBError, "移出分组失败")
	_, err = tx.ExecContext(work, `DELETE FROM asset_groups WHERE site_id=? AND group_id=?`, op.Actor.SiteID, input.GroupID)
	try.Detail(err, mapMediaDBError, "删除分组失败")
	err = tx.Commit()
	try.Detail(err, mapMediaDBError, "提交删除分组失败")
	return DeleteAssetGroupResult{Deleted: true}, nil
}

func SetAssetGroup(ctx context.Context, op OperationContext, input SetAssetGroupInput) (_ SetAssetGroupResult, caught error) {
	defer try.Return(&caught)
	s := try.Value(cleanupStore(op, true))
	work, cancel := try.Pair(s.mediaWriteContext(ctx, op))
	defer cancel()
	tx, err := s.db.BeginTx(work, nil)
	try.Detail(err, mapMediaDBError, "开始移动资源失败")
	defer tx.Rollback()
	if input.GroupID != "" {
		var found int
		err = tx.QueryRowContext(work, `SELECT COUNT(*) FROM asset_groups WHERE site_id=? AND group_id=?`, op.Actor.SiteID, input.GroupID).Scan(&found)
		try.Detail(err, mapMediaDBError, "读取目标分组失败")
		try.RejectIf(found == 0, platform.CodeNotFound, false, "目标分组不存在")
	}
	result, err := tx.ExecContext(work, `UPDATE assets SET asset_json=CASE WHEN ?='' THEN json_remove(asset_json,'$.groupId') ELSE json_set(asset_json,'$.groupId',?) END WHERE site_id=? AND asset_id=? AND state='ready'`, input.GroupID, input.GroupID, op.Actor.SiteID, input.AssetID)
	try.Detail(err, mapMediaDBError, "移动资源失败")
	changed, _ := result.RowsAffected()
	try.RejectIf(changed == 0, platform.CodeNotFound, false, "资源不存在或不可移动")
	err = tx.Commit()
	try.Detail(err, mapMediaDBError, "提交移动资源失败")
	return SetAssetGroupResult{Updated: true}, nil
}

func libraryName(sha, original, mediaType string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(original), "."))
	valid := len(ext) > 0 && len(ext) <= 12
	for _, c := range ext {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			valid = false
		}
	}
	if !valid {
		ext = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/gif": "gif", "image/svg+xml": "svg", "image/avif": "avif", "video/mp4": "mp4", "video/webm": "webm", "application/pdf": "pdf", "application/json": "json", "text/plain": "txt"}[mediaType]
		if ext == "" {
			ext = "bin"
		}
	}
	return sha + "." + ext
}

func (s *localBlobStore) libraryFileName(site, sha string) string {
	if name, ok := s.blobNames.Load(site + "/" + sha); ok {
		return name.(string)
	}
	// 无元数据的PREPARED残留仍可能使用旧路径，由既有journal恢复隔离。
	return sha
}

// migrateLibraryNames 在接收请求前迁移旧文件名，不改资源ID、引用或字节。
// 同哈希共用一个文件，保留首次上传的安全后缀；重启时从元数据重建名字映射。
func (s *localBlobStore) migrateLibraryNames(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	rows, err := s.db.QueryContext(ctx, `SELECT site_id,sha256,json_extract(asset_json,'$.originalName'),media_type FROM (SELECT * FROM assets ORDER BY json_extract(asset_json,'$.createdAt'),asset_id) UNION ALL SELECT site_id,json_extract(session_json,'$.expectedSha256'),json_extract(session_json,'$.originalName'),COALESCE(json_extract(session_json,'$.mediaType'),'application/octet-stream') FROM upload_sessions WHERE state IN ('receiving','validating','completed')`)
	try.Detail(err, mapMediaDBError, "读取资源文件名迁移失败")
	type file struct{ site, sha, name, kind string }
	files := []file{}
	for rows.Next() {
		var f file
		if err = rows.Scan(&f.site, &f.sha, &f.name, &f.kind); err != nil {
			break
		}
		files = append(files, f)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	try.Detail(err, mapMediaDBError, "读取资源文件名失败")
	for _, f := range files {
		try.RejectIf(!platform.ValidIdentifier(f.site) || !platform.ValidHash(f.sha), platform.CodeIntegrityError, false, "资源路径标识不合法")
		name := libraryName(f.sha, f.name, f.kind)
		matches, e := filepath.Glob(filepath.Join(s.root, "blobs", f.site, f.sha[:2], f.sha+".*"))
		try.Detail(e, mapMediaDBError, "读取已有文件名失败")
		try.RejectIf(len(matches) > 1, platform.CodeIntegrityError, false, "同哈希存在多个物理文件，须先核对")
		if len(matches) == 1 {
			name = filepath.Base(matches[0])
		}
		if _, loaded := s.blobNames.LoadOrStore(f.site+"/"+f.sha, name); loaded {
			continue
		}
		directory := filepath.Join(s.root, "blobs", f.site, f.sha[:2])
		old := filepath.Join(directory, f.sha)
		target := filepath.Join(directory, name)
		oldInfo, e := os.Lstat(old)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		try.Detail(e, mapMediaDBError, "读取旧资源文件失败")
		try.RejectIf(!oldInfo.Mode().IsRegular(), platform.CodeIntegrityError, false, "旧资源不是普通文件")
		if _, e = os.Lstat(target); e == nil {
			return platform.NewError(platform.CodeIntegrityError, false, "资源新旧文件名同时存在，须先核对")
		} else if !errors.Is(e, os.ErrNotExist) {
			return mapMediaDBError(e, "读取目标资源文件失败")
		}
		e = os.Rename(old, target)
		try.Detail(e, mapMediaDBError, "迁移资源文件名失败")
		e = syncDirectory(directory)
		try.Check(e)
	}
	return nil
}
