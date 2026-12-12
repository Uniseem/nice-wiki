package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

const referenceScanBudget = 20000

type ReferencePageRequest struct {
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor"`
}
type ListResourceReferencesInput struct {
	DocumentId *Identifier          `json:"documentId"`
	AssetId    *Identifier          `json:"assetId"`
	Page       ReferencePageRequest `json:"page"`
}
type ListResourceReferencesResult = gen.ListResourceReferencesResult

// ReferenceRuntime只装配只读来源依赖，不要求内存编辑锁或开放业务写入。
type ReferenceRuntime struct {
	Store             *Store
	Identity          *gen.IdentityClient
	SigningKey        platform.SigningKey
	validateReference func(json.RawMessage) error
	validateMetadata  func(json.RawMessage) error
}
type referenceRuntimeKey struct{}

func WithReferenceRuntime(ctx context.Context, runtime ReferenceRuntime) context.Context {
	return context.WithValue(ctx, referenceRuntimeKey{}, runtime)
}
func referenceRuntimeFromContext(ctx context.Context) (ReferenceRuntime, error) {
	runtime, ok := ctx.Value(referenceRuntimeKey{}).(ReferenceRuntime)
	if !ok || runtime.Store == nil || runtime.validateReference == nil || runtime.validateMetadata == nil {
		return runtime, platform.NewError(platform.CodeDependencyUnavailable, true, "引用来源运行依赖未装配")
	}
	return runtime, nil
}

type referenceCursor struct {
	Watermark int64 `json:"watermark"`
	Offset    int   `json:"offset"`
}

// ListResourceReferences每页均读取完整一致快照；水位变化必须从头，不能拼接不同快照。
func ListResourceReferences(ctx context.Context, op OperationContext, input ListResourceReferencesInput) (_ ListResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	runtime, err := referenceRuntimeFromContext(ctx)
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	try.Check(err)
	if op.Actor.Kind == "service" {
		try.RejectIf(op.Actor.SubjectID != op.CallerService || !slices.Contains([]string{"media", "site-config"}, op.CallerService), platform.CodeForbidden, false, "此服务不能读取文档资源来源")
	} else {
		try.RejectIf(op.CallerService != "portal" || runtime.Identity == nil, platform.CodeForbidden, false, "文档资源来源要求当前后台授权")
		resource := op.Actor.SiteID
		if input.DocumentId != nil {
			resource = *input.DocumentId
		}
		_, err = authorizeEditLock(ctx, op, runtime.Identity, "content.read", "listResourceReferences", resource)
		try.Check(err)
	}
	position, scope, err := readReferenceCursor(runtime, op, input)
	try.Check(err)
	err = runtime.Store.checkRevisionScope(ctx, op)
	try.Check(err)
	tx, err := runtime.Store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	var watermark int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM reference_scan_state WHERE singleton=1`).Scan(&watermark)
	try.Replace(err, contentStorageError)
	try.RejectIf(input.Page.Cursor != "" && position.Watermark != watermark, platform.CodeVersionMismatch, true, "引用来源水位已变化，请从第一页重新读取")
	err = validateReferenceCoverage(ctx, tx, op, runtime)
	try.Check(err)
	refs, err := readReferenceSources(ctx, tx, op, runtime)
	try.Check(err)
	_ = tx.Rollback() // 固定完整投影已读入内存，签名私钥IO不持SQL。
	selected := make([]gen.ResourceReference, 0)
	for _, ref := range refs {
		if input.DocumentId != nil && ref.DocumentId != *input.DocumentId {
			continue
		}
		if input.AssetId != nil && ref.Asset.AssetId != *input.AssetId {
			continue
		}
		selected = append(selected, ref)
	}
	slices.SortFunc(selected, func(a, b gen.ResourceReference) int { return strings.Compare(referenceSortKey(a), referenceSortKey(b)) })
	try.RejectIf(position.Offset > len(selected), platform.CodeValidation, false, "引用游标位置不可用")
	end := min(position.Offset+input.Page.Limit, len(selected))
	result := ListResourceReferencesResult{References: selected[position.Offset:end], Watermark: int(watermark), PageInfo: gen.PageInfo{HasMore: end < len(selected)}}
	if result.PageInfo.HasMore {
		raw, _ := json.Marshal(referenceCursor{Watermark: watermark, Offset: end})
		cursor := try.Value(serviceauth.SignCursor(runtime.SigningKey, scope, raw))
		result.PageInfo.NextCursor = &cursor
	}
	return result, nil
}

func readReferenceCursor(runtime ReferenceRuntime, op OperationContext, input ListResourceReferencesInput) (referenceCursor, string, error) {
	binding, _ := platform.CanonicalJSON(struct {
		Caller, Kind, Actor, Site, Epoch, Session string
		SessionRevision, PermissionRevision       int64
		Document, Asset                           *Identifier
		Limit                                     int
	}{op.CallerService, op.Actor.Kind, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, op.Actor.SessionID, op.Actor.SessionRevision, op.Actor.PermissionRevision, input.DocumentId, input.AssetId, input.Page.Limit})
	scope := "content.references.v1:" + platform.HashBytes(binding)
	position := referenceCursor{}
	if input.Page.Cursor != "" {
		raw, err := serviceauth.VerifyCursor(runtime.SigningKey, scope, input.Page.Cursor)
		if err != nil {
			return position, "", err
		}
		if decodeStorageJSON(raw, &position) != nil || position.Watermark < 1 || position.Offset < 1 || position.Offset > referenceScanBudget {
			return position, "", platform.NewError(platform.CodeValidation, false, "引用分页游标载荷不可用")
		}
	}
	return position, scope, nil
}

// validateReferenceCoverage拒绝缺索引、缺资格或尚无生产者的已发布/分享图来源，不能把未知当空。
func validateReferenceCoverage(ctx context.Context, tx *sql.Tx, op OperationContext, runtime ReferenceRuntime) (caught error) {
	defer try.Return(&caught)
	var epoch string
	var site sql.NullString
	try.Replace(tx.QueryRowContext(ctx, `SELECT data_epoch,site_id FROM store_identity WHERE singleton=1`).Scan(&epoch, &site), contentStorageError)
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "引用来源数据代次已变化")
	try.RejectIf(site.Valid && site.String != op.Actor.SiteID, platform.CodeForbidden, false, "引用来源站点不匹配")
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN length(CAST(metadata_json AS BLOB))<=16777216 THEN metadata_json ELSE NULL END FROM document_metadata WHERE site_id=? LIMIT ?`, op.Actor.SiteID, referenceScanBudget+1)
	try.Replace(err, contentStorageError)
	count := 0
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			rows.Close()
			return contentStorageError()
		}
		count++
		if count > referenceScanBudget {
			rows.Close()
			return platform.NewError(platform.CodeDependencyUnavailable, true, "文档资源来源完整扫描超出登记预算")
		}
		if runtime.validateMetadata(raw) != nil {
			rows.Close()
			return platform.NewError(platform.CodeIntegrityError, false, "文档元数据来源不符合唯一schema")
		}
	}
	err = rows.Err()
	rows.Close()
	try.Replace(err, contentStorageError)
	var unknown int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM documents d LEFT JOIN document_metadata m ON m.site_id=d.site_id AND m.document_id=d.document_id LEFT JOIN draft_heads h ON h.site_id=d.site_id AND h.document_id=d.document_id LEFT JOIN draft_resource_references f ON f.site_id=h.site_id AND f.document_id=h.document_id AND f.revision_id=h.revision_id AND f.kind='current_draft' WHERE d.site_id=? AND (m.document_id IS NULL OR h.document_id IS NULL OR f.document_id IS NULL OR d.reference_version<1 OR f.source_version<>d.reference_version OR json_extract(m.metadata_json,'$.siteId') IS NOT d.site_id OR json_extract(m.metadata_json,'$.documentId') IS NOT d.document_id OR json_extract(m.metadata_json,'$.draftRevisionId') IS NOT h.revision_id OR json_extract(m.metadata_json,'$.state') IS NOT d.state OR json_extract(m.metadata_json,'$.shareImage') IS NOT NULL OR d.state NOT IN ('draft','trash','published','purged') OR (d.state<>'published' AND json_extract(m.metadata_json,'$.publishedReference') IS NOT NULL) OR (json_extract(m.metadata_json,'$.lastPublishedAt') IS NOT NULL AND NOT EXISTS (SELECT 1 FROM publication_history y WHERE y.site_id=d.site_id AND y.document_id=d.document_id)) OR (d.state='published' AND (json_extract(m.metadata_json,'$.publishedReference.documentId') IS NOT d.document_id OR NOT EXISTS (SELECT 1 FROM publication_snapshots s WHERE s.site_id=d.site_id AND s.published_revision_id=json_extract(m.metadata_json,'$.publishedReference.publishedRevisionId') AND s.document_id=d.document_id AND s.content_hash=json_extract(m.metadata_json,'$.publishedReference.contentHash') AND s.schema_version=json_extract(m.metadata_json,'$.publishedReference.schemaVersion') AND s.revision=json_extract(m.metadata_json,'$.publishedReference.revision') AND s.visibility_revision=json_extract(m.metadata_json,'$.visibilityRevision') AND s.data_epoch=json_extract(m.metadata_json,'$.publishedReference.dataEpoch') AND EXISTS (SELECT 1 FROM committed_revisions c WHERE c.site_id=s.site_id AND c.document_id=s.document_id AND c.revision_id=s.draft_revision_id AND c.state='committed' AND c.data_epoch=s.data_epoch)) OR NOT EXISTS (SELECT 1 FROM publication_history y WHERE y.site_id=d.site_id AND y.published_revision_id=json_extract(m.metadata_json,'$.publishedReference.publishedRevisionId')) OR NOT EXISTS (SELECT 1 FROM publication_resource_references p WHERE p.site_id=d.site_id AND p.document_id=d.document_id AND p.published_revision_id=json_extract(m.metadata_json,'$.publishedReference.publishedRevisionId') AND p.kind='current_published'))))`, op.Actor.SiteID).Scan(&unknown)
	try.Replace(err, contentStorageError)
	try.RejectIf(unknown != 0, platform.CodeDependencyUnavailable, true, "引用来源存在缺失或尚未支持的发布及元数据资格")
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM publication_resource_references p LEFT JOIN document_metadata m ON m.site_id=p.site_id AND m.document_id=p.document_id WHERE p.site_id=? AND (json_extract(m.metadata_json,'$.documentId') IS NOT p.document_id OR NOT EXISTS (SELECT 1 FROM publication_snapshots s WHERE s.site_id=p.site_id AND s.published_revision_id=p.published_revision_id AND s.document_id=p.document_id AND s.draft_revision_id=p.revision_id) OR (p.kind='current_published' AND (json_extract(m.metadata_json,'$.state') IS NOT 'published' OR json_extract(m.metadata_json,'$.publishedReference.publishedRevisionId') IS NOT p.published_revision_id)))`, op.Actor.SiteID).Scan(&unknown)
	try.Replace(err, contentStorageError)
	try.RejectIf(unknown != 0, platform.CodeDependencyUnavailable, true, "已发布资源引用与当前快照不一致")
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM committed_revisions c LEFT JOIN revision_preparations p ON p.commit_id=c.commit_id LEFT JOIN draft_commit_receipts r ON r.commit_id=c.commit_id LEFT JOIN draft_operation_intents i ON i.site_id=p.site_id AND i.data_epoch=p.data_epoch AND i.operation_id=p.operation_id LEFT JOIN draft_resource_references f ON f.site_id=c.site_id AND f.document_id=c.document_id AND f.revision_id=c.revision_id WHERE c.site_id=? AND (c.data_epoch<>? OR p.commit_id IS NULL OR r.commit_id IS NULL OR i.operation_id IS NULL OR f.document_id IS NULL)`, op.Actor.SiteID, op.DataEpoch).Scan(&unknown)
	try.Replace(err, contentStorageError)
	try.RejectIf(unknown != 0, platform.CodeIntegrityError, false, "已提交正文缺少完整引用来源资格")
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_resource_references f LEFT JOIN documents d ON d.site_id=f.site_id AND d.document_id=f.document_id LEFT JOIN committed_revisions c ON c.site_id=f.site_id AND c.document_id=f.document_id AND c.revision_id=f.revision_id LEFT JOIN draft_heads h ON h.site_id=f.site_id AND h.document_id=f.document_id WHERE f.site_id=? AND (d.document_id IS NULL OR c.commit_id IS NULL OR c.data_epoch<>? OR (f.kind='current_draft' AND (f.revision_id<>h.revision_id OR f.source_version<>d.reference_version)) OR (f.kind='history' AND f.revision_id=h.revision_id))`, op.Actor.SiteID, op.DataEpoch).Scan(&unknown)
	try.Replace(err, contentStorageError)
	try.RejectIf(unknown != 0, platform.CodeIntegrityError, false, "资源引用索引缺正文资格或当前历史分类矛盾")
	return nil
}

type referenceSourceRecord struct {
	operation     Identifier
	action, state string
	planRaw       []byte
}

func readReferenceSources(ctx context.Context, tx *sql.Tx, op OperationContext, runtime ReferenceRuntime) (_ []gen.ResourceReference, caught error) {
	defer try.Return(&caught)
	rows, err := tx.QueryContext(ctx, `SELECT operation_id,action,state FROM draft_operation_intents WHERE site_id=? AND data_epoch=? AND (state IN ('pending','committed') OR EXISTS (SELECT 1 FROM revision_preparations p JOIN committed_revisions c ON c.commit_id=p.commit_id WHERE p.site_id=draft_operation_intents.site_id AND p.data_epoch=draft_operation_intents.data_epoch AND p.operation_id=draft_operation_intents.operation_id)) ORDER BY operation_id LIMIT ?`, op.Actor.SiteID, op.DataEpoch, referenceScanBudget+1)
	try.Replace(err, contentStorageError)
	sources := make([]referenceSourceRecord, 0)
	for rows.Next() {
		var source referenceSourceRecord
		if err = rows.Scan(&source.operation, &source.action, &source.state); err != nil {
			rows.Close()
			return nil, contentStorageError()
		}
		sources = append(sources, source)
	}
	err = rows.Err()
	rows.Close()
	try.Replace(err, contentStorageError)
	try.RejectIf(len(sources) > referenceScanBudget, platform.CodeDependencyUnavailable, true, "引用来源完整扫描超出登记预算")
	// 彻底删除并已发出空集合释放事件的文档，它的草稿与发布引用不再占用资源；还没补发的旧文档照旧计入。
	released, err := queryIdentifiers(ctx, tx, `SELECT document_id FROM purged_reference_releases WHERE site_id=?`, op.Actor.SiteID)
	try.Check(err)
	purged := make(map[Identifier]bool, len(released))
	for _, id := range released {
		purged[id] = true
	}
	result := make([]gen.ResourceReference, 0)
	seen := make(map[string]bool)
	for _, source := range sources {
		err = tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(plan_json AS BLOB))<=16777216 THEN plan_json ELSE NULL END FROM draft_operation_intents WHERE site_id=? AND data_epoch=? AND operation_id=?`, op.Actor.SiteID, op.DataEpoch, source.operation).Scan(&source.planRaw)
		try.Replace(err, contentStorageError)
		var plan draftOperationPlan
		try.RejectIf(decodeStorageJSON(source.planRaw, &plan) != nil, platform.CodeIntegrityError, false, "引用来源固定意图损坏")
		err = validateDraftOperationPlan(source.action, plan)
		try.Check(err)
		for _, ref := range plan.References {
			try.RejectIf(ref.DocumentId != plan.DocumentID || ref.SourceRevisionId != plan.RevisionID || ref.SourceVersion != plan.SourceVersion || ref.Kind != gen.CurrentDraft || !ref.Retained, platform.CodeIntegrityError, false, "固定意图引用身份或分类矛盾")
		}
		if source.action == "save" {
			_, digest, err := draftMediaReferences(plan.References)
			try.RejectIf(err != nil || digest != plan.ReferenceDigest, platform.CodeIntegrityError, false, "引用来源正文索引与预留摘要矛盾")
		}
		refs, state := try.Pair(readCommittedReferenceSource(ctx, tx, op, source, plan))
		if state == "aborted" || state == "rejected" || purged[plan.DocumentID] {
			continue
		}
		for _, ref := range refs {
			raw, err := json.Marshal(ref)
			try.RejectIf(err != nil || runtime.validateReference(raw) != nil, platform.CodeIntegrityError, false, "引用来源条目不符合唯一schema")
			key := referenceSortKey(ref)
			try.RejectIf(seen[key], platform.CodeIntegrityError, false, "引用来源身份重复")
			seen[key] = true
			result = append(result, ref)
			try.RejectIf(len(result) > referenceScanBudget, platform.CodeDependencyUnavailable, true, "引用来源完整集合超出登记预算")
		}
	}
	published, err := readPublicationReferences(ctx, tx, op, runtime)
	try.Check(err)
	for _, ref := range published {
		if purged[ref.DocumentId] {
			continue
		}
		raw, err := json.Marshal(ref)
		try.RejectIf(err != nil || runtime.validateReference(raw) != nil, platform.CodeIntegrityError, false, "已发布引用来源条目不符合唯一schema")
		key := referenceSortKey(ref)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, ref)
		try.RejectIf(len(result) > referenceScanBudget, platform.CodeDependencyUnavailable, true, "引用来源完整集合超出登记预算")
	}
	return result, nil
}

func readPublicationReferences(ctx context.Context, tx *sql.Tx, op OperationContext, runtime ReferenceRuntime) (_ []gen.ResourceReference, caught error) {
	defer try.Return(&caught)
	rows, err := tx.QueryContext(ctx, `SELECT document_id,revision_id,source_version,kind,CASE WHEN length(CAST(references_json AS BLOB))<=16777216 THEN references_json ELSE NULL END FROM publication_resource_references WHERE site_id=? ORDER BY document_id,published_revision_id LIMIT ?`, op.Actor.SiteID, referenceScanBudget+1)
	try.Replace(err, contentStorageError)
	defer rows.Close()
	result := make([]gen.ResourceReference, 0)
	rowsSeen := 0
	for rows.Next() {
		var documentID, revisionID Identifier
		var sourceVersion int
		var kind string
		var raw []byte
		err = rows.Scan(&documentID, &revisionID, &sourceVersion, &kind, &raw)
		try.Replace(err, contentStorageError)
		rowsSeen++
		try.RejectIf(rowsSeen > referenceScanBudget, platform.CodeDependencyUnavailable, true, "已发布引用来源完整扫描超出登记预算")
		var refs []gen.ResourceReference
		try.RejectIf(raw == nil || decodeStorageJSON(raw, &refs) != nil, platform.CodeIntegrityError, false, "已发布引用来源损坏")
		for i := range refs {
			service, _ := refs[i].SourceService.(string)
			try.RejectIf(service != "content" || refs[i].DocumentId != documentID || refs[i].SourceRevisionId != revisionID || refs[i].SourceVersion != sourceVersion || !refs[i].Retained, platform.CodeIntegrityError, false, "已发布引用来源身份矛盾")
			refs[i].Kind = gen.ResourceReferenceKind(kind)
			result = append(result, refs[i])
		}
	}
	err = rows.Err()
	try.Replace(err, contentStorageError)
	return result, nil
}

func readCommittedReferenceSource(ctx context.Context, tx *sql.Tx, op OperationContext, source referenceSourceRecord, plan draftOperationPlan) (_ []gen.ResourceReference, _ string, caught error) {
	defer try.Return(&caught)
	var preparedRaw, receiptRaw, refsRaw []byte
	var sourceVersion int
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT p.result_json,r.result_json,CASE WHEN length(CAST(f.references_json AS BLOB))<=16777216 THEN f.references_json ELSE NULL END,f.source_version,f.kind FROM committed_revisions c JOIN revision_preparations p ON p.commit_id=c.commit_id AND p.site_id=c.site_id AND p.document_id=c.document_id AND p.revision_id=c.revision_id AND p.data_epoch=c.data_epoch JOIN draft_commit_receipts r ON r.commit_id=c.commit_id AND r.site_id=c.site_id AND r.data_epoch=c.data_epoch JOIN draft_resource_references f ON f.site_id=c.site_id AND f.document_id=c.document_id AND f.revision_id=c.revision_id WHERE c.site_id=? AND c.data_epoch=? AND c.document_id=? AND c.revision_id=? AND p.operation_id=? AND r.operation_id=?`, op.Actor.SiteID, op.DataEpoch, plan.DocumentID, plan.RevisionID, source.operation, source.operation).Scan(&preparedRaw, &receiptRaw, &refsRaw, &sourceVersion, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		var count int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM committed_revisions WHERE site_id=? AND document_id=? AND revision_id=?`, op.Actor.SiteID, plan.DocumentID, plan.RevisionID).Scan(&count)
		try.Replace(err, contentStorageError)
		try.RejectIf(count != 0 || source.state == "committed", platform.CodeIntegrityError, false, "引用来源已提交但完整资格缺失")
		if source.state == "aborted" || source.state == "rejected" {
			return nil, source.state, nil
		}
		try.RejectIf(source.state != "pending", platform.CodeIntegrityError, false, "引用来源决定未知")
		refs := slices.Clone(plan.References)
		for i := range refs {
			refs[i].Kind = gen.ResourceReferenceKind("pending_pin")
			refs[i].Retained = true
		}
		return refs, "pending", nil
	}
	try.Replace(err, contentStorageError)
	// COMMITTED是不可撤销历史决定；正文后来隔离不撤销精确资格/原回执/refs保护。
	var prepared WriteRevisionFileResult
	var receipt CommitDraftJournalResult
	var refs []gen.ResourceReference
	expected, _ := platform.CanonicalJSON(plan.References)
	try.RejectIf(decodeStorageJSON(preparedRaw, &prepared) != nil || decodeStorageJSON(receiptRaw, &receipt) != nil || decodeStorageJSON(refsRaw, &refs) != nil, platform.CodeIntegrityError, false, "引用来源提交材料损坏")
	actual, _ := platform.CanonicalJSON(refs)
	try.RejectIf(!sameStoredDraft(prepared.Draft, receipt.Draft) || receipt.Draft.DocumentId != plan.DocumentID || receipt.Draft.RevisionId != plan.RevisionID || receipt.Draft.BodyHash != plan.BodyHash || receipt.Draft.DraftVersion != plan.ExpectedDraftVersion+1 || sourceVersion != plan.SourceVersion || string(expected) != string(actual) || (kind != "current_draft" && kind != "history"), platform.CodeIntegrityError, false, "引用来源资格与正文索引矛盾")
	for i := range refs {
		try.RejectIf(refs[i].DocumentId != plan.DocumentID || refs[i].SourceRevisionId != plan.RevisionID || refs[i].SourceVersion != plan.SourceVersion || refs[i].Kind != gen.CurrentDraft || !refs[i].Retained, platform.CodeIntegrityError, false, "引用条目来源身份矛盾")
		refs[i].Kind = gen.ResourceReferenceKind(kind)
	}
	return refs, "committed", nil
}
func referenceSortKey(ref gen.ResourceReference) string {
	return ref.DocumentId + "\x00" + ref.SourceRevisionId + "\x00" + strconv.Itoa(ref.SourceVersion) + "\x00" + string(ref.Kind) + "\x00" + ref.BlockId + "\x00" + ref.Asset.AssetId + "\x00" + strconv.Itoa(ref.Asset.Version)
}

type CollectResourceReferencesInput struct {
	DocumentID    Identifier                `json:"documentId"`
	RevisionID    Identifier                `json:"revisionId"`
	SourceVersion gen.Revision              `json:"sourceVersion"`
	Body          DocumentBody              `json:"body"`
	Kind          gen.ResourceReferenceKind `json:"kind"`
}

type CollectResourceReferencesResult struct {
	References []gen.ResourceReference `json:"references"`
}

type resourceAssetKey struct {
	assetID Identifier
	version gen.Revision
}

type resourceSourceKey struct {
	blockID Identifier
	asset   resourceAssetKey
}

type resourceReferenceCollector struct {
	input      CollectResourceReferencesInput
	references []gen.ResourceReference
	assets     map[resourceAssetKey]gen.AssetVersionRef
	seen       map[resourceSourceKey]bool
}

// CollectResourceReferences 按正文前序抽取精确引用；当前稿、发布稿和历史由调用方分类。
func CollectResourceReferences(input CollectResourceReferencesInput) (_ CollectResourceReferencesResult, caught error) {
	defer try.Return(&caught)
	value := try.Value(bodyJSONValue(input.Body))
	collector := resourceReferenceCollector{
		input: input, references: make([]gen.ResourceReference, 0),
		assets: make(map[resourceAssetKey]gen.AssetVersionRef), seen: make(map[resourceSourceKey]bool),
	}
	for _, child := range value.(map[string]any)["content"].([]any) {
		try.Check(collector.visitReferenceNode(child.(map[string]any)))
	}
	return CollectResourceReferencesResult{References: collector.references}, nil
}

func (collector *resourceReferenceCollector) visitReferenceNode(node map[string]any) (caught error) {
	defer try.Return(&caught)
	attrs, _ := node["attrs"].(map[string]any)
	blockID, _ := attrs["blockId"].(string)
	var assets []any
	switch node["type"] {
	case "image", "attachment":
		assets = []any{attrs["asset"]}
	case "drawing":
		assets = []any{attrs["scene"], attrs["lightSVG"], attrs["darkSVG"]}
	case "video":
		source := attrs["source"].(map[string]any)
		if source["kind"] == "uploaded" {
			assets = append(assets, source["asset"])
		} else {
			assets = append(assets, source["snapshot"].(map[string]any)["cover"])
		}
		assets = append(assets, attrs["poster"])
	}
	for _, asset := range assets {
		try.Check(collector.appendResourceReference(blockID, asset))
	}
	children, _ := node["content"].([]any)
	for _, child := range children {
		try.Check(collector.visitReferenceNode(child.(map[string]any)))
	}
	return nil
}

func (collector *resourceReferenceCollector) appendResourceReference(blockID Identifier, value any) (caught error) {
	defer try.Return(&caught)
	if value == nil {
		return nil
	}
	object := value.(map[string]any)
	version, err := strconv.Atoi(object["version"].(json.Number).String())
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "资源版本不能表示为服务修订号")
	asset := gen.AssetVersionRef{
		AssetId: object["assetId"].(string), Version: version,
		Sha256: object["sha256"].(string), ByteSize: contentInteger(object["byteSize"]), MediaType: object["mediaType"].(string),
	}
	assetKey := resourceAssetKey{assetID: asset.AssetId, version: asset.Version}
	if previous, found := collector.assets[assetKey]; found && previous != asset {
		return platform.NewError(platform.CodeIntegrityError, false, "同一资源版本的哈希、长度或媒体类型不一致")
	}
	collector.assets[assetKey] = asset
	sourceKey := resourceSourceKey{blockID: blockID, asset: assetKey}
	if collector.seen[sourceKey] {
		return nil
	}
	try.RejectIf(len(collector.references) == 10000, platform.CodeValidation, false, "正文资源引用超过10000项")
	collector.seen[sourceKey] = true
	collector.references = append(collector.references, gen.ResourceReference{
		SourceService: "content", DocumentId: collector.input.DocumentID, SourceRevisionId: collector.input.RevisionID,
		SourceVersion: collector.input.SourceVersion, Kind: collector.input.Kind, BlockId: blockID, Asset: asset, Retained: true,
	})
	return nil
}
