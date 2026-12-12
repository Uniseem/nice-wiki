package content

import (
	"context"
	"database/sql"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type RollbackPublishedRevisionInput struct {
	DocumentId               Identifier `json:"documentId"`
	HistoryId                Identifier `json:"historyId"`
	ExpectedRevision         int        `json:"expectedRevision"`
	AcknowledgeMissingAssets bool       `json:"acknowledgeMissingAssets"`
}
type RollbackPublishedRevisionResult = gen.RollbackPublishedRevisionResult

// RollbackPublishedRevision 把历史上某次发布的正文写成新的共享草稿，再按新发布走完整发布流程；
// 历史本身不被改写。需要先能取得该文档的编辑锁（别人正在编辑时返回 LOCKED）。
func RollbackPublishedRevision(ctx context.Context, op OperationContext, input RollbackPublishedRevisionInput) (_ RollbackPublishedRevisionResult, caught error) {
	defer try.Return(&caught)
	tree, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	drafts, err := draftRuntimeFromContext(ctx)
	try.Check(err)
	accountName, err := authorizePublication(ctx, op, tree, "rollbackPublishedRevision", input.DocumentId)
	try.Check(err)
	var publishedID string
	err = drafts.Store.db.QueryRowContext(ctx, `SELECT published_revision_id FROM publication_history WHERE site_id=? AND document_id=? AND history_id=?`, op.Actor.SiteID, input.DocumentId, input.HistoryId).Scan(&publishedID)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "指定发布历史不存在")
	try.Replace(err, contentStorageError)
	body, err := readHistoricalBody(ctx, op, tree, input.DocumentId, publishedID)
	try.Check(err)
	metadata, draft, err := drafts.Store.readDraftSnapshot(ctx, op, input.DocumentId)
	try.Check(err)
	try.RejectIf(int(metadata.Revision) != input.ExpectedRevision, platform.CodeVersionMismatch, false, "文档修订已变化")
	snapshot, err := drafts.Manager.AcquireLease(ctx, op, AcquireLeaseInput{DocumentID: input.DocumentId, TabID: platform.NewIdentifier(), AccountName: accountName})
	try.Check(err)
	try.RejectIf(!snapshot.Writable || snapshot.Lease == nil, platform.CodeLocked, false, "其他人正在编辑该文档，无法回滚")
	release := func() {
		_, _ = drafts.Manager.ReleaseLease(ctx, op, ReleaseEditLockInput{DocumentId: input.DocumentId, LeaseId: snapshot.Lease.LeaseId, ServerBootId: snapshot.ServerBootID})
	}
	saved, err := SaveDraft(ctx, op, SaveDraftInput{DocumentId: input.DocumentId, Body: body, ExpectedDraftVersion: draft.DraftVersion, ExpectedDraftRevisionId: draft.RevisionId,
		LeaseId: snapshot.Lease.LeaseId, FencingToken: int(snapshot.FencingToken), ServerBootId: snapshot.ServerBootID})
	release()
	try.Check(err)
	fresh, _, err := drafts.Store.readDraftSnapshot(ctx, op, input.DocumentId)
	try.Check(err)
	published, err := PublishDocument(context.WithValue(ctx, historyOperationKey{}, gen.Rollback), op, PublishDocumentInput{DocumentId: input.DocumentId, DraftRevisionId: saved.Draft.RevisionId, ExpectedDraftVersion: saved.Draft.DraftVersion, ExpectedRevision: fresh.Revision})
	try.Check(err)
	return RollbackPublishedRevisionResult{Reference: published.Reference, History: published.History, MissingAssets: []Identifier{}}, nil
}

// 回滚走的是普通发布流程；用上下文标记让发布历史记成“回滚”，而不是“发布”。
type historyOperationKey struct{}

func historyOperationFrom(ctx context.Context) gen.HistoryEntryOperation {
	operation, _ := ctx.Value(historyOperationKey{}).(gen.HistoryEntryOperation)
	return operation
}
