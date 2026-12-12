package content

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/migrations"
)

// Store只拥有本域active库；正文准备与业务提交是不同持久边界。
// 草稿提交另由受信创建/保存意图装配，不能从文件准备隐式创建文档。
type Store struct {
	db              *sql.DB
	root            string
	epoch           Identifier
	initializeEpoch bool
	mu              sync.Mutex
}

// RevisionStorageConfig由已授权上游提供本次真实站点限额和公共安全窗口。
// 空配置可用于已提交读取；文件写入会在既有入口拒绝缺少配置。
type RevisionStorageConfig struct {
	MaxDocumentBytes int64
	WriteWindow      platform.WriteWindowConfig
}

type revisionStorage struct {
	store  *Store
	config RevisionStorageConfig
}

// OpenDatabase安全打开active/content.db；已存在的未知库不视为空库。
func OpenDatabase(ctx context.Context, dataRoot string, epoch Identifier) (_ *Store, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!platform.ValidIdentifier(epoch), platform.CodeDependencyUnavailable, true, "正文打开代次未知")
	root := filepath.Join(dataRoot, "active")
	try.RejectIf(!filepath.IsAbs(dataRoot), platform.CodeValidation, false, "正文私有根必须为绝对路径")
	try.Check(lifecycle.ValidatePrivatePath(root, "directory", false))
	path := filepath.Join(root, "content.db")
	for _, name := range []string{"content.db", "content.db-wal", "content.db-shm"} {
		try.Check(lifecycle.ValidatePrivatePath(filepath.Join(root, name), "regular-file", true))
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		try.Check(initializeDatabase(ctx, path, epoch))
	} else if err != nil {
		return nil, contentStorageError()
	}
	return openDatabase(ctx, path, epoch, false)
}

// 首次迁移在临时库完成后再提交文件名。启动中断时，下一次仍能初始化。
func initializeDatabase(ctx context.Context, path string, epoch Identifier) (caught error) {
	defer try.Return(&caught)
	root := filepath.Dir(path)
	stage, err := os.MkdirTemp(root, ".content-init-")
	try.Replace(err, contentStorageError)
	defer os.RemoveAll(stage)
	candidate := filepath.Join(stage, "content.db")
	store := try.Value(openDatabase(ctx, candidate, epoch, true))
	try.Replace(store.CloseDatabase(), contentStorageError)
	try.Replace(os.Link(candidate, path), contentStorageError)
	try.Replace(syncDirectory(root), contentStorageError)
	return nil
}

func openDatabase(ctx context.Context, path string, epoch Identifier, newDatabase bool) (_ *Store, caught error) {
	defer try.Return(&caught)
	root := filepath.Dir(path)
	journal := "WAL"
	if newDatabase {
		journal = "DELETE"
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		try.Replace(err, contentStorageError)
		try.Replace(file.Close(), contentStorageError)
	}
	dsn := (&url.URL{Scheme: "file", Path: path}).String() + "?_pragma=journal_mode(" + journal + ")&_pragma=foreign_keys(ON)&_pragma=busy_timeout(3000)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	try.Replace(err, contentStorageError)
	db.SetMaxOpenConns(1)
	s := &Store{db: db, root: root, epoch: epoch, initializeEpoch: newDatabase}
	success := false
	defer func() {
		if !success {
			_ = db.Close()
		}
	}()
	try.Replace(db.PingContext(ctx), contentStorageError)
	if !newDatabase {
		var exists int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_migrations'`).Scan(&exists); err != nil || exists != 1 {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "既有正文库缺少受支持迁移记录")
		}
	}
	try.Check(s.RunContentMigrations(ctx))
	var storedEpoch string
	if err := db.QueryRowContext(ctx, `SELECT data_epoch FROM store_identity WHERE singleton=1`).Scan(&storedEpoch); err != nil || storedEpoch != epoch {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "正文库活动代次缺失或不一致")
	}
	try.Check(outbox.EnsureSchema(ctx, db))
	for _, name := range []string{"content.db", "content.db-wal", "content.db-shm"} {
		try.Check(lifecycle.ValidatePrivatePath(filepath.Join(root, name), "regular-file", true))
	}
	try.Replace(syncDirectory(root), contentStorageError)
	success = true
	return s, nil
}

// RunContentMigrations拒绝集外版本、缺号和修改已应用SQL；每个新增版本独立事务。
func (s *Store) RunContentMigrations(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	all, err := migrations.All()
	try.RejectIf(err != nil || len(all) == 0, platform.CodeIntegrityError, false, "正文迁移集不合法")
	var exists int
	try.Replace(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_migrations'`).Scan(&exists), contentStorageError)
	applied := 0
	if exists != 0 {
		rows, err := s.db.QueryContext(ctx, `SELECT version,name,sha256 FROM schema_migrations ORDER BY version`)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "正文迁移记录不可读")
		for rows.Next() {
			var version int64
			var name, hash string
			if err := rows.Scan(&version, &name, &hash); err != nil {
				_ = rows.Close()
				return platform.NewError(platform.CodeIntegrityError, false, "正文迁移记录损坏")
			}
			if applied >= len(all) || version != int64(applied+1) || name != all[applied].Name || hash != all[applied].SHA256 {
				_ = rows.Close()
				return platform.NewError(platform.CodeIntegrityError, false, "正文迁移版本或内容不匹配")
			}
			applied++
		}
		err = rows.Err()
		_ = rows.Close()
		try.Replace(err, contentStorageError)
		try.RejectIf(applied == 0, platform.CodeIntegrityError, false, "正文迁移记录为空")
	}
	for _, item := range all[applied:] {
		tx, err := s.db.BeginTx(ctx, nil)
		try.Replace(err, contentStorageError)
		if err := platform.Exec(ctx, tx, item.SQL); err != nil {
			_ = tx.Rollback()
			return platform.NewError(platform.CodeIntegrityError, false, "正文迁移执行失败")
		}
		if err := platform.Exec(ctx, tx, `INSERT INTO schema_migrations(version,name,sha256,applied_at) VALUES(?,?,?,?)`, item.Version, item.Name, item.SHA256, platform.Now()); err != nil {
			_ = tx.Rollback()
			return contentStorageError()
		}
		if s.initializeEpoch && item.Version == 1 {
			if err := platform.Exec(ctx, tx, `INSERT INTO store_identity(singleton,data_epoch,site_id) VALUES(1,?,NULL)`, s.epoch); err != nil {
				_ = tx.Rollback()
				return contentStorageError()
			}
		}
		try.Replace(tx.Commit(), contentStorageError)
	}
	return nil
}

func (s *Store) ConfigureRevisionStorage(config RevisionStorageConfig) RevisionFileStore {
	return &revisionStorage{store: s, config: config}
}
func (s *revisionStorage) RevisionRoot() string            { return s.store.root }
func (s *revisionStorage) RevisionDataEpoch() Identifier   { return s.store.epoch }
func (s *revisionStorage) RevisionMaxDocumentBytes() int64 { return s.config.MaxDocumentBytes }
func (s *revisionStorage) RevisionWriteWindow() platform.WriteWindowConfig {
	return s.config.WriteWindow
}

const preparationScopeSQL = `caller_service=? AND actor_id=? AND site_id=? AND data_epoch=? AND operation_id=?`

type preparationRow struct {
	commitID, documentID, revisionID Identifier
	state                            string
	digest                           Hash
	result                           WriteRevisionFileResult
}

func (s *revisionStorage) FindRevisionPreparation(ctx context.Context, op OperationContext, digest Hash) (_ PreparedRevisionFile, _ bool, caught error) {
	defer try.Return(&caught)
	try.Check(s.store.checkRevisionScope(ctx, op))
	var row preparationRow
	var raw []byte
	err := s.store.db.QueryRowContext(ctx, `SELECT commit_id,document_id,revision_id,state,request_hash,result_json FROM revision_preparations WHERE `+preparationScopeSQL,
		op.CallerService, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, op.OperationID).Scan(&row.commitID, &row.documentID, &row.revisionID, &row.state, &row.digest, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return PreparedRevisionFile{}, false, nil
	}
	try.Replace(err, contentStorageError)
	try.RejectIf(row.digest != digest, platform.CodeConflict, false, "正文准备操作摘要不一致")
	try.Check(decodePreparation(raw, &row, op))
	var committed int
	try.Replace(s.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM committed_revisions WHERE commit_id=? AND state='committed'`, row.commitID).Scan(&committed), contentStorageError)
	switch {
	case row.state == "quarantined":
	case committed != 0:
		row.state = "committed"
	case row.state == "committed":
		return PreparedRevisionFile{}, false, platform.NewError(platform.CodeIntegrityError, false, "正文缺少已提交资格")
	}
	return PreparedRevisionFile{Result: row.result, State: row.state}, true, nil
}

func (s *revisionStorage) findRevisionPreparation(ctx context.Context, op OperationContext, digest Hash) (PreparedRevisionFile, bool, error) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	return s.FindRevisionPreparation(ctx, op, digest)
}

// PrepareRevision 原子保存首次原材料，不推进共享草稿。
func (s *revisionStorage) PrepareRevision(ctx context.Context, op OperationContext, digest Hash, result WriteRevisionFileResult) (_ PreparedRevisionFile, caught error) {
	defer try.Return(&caught)
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	if existing, found, err := s.findRevisionPreparation(ctx, op, digest); err != nil {
		return PreparedRevisionFile{}, err
	} else if found {
		return existing, nil
	}
	raw, err := json.Marshal(result)
	try.Replace(err, contentStorageError)
	tx, err := s.store.db.BeginTx(ctx, nil)
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	binding, err := tx.ExecContext(ctx, `UPDATE store_identity SET site_id=? WHERE singleton=1 AND data_epoch=? AND (site_id IS NULL OR site_id=?)`, op.Actor.SiteID, op.DataEpoch, op.Actor.SiteID)
	try.Replace(err, contentStorageError)
	count, err := binding.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeForbidden, false, "正文库站点或代次不匹配")
	var owned int
	try.Replace(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM revision_preparations WHERE site_id=? AND revision_id=?`, op.Actor.SiteID, result.Draft.RevisionId).Scan(&owned), contentStorageError)
	try.RejectIf(owned != 0, platform.CodeConflict, false, "不可变正文修订已归属其他操作")
	try.Replace(platform.Exec(ctx, tx, `INSERT INTO revision_preparations(commit_id,caller_service,actor_id,site_id,data_epoch,operation_id,request_hash,document_id,revision_id,state,result_json) VALUES(?,?,?,?,?,?,?,?,?,'preparing',?)`,
		result.Journal.CommitID, op.CallerService, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, op.OperationID, digest, result.Draft.DocumentId, result.Draft.RevisionId, string(raw)), contentStorageError)
	try.Replace(tx.Commit(), contentStorageError)
	return PreparedRevisionFile{Result: result, State: "preparing"}, nil
}

func (s *revisionStorage) MarkRevisionPrepared(ctx context.Context, op OperationContext, commitID Identifier) (caught error) {
	defer try.Return(&caught)
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	try.Check(s.store.checkRevisionScope(ctx, op))
	var state string
	err := s.store.db.QueryRowContext(ctx, `SELECT state FROM revision_preparations WHERE commit_id=? AND `+preparationScopeSQL, commitID, op.CallerService, op.Actor.SubjectID, op.Actor.SiteID, op.DataEpoch, op.OperationID).Scan(&state)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeIntegrityError, false, "正文准备材料不存在")
	try.Replace(err, contentStorageError)
	try.RejectIf(state != "preparing", platform.CodeConflict, false, "正文准备已提交或终止")
	try.Replace(platform.Exec(ctx, s.store.db, `UPDATE revision_preparations SET state='prepared' WHERE commit_id=? AND state='preparing'`, commitID), contentStorageError)
	return nil
}

// ReadCommittedRevision 只读取 SQLite 已提交资格对应的正文。
func (s *revisionStorage) ReadCommittedRevision(ctx context.Context, op OperationContext, documentID, revisionID Identifier) (_ CommittedRevisionFile, caught error) {
	defer try.Return(&caught)
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	try.Check(s.store.checkRevisionScope(ctx, op))
	var resultRaw, receiptRaw []byte
	var commitID Identifier
	err := s.store.db.QueryRowContext(ctx, `SELECT p.commit_id,p.result_json,r.result_json FROM revision_preparations p JOIN committed_revisions c ON c.commit_id=p.commit_id AND c.site_id=p.site_id AND c.document_id=p.document_id AND c.revision_id=p.revision_id AND c.data_epoch=p.data_epoch JOIN draft_commit_receipts r ON r.commit_id=c.commit_id AND r.caller_service=p.caller_service AND r.actor_id=p.actor_id AND r.site_id=p.site_id AND r.data_epoch=p.data_epoch AND r.operation_id=p.operation_id WHERE p.site_id=? AND p.data_epoch=? AND p.document_id=? AND p.revision_id=? AND c.state='committed' AND NOT EXISTS(SELECT 1 FROM document_quarantines q WHERE q.site_id=p.site_id AND q.document_id=p.document_id)`, op.Actor.SiteID, op.DataEpoch, documentID, revisionID).Scan(&commitID, &resultRaw, &receiptRaw)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "正文修订没有可读的已提交资格")
	try.Replace(err, contentStorageError)
	var result WriteRevisionFileResult
	var receipt CommitDraftJournalResult
	try.RejectIf(decodeStorageJSON(resultRaw, &result) != nil || decodeStorageJSON(receiptRaw, &receipt) != nil || result.Journal.CommitID != commitID || result.Journal.DocumentID != documentID || result.Journal.RevisionID != revisionID || !sameStoredDraft(result.Draft, receipt.Draft), platform.CodeIntegrityError, false, "正文提交材料或回执不一致")
	result.Journal.State = "committed"
	return CommittedRevisionFile{Draft: result.Draft, Journal: result.Journal}, nil
}

func (s *revisionStorage) QuarantineRevision(ctx context.Context, op OperationContext, documentID, revisionID Identifier, reason string) (caught error) {
	defer try.Return(&caught)
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	try.Check(s.store.checkRevisionScope(ctx, op))
	tx, err := s.store.db.BeginTx(ctx, nil)
	try.Replace(err, contentStorageError)
	defer tx.Rollback()
	var committed int
	try.Replace(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM committed_revisions WHERE site_id=? AND data_epoch=? AND document_id=? AND revision_id=?`, op.Actor.SiteID, op.DataEpoch, documentID, revisionID).Scan(&committed), contentStorageError)
	updated, err := tx.ExecContext(ctx, `UPDATE revision_preparations SET state='quarantined' WHERE site_id=? AND data_epoch=? AND document_id=? AND revision_id=?`, op.Actor.SiteID, op.DataEpoch, documentID, revisionID)
	try.Replace(err, contentStorageError)
	affected, err := updated.RowsAffected()
	try.Replace(err, contentStorageError)
	try.RejectIf(affected != 1, platform.CodeIntegrityError, false, "正文隔离目标缺失或归属不一致")
	if committed != 0 {
		try.Replace(platform.Exec(ctx, tx, `UPDATE committed_revisions SET state='quarantined' WHERE site_id=? AND data_epoch=? AND document_id=? AND revision_id=?`, op.Actor.SiteID, op.DataEpoch, documentID, revisionID), contentStorageError)
		try.Replace(platform.Exec(ctx, tx, `INSERT INTO document_quarantines(site_id,document_id,reason,quarantined_at) VALUES(?,?,'body_integrity',?) ON CONFLICT(site_id,document_id) DO NOTHING`, op.Actor.SiteID, documentID, platform.Now()), contentStorageError)
	}
	try.Replace(tx.Commit(), contentStorageError)
	return nil
}

func (s *Store) checkRevisionScope(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.DataEpoch != s.epoch, platform.CodeVersionMismatch, false, "正文操作与打开代次不一致")
	var epoch string
	var site sql.NullString
	try.Replace(s.db.QueryRowContext(ctx, `SELECT data_epoch,site_id FROM store_identity WHERE singleton=1`).Scan(&epoch, &site), contentStorageError)
	try.RejectIf(epoch != s.epoch, platform.CodeIntegrityError, false, "正文持久代次与打开代次不一致")
	try.RejectIf(site.Valid && site.String != op.Actor.SiteID, platform.CodeForbidden, false, "正文操作站点与私有库不一致")
	return nil
}

func (s *Store) CurrentHead(ctx context.Context, documentID Identifier) (Identifier, error) {
	var head Identifier
	err := s.db.QueryRowContext(ctx, `SELECT revision_id FROM draft_heads WHERE site_id=(SELECT site_id FROM store_identity WHERE singleton=1) AND document_id=?`, documentID).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", contentStorageError()
	}
	return head, nil
}

func (s *Store) QuarantineDocument(ctx context.Context, documentID Identifier, reason string) (caught error) {
	defer try.Return(&caught)
	var site sql.NullString
	try.Replace(s.db.QueryRowContext(ctx, `SELECT site_id FROM store_identity WHERE singleton=1 AND data_epoch=?`, s.epoch).Scan(&site), contentStorageError)
	try.RejectIf(!site.Valid, platform.CodeIntegrityError, false, "正文隔离缺少持久站点绑定")
	try.Replace(platform.Exec(ctx, s.db, `INSERT INTO document_quarantines(site_id,document_id,reason,quarantined_at) VALUES(?,?,'recovery_integrity',?) ON CONFLICT(site_id,document_id) DO NOTHING`, site.String, documentID, platform.Now()), contentStorageError)
	return nil
}

// RecoverDatabaseJournal 在独占启动段核验当前正文。
func (s *Store) RecoverDatabaseJournal(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	var site sql.NullString
	try.Replace(s.db.QueryRowContext(ctx, `SELECT site_id FROM store_identity WHERE singleton=1`).Scan(&site), contentStorageError)
	if !site.Valid {
		var count int
		try.Replace(s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM revision_preparations)+(SELECT COUNT(*) FROM committed_revisions)+(SELECT COUNT(*) FROM draft_heads)+(SELECT COUNT(*) FROM documents)+(SELECT COUNT(*) FROM draft_operation_intents)+(SELECT COUNT(*) FROM content_tree_state)`).Scan(&count), contentStorageError)
		try.RejectIf(count != 0, platform.CodeIntegrityError, false, "未绑定站点的正文库存在权威记录")
		return nil
	}
	try.RejectIf(!platform.ValidIdentifier(site.String), platform.CodeIntegrityError, false, "正文持久站点绑定不合法")
	work, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	op := OperationContext{RequestID: platform.NewIdentifier(), OperationID: platform.NewIdentifier(), CallerService: "content", Actor: platform.AuthContext{Kind: "service", SubjectID: "content", SiteID: site.String}, DataEpoch: s.epoch, Deadline: time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339Nano)}
	recovery := RevisionRecoveryStore{ActiveRoot: s.root, SiteID: site.String, DataEpoch: s.epoch, State: s, ExclusiveStartup: true}
	try.Value(RecoverPreparedCommits(WithRevisionRecoveryStore(work, recovery), op, RecoverPreparedCommitsInput{}))
	return nil
}

func decodePreparation(raw []byte, row *preparationRow, op OperationContext) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(decodeStorageJSON(raw, &row.result) != nil, platform.CodeIntegrityError, false, "正文准备原材料不可解码")
	result := row.result
	try.RejectIf(result.Journal.CommitID != row.commitID || result.Journal.DocumentID != row.documentID || result.Journal.RevisionID != row.revisionID || result.Draft.DocumentId != row.documentID || result.Draft.RevisionId != row.revisionID || result.Draft.AuthorAccountId != op.Actor.SubjectID || result.Draft.Object.ObjectId != row.revisionID || result.Draft.Object.Version != 1 || Timestamp(result.Draft.CreatedAt.UTC().Format(time.RFC3339Nano)) != result.Journal.CreatedAt, platform.CodeIntegrityError, false, "正文准备原材料归属不一致")
	input := CommitDraftJournalInput{Draft: result.Draft, Journal: result.Journal, ExpectedHead: result.Journal.ExpectedHead, ExpectedDraftVersion: result.Draft.DraftVersion - 1}
	return validateDraftCommitInput(op, input)
}

func decodeStorageJSON(raw []byte, value any) error {
	return platform.DecodeJSON(raw, value)
}

func sameStoredDraft(left, right DraftRevision) bool {
	l, _ := json.Marshal(left)
	r, _ := json.Marshal(right)
	return string(l) == string(r)
}
func contentStorageError() error {
	return platform.NewError(platform.CodeDependencyUnavailable, true, "正文私有存储不可用")
}
func (s *Store) CloseDatabase() error { return s.db.Close() }

// SiteID 读取私有存储绑定的站点；尚无任何写入（未绑定）时返回 false。
func (s *Store) SiteID(ctx context.Context) (Identifier, bool) {
	var site sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT site_id FROM store_identity WHERE singleton=1`).Scan(&site); err != nil || !site.Valid {
		return "", false
	}
	return site.String, true
}

// ServiceOperation 构造后台循环使用的本域服务操作上下文。
func ServiceOperation(site, epoch Identifier) OperationContext {
	id := platform.NewIdentifier()
	deadline := platform.Timestamp(time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano))
	return OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: "content", Deadline: deadline, DataEpoch: epoch,
		Actor: platform.AuthContext{Kind: "service", SubjectID: "content", SiteID: site, Grants: []string{}, ExpiresAt: deadline}}
}
