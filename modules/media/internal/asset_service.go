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

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

type ReadAssetInput struct {
	AssetId Identifier    `json:"assetId" path:"assetId"`
	Version *gen.Revision `json:"version" query:"version"`
}
type ReadAssetResult = gen.ReadAssetResult

// ReadAsset 只读当前真实ready元数据；指定版本不存在时不构造历史。
func ReadAsset(ctx context.Context, op platform.OperationContext, input ReadAssetInput) (_ ReadAssetResult, caught error) {
	defer try.Return(&caught)
	service := op.Actor.Kind == "service" && slices.Contains([]string{"content", "site-config", "public-site", "localization", "knowledge", "model-gateway"}, op.CallerService)
	try.RejectIf(!service && (op.Actor.Kind != "admin" || op.Actor.SessionID == "" || (!slices.Contains(op.Actor.Grants, "media.read") && !slices.Contains(op.Actor.Grants, "media.upload") && !slices.Contains(op.Actor.Grants, "media.manage") && !slices.Contains(op.Actor.Grants, "superadmin"))), platform.CodeForbidden, false, "没有读取资源元数据的权限")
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
	var asset gen.Asset
	try.RejectIf(json.Unmarshal([]byte(raw.String), &asset) != nil || !raw.Valid || asset.SiteId != site, platform.CodeIntegrityError, false, "资源元数据与索引不符")
	try.RejectIf(asset.State != gen.AssetStateReady || (input.Version != nil && *input.Version != asset.Ref.Version), platform.CodeNotFound, false, "指定ready资源版本不存在")
	name := s.libraryFileName(asset.SiteId, asset.Ref.Sha256)
	asset.FileName = &name
	return ReadAssetResult{Asset: asset}, nil
}

// openAssetBytes 按下载规则打开不可变原文件：
// 管理员（media.read / superadmin）可读本站任一就绪资源；知识库/模型网关按版本读已确认引用的资源；
// 其余调用方必须带正确的 sha，且这个版本出现过在已发布页面上，或正被站点配置使用。草稿引用不算公开。
// public 表示这个版本按公开规则可读、可以进共享缓存；管理员读到的若是还没发布的草稿资源则为 false，只能 no-store。
func openAssetBytes(r *http.Request, op platform.OperationContext, assetID Identifier) (_ *os.File, _ gen.AssetVersionRef, _ bool, caught error) {
	defer try.Return(&caught)
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体存储未装配")
	try.RejectIf(op.DataEpoch != s.openedEpoch, platform.CodeVersionMismatch, false, "资源不属于已打开数据代次")
	var site, sha, mediaType, state string
	var size, version int
	err := s.db.QueryRowContext(r.Context(), `SELECT site_id,sha256,byte_size,media_type,state,json_extract(asset_json,'$.ref.version') FROM assets WHERE asset_id=?`, assetID).Scan(&site, &sha, &size, &mediaType, &state, &version)
	try.RejectIf(errors.Is(err, sql.ErrNoRows) || (err == nil && (site != op.Actor.SiteID || state != "ready")), platform.CodeNotFound, false, "资源不存在")
	try.Detail(err, mapMediaDBError, "读取资源失败")
	admin := op.Actor.Kind == "admin" && op.Actor.SessionID != "" && (slices.Contains(op.Actor.Grants, "media.read") || slices.Contains(op.Actor.Grants, "superadmin"))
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

// ReadAssetBytes 与HeadAssetBytes供HTTP处理函数绑定，字节响应由传输层输出。
type ReadAssetBytesInput struct {
	Writer  http.ResponseWriter `json:"-"`
	Request *http.Request       `json:"-"`
	AssetId Identifier          `json:"assetId"`
	Version *gen.Revision       `json:"version,omitempty"`
	Range   *string             `json:"rangeHeader,omitempty"`
	IfRange *string             `json:"ifRange,omitempty"`
}
type ReadAssetBytesResult struct{}
type HeadAssetBytesInput struct {
	Writer  http.ResponseWriter `json:"-"`
	Request *http.Request       `json:"-"`
	AssetId Identifier          `json:"assetId"`
}
type HeadAssetBytesResult struct{}

func ReadAssetBytes(ctx context.Context, op platform.OperationContext, input ReadAssetBytesInput) (ReadAssetBytesResult, error) {
	input.Request = input.Request.WithContext(ctx)
	return ReadAssetBytesResult{}, ServeAssetBytes(input.Writer, input.Request, op, input.AssetId, false)
}

func HeadAssetBytes(ctx context.Context, op platform.OperationContext, input HeadAssetBytesInput) (HeadAssetBytesResult, error) {
	input.Request = input.Request.WithContext(ctx)
	return HeadAssetBytesResult{}, ServeAssetBytes(input.Writer, input.Request, op, input.AssetId, true)
}

// ServeAssetBytes 输出不可变资源字节，支持单个 Range；head 为 true 时只写响应头。
func ServeAssetBytes(w http.ResponseWriter, r *http.Request, op platform.OperationContext, assetID Identifier, head bool) (caught error) {
	defer try.Return(&caught)
	file, ref, public := try.Triple(openAssetBytes(r, op, assetID))
	defer file.Close()
	deadline := time.Now().UTC().Add(10 * time.Minute)
	if requestDeadline, ok := r.Context().Deadline(); ok && requestDeadline.Before(deadline) {
		deadline = requestDeadline
	}
	if operationDeadline, err := platform.ParseTimestamp(op.Deadline); err == nil && operationDeadline.Before(deadline) {
		deadline = operationDeadline
	}
	streamCtx, stop := context.WithDeadline(r.Context(), deadline)
	defer stop()
	_, release := try.Pair(try.Value(mediaStore(op)).acquireReaderLease(streamCtx, op, ref, deadline))
	defer release()
	r = r.WithContext(streamCtx)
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
func BuildDeliveryManifest(ctx context.Context, op platform.OperationContext, input BuildDeliveryManifestInput) (_ BuildDeliveryManifestResult, caught error) {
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
		err := s.db.QueryRowContext(ctx, `SELECT site_id,sha256,state,asset_json FROM assets WHERE asset_id=?`, ref.AssetId).Scan(&site, &sha, &state, &assetJSON)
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
		try.Check(s.markPublic(ctx, items))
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
			try.Detail(platform.Exec(ctx, tx, `INSERT OR IGNORE INTO public_assets(asset_id,sha256,first_public_at) VALUES(?,?,?)`, ref.AssetId, ref.Sha256, now), mapMediaDBError, "登记公开资源失败")
		}
	}
	try.Detail(tx.Commit(), mapMediaDBError, "提交公开资源失败")
	return nil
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
		try.Detail(os.Rename(old, target), mapMediaDBError, "迁移资源文件名失败")
		try.Check(syncDirectory(directory))
	}
	return nil
}
