package memorycontext

import (
	"context"
	"database/sql"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
)

type ResolveContextInput = gen.ResolveContextInput
type MemoryContext = gen.MemoryContext

func allowedCaller(caller, task string) bool {
	switch caller {
	case "qa":
		return task == "qa.preflight" || task == "qa.answer" || task == "qa.cache-match" || task == "qa.cache-translate" || task == "qa.compact"
	case "knowledge":
		return task == "qa.inspect" || task == "knowledge.context" || task == "knowledge.describe" || task == "knowledge.describe-visual" || task == "knowledge.extract-attachment" || task == "knowledge.embed" || task == "knowledge.rerank"
	case "localization":
		return task == "localization.document" || task == "localization.ui" || task == "localization.terms" || task == "localization.review" || task == "localization.suggest"
	case "memory":
		return task == "memory.assistant" || task == "memory.overview"
	case "content":
		return task == "content.slug" || task == "content.seo"
	}
	return false
}
func ResolveContext(ctx context.Context, op OperationContext, input ResolveContextInput) (_ MemoryContext, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "service" || !allowedCaller(op.CallerService, input.TaskId), platform.CodeForbidden, false, "调用服务无权解析此任务记忆")
	var result MemoryContext
	var rendered RenderContextResult
	err := memoryruntime.ReadSnapshot(ctx, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var revision int
		var epoch string
		try.Map(tx.QueryRowContext(ctx, `SELECT mapping_revision,data_epoch FROM runtime_state WHERE id=1`).Scan(&revision, &epoch), memoryruntime.DBError)
		try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "记忆快照数据代次已变化")
		entries, err := s.ReadAllEntries(ctx, tx, op.Actor.SiteID)
		try.Check(err)
		mappings, err := ReadMappings(ctx, tx, op.Actor.SiteID)
		try.Check(err)
		budget, err := ReadTaskBudget(ctx, tx, op.Actor.SiteID, input.TaskId)
		try.Check(err)
		selected := SelectContextEntries(entries, mappings, input.TaskId, input.Language)
		rendered, err = RenderContext(ctx, op, RenderContextInput{Entries: selected.Entries, TaskId: input.TaskId, Language: input.Language, MappingRevision: revision, Budget: budget})
		try.Check(err)
		result = MemoryContext{TaskId: input.TaskId, Language: input.Language, Text: rendered.Text, VersionHash: rendered.Manifest.VersionHash, MappingRevision: revision, ByteSize: rendered.Manifest.ByteSize}
		return nil
	})
	try.Check(err)
	// 派生清单与业务快照分开保存；清单只引用已经核验的不可变修订。
	err = memoryruntime.SaveContextManifest(ctx, op, rendered.Manifest.SnapshotId, input.TaskId, input.Language, rendered.Manifest.MappingRevision, rendered.Manifest.VersionHash, rendered.Manifest.BodyHash, rendered.Manifest.ByteSize, rendered.Manifest)
	try.Check(err)
	return result, nil
}
