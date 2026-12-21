// Package tree 用开源 PageIndex 给每篇已发布文档建章节树，并提供读树、读章节正文和关键词检索。
//
// 发布事件只把文档标为待建（pending）；后台循环逐篇读发布正文、转成 Markdown、交给 PageIndex 建树，
// 章节摘要的模型调用经模型网关的 knowledge.summary 任务（后台的“知识库模型”）执行。
package tree

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/pageindex"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
)

const (
	summaryTask   = "knowledge.summary"
	summaryTokens = 200 // 短于这个词元数的章节直接用原文当摘要，不调模型
	maxAttempts   = 3   // 同一正文连续失败几次后停下，等下次发布或管理员重建
)

// stored 是 pageindex_trees 里的一行。
type stored struct {
	DocumentID  string
	Reference   gen.PublishedRevisionRef
	Title       string
	Description string
	Tree        pageindex.Tree
	Blocks      []pageindex.Block
	Markdown    string
	State       string
	Failure     string
	UpdatedAt   string
}

type treePayload struct {
	Tree   pageindex.Tree    `json:"tree"`
	Blocks []pageindex.Block `json:"blocks"`
}

// MarkPending 在发布事件的事务里把文档标为待建；正文没变且已建好时保持不动。
func MarkPending(ctx context.Context, tx *sql.Tx, op platform.OperationContext, reference gen.PublishedRevisionRef) error {
	referenceJSON, _ := json.Marshal(reference)
	err := platform.Exec(ctx, tx, `INSERT INTO pageindex_trees(site_id,data_epoch,document_id,published_revision_id,reference_json,content_hash,title,tree_json,markdown,state,updated_at)
		VALUES(?,?,?,?,?,?,'','{}','','pending',?)
		ON CONFLICT(site_id,data_epoch,document_id) DO UPDATE SET published_revision_id=excluded.published_revision_id,reference_json=excluded.reference_json,
			state=CASE WHEN pageindex_trees.content_hash=excluded.content_hash AND pageindex_trees.state='ready' THEN 'ready' ELSE 'pending' END,
			attempts=CASE WHEN pageindex_trees.content_hash=excluded.content_hash THEN pageindex_trees.attempts ELSE 0 END,
			content_hash=excluded.content_hash,updated_at=excluded.updated_at`,
		op.Actor.SiteID, op.DataEpoch, reference.DocumentId, reference.PublishedRevisionId, string(referenceJSON), reference.ContentHash, platform.Now())
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "章节树待建标记失败")
}

// Remove 在撤回事件的事务里删掉文档的章节树。
func Remove(ctx context.Context, tx *sql.Tx, op platform.OperationContext, documentID string) error {
	err := platform.Exec(ctx, tx, `DELETE FROM pageindex_trees WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, documentID)
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "章节树删除失败")
}

// RequestRebuild 把指定文档（空则全部）重新标为待建，并清零失败次数。
func RequestRebuild(ctx context.Context, tx *sql.Tx, op platform.OperationContext, documentIDs []string) (int, error) {
	query := `UPDATE pageindex_trees SET state='pending',attempts=0,failure='',updated_at=? WHERE site_id=? AND data_epoch=?`
	args := []any{platform.Now(), op.Actor.SiteID, op.DataEpoch}
	if len(documentIDs) > 0 {
		query += ` AND document_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(documentIDs)), ",") + `)`
		for _, id := range documentIDs {
			args = append(args, id)
		}
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, platform.NormalizeIOError(err, platform.CodeInternal, false, "章节树重建请求失败")
	}
	count, _ := result.RowsAffected()
	return int(count), nil
}

// Runner 是后台建树循环：每次 Tick 取一篇待建文档建树。
type Runner struct{}

// Tick 补齐公开树里还没有记录的文档，然后建一篇待建的。
func (Runner) Tick(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.Check(syncPublished(ctx, op, runtime))
	var documentID, revision, hash string
	err := runtime.DB.QueryRowContext(ctx, `SELECT document_id,published_revision_id,content_hash FROM pageindex_trees
		WHERE site_id=? AND data_epoch=? AND state='pending' AND attempts<? ORDER BY updated_at,document_id LIMIT 1`,
		op.Actor.SiteID, op.DataEpoch, maxAttempts).Scan(&documentID, &revision, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	try.IO(err, platform.CodeInternal, false, "待建章节树不可读")
	work, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	background := backgroundOperation(op)
	failure := build(platform.WithOperationContext(work, background), background, runtime, documentID, revision, hash)
	if failure != nil {
		saveFailure(context.WithoutCancel(ctx), background, runtime, documentID, hash, failure)
		maintenance.Report(op, maintenance.FromError("knowledge", "pageindex-build", documentID, failure))
	}
	return nil
}

// syncPublished 让每篇已发布文档都有一行记录：启动时补齐升级前发布的文档，也补上漏掉的事件。
func syncPublished(ctx context.Context, op platform.OperationContext, runtime indexer.Runtime) (caught error) {
	defer try.Return(&caught)
	nodes := try.Value(PublishedTree(ctx, op, runtime))
	known := map[string]string{}
	for rows, queryErr := range platform.Rows(runtime.DB.QueryContext(ctx, `SELECT document_id,content_hash FROM pageindex_trees WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch)) {
		try.IO(queryErr, platform.CodeInternal, false, "章节树记录不可读")
		var id, hash string
		try.IO(rows.Scan(&id, &hash), platform.CodeInternal, false, "章节树记录不可读")
		known[id] = hash
	}
	visible := map[string]bool{}
	var missing []gen.PublishedRevisionRef
	for _, node := range nodes {
		visible[node.DocumentID] = true
		if known[node.DocumentID] != node.Reference.ContentHash {
			missing = append(missing, node.Reference)
		}
	}
	var gone []string
	for id := range known {
		if !visible[id] {
			gone = append(gone, id)
		}
	}
	if len(missing) == 0 && len(gone) == 0 {
		return nil
	}
	work, tx, cancel := try.Triple(indexer.BeginWrite(ctx, op))
	defer cancel()
	defer tx.Rollback()
	for _, reference := range missing {
		try.Check(MarkPending(work, tx, op, reference))
	}
	for _, id := range gone {
		try.Check(Remove(work, tx, op, id))
	}
	try.IO(tx.Commit(), platform.CodeInternal, false, "章节树记录同步提交失败")
	return nil
}

// build 读一篇发布正文，交给 PageIndex 建树，写回结果；失败由调用方记录原因和次数。
func build(ctx context.Context, op platform.OperationContext, runtime indexer.Runtime, documentID, revision, hash string) (caught error) {
	defer try.Return(&caught)
	document := try.Value(readPublished(ctx, op, runtime, documentID, revision))
	try.RejectIf(document.Reference.ContentHash != hash, platform.CodeStaleResult, false, "发布正文已变化，等下次重建")
	markdown, blocks := try.Pair(pageindex.BodyMarkdown(document.Body))
	route, routeErr := indexer.ReadTaskRoute(ctx, op, runtime, summaryTask)
	var problem *platform.Error
	summarize := routeErr == nil
	if routeErr != nil && !(errors.As(routeErr, &problem) && (problem.Code == platform.CodeNotFound || problem.Code == platform.CodeDependencyUnavailable)) {
		return routeErr
	}
	ctx = try.Value(modelruntime.WithModelOwner(ctx, "pageindex."+documentID))
	// 没配知识库模型时照样按标题建树，只是章节没有模型摘要；配好后重建即可补上。
	tree, err := pageindex.Build(ctx, pageindex.Options{Runtime: runtime.PageIndexRuntime, Markdown: markdown, Summary: summarize, SummaryTokens: summaryTokens,
		Complete: func(work context.Context, prompt string) (string, error) {
			return complete(work, op, route, prompt)
		}})
	if errors.Is(err, pageindex.ErrUnavailable) {
		return platform.NewError(platform.CodeDependencyUnavailable, false, "发布文件没有内嵌 PageIndex 运行时，用 make single 构建")
	}
	try.Check(err)
	description := ""
	if summarize {
		description, _ = complete(ctx, op, route, describePrompt(document.Title, tree))
	}
	payload := try.Value(json.Marshal(treePayload{Tree: tree, Blocks: blocks}))
	referenceJSON := try.Value(json.Marshal(document.Reference))
	work, tx, cancel := try.Triple(indexer.BeginWrite(context.WithoutCancel(ctx), op))
	defer cancel()
	defer tx.Rollback()
	try.IO(platform.Exec(work, tx, `UPDATE pageindex_trees SET published_revision_id=?,reference_json=?,title=?,description=?,tree_json=?,markdown=?,state='ready',failure='',attempts=0,updated_at=?
		WHERE site_id=? AND data_epoch=? AND document_id=? AND content_hash=?`,
		document.Reference.PublishedRevisionId, string(referenceJSON), document.Title, platform.Clip(strings.TrimSpace(description), 400), string(payload), markdown, platform.Now(),
		op.Actor.SiteID, op.DataEpoch, documentID, hash), platform.CodeInternal, false, "章节树保存失败")
	// 文档描述变了，全站概括随之重算（由 overview 后台循环执行）。
	try.IO(platform.Exec(work, tx, `UPDATE site_overview SET requested_generation=requested_generation+1 WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch), platform.CodeInternal, false, "全站概括重算请求不可写")
	try.IO(tx.Commit(), platform.CodeInternal, false, "章节树保存提交失败")
	return nil
}

func saveFailure(ctx context.Context, op platform.OperationContext, runtime indexer.Runtime, documentID, hash string, cause error) {
	work, tx, cancel, err := indexer.BeginWrite(ctx, op)
	if err != nil {
		return
	}
	defer cancel()
	defer tx.Rollback()
	state := "pending"
	var problem *platform.Error
	if errors.As(cause, &problem) && problem.Code == platform.CodeStaleResult {
		// 正文已变，新的发布事件会再标待建，这里不计失败次数。
		_ = platform.Exec(work, tx, `UPDATE pageindex_trees SET failure=?,updated_at=? WHERE site_id=? AND data_epoch=? AND document_id=?`, cause.Error(), platform.Now(), op.Actor.SiteID, op.DataEpoch, documentID)
		_ = tx.Commit()
		return
	}
	if err := platform.Exec(work, tx, `UPDATE pageindex_trees SET attempts=attempts+1,failure=?,updated_at=?,
		state=CASE WHEN attempts+1>=? THEN 'failed' ELSE ? END WHERE site_id=? AND data_epoch=? AND document_id=? AND content_hash=?`,
		platform.Clip(cause.Error(), 1000), platform.Now(), maxAttempts, state, op.Actor.SiteID, op.DataEpoch, documentID, hash); err == nil {
		_ = tx.Commit()
	}
}

// complete 用知识库模型执行 PageIndex 的一条提示；同一提示按哈希复用已付费结果。
func complete(ctx context.Context, op platform.OperationContext, route indexer.TaskRoute, prompt string) (_ string, caught error) {
	defer try.Return(&caught)
	key := "pageindex." + platform.HashBytes([]byte(prompt))
	outcome := try.Value(modelruntime.InvokeModel(ctx, op, modelruntime.InvokeModelInput{SemanticKey: key, Request: platform.CreateInvocationInput{
		TaskID: summaryTask, ProfileID: platform.Identifier(route.Profile.ProfileID), ExpectedRouteVersion: platform.Hash(route.RouteVersion), Capability: platform.CapabilityChat,
		MaximumOutputTokens: 1200, IDempotencyKey: key,
		Messages: []platform.GatewayMessage{{Role: "user", Content: prompt}},
	}}))
	text := try.Value(modelruntime.CompletedText(outcome, 65536))
	return strings.TrimSpace(text), nil
}

// describePrompt 沿用 PageIndex generate_doc_description 的提示，让文档描述和章节摘要出自同一套写法。
func describePrompt(title string, tree pageindex.Tree) string {
	outline, _ := json.Marshal(outlineOnly(tree.Structure))
	return "Your are an expert in generating descriptions for a document.\n" +
		"You are given a structure of a document. Your task is to generate a one-sentence description for the document, which makes it easy to distinguish the document from other documents.\n\n" +
		"Document Title: " + title + "\nDocument Structure: " + string(outline) + "\n\nDirectly return the description, do not include any other text."
}

func outlineOnly(nodes []pageindex.Node) []map[string]any {
	result := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		item := map[string]any{"title": node.Title, "summary": platform.Clip(firstNonEmpty(node.Summary, node.PrefixSummary), 300)}
		if len(node.Nodes) > 0 {
			item["nodes"] = outlineOnly(node.Nodes)
		}
		result = append(result, item)
	}
	return result
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// backgroundOperation 给建树一个足够长的截止时间（PageIndex 逐章调模型）。
func backgroundOperation(op platform.OperationContext) platform.OperationContext {
	id := platform.NewIdentifier()
	deadline := time.Now().UTC().Add(20 * time.Minute).Format(time.RFC3339Nano)
	return platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: "knowledge", Deadline: deadline, DataEpoch: op.DataEpoch, CostClass: platform.CostClassBackground,
		Actor: platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: deadline, Grants: []string{}}}
}

// TreeNode 是发布树里的一篇文档（前序）。
type TreeNode struct {
	DocumentID    string                   `json:"documentId"`
	ParentID      *string                  `json:"parentId"`
	Title         string                   `json:"title"`
	CanonicalPath string                   `json:"canonicalPath"`
	Reference     gen.PublishedRevisionRef `json:"reference"`
}

// PublishedTree 读 content 的公开发布树（前序）。
func PublishedTree(ctx context.Context, op platform.OperationContext, runtime indexer.Runtime) (_ []TreeNode, caught error) {
	defer try.Return(&caught)
	validate := runtime.Validators["ContentReadPublicTreeResult"]
	try.RejectIf(runtime.Content == nil || validate == nil, platform.CodeDependencyUnavailable, false, "发布树权威未装配")
	raw := try.Value(runtime.Content.ReadPublicTree(indexer.ServiceOperation(ctx, op)))
	try.Check(validate(raw))
	var tree struct {
		Nodes []TreeNode `json:"nodes"`
	}
	try.RejectIf(json.Unmarshal(raw, &tree) != nil, platform.CodeIntegrityError, false, "发布树不可读")
	return tree.Nodes, nil
}

type published struct {
	Reference gen.PublishedRevisionRef
	Title     string
	Body      []byte
}

func readPublished(ctx context.Context, op platform.OperationContext, runtime indexer.Runtime, documentID, revision string) (_ published, caught error) {
	defer try.Return(&caught)
	validate := runtime.Validators["ContentReadPublishedRevisionResult"]
	try.RejectIf(runtime.Content == nil || validate == nil, platform.CodeDependencyUnavailable, false, "正文权威未装配")
	raw := try.Value(runtime.Content.ReadPublishedRevision(indexer.ServiceOperation(ctx, op), documentID, url.Values{"publishedRevisionId": {revision}}))
	try.Check(validate(raw))
	var result struct {
		Reference gen.PublishedRevisionRef `json:"reference"`
		Metadata  struct {
			Title string `json:"title"`
		} `json:"metadata"`
		Body json.RawMessage `json:"body"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || result.Reference.DocumentId != documentID, platform.CodeIntegrityError, false, "正文权威引用不一致")
	return published{Reference: result.Reference, Title: result.Metadata.Title, Body: result.Body}, nil
}

// load 读一篇文档的章节树记录。
func load(ctx context.Context, op platform.OperationContext, runtime indexer.Runtime, documentID string) (_ stored, _ bool, caught error) {
	defer try.Return(&caught)
	var row stored
	var reference, payload string
	err := runtime.DB.QueryRowContext(ctx, `SELECT document_id,reference_json,title,description,tree_json,markdown,state,failure,updated_at
		FROM pageindex_trees WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, documentID).
		Scan(&row.DocumentID, &reference, &row.Title, &row.Description, &payload, &row.Markdown, &row.State, &row.Failure, &row.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	try.IO(err, platform.CodeInternal, false, "章节树不可读")
	var decoded treePayload
	_ = json.Unmarshal([]byte(payload), &decoded)
	row.Tree, row.Blocks = decoded.Tree, decoded.Blocks
	_ = json.Unmarshal([]byte(reference), &row.Reference)
	return row, true, nil
}
