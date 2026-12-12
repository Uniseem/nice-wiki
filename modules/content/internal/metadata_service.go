package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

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
func UpdateDocumentMetadata(ctx context.Context, op OperationContext, input UpdateDocumentMetadataInput) (_ UpdateDocumentMetadataResult, caught error) {
	defer try.Return(&caught)
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	err = authorizeTree(ctx, op, runtime, "content.edit", "updateDocumentMetadata")
	try.Check(err)
	err = runtime.Reference.Store.checkRevisionScope(ctx, op)
	try.Check(err)
	digest, err := draftRequestDigest("metadata.update", input)
	try.Check(err)
	if result, found, err := readMetadataReceipt(ctx, runtime.Reference.Store.db, op, digest, runtime); err != nil || found {
		return result, err
	}
	try.RejectIf(runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "元数据当前写窗口尚未装配")
	work, view, cancel, err := lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow)
	try.Check(err)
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
	treeRevision, documents, err := readTreeSnapshot(work, tx, op, runtime)
	try.Check(err)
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
	try.RejectIf(!sameMetadataAsset(current.ShareImage, input.ShareImage), platform.CodeDependencyUnavailable, true, "分享图变更依赖精确metadata资源引用与pin生产链，当前未装配")
	var redirects []gen.RouteTombstone
	if !sameIdentifierPointer(current.PathSegment, input.PathSegment) {
		planned := try.Value(PlanOldPathRedirects(PlanOldPathRedirectsInput{DocumentId: input.DocumentId, Documents: documents, TreeRevision: int(treeRevision + 1)}))
		redirects = planned.Redirects
	}
	if input.PathSegment != nil {
		_, err = ValidatePathSegment(work, op, ValidatePathSegmentInput{Segment: *input.PathSegment, ParentId: current.ParentId, DocumentId: input.DocumentId, Documents: documents})
		try.Check(err)
	}
	metadata := *current
	metadata.Title = input.Title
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
	err = ensurePublishedAncestorPaths(next, metadata.DocumentId)
	try.Check(err)
	updated, err := tx.ExecContext(work, `UPDATE content_tree_state SET revision=revision+1 WHERE site_id=? AND revision=?`, op.Actor.SiteID, treeRevision)
	try.Replace(err, contentStorageError)
	count, err := updated.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeVersionMismatch, false, "元数据树CAS失败")
	updated, err = tx.ExecContext(work, `UPDATE documents SET revision=? WHERE site_id=? AND document_id=? AND revision=?`, metadata.Revision, op.Actor.SiteID, input.DocumentId, input.ExpectedRevision)
	try.Replace(err, contentStorageError)
	count, err = updated.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeVersionMismatch, false, "元数据CAS失败")
	raw, _ := json.Marshal(metadata)
	_, err = tx.ExecContext(work, `UPDATE document_metadata SET metadata_json=? WHERE site_id=? AND document_id=?`, string(raw), op.Actor.SiteID, input.DocumentId)
	try.Replace(err, contentStorageError)
	if len(redirects) > 0 {
		stored := try.Value(commitRedirectManifest(work, tx, op, redirects, next))
		redirects = stored
	}
	if redirects == nil {
		redirects = []gen.RouteTombstone{}
	}
	result := UpdateDocumentMetadataResult{Metadata: metadata, Redirects: redirects}
	resultRaw, _ := json.Marshal(result)
	_, err = tx.ExecContext(work, `INSERT INTO metadata_operation_receipts(site_id,data_epoch,operation_id,caller_service,actor_id,request_hash,result_json,result_hash) VALUES(?,?,?,?,?,?,?,?)`, op.Actor.SiteID, op.DataEpoch, op.OperationID, op.CallerService, op.Actor.SubjectID, digest, string(resultRaw), platform.HashBytes(resultRaw))
	try.Replace(err, contentStorageError)
	payload, _ := json.Marshal(struct {
		SiteID             Identifier   `json:"siteId"`
		TreeRevision       int64        `json:"treeRevision"`
		ChangedDocumentIDs []Identifier `json:"changedDocumentIds"`
		DataEpoch          Identifier   `json:"dataEpoch"`
	}{op.Actor.SiteID, treeRevision + 1, []Identifier{input.DocumentId}, op.DataEpoch})
	err = outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: "content.tree.changed", EventVersion: 1, Producer: "content", SubjectID: op.Actor.SiteID, Revision: treeRevision + 1, OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: payload})
	try.Check(err)
	err = tx.Commit()
	try.Replace(err, contentStorageError)
	return result, nil
}

func readMetadataReceipt(ctx context.Context, q creationQuery, op OperationContext, digest Hash, runtime TreeRuntime) (_ UpdateDocumentMetadataResult, _ bool, caught error) {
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
func sameMetadataAsset(a, b *gen.AssetVersionRef) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
