package mapping

import (
	"context"
	"database/sql"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	memorycontext "nice-wiki/modules/memory/internal/context"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
)

type ReorderMappingsInput = gen.ReorderMappingsInput
type ReorderMappingsResult = gen.ReorderMappingsResult

func ReorderMappings(ctx context.Context, op OperationContext, input ReorderMappingsInput) (_ ReorderMappingsResult, caught error) {
	defer try.Return(&caught)
	try.Check(memoryruntime.RequireManager(op))
	try.Check(memoryruntime.ValidateTask(input.TaskId))
	var result ReorderMappingsResult
	err := memoryruntime.Write(ctx, op, "memory.ReorderMappings", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var revision int
		try.Map(tx.QueryRowContext(ctx, `SELECT mapping_revision FROM runtime_state WHERE id=1`).Scan(&revision), memoryruntime.DBError)
		try.RejectIf(revision != input.ExpectedMappingRevision, platform.CodeVersionMismatch, false, "映射全局版本已变化")
		all, err := memorycontext.ReadMappings(ctx, tx, op.Actor.SiteID)
		try.Check(err)
		byID := map[string]gen.TaskMapping{}
		for _, m := range all {
			if m.TaskId == input.TaskId {
				byID[m.MappingId] = m
			}
		}
		try.RejectIf(len(byID) != len(input.MappingIds), platform.CodeValidation, false, "映射重排必须包含完整集合")
		result.Mappings = []gen.TaskMapping{}
		for i, id := range input.MappingIds {
			m, ok := byID[id]
			try.RejectIf(!ok, platform.CodeValidation, false, "映射重排有重复或未知条目")
			delete(byID, id)
			m.Order = i * 10
			m.Revision++
			_, err = tx.ExecContext(ctx, `UPDATE task_mappings SET order_value=?,revision=? WHERE site_id=? AND mapping_id=? AND deleted=0`, m.Order, m.Revision, op.Actor.SiteID, id)
			try.Map(err, memoryruntime.DBError)
			result.Mappings = append(result.Mappings, m)
		}
		b, err := memorycontext.ReadTaskBudget(ctx, tx, op.Actor.SiteID, input.TaskId)
		try.Check(err)
		_, err = memorycontext.ValidateProjectedBudgets(ctx, s, tx, op.Actor.SiteID, nil, nil, &b)
		try.Check(err)
		result.MappingRevision, err = advance(ctx, tx)
		try.Check(err)
		return memorycontext.EmitContextChanged(ctx, tx, op, []string{input.TaskId})
	})
	return result, err
}
