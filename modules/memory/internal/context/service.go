// Package memorycontext 组装固定版本记忆；不调用模型或外域存储。
package memorycontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"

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

type ValidateProjectedBudgetsInput struct {
	ProposedEntry   *gen.MemoryEntry `json:"proposedEntry,omitempty"`
	ProposedMapping *gen.TaskMapping `json:"proposedMapping,omitempty"`
}
type ValidateProjectedBudgetsResult struct {
	Valid             bool     `json:"valid"`
	AffectedTaskIds   []string `json:"affectedTaskIds"`
	ProjectedBytes    []int    `json:"projectedBytes"`
	OverBudgetTaskIds []string `json:"overBudgetTaskIds"`
}

// ValidateProjection 用与 resolve 同一渲染器投影全部受影响语言，任何超预算均拒绝提交。
func ValidateProjectedBudgets(ctx context.Context, s *memoryruntime.Store, q memoryruntime.Queryer, site string, entry *gen.MemoryEntry, mapping *gen.TaskMapping, budget *gen.TaskBudget) (_ ValidateProjectedBudgetsResult, caught error) {
	defer try.Return(&caught)
	entries := try.Value(s.ReadAllEntries(ctx, q, site))
	mappings := try.Value(ReadMappings(ctx, q, site))
	affected := map[string]bool{}
	if entry != nil {
		found := false
		for i, e := range entries {
			if e.EntryId == entry.EntryId {
				entries[i] = *entry
				found = true
			}
		}
		if !found {
			entries = append(entries, *entry)
		}
		for _, m := range mappings {
			if m.EntryId == entry.EntryId {
				affected[m.TaskId] = true
			}
		}
	}
	if mapping != nil {
		found := false
		for i, m := range mappings {
			if m.MappingId == mapping.MappingId {
				affected[m.TaskId] = true
				mappings[i] = *mapping
				found = true
			}
		}
		if !found {
			mappings = append(mappings, *mapping)
		}
		affected[mapping.TaskId] = true
	}
	if budget != nil {
		affected[budget.TaskId] = true
	}
	tasks := make([]string, 0, len(affected))
	for task := range affected {
		tasks = append(tasks, task)
	}
	sort.Strings(tasks)
	result := ValidateProjectedBudgetsResult{Valid: true, AffectedTaskIds: tasks, ProjectedBytes: []int{}, OverBudgetTaskIds: []string{}}
	for _, task := range tasks {
		b, err := ReadTaskBudget(ctx, q, site, task)
		if err != nil {
			return result, err
		}
		if budget != nil && budget.TaskId == task {
			b = *budget
		}
		langs := map[string]bool{"und": true}
		for _, m := range mappings {
			if m.TaskId == task {
				langs[m.Language] = true
			}
		}
		for _, e := range entries {
			langs[e.Language] = true
		}
		maxBytes := 0
		over := false
		for language := range langs {
			selection := SelectContextEntries(entries, mappings, task, language)
			n := len([]byte(RenderText(selection.Entries)))
			if n > maxBytes {
				maxBytes = n
			}
			if n > b.MaximumBytes || len(selection.Entries) > b.MaximumEntries {
				over = true
			}
		}
		result.ProjectedBytes = append(result.ProjectedBytes, maxBytes)
		if over {
			result.Valid = false
			result.OverBudgetTaskIds = append(result.OverBudgetTaskIds, task)
		}
	}
	if !result.Valid {
		return result, platform.NewError(platform.CodeValidation, false, "记忆任务注入超出预算：%s", joinTaskIDs(result.OverBudgetTaskIds))
	}
	return result, nil
}
func joinTaskIDs(ids []string) string {
	v := ""
	for i, id := range ids {
		if i > 0 {
			v += ","
		}
		v += id
	}
	return v
}
func EmitContextChanged(ctx context.Context, tx *sql.Tx, op OperationContext, tasks []string) error {
	var generation, revision int
	if err := tx.QueryRowContext(ctx, `SELECT memory_generation,mapping_revision FROM runtime_state WHERE id=1`).Scan(&generation, &revision); err != nil {
		return memoryruntime.DBError(err)
	}
	return memoryruntime.Emit(tx, op, "memory.context.changed", "memory-context", generation, map[string]any{"memoryGeneration": generation, "mappingRevision": revision, "taskIds": tasks, "dataEpoch": op.DataEpoch})
}

type SelectContextEntriesInput struct {
	TaskId          string `json:"taskId"`
	Language        string `json:"language"`
	MappingRevision int    `json:"mappingRevision"`
}
type SelectContextEntriesResult struct {
	Entries    []gen.MemoryEntry `json:"entries"`
	MappingIds []string          `json:"mappingIds"`
}

func ReadMappings(ctx context.Context, q memoryruntime.Queryer, site string) ([]gen.TaskMapping, error) {
	rows, err := q.QueryContext(ctx, `SELECT mapping_id,task_id,entry_id,order_value,enabled,language,revision FROM task_mappings WHERE site_id=? AND deleted=0 ORDER BY order_value,mapping_id`, site)
	if err != nil {
		return nil, memoryruntime.DBError(err)
	}
	defer rows.Close()
	list := []gen.TaskMapping{}
	for rows.Next() {
		var m gen.TaskMapping
		if err = rows.Scan(&m.MappingId, &m.TaskId, &m.EntryId, &m.Order, &m.Enabled, &m.Language, &m.Revision); err != nil {
			return nil, memoryruntime.DBError(err)
		}
		list = append(list, m)
	}
	return list, memoryruntime.DBError(rows.Err())
}

// SelectContextEntries 选出注入的记忆：所有启用的条目都注入给每个 AI 任务，不分任务、不分语言（用户自己写的纯文本，数量有限）。
// 优先级高的在前，同优先级按条目 ID 稳定排序。mappings 等参数保留只为兼容旧调用。
func SelectContextEntries(entries []gen.MemoryEntry, mappings []gen.TaskMapping, task, language string) SelectContextEntriesResult {
	list := make([]gen.MemoryEntry, 0, len(entries))
	for _, e := range entries {
		if e.State == "active" {
			list = append(list, e)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority > list[j].Priority
		}
		return list[i].EntryId < list[j].EntryId
	})
	return SelectContextEntriesResult{Entries: list, MappingIds: []string{}}
}

type OperationContext = platform.OperationContext
type ReadTaskBudgetInput struct {
	TaskId string `json:"taskId"`
}
type ReadTaskBudgetResult struct {
	Budget gen.TaskBudget `json:"budget"`
}
type ListTaskBudgetsInput struct{}
type ListTaskBudgetsResult = gen.ListTaskBudgetsResult
type PutTaskBudgetInput = gen.PutTaskBudgetInput
type PutTaskBudgetResult = gen.PutTaskBudgetResult

func ReadTaskBudget(ctx context.Context, q memoryruntime.Queryer, site, task string) (gen.TaskBudget, error) {
	b := gen.TaskBudget{TaskId: task, MaximumBytes: 5120, MaximumEntries: 64, Revision: 0}
	err := q.QueryRowContext(ctx, `SELECT maximum_bytes,maximum_entries,revision FROM task_budgets WHERE site_id=? AND task_id=?`, site, task).Scan(&b.MaximumBytes, &b.MaximumEntries, &b.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return b, nil
	}
	return b, memoryruntime.DBError(err)
}
func ListTaskBudgets(ctx context.Context, op OperationContext, input ListTaskBudgetsInput) (ListTaskBudgetsResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return ListTaskBudgetsResult{}, err
	}
	result := ListTaskBudgetsResult{Budgets: []gen.TaskBudget{}}
	err := memoryruntime.ReadSnapshot(ctx, func(_ *memoryruntime.Store, tx *sql.Tx) error {
		for _, task := range memoryruntime.TaskIDs {
			b, err := ReadTaskBudget(ctx, tx, op.Actor.SiteID, task)
			if err != nil {
				return err
			}
			result.Budgets = append(result.Budgets, b)
		}
		return nil
	})
	return result, err
}
func PutTaskBudget(ctx context.Context, op OperationContext, input PutTaskBudgetInput) (_ PutTaskBudgetResult, caught error) {
	defer try.Return(&caught)
	try.Check(memoryruntime.RequireManager(op))
	try.Check(memoryruntime.ValidateTask(input.Budget.TaskId))
	try.RejectIf(input.Budget.MaximumBytes < 1024 || input.Budget.MaximumBytes > 65536 || input.Budget.MaximumEntries < 1 || input.Budget.MaximumEntries > 64, platform.CodeValidation, false, "记忆任务预算超出范围")
	var result PutTaskBudgetResult
	err := memoryruntime.Write(ctx, op, "memory.PutTaskBudget", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		current, err := ReadTaskBudget(ctx, tx, op.Actor.SiteID, input.Budget.TaskId)
		try.Check(err)
		try.RejectIf(current.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "任务预算版本已变化")
		next := input.Budget
		next.Revision = current.Revision + 1
		_, err = ValidateProjectedBudgets(ctx, s, tx, op.Actor.SiteID, nil, nil, &next)
		try.Check(err)
		_, err = tx.ExecContext(ctx, `INSERT INTO task_budgets(site_id,task_id,maximum_bytes,maximum_entries,revision) VALUES(?,?,?,?,?) ON CONFLICT(site_id,task_id) DO UPDATE SET maximum_bytes=excluded.maximum_bytes,maximum_entries=excluded.maximum_entries,revision=excluded.revision`, op.Actor.SiteID, next.TaskId, next.MaximumBytes, next.MaximumEntries, next.Revision)
		try.Map(err, memoryruntime.DBError)
		_, err = tx.ExecContext(ctx, `UPDATE runtime_state SET memory_generation=memory_generation+1,updated_at=? WHERE id=1`, platform.Now())
		try.Map(err, memoryruntime.DBError)
		result.Budget = next
		return EmitContextChanged(ctx, tx, op, []string{next.TaskId})
	})
	return result, err
}

const RendererVersion = "memory-context-v1"

type ContextManifest struct {
	SnapshotId      string   `json:"snapshotId"`
	TaskId          string   `json:"taskId"`
	Language        string   `json:"language"`
	EntryIds        []string `json:"entryIds"`
	EntryVersions   []int    `json:"entryVersions"`
	MappingRevision int      `json:"mappingRevision"`
	RendererVersion string   `json:"rendererVersion"`
	BodyHash        string   `json:"bodyHash"`
	VersionHash     string   `json:"versionHash"`
	ByteSize        int      `json:"byteSize"`
	BudgetRevision  int      `json:"budgetRevision"`
	MaximumBytes    int      `json:"maximumBytes"`
	MaximumEntries  int      `json:"maximumEntries"`
	EntryLanguages  []string `json:"entryLanguages"`
	EntryBodyHashes []string `json:"entryBodyHashes"`
}
type ApplyContextBudgetInput struct {
	Entries []gen.MemoryEntry `json:"entries"`
	Budget  gen.TaskBudget    `json:"budget"`
}
type ApplyContextBudgetResult struct {
	Entries    []gen.MemoryEntry `json:"entries"`
	OmittedIds []string          `json:"omittedIds"`
	ByteSize   int               `json:"byteSize"`
}
type RenderContextInput struct {
	Entries         []gen.MemoryEntry
	TaskId          string
	Language        string
	MappingRevision int
	Budget          gen.TaskBudget
}
type RenderContextResult struct {
	Text     string          `json:"text"`
	Manifest ContextManifest `json:"manifest"`
}

// RenderText 每条以 JSON 标识边界，正文保持原义；按字符串字节计算预算。
func RenderText(entries []gen.MemoryEntry) string {
	var text strings.Builder
	for _, e := range entries {
		meta, _ := platform.CanonicalJSON(map[string]any{"entryId": e.EntryId, "version": e.Version, "title": e.Title, "description": e.Description})
		text.WriteString("<memory-entry ")
		text.Write(meta)
		text.WriteString(">\n")
		text.WriteString(e.Body)
		text.WriteString("\n</memory-entry>\n")
	}
	return text.String()
}

// maximumContextBytes 是全部注入时的总上限，只防异常数据撑爆模型窗口；正常情况下全部注入。
const maximumContextBytes = 256 << 10

// ApplyContextBudget 全部注入；总量超过上限时从末尾（优先级低的）开始省略，不再因预算报错让调用方整轮失败。
func ApplyContextBudget(ctx context.Context, op OperationContext, input ApplyContextBudgetInput) (ApplyContextBudgetResult, error) {
	kept := input.Entries
	omitted := []string{}
	for len(kept) > 0 && len([]byte(RenderText(kept))) > maximumContextBytes {
		omitted = append(omitted, kept[len(kept)-1].EntryId)
		kept = kept[:len(kept)-1]
	}
	return ApplyContextBudgetResult{Entries: kept, OmittedIds: omitted, ByteSize: len([]byte(RenderText(kept)))}, nil
}
func RenderContext(ctx context.Context, op OperationContext, input RenderContextInput) (_ RenderContextResult, caught error) {
	defer try.Return(&caught)
	bounded := try.Value(ApplyContextBudget(ctx, op, ApplyContextBudgetInput{Entries: input.Entries, Budget: input.Budget}))
	text := RenderText(bounded.Entries)
	m := ContextManifest{TaskId: input.TaskId, Language: input.Language, EntryIds: []string{}, EntryVersions: []int{}, MappingRevision: input.MappingRevision, RendererVersion: RendererVersion, BodyHash: platform.HashBytes([]byte(text)), ByteSize: len([]byte(text)), BudgetRevision: input.Budget.Revision, MaximumBytes: input.Budget.MaximumBytes, MaximumEntries: input.Budget.MaximumEntries, EntryLanguages: []string{}, EntryBodyHashes: []string{}}
	for _, e := range bounded.Entries {
		m.EntryIds = append(m.EntryIds, e.EntryId)
		m.EntryVersions = append(m.EntryVersions, e.Version)
		m.EntryLanguages = append(m.EntryLanguages, e.Language)
		m.EntryBodyHashes = append(m.EntryBodyHashes, e.BodyHash)
	}
	// hash 不包含自引用的 versionHash/snapshotId；相同输入生成相同版本。
	raw, _ := json.Marshal(m)
	var obj map[string]any
	_ = json.Unmarshal(raw, &obj)
	delete(obj, "snapshotId")
	delete(obj, "versionHash")
	canonical, err := platform.CanonicalJSON(obj)
	try.RejectIf(err != nil, platform.CodeInternal, false, "记忆清单不可编码")
	m.VersionHash = platform.HashBytes(canonical)
	m.SnapshotId = "ctx-" + m.VersionHash
	return RenderContextResult{Text: text, Manifest: m}, nil
}

type ReadContextManifestInput struct {
	VersionHash string `json:"versionHash"`
}
type ReadContextManifestResult struct {
	Manifest ContextManifest `json:"manifest"`
}

func ReadContextManifest(ctx context.Context, op OperationContext, input ReadContextManifestInput) (ReadContextManifestResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return ReadContextManifestResult{}, err
	}
	var result ReadContextManifestResult
	err := memoryruntime.ReadSnapshot(ctx, func(_ *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT manifest_json FROM context_snapshots WHERE site_id=? AND manifest_hash=?`, op.Actor.SiteID, input.VersionHash).Scan(&raw)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "记忆注入清单不存在")
		try.Map(err, memoryruntime.DBError)
		try.RejectIf(json.Unmarshal(raw, &result.Manifest) != nil || result.Manifest.VersionHash != input.VersionHash, platform.CodeIntegrityError, false, "记忆注入清单损坏")
		return nil
	})
	return result, err
}
