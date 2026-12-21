package tree

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

type ListDocumentTreesInput struct{}
type ListDocumentTreesResult = gen.ListDocumentTreesResult
type RebuildDocumentTreesInput = gen.RebuildDocumentTreesInput
type RebuildDocumentTreesResult = gen.RebuildDocumentTreesResult

// AuthorizeAdmin 只放行经门户转发、带 knowledge.manage 权限的管理员。
func AuthorizeAdmin(op platform.OperationContext) error {
	if op.Actor.Kind != "admin" || op.CallerService != "portal" || !slices.Contains(op.Actor.Grants, "knowledge.manage") {
		return platform.NewError(platform.CodeForbidden, false, "当前账户没有知识库管理权限")
	}
	return nil
}

// ListDocumentTrees 按发布树顺序列出每篇文档的建树状态和全站概括。
func ListDocumentTrees(ctx context.Context, op platform.OperationContext, input ListDocumentTreesInput) (_ ListDocumentTreesResult, caught error) {
	defer try.Return(&caught)
	try.Check(AuthorizeAdmin(op))
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	nodes := try.Value(PublishedTree(ctx, op, runtime))
	type row struct {
		title, state, failure, updated, hash, payload string
	}
	rows := map[string]row{}
	for scan, queryErr := range platform.Rows(runtime.DB.QueryContext(ctx, `SELECT document_id,title,state,failure,updated_at,content_hash,tree_json FROM pageindex_trees WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch)) {
		try.IO(queryErr, platform.CodeInternal, false, "建树状态不可读")
		var id string
		var item row
		try.IO(scan.Scan(&id, &item.title, &item.state, &item.failure, &item.updated, &item.hash, &item.payload), platform.CodeInternal, false, "建树状态不可读")
		rows[id] = item
	}
	result := ListDocumentTreesResult{Documents: []gen.DocumentTreeStatus{}, RuntimeAvailable: runtimeAvailable(runtime.PageIndexRuntime)}
	for _, node := range nodes {
		item, found := rows[node.DocumentID]
		status := gen.DocumentTreeStatus{DocumentId: node.DocumentID, Title: node.Title, State: "pending", UpdatedAt: time.Now().UTC()}
		if found {
			status.State = gen.DocumentTreeStatusState(item.state)
			if item.hash != node.Reference.ContentHash && item.state == "ready" {
				status.State = "pending"
			}
			status.Failure = platform.Clip(item.failure, 1000)
			if at, err := time.Parse(time.RFC3339Nano, item.updated); err == nil {
				status.UpdatedAt = at
			}
			if item.state == "ready" {
				status.Sections = strings.Count(item.payload, `"node_id"`)
			}
		}
		result.Documents = append(result.Documents, status)
	}
	var overview, updated string
	if runtime.DB.QueryRowContext(ctx, `SELECT overview,updated_at FROM site_overview WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch).Scan(&overview, &updated) == nil {
		result.SiteOverview = overview
		if at, err := time.Parse(time.RFC3339Nano, updated); err == nil {
			result.SiteOverviewUpdatedAt = &at
		}
	}
	return result, nil
}

func runtimeAvailable(root string) bool {
	if root == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(root, "pageindex_worker.py"))
	return err == nil
}

// RebuildDocumentTrees 把指定文档（不给则全部）重新排进建树队列。
func RebuildDocumentTrees(ctx context.Context, op platform.OperationContext, input RebuildDocumentTreesInput) (_ RebuildDocumentTreesResult, caught error) {
	defer try.Return(&caught)
	try.Check(AuthorizeAdmin(op))
	var ids []string
	if input.DocumentIds != nil {
		ids = *input.DocumentIds
	}
	work, tx, cancel := try.Triple(indexer.BeginWrite(ctx, op))
	defer cancel()
	defer tx.Rollback()
	queued := try.Value(RequestRebuild(work, tx, op, ids))
	try.IO(tx.Commit(), platform.CodeInternal, false, "章节树重建请求提交失败")
	return RebuildDocumentTreesResult{Queued: queued}, nil
}

type ReadJobRecoveryInput = platform.OwnerRecoveryRequest
type ReadJobRecoveryResult = platform.OwnerRecoveryResult

// ReadJobRecovery 给 jobs 回答旧版构建/提取任务的恢复问题：知识库已不再派发任务，一律答 unknown，由 jobs 结束孤儿任务。
func ReadJobRecovery(ctx context.Context, op platform.OperationContext, input ReadJobRecoveryInput) (ReadJobRecoveryResult, error) {
	if op.CallerService != "jobs" || op.Actor.Kind != "service" || input.Owner != "knowledge" {
		return ReadJobRecoveryResult{}, platform.NewError(platform.CodeForbidden, false, "恢复证明只允许jobs读取本域原任务")
	}
	return ReadJobRecoveryResult{Status: "unknown", PaidResultRefs: []string{}}, nil
}
