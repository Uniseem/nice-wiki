package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type CreateDocumentInput = gen.CreateDocumentInput
type CreateDocumentResult = gen.CreateDocumentResult

func CreateDocument(ctx context.Context, op platform.OperationContext, input CreateDocumentInput) (_ CreateDocumentResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(draftRuntimeFromContext(ctx))
	try.RejectIf(runtime.Identity == nil || runtime.SiteConfig == nil, platform.CodeDependencyUnavailable, true, "创建文档授权或站点配置未装配")
	try.Value(authorizeEditLock(ctx, op, runtime.Identity, "content.edit", "createDocument", op.Actor.SiteID))
	digest := try.Value(draftRequestDigest("create", input))
	record, found := try.Pair(runtime.Store.readDraftOperation(ctx, op, "create", digest))
	if found && record.State == "committed" {
		var result CreateDocumentResult
		if decodeStorageJSON(record.Result, &result) != nil {
			return result, platform.NewError(platform.CodeIntegrityError, false, "创建文档原回执损坏")
		}
		return result, nil
	}
	body := DocumentBody{Type: "doc", SchemaVersion: currentBodySchemaVersion, Content: []gen.Block{}}
	if !found {
		language, _, err := readDraftSiteConfig(ctx, op, runtime)
		try.Check(err)
		plan := try.Value(runtime.Store.planDocumentCreation(ctx, op, input, language, body))
		work, cancel := try.Pair(draftWriteContext(ctx, op, runtime))
		record, err = runtime.Store.prepareDraftOperation(work, op, draftOperation{Action: "create", RequestHash: digest, Plan: plan})
		cancel()
		try.Check(err)
	}
	if record.State == "committed" {
		var result CreateDocumentResult
		if decodeStorageJSON(record.Result, &result) != nil {
			return result, platform.NewError(platform.CodeIntegrityError, false, "创建文档原回执损坏")
		}
		return result, nil
	}
	try.RejectIf(record.State != "pending", platform.CodeConflict, false, "创建文档意图已终止")
	// 重试先复用持久IDs与CAS快照，不重新生成文档或初始语言。
	_, limit := try.Pair(readDraftSiteConfig(ctx, op, runtime))
	draft := try.Value(executeDraftCommit(ctx, op, runtime, record, body, limit))
	return CreateDocumentResult{Metadata: *record.Plan.Metadata, Draft: draft}, nil
}

func draftWriteContext(ctx context.Context, op platform.OperationContext, runtime DraftRuntime) (_ context.Context, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow))
	if view.DataEpoch != op.DataEpoch || runtime.Store.epoch != op.DataEpoch {
		cancel()
		return nil, nil, platform.NewError(platform.CodeVersionMismatch, false, "草稿安全窗口代次已变化")
	}
	return work, cancel, nil
}
func contentServiceContext(ctx context.Context, op platform.OperationContext) context.Context {
	op.CallerService = "content"
	op.Actor = platform.AuthContext{Kind: "service", SubjectID: "content", SiteID: op.Actor.SiteID, Grants: []string{}, ExpiresAt: op.Deadline}
	return platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
}
func readDraftSiteConfig(ctx context.Context, op platform.OperationContext, runtime DraftRuntime) (_ string, _ int64, caught error) {
	defer try.Return(&caught)
	raw := try.Value(runtime.SiteConfig.ReadSiteConfig(contentServiceContext(ctx, op)))
	var response struct {
		Config struct {
			SiteID         Identifier `json:"siteId"`
			BaseLanguage   string     `json:"baseLanguage"`
			Initialized    bool       `json:"initialized"`
			ResourceLimits struct {
				MaxDocumentBytes int64 `json:"maxDocumentBytes"`
			} `json:"resourceLimits"`
		} `json:"config"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || response.Config.SiteID != op.Actor.SiteID || !response.Config.Initialized || response.Config.BaseLanguage == "" || response.Config.ResourceLimits.MaxDocumentBytes < 1024 || response.Config.ResourceLimits.MaxDocumentBytes > maxBodyBytes, platform.CodeDependencyUnavailable, true, "草稿站点配置权威不可用")
	return response.Config.BaseLanguage, response.Config.ResourceLimits.MaxDocumentBytes, nil
}

func (s *Store) planDocumentCreation(ctx context.Context, op platform.OperationContext, input CreateDocumentInput, language string, body DocumentBody) (_ draftOperationPlan, caught error) {
	defer try.Return(&caught)
	try.Check(s.checkRevisionScope(ctx, op))
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	treeRevision, documents := try.Pair(readCreationTree(ctx, tx, op.Actor.SiteID, nil))
	id, revision := platform.NewIdentifier(), platform.NewIdentifier()
	metadata := gen.DocumentMetadata{DocumentId: id, SiteId: op.Actor.SiteID, ParentId: input.ParentId, Title: input.Title, SourceLanguage: language, SeoDescriptionSource: "pending", State: "draft", Revision: 1, VisibilityRevision: 0, DraftRevisionId: revision}
	siblings := make([]gen.DocumentMetadata, 0)
	for _, document := range documents {
		if sameIdentifierPointer(document.ParentId, input.ParentId) && document.State != "purged" {
			siblings = append(siblings, document)
		}
	}
	sort.Slice(siblings, func(i, j int) bool { return siblings[i].OrderKey < siblings[j].OrderKey })
	position := len(siblings)
	if input.BeforeDocumentId != nil {
		position = -1
		for i, document := range siblings {
			if document.DocumentId == *input.BeforeDocumentId {
				position = i
				break
			}
		}
		try.RejectIf(position < 0, platform.CodeValidation, false, "相邻文档不是当前父节点的子节点")
	}
	lower, upper := "", ""
	if position > 0 {
		lower = siblings[position-1].OrderKey
	}
	if position < len(siblings) {
		upper = siblings[position].OrderKey
	}
	metadata.OrderKey, err = fractionalDocumentOrder(lower, upper)
	try.Check(err)
	if input.ParentId != nil {
		parentFound := false
		for _, document := range documents {
			if document.DocumentId == *input.ParentId {
				parentFound = true
				try.RejectIf(document.State != "draft" && document.State != "published", platform.CodeLocked, false, "父文档已在回收站或已清空")
			}
		}
		try.RejectIf(!parentFound, platform.CodeNotFound, false, "父文档不存在")
	}
	documents = append(documents, metadata)
	try.Value(EnsureTreeAcyclic(EnsureTreeAcyclicInput{Documents: documents}))
	canonical := try.Value(CanonicalizeBody(CanonicalizeBodyInput{Body: body}))
	return draftOperationPlan{DocumentID: id, RevisionID: revision, BodyHash: canonical.ContentHash, Metadata: &metadata, ExpectedTreeRevision: treeRevision, ExpectedReferenceVersion: 0, SourceVersion: 1, BlockIDs: []Identifier{}, References: []gen.ResourceReference{}, MediaReferences: []draftMediaReference{}}, nil
}

type creationQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readCreationTree(ctx context.Context, q creationQuery, siteID Identifier, validateMetadata func(json.RawMessage) error) (_ int64, _ []gen.DocumentMetadata, caught error) {
	defer try.Return(&caught)
	var version int64
	err := q.QueryRowContext(ctx, `SELECT revision FROM content_tree_state WHERE site_id=?`, siteID).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, nil, contentStorageError()
	}
	limit, activeScan := -1, 0
	if validateMetadata != nil {
		limit, activeScan = 10001, 1
	}
	documents := make([]gen.DocumentMetadata, 0)
	for rows, queryErr := range platform.Rows(q.QueryContext(ctx, `SELECT d.document_id,d.state,d.revision,CASE WHEN length(CAST(m.metadata_json AS BLOB))<=16777216 THEN m.metadata_json ELSE NULL END,EXISTS(SELECT 1 FROM document_quarantines q WHERE q.site_id=d.site_id AND q.document_id=d.document_id) FROM documents d LEFT JOIN document_metadata m ON m.site_id=d.site_id AND m.document_id=d.document_id WHERE d.site_id=? AND (?=0 OR d.state<>'purged') LIMIT ?`, siteID, activeScan, limit)) {
		try.Replace(queryErr, contentStorageError)
		var id Identifier
		var state string
		var revision int
		var raw []byte
		var quarantined bool
		if rows.Scan(&id, &state, &revision, &raw, &quarantined) != nil {
			return 0, nil, contentStorageError()
		}
		try.RejectIf(validateMetadata != nil && validateMetadata(raw) != nil, platform.CodeIntegrityError, false, "文档树持久元数据不符合唯一schema")
		var metadata gen.DocumentMetadata
		try.RejectIf(decodeStorageJSON(raw, &metadata) != nil || metadata.DocumentId != id || metadata.SiteId != siteID || string(metadata.State) != state || metadata.Revision != revision || quarantined, platform.CodeIntegrityError, false, "文档树元数据或隔离状态不允许创建")
		documents = append(documents, metadata)
		try.RejectIf(validateMetadata != nil && len(documents) > 10000, platform.CodeDependencyUnavailable, true, "完整文档树超过登记扫描预算")
	}
	try.RejectIf(len(documents) > 0 && version == 0, platform.CodeIntegrityError, false, "文档树缺少站点版本权威")
	return version, documents, nil
}

// fractionalDocumentOrder使用有界字典序中点；饱和时明确冲突，后续排序用例另行重排。
func fractionalDocumentOrder(lower, upper string) (_ string, caught error) {
	defer try.Return(&caught)
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	originalUpper := upper
	prefix := ""
	for i := 0; i < 128; i++ {
		lo, hi := 0, len(alphabet)-1
		if i < len(lower) {
			lo = strings.IndexByte(alphabet, lower[i])
			try.RejectIf(lo < 0, platform.CodeIntegrityError, false, "文档顺序key格式损坏")
		}
		if i < len(upper) {
			hi = strings.IndexByte(alphabet, upper[i])
			try.RejectIf(hi < 0, platform.CodeIntegrityError, false, "文档顺序key格式损坏")
		}
		if hi-lo > 1 {
			value := prefix + string(alphabet[(lo+hi)/2])
			if (lower == "" || value > lower) && (originalUpper == "" || value < originalUpper) {
				return value, nil
			}
			break
		}
		prefix += string(alphabet[lo])
		if lo < hi {
			upper = ""
		}
	}
	return "", platform.NewError(platform.CodeConflict, false, "文档顺序key已饱和，需要显式重排")
}
func (t *draftCommitTransaction) validateCreateTransaction(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	plan := t.store.record.Plan
	site := t.request.Operation.Actor.SiteID
	version, documents := try.Pair(readCreationTree(ctx, t.tx, site, nil))
	try.RejectIf(version != plan.ExpectedTreeRevision || version >= maxEditFence, platform.CodeVersionMismatch, false, "创建文档时站点树版本已变化")
	for _, document := range documents {
		try.RejectIf(document.DocumentId == plan.DocumentID, platform.CodeConflict, false, "创建文档ID已存在")
		try.RejectIf(plan.Metadata.ParentId != nil && document.DocumentId == *plan.Metadata.ParentId && document.State != "draft" && document.State != "published", platform.CodeLocked, false, "创建文档父节点已删除")
	}
	documents = append(documents, *plan.Metadata)
	_, err := EnsureTreeAcyclic(EnsureTreeAcyclicInput{Documents: documents})
	return err
}

// DocumentEditState只来自私有权威行，绝不根据待保存请求猜建文档。
type DocumentEditState struct {
	SiteID, DocumentID    Identifier
	State                 string
	Revision, DeleteFence int64
	ReferenceVersion      int64
	Quarantined           bool
}

// ReadDocumentEditState不持SQL事务跨后续IO；调用方持同doc mutex至短事务结束。
func (s *Store) ReadDocumentEditState(ctx context.Context, op platform.OperationContext, documentID Identifier) (_ DocumentEditState, caught error) {
	defer try.Return(&caught)
	try.Check(s.checkRevisionScope(ctx, op))
	state := DocumentEditState{SiteID: op.Actor.SiteID, DocumentID: documentID}
	err := s.db.QueryRowContext(ctx, `SELECT d.state,d.revision,d.delete_fence,d.reference_version,EXISTS(SELECT 1 FROM document_quarantines q WHERE q.site_id=d.site_id AND q.document_id=d.document_id) FROM documents d WHERE d.site_id=? AND d.document_id=?`, op.Actor.SiteID, documentID).Scan(&state.State, &state.Revision, &state.DeleteFence, &state.ReferenceVersion, &state.Quarantined)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "文档不存在")
	try.Replace(err, contentStorageError)
	return state, nil
}

type UpdateDocumentMetadataInput struct {
	DocumentId       Identifier           `json:"documentId"`
	Title            string               `json:"title"`
	PathSegment      *string              `json:"pathSegment"`
	SeoDescription   *string              `json:"seoDescription"`
	ShareImage       *gen.AssetVersionRef `json:"shareImage"`
	ExpectedRevision int                  `json:"expectedRevision"`
}
type UpdateDocumentMetadataResult = gen.UpdateDocumentMetadataResult

// UpdateDocumentMetadata只提交已明确的编辑分支；manifest/资源引用变更未知时失败关闭。
func UpdateDocumentMetadata(ctx context.Context, op platform.OperationContext, input UpdateDocumentMetadataInput) (_ UpdateDocumentMetadataResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(treeRuntimeFromContext(ctx))
	try.Check(authorizeTree(ctx, op, runtime, "content.edit", "updateDocumentMetadata"))
	try.Check(runtime.Reference.Store.checkRevisionScope(ctx, op))
	digest := try.Value(draftRequestDigest("metadata.update", input))
	if result, found, err := readMetadataReceipt(ctx, runtime.Reference.Store.db, op, digest, runtime); err != nil || found {
		return result, err
	}
	try.RejectIf(runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "元数据当前写窗口尚未装配")
	try.Check(validateShareImage(ctx, op, runtime, input.ShareImage))
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow))
	defer cancel()
	try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "元数据写窗口代次已变化")
	runtime.Reference.Store.mu.Lock()
	defer runtime.Reference.Store.mu.Unlock()
	tx, err := runtime.Reference.Store.db.BeginTx(work, nil)
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	if result, found, err := readMetadataReceipt(work, tx, op, digest, runtime); err != nil || found {
		return result, err
	}
	treeRevision, documents := try.Pair(readTreeSnapshot(work, tx, op, runtime))
	var current *gen.DocumentMetadata
	for i := range documents {
		if documents[i].DocumentId == input.DocumentId {
			current = &documents[i]
			break
		}
	}
	try.RejectIf(current == nil, platform.CodeNotFound, false, "元数据文档不存在")
	try.RejectIf(current.State != "draft" && current.State != "published", platform.CodeLocked, false, "只能编辑活动文档元数据")
	try.RejectIf(current.Revision != input.ExpectedRevision || int64(current.Revision) >= maxEditFence || treeRevision >= maxEditFence, platform.CodeVersionMismatch, false, "元数据修订已变化或水位耗尽")
	var redirects []gen.RouteTombstone
	if !sameIdentifierPointer(current.PathSegment, input.PathSegment) {
		planned := try.Value(PlanOldPathRedirects(PlanOldPathRedirectsInput{DocumentId: input.DocumentId, Documents: documents, TreeRevision: int(treeRevision + 1)}))
		redirects = planned.Redirects
	}
	if input.PathSegment != nil {
		try.Value(ValidatePathSegment(work, op, ValidatePathSegmentInput{Segment: *input.PathSegment, ParentId: current.ParentId, DocumentId: input.DocumentId, Documents: documents}))
	}
	metadata := *current
	metadata.Title = input.Title
	metadata.ShareImage = input.ShareImage
	metadata.PathSegment = input.PathSegment
	metadata.SeoDescription = input.SeoDescription
	metadata.SeoDescriptionSource = "pending"
	if input.SeoDescription != nil {
		metadata.SeoDescriptionSource = "manual"
	}
	metadata.Revision++
	next := slices.Clone(documents)
	for i := range next {
		if next[i].DocumentId == metadata.DocumentId {
			next[i] = metadata
		}
	}
	try.Check(ensurePublishedAncestorPaths(next, metadata.DocumentId))
	updated, err := tx.ExecContext(work, `UPDATE content_tree_state SET revision=revision+1 WHERE site_id=? AND revision=?`, op.Actor.SiteID, treeRevision)
	try.Replace(err, contentStorageError)
	count, err := updated.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeVersionMismatch, false, "元数据树CAS失败")
	updated, err = tx.ExecContext(work, `UPDATE documents SET revision=? WHERE site_id=? AND document_id=? AND revision=?`, metadata.Revision, op.Actor.SiteID, input.DocumentId, input.ExpectedRevision)
	try.Replace(err, contentStorageError)
	count, err = updated.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeVersionMismatch, false, "元数据CAS失败")
	raw, _ := json.Marshal(metadata)
	try.Replace(platform.Exec(work, tx, `UPDATE document_metadata SET metadata_json=? WHERE site_id=? AND document_id=?`, string(raw), op.Actor.SiteID, input.DocumentId), contentStorageError)
	if len(redirects) > 0 {
		stored := try.Value(commitRedirectManifest(work, tx, op, redirects, next))
		redirects = stored
	}
	if redirects == nil {
		redirects = []gen.RouteTombstone{}
	}
	result := UpdateDocumentMetadataResult{Metadata: metadata, Redirects: redirects}
	resultRaw, _ := json.Marshal(result)
	try.Replace(platform.Exec(work, tx, `INSERT INTO metadata_operation_receipts(site_id,data_epoch,operation_id,caller_service,actor_id,request_hash,result_json,result_hash) VALUES(?,?,?,?,?,?,?,?)`, op.Actor.SiteID, op.DataEpoch, op.OperationID, op.CallerService, op.Actor.SubjectID, digest, string(resultRaw), platform.HashBytes(resultRaw)), contentStorageError)
	payload, _ := json.Marshal(struct {
		SiteID             Identifier   `json:"siteId"`
		TreeRevision       int64        `json:"treeRevision"`
		ChangedDocumentIDs []Identifier `json:"changedDocumentIds"`
		DataEpoch          Identifier   `json:"dataEpoch"`
	}{op.Actor.SiteID, treeRevision + 1, []Identifier{input.DocumentId}, op.DataEpoch})
	try.Check(outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: "content.tree.changed", EventVersion: 1, Producer: "content", SubjectID: op.Actor.SiteID, Revision: treeRevision + 1, OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: payload}))
	try.Replace(tx.Commit(), contentStorageError)
	return result, nil
}

func readMetadataReceipt(ctx context.Context, q creationQuery, op platform.OperationContext, digest Hash, runtime TreeRuntime) (_ UpdateDocumentMetadataResult, _ bool, caught error) {
	defer try.Return(&caught)
	var caller, actor string
	var stored, resultHash Hash
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT caller_service,actor_id,request_hash,result_json,result_hash FROM metadata_operation_receipts WHERE site_id=? AND data_epoch=? AND operation_id=?`, op.Actor.SiteID, op.DataEpoch, op.OperationID).Scan(&caller, &actor, &stored, &raw, &resultHash)
	if errors.Is(err, sql.ErrNoRows) {
		return UpdateDocumentMetadataResult{}, false, nil
	}
	try.Replace(err, contentStorageError)
	try.RejectIf(caller != op.CallerService || actor != op.Actor.SubjectID || stored != digest, platform.CodeConflict, false, "元数据操作身份或摘要与原回执冲突")
	var result UpdateDocumentMetadataResult
	if platform.HashBytes(raw) != resultHash || runtime.validateResult["metadata"](raw) != nil || decodeStorageJSON(raw, &result) != nil {
		return result, false, platform.NewError(platform.CodeIntegrityError, false, "元数据完整原回执损坏")
	}
	return result, true, nil
}
func validateShareImage(ctx context.Context, op platform.OperationContext, runtime TreeRuntime, image *gen.AssetVersionRef) (caught error) {
	defer try.Return(&caught)
	if image == nil {
		return nil
	}
	try.RejectIf(runtime.Media == nil, platform.CodeDependencyUnavailable, true, "分享图校验依赖未装配")
	raw := try.Value(runtime.Media.ReadAsset(contentServiceContext(ctx, op), image.AssetId, url.Values{"version": {strconv.Itoa(image.Version)}}))
	var result struct {
		Asset struct {
			SiteId Identifier          `json:"siteId"`
			Ref    gen.AssetVersionRef `json:"ref"`
		} `json:"asset"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Asset.SiteId != op.Actor.SiteID || result.Asset.Ref != *image || !strings.HasPrefix(result.Asset.Ref.MediaType, "image/"), platform.CodeValidation, false, "分享图不是当前站点的可用图片版本")
	return nil
}
