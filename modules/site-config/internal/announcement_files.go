package siteconfig

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

const (
	announcementJournalName    = "announcement.jsonl"
	announcementJournalSchema  = 1
	announcementStatePrepared  = "PREPARED"
	announcementStateCommitted = "COMMITTED"
)

// announcementJournalEntry 是 active journal 的内部记录格式。它只保存
// 不可变对象引用和公告元数据，不保存公告正文，正文仍由 object 引用定位。
type announcementJournalEntry struct {
	SchemaVersion      int            `json:"schemaVersion"`
	State              string         `json:"state"`
	AnnouncementID     gen.Identifier `json:"announcementId"`
	SiteID             gen.Identifier `json:"siteId"`
	RevisionID         gen.Identifier `json:"revisionId"`
	BodyHash           gen.Hash       `json:"bodyHash"`
	Object             gen.ObjectRef  `json:"object"`
	Revision           gen.Revision   `json:"revision"`
	VisibilityRevision gen.Revision   `json:"visibilityRevision"`
	Enabled            bool           `json:"enabled"`
	StartsAt           *gen.Timestamp `json:"startsAt"`
	EndsAt             *gen.Timestamp `json:"endsAt"`
	UpdatedAt          gen.Timestamp  `json:"updatedAt"`
}

// RecoverAnnouncementJournalInput 是恢复公告正文文件与提交日志的输入；恢复参数由
// 受信启动装配注入，不接受请求字段。
type RecoverAnnouncementJournalInput struct{}

// RecoverAnnouncementJournalResult 是一次公告journal恢复的统计结果。
type RecoverAnnouncementJournalResult struct {
	CommittedCount   int `json:"committedCount"`
	QuarantinedCount int `json:"quarantinedCount"`
}

// RecoverAnnouncementJournal 在打开业务入口前恢复公告决定日志。COMMITTED
// 记录必须同时通过 head、对象文件、大小、hash 和正文 schema 校验；孤儿
// PREPARED 记录只进入隔离区，绝不推定为已发布。
func RecoverAnnouncementJournal(ctx context.Context, op platform.OperationContext, input RecoverAnnouncementJournalInput) (_ RecoverAnnouncementJournalResult, caught error) {
	defer try.Return(&caught)
	_ = input
	try.Check(checkOperationDeadline(ctx, op))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	entries, journalHash := try.Pair(readAnnouncementJournal(store.activeRoot))
	committed := make(map[string]announcementJournalEntry)
	// committedHistory 保存每条公告曾提交过的全部修订；被后续修订取代的
	// PREPARED 只要内容与某次 COMMITTED 一致，就不是孤儿。
	committedHistory := make(map[string][]announcementJournalEntry)
	prepared := make([]announcementJournalEntry, 0)
	quarantinedCommitted := make([]announcementJournalEntry, 0)
	invalidAnnouncements := make(map[string]bool)
	appendQuarantinedCommitted := func(entry announcementJournalEntry) {
		for _, existing := range quarantinedCommitted {
			if sameAnnouncementEntry(existing, entry) {
				return
			}
		}
		quarantinedCommitted = append(quarantinedCommitted, entry)
	}
	invalidateAnnouncement := func(key string) {
		if invalidAnnouncements[key] {
			return
		}
		invalidAnnouncements[key] = true
		if previous, exists := committed[key]; exists {
			appendQuarantinedCommitted(previous)
			delete(committed, key)
		}
		for _, historical := range committedHistory[key] {
			appendQuarantinedCommitted(historical)
		}
		delete(committedHistory, key)
	}
	for _, entry := range entries {
		if err := validateAnnouncementJournalEntry(entry); err != nil {
			if entry.State == announcementStateCommitted && platform.ValidIdentifier(string(entry.AnnouncementID)) {
				key := string(entry.AnnouncementID)
				invalidateAnnouncement(key)
				appendQuarantinedCommitted(entry)
				continue
			}
			return RecoverAnnouncementJournalResult{}, err
		}
		key := string(entry.AnnouncementID)
		switch entry.State {
		case announcementStatePrepared:
			prepared = append(prepared, entry)
		case announcementStateCommitted:
			if invalidAnnouncements[key] {
				appendQuarantinedCommitted(entry)
				continue
			}
			previous, exists := committed[key]
			if exists {
				if entry.Revision < previous.Revision {
					invalidateAnnouncement(key)
					appendQuarantinedCommitted(entry)
					continue
				}
				if entry.Revision == previous.Revision && !sameAnnouncementEntry(previous, entry) {
					invalidateAnnouncement(key)
					appendQuarantinedCommitted(entry)
					continue
				}
			}
			committed[key] = entry
			committedHistory[key] = append(committedHistory[key], entry)
		}
	}

	for key := range invalidAnnouncements {
		if _, err := store.db.ExecContext(ctx, `DELETE FROM announcement_heads WHERE announcement_id=?`, key); err != nil {
			return RecoverAnnouncementJournalResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "隔离公告head失败")
		}
	}
	for _, entry := range committed {
		if err := validateCommittedAnnouncement(store.activeRoot, entry); err != nil {
			appendQuarantinedCommitted(entry)
			delete(committed, string(entry.AnnouncementID))
			if _, deleteErr := store.db.ExecContext(ctx, `DELETE FROM announcement_heads WHERE announcement_id=?`, string(entry.AnnouncementID)); deleteErr != nil {
				return RecoverAnnouncementJournalResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "隔离公告head失败")
			}
			history := committedHistory[string(entry.AnnouncementID)][:0]
			for _, historical := range committedHistory[string(entry.AnnouncementID)] {
				if !sameAnnouncementEntry(historical, entry) {
					history = append(history, historical)
				}
			}
			committedHistory[string(entry.AnnouncementID)] = history
			continue
		}
		try.Check(store.upsertAnnouncementHead(ctx, entry))
	}
	for i := range prepared {
		for _, entry := range committedHistory[string(prepared[i].AnnouncementID)] {
			if sameAnnouncementEntry(prepared[i], entry) {
				prepared[i].State = "already_committed"
				break
			}
		}
	}

	quarantined := make([]announcementJournalEntry, 0)
	for _, entry := range prepared {
		if entry.State == "already_committed" {
			continue
		}
		quarantined = append(quarantined, entry)
	}
	if len(quarantinedCommitted) > 0 {
		try.Check(quarantineAnnouncementEntries(store.activeRoot, "committed", quarantinedCommitted))
	}
	if len(quarantined) > 0 {
		try.Check(quarantineAnnouncementEntries(store.activeRoot, "prepared", quarantined))
	}
	store.markJournalRecovered(journalHash)
	return RecoverAnnouncementJournalResult{
		CommittedCount:   len(committed),
		QuarantinedCount: len(quarantinedCommitted) + len(quarantined),
	}, nil
}

func readAnnouncementJournal(activeRoot string) (_ []announcementJournalEntry, _ platform.Hash, caught error) {
	defer try.Return(&caught)
	path := filepath.Join(activeRoot, "journal", announcementJournalName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []announcementJournalEntry{}, platform.HashBytes(nil), nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "公告journal不可读")
	entries := make([]announcementJournalEntry, 0)
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		try.RejectIf(len(line) == 0, platform.CodeIntegrityError, false, "公告journal含空记录")
		var entry announcementJournalEntry
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		try.RejectIf(decoder.Decode(&entry) != nil, platform.CodeIntegrityError, false, "公告journal记录格式不合法")
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			return nil, "", platform.NewError(platform.CodeIntegrityError, false, "公告journal记录包含多余内容")
		}
		entries = append(entries, entry)
	}
	try.RejectIf(scanner.Err() != nil, platform.CodeIntegrityError, false, "公告journal记录过大或读取失败")
	return entries, platform.HashBytes(raw), nil
}

func readAnnouncementJournalEntry(path string) (_ announcementJournalEntry, caught error) {
	defer try.Return(&caught)
	raw, err := os.ReadFile(path)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "公告head不可读")
	var entry announcementJournalEntry
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	try.RejectIf(decoder.Decode(&entry) != nil, platform.CodeIntegrityError, false, "公告head格式不合法")
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return announcementJournalEntry{}, platform.NewError(platform.CodeIntegrityError, false, "公告head包含多余内容")
	}
	return entry, nil
}

func validateAnnouncementJournalEntry(entry announcementJournalEntry) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(entry.SchemaVersion != announcementJournalSchema ||
		(entry.State != announcementStatePrepared && entry.State != announcementStateCommitted) ||
		!platform.ValidIdentifier(string(entry.AnnouncementID)) ||
		!platform.ValidIdentifier(string(entry.SiteID)) ||
		!platform.ValidIdentifier(string(entry.RevisionID)) ||
		!platform.ValidHash(platform.Hash(entry.BodyHash)) ||
		!platform.ValidIdentifier(string(entry.Object.ObjectId)) ||
		!platform.ValidHash(platform.Hash(entry.Object.Sha256)) ||
		entry.Object.Owner != "site-config" ||
		entry.Object.ObjectId != entry.RevisionID ||
		entry.Object.Sha256 != entry.BodyHash ||
		entry.Object.ByteSize <= 0 || entry.Object.Version < 1 ||
		entry.Object.MediaType != "application/json" ||
		entry.Revision < 1 || entry.VisibilityRevision < 1, platform.CodeIntegrityError, false, "公告journal字段不合法")
	try.RejectIf(entry.UpdatedAt.IsZero(), platform.CodeIntegrityError, false, "公告journal时间不合法")
	try.Check(validateOptionalTimestamp(entry.StartsAt))
	try.Check(validateOptionalTimestamp(entry.EndsAt))
	if entry.StartsAt != nil && entry.EndsAt != nil {
		try.RejectIf(entry.EndsAt.Before(*entry.StartsAt), platform.CodeIntegrityError, false, "公告时间窗不合法")
	}
	return nil
}
func validateOptionalTimestamp(value *gen.Timestamp) error {
	if value != nil && value.IsZero() {
		return platform.NewError(platform.CodeIntegrityError, false, "公告时间窗不合法")
	}
	return nil
}

func validateCommittedAnnouncement(activeRoot string, entry announcementJournalEntry) (caught error) {
	defer try.Return(&caught)
	headPath := filepath.Join(activeRoot, "announcements", string(entry.AnnouncementID), "head.json")
	head := try.Value(readAnnouncementJournalEntry(headPath))
	try.RejectIf(head.State != announcementStateCommitted || !sameAnnouncementEntry(head, entry), platform.CodeIntegrityError, false, "公告head与COMMITTED记录不一致")
	objectPath := filepath.Join(activeRoot, "announcements", string(entry.AnnouncementID), string(entry.RevisionID)+".json")
	body, err := os.ReadFile(objectPath)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "公告正文对象缺失")
	try.RejectIf(len(body) != entry.Object.ByteSize || platform.HashBytes(body) != entry.Object.Sha256, platform.CodeIntegrityError, false, "公告正文对象hash或大小不一致")
	try.Check(validateAnnouncementBody(body))
	return nil
}

func validateAnnouncementBody(raw []byte) (caught error) {
	defer try.Return(&caught)
	var fields map[string]json.RawMessage
	try.RejectIf(json.Unmarshal(raw, &fields) != nil, platform.CodeIntegrityError, false, "公告正文不是合法JSON")
	for key := range fields {
		try.RejectIf(key != "schemaVersion" && key != "text" && key != "target", platform.CodeIntegrityError, false, "公告正文包含未知字段")
	}
	var schemaVersion int
	var text string
	if err := json.Unmarshal(fields["schemaVersion"], &schemaVersion); err != nil || schemaVersion != announcementJournalSchema {
		return platform.NewError(platform.CodeIntegrityError, false, "公告正文schema版本不支持")
	}
	if err := json.Unmarshal(fields["text"], &text); err != nil || len([]rune(text)) < 1 || len([]rune(text)) > 2000 {
		return platform.NewError(platform.CodeIntegrityError, false, "公告正文长度不合法")
	}
	target, exists := fields["target"]
	try.RejectIf(!exists, platform.CodeIntegrityError, false, "公告正文缺少target")
	if string(bytes.TrimSpace(target)) != "null" {
		var targetFields map[string]json.RawMessage
		try.RejectIf(json.Unmarshal(target, &targetFields) != nil, platform.CodeIntegrityError, false, "公告链接格式不合法")
		for key := range targetFields {
			try.RejectIf(key != "kind" && key != "blockId" && key != "documentId" && key != "url", platform.CodeIntegrityError, false, "公告链接包含未知字段")
		}
		if _, ok := targetFields["kind"]; !ok {
			return platform.NewError(platform.CodeIntegrityError, false, "公告链接缺少kind")
		}
		var kind string
		try.RejectIf(json.Unmarshal(targetFields["kind"], &kind) != nil, platform.CodeIntegrityError, false, "公告链接kind不合法")
		switch kind {
		case "document":
			try.RejectIf(len(targetFields) != 3, platform.CodeIntegrityError, false, "站内公告链接字段不完整")
			var documentID string
			if err := json.Unmarshal(targetFields["documentId"], &documentID); err != nil || !platform.ValidIdentifier(documentID) {
				return platform.NewError(platform.CodeIntegrityError, false, "站内公告链接documentId不合法")
			}
			if blockID, ok := targetFields["blockId"]; !ok {
				return platform.NewError(platform.CodeIntegrityError, false, "站内公告链接缺少blockId")
			} else if string(bytes.TrimSpace(blockID)) != "null" {
				var value string
				if err := json.Unmarshal(blockID, &value); err != nil || !platform.ValidIdentifier(value) {
					return platform.NewError(platform.CodeIntegrityError, false, "站内公告链接blockId不合法")
				}
			}
		case "qa":
			try.RejectIf(len(targetFields) != 1, platform.CodeIntegrityError, false, "问答公告链接字段不完整")
		case "external":
			try.RejectIf(len(targetFields) != 2, platform.CodeIntegrityError, false, "外链公告链接字段不完整")
			var value string
			if err := json.Unmarshal(targetFields["url"], &value); err != nil || len(value) < 1 || len(value) > 2048 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
				return platform.NewError(platform.CodeIntegrityError, false, "外链公告链接url不合法")
			}
			parsed, err := url.Parse(value)
			try.RejectIf(err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https" && parsed.Scheme != "mailto") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || ((parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host == ""), platform.CodeIntegrityError, false, "外链公告链接安全校验失败")
		default:
			return platform.NewError(platform.CodeIntegrityError, false, "公告链接kind不支持")
		}
	}
	return nil
}

func sameAnnouncementEntry(left, right announcementJournalEntry) bool {
	left.State = right.State
	return string(mustMarshalJournalEntry(left)) == string(mustMarshalJournalEntry(right))
}

func mustMarshalJournalEntry(entry announcementJournalEntry) []byte {
	raw, _ := json.Marshal(entry)
	return raw
}

func quarantineAnnouncementEntries(activeRoot, prefix string, entries []announcementJournalEntry) (caught error) {
	defer try.Return(&caught)
	if len(entries) == 0 {
		return nil
	}
	raw := bytes.NewBuffer(nil)
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		try.RejectIf(err != nil, platform.CodeInternal, false, "编码公告隔离记录失败")
		raw.Write(line)
		raw.WriteByte('\n')
	}
	hash := platform.HashBytes(raw.Bytes())
	path := filepath.Join(activeRoot, "quarantine", "announcement", prefix+"-"+string(hash)+".jsonl")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "公告孤儿隔离文件不可写")
	if _, err := file.Write(raw.Bytes()); err != nil {
		_ = file.Close()
		return platform.NewError(platform.CodeDependencyUnavailable, true, "公告孤儿隔离失败")
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return platform.NewError(platform.CodeDependencyUnavailable, true, "公告孤儿隔离未持久化")
	}
	try.RejectIf(file.Close() != nil, platform.CodeDependencyUnavailable, true, "公告孤儿隔离文件关闭失败")
	return nil
}

func readAnnouncementJournalHash(activeRoot string) (platform.Hash, error) {
	path := filepath.Join(activeRoot, "journal", announcementJournalName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return platform.HashBytes(nil), nil
	}
	if err != nil {
		return "", platform.NewError(platform.CodeDependencyUnavailable, true, "公告journal不可读")
	}
	return platform.HashBytes(raw), nil
}

func nullableTimeString(value *gen.Timestamp) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

type announcementExec interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *ActiveStore) upsertAnnouncementHead(ctx context.Context, entry announcementJournalEntry) error {
	return upsertAnnouncementHeadOn(ctx, s.db, entry)
}

func upsertAnnouncementHeadOn(ctx context.Context, q announcementExec, entry announcementJournalEntry) (caught error) {
	defer try.Return(&caught)
	var currentRevision int64
	var currentRevisionID, currentBodyHash string
	err := q.QueryRowContext(ctx, `
        SELECT revision, revision_id, body_hash
          FROM announcement_heads WHERE announcement_id = ?`,
		string(entry.AnnouncementID)).Scan(&currentRevision, &currentRevisionID, &currentBodyHash)
	if err == nil {
		try.RejectIf(currentRevision > int64(entry.Revision) ||
			(currentRevision == int64(entry.Revision) &&
				(currentRevisionID != string(entry.RevisionID) || currentBodyHash != string(entry.BodyHash))), platform.CodeIntegrityError, false, "公告head水位与journal冲突")
		if currentRevision == int64(entry.Revision) {
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "读取公告head失败")
	}
	_, err = q.ExecContext(ctx, `
        INSERT INTO announcement_heads
            (announcement_id, site_id, revision_id, object_id, body_hash,
             revision, visibility_revision, enabled, starts_at, ends_at, updated_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT (announcement_id) DO UPDATE SET
            site_id = excluded.site_id,
            revision_id = excluded.revision_id,
            object_id = excluded.object_id,
            body_hash = excluded.body_hash,
            revision = excluded.revision,
            visibility_revision = excluded.visibility_revision,
            enabled = excluded.enabled,
            starts_at = excluded.starts_at,
            ends_at = excluded.ends_at,
            updated_at = excluded.updated_at`,
		string(entry.AnnouncementID), string(entry.SiteID), string(entry.RevisionID),
		string(entry.Object.ObjectId), string(entry.BodyHash), int64(entry.Revision),
		int64(entry.VisibilityRevision), boolInt(entry.Enabled), nullableTimeString(entry.StartsAt),
		nullableTimeString(entry.EndsAt), entry.UpdatedAt.UTC().Format(time.RFC3339Nano))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "保存公告head失败")
	return nil
}

type WriteAnnouncementRevisionInput struct {
	AnnouncementId gen.Identifier       `json:"announcementId"`
	RevisionId     gen.Identifier       `json:"revisionId"`
	Body           gen.AnnouncementBody `json:"body"`
	BodyHash       gen.Hash             `json:"bodyHash"`
}

type WriteAnnouncementRevisionResult struct {
	Object gen.ObjectRef `json:"object"`
}

type CommitAnnouncementHeadInput struct {
	AnnouncementId          gen.Identifier  `json:"announcementId"`
	Object                  gen.ObjectRef   `json:"object"`
	ExpectedDraftRevisionId *gen.Identifier `json:"expectedDraftRevisionId"`
}

type CommitAnnouncementHeadResult struct {
	Committed bool         `json:"committed"`
	Revision  gen.Revision `json:"revision"`
}

type announcementPreparedFile struct {
	SchemaVersion  int    `json:"schemaVersion"`
	AnnouncementID string `json:"announcementId"`
	RevisionID     string `json:"revisionId"`
	BodyHash       string `json:"bodyHash"`
	ByteSize       int    `json:"byteSize"`
}

type announcementCommitScope struct {
	tx     *sql.Tx
	record configJournalRecord
	config gen.SiteConfig
}

type announcementCommitKey struct{}

func announcementBodyPath(root, announcementID, revisionID string) string {
	return filepath.Join(root, "announcements", announcementID, revisionID+".json")
}

func announcementHeadPath(root, announcementID string) string {
	return filepath.Join(root, "announcements", announcementID, "head.json")
}

func announcementPreparedPath(root, revisionID string) string {
	return filepath.Join(root, "journal", "announcement", revisionID+".prepared.json")
}

func readRegularConfigFile(path string) (_ []byte, _ bool, caught error) {
	defer try.Return(&caught)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "公告文件状态不可读")
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular(), platform.CodeIntegrityError, false, "公告文件不是正规文件")
	raw, err := readConfigFile(path)
	try.Check(err)
	return raw, true, nil
}

// WriteAnnouncementRevision 只写不可变正文和PREPARED旁路，不公开head。
func WriteAnnouncementRevision(ctx context.Context, op platform.OperationContext, input WriteAnnouncementRevisionInput) (_ WriteAnnouncementRevisionResult, caught error) {
	defer try.Return(&caught)
	_ = ctx
	_ = op
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	try.RejectIf(!configPathID(string(input.AnnouncementId)) || !configPathID(string(input.RevisionId)) || !platform.ValidHash(input.BodyHash), platform.CodeIntegrityError, false, "公告正文标识不合法")
	raw := try.Value(canonicalAnnouncementBody(input.Body))
	try.RejectIf(platform.HashBytes(raw) != input.BodyHash, platform.CodeIntegrityError, false, "公告正文hash与规范字节不一致")
	object := gen.ObjectRef{Owner: "site-config", ObjectId: input.RevisionId, Version: 1, Sha256: input.BodyHash, ByteSize: len(raw), MediaType: "application/json"}
	store.configMu.Lock()
	defer store.configMu.Unlock()
	path := announcementBodyPath(store.activeRoot, string(input.AnnouncementId), string(input.RevisionId))
	existing, exists := try.Pair(readRegularConfigFile(path))
	try.RejectIf(exists && !bytes.Equal(existing, raw), platform.CodeIntegrityError, false, "公告正文被异内容复用")
	if !exists {
		try.Check(writeConfigFile(path, raw, true))
	}
	preparedRaw, err := json.Marshal(announcementPreparedFile{SchemaVersion: announcementJournalSchema, AnnouncementID: string(input.AnnouncementId), RevisionID: string(input.RevisionId), BodyHash: string(input.BodyHash), ByteSize: len(raw)})
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "公告PREPARED记录无法编码")
	try.Check(writeConfigFile(announcementPreparedPath(store.activeRoot, string(input.RevisionId)), preparedRaw, true))
	return WriteAnnouncementRevisionResult{Object: object}, nil
}

// CommitAnnouncementHead 在配置事务内提交公告；事务外只核正文与预期head。
func CommitAnnouncementHead(ctx context.Context, op platform.OperationContext, input CommitAnnouncementHeadInput) (_ CommitAnnouncementHeadResult, caught error) {
	defer try.Return(&caught)
	_ = op
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	try.RejectIf(!configPathID(string(input.AnnouncementId)) || input.Object.Owner != "site-config" || input.Object.ObjectId == "" || !platform.ValidHash(input.Object.Sha256) || input.Object.ByteSize < 1 || input.Object.MediaType != "application/json", platform.CodeIntegrityError, false, "公告提交对象不合法")
	body, exists := try.Pair(readRegularConfigFile(announcementBodyPath(store.activeRoot, string(input.AnnouncementId), string(input.Object.ObjectId))))
	try.RejectIf(!exists || len(body) != input.Object.ByteSize || platform.HashBytes(body) != input.Object.Sha256 || validateAnnouncementBody(body) != nil, platform.CodeIntegrityError, false, "公告正文与对象引用不一致")
	head, headExists := try.Pair(readAnnouncementHead(store.activeRoot, string(input.AnnouncementId)))
	scope, scoped := ctx.Value(announcementCommitKey{}).(announcementCommitScope)
	if !scoped {
		if headExists && head.RevisionID == input.Object.ObjectId && head.BodyHash == input.Object.Sha256 && head.Object.ByteSize == input.Object.ByteSize {
			return CommitAnnouncementHeadResult{Committed: true, Revision: head.Revision}, nil
		}
		try.Check(checkExpectedAnnouncementHead(head, headExists, input.ExpectedDraftRevisionId))
		revision := input.Object.Version
		if revision < 1 {
			revision = 1
		}
		return CommitAnnouncementHeadResult{Committed: false, Revision: revision}, nil
	}
	try.RejectIf(scope.tx == nil || scope.config.Banner == nil || scope.config.Banner.AnnouncementId != input.AnnouncementId || scope.config.Banner.RevisionId != input.Object.ObjectId || scope.config.Banner.BodyHash != input.Object.Sha256, platform.CodeIntegrityError, false, "公告提交与配置横幅不一致")
	try.RejectIf(scope.config.Banner.Revision != scope.config.Revision || scope.record.Object.Version != scope.config.Revision, platform.CodeIntegrityError, false, "公告修订与配置水位不一致")
	entry := announcementJournalEntry{
		SchemaVersion: announcementJournalSchema, State: announcementStateCommitted, AnnouncementID: scope.config.Banner.AnnouncementId,
		SiteID: scope.config.Banner.SiteId, RevisionID: scope.config.Banner.RevisionId, BodyHash: scope.config.Banner.BodyHash, Object: input.Object,
		Revision: scope.config.Revision, VisibilityRevision: scope.config.Banner.VisibilityRevision, Enabled: scope.config.Banner.Enabled,
		StartsAt: scope.config.Banner.StartsAt, EndsAt: scope.config.Banner.EndsAt, UpdatedAt: scope.config.UpdatedAt.UTC(),
	}
	try.Check(validateAnnouncementJournalEntry(entry))
	if headExists && sameAnnouncementEntry(head, entry) {
		try.Check(upsertAnnouncementHeadOn(ctx, scope.tx, entry))
		return CommitAnnouncementHeadResult{Committed: true, Revision: entry.Revision}, nil
	}
	try.Check(checkExpectedAnnouncementHead(head, headExists, input.ExpectedDraftRevisionId))
	try.RejectIf(headExists && head.Revision >= entry.Revision, platform.CodeVersionMismatch, false, "公告head水位不低于本次配置修订")
	try.Check(announcementBodyPrepared(store.activeRoot, entry))
	try.Check(appendAnnouncementCommitted(store.activeRoot, entry))
	raw, err := json.Marshal(entry)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "公告head无法编码")
	try.Check(writeConfigFile(announcementHeadPath(store.activeRoot, string(entry.AnnouncementID)), raw, false))
	try.Check(upsertAnnouncementHeadOn(ctx, scope.tx, entry))
	return CommitAnnouncementHeadResult{Committed: true, Revision: entry.Revision}, nil
}

func checkExpectedAnnouncementHead(head announcementJournalEntry, exists bool, expected *gen.Identifier) (caught error) {
	defer try.Return(&caught)
	if expected == nil {
		try.RejectIf(exists, platform.CodeVersionMismatch, false, "公告head已存在，不能当作新建")
		return nil
	}
	try.RejectIf(!exists, platform.CodeIntegrityError, false, "当前公告head缺失")
	try.RejectIf(head.RevisionID != *expected, platform.CodeVersionMismatch, false, "公告head与预期草稿修订不一致")
	return nil
}

func readAnnouncementHead(root, announcementID string) (_ announcementJournalEntry, _ bool, caught error) {
	defer try.Return(&caught)
	path := announcementHeadPath(root, announcementID)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return announcementJournalEntry{}, false, nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "公告head状态不可读")
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular(), platform.CodeIntegrityError, false, "公告head不是正规文件")
	entry, err := readAnnouncementJournalEntry(path)
	try.Check(err)
	try.Check(validateAnnouncementJournalEntry(entry))
	return entry, true, nil
}

func announcementBodyPrepared(root string, entry announcementJournalEntry) (caught error) {
	defer try.Return(&caught)
	entries, _ := try.Pair(readAnnouncementJournal(root))
	for _, existing := range entries {
		if existing.State == announcementStateCommitted && existing.AnnouncementID == entry.AnnouncementID && existing.RevisionID == entry.RevisionID && existing.BodyHash == entry.BodyHash {
			return nil
		}
		if sameAnnouncementEntry(existing, entry) {
			return nil
		}
	}
	raw, exists := try.Pair(readRegularConfigFile(announcementPreparedPath(root, string(entry.RevisionID))))
	try.RejectIf(!exists, platform.CodeIntegrityError, false, "公告正文尚未准备，不能提交")
	var prepared announcementPreparedFile
	try.RejectIf(decodeConfigJSON(raw, &prepared) != nil || prepared.SchemaVersion != announcementJournalSchema || prepared.AnnouncementID != string(entry.AnnouncementID) || prepared.RevisionID != string(entry.RevisionID) || prepared.BodyHash != string(entry.BodyHash) || prepared.ByteSize != entry.Object.ByteSize, platform.CodeIntegrityError, false, "公告PREPARED与正文不一致")
	return nil
}

func appendAnnouncementCommitted(root string, entry announcementJournalEntry) (caught error) {
	defer try.Return(&caught)
	path := filepath.Join(root, "journal", announcementJournalName)
	existing, exists := try.Pair(readRegularConfigFile(path))
	if exists {
		entries, _ := try.Pair(readAnnouncementJournal(root))
		for _, current := range entries {
			if current.State == announcementStateCommitted && sameAnnouncementEntry(current, entry) {
				return nil
			}
		}
	}
	line, err := json.Marshal(entry)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "公告COMMITTED记录无法编码")
	next := append([]byte{}, existing...)
	if len(next) > 0 && next[len(next)-1] != '\n' {
		next = append(next, '\n')
	}
	next = append(next, line...)
	next = append(next, '\n')
	return writeConfigFile(path, next, false)
}

func (s *ActiveStore) previousBanner(ctx context.Context, tx *sql.Tx, record configJournalRecord) (_ *gen.Announcement, caught error) {
	defer try.Return(&caught)
	if record.ExpectedRevision < 1 {
		return nil, nil
	}
	var revisionID string
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT revision_id FROM config_revision_index WHERE site_id=? AND revision=?`, record.SiteID, record.ExpectedRevision).Scan(&revisionID) != nil, platform.CodeIntegrityError, false, "上一版配置索引缺失")
	config, _, _ := try.Triple(s.readIndexedConfig(ctx, tx, revisionID))
	return config.Banner, nil
}

func (s *ActiveStore) finishAnnouncementCommit(ctx context.Context, tx *sql.Tx, record configJournalRecord, config gen.SiteConfig) (caught error) {
	defer try.Return(&caught)
	if config.Banner == nil {
		return nil
	}
	previous, err := s.previousBanner(ctx, tx, record)
	try.Check(err)
	if sameBannerProjection(previous, config.Banner) {
		return nil
	}
	body, exists, err := readRegularConfigFile(announcementBodyPath(s.activeRoot, string(config.Banner.AnnouncementId), string(config.Banner.RevisionId)))
	try.Check(err)
	try.RejectIf(!exists || platform.HashBytes(body) != config.Banner.BodyHash, platform.CodeIntegrityError, false, "公告正文与配置引用不一致")
	var expected *gen.Identifier
	if previous != nil && previous.AnnouncementId == config.Banner.AnnouncementId {
		id := previous.RevisionId
		expected = &id
	}
	object := gen.ObjectRef{Owner: "site-config", ObjectId: config.Banner.RevisionId, Version: 1, Sha256: config.Banner.BodyHash, ByteSize: len(body), MediaType: "application/json"}
	scoped := context.WithValue(ctx, announcementCommitKey{}, announcementCommitScope{tx: tx, record: record, config: config})
	_, err = CommitAnnouncementHead(scoped, platform.OperationContext{OperationID: record.OperationID, DataEpoch: record.DataEpoch}, CommitAnnouncementHeadInput{AnnouncementId: config.Banner.AnnouncementId, Object: object, ExpectedDraftRevisionId: expected})
	return err
}
