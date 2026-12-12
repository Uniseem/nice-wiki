// Package memorycontext 组装固定版本记忆，不调用模型或外域存储。
package memorycontext

import (
	"context"
	"database/sql"
	"sort"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
)

type ResolveContextInput = gen.ResolveContextInput
type MemoryContext = gen.MemoryContext
type OperationContext = platform.OperationContext

// ResolveContext 返回全部启用条目。任务和语言只用于调用方固定版本，不参与筛选。
func ResolveContext(ctx context.Context, op OperationContext, input ResolveContextInput) (_ MemoryContext, caught error) {
	defer try.Return(&caught)
	switch op.CallerService {
	case "qa", "knowledge", "localization", "content":
	default:
		return MemoryContext{}, platform.NewError(platform.CodeForbidden, false, "调用服务无权读取记忆上下文")
	}
	try.RejectIf(op.Actor.Kind != "service", platform.CodeForbidden, false, "记忆上下文只接受服务身份")
	var result MemoryContext
	err := memoryruntime.ReadSnapshot(ctx, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var generation int
		var epoch string
		try.Map(tx.QueryRowContext(ctx, `SELECT memory_generation,data_epoch FROM runtime_state WHERE id=1`).Scan(&generation, &epoch), memoryruntime.DBError)
		try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "记忆快照数据代次已变化")
		entries := try.Value(s.ReadAllEntries(ctx, tx, op.Actor.SiteID))
		text := RenderText(ApplyContextBudget(SelectContextEntries(entries)))
		result = MemoryContext{
			TaskId: input.TaskId, Language: input.Language, Text: text,
			VersionHash:     platform.HashBytes([]byte(input.TaskId + "\x00" + input.Language + "\x00" + text)),
			MappingRevision: 0, ByteSize: len(text),
		}
		return nil
	})
	try.Check(err)
	return result, nil
}

// SelectContextEntries 按优先级和条目ID稳定排列全部启用条目。
func SelectContextEntries(entries []gen.MemoryEntry) []gen.MemoryEntry {
	list := make([]gen.MemoryEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.State == "active" {
			list = append(list, entry)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority > list[j].Priority
		}
		return list[i].EntryId < list[j].EntryId
	})
	return list
}

const maximumContextBytes = 256 << 10

// ApplyContextBudget 只对异常大的上下文截断低优先级条目，正常情况全部注入。
func ApplyContextBudget(entries []gen.MemoryEntry) []gen.MemoryEntry {
	for len(entries) > 0 && len(RenderText(entries)) > maximumContextBytes {
		entries = entries[:len(entries)-1]
	}
	return entries
}

// RenderText 为每条记忆加稳定边界，正文保持原义。
func RenderText(entries []gen.MemoryEntry) string {
	var text strings.Builder
	for _, entry := range entries {
		meta, _ := platform.CanonicalJSON(map[string]any{"entryId": entry.EntryId, "version": entry.Version, "title": entry.Title, "description": entry.Description})
		text.WriteString("<memory-entry ")
		text.Write(meta)
		text.WriteString(">\n")
		text.WriteString(entry.Body)
		text.WriteString("\n</memory-entry>\n")
	}
	return text.String()
}

// EmitContextChanged 在条目事务内发布上下文变化通知。
func EmitContextChanged(ctx context.Context, tx *sql.Tx, op OperationContext) (caught error) {
	defer try.Return(&caught)
	var generation int
	try.Map(tx.QueryRowContext(ctx, `SELECT memory_generation FROM runtime_state WHERE id=1`).Scan(&generation), memoryruntime.DBError)
	return memoryruntime.Emit(tx, op, "memory.context.changed", "memory-context", generation, map[string]any{"memoryGeneration": generation, "mappingRevision": 0, "taskIds": []string{}, "dataEpoch": op.DataEpoch})
}
