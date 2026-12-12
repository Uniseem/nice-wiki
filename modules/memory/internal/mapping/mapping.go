// Package mapping 维护任务映射；所有写入投影完整注入预算。
package mapping

import (
	"context"
	"database/sql"
	"errors"

	"golang.org/x/text/language"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	memorycontext "nice-wiki/modules/memory/internal/context"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
)

type PutMappingInput = gen.PutMappingInput
type PutMappingResult = gen.PutMappingResult
type RemoveMappingInput struct {
	MappingId        string `json:"mappingId"`
	ExpectedRevision int    `json:"expectedRevision"`
	IdempotencyKey   string `json:"idempotencyKey"`
}
type RemoveMappingResult = gen.RemoveMappingResult

func PutMapping(ctx context.Context, op OperationContext, input PutMappingInput) (_ PutMappingResult, caught error) {
	defer try.Return(&caught)
	try.Check(memoryruntime.RequireManager(op))
	try.Check(memoryruntime.ValidateTask(input.Mapping.TaskId))
	if _, err := language.Parse(input.Mapping.Language); err != nil {
		return PutMappingResult{}, platform.NewError(platform.CodeValidation, false, "映射语言标签不合法")
	}
	var result PutMappingResult
	err := memoryruntime.Write(ctx, op, "memory.PutMapping", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		m := input.Mapping
		var revision int
		err := tx.QueryRowContext(ctx, `SELECT revision FROM task_mappings WHERE site_id=? AND mapping_id=?`, op.Actor.SiteID, m.MappingId).Scan(&revision)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return memoryruntime.DBError(err)
		}
		try.RejectIf(revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "映射版本已变化")
		m.Revision = revision + 1
		e, err := s.ReadEntryObject(ctx, tx, op.Actor.SiteID, m.EntryId, nil)
		try.Check(err)
		try.RejectIf(e.Language != m.Language && e.Language != "und", platform.CodeValidation, false, "映射语言与记忆条目不相容")
		projection, err := memorycontext.ValidateProjectedBudgets(ctx, s, tx, op.Actor.SiteID, nil, &m, nil)
		try.Check(err)
		var other string
		err = tx.QueryRowContext(ctx, `SELECT mapping_id FROM task_mappings WHERE site_id=? AND task_id=? AND entry_id=? AND language=? AND deleted=0 AND mapping_id<>?`, op.Actor.SiteID, m.TaskId, m.EntryId, m.Language, m.MappingId).Scan(&other)
		try.RejectIf(err == nil, platform.CodeConflict, false, "同任务、条目与语言映射已存在")
		if !errors.Is(err, sql.ErrNoRows) {
			return memoryruntime.DBError(err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_mappings(site_id,mapping_id,task_id,entry_id,order_value,enabled,language,revision,deleted) VALUES(?,?,?,?,?,?,?,?,0) ON CONFLICT(site_id,mapping_id) DO UPDATE SET task_id=excluded.task_id,entry_id=excluded.entry_id,order_value=excluded.order_value,enabled=excluded.enabled,language=excluded.language,revision=excluded.revision,deleted=0`, op.Actor.SiteID, m.MappingId, m.TaskId, m.EntryId, m.Order, m.Enabled, m.Language, m.Revision)
		try.Map(err, memoryruntime.DBError)
		result.Mapping = m
		result.MappingRevision, err = advance(ctx, tx)
		try.Check(err)
		return memorycontext.EmitContextChanged(ctx, tx, op, projection.AffectedTaskIds)
	})
	return result, err
}
func RemoveMapping(ctx context.Context, op OperationContext, input RemoveMappingInput) (RemoveMappingResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return RemoveMappingResult{}, err
	}
	var result RemoveMappingResult
	err := memoryruntime.Write(ctx, op, "memory.RemoveMapping", input.IdempotencyKey, input, &result, func(_ *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var revision int
		var task string
		err := tx.QueryRowContext(ctx, `SELECT revision,task_id FROM task_mappings WHERE site_id=? AND mapping_id=? AND deleted=0`, op.Actor.SiteID, input.MappingId).Scan(&revision, &task)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "任务映射不存在")
		try.Map(err, memoryruntime.DBError)
		try.RejectIf(revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "映射版本已变化")
		_, err = tx.ExecContext(ctx, `UPDATE task_mappings SET deleted=1,enabled=0,revision=revision+1 WHERE site_id=? AND mapping_id=? AND revision=? AND deleted=0`, op.Actor.SiteID, input.MappingId, revision)
		try.Map(err, memoryruntime.DBError)
		result.Removed = true
		result.MappingRevision, err = advance(ctx, tx)
		try.Check(err)
		return memorycontext.EmitContextChanged(ctx, tx, op, []string{task})
	})
	return result, err
}
func advance(ctx context.Context, tx *sql.Tx) (int, error) {
	_, err := tx.ExecContext(ctx, `UPDATE runtime_state SET memory_generation=memory_generation+1,mapping_revision=mapping_revision+1,updated_at=? WHERE id=1`, platform.Now())
	if err != nil {
		return 0, memoryruntime.DBError(err)
	}
	var revision int
	err = tx.QueryRowContext(ctx, `SELECT mapping_revision FROM runtime_state WHERE id=1`).Scan(&revision)
	return revision, memoryruntime.DBError(err)
}

type OperationContext = platform.OperationContext
type ListMappingsInput struct {
	TaskId   string  `json:"taskId"`
	Language *string `json:"language,omitempty"`
}
type ListMappingsResult = gen.ListMappingsResult

func ListMappings(ctx context.Context, op OperationContext, input ListMappingsInput) (_ ListMappingsResult, caught error) {
	defer try.Return(&caught)
	try.Check(memoryruntime.RequireManager(op))
	try.Check(memoryruntime.ValidateTask(input.TaskId))
	result := ListMappingsResult{Mappings: []gen.TaskMapping{}}
	err := memoryruntime.ReadSnapshot(ctx, func(_ *memoryruntime.Store, tx *sql.Tx) error {
		list, err := memorycontext.ReadMappings(ctx, tx, op.Actor.SiteID)
		if err != nil {
			return err
		}
		for _, m := range list {
			if m.TaskId == input.TaskId && (input.Language == nil || m.Language == *input.Language) {
				result.Mappings = append(result.Mappings, m)
			}
		}
		return memoryruntime.DBError(tx.QueryRowContext(ctx, `SELECT mapping_revision FROM runtime_state WHERE id=1`).Scan(&result.MappingRevision))
	})
	return result, err
}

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
