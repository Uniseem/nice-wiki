package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/modules/content/internal/gen"
)

type CreateDraftCheckpointRequest = gen.CreateDraftCheckpointRequest
type CreateDraftCheckpointResult = gen.CreateDraftCheckpointResult
type ListDraftCheckpointsResult = gen.ListDraftCheckpointsResult
type ReadDraftCheckpointResult = gen.ReadDraftCheckpointResult

// CreateDraftCheckpoint 记录两个已保存草稿之间的区块变更，正文由原草稿快照保留。
func CreateDraftCheckpoint(ctx context.Context, op OperationContext, documentID Identifier, input CreateDraftCheckpointRequest) (CreateDraftCheckpointResult, error) {
	runtime, err := draftRuntimeFromContext(ctx)
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	account, err := authorizeEditLock(ctx, op, runtime.Identity, "content.edit", "createDraftCheckpoint", documentID)
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	bodies, err := checkpointBodies(ctx, op, runtime, documentID, input.BaseRevisionId, input.DraftRevisionId)
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	changed, err := checkpointChanges(bodies[0].blocks, bodies[1].blocks)
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	work, cancel, err := draftWriteContext(ctx, op, runtime)
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	defer cancel()
	state, err := runtime.Store.ReadDocumentEditState(work, op, documentID)
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	fence, err := runtime.Manager.AcquireSaveFence(work, op, DraftFenceInput{DocumentID: documentID, LeaseID: input.LeaseId,
		FencingToken: int64(input.FencingToken), ServerBootID: input.ServerBootId, ExpectedDeleteFence: state.DeleteFence})
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	defer fence.ReleaseFence()
	_, head, err := runtime.Store.readDraftSnapshot(work, op, documentID)
	if err != nil {
		return CreateDraftCheckpointResult{}, err
	}
	if head.RevisionId != input.DraftRevisionId {
		return CreateDraftCheckpointResult{}, platform.NewError(platform.CodeVersionMismatch, false, "区块历史所用的草稿版本已变化")
	}
	if len(changed) == 0 {
		return CreateDraftCheckpointResult{}, nil
	}
	var baseVersion int
	err = runtime.Store.db.QueryRowContext(work, `SELECT json_extract(r.result_json,'$.draft.draftVersion') FROM committed_revisions c
		JOIN draft_commit_receipts r ON r.commit_id=c.commit_id WHERE c.site_id=? AND c.document_id=? AND c.data_epoch=? AND c.revision_id=?`,
		op.Actor.SiteID, documentID, op.DataEpoch, input.BaseRevisionId).Scan(&baseVersion)
	if err != nil {
		return CreateDraftCheckpointResult{}, contentStorageError()
	}
	if baseVersion >= head.DraftVersion {
		return CreateDraftCheckpointResult{}, platform.NewError(platform.CodeValidation, false, "区块历史起点须早于当前草稿")
	}
	encoded, _ := json.Marshal(changed)
	_, err = runtime.Store.db.ExecContext(work, `INSERT INTO draft_checkpoints(site_id,data_epoch,document_id,draft_revision_id,
		base_revision_id,draft_version,block_ids_json,author_account_id,author_account_name,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(site_id,data_epoch,document_id,draft_revision_id) DO NOTHING`,
		op.Actor.SiteID, op.DataEpoch, documentID, head.RevisionId, input.BaseRevisionId, head.DraftVersion,
		encoded, op.Actor.SubjectID, account, platform.Now())
	if err != nil {
		return CreateDraftCheckpointResult{}, contentStorageError()
	}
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
func ReadDraftCheckpoint(ctx context.Context, op OperationContext, documentID, revisionID Identifier) (ReadDraftCheckpointResult, error) {
	runtime, err := readCheckpointRuntime(ctx, op, documentID, "readDraftCheckpoint")
	if err != nil {
		return ReadDraftCheckpointResult{}, err
	}
	entry, err := scanCheckpoint(runtime.Store.db.QueryRowContext(ctx, `SELECT `+checkpointColumns+` FROM draft_checkpoints
		WHERE site_id=? AND data_epoch=? AND document_id=? AND draft_revision_id=?`,
		op.Actor.SiteID, op.DataEpoch, documentID, revisionID))
	if err != nil {
		return ReadDraftCheckpointResult{}, err
	}
	bodies, err := checkpointBodies(ctx, op, runtime, documentID, entry.BaseRevisionId, entry.RevisionId)
	if err != nil {
		return ReadDraftCheckpointResult{}, err
	}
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

func checkpointChanges(before, after []checkpointBlock) ([]string, error) {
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
		want, err := HashBlock(HashBlockInput{Block: old})
		if err != nil {
			return nil, err
		}
		got, err := HashBlock(HashBlockInput{Block: block.node})
		if err != nil {
			return nil, err
		}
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
