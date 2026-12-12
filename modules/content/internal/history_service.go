package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type ReadRevisionHistoryInput struct {
	DocumentId string               `json:"documentId"`
	Page       ReferencePageRequest `json:"page"`
}
type ReadRevisionHistoryResult = gen.ReadRevisionHistoryResult
type DiffRevisionsInput struct {
	DocumentId      string `json:"documentId"`
	LeftRevisionId  string `json:"leftRevisionId"`
	RightRevisionId string `json:"rightRevisionId"`
}
type DiffRevisionsResult = gen.DiffRevisionsResult
type ReadHistoricalRevisionInput struct {
	DocumentId string `json:"documentId"`
	HistoryId  string `json:"historyId"`
}
type ReadHistoricalRevisionResult = gen.ReadHistoricalRevisionResult
type historyCursor struct {
	Watermark int64 `json:"watermark"`
	Offset    int   `json:"offset"`
}

func ReadRevisionHistory(ctx context.Context, op OperationContext, input ReadRevisionHistoryInput) (_ ReadRevisionHistoryResult, caught error) {
	defer try.Return(&caught)
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	err = authorizeTree(ctx, op, runtime, "content.publish", "readRevisionHistory")
	try.Check(err)
	if input.Page.Limit == 0 {
		input.Page.Limit = 20
	}
	binding, _ := platform.CanonicalJSON(struct {
		Actor, Session, Site, Epoch, Document string
		SessionRevision, PermissionRevision   int64
		Limit                                 int
	}{op.Actor.SubjectID, op.Actor.SessionID, op.Actor.SiteID, op.DataEpoch, input.DocumentId, op.Actor.SessionRevision, op.Actor.PermissionRevision, input.Page.Limit})
	scope := "content.history.v1:" + platform.HashBytes(binding)
	position := historyCursor{}
	if input.Page.Cursor != "" {
		raw := try.Value(serviceauth.VerifyCursor(runtime.Reference.SigningKey, scope, input.Page.Cursor))
		try.RejectIf(json.Unmarshal(raw, &position) != nil || position.Offset < 1 || position.Watermark < 1, platform.CodeValidation, false, "历史游标不合法")
	}
	tx, err := beginTreeRead(ctx, op, runtime)
	try.Check(err)
	defer tx.Rollback()
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM reference_scan_state WHERE singleton=1`).Scan(&revision)
	try.Replace(err, contentStorageError)
	try.RejectIf(position.Watermark != 0 && position.Watermark != revision, platform.CodeStaleResult, false, "发布历史已变化，请重新读取")
	var exists int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM documents WHERE site_id=? AND document_id=? AND state<>'purged'`, op.Actor.SiteID, input.DocumentId).Scan(&exists)
	try.Replace(err, contentStorageError)
	try.RejectIf(exists != 1, platform.CodeNotFound, false, "历史所属文档不存在")
	rows, err := tx.QueryContext(ctx, `SELECT history_id,reference_json,author_account_id,author_account_name,created_at,commit_mirror_state,git_commit_id,operation FROM publication_history WHERE site_id=? AND document_id=? ORDER BY created_at DESC,history_id DESC LIMIT ? OFFSET ?`, op.Actor.SiteID, input.DocumentId, input.Page.Limit+1, position.Offset)
	try.Replace(err, contentStorageError)
	result := ReadRevisionHistoryResult{History: []gen.HistoryEntry{}, PageInfo: gen.PageInfo{HasMore: false}}
	for rows.Next() {
		var entry gen.HistoryEntry
		var raw []byte
		var when, mirror, operation string
		var commit sql.NullString
		if err = rows.Scan(&entry.HistoryId, &raw, &entry.AuthorAccountId, &entry.AuthorAccountName, &when, &mirror, &commit, &operation); err != nil {
			rows.Close()
			return ReadRevisionHistoryResult{}, contentStorageError()
		}
		if json.Unmarshal(raw, &entry.Reference) != nil || entry.Reference.DocumentId != input.DocumentId || entry.Reference.DataEpoch != op.DataEpoch || entry.AuthorAccountName == "" || !platform.ValidIdentifier(entry.AuthorAccountId) || !platform.ValidIdentifier(entry.HistoryId) {
			rows.Close()
			return ReadRevisionHistoryResult{}, platform.NewError(platform.CodeIntegrityError, false, "原发布历史身份或引用损坏")
		}
		timestamp, err := platform.ParseTimestamp(when)
		if err != nil {
			rows.Close()
			return ReadRevisionHistoryResult{}, platform.NewError(platform.CodeIntegrityError, false, "原发布时间损坏")
		}
		entry.CreatedAt = timestamp
		if (mirror != "pending" && mirror != "mirrored" && mirror != "failed") || (operation != "publish" && operation != "rollback") || (mirror == "mirrored" && !commit.Valid) {
			rows.Close()
			return ReadRevisionHistoryResult{}, platform.NewError(platform.CodeIntegrityError, false, "发布历史镜像回执损坏")
		}
		entry.CommitMirrorState = gen.HistoryEntryCommitMirrorState(mirror)
		entry.Operation = gen.HistoryEntryOperation(operation)
		if commit.Valid {
			entry.GitCommitId = &commit.String
		}
		result.History = append(result.History, entry)
	}
	err = rows.Err()
	rows.Close()
	try.Replace(err, contentStorageError)
	if len(result.History) > input.Page.Limit {
		result.History = result.History[:input.Page.Limit]
		result.PageInfo.HasMore = true
		raw, _ := platform.CanonicalJSON(historyCursor{Watermark: revision, Offset: position.Offset + len(result.History)})
		cursor := try.Value(serviceauth.SignCursor(runtime.Reference.SigningKey, scope, raw))
		result.PageInfo.NextCursor = &cursor
	}
	return result, nil
}

// ReadHistoricalRevision 读取某条发布历史当时的正文，供后台查看历史版本、与当前版本对比；只读。
func ReadHistoricalRevision(ctx context.Context, op OperationContext, input ReadHistoricalRevisionInput) (_ ReadHistoricalRevisionResult, caught error) {
	defer try.Return(&caught)
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	err = authorizeTree(ctx, op, runtime, "content.publish", "readHistoricalRevision")
	try.Check(err)
	var entry gen.HistoryEntry
	var raw []byte
	var when, mirror, operation string
	var commit sql.NullString
	err = runtime.Reference.Store.db.QueryRowContext(ctx, `SELECT history_id,reference_json,author_account_id,author_account_name,created_at,commit_mirror_state,git_commit_id,operation FROM publication_history WHERE site_id=? AND document_id=? AND history_id=?`, op.Actor.SiteID, input.DocumentId, input.HistoryId).
		Scan(&entry.HistoryId, &raw, &entry.AuthorAccountId, &entry.AuthorAccountName, &when, &mirror, &commit, &operation)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "指定发布历史不存在")
	try.Replace(err, contentStorageError)
	try.RejectIf(json.Unmarshal(raw, &entry.Reference) != nil || entry.Reference.DocumentId != input.DocumentId, platform.CodeIntegrityError, false, "原发布历史引用损坏")
	entry.CreatedAt, err = platform.ParseTimestamp(when)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "原发布时间损坏")
	entry.CommitMirrorState = gen.HistoryEntryCommitMirrorState(mirror)
	entry.Operation = gen.HistoryEntryOperation(operation)
	if commit.Valid {
		entry.GitCommitId = &commit.String
	}
	body, err := readHistoricalBody(ctx, op, runtime, input.DocumentId, string(entry.Reference.PublishedRevisionId))
	try.Check(err)
	return ReadHistoricalRevisionResult{Entry: entry, Body: body}, nil
}

func readHistoricalBody(ctx context.Context, op OperationContext, runtime TreeRuntime, documentID, publishedID string) (_ DocumentBody, caught error) {
	defer try.Return(&caught)
	tx, err := beginTreeRead(ctx, op, runtime)
	try.Check(err)
	var draft, hash, epoch string
	err = tx.QueryRowContext(ctx, `SELECT p.draft_revision_id,p.content_hash,p.data_epoch FROM publication_snapshots p WHERE p.site_id=? AND p.document_id=? AND p.published_revision_id=? AND EXISTS(SELECT 1 FROM publication_history h WHERE h.site_id=p.site_id AND h.document_id=p.document_id AND h.published_revision_id=p.published_revision_id)`, op.Actor.SiteID, documentID, publishedID).Scan(&draft, &hash, &epoch)
	tx.Rollback()
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "指定发布历史不存在")
	try.Replace(err, contentStorageError)
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "历史正文属于其他代次")
	files := runtime.Reference.Store.ConfigureRevisionStorage(RevisionStorageConfig{})
	result, err := ReadRevisionBody(WithRevisionFileStore(ctx, files), op, ReadRevisionBodyInput{DocumentID: documentID, RevisionID: draft, ExpectedHash: &hash})
	return result.Body, err
}

type historyBlock struct {
	Hash     string
	Position string
}

func historyBlockMap(body DocumentBody) (map[string]historyBlock, error) {
	value, err := bodyJSONValue(body)
	if err != nil {
		return nil, err
	}
	result := map[string]historyBlock{}
	var visit func(any, string, string, string) error
	visit = func(value any, parent, container, previous string) (caught error) {
		defer try.Return(&caught)
		switch node := value.(type) {
		case map[string]any:
			if attrs, ok := node["attrs"].(map[string]any); ok {
				if id, ok := attrs["blockId"].(string); ok && id != "" {
					raw, _ := json.Marshal(node)
					var block gen.Block
					try.RejectIf(json.Unmarshal(raw, &block) != nil, platform.CodeIntegrityError, false, "历史块无法解码")
					hashed := try.Value(HashBlock(HashBlockInput{Block: block}))
					result[id] = historyBlock{Hash: hashed.BlockHash, Position: parent + "/" + container + "/" + previous}
					parent = id
					container = ""
				}
			}
			if children, ok := node["content"]; ok {
				return visit(children, parent, container+"/content", "")
			}
		case []any:
			previous := ""
			for i, child := range node {
				position := container
				asMap, isMap := child.(map[string]any)
				id := ""
				if isMap {
					if attrs, ok := asMap["attrs"].(map[string]any); ok {
						id, _ = attrs["blockId"].(string)
					}
				}
				if id == "" {
					position += "/" + strconv.Itoa(i)
				}
				try.Check(visit(child, parent, position, previous))
				if id != "" {
					previous = id
				}
			}
		}
		return nil
	}
	if err = visit(value, "", "", ""); err != nil {
		return nil, err
	}
	return result, nil
}
func DiffRevisions(ctx context.Context, op OperationContext, input DiffRevisionsInput) (_ DiffRevisionsResult, caught error) {
	defer try.Return(&caught)
	runtime, err := treeRuntimeFromContext(ctx)
	try.Check(err)
	err = authorizeTree(ctx, op, runtime, "content.publish", "diffRevisions")
	try.Check(err)
	leftBody, err := readHistoricalBody(ctx, op, runtime, input.DocumentId, input.LeftRevisionId)
	try.Check(err)
	rightBody, err := readHistoricalBody(ctx, op, runtime, input.DocumentId, input.RightRevisionId)
	try.Check(err)
	left, err := historyBlockMap(leftBody)
	try.Check(err)
	right, err := historyBlockMap(rightBody)
	try.Check(err)
	result := DiffRevisionsResult{AddedBlockIds: []string{}, RemovedBlockIds: []string{}, ChangedBlockIds: []string{}, MovedBlockIds: []string{}}
	for id, before := range left {
		after, ok := right[id]
		if !ok {
			result.RemovedBlockIds = append(result.RemovedBlockIds, id)
			continue
		}
		if before.Hash != after.Hash {
			result.ChangedBlockIds = append(result.ChangedBlockIds, id)
		}
		if before.Position != after.Position {
			result.MovedBlockIds = append(result.MovedBlockIds, id)
		}
	}
	for id := range right {
		if _, ok := left[id]; !ok {
			result.AddedBlockIds = append(result.AddedBlockIds, id)
		}
	}
	sort.Strings(result.AddedBlockIds)
	sort.Strings(result.RemovedBlockIds)
	sort.Strings(result.ChangedBlockIds)
	sort.Strings(result.MovedBlockIds)
	return result, nil
}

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

type CreateDraftCheckpointRequest = gen.CreateDraftCheckpointRequest
type CreateDraftCheckpointResult = gen.CreateDraftCheckpointResult
type ListDraftCheckpointsResult = gen.ListDraftCheckpointsResult
type ReadDraftCheckpointResult = gen.ReadDraftCheckpointResult

// CreateDraftCheckpoint 记录两个已保存草稿之间的区块变更，正文由原草稿快照保留。
func CreateDraftCheckpoint(ctx context.Context, op OperationContext, documentID Identifier, input CreateDraftCheckpointRequest) (_ CreateDraftCheckpointResult, caught error) {
	defer try.Return(&caught)
	runtime, err := draftRuntimeFromContext(ctx)
	try.Check(err)
	account, err := authorizeEditLock(ctx, op, runtime.Identity, "content.edit", "createDraftCheckpoint", documentID)
	try.Check(err)
	bodies, err := checkpointBodies(ctx, op, runtime, documentID, input.BaseRevisionId, input.DraftRevisionId)
	try.Check(err)
	changed, err := checkpointChanges(bodies[0].blocks, bodies[1].blocks)
	try.Check(err)
	work, cancel, err := draftWriteContext(ctx, op, runtime)
	try.Check(err)
	defer cancel()
	state, err := runtime.Store.ReadDocumentEditState(work, op, documentID)
	try.Check(err)
	fence, err := runtime.Manager.AcquireSaveFence(work, op, DraftFenceInput{DocumentID: documentID, LeaseID: input.LeaseId,
		FencingToken: int64(input.FencingToken), ServerBootID: input.ServerBootId, ExpectedDeleteFence: state.DeleteFence})
	try.Check(err)
	defer fence.ReleaseFence()
	_, head, err := runtime.Store.readDraftSnapshot(work, op, documentID)
	try.Check(err)
	try.RejectIf(head.RevisionId != input.DraftRevisionId, platform.CodeVersionMismatch, false, "区块历史所用的草稿版本已变化")
	if len(changed) == 0 {
		return CreateDraftCheckpointResult{}, nil
	}
	var baseVersion int
	err = runtime.Store.db.QueryRowContext(work, `SELECT json_extract(r.result_json,'$.draft.draftVersion') FROM committed_revisions c
		JOIN draft_commit_receipts r ON r.commit_id=c.commit_id WHERE c.site_id=? AND c.document_id=? AND c.data_epoch=? AND c.revision_id=?`,
		op.Actor.SiteID, documentID, op.DataEpoch, input.BaseRevisionId).Scan(&baseVersion)
	try.Replace(err, contentStorageError)
	try.RejectIf(baseVersion >= head.DraftVersion, platform.CodeValidation, false, "区块历史起点须早于当前草稿")
	encoded, _ := json.Marshal(changed)
	_, err = runtime.Store.db.ExecContext(work, `INSERT INTO draft_checkpoints(site_id,data_epoch,document_id,draft_revision_id,
		base_revision_id,draft_version,block_ids_json,author_account_id,author_account_name,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(site_id,data_epoch,document_id,draft_revision_id) DO NOTHING`,
		op.Actor.SiteID, op.DataEpoch, documentID, head.RevisionId, input.BaseRevisionId, head.DraftVersion,
		encoded, op.Actor.SubjectID, account, platform.Now())
	try.Replace(err, contentStorageError)
	return CreateDraftCheckpointResult{Recorded: true}, nil
}

const checkpointColumns = `draft_revision_id,base_revision_id,draft_version,block_ids_json,author_account_name,created_at`

// ListDraftCheckpoints 按草稿版本倒序返回区块历史摘要。
func ListDraftCheckpoints(ctx context.Context, op OperationContext, documentID, blockID Identifier, beforeVersion, limit int) (ListDraftCheckpointsResult, error) {
	result := ListDraftCheckpointsResult{Checkpoints: []gen.TypesDraftCheckpoint{}}
	runtime, err := readCheckpointRuntime(ctx, op, documentID, "listDraftCheckpoints")
	if err != nil {
		return result, err
	}
	if limit == 0 {
		limit = 20
	}
	if beforeVersion == 0 {
		beforeVersion = math.MaxInt
	}
	rows, err := runtime.Store.db.QueryContext(ctx, `SELECT `+checkpointColumns+` FROM draft_checkpoints c
		WHERE site_id=? AND data_epoch=? AND document_id=? AND draft_version<?
		AND (?='' OR EXISTS(SELECT 1 FROM json_each(c.block_ids_json) WHERE value=?))
		ORDER BY draft_version DESC LIMIT ?`, op.Actor.SiteID, op.DataEpoch, documentID, beforeVersion, blockID, blockID, limit+1)
	if err != nil {
		return result, contentStorageError()
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Checkpoints) == limit {
			result.HasMore = true
			break
		}
		entry, err := scanCheckpoint(rows)
		if err != nil {
			return ListDraftCheckpointsResult{}, err
		}
		result.Checkpoints = append(result.Checkpoints, entry)
	}
	if rows.Err() != nil {
		return ListDraftCheckpointsResult{}, contentStorageError()
	}
	return result, nil
}

// ReadDraftCheckpoint 读取指定记录的前后区块。顺序用于恢复删除或移动的区块。
func ReadDraftCheckpoint(ctx context.Context, op OperationContext, documentID, revisionID Identifier) (_ ReadDraftCheckpointResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(readCheckpointRuntime(ctx, op, documentID, "readDraftCheckpoint"))
	entry := try.Value(scanCheckpoint(runtime.Store.db.QueryRowContext(ctx, `SELECT `+checkpointColumns+` FROM draft_checkpoints
		WHERE site_id=? AND data_epoch=? AND document_id=? AND draft_revision_id=?`,
		op.Actor.SiteID, op.DataEpoch, documentID, revisionID)))
	bodies := try.Value(checkpointBodies(ctx, op, runtime, documentID, entry.BaseRevisionId, entry.RevisionId))
	ids := make(map[string]bool, len(entry.BlockIds))
	for _, id := range entry.BlockIds {
		ids[id] = true
	}
	return ReadDraftCheckpointResult{Checkpoint: entry, Before: checkpointSnapshot(bodies[0], ids), After: checkpointSnapshot(bodies[1], ids)}, nil
}

func readCheckpointRuntime(ctx context.Context, op OperationContext, documentID Identifier, action string) (DraftRuntime, error) {
	runtime, err := draftRuntimeFromContext(ctx)
	if err != nil {
		return runtime, err
	}
	if _, err = authorizeEditLock(ctx, op, runtime.Identity, "content.read", action, documentID); err != nil {
		return runtime, err
	}
	_, _, err = runtime.Store.readDraftSnapshot(ctx, op, documentID)
	return runtime, err
}

func scanCheckpoint(row interface{ Scan(...any) error }) (gen.TypesDraftCheckpoint, error) {
	var entry gen.TypesDraftCheckpoint
	var ids, when string
	err := row.Scan(&entry.RevisionId, &entry.BaseRevisionId, &entry.DraftVersion, &ids, &entry.AuthorAccountName, &when)
	if errors.Is(err, sql.ErrNoRows) {
		return entry, platform.NewError(platform.CodeNotFound, false, "区块历史不存在")
	}
	if err != nil || json.Unmarshal([]byte(ids), &entry.BlockIds) != nil {
		return entry, contentStorageError()
	}
	entry.CreatedAt, err = time.Parse(time.RFC3339Nano, when)
	if err != nil {
		return entry, contentStorageError()
	}
	return entry, nil
}

type checkpointBlock struct {
	id   string
	node gen.Block
}

type checkpointRevision struct {
	version int
	blocks  []checkpointBlock
}

func checkpointBodies(ctx context.Context, op OperationContext, runtime DraftRuntime, documentID, left, right Identifier) ([2]checkpointRevision, error) {
	files := runtime.Store.ConfigureRevisionStorage(RevisionStorageConfig{})
	read := WithRevisionFileStore(ctx, files)
	var revisions [2]checkpointRevision
	for index, revision := range []Identifier{left, right} {
		result, err := ReadRevisionBody(read, op, ReadRevisionBodyInput{DocumentID: documentID, RevisionID: revision})
		if err != nil {
			return revisions, err
		}
		revisions[index].version = result.Body.SchemaVersion
		for _, node := range result.Body.Content {
			var info struct {
				Attrs struct {
					ID string `json:"blockId"`
				} `json:"attrs"`
			}
			raw, err := node.MarshalJSON()
			if err != nil || json.Unmarshal(raw, &info) != nil || info.Attrs.ID == "" {
				return revisions, platform.NewError(platform.CodeIntegrityError, false, "草稿区块缺少稳定标识")
			}
			revisions[index].blocks = append(revisions[index].blocks, checkpointBlock{info.Attrs.ID, node})
		}
	}
	return revisions, nil
}

func checkpointChanges(before, after []checkpointBlock) (_ []string, caught error) {
	defer try.Return(&caught)
	left := make(map[string]gen.Block, len(before))
	right := make(map[string]bool, len(after))
	for _, block := range before {
		left[block.id] = block.node
	}
	for _, block := range after {
		right[block.id] = true
	}
	changed := make(map[string]bool)
	var common []string
	for _, block := range before {
		if right[block.id] {
			common = append(common, block.id)
		} else {
			changed[block.id] = true
		}
	}
	rank := 0
	for _, block := range after {
		old, exists := left[block.id]
		if !exists {
			changed[block.id] = true
			continue
		}
		if common[rank] != block.id {
			changed[block.id] = true
		}
		rank++
		want := try.Value(HashBlock(HashBlockInput{Block: old}))
		got := try.Value(HashBlock(HashBlockInput{Block: block.node}))
		if want.BlockHash != got.BlockHash {
			changed[block.id] = true
		}
	}
	ids := make([]string, 0, len(changed))
	for id := range changed {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func checkpointSnapshot(revision checkpointRevision, changed map[string]bool) gen.TypesDraftCheckpointSnapshot {
	result := gen.TypesDraftCheckpointSnapshot{Body: DocumentBody{Type: "doc", SchemaVersion: revision.version, Content: []gen.Block{}}, Order: []string{}}
	for _, block := range revision.blocks {
		result.Order = append(result.Order, block.id)
		if changed[block.id] {
			result.Body.Content = append(result.Body.Content, block.node)
		}
	}
	return result
}
