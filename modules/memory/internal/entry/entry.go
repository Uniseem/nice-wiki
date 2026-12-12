// Package entry 实现人工记忆条目的权威 Markdown 修订。
package entry

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	memorycontext "nice-wiki/modules/memory/internal/context"
	"nice-wiki/modules/memory/internal/gen"
	memoryruntime "nice-wiki/modules/memory/internal/runtime"
)

type CreateEntryInput = gen.CreateEntryInput
type CreateEntryResult = gen.CreateEntryResult
type UpdateEntryInput = gen.UpdateEntryInput
type UpdateEntryResult = gen.UpdateEntryResult
type ArchiveEntryInput = gen.ArchiveEntryInput
type ArchiveEntryResult = gen.ArchiveEntryResult
type RestoreEntryInput = gen.RestoreEntryInput
type RestoreEntryResult = gen.RestoreEntryResult

func CreateEntry(ctx context.Context, op OperationContext, input CreateEntryInput) (CreateEntryResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return CreateEntryResult{}, err
	}
	var result CreateEntryResult
	err := memoryruntime.Write(ctx, op, "memory.CreateEntry", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM entry_current WHERE site_id=? AND entry_id=?`, op.Actor.SiteID, input.Entry.EntryId).Scan(&exists)
		try.RejectIf(err == nil, platform.CodeConflict, false, "记忆条目已经存在")
		if !errors.Is(err, sql.ErrNoRows) {
			return memoryruntime.DBError(err)
		}
		e := input.Entry
		try.RejectIf(e.Version != 0, platform.CodeValidation, false, "新记忆条目必须为版本0")
		e.State = "active"
		e.Source = "manual"
		e.AutoUpdateEnabled = false
		result.Entry, err = PersistVersion(ctx, s, tx, op, e, nil)
		return err
	})
	return result, err
}
func UpdateEntry(ctx context.Context, op OperationContext, input UpdateEntryInput) (UpdateEntryResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return UpdateEntryResult{}, err
	}
	var result UpdateEntryResult
	err := memoryruntime.Write(ctx, op, "memory.UpdateEntry", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		current, err := s.ReadEntryObject(ctx, tx, op.Actor.SiteID, input.Entry.EntryId, nil)
		try.Check(err)
		try.RejectIf(current.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "记忆版本已变化")
		try.RejectIf(current.State != "active", platform.CodeConflict, false, "归档记忆须先恢复")
		e := input.Entry
		e.Version = current.Version + 1
		e.State = current.State
		e.Source = "manual"
		e.AutoUpdateEnabled = false
		result.Entry, err = PersistVersion(ctx, s, tx, op, e, &current.Version)
		return err
	})
	return result, err
}
func PersistVersion(ctx context.Context, s *memoryruntime.Store, tx *sql.Tx, op OperationContext, e gen.MemoryEntry, previous *int) (_ gen.MemoryEntry, caught error) {
	defer try.Return(&caught)
	normalized, err := ValidateEntry(e)
	try.Check(err)
	normalized.UpdatedAt = time.Now().UTC()
	projection, err := memorycontext.ValidateProjectedBudgets(ctx, s, tx, op.Actor.SiteID, &normalized, nil, nil)
	try.Check(err)
	saved, err := s.SaveEntryObject(ctx, tx, op.Actor.SiteID, normalized)
	try.Check(err)
	err = memoryruntime.InsertEntryVersion(ctx, tx, op, saved, previous)
	try.Check(err)
	err = memoryruntime.Emit(tx, op, "memory.entry.changed", saved.EntryId, saved.Version, map[string]any{"entryId": saved.EntryId, "version": saved.Version, "bodyHash": saved.BodyHash, "affectedTaskIds": projection.AffectedTaskIds})
	try.Check(err)
	err = memorycontext.EmitContextChanged(ctx, tx, op, projection.AffectedTaskIds)
	try.Check(err)
	return saved, nil
}
func ArchiveEntry(ctx context.Context, op OperationContext, input ArchiveEntryInput) (ArchiveEntryResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return ArchiveEntryResult{}, err
	}
	var result ArchiveEntryResult
	err := memoryruntime.Write(ctx, op, "memory.ArchiveEntry", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		current, err := s.ReadEntryObject(ctx, tx, op.Actor.SiteID, input.EntryId, nil)
		try.Check(err)
		try.RejectIf(current.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "记忆版本已变化")
		try.RejectIf(current.State != "active", platform.CodeConflict, false, "记忆已归档")
		previous := current.Version
		current.Version++
		current.State = "archived"
		current.AutoUpdateEnabled = false
		result.Entry, err = PersistVersion(ctx, s, tx, op, current, &previous)
		return err
	})
	return result, err
}
func RestoreEntry(ctx context.Context, op OperationContext, input RestoreEntryInput) (RestoreEntryResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return RestoreEntryResult{}, err
	}
	var result RestoreEntryResult
	err := memoryruntime.Write(ctx, op, "memory.RestoreEntry", input.IdempotencyKey, input, &result, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		current, err := s.ReadEntryObject(ctx, tx, op.Actor.SiteID, input.EntryId, nil)
		try.Check(err)
		try.RejectIf(current.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "记忆版本已变化")
		try.RejectIf(current.State != "archived", platform.CodeConflict, false, "记忆未归档")
		previous := current.Version
		current.Version++
		current.State = "active"
		current.AutoUpdateEnabled = false
		result.Entry, err = PersistVersion(ctx, s, tx, op, current, &previous)
		return err
	})
	return result, err
}

type ReadEntryInput struct {
	EntryId string `json:"entryId"`
	Version *int   `json:"version,omitempty"`
}
type ReadEntryResult = gen.ReadEntryResult
type ListEntriesInput struct {
	State    *string `json:"state,omitempty"`
	Language *string `json:"language,omitempty"`
	Cursor   *string `json:"cursor,omitempty"`
	Limit    int     `json:"limit"`
}
type ListEntriesResult = gen.ListEntriesResult

func ReadEntry(ctx context.Context, op OperationContext, input ReadEntryInput) (ReadEntryResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return ReadEntryResult{}, err
	}
	var result ReadEntryResult
	err := memoryruntime.ReadSnapshot(ctx, func(s *memoryruntime.Store, tx *sql.Tx) error {
		var err error
		result.Entry, err = s.ReadEntryObject(ctx, tx, op.Actor.SiteID, input.EntryId, input.Version)
		return err
	})
	return result, err
}

type entryCursor struct {
	Site     string  `json:"site"`
	State    *string `json:"state"`
	Language *string `json:"language"`
	Last     string  `json:"last"`
}

func ListEntries(ctx context.Context, op OperationContext, input ListEntriesInput) (ListEntriesResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return ListEntriesResult{}, err
	}
	result := ListEntriesResult{Entries: []gen.MemoryEntry{}}
	err := memoryruntime.ReadSnapshot(ctx, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		cursor := entryCursor{Site: op.Actor.SiteID, State: input.State, Language: input.Language}
		if input.Cursor != nil {
			raw, err := base64.RawURLEncoding.DecodeString(*input.Cursor)
			try.RejectIf(err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Site != op.Actor.SiteID || !sameFilter(cursor.State, input.State) || !sameFilter(cursor.Language, input.Language), platform.CodeValidation, false, "记忆列表游标不匹配")
		}
		query := `SELECT e.entry_id FROM memory_entries e JOIN entry_current c ON c.site_id=e.site_id AND c.entry_id=e.entry_id AND c.version=e.version WHERE e.site_id=? AND e.entry_id>?`
		args := []any{op.Actor.SiteID, cursor.Last}
		if input.State != nil {
			query += ` AND e.state=?`
			args = append(args, *input.State)
		}
		if input.Language != nil {
			query += ` AND e.language=?`
			args = append(args, *input.Language)
		}
		query += ` ORDER BY e.entry_id LIMIT ?`
		args = append(args, input.Limit+1)
		rows, err := tx.QueryContext(ctx, query, args...)
		try.Map(err, memoryruntime.DBError)
		ids := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return memoryruntime.DBError(err)
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		try.Map(err, memoryruntime.DBError)
		more := len(ids) > input.Limit
		if more {
			ids = ids[:input.Limit]
		}
		for _, id := range ids {
			e := try.Value(s.ReadEntryObject(ctx, tx, op.Actor.SiteID, id, nil))
			result.Entries = append(result.Entries, e)
		}
		if more {
			cursor.Last = ids[len(ids)-1]
			raw, _ := json.Marshal(cursor)
			next := base64.RawURLEncoding.EncodeToString(raw)
			result.NextCursor = &next
		}
		return nil
	})
	return result, err
}
func sameFilter(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

type ListEntryRevisionsInput struct {
	EntryId       string `json:"entryId"`
	BeforeVersion *int   `json:"beforeVersion,omitempty"`
	Limit         int    `json:"limit"`
}
type ListEntryRevisionsResult = gen.ListEntryRevisionsResult

func ListEntryRevisions(ctx context.Context, op OperationContext, input ListEntryRevisionsInput) (ListEntryRevisionsResult, error) {
	if err := memoryruntime.RequireManager(op); err != nil {
		return ListEntryRevisionsResult{}, err
	}
	result := ListEntryRevisionsResult{Entries: []gen.MemoryEntry{}}
	err := memoryruntime.ReadSnapshot(ctx, func(s *memoryruntime.Store, tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		query := `SELECT version FROM entry_revisions WHERE site_id=? AND entry_id=?`
		args := []any{op.Actor.SiteID, input.EntryId}
		if input.BeforeVersion != nil {
			query += ` AND version<?`
			args = append(args, *input.BeforeVersion)
		}
		query += ` ORDER BY version DESC LIMIT ?`
		args = append(args, input.Limit+1)
		rows, err := tx.QueryContext(ctx, query, args...)
		try.Map(err, memoryruntime.DBError)
		versions := []int{}
		for rows.Next() {
			var v int
			if err = rows.Scan(&v); err != nil {
				rows.Close()
				return memoryruntime.DBError(err)
			}
			versions = append(versions, v)
		}
		err = rows.Err()
		rows.Close()
		try.Map(err, memoryruntime.DBError)
		more := len(versions) > input.Limit
		if more {
			versions = versions[:input.Limit]
		}
		for _, v := range versions {
			e := try.Value(s.ReadEntryObject(ctx, tx, op.Actor.SiteID, input.EntryId, &v))
			result.Entries = append(result.Entries, e)
		}
		if more {
			v := versions[len(versions)-1]
			result.NextVersion = &v
		}
		return nil
	})
	return result, err
}

type OperationContext = platform.OperationContext
type ValidateEntryInput struct {
	Entry gen.MemoryEntry `json:"entry"`
}
type ValidateEntryResult struct {
	Valid          bool   `json:"valid"`
	NormalizedBody string `json:"normalizedBody"`
	BodyHash       string `json:"bodyHash"`
}

var credentialPattern = regexp.MustCompile(`(?i)(-----BEGIN (?:RSA |EC |OPENSSH |ENCRYPTED )?PRIVATE KEY-----|(?:api[_-]?key|access[_-]?token|client[_-]?secret|password|密码|密钥)\s*[:=]\s*\S+|\bsk-[A-Za-z0-9_-]{16,}|\bAKIA[A-Z0-9]{16}\b|\bgh[pousr]_[A-Za-z0-9]{20,}|内部客户信息|客户机密|confidential-client)`)

func ValidateEntry(e gen.MemoryEntry) (_ gen.MemoryEntry, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!platform.ValidIdentifier(e.EntryId) || e.EntryId == "." || e.EntryId == "..", platform.CodeValidation, false, "记忆条目标识不是安全路径段")
	e.Body = norm.NFC.String(memoryruntime.NormalizeLineEndings(e.Body))
	e.Title = norm.NFC.String(e.Title)
	e.Description = norm.NFC.String(memoryruntime.NormalizeLineEndings(e.Description))
	try.RejectIf(!utf8.ValidString(e.Body) || e.Body == "" || e.MaximumBytes < 1 || len([]byte(e.Body)) > e.MaximumBytes || len([]byte(e.Body)) > 65536 || utf8.RuneCountInString(e.Title) > 256 || strings.TrimSpace(e.Title) == "" || e.Description == "", platform.CodeValidation, false, "记忆正文、标题、说明或单条预算不合法")
	if _, err := language.Parse(e.Language); err != nil {
		return gen.MemoryEntry{}, platform.NewError(platform.CodeValidation, false, "记忆语言标签不合法")
	}
	tags := []string{}
	seen := map[string]bool{}
	for _, tag := range e.Tags {
		tag = norm.NFC.String(strings.TrimSpace(tag))
		try.RejectIf(tag == "", platform.CodeValidation, false, "记忆标签为空")
		if !seen[tag] {
			seen[tag] = true
			tags = append(tags, tag)
		}
	}
	try.RejectIf(len(tags) > 16, platform.CodeValidation, false, "记忆标签最多16个")
	e.Tags = tags
	try.RejectIf(credentialPattern.MatchString(e.Title+"\n"+e.Description+"\n"+e.Body+"\n"+strings.Join(e.Tags, "\n")), platform.CodeValidation, false, "记忆内容含禁止公开的凭证或敏感标记")
	e.BodyHash = platform.HashBytes([]byte(e.Body))
	return e, nil
}

// ContainsPrivateMaterial 只实施登记的确定性凭证与敏感标记规则，不推断任意业务机密。
func ContainsPrivateMaterial(text string) bool { return credentialPattern.MatchString(text) }
