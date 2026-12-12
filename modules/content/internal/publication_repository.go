package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type ReadReferenceDecisionInput struct {
	SourceOperationId Identifier `json:"sourceOperationId"`
}
type ReadReferenceDecisionResult = gen.ReadReferenceDecisionResult

// ReadReferenceDecision只返回源最小持久决定；未知、隔离与缺失都不能作为释放证据。
func ReadReferenceDecision(ctx context.Context, op OperationContext, input ReadReferenceDecisionInput) (_ ReadReferenceDecisionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "media" || op.Actor.Kind != "service" || op.Actor.SubjectID != "media", platform.CodeForbidden, false, "资源来源决定仅允许media纯服务读取")
	runtime, err := referenceRuntimeFromContext(ctx)
	try.Check(err)
	err = runtime.Store.checkRevisionScope(ctx, op)
	try.Check(err)
	tx, err := runtime.Store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	var planRaw []byte
	var state string
	err = tx.QueryRowContext(ctx, `SELECT plan_json,state FROM draft_operation_intents WHERE site_id=? AND data_epoch=? AND operation_id=? AND action='save'`, op.Actor.SiteID, op.DataEpoch, input.SourceOperationId).Scan(&planRaw, &state)
	if errors.Is(err, sql.ErrNoRows) {
		var other int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_operation_intents WHERE site_id=? AND operation_id=? AND action='save' AND data_epoch<>?`, op.Actor.SiteID, input.SourceOperationId, op.DataEpoch).Scan(&other)
		try.Replace(err, contentStorageError)
		try.RejectIf(other > 0, platform.CodeVersionMismatch, false, "资源来源决定属于其他数据代次")
		return ReadReferenceDecisionResult{}, platform.NewError(platform.CodeNotFound, false, "资源来源意图不存在")
	}
	try.Replace(err, contentStorageError)
	var plan draftOperationPlan
	try.RejectIf(decodeStorageJSON(planRaw, &plan) != nil, platform.CodeIntegrityError, false, "资源来源固定材料损坏")
	err = validateDraftOperationPlan("save", plan)
	try.Check(err)
	source := referenceSourceRecord{operation: input.SourceOperationId, action: "save", state: state, planRaw: planRaw}
	_, state, err = readCommittedReferenceSource(ctx, tx, op, source, plan)
	try.Check(err)
	// 保持JSON可见字段与公共ReferenceSourceDecision完全相同。
	result := ReadReferenceDecisionResult{State: gen.ReferenceSourceDecisionState(state), SiteId: op.Actor.SiteID, SourceOperationId: input.SourceOperationId, SourceObjectId: plan.DocumentID, SourceRevisionId: plan.RevisionID, SourceVersion: plan.SourceVersion, ReferenceDigest: plan.ReferenceDigest, DataEpoch: op.DataEpoch}
	return result, nil
}

type CommitPublicationInput struct {
	Metadata         gen.DocumentMetadata `json:"metadata"`
	Draft            DraftRevision        `json:"draft"`
	ExpectedRevision gen.Revision         `json:"expectedRevision"`
	Operation        string               `json:"operation"`
}

type CommitPublicationResult struct {
	Reference gen.PublishedRevisionRef `json:"reference"`
	History   gen.HistoryEntry         `json:"history"`
}

type publicationFacts struct {
	accountName      string
	schemaVersion    int
	referenceDigest  Hash
	referencesPinned bool
}

type publicationFactsKey struct{}

func withPublicationFacts(ctx context.Context, facts publicationFacts) context.Context {
	return context.WithValue(ctx, publicationFactsKey{}, facts)
}

func publicationFactsFrom(ctx context.Context) (publicationFacts, bool) {
	facts, ok := ctx.Value(publicationFactsKey{}).(publicationFacts)
	return facts, ok && facts.accountName != "" && facts.schemaVersion >= 1 && facts.schemaVersion <= currentBodySchemaVersion
}

// CommitPublication把当前共享草稿提交为不可变发布快照。
// 已绑定业务事务时只写入该事务；独立调用自己完成回执、CAS和提交。
func CommitPublication(ctx context.Context, op OperationContext, input CommitPublicationInput) (_ CommitPublicationResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Operation == string(gen.Rollback), platform.CodeDependencyUnavailable, true, "历史回滚尚未装配")
	if tx, ok := publicationTx(ctx); ok {
		published := try.Value(applyPublication(ctx, tx, op, input))
		return CommitPublicationResult{Reference: published.Reference, History: published.History}, nil
	}
	return commitPublicationAlone(ctx, op, input)
}

func commitPublicationAlone(ctx context.Context, op OperationContext, input CommitPublicationInput) (_ CommitPublicationResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(treeRuntimeFromContext(ctx))
	account := try.Value(authorizePublication(ctx, op, runtime, "publishDocument", input.Draft.DocumentId))
	digest := try.Value(draftRequestDigest("publication.commit", input))
	if raw, found, err := readPublicationReceipt(ctx, runtime.Reference.Store.db, op, "commit", digest, runtime); err != nil || found {
		return decodeCommitReceipt(raw, found, err)
	}
	try.RejectIf(runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "发布当前写窗口尚未装配")
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow))
	defer cancel()
	try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "发布写窗口代次已变化")
	schema := try.Value(readPublishedBodySchema(work, op, input.Draft))
	referenceDigest, referencesPinned := try.Pair(preparePublicationPin(work, op, runtime, input.Draft.DocumentId, input.Draft.RevisionId, input.ExpectedRevision, input.Metadata.PathSegment, input.Metadata.SeoDescription))
	runtime.Reference.Store.mu.Lock()
	defer runtime.Reference.Store.mu.Unlock()
	tx, err := runtime.Reference.Store.db.BeginTx(work, nil)
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	if raw, found, err := readPublicationReceipt(work, tx, op, "commit", digest, runtime); err != nil || found {
		return decodeCommitReceipt(raw, found, err)
	}
	bound := bindPublicationTx(withPublicationFacts(work, publicationFacts{accountName: account, schemaVersion: schema, referenceDigest: referenceDigest, referencesPinned: referencesPinned}), tx)
	published, err := applyPublication(bound, tx, op, input)
	try.Check(err)
	result := CommitPublicationResult{Reference: published.Reference, History: published.History}
	err = insertPublicationReceipt(work, tx, op, "commit", digest, result)
	try.Check(err)
	if err = tx.Commit(); err != nil {
		if raw, found, readErr := readPublicationReceipt(ctx, runtime.Reference.Store.db, op, "commit", digest, runtime); readErr != nil || found {
			return decodeCommitReceipt(raw, found, readErr)
		}
		return CommitPublicationResult{}, contentStorageError()
	}
	return result, nil
}

func readPublishedBodySchema(ctx context.Context, op OperationContext, draft DraftRevision) (_ int, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(treeRuntimeFromContext(ctx))
	files := runtime.Reference.Store.ConfigureRevisionStorage(RevisionStorageConfig{})
	body := try.Value(ReadRevisionBody(WithRevisionFileStore(ctx, files), op, ReadRevisionBodyInput{DocumentID: draft.DocumentId, RevisionID: draft.RevisionId, ExpectedHash: &draft.BodyHash}))
	try.RejectIf(body.Object.Sha256 != draft.BodyHash, platform.CodeIntegrityError, false, "发布正文哈希与共享草稿不一致")
	return publishedBodySchema(body.Body)
}

func decodeCommitReceipt(raw json.RawMessage, found bool, err error) (CommitPublicationResult, error) {
	if err != nil || !found {
		return CommitPublicationResult{}, err
	}
	var result CommitPublicationResult
	if decodeStorageJSON(raw, &result) != nil {
		return CommitPublicationResult{}, platform.NewError(platform.CodeIntegrityError, false, "发布提交原回执损坏")
	}
	return result, nil
}

func applyPublication(ctx context.Context, tx *sql.Tx, op OperationContext, input CommitPublicationInput) (_ PublishDocumentResult, caught error) {
	defer try.Return(&caught)
	facts, ok := publicationFactsFrom(ctx)
	try.RejectIf(!ok, platform.CodeIntegrityError, false, "发布提交缺少已核对的账户或正文版本")
	try.RejectIf(input.Draft.DocumentId != input.Metadata.DocumentId || !platform.ValidHash(input.Draft.BodyHash), platform.CodeIntegrityError, false, "发布草稿与元数据文档不一致")
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	treeRevision, documents, err := readTreeSnapshot(ctx, tx, op, runtime)
	try.Check(err)
	current, err := publicationDocument(documents, input.Metadata.DocumentId)
	try.Check(err)
	try.RejectIf(current.Revision != input.ExpectedRevision || int64(current.Revision) >= maxEditFence || int64(current.VisibilityRevision) >= maxEditFence || treeRevision >= maxEditFence, platform.CodeVersionMismatch, false, "发布修订已变化或水位耗尽")
	try.RejectIf(current.ShareImage != nil, platform.CodeDependencyUnavailable, true, "分享图发布依赖精确metadata资源引用与pin生产链，当前未装配")
	draft, referenceVersion, err := loadSharedDraft(ctx, tx, op, current.DocumentId)
	try.Check(err)
	try.RejectIf(draft.RevisionId != input.Draft.RevisionId || draft.DraftVersion != input.Draft.DraftVersion || draft.BodyHash != input.Draft.BodyHash || current.DraftRevisionId != input.Draft.RevisionId, platform.CodeVersionMismatch, false, "只能发布当前共享草稿")
	metadata := *current
	metadata.PathSegment = input.Metadata.PathSegment
	metadata.SeoDescription = input.Metadata.SeoDescription
	metadata.SeoDescriptionSource = input.Metadata.SeoDescriptionSource
	try.RejectIf(metadata.PathSegment == nil, platform.CodeValidation, false, "发布缺少英文路径，请人工填写")
	_, err = ValidatePathSegment(ctx, op, ValidatePathSegmentInput{Segment: *metadata.PathSegment, ParentId: metadata.ParentId, DocumentId: metadata.DocumentId, Documents: documents})
	try.Check(err)
	var redirects []gen.RouteTombstone
	if !sameIdentifierPointer(current.PathSegment, metadata.PathSegment) && publicationEverPublic(*current) {
		planned := try.Value(PlanOldPathRedirects(PlanOldPathRedirectsInput{DocumentId: metadata.DocumentId, Documents: documents, TreeRevision: int(treeRevision + 1)}))
		redirects = planned.Redirects
	}
	publishedAt := time.Now().UTC()
	metadata.Revision++
	metadata.VisibilityRevision++
	metadata.State = gen.DocumentMetadataStatePublished
	metadata.LastPublishedAt = &publishedAt
	reference := gen.PublishedRevisionRef{DocumentId: metadata.DocumentId, PublishedRevisionId: platform.NewIdentifier(), Revision: metadata.Revision, ContentHash: draft.BodyHash, SchemaVersion: facts.schemaVersion, DataEpoch: op.DataEpoch}
	metadata.PublishedReference = &reference
	next := slices.Clone(documents)
	for i := range next {
		if next[i].DocumentId == metadata.DocumentId {
			next[i] = metadata
		}
	}
	err = ensurePublishedAncestorPaths(next, metadata.DocumentId)
	try.Check(err)
	err = casPublicationIdentity(ctx, tx, op, treeRevision, metadata, current.Revision, string(current.State))
	try.Check(err)
	err = insertPublicationSnapshot(ctx, tx, op, reference, draft.RevisionId, metadata.VisibilityRevision)
	try.Check(err)
	operation := gen.Publish
	if historyOperationFrom(ctx) == gen.Rollback {
		operation = gen.Rollback
	}
	history := gen.HistoryEntry{HistoryId: platform.NewIdentifier(), AuthorAccountId: op.Actor.SubjectID, AuthorAccountName: facts.accountName, CreatedAt: publishedAt, CommitMirrorState: gen.HistoryEntryCommitMirrorStatePending, Operation: operation, Reference: reference}
	err = insertPublicationHistory(ctx, tx, op, metadata.DocumentId, history)
	try.Check(err)
	_, sourceVersion, err := copyPublishedReferences(ctx, tx, op, metadata.DocumentId, draft.RevisionId, reference.PublishedRevisionId, referenceVersion)
	try.Check(err)
	if len(redirects) > 0 {
		_, err = commitRedirectManifest(ctx, tx, op, redirects, next)
		try.Check(err)
	}
	listed, _, err := listPublicationReferences(ctx, tx, op, metadata.DocumentId)
	try.Check(err)
	occurred := platform.Timestamp(publishedAt.Format(time.RFC3339Nano))
	changed := publicationChangedPayload{SiteID: op.Actor.SiteID, Reference: reference, VisibilityRevision: metadata.VisibilityRevision, AuthorAccountID: op.Actor.SubjectID, OccurredAt: occurred}
	err = enqueuePublication(ctx, op, metadata.VisibilityRevision, &changed, nil, metadata.DocumentId, sourceVersion, listed)
	try.Check(err)
	err = enqueueTreeChanged(ctx, tx, op, treeRevision+1, []Identifier{metadata.DocumentId})
	try.Check(err)
	return PublishDocumentResult{Reference: reference, History: history, Warnings: []string{}}, nil
}

func publicationDocument(documents []gen.DocumentMetadata, documentID Identifier) (_ *gen.DocumentMetadata, caught error) {
	defer try.Return(&caught)
	for i := range documents {
		if documents[i].DocumentId != documentID {
			continue
		}
		try.RejectIf(documents[i].State == gen.DocumentMetadataStateTrash || documents[i].State == gen.DocumentMetadataStatePurged, platform.CodeLocked, false, "回收站或已清除文档不能发布")
		try.RejectIf(documents[i].State != gen.DocumentMetadataStateDraft && documents[i].State != gen.DocumentMetadataStatePublished, platform.CodeLocked, false, "只能发布活动文档")
		return &documents[i], nil
	}
	return nil, platform.NewError(platform.CodeNotFound, false, "发布文档不存在")
}

func publicationEverPublic(document gen.DocumentMetadata) bool {
	return document.PublishedReference != nil || document.LastPublishedAt != nil || document.State == gen.DocumentMetadataStatePublished || document.VisibilityRevision > 0
}

func loadSharedDraft(ctx context.Context, tx *sql.Tx, op OperationContext, documentID Identifier) (_ DraftRevision, _ int64, caught error) {
	defer try.Return(&caught)
	var raw []byte
	var referenceVersion int64
	err := tx.QueryRowContext(ctx, `SELECT r.result_json,d.reference_version FROM draft_heads h JOIN documents d ON d.site_id=h.site_id AND d.document_id=h.document_id JOIN committed_revisions c ON c.site_id=h.site_id AND c.document_id=h.document_id AND c.revision_id=h.revision_id AND c.data_epoch=? AND c.state='committed' JOIN draft_commit_receipts r ON r.commit_id=c.commit_id WHERE h.site_id=? AND h.document_id=?`, op.DataEpoch, op.Actor.SiteID, documentID).Scan(&raw, &referenceVersion)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeIntegrityError, false, "当前共享草稿缺少已提交正文")
	try.Replace(err, contentStorageError)
	var stored CommitDraftJournalResult
	try.RejectIf(decodeStorageJSON(raw, &stored) != nil || stored.Draft.DocumentId != documentID || stored.Draft.RevisionId == "" || !platform.ValidHash(stored.Draft.BodyHash), platform.CodeIntegrityError, false, "当前共享草稿回执损坏")
	return stored.Draft, referenceVersion, nil
}

func casPublicationIdentity(ctx context.Context, tx *sql.Tx, op OperationContext, treeRevision int64, metadata gen.DocumentMetadata, expectedRevision int, previousState string) (caught error) {
	defer try.Return(&caught)
	binding, err := tx.ExecContext(ctx, `UPDATE store_identity SET site_id=? WHERE singleton=1 AND data_epoch=? AND (site_id IS NULL OR site_id=?)`, op.Actor.SiteID, op.DataEpoch, op.Actor.SiteID)
	try.Replace(err, contentStorageError)
	err = onePublicationRow(binding, "发布站点或代次已变化")
	try.Check(err)
	updated, err := tx.ExecContext(ctx, `INSERT INTO content_tree_state(site_id,revision) VALUES(?,1) ON CONFLICT(site_id) DO UPDATE SET revision=revision+1 WHERE revision=?`, op.Actor.SiteID, treeRevision)
	try.Replace(err, contentStorageError)
	err = onePublicationRow(updated, "发布树CAS失败")
	try.Check(err)
	updated, err = tx.ExecContext(ctx, `UPDATE documents SET state=?,revision=? WHERE site_id=? AND document_id=? AND revision=? AND state=?`, string(metadata.State), metadata.Revision, op.Actor.SiteID, metadata.DocumentId, expectedRevision, previousState)
	try.Replace(err, contentStorageError)
	err = onePublicationRow(updated, "发布文档CAS失败")
	try.Check(err)
	raw, err := json.Marshal(metadata)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "发布元数据无法编码")
	_, err = tx.ExecContext(ctx, `UPDATE document_metadata SET metadata_json=? WHERE site_id=? AND document_id=?`, string(raw), op.Actor.SiteID, metadata.DocumentId)
	try.Replace(err, contentStorageError)
	return nil
}

func onePublicationRow(result sql.Result, mismatch string) error {
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return platform.NewError(platform.CodeVersionMismatch, false, "%s", mismatch)
	}
	return nil
}

func insertPublicationSnapshot(ctx context.Context, tx *sql.Tx, op OperationContext, reference gen.PublishedRevisionRef, draftRevisionID Identifier, visibility int) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO publication_snapshots(site_id,published_revision_id,document_id,draft_revision_id,content_hash,schema_version,revision,visibility_revision,data_epoch) VALUES(?,?,?,?,?,?,?,?,?)`, op.Actor.SiteID, reference.PublishedRevisionId, reference.DocumentId, draftRevisionID, reference.ContentHash, reference.SchemaVersion, reference.Revision, visibility, reference.DataEpoch)
	if err != nil {
		return contentStorageError()
	}
	return nil
}

func insertPublicationHistory(ctx context.Context, tx *sql.Tx, op OperationContext, documentID Identifier, history gen.HistoryEntry) (caught error) {
	defer try.Return(&caught)
	raw, err := json.Marshal(history.Reference)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "发布历史引用无法编码")
	_, err = tx.ExecContext(ctx, `INSERT INTO publication_history(site_id,history_id,document_id,published_revision_id,author_account_id,author_account_name,created_at,commit_mirror_state,git_commit_id,operation,reference_json) VALUES(?,?,?,?,?,?,?,?,NULL,?,?)`, op.Actor.SiteID, history.HistoryId, documentID, history.Reference.PublishedRevisionId, history.AuthorAccountId, history.AuthorAccountName, history.CreatedAt.UTC().Format(time.RFC3339Nano), string(history.CommitMirrorState), string(history.Operation), string(raw))
	try.Replace(err, contentStorageError)
	return nil
}

// preparePublicationPin在本地SQL锁之外确认非空引用。空集合不调用媒体，也不造空pin。
func preparePublicationPin(ctx context.Context, op OperationContext, runtime TreeRuntime, documentID, revisionID Identifier, expectedRevision int, manualPath, manualSEO *string) (_ Hash, _ bool, caught error) {
	defer try.Return(&caught)
	metadata, refs, sourceVersion, err := readPublicationPinMaterial(ctx, runtime.Reference.Store.db, op, documentID, revisionID)
	try.Check(err)
	_, err = publicationDocument([]gen.DocumentMetadata{metadata}, documentID)
	try.Check(err)
	try.RejectIf(metadata.Revision != expectedRevision || int64(metadata.Revision) >= maxEditFence || int64(metadata.VisibilityRevision) >= maxEditFence, platform.CodeVersionMismatch, false, "发布修订已变化或水位耗尽")
	try.RejectIf(metadata.ShareImage != nil, platform.CodeDependencyUnavailable, true, "分享图发布依赖精确metadata资源引用与pin生产链，当前未装配")
	prepared, err := PreparePublicationMetadata(ctx, op, PreparePublicationMetadataInput{Metadata: metadata, ManualPathSegment: manualPath, ManualSEO: manualSEO})
	try.Check(err)
	try.RejectIf(prepared.Metadata.PathSegment == nil, platform.CodeValidation, false, "发布缺少英文路径，请人工填写")
	return pinPublicationReferences(ctx, op, runtime, documentID, revisionID, sourceVersion, refs)
}

func readPublicationPinMaterial(ctx context.Context, db *sql.DB, op OperationContext, documentID, revisionID Identifier) (_ gen.DocumentMetadata, _ []gen.ResourceReference, _ int, caught error) {
	defer try.Return(&caught)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(metadata_json AS BLOB))<=16777216 THEN metadata_json ELSE NULL END FROM document_metadata WHERE site_id=? AND document_id=?`, op.Actor.SiteID, documentID).Scan(&raw)
	try.RejectIf(errors.Is(err, sql.ErrNoRows) || raw == nil, platform.CodeNotFound, false, "发布文档不存在")
	try.Replace(err, contentStorageError)
	var metadata gen.DocumentMetadata
	try.RejectIf(decodeStorageJSON(raw, &metadata) != nil || metadata.SiteId != op.Actor.SiteID || metadata.DocumentId != documentID, platform.CodeIntegrityError, false, "发布元数据与文档身份不一致")
	refs, sourceVersion, err := loadCurrentDraftReferences(ctx, tx, op, documentID, revisionID)
	try.Check(err)
	return metadata, refs, sourceVersion, nil
}

func loadCurrentDraftReferences(ctx context.Context, tx *sql.Tx, op OperationContext, documentID, revisionID Identifier) (_ []gen.ResourceReference, _ int, caught error) {
	defer try.Return(&caught)
	var raw []byte
	var sourceVersion int
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(references_json AS BLOB))<=16777216 THEN references_json ELSE NULL END,source_version FROM draft_resource_references WHERE site_id=? AND document_id=? AND revision_id=? AND kind='current_draft'`, op.Actor.SiteID, documentID, revisionID).Scan(&raw, &sourceVersion)
	try.RejectIf(errors.Is(err, sql.ErrNoRows) || raw == nil, platform.CodeIntegrityError, false, "当前共享草稿缺少就绪资源引用")
	try.Replace(err, contentStorageError)
	var refs []gen.ResourceReference
	try.RejectIf(decodeStorageJSON(raw, &refs) != nil, platform.CodeIntegrityError, false, "草稿资源引用损坏")
	if refs == nil {
		refs = []gen.ResourceReference{}
	}
	return refs, sourceVersion, nil
}

// loadCommittedDraftSaveOperation只读取已经committed的草稿保存来源，不另造决定。
func loadCommittedDraftSaveOperation(ctx context.Context, db *sql.DB, op OperationContext, documentID, revisionID Identifier, sourceVersion int, digest Hash) (_ Identifier, caught error) {
	defer try.Return(&caught)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	var operationID Identifier
	var planRaw []byte
	err = tx.QueryRowContext(ctx, `SELECT i.operation_id,CASE WHEN length(CAST(i.plan_json AS BLOB))<=16777216 THEN i.plan_json ELSE NULL END FROM revision_preparations p JOIN committed_revisions c ON c.commit_id=p.commit_id AND c.site_id=p.site_id AND c.document_id=p.document_id AND c.revision_id=p.revision_id AND c.data_epoch=p.data_epoch AND c.state='committed' JOIN draft_commit_receipts r ON r.commit_id=c.commit_id AND r.site_id=c.site_id AND r.data_epoch=c.data_epoch AND r.operation_id=p.operation_id JOIN draft_operation_intents i ON i.site_id=p.site_id AND i.data_epoch=p.data_epoch AND i.operation_id=p.operation_id AND i.action='save' AND i.state='committed' WHERE p.site_id=? AND p.data_epoch=? AND p.document_id=? AND p.revision_id=? AND p.state='committed'`, op.Actor.SiteID, op.DataEpoch, documentID, revisionID).Scan(&operationID, &planRaw)
	if errors.Is(err, sql.ErrNoRows) {
		var other int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM revision_preparations p JOIN draft_operation_intents i ON i.site_id=p.site_id AND i.data_epoch=p.data_epoch AND i.operation_id=p.operation_id AND i.action='save' WHERE p.site_id=? AND p.document_id=? AND p.revision_id=? AND p.data_epoch<>?`, op.Actor.SiteID, documentID, revisionID, op.DataEpoch).Scan(&other)
		try.Replace(err, contentStorageError)
		try.RejectIf(other > 0, platform.CodeVersionMismatch, false, "已提交草稿决定属于其他数据代次")
		return "", platform.NewError(platform.CodeIntegrityError, false, "当前共享草稿缺少已提交的资源决定")
	}
	try.Replace(err, contentStorageError)
	try.RejectIf(planRaw == nil, platform.CodeIntegrityError, false, "已提交草稿决定损坏")
	var plan draftOperationPlan
	try.RejectIf(decodeStorageJSON(planRaw, &plan) != nil, platform.CodeIntegrityError, false, "已提交草稿决定损坏")
	err = validateDraftOperationPlan("save", plan)
	try.Check(err)
	try.RejectIf(plan.DocumentID != documentID || plan.RevisionID != revisionID || plan.SourceVersion != sourceVersion || plan.ReferenceDigest != digest || !platform.ValidIdentifier(operationID), platform.CodeIntegrityError, false, "发布资源引用与已提交草稿决定不一致")
	return operationID, nil
}

// pinPublicationReferences只对非空就绪引用调用现有媒体客户端。失败则发布尚未开始。
func pinPublicationReferences(ctx context.Context, op OperationContext, runtime TreeRuntime, documentID, revisionID Identifier, sourceVersion int, refs []gen.ResourceReference) (_ Hash, _ bool, caught error) {
	defer try.Return(&caught)
	if len(refs) == 0 {
		return "", false, nil
	}
	for _, ref := range refs {
		try.RejectIf(ref.DocumentId != documentID || ref.SourceRevisionId != revisionID || ref.SourceVersion != sourceVersion || ref.Kind != gen.CurrentDraft || !ref.Retained, platform.CodeIntegrityError, false, "发布引用来源身份不一致")
	}
	mediaRefs, digest := try.Pair(draftMediaReferences(refs))
	sourceOperationID := try.Value(loadCommittedDraftSaveOperation(ctx, runtime.Reference.Store.db, op, documentID, revisionID, sourceVersion, digest))
	try.RejectIf(runtime.Media == nil, platform.CodeDependencyUnavailable, true, "发布资源pin依赖未装配")
	request := struct {
		draftPinMaterial
		References []draftMediaReference `json:"references"`
	}{draftPinMaterial{sourceOperationID, op.Actor.SiteID, documentID, revisionID, sourceVersion, digest}, mediaRefs}
	raw := try.Value(runtime.Media.AcquireResourceReferences(contentServiceContext(ctx, op), request))
	var response struct {
		Pin struct {
			PinID  Identifier            `json:"pinId"`
			Assets []gen.AssetVersionRef `json:"assets"`
		} `json:"pin"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || !platform.ValidIdentifier(response.Pin.PinID), platform.CodeIntegrityError, false, "资源pin响应不完整")
	wanted := map[Identifier]gen.AssetVersionRef{}
	for _, ref := range mediaRefs {
		wanted[ref.Asset.AssetId] = ref.Asset
	}
	try.RejectIf(len(wanted) != len(response.Pin.Assets), platform.CodeIntegrityError, false, "资源pin资产集合不一致")
	for _, asset := range response.Pin.Assets {
		if expected, found := wanted[asset.AssetId]; !found || expected != asset {
			return "", false, platform.NewError(platform.CodeIntegrityError, false, "资源pin资产材料不一致")
		}
		delete(wanted, asset.AssetId)
	}
	confirmed := try.Value(runtime.Media.ConfirmResourceReferences(contentServiceContext(ctx, op), struct {
		PinID            Identifier `json:"pinId"`
		SourceRevisionID Identifier `json:"sourceRevisionId"`
		SourceVersion    int        `json:"sourceVersion"`
	}{response.Pin.PinID, revisionID, sourceVersion}))
	var result struct {
		Confirmed bool `json:"confirmed"`
	}
	try.RejectIf(json.Unmarshal(confirmed, &result) != nil || !result.Confirmed, platform.CodeDependencyUnavailable, true, "资源引用确认尚未完成")
	return digest, true, nil
}

func copyPublishedReferences(ctx context.Context, tx *sql.Tx, op OperationContext, documentID, draftRevisionID, publishedRevisionID Identifier, referenceVersion int64) (_ []gen.ResourceReference, _ int, caught error) {
	defer try.Return(&caught)
	refs, sourceVersion := try.Pair(loadCurrentDraftReferences(ctx, tx, op, documentID, draftRevisionID))
	try.RejectIf(int64(sourceVersion) != referenceVersion, platform.CodeIntegrityError, false, "草稿资源引用水位与文档不一致")
	facts, ok := publicationFactsFrom(ctx)
	try.RejectIf(!ok, platform.CodeIntegrityError, false, "发布提交缺少已核对的账户或正文版本")
	if len(refs) == 0 {
		try.RejectIf(facts.referencesPinned, platform.CodeIntegrityError, false, "空发布引用不应带有资源pin")
	} else {
		_, digest, digestErr := draftMediaReferences(refs)
		try.RejectIf(digestErr != nil || !facts.referencesPinned || digest != facts.referenceDigest, platform.CodeIntegrityError, false, "发布资源引用与已确认pin不一致")
	}
	for i := range refs {
		try.RejectIf(refs[i].DocumentId != documentID || refs[i].SourceRevisionId != draftRevisionID || refs[i].SourceVersion != sourceVersion || refs[i].Kind != gen.CurrentDraft || !refs[i].Retained, platform.CodeIntegrityError, false, "草稿资源引用身份矛盾")
		refs[i].Kind = gen.CurrentPublished
		refs[i].SourceService = "content"
	}
	encoded, err := json.Marshal(refs)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "发布资源引用无法编码")
	_, err = tx.ExecContext(ctx, `UPDATE publication_resource_references SET kind='history' WHERE site_id=? AND document_id=? AND kind='current_published'`, op.Actor.SiteID, documentID)
	try.Replace(err, contentStorageError)
	_, err = tx.ExecContext(ctx, `INSERT INTO publication_resource_references(site_id,document_id,published_revision_id,revision_id,source_version,kind,references_json) VALUES(?,?,?,?,?,'current_published',?)`, op.Actor.SiteID, documentID, publishedRevisionID, draftRevisionID, sourceVersion, string(encoded))
	try.Replace(err, contentStorageError)
	return refs, sourceVersion, nil
}

func enqueuePublication(ctx context.Context, op OperationContext, visibility int, changed *publicationChangedPayload, withdrawn *publicationWithdrawnPayload, documentID Identifier, sourceVersion int, refs []gen.ResourceReference) error {
	if refs == nil {
		refs = []gen.ResourceReference{}
	}
	if len(refs) > 10000 {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "发布资源引用超过事件登记上限")
	}
	if changed != nil {
		if _, err := PublishContentEvent(ctx, op, PublishContentEventInput{Changed: changed, EventID: platform.NewIdentifier(), Revision: visibility}); err != nil {
			return err
		}
	}
	if withdrawn != nil {
		if _, err := PublishContentEvent(ctx, op, PublishContentEventInput{Withdrawn: withdrawn, EventID: platform.NewIdentifier(), Revision: visibility}); err != nil {
			return err
		}
	}
	return nil
}

func enqueueTreeChanged(ctx context.Context, tx *sql.Tx, op OperationContext, treeRevision int64, changed []Identifier) error {
	payload, err := json.Marshal(struct {
		SiteID             Identifier   `json:"siteId"`
		TreeRevision       int64        `json:"treeRevision"`
		ChangedDocumentIDs []Identifier `json:"changedDocumentIds"`
		DataEpoch          Identifier   `json:"dataEpoch"`
	}{op.Actor.SiteID, treeRevision, changed, op.DataEpoch})
	if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "文档树事件无法编码")
	}
	return outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: "content.tree.changed", EventVersion: 1, Producer: "content", SubjectID: op.Actor.SiteID, Revision: treeRevision, OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: payload})
}

func listPublicationReferences(ctx context.Context, tx *sql.Tx, op OperationContext, documentID Identifier) (_ []gen.ResourceReference, _ int, caught error) {
	defer try.Return(&caught)
	rows, err := tx.QueryContext(ctx, `SELECT revision_id,source_version,kind,CASE WHEN length(CAST(references_json AS BLOB))<=16777216 THEN references_json ELSE NULL END FROM publication_resource_references WHERE site_id=? AND document_id=? ORDER BY published_revision_id`, op.Actor.SiteID, documentID)
	try.Replace(err, contentStorageError)
	defer rows.Close()
	result := []gen.ResourceReference{}
	source := 0
	for rows.Next() {
		var revisionID Identifier
		var version int
		var kind string
		var raw []byte
		err = rows.Scan(&revisionID, &version, &kind, &raw)
		try.Replace(err, contentStorageError)
		var refs []gen.ResourceReference
		try.RejectIf(raw == nil || decodeStorageJSON(raw, &refs) != nil, platform.CodeIntegrityError, false, "发布资源引用损坏")
		for i := range refs {
			try.RejectIf(refs[i].DocumentId != documentID || refs[i].SourceRevisionId != revisionID || refs[i].SourceVersion != version || !refs[i].Retained, platform.CodeIntegrityError, false, "发布资源引用身份矛盾")
			refs[i].Kind = gen.ResourceReferenceKind(kind)
			refs[i].SourceService = "content"
			result = append(result, refs[i])
		}
		if version > source {
			source = version
		}
		try.RejectIf(len(result) > 10000, platform.CodeDependencyUnavailable, true, "发布资源引用超过事件登记上限")
	}
	err = rows.Err()
	try.Replace(err, contentStorageError)
	return result, source, nil
}

func archivePublishedReferences(ctx context.Context, tx *sql.Tx, op OperationContext, documentID Identifier) (caught error) {
	defer try.Return(&caught)
	updated, err := tx.ExecContext(ctx, `UPDATE publication_resource_references SET kind='history' WHERE site_id=? AND document_id=? AND kind='current_published'`, op.Actor.SiteID, documentID)
	try.Replace(err, contentStorageError)
	count, err := updated.RowsAffected()
	try.Replace(err, contentStorageError)
	try.RejectIf(count != 1, platform.CodeIntegrityError, false, "撤回时当前发布引用不存在")
	return nil
}

type RelayOutboxInput struct {
	BatchLimit int `json:"batchLimit"`
}
type RelayOutboxResult = platform.RelayBatchResult

// RelayRuntime仅由本域后台入口装配；不接受HTTP请求触发。
type RelayRuntime struct {
	Store       *Store
	Jobs        *gen.JobsClient
	WriteWindow platform.WriteWindowConfig
}
type relayRuntimeKey struct{}

func WithRelayRuntime(ctx context.Context, runtime RelayRuntime) context.Context {
	return context.WithValue(ctx, relayRuntimeKey{}, runtime)
}

// RelayOutbox只装配真实本域数据库和版本化jobs客户端，机制统一由平台执行。
func RelayOutbox(ctx context.Context, op OperationContext, input RelayOutboxInput) (_ RelayOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "content" || op.Actor.Kind != "service" || op.Actor.SubjectID != "content", platform.CodeForbidden, false, "事件转发仅允许本域后台服务")
	runtime, ok := ctx.Value(relayRuntimeKey{}).(RelayRuntime)
	try.RejectIf(!ok || runtime.Store == nil || runtime.Jobs == nil, platform.CodeDependencyUnavailable, true, "文档事件转发依赖未装配")
	try.Check(runtime.Store.checkRevisionScope(ctx, op))
	try.Check(releasePurgedBacklog(ctx, op, runtime))
	return outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(runtime.Store.db), outbox.NewEventPublisher(runtime.Jobs), platform.RelayConfig{BatchLimit: input.BatchLimit, PollMillis: 1000, Runtime: runtime.WriteWindow})
}

type publicationChangedPayload struct {
	SiteID             Identifier               `json:"siteId"`
	Reference          gen.PublishedRevisionRef `json:"reference"`
	VisibilityRevision int                      `json:"visibilityRevision"`
	AuthorAccountID    Identifier               `json:"authorAccountId"`
	OccurredAt         platform.Timestamp       `json:"occurredAt"`
}

type publicationWithdrawnPayload struct {
	SiteID             Identifier         `json:"siteId"`
	DocumentID         Identifier         `json:"documentId"`
	Revision           int                `json:"revision"`
	VisibilityRevision int                `json:"visibilityRevision"`
	DataEpoch          Identifier         `json:"dataEpoch"`
	Reason             string             `json:"reason"`
	OccurredAt         platform.Timestamp `json:"occurredAt"`
}

type resourceReferencesChangedPayload struct {
	SiteID              Identifier              `json:"siteId"`
	DocumentID          Identifier              `json:"documentId"`
	SourceRevision      int                     `json:"sourceRevision"`
	References          []gen.ResourceReference `json:"references"`
	RemovedReferenceIDs []Identifier            `json:"removedReferenceIds"`
	DataEpoch           Identifier              `json:"dataEpoch"`
}

type PublishContentEventInput struct {
	Changed    *publicationChangedPayload        `json:"changed"`
	Withdrawn  *publicationWithdrawnPayload      `json:"withdrawn"`
	References *resourceReferencesChangedPayload `json:"references"`
	EventID    Identifier                        `json:"eventId"`
	// Revision 是outbox排序水位。发布与撤回使用本次visibilityRevision。
	Revision int `json:"-"`
}

type PublishContentEventResult struct {
	Queued bool `json:"queued"`
}

type publicationTxKey struct{}

func bindPublicationTx(ctx context.Context, tx *sql.Tx) context.Context {
	return context.WithValue(ctx, publicationTxKey{}, tx)
}

func publicationTx(ctx context.Context) (*sql.Tx, bool) {
	tx, ok := ctx.Value(publicationTxKey{}).(*sql.Tx)
	return tx, ok && tx != nil
}

// PublishContentEvent只把一种发布载荷写入当前业务事务的outbox，不调用jobs。
func PublishContentEvent(ctx context.Context, op OperationContext, input PublishContentEventInput) (_ PublishContentEventResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.References != nil, platform.CodeValidation, false, "发布事件不能生产旧版资源引用载荷")
	tx, ok := publicationTx(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "发布事件只能写入当前业务事务")
	var payload any
	var eventType string
	var subject Identifier
	var revision int64
	occurred := platform.Now()
	switch {
	case input.Changed != nil && input.Withdrawn == nil && input.References == nil:
		payload, eventType, subject, revision, occurred = input.Changed, "content.publication.changed", input.Changed.Reference.DocumentId, int64(input.Changed.VisibilityRevision), input.Changed.OccurredAt
	case input.Withdrawn != nil && input.Changed == nil && input.References == nil:
		payload, eventType, subject, revision, occurred = input.Withdrawn, "content.publication.withdrawn", input.Withdrawn.DocumentID, int64(input.Withdrawn.VisibilityRevision), input.Withdrawn.OccurredAt
	default:
		return PublishContentEventResult{}, platform.NewError(platform.CodeValidation, false, "发布事件只能有一种发布或撤回载荷，不能生产资源引用事件")
	}
	if input.Revision > 0 {
		revision = int64(input.Revision)
	}
	raw, err := json.Marshal(payload)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "发布事件载荷无法编码")
	err = outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: input.EventID, EventType: eventType, EventVersion: 1, Producer: "content", SubjectID: subject, Revision: revision, OccurredAt: occurred, DataEpoch: op.DataEpoch, Payload: raw})
	try.Check(err)
	return PublishContentEventResult{Queued: true}, nil
}
