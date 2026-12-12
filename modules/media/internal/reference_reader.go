package media

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/media/internal/gen"
)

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
