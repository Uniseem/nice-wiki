package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type TrashDocumentInput struct {
	DocumentId            Identifier  `json:"documentId"`
	IncludeSubtree        bool        `json:"includeSubtree"`
	ReplacementDocumentId *Identifier `json:"replacementDocumentId"`
	ExpectedRevision      int         `json:"expectedRevision"`
	ExpectedTreeRevision  int         `json:"expectedTreeRevision"`
}
type TrashDocumentResult = gen.TrashDocumentResult

type RestoreDocumentInput struct {
	DocumentId       Identifier  `json:"documentId"`
	ParentId         *Identifier `json:"parentId"`
	PathSegment      *string     `json:"pathSegment"`
	ExpectedRevision int         `json:"expectedRevision"`
}
type RestoreDocumentResult = gen.RestoreDocumentResult

type PurgeDocumentsInput struct {
	DocumentIds           []Identifier `json:"documentIds"`
	ExpectedTrashRevision int          `json:"expectedTrashRevision"`
	ConfirmationHash      Hash         `json:"confirmationHash"`
}
type PurgeDocumentsResult = gen.PurgeDocumentsResult

// writeTreeTx 取写窗口、站点锁并开事务，读取同快照的文档树；调用方负责 Commit。
func writeTreeTx(ctx context.Context, op OperationContext, runtime TreeRuntime) (work context.Context, tx *sql.Tx, version int64, documents []gen.DocumentMetadata, done func(), err error) {
	if runtime.WriteWindow == nil {
		return nil, nil, 0, nil, nil, platform.NewError(platform.CodeDependencyUnavailable, true, "当前写窗口尚未装配")
	}
	work, view, cancel, err := lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow)
	if err != nil {
		return nil, nil, 0, nil, nil, err
	}
	if view.DataEpoch != op.DataEpoch {
		cancel()
		return nil, nil, 0, nil, nil, platform.NewError(platform.CodeVersionMismatch, false, "写窗口代次已变化")
	}
	store := runtime.Reference.Store
	store.mu.Lock()
	tx, err = store.db.BeginTx(work, nil)
	if err != nil {
		store.mu.Unlock()
		cancel()
		return nil, nil, 0, nil, nil, contentStorageError()
	}
	done = func() { _ = tx.Rollback(); store.mu.Unlock(); cancel() }
	version, documents, err = readTreeSnapshot(work, tx, op, runtime)
	if err != nil {
		done()
		return nil, nil, 0, nil, nil, err
	}
	return work, tx, version, documents, done, nil
}

func isActive(d gen.DocumentMetadata) bool {
	return d.State == gen.DocumentMetadataStateDraft || d.State == gen.DocumentMetadataStatePublished
}

// TrashDocument 把文档（可含子树）移入回收站；已发布的先撤回公开，并按选择留下 410 或跳转。
func TrashDocument(ctx context.Context, op OperationContext, input TrashDocumentInput) (_ TrashDocumentResult, caught error) {
	defer try.Return(&caught)
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	_, err = authorizePublication(ctx, op, runtime, "trashDocument", input.DocumentId)
	try.Check(err)
	work, tx, version, documents, done, err := writeTreeTx(ctx, op, runtime)
	try.Check(err)
	defer done()
	try.RejectIf(version != int64(input.ExpectedTreeRevision), platform.CodeVersionMismatch, false, "文档树版本已变化")
	byID := map[Identifier]gen.DocumentMetadata{}
	children := map[Identifier][]Identifier{}
	for _, d := range documents {
		byID[d.DocumentId] = d
		if d.ParentId != nil && isActive(d) {
			children[*d.ParentId] = append(children[*d.ParentId], d.DocumentId)
		}
	}
	root, found := byID[input.DocumentId]
	try.RejectIf(!found, platform.CodeNotFound, false, "文档不存在")
	try.RejectIf(!isActive(root), platform.CodeLocked, false, "文档已在回收站")
	try.RejectIf(int(root.Revision) != input.ExpectedRevision, platform.CodeVersionMismatch, false, "文档修订已变化")
	try.RejectIf(len(children[root.DocumentId]) > 0 && !input.IncludeSubtree, platform.CodeConflict, false, "该文档含子文档，请选择同时删除子树")
	if input.ReplacementDocumentId != nil {
		replacement, ok := byID[*input.ReplacementDocumentId]
		try.RejectIf(!ok || !isActive(replacement) || replacement.DocumentId == root.DocumentId, platform.CodeValidation, false, "替代文档必须是另一篇活动文档")
	}
	var order []Identifier
	var collect func(Identifier)
	collect = func(id Identifier) {
		order = append(order, id)
		for _, c := range children[id] {
			collect(c)
		}
	}
	collect(root.DocumentId)
	try.RejectIf(input.ReplacementDocumentId != nil && slices.Contains(order, *input.ReplacementDocumentId), platform.CodeValidation, false, "替代文档不能在被删除的子树内")
	paths, err := canonicalDocumentPaths(documents)
	try.Check(err)
	pathOf := map[Identifier]string{}
	for p, id := range paths {
		pathOf[id] = p
	}
	now := platform.Now()
	next := slices.Clone(documents)
	var tombstones []gen.RouteTombstone
	bound := bindPublicationTx(work, tx)
	revision := version
	for _, id := range order {
		current := byID[id]
		metadata := current
		wasPublished := current.State == gen.DocumentMetadataStatePublished && current.PublishedReference != nil
		metadata.State = gen.DocumentMetadataStateTrash
		trashedAt, _ := time.Parse(time.RFC3339Nano, string(now))
		metadata.TrashedAt = &trashedAt
		metadata.Revision++
		if wasPublished {
			metadata.PublishedReference = nil
			metadata.VisibilityRevision++
		}
		err = casPublicationIdentity(work, tx, op, revision, metadata, current.Revision, string(current.State))
		try.Check(err)
		revision++
		for i := range next {
			if next[i].DocumentId == id {
				next[i] = metadata
			}
		}
		if wasPublished {
			err = archivePublishedReferences(work, tx, op, id)
			try.Check(err)
			refs, sourceVersion := try.Pair(listPublicationReferences(work, tx, op, id))
			withdrawn := publicationWithdrawnPayload{SiteID: op.Actor.SiteID, DocumentID: id, Revision: metadata.Revision, VisibilityRevision: metadata.VisibilityRevision, DataEpoch: op.DataEpoch, Reason: "trashed", OccurredAt: now}
			err = enqueuePublication(bound, op, metadata.VisibilityRevision, nil, &withdrawn, id, sourceVersion, refs)
			try.Check(err)
			if path, ok := pathOf[id]; ok {
				tomb := gen.RouteTombstone{OldPath: path, DocumentId: id, Status: gen.RouteTombstoneStatus("gone"), Revision: int(revision)}
				if input.ReplacementDocumentId != nil {
					tomb.Status = gen.RouteTombstoneStatus("redirect")
					tomb.TargetDocumentId = input.ReplacementDocumentId
				}
				tombstones = append(tombstones, tomb)
			}
		}
	}
	stored, err := commitRedirectManifest(work, tx, op, tombstones, next)
	try.Check(err)
	err = enqueueTreeChanged(bound, tx, op, revision, order)
	try.Check(err)
	err = tx.Commit()
	try.Replace(err, contentStorageError)
	if stored == nil {
		stored = []gen.RouteTombstone{}
	}
	return TrashDocumentResult{TrashedDocumentIds: order, Tombstones: stored}, nil
}

// RestoreDocument 把回收站里的文档恢复为草稿，放到指定父节点下并重新指定路径。
func RestoreDocument(ctx context.Context, op OperationContext, input RestoreDocumentInput) (_ RestoreDocumentResult, caught error) {
	defer try.Return(&caught)
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	_, err = authorizePublication(ctx, op, runtime, "restoreDocument", input.DocumentId)
	try.Check(err)
	work, tx, version, documents, done, err := writeTreeTx(ctx, op, runtime)
	try.Check(err)
	defer done()
	var current *gen.DocumentMetadata
	for i := range documents {
		if documents[i].DocumentId == input.DocumentId {
			current = &documents[i]
		}
	}
	try.RejectIf(current == nil, platform.CodeNotFound, false, "文档不存在")
	try.RejectIf(current.State != gen.DocumentMetadataStateTrash, platform.CodeLocked, false, "只能恢复回收站里的文档")
	try.RejectIf(int(current.Revision) != input.ExpectedRevision, platform.CodeVersionMismatch, false, "文档修订已变化")
	if input.ParentId != nil {
		parentOK := false
		for _, d := range documents {
			if d.DocumentId == *input.ParentId && isActive(d) {
				parentOK = true
			}
		}
		try.RejectIf(!parentOK, platform.CodeLocked, false, "目标父文档不是活动文档")
	}
	metadata := *current
	metadata.State = gen.DocumentMetadataStateDraft
	metadata.TrashedAt = nil
	metadata.ParentId = input.ParentId
	// 不填新路径时沿用删除前的路径；从未设过路径的草稿恢复后仍没有路径，首次发布时再定。
	if input.PathSegment != nil {
		metadata.PathSegment = input.PathSegment
	}
	metadata.Revision++
	siblings := []gen.DocumentMetadata{}
	for _, d := range documents {
		if d.DocumentId != metadata.DocumentId && isActive(d) && sameIdentifierPointer(d.ParentId, input.ParentId) {
			siblings = append(siblings, d)
		}
	}
	sort.Slice(siblings, func(i, j int) bool { return siblings[i].OrderKey < siblings[j].OrderKey })
	lower := ""
	if len(siblings) > 0 {
		lower = siblings[len(siblings)-1].OrderKey
	}
	metadata.OrderKey, err = fractionalDocumentOrder(lower, "")
	try.Check(err)
	candidate := slices.Clone(documents)
	for i := range candidate {
		if candidate[i].DocumentId == metadata.DocumentId {
			candidate[i] = metadata
		}
	}
	if metadata.PathSegment != nil {
		_, err = validatePathSnapshot(ValidatePathSegmentInput{Segment: *metadata.PathSegment, ParentId: metadata.ParentId, DocumentId: metadata.DocumentId, Documents: candidate})
		try.Check(err)
	}
	err = casPublicationIdentity(work, tx, op, version, metadata, current.Revision, string(current.State))
	try.Check(err)
	err = enqueueTreeChanged(bindPublicationTx(work, tx), tx, op, version+1, []Identifier{metadata.DocumentId})
	try.Check(err)
	err = tx.Commit()
	try.Replace(err, contentStorageError)
	return RestoreDocumentResult{Metadata: metadata, MissingAssets: []Identifier{}}, nil
}

// PurgeDocuments 只有超管能彻底删除回收站文档：元数据留下 purged 墓碑，正文文件由后续清理回收。
func PurgeDocuments(ctx context.Context, op OperationContext, input PurgeDocumentsInput) (_ PurgeDocumentsResult, caught error) {
	defer try.Return(&caught)
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	try.RejectIf(op.CallerService != "portal" || op.Actor.Kind != "admin" || !slices.Contains(op.Actor.Grants, "superadmin"), platform.CodeForbidden, false, "只有超级管理员能彻底删除")
	_, err = authorizePublication(ctx, op, runtime, "purgeDocuments", "")
	try.Check(err)
	ids := slices.Clone(input.DocumentIds)
	sort.Strings(ids)
	sum := platform.HashBytes([]byte(strings.Join(ids, ",")))
	try.RejectIf(input.ConfirmationHash != sum, platform.CodeValidation, false, "确认摘要与选中的文档集合不一致")
	work, tx, version, documents, done, err := writeTreeTx(ctx, op, runtime)
	try.Check(err)
	defer done()
	try.RejectIf(version != int64(input.ExpectedTrashRevision), platform.CodeVersionMismatch, false, "回收站版本已变化")
	byID := map[Identifier]gen.DocumentMetadata{}
	for _, d := range documents {
		byID[d.DocumentId] = d
	}
	revision := version
	for _, id := range ids {
		current, ok := byID[id]
		try.RejectIf(!ok || current.State != gen.DocumentMetadataStateTrash, platform.CodeLocked, false, "只能彻底删除回收站里的文档")
		metadata := current
		metadata.State = gen.DocumentMetadataStatePurged
		metadata.Revision++
		err = casPublicationIdentity(work, tx, op, revision, metadata, current.Revision, string(current.State))
		try.Check(err)
		revision++
	}
	err = releasePurgedReferences(work, tx, op, ids)
	try.Check(err)
	err = enqueueTreeChanged(bindPublicationTx(work, tx), tx, op, revision, ids)
	try.Check(err)
	err = tx.Commit()
	try.Replace(err, contentStorageError)
	return PurgeDocumentsResult{PurgedIds: ids}, nil
}

// releasePurgedReferences 与彻底删除同事务：彻底删除的文档不再有任何版本可恢复，按保存草稿同样的引用事件
// 以空集合推进资源服务里该文档的引用版本，资源服务据此把旧引用转为历史，资源可以进入清理计划。
// 来源操作只由文档派生，补发同一文档时资源服务按同一来源去重。
func releasePurgedReferences(ctx context.Context, tx *sql.Tx, op OperationContext, ids []Identifier) (caught error) {
	defer try.Return(&caught)
	empty, digest, err := draftMediaReferences(nil)
	try.Check(err)
	for _, id := range ids {
		var version int
		var revision Identifier
		err = tx.QueryRowContext(ctx, `SELECT d.reference_version,h.revision_id FROM documents d JOIN draft_heads h ON h.site_id=d.site_id AND h.document_id=d.document_id WHERE d.site_id=? AND d.document_id=?`, op.Actor.SiteID, id).Scan(&version, &revision)
		try.Replace(err, contentStorageError)
		payload, err := json.Marshal(struct {
			SourceService     string                `json:"sourceService"`
			SourceOperationID Identifier            `json:"sourceOperationId"`
			SiteID            Identifier            `json:"siteId"`
			SourceObjectID    Identifier            `json:"sourceObjectId"`
			SourceRevisionID  Identifier            `json:"sourceRevisionId"`
			SourceVersion     int                   `json:"sourceVersion"`
			ReferenceDigest   Hash                  `json:"referenceDigest"`
			References        []draftMediaReference `json:"references"`
		}{"content", platform.HashBytes([]byte("purge:" + id)), op.Actor.SiteID, id, revision, version + 1, digest, empty})
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "彻底删除的资源事件载荷无法编码")
		err = outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: "content.resources.changed", EventVersion: 2, Producer: "content", SubjectID: id, Revision: int64(version + 1), OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: payload})
		try.Check(err)
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO purged_reference_releases(site_id,document_id) VALUES(?,?)`, op.Actor.SiteID, id)
		try.Replace(err, contentStorageError)
	}
	// 引用列表随之变化，推进扫描水位，进行中的分页读取会从头再读。
	_, err = tx.ExecContext(ctx, `UPDATE reference_scan_state SET revision=revision+1 WHERE singleton=1`)
	try.Replace(err, contentStorageError)
	return nil
}

// releasePurgedBacklog 为本修复之前彻底删除、还没发过释放事件的文档补发；没有遗留时只是一次空查询。
func releasePurgedBacklog(ctx context.Context, op OperationContext, runtime RelayRuntime) (caught error) {
	defer try.Return(&caught)
	const backlog = `SELECT d.document_id FROM documents d WHERE d.site_id=? AND d.state='purged' AND NOT EXISTS (SELECT 1 FROM purged_reference_releases r WHERE r.site_id=d.site_id AND r.document_id=d.document_id) ORDER BY d.document_id LIMIT 100`
	ids, err := queryIdentifiers(ctx, runtime.Store.db, backlog, op.Actor.SiteID)
	if err != nil || len(ids) == 0 {
		return err
	}
	work, view, cancel, err := lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow)
	try.Check(err)
	defer cancel()
	if view.DataEpoch != op.DataEpoch {
		return nil
	}
	tx, err := runtime.Store.db.BeginTx(work, nil)
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	if ids, err = queryIdentifiers(work, tx, backlog, op.Actor.SiteID); err != nil || len(ids) == 0 {
		return err
	}
	err = releasePurgedReferences(work, tx, op, ids)
	try.Check(err)
	err = tx.Commit()
	try.Replace(err, contentStorageError)
	return nil
}

func queryIdentifiers(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, args ...any) (_ []Identifier, caught error) {
	defer try.Return(&caught)
	rows, err := q.QueryContext(ctx, query, args...)
	try.Replace(err, contentStorageError)
	defer rows.Close()
	ids := []Identifier{}
	for rows.Next() {
		var id Identifier
		err = rows.Scan(&id)
		try.Replace(err, contentStorageError)
		ids = append(ids, id)
	}
	err = rows.Err()
	try.Replace(err, contentStorageError)
	return ids, nil
}
