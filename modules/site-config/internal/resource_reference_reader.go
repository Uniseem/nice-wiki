package siteconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"sort"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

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
