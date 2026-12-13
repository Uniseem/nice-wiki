package siteconfig

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

const announcementSchemaVersion = 1

// announcementHead 是 SQLite 中的公告当前水位。
type announcementHead struct {
	AnnouncementID     gen.Identifier
	RevisionID         gen.Identifier
	ObjectID           gen.Identifier
	BodyHash           gen.Hash
	Revision           gen.Revision
	VisibilityRevision gen.Revision
	Enabled            bool
	StartsAt           *gen.Timestamp
	EndsAt             *gen.Timestamp
	UpdatedAt          gen.Timestamp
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
	if err := json.Unmarshal(fields["schemaVersion"], &schemaVersion); err != nil || schemaVersion != announcementSchemaVersion {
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

func nullableTimeString(value *gen.Timestamp) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func upsertAnnouncementHeadOn(ctx context.Context, q platform.Tx, entry gen.Announcement, object gen.ObjectRef) (caught error) {
	defer try.Return(&caught)
	var currentRevision int64
	var currentRevisionID, currentBodyHash string
	err := q.QueryRowContext(ctx, `
        SELECT revision, revision_id, body_hash
          FROM announcement_heads WHERE announcement_id = ?`,
		string(entry.AnnouncementId)).Scan(&currentRevision, &currentRevisionID, &currentBodyHash)
	if err == nil {
		try.RejectIf(currentRevision > int64(entry.Revision) ||
			(currentRevision == int64(entry.Revision) &&
				(currentRevisionID != string(entry.RevisionId) || currentBodyHash != string(entry.BodyHash))), platform.CodeIntegrityError, false, "公告head水位不一致")
		if currentRevision == int64(entry.Revision) {
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "读取公告head失败")
	}
	try.RejectIf(platform.Exec(ctx, q, `
        INSERT INTO announcement_heads
            (announcement_id, site_id, revision_id, object_id, body_hash,
             revision, visibility_revision, enabled, starts_at, ends_at, updated_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT (announcement_id) DO UPDATE SET
            site_id = excluded.site_id, revision_id = excluded.revision_id,
            object_id = excluded.object_id, body_hash = excluded.body_hash,
            revision = excluded.revision, visibility_revision = excluded.visibility_revision,
            enabled = excluded.enabled, starts_at = excluded.starts_at,
            ends_at = excluded.ends_at, updated_at = excluded.updated_at
        WHERE announcement_heads.revision < excluded.revision`,
		string(entry.AnnouncementId), string(entry.SiteId), string(entry.RevisionId),
		string(object.ObjectId), string(entry.BodyHash), int64(entry.Revision),
		int64(entry.VisibilityRevision), int64(platform.BoolInt(entry.Enabled)), nullableTimeString(entry.StartsAt),
		nullableTimeString(entry.EndsAt), entry.UpdatedAt.UTC().Format(time.RFC3339Nano)) != nil, platform.CodeDependencyUnavailable, true, "保存公告head失败")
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

type announcementCommitScope struct {
	tx     *sql.Tx
	record configCommitRecord
	config gen.SiteConfig
}

type announcementCommitKey struct{}

func announcementBodyPath(root, announcementID, revisionID string) string {
	return filepath.Join(root, "announcements", announcementID, revisionID+".json")
}

func readRegularConfigFile(path string) (_ []byte, _ bool, caught error) {
	defer try.Return(&caught)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "公告文件状态不可读")
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular(), platform.CodeIntegrityError, false, "公告文件不是正规文件")
	raw := try.Value(readConfigFile(path))
	return raw, true, nil
}

// WriteAnnouncementRevision 只写不可变正文，不公开head。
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
	scope, scoped := ctx.Value(announcementCommitKey{}).(announcementCommitScope)
	if !scoped {
		var current announcementHead
		var found bool
		err := store.db.QueryRowContext(ctx, `SELECT announcement_id,revision_id,body_hash,revision FROM announcement_heads WHERE announcement_id=?`, input.AnnouncementId).Scan(&current.AnnouncementID, &current.RevisionID, &current.BodyHash, &current.Revision)
		found = err == nil
		try.RejectIf(err != nil && !errors.Is(err, sql.ErrNoRows), platform.CodeDependencyUnavailable, true, "读取公告head失败")
		if found && current.RevisionID == input.Object.ObjectId && current.BodyHash == input.Object.Sha256 {
			return CommitAnnouncementHeadResult{Committed: true, Revision: current.Revision}, nil
		}
		try.Check(checkExpectedAnnouncementHead(current, found, input.ExpectedDraftRevisionId))
		revision := input.Object.Version
		if revision < 1 {
			revision = 1
		}
		return CommitAnnouncementHeadResult{Committed: false, Revision: revision}, nil
	}
	banner := scope.config.Banner
	try.RejectIf(scope.tx == nil || banner == nil || banner.AnnouncementId != input.AnnouncementId || banner.RevisionId != input.Object.ObjectId || banner.BodyHash != input.Object.Sha256, platform.CodeIntegrityError, false, "公告提交与配置横幅不一致")
	try.RejectIf(banner.Revision != scope.config.Revision || scope.record.Object.Version != scope.config.Revision, platform.CodeIntegrityError, false, "公告修订与配置水位不一致")
	try.Check(upsertAnnouncementHeadOn(ctx, scope.tx, *banner, input.Object))
	return CommitAnnouncementHeadResult{Committed: true, Revision: banner.Revision}, nil
}

func checkExpectedAnnouncementHead(head announcementHead, exists bool, expected *gen.Identifier) (caught error) {
	defer try.Return(&caught)
	if expected == nil {
		try.RejectIf(exists, platform.CodeVersionMismatch, false, "公告head已存在，不能当作新建")
		return nil
	}
	try.RejectIf(!exists, platform.CodeIntegrityError, false, "当前公告head缺失")
	try.RejectIf(head.RevisionID != *expected, platform.CodeVersionMismatch, false, "公告head与预期草稿修订不一致")
	return nil
}

func (s *ActiveStore) previousBanner(ctx context.Context, tx *sql.Tx, record configCommitRecord) (_ *gen.Announcement, caught error) {
	defer try.Return(&caught)
	if record.ExpectedRevision < 1 {
		return nil, nil
	}
	var revisionID string
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT revision_id FROM config_revision_index WHERE site_id=? AND revision=?`, record.SiteID, record.ExpectedRevision).Scan(&revisionID) != nil, platform.CodeDependencyUnavailable, true, "上一版配置索引缺失")
	config, _, _, err := s.readIndexedConfig(ctx, tx, revisionID)
	return config.Banner, err
}

func (s *ActiveStore) finishAnnouncementCommit(ctx context.Context, tx *sql.Tx, record configCommitRecord, config gen.SiteConfig) (caught error) {
	defer try.Return(&caught)
	if config.Banner == nil {
		return nil
	}
	previous := try.Value(s.previousBanner(ctx, tx, record))
	if sameBannerProjection(previous, config.Banner) {
		return nil
	}
	body, exists := try.Pair(readRegularConfigFile(announcementBodyPath(s.activeRoot, string(config.Banner.AnnouncementId), string(config.Banner.RevisionId))))
	try.RejectIf(!exists || platform.HashBytes(body) != config.Banner.BodyHash, platform.CodeIntegrityError, false, "公告正文与配置引用不一致")
	object := gen.ObjectRef{Owner: "site-config", ObjectId: config.Banner.RevisionId, Version: 1, Sha256: config.Banner.BodyHash, ByteSize: len(body), MediaType: "application/json"}
	try.Check(upsertAnnouncementHeadOn(ctx, tx, *config.Banner, object))
	return nil
}
