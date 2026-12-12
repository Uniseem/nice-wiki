// Package runtime 负责 model-gateway 本域私有数据库的启动装配。
// 这里不调用供应方，也不把主密钥或其内容写入数据库、日志或结果。
package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // 纯Go SQLite驱动，不依赖CGO。

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewaymigrations "nice-wiki/modules/model-gateway/migrations"
)

const databaseName = "model-gateway.db"

// OperationContext 是服务间可信操作上下文的本域别名。
type OperationContext = platform.OperationContext

// Store 是本域 active 数据库句柄。所有业务域写入都应在这个数据库内
// 完成，不能把它作为HTTP DTO或跨域共享。
type Store struct {
	db             *sql.DB
	dataDirectory  string
	masterKeyRef   string
	catalogVersion int64
	mu             sync.RWMutex
	closed         bool
	execution      ExecutionOptions
}

var activeStore struct {
	sync.RWMutex
	store *Store
}

// OpenDatabase 打开本域 active/model-gateway.db，启用WAL、外键和短忙等候，
// 并在同一连接上执行严格的初始迁移。control目录不随业务快照替换。
func OpenDatabase(dataDirectory string) (_ *Store, caught error) {
	defer try.Return(&caught)
	try.RejectIf(dataDirectory == "" || !filepath.IsAbs(dataDirectory), platform.CodeValidation, false, "模型网关数据目录必须为绝对路径")
	cleanRoot, err := filepath.Abs(filepath.Clean(dataDirectory))
	try.RejectIf(err != nil, platform.CodeValidation, false, "模型网关数据目录不合法")
	for _, child := range []string{"active", "control", "restore"} {
		try.RejectIf(os.MkdirAll(filepath.Join(cleanRoot, child), 0o700) != nil, platform.CodeDependencyUnavailable, true, "模型网关数据目录不可用")
	}

	entries, e := os.ReadDir(filepath.Join(cleanRoot, "active"))
	try.Map(e, mapDatabaseError)
	exists := false
	for _, entry := range entries {
		if entry.Name() == databaseName {
			exists = true
		}
		try.RejectIf((entry.Name() != databaseName && entry.Name() != databaseName+"-wal" && entry.Name() != databaseName+"-shm") || entry.IsDir() || !entry.Type().IsRegular(), platform.CodeIntegrityError, false, "模型active存在未知文件，拒绝创建新权威覆盖历史")
	}
	try.RejectIf(!exists && len(entries) > 0, platform.CodeIntegrityError, false, "缺主库但存在旧WAL材料，不能宣称新建空历史")
	birthPath := filepath.Join(cleanRoot, "control", "database-origin.json")
	if !exists {
		if _, e = os.Lstat(birthPath); e == nil {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "原控制区已记录库创建但active库丢失，禁止重建空历史")
		} else if !errors.Is(e, os.ErrNotExist) {
			return nil, mapDatabaseError(e)
		}
	}
	databasePath := filepath.Join(cleanRoot, "active", databaseName)
	err = lifecycle.ValidatePrivatePath(databasePath, "regular-file", true)
	try.Check(err)
	created, createErr := os.OpenFile(databasePath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	fresh := createErr == nil
	try.RejectIf(createErr != nil && !errors.Is(createErr, os.ErrExist), platform.CodeDependencyUnavailable, true, "建立模型网关私有库失败")
	if fresh {
		if err = created.Sync(); err != nil {
			_ = created.Close()
			return nil, mapDatabaseError(err)
		}
		_ = created.Close()
		directory, e := os.Open(filepath.Dir(databasePath))
		try.Map(e, mapDatabaseError)
		e = directory.Sync()
		_ = directory.Close()
		try.Map(e, mapDatabaseError)
	}
	dsn := "file:" + filepath.Join(cleanRoot, "active", databaseName) +
		"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(3000)"
	db, err := sql.Open("sqlite", dsn)
	try.RejectIf(err != nil, platform.CodeInternal, false, "打开模型网关数据库失败")
	db.SetMaxOpenConns(1)
	store := &Store{db: db, dataDirectory: cleanRoot}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "模型网关数据库不可用")
	}
	if err := store.runMigrations(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if fresh {
		proof, _ := platform.CanonicalJSON(struct{ Format, Owner, InstanceID, CreatedAt string }{"nice-wiki.gateway-birth.v1", "model-gateway", platform.NewIdentifier(), time.Now().UTC().Format(time.RFC3339Nano)})
		certificate, e := os.OpenFile(birthPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			_ = db.Close()
			return nil, platform.NewError(platform.CodeIntegrityError, false, "库创建证书冲突或缺可写控制区，不能证明新历史")
		}
		_, e = certificate.Write(proof)
		if e == nil {
			e = certificate.Sync()
		}
		_ = certificate.Close()
		if e == nil {
			directory, openErr := os.Open(filepath.Dir(birthPath))
			if openErr != nil {
				e = openErr
			} else {
				e = directory.Sync()
				_ = directory.Close()
			}
		}
		if e != nil {
			_ = db.Close()
			return nil, mapDatabaseError(e)
		}
		if _, err = store.db.Exec(`INSERT INTO database_origin(singleton,proof_json,proof_hash) VALUES(1,?,?)`, proof, platform.HashBytes(proof)); err != nil {
			_ = db.Close()
			return nil, mapDatabaseError(err)
		}
	}

	return store, nil
}

// CurrentStore 返回当前进程安装的本域数据库；调用方不得持有其内部句柄
// 越过本域事务边界。
func CurrentStore() *Store {
	activeStore.RLock()
	defer activeStore.RUnlock()
	return activeStore.store
}

// InstallStore 仅供可信启动装配安装已打开的本域库；不读取主密钥或写代次。
func InstallStore(store *Store, masterKeyRef string) {
	store.masterKeyRef = masterKeyRef
	activeStore.Lock()
	activeStore.store = store
	activeStore.Unlock()
}

// BeginTx 在数据库关闭或上下文取消时拒绝启动新的本域事务。
func (s *Store) BeginTx(ctx context.Context) (_ *sql.Tx, caught error) {
	defer try.Return(&caught)
	try.RejectIf(s == nil || ctx == nil, platform.CodeValidation, false, "模型网关事务参数不完整")
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	try.RejectIf(closed, platform.CodeDependencyUnavailable, true, "模型网关数据库已关闭")
	tx, err := s.db.BeginTx(ctx, nil)
	try.Map(err, mapDatabaseError)
	return tx, nil
}

// DB 只供本域子包执行只读查询或事务装配，不得传给其他服务。
func (s *Store) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// SetDataEpoch 在应用装配读取site-config权威后写入本域水位；写业务前由
// 子包比较该水位，避免旧代次继续修改模型目录。
func (s *Store) SetDataEpoch(ctx context.Context, dataEpoch platform.Identifier) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(s == nil || !platform.ValidIdentifier(dataEpoch), platform.CodeValidation, false, "模型网关数据代次不合法")
	tx, err := s.BeginTx(ctx)
	try.Check(err)
	defer tx.Rollback()
	var current string
	err = tx.QueryRowContext(ctx, `SELECT data_epoch FROM runtime_meta WHERE singleton=1`).Scan(&current)
	try.Map(err, mapDatabaseError)
	try.RejectIf(current != "" && current != dataEpoch, platform.CodeStaleResult, false, "启动不能重基既有业务代际，必须经过验证的恢复迁移")
	if current == "" {
		var raw []byte
		var hash string
		if err = tx.QueryRowContext(ctx, `SELECT proof_json,proof_hash FROM database_origin WHERE singleton=1`).Scan(&raw, &hash); err == sql.ErrNoRows {
			return platform.NewError(platform.CodeDependencyUnavailable, false, "旧库缺O_EXCL真实创建来源，不得由空表推首次接受证明")
		} else if err != nil {
			return mapDatabaseError(err)
		}
		var proof struct{ Format, Owner, InstanceID, CreatedAt string }
		try.RejectIf(platform.HashBytes(raw) != hash || json.Unmarshal(raw, &proof) != nil || proof.Format != "nice-wiki.gateway-birth.v1" || proof.Owner != "model-gateway" || !platform.ValidIdentifier(proof.InstanceID), platform.CodeIntegrityError, false, "真实库创建来源损坏")
		binding, _ := platform.CanonicalJSON(struct{ OriginHash, DataEpoch string }{hash, dataEpoch})
		_, err = tx.ExecContext(ctx, `INSERT INTO invocation_lookup_tracking(singleton,format_version,data_epoch,proof_kind,proof_hash,created_at) VALUES(1,1,?,'fresh_activation',?,?)`, dataEpoch, platform.HashBytes(binding), platform.Now())
		try.Map(err, mapDatabaseError)
		_, err = tx.ExecContext(ctx, `UPDATE credential_tracking SET enabled=1 WHERE singleton=1`)
		try.Map(err, mapDatabaseError)
		_, err = tx.ExecContext(ctx, `UPDATE runtime_meta SET data_epoch=?,updated_at=? WHERE singleton=1`, dataEpoch, platform.Now())
		try.Map(err, mapDatabaseError)
	}

	try.Map(tx.Commit(), mapDatabaseError)
	return nil
}

// Close 关闭数据库并撤销进程内安装；重复关闭安全。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	activeStore.Lock()
	if activeStore.store == s {
		activeStore.store = nil
	}
	activeStore.Unlock()
	if err := s.db.Close(); err != nil {
		return platform.NewError(platform.CodeInternal, false, "关闭模型网关数据库失败")
	}
	return nil
}

// runMigrations 按编号执行 migrations/ 内嵌的只追加迁移（首个迁移自建
// schema_migrations），并初始化运行水位单例；跨服务事件表由平台建立。
func (s *Store) runMigrations() (caught error) {
	defer try.Return(&caught)
	try.Check(outbox.EnsureSchema(context.Background(), s.db))
	all, err := gatewaymigrations.All()
	if err != nil {
		return (platform.NewError(platform.CodeIntegrityError, false, "模型网关迁移集不合法"))
	}
	applied := map[int64]string{}
	rows, err := s.db.Query(`SELECT version, name FROM schema_migrations`)
	if err != nil {
		if !strings.Contains(err.Error(), "no such table") {
			return (platform.NewError(platform.CodeIntegrityError, false, "读取模型网关迁移记录失败"))
		}
	} else {
		for rows.Next() {
			var version int64
			var name string
			if err := rows.Scan(&version, &name); err != nil {
				_ = rows.Close()
				return (platform.NewError(platform.CodeIntegrityError, false, "模型网关迁移记录损坏"))
			}
			applied[version] = name
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return (platform.NewError(platform.CodeIntegrityError, false, "读取模型网关迁移记录失败"))
		}
		_ = rows.Close()
	}
	for version, name := range applied {
		if version < 1 || version > int64(len(all)) || all[version-1].Name != name {
			return (platform.NewError(platform.CodeIntegrityError, false, "模型网关迁移版本未知"))
		}
	}
	for _, migration := range all {
		if _, ok := applied[migration.Version]; ok {
			continue
		}
		tx, err := s.db.Begin()
		if err != nil {
			return (platform.NewError(platform.CodeInternal, true, "开始模型网关迁移事务失败"))
		}
		if _, err := tx.Exec(migration.SQL); err != nil {
			_ = tx.Rollback()
			return (platform.NewError(platform.CodeIntegrityError, false, "执行模型网关迁移失败"))
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			migration.Version, migration.Name, string(platform.Now())); err != nil {
			_ = tx.Rollback()
			return (platform.NewError(platform.CodeInternal, false, "登记模型网关迁移失败"))
		}
		if err := tx.Commit(); err != nil {
			return (platform.NewError(platform.CodeInternal, false, "提交模型网关迁移失败"))
		}
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO runtime_meta (singleton, data_epoch, updated_at) VALUES (1, '', ?)`, string(platform.Now())); err != nil {
		return platform.NewError(platform.CodeInternal, false, "初始化模型网关运行水位失败")
	}
	// 跨服务事件只写平台 nw_outbox，由平台转发循环经 jobs 投递（ADR0005）。
	try.Check(outbox.EnsureSchema(context.Background(), s.db))
	s.catalogVersion = int64(len(all))
	return nil
}

// MasterKeyRef只返回可信启动保存的引用，不读取secret。
func (s *Store) MasterKeyRef() string { return s.masterKeyRef }

func mapDatabaseError(err error) (caught error) {
	defer try.Return(&caught)
	if err == nil {
		return nil
	}
	try.RejectIf(errors.Is(err, context.Canceled), platform.CodeCancelled, true, "模型网关数据库操作已取消")
	try.RejectIf(errors.Is(err, context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "模型网关数据库操作已超过期限")
	return platform.NewError(platform.CodeInternal, true, "模型网关数据库操作失败")
}

// RelayOutbox复用平台私有存储及jobs发布机制，载荷只能来自本域业务事务outbox。
func RelayOutbox(ctx context.Context, op OperationContext, limit int) (_ platform.RelayBatchResult, caught error) {
	defer try.Return(&caught)
	store := CurrentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, false, "模型事件私有存储未装配")
	options := try.Value(ExecutionDependencies())
	try.RejectIf(options.Jobs == nil, platform.CodeDependencyUnavailable, false, "jobs事件发布未装配")
	service := op
	service.CallerService = "model-gateway"
	service.Actor = platform.AuthContext{Kind: "service", SubjectID: "model-gateway", SiteID: op.Actor.SiteID, Grants: []string{}, ExpiresAt: op.Deadline}
	return outbox.RunRelayBatch(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), outbox.NewStore(store.db), outbox.NewEventPublisher(options.Jobs), platform.RelayConfig{BatchLimit: limit, PollMillis: 1000, Runtime: options.WriteWindow})
}

// CheckLanguageSuggestionApproval每次新付费尝试读取localization持久管理员批准，不信任调用方自报enabled。
func CheckLanguageSuggestionApproval(ctx context.Context, op OperationContext, input gen.CreateInvocationInput) (caught error) {
	defer try.Return(&caught)
	if input.TaskId != "localization.suggest" {
		try.RejectIf(input.LanguageSuggestionApprovalId != nil, platform.CodeValidation, false, "语言建议批准仅适用于该任务")
		return nil
	}
	try.RejectIf(op.CostClass != platform.CostClassBackground || input.LanguageSuggestionApprovalId == nil, platform.CodeForbidden, false, "语言建议须管理员明确开启且使用后台费用")
	options := try.Value(ExecutionDependencies())
	try.RejectIf(options.LanguageApprovals == nil || options.Validators["LanguageSuggestionApprovalResult"] == nil, platform.CodeDependencyUnavailable, false, "语言建议批准权威未装配")
	service := op
	service.CallerService = "model-gateway"
	service.Actor = platform.AuthContext{Kind: "service", SubjectID: "model-gateway", SiteID: op.Actor.SiteID, Grants: []string{}, ExpiresAt: op.Deadline}
	work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service)
	raw := try.Value(options.LanguageApprovals.ReadLanguageSuggestionApproval(work, *input.LanguageSuggestionApprovalId))
	var approval struct {
		ApprovalID string `json:"approvalId"`
		Enabled    bool   `json:"enabled"`
		SiteID     string `json:"siteId"`
		DataEpoch  string `json:"dataEpoch"`
		Version    int    `json:"version"`
		ApprovedAt string `json:"approvedAt"`
	}
	try.RejectIf(options.Validators["LanguageSuggestionApprovalResult"](raw) != nil || json.Unmarshal(raw, &approval) != nil, platform.CodeIntegrityError, false, "语言建议批准权威响应不符合合同")
	try.RejectIf(!approval.Enabled || approval.ApprovalID != *input.LanguageSuggestionApprovalId || approval.SiteID != op.Actor.SiteID || approval.DataEpoch != op.DataEpoch, platform.CodeForbidden, false, "语言建议持久批准已停用、换版或不属于原站点代际")
	return nil
}

// IsRestoredEpoch只认证域迁移记录的完整原清单；不重基付费JSON/执行hash，也不授权新派发。
func IsRestoredEpoch(ctx context.Context, tx *sql.Tx, source, target string) (_ bool, caught error) {
	defer try.Return(&caught)
	if source == target {
		return true, nil
	}
	var raw []byte
	var hash, binding string
	err := tx.QueryRowContext(ctx, `SELECT m.manifest_json,m.manifest_hash,s.proof_hash FROM restored_epoch_sources s JOIN restored_epoch_manifests m ON m.manifest_hash=s.manifest_hash WHERE s.source_epoch=? AND s.target_epoch=?`, source, target).Scan(&raw, &hash, &binding)
	if err == sql.ErrNoRows {
		return false, nil
	}
	try.Map(err, ExecutionStorageError)
	var manifest domainSnapshotManifest
	try.RejectIf(platform.HashBytes(raw) != hash || json.Unmarshal(raw, &manifest) != nil || manifest.Owner != "model-gateway" || manifest.SchemaVersion != 2 || manifest.Invocations == nil, platform.CodeIntegrityError, false, "恢复来源完整清单证明损坏")
	proof, _ := platform.CanonicalJSON([]string{source, target, hash})
	try.RejectIf(!platform.ValidIdentifier(source) || !platform.ValidIdentifier(target) || platform.HashBytes(proof) != binding, platform.CodeIntegrityError, false, "恢复来源映射原source/target/manifest绑定损坏")
	return true, nil
}

func IsRedactedMaterial(ctx context.Context, tx *sql.Tx, kind, key string) (_ bool, caught error) {
	defer try.Return(&caught)
	var databaseHash, materialHash string
	err := tx.QueryRowContext(ctx, `SELECT source_database_hash,source_material_hash FROM snapshot_material_redactions WHERE kind=? AND record_key=?`, kind, key).Scan(&databaseHash, &materialHash)
	if err == sql.ErrNoRows {
		return false, nil
	}
	try.Map(err, ExecutionStorageError)
	try.RejectIf(!platform.ValidHash(databaseHash) || !platform.ValidHash(materialHash), platform.CodeIntegrityError, false, "明确省略密钥material的原来源摘要损坏")
	return true, nil
}

// CheckProviderMaterial只在新接受事务核真实当前加密材料；明确脱密要求管理员新版本配置，不按空密钥派发。
func CheckProviderMaterial(ctx context.Context, tx *sql.Tx, op OperationContext, provider gen.Provider) (caught error) {
	defer try.Return(&caught)
	var epoch string
	var nonce, ciphertext int
	err := tx.QueryRowContext(ctx, `SELECT data_epoch,length(nonce),length(ciphertext) FROM credentials WHERE provider_id=? AND credential_version=?`, provider.ProviderId, provider.CredentialVersion).Scan(&epoch, &nonce, &ciphertext)
	try.RejectIf(err == sql.ErrNoRows, platform.CodeDependencyUnavailable, false, "渠道没有当前凭据material")
	try.Map(err, ExecutionStorageError)
	try.RejectIf(epoch != op.DataEpoch, platform.CodeStaleResult, false, "当前凭据代际不同")
	if nonce != 12 || ciphertext <= 16 {
		redacted := try.Value(IsRedactedMaterial(ctx, tx, "credential", provider.ProviderId+"|"+strconv.Itoa(provider.CredentialVersion)))
		try.RejectIf(redacted && nonce == 0 && ciphertext == 0, platform.CodeDependencyUnavailable, false, "备份未包含渠道密钥，需管理员配置新版本")
		return platform.NewError(platform.CodeIntegrityError, false, "渠道加密材料损坏")
	}
	for i, ref := range provider.ExtraHeaderSecretRefs {
		var owner, name string
		err = tx.QueryRowContext(ctx, `SELECT provider_id,header_name,data_epoch,length(nonce),length(ciphertext) FROM header_secrets WHERE ref_id=?`, ref).Scan(&owner, &name, &epoch, &nonce, &ciphertext)
		try.Map(err, ExecutionStorageError)
		projected := try.Value(IsRestoredEpoch(ctx, tx, epoch, op.DataEpoch))
		try.RejectIf(owner != provider.ProviderId || i >= len(provider.ExtraHeaderNames) || name != provider.ExtraHeaderNames[i] || !projected, platform.CodeIntegrityError, false, "渠道额外头来源不属于本次配置")
		if nonce != 12 || ciphertext <= 16 {
			redacted := try.Value(IsRedactedMaterial(ctx, tx, "header", ref))
			try.RejectIf(redacted && nonce == 0 && ciphertext == 0, platform.CodeDependencyUnavailable, false, "备份未包含额外头密钥，需管理员重新配置")
			return platform.NewError(platform.CodeIntegrityError, false, "渠道额外头加密材料损坏")
		}
	}
	return nil
}

// 只读兼容旧库中的来源清单，保留原字段类型以校验历史凭据和费用记录。
type domainSnapshotManifest struct {
	Format            string                         `json:"format"`
	SchemaVersion     int                            `json:"schemaVersion"`
	Owner             string                         `json:"owner"`
	BackupID          string                         `json:"backupId"`
	BarrierID         string                         `json:"barrierId"`
	SnapshotID        string                         `json:"snapshotId"`
	SourceEpoch       string                         `json:"sourceEpoch"`
	DataSchemaVersion int                            `json:"dataSchemaVersion"`
	RevisionWatermark int64                          `json:"revisionWatermark"`
	ContainsSecrets   bool                           `json:"containsSecrets"`
	Files             []domainSnapshotFile           `json:"files"`
	Objects           []domainSnapshotObject         `json:"objects"`
	Publications      []snapshotPublishedRevisionRef `json:"publications"`
	References        []domainSnapshotReference      `json:"references"`
	Assets            []platform.AssetVersionRef     `json:"assets"`
	Invocations       []snapshotInvocationRef        `json:"invocations"`
}
type domainSnapshotFile struct {
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	ByteSize int64  `json:"byteSize"`
}
type domainSnapshotObject struct {
	Reference platform.ObjectRef `json:"reference"`
	Path      string             `json:"path"`
}
type snapshotPublishedRevisionRef struct {
	DocumentID          string `json:"documentId"`
	PublishedRevisionID string `json:"publishedRevisionId"`
	DataEpoch           string `json:"dataEpoch"`
	Revision            int64  `json:"revision"`
	ContentHash         string `json:"contentHash"`
	SchemaVersion       int    `json:"schemaVersion"`
}
type snapshotInvocationRef struct {
	InvocationID    string `json:"invocationId"`
	RootOperationID string `json:"rootOperationId"`
	DataEpoch       string `json:"dataEpoch"`
}
type domainSnapshotReference struct {
	Kind        string                        `json:"kind"`
	Object      *platform.ObjectRef           `json:"object,omitempty"`
	Publication *snapshotPublishedRevisionRef `json:"publication,omitempty"`
	Asset       *platform.AssetVersionRef     `json:"asset,omitempty"`
	Invocation  *snapshotInvocationRef        `json:"invocation,omitempty"`
}

// DestroyRetiredSecrets只销毁有完整引用覆盖的旧密文；版本、引用和销毁时刻审计保留。
func DestroyRetiredSecrets(ctx context.Context, op OperationContext, tx *sql.Tx) (caught error) {
	defer try.Return(&caught)
	var legacy, enabled bool
	try.Map(tx.QueryRowContext(ctx, `SELECT enabled FROM credential_tracking WHERE singleton=1`).Scan(&enabled), ExecutionStorageError)
	if !enabled {
		return nil
	}
	try.Map(tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM invocations WHERE execution_hash IS NULL OR execution_hash='')`).Scan(&legacy), ExecutionStorageError)
	if legacy {
		return nil
	} // 旧行不能从“没有引用”推断不会再消费，保持密文等待明确历史迁移。
	now := platform.Now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO credential_retirements(provider_id,credential_version,data_epoch,destroyed_at) SELECT c.provider_id,c.credential_version,c.data_epoch,? FROM credentials AS c WHERE c.data_epoch=? AND c.pool_member=0 AND EXISTS(SELECT 1 FROM providers p WHERE p.provider_id=c.provider_id AND p.data_epoch=c.data_epoch AND p.credential_version<>c.credential_version) AND NOT EXISTS(SELECT 1 FROM route_credential_refs r WHERE r.provider_id=c.provider_id AND r.credential_version=c.credential_version AND r.released=0) AND NOT EXISTS(SELECT 1 FROM credential_references r WHERE r.provider_id=c.provider_id AND r.credential_version=c.credential_version AND r.released=0)`, now, op.DataEpoch); err != nil {
		return ExecutionStorageError(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM credentials WHERE data_epoch=? AND EXISTS(SELECT 1 FROM credential_retirements r WHERE r.provider_id=credentials.provider_id AND r.credential_version=credentials.credential_version AND r.data_epoch=credentials.data_epoch)`, op.DataEpoch); err != nil {
		return ExecutionStorageError(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE header_secrets AS h SET nonce=X'',ciphertext=X'',destroyed_at=? WHERE (h.data_epoch=? OR EXISTS(SELECT 1 FROM restored_epoch_sources s WHERE s.source_epoch=h.data_epoch AND s.target_epoch=?)) AND h.destroyed_at IS NULL AND NOT EXISTS(SELECT 1 FROM route_header_refs r WHERE r.ref_id=h.ref_id AND r.released=0) AND NOT EXISTS(SELECT 1 FROM providers p,json_each(p.extra_header_secret_refs_json) j WHERE p.provider_id=h.provider_id AND j.value=h.ref_id)`, now, op.DataEpoch, op.DataEpoch); err != nil {
		return ExecutionStorageError(err)
	}
	return nil
}
