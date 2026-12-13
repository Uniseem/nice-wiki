package runtime

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/gen"
)

// Queryer 允许关联读取固定在同一 SQLite 快照中。
type Queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ReadSnapshot 在只读事务内读取条目和索引。
func ReadSnapshot(ctx context.Context, fn func(*Store, *sql.Tx) error) (caught error) {
	defer try.Return(&caught)
	s := CurrentStore()
	try.RejectIf(s == nil, platform.CodeDependencyUnavailable, true, "记忆存储未打开")
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Map(err, DBError)
	defer tx.Rollback()
	try.Check(fn(s, tx))
	return DBError(tx.Commit())
}

// Write 将原结果、业务变化和 outbox 放在同一事务中。
func Write(ctx context.Context, op platform.OperationContext, functionID, key string, input, result any, fn func(*Store, *sql.Tx) error) (caught error) {
	defer try.Return(&caught)
	s := CurrentStore()
	try.RejectIf(s == nil || s.window == nil, platform.CodeDependencyUnavailable, true, "记忆存储或安全写窗口未装配")
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(ctx, s.window))
	defer cancel()
	try.RejectIf(view.DataEpoch != op.DataEpoch || s.dataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "记忆数据代次已变化")
	var state string
	try.Map(s.controlDB.QueryRowContext(work, "SELECT barrier_state FROM control_state WHERE id=1").Scan(&state), DBError)
	try.RejectIf(state != "released", platform.CodeLocked, false, "记忆屏障阻止新写入")
	raw, err := platform.CanonicalJSON(input)
	try.RejectIf(err != nil, platform.CodeInternal, false, "记忆请求不可编码")
	digest := platform.HashBytes(raw)
	tx, err := s.db.BeginTx(work, nil)
	try.Map(err, DBError)
	defer tx.Rollback()
	var prior []byte
	var hash, expiry string
	err = tx.QueryRowContext(work, `SELECT input_hash,result_json,expires_at FROM memory_receipts WHERE site_id=? AND actor_id=? AND function_id=? AND key_hash=? AND data_epoch=?`, op.Actor.SiteID, op.Actor.SubjectID, functionID, platform.HashBytes([]byte(key)), op.DataEpoch).Scan(&hash, &prior, &expiry)
	if expires, _ := platform.ParseTimestamp(expiry); err == nil && expires.After(time.Now()) {
		try.RejectIf(hash != digest, platform.CodeConflict, false, "同幂等键的记忆请求不同")
		try.RejectIf(json.Unmarshal(prior, result) != nil, platform.CodeIntegrityError, false, "记忆原结果损坏")
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DBError(err)
	}
	try.Check(fn(s, tx))
	encoded, err := platform.CanonicalJSON(result)
	try.RejectIf(err != nil, platform.CodeInternal, false, "记忆结果不可编码")
	try.Map(platform.Exec(work, tx, `INSERT INTO memory_receipts(site_id,actor_id,function_id,key_hash,data_epoch,input_hash,result_json,expires_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(site_id,actor_id,function_id,key_hash,data_epoch) DO UPDATE SET input_hash=excluded.input_hash,result_json=excluded.result_json,expires_at=excluded.expires_at`, op.Actor.SiteID, op.Actor.SubjectID, functionID, platform.HashBytes([]byte(key)), op.DataEpoch, digest, encoded, time.Now().UTC().Add(7*24*time.Hour).Format(time.RFC3339Nano)), DBError)
	return DBError(tx.Commit())
}

// RequireManager 只接受已经通过 HTTP 边界授权的人工管理员。
func RequireManager(op platform.OperationContext) error {
	if op.Actor.Kind != "admin" {
		return platform.NewError(platform.CodeForbidden, false, "记忆管理只接受管理员")
	}
	return nil
}

// DBError 统一映射存储错误，不输出 SQL 或正文。
func DBError(err error) error {
	if err == nil {
		return nil
	}
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "记忆持久化失败")
}

// ReadEntryObject 以索引定位完整权威 Markdown，并核对对象和正文摘要。
func (s *Store) ReadEntryObject(ctx context.Context, q Queryer, siteID, id string, version *int) (_ gen.MemoryEntry, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!platform.ValidIdentifier(id) || id == "." || id == "..", platform.CodeIntegrityError, false, "记忆对象标识不是安全路径段")
	var v int
	var refJSON, bodyHash string
	query := `SELECT e.version,e.file_ref,e.body_hash FROM memory_entries e JOIN entry_current c ON c.site_id=e.site_id AND c.entry_id=e.entry_id AND c.version=e.version WHERE e.site_id=? AND e.entry_id=?`
	args := []any{siteID, id}
	if version != nil {
		query = `SELECT version,file_ref,body_hash FROM memory_entries WHERE site_id=? AND entry_id=? AND version=?`
		args = append(args, *version)
	}
	err := q.QueryRowContext(ctx, query, args...).Scan(&v, &refJSON, &bodyHash)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "记忆条目不存在")
	try.Map(err, DBError)
	var ref gen.ObjectRef
	try.RejectIf(json.Unmarshal([]byte(refJSON), &ref) != nil || ref.Owner != "memory" || ref.ObjectId != id || ref.Version != v, platform.CodeIntegrityError, false, "记忆对象引用不一致")
	path := filepath.Join(s.objectsRoot, id, strconv.Itoa(v)+".md")
	raw, err := os.ReadFile(path)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "记忆对象不可读")
	try.RejectIf(int64(len(raw)) != int64(ref.ByteSize) || len(raw) > 1<<20 || platform.HashBytes(raw) != ref.Sha256, platform.CodeIntegrityError, false, "记忆对象大小或摘要不一致")
	entry := try.Value(decodeEntry(raw))
	try.RejectIf(entry.EntryId != id || entry.Version != v || entry.BodyHash != bodyHash || platform.HashBytes([]byte(entry.Body)) != bodyHash, platform.CodeIntegrityError, false, "记忆权威正文与提交不一致")
	entry.FileRef = ref
	return entry, nil
}

type entryHeader struct {
	SchemaVersion int             `json:"schemaVersion"`
	Entry         gen.MemoryEntry `json:"entry"`
}

func decodeEntry(raw []byte) (gen.MemoryEntry, error) {
	bad := func() (gen.MemoryEntry, error) {
		return gen.MemoryEntry{}, platform.NewError(platform.CodeIntegrityError, false, "记忆 Markdown 编码不合法")
	}
	if !utf8.Valid(raw) || !bytes.HasPrefix(raw, []byte("---\n")) {
		return bad()
	}
	end := bytes.Index(raw[4:], []byte("\n---\n"))
	if end < 0 {
		return bad()
	}
	end += 4
	header := raw[4:end]
	var value entryHeader
	decoder := json.NewDecoder(bytes.NewReader(header))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&value) != nil || value.SchemaVersion != 1 || decoder.Decode(new(any)) != io.EOF {
		return bad()
	}
	if canonical, err := platform.CanonicalJSON(value); err != nil || !bytes.Equal(canonical, header) {
		return bad()
	}
	value.Entry.Body = string(raw[end+5:])
	return value.Entry, nil
}

// SaveEntryObject 先落盘不可变对象，事务失败只留下未激活孤儿。
func (s *Store) SaveEntryObject(ctx context.Context, q Queryer, site string, entry gen.MemoryEntry) (_ gen.MemoryEntry, caught error) {
	defer try.Return(&caught)
	header := entry
	header.Body, header.FileRef = "", gen.ObjectRef{}
	encoded, err := platform.CanonicalJSON(entryHeader{SchemaVersion: 1, Entry: header})
	try.RejectIf(err != nil, platform.CodeInternal, false, "记忆 Markdown 编码失败")
	raw := append(append(append([]byte("---\n"), encoded...), []byte("\n---\n")...), []byte(entry.Body)...)
	directory := filepath.Join(s.objectsRoot, entry.EntryId)
	try.Map(os.MkdirAll(directory, 0o700), DBError)
	path := filepath.Join(directory, strconv.Itoa(entry.Version)+".md")
	if old, readErr := os.ReadFile(path); readErr == nil {
		if !bytes.Equal(old, raw) {
			var committed int
			checkErr := q.QueryRowContext(ctx, `SELECT 1 FROM memory_entries WHERE site_id=? AND entry_id=? AND version=?`, site, entry.EntryId, entry.Version).Scan(&committed)
			try.RejectIf(checkErr == nil, platform.CodeConflict, false, "记忆不可变版本已经提交")
			if !errors.Is(checkErr, sql.ErrNoRows) {
				return gen.MemoryEntry{}, DBError(checkErr)
			}
			try.Map(os.Remove(path), DBError)
			return s.SaveEntryObject(ctx, q, site, entry)
		}
	} else {
		if !errors.Is(readErr, os.ErrNotExist) {
			return gen.MemoryEntry{}, DBError(readErr)
		}
		temp, createErr := os.CreateTemp(directory, ".entry-")
		try.Map(createErr, DBError)
		name := temp.Name()
		defer os.Remove(name)
		if _, err = temp.Write(raw); err == nil {
			err = temp.Sync()
		}
		closeErr := temp.Close()
		if err == nil {
			err = closeErr
		}
		try.Map(err, DBError)
		try.Map(os.Rename(name, path), DBError)
	}
	entry.FileRef = gen.ObjectRef{Owner: "memory", ObjectId: entry.EntryId, Version: entry.Version, Sha256: platform.HashBytes(raw), ByteSize: len(raw), MediaType: "text/markdown"}
	return entry, nil
}

// InsertEntryVersion 提交当前指针和不可变修订，并递增记忆代数。
func InsertEntryVersion(ctx context.Context, tx *sql.Tx, op platform.OperationContext, entry gen.MemoryEntry, previous *int) (caught error) {
	defer try.Return(&caught)
	ref, _ := json.Marshal(entry.FileRef)
	tags, _ := json.Marshal(entry.Tags)
	try.Map(platform.Exec(ctx, tx, `INSERT INTO memory_entries(site_id,entry_id,version,title,file_ref,language,tags_json,priority,state,updated_at,body_hash,description,maximum_bytes,readonly,source,auto_update_enabled) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, op.Actor.SiteID, entry.EntryId, entry.Version, entry.Title, string(ref), entry.Language, string(tags), entry.Priority, entry.State, entry.UpdatedAt.UTC().Format(time.RFC3339Nano), entry.BodyHash, entry.Description, entry.MaximumBytes, entry.Readonly, entry.Source, entry.AutoUpdateEnabled), DBError)
	try.Map(platform.Exec(ctx, tx, `INSERT INTO entry_revisions(site_id,entry_id,version,body_hash,file_ref,actor_id,created_at) VALUES(?,?,?,?,?,?,?)`, op.Actor.SiteID, entry.EntryId, entry.Version, entry.BodyHash, string(ref), op.Actor.SubjectID, entry.UpdatedAt.UTC().Format(time.RFC3339Nano)), DBError)
	if previous == nil {
		try.Map(platform.Exec(ctx, tx, `INSERT INTO entry_current(site_id,entry_id,version) VALUES(?,?,?)`, op.Actor.SiteID, entry.EntryId, entry.Version), DBError)
	} else {
		result, err := tx.ExecContext(ctx, `UPDATE entry_current SET version=? WHERE site_id=? AND entry_id=? AND version=?`, entry.Version, op.Actor.SiteID, entry.EntryId, *previous)
		try.Map(err, DBError)
		count, err := result.RowsAffected()
		try.Map(err, DBError)
		try.RejectIf(count != 1, platform.CodeVersionMismatch, false, "记忆版本已变化")
	}
	try.Map(platform.Exec(ctx, tx, `UPDATE runtime_state SET memory_generation=memory_generation+1,updated_at=? WHERE id=1`, platform.Now()), DBError)
	return nil
}

// Emit 将不可变引用放入平台 outbox。
func Emit(tx *sql.Tx, op platform.OperationContext, eventType, subject string, revision int, payload any) error {
	raw, err := platform.CanonicalJSON(payload)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "记忆事件编码失败")
	}
	return outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: eventType, EventVersion: 1, Producer: "memory", SubjectID: subject, Revision: int64(revision), OccurredAt: platform.Now(), DataEpoch: op.DataEpoch, Payload: raw})
}

// ReadAllEntries 读取当前条目，正文仍从权威文件核验。
func (s *Store) ReadAllEntries(ctx context.Context, q Queryer, site string) (_ []gen.MemoryEntry, caught error) {
	defer try.Return(&caught)
	ids := []string{}
	for rows, queryErr := range platform.Rows(q.QueryContext(ctx, `SELECT entry_id FROM entry_current WHERE site_id=? ORDER BY entry_id`, site)) {
		try.Map(queryErr, DBError)
		var id string
		try.Map(rows.Scan(&id), DBError)
		ids = append(ids, id)
	}
	entries := make([]gen.MemoryEntry, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, try.Value(s.ReadEntryObject(ctx, q, site, id, nil)))
	}
	return entries, nil
}

// RelayBatch 将本批已提交事件转交 jobs。
func (s *Store) RelayBatch(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(s.jobs == nil || s.window == nil, platform.CodeDependencyUnavailable, true, "记忆事件转发未装配")
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	op, ok := platform.OperationContextFrom(ctx)
	if !ok {
		op = platform.BackgroundOperation("memory", "", s.dataEpoch, time.Now().UTC().Add(10*time.Second))
	}
	_, err := outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(s.db), outbox.NewEventPublisher(s.jobs), platform.RelayConfig{BatchLimit: 100, PollMillis: 1000, Runtime: s.window})
	return err
}

// NormalizeLineEndings 仅用于确定性 Markdown 编码。
func NormalizeLineEndings(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n")
}
