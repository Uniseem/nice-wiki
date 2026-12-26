// Package identity 内聚本域私有持久化与业务规则；本文件是active区
// 业务库打开、迁移执行与control区决定日志恢复的机制层，不放产品算法。
package identity

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite" // 纯Go驱动，注册"sqlite"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/migration"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/identity/migrations"
)

const (
	databaseName = "identity.db"
)

// Store 是本域active区业务库与control区启动决定的句柄。
type Store struct {
	db, control *sql.DB
	dataRoot    string
	accountMu   sync.Mutex
	guard       *adminGuard
	deployReset *deploymentReset
	// JournalRecovered 本次启动恢复后是否已无未完成决定。
	JournalRecovered bool
	// AppliedMigrations 本次启动后已应用的迁移数。
	AppliedMigrations int64
}

// EnsureOutbox在启动时建立本域事件控制表；表与身份业务库同一SQLite连接。
func (s *Store) EnsureOutbox(ctx context.Context) error {
	if s == nil || s.db == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "身份业务库尚未打开")
	}
	return outbox.EnsureSchema(ctx, s.db)
}

// OpenDatabase 打开active区业务库与不随业务恢复替换的control区启动决定。
func OpenDatabase(dataRoot string) (_ *Store, caught error) {
	defer try.Return(&caught)
	try.Check(lifecycle.ValidatePrivatePath(dataRoot, "directory", true))
	try.Check(lifecycle.ValidatePrivatePath(filepath.Join(dataRoot, "control"), "directory", false))
	path := filepath.Join(dataRoot, "active", databaseName)
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=busy_timeout(3000)"
	db, err := sql.Open("sqlite", dsn)
	try.RejectIf(err != nil, platform.CodeInternal, false, "打开业务库失败")
	// 单连接串行化写入，避免池化连接互相busy；读负载由本域规模决定可接受。
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "业务库不可用")
	}
	control, err := openIdentityControl(dataRoot)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, control: control, dataRoot: dataRoot}, nil
}

// RunMigrations 按编号升序在事务中应用未执行的迁移；数据库中出现
// 迁移集之外的已应用版本视为schema未知，拒绝启动。
func (s *Store) RunMigrations() (caught error) {
	defer try.Return(&caught)
	all, err := migrations.All()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "迁移集不合法")
	try.Check(migration.Migrate(context.Background(), s.db, "身份", all))
	s.AppliedMigrations = int64(len(all))
	return nil
}

// RecoverJournal 核对控制区 bootstrap 身份，账号索引直接由 active 库派生。
func (s *Store) RecoverJournal() (caught error) {
	defer try.Return(&caught)
	try.Check(recoverBootstrapClaim(s))
	s.JournalRecovered = true
	return nil
}

// HasSuperadmin 报告唯一超管是否已注册（就绪检查用，只读）。
func (s *Store) HasSuperadmin(ctx context.Context) (bool, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE is_superadmin = 1`).Scan(&count); err != nil {
		return false, platform.NewError(platform.CodeIntegrityError, false, "账户权威表不可读")
	}
	return count > 0, nil
}

// Close 关闭全部句柄，重复调用安全。
func (s *Store) Close() (caught error) {
	defer try.Return(&caught)
	var controlErr error
	if s.control != nil {
		controlErr = s.control.Close()
		s.control = nil
	}
	if s.db != nil {
		err := s.db.Close()
		s.db = nil
		try.Check(err)
	}
	try.Check(controlErr)
	return nil
}

// openIdentityControl 只打开不随恢复替换的bootstrap权威，不与active库宣称跨库原子。
func openIdentityControl(dataRoot string) (_ *sql.DB, caught error) {
	defer try.Return(&caught)
	controlRoot := filepath.Join(dataRoot, "control")
	try.Check(lifecycle.ValidatePrivatePath(controlRoot, "directory", false))
	for _, name := range []string{"control.db", "control.db-wal", "control.db-shm"} {
		try.Check(lifecycle.ValidatePrivatePath(filepath.Join(controlRoot, name), "regular-file", true))
	}
	path := filepath.Join(controlRoot, "control.db")
	db, err := platform.OpenSQLite(path, platform.SQLiteOptions{})
	try.Replace(err, identityDBError)
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, identityDBError()
	}
	if err := lifecycle.ValidatePrivatePath(path, "regular-file", false); err != nil {
		db.Close()
		return nil, err
	}
	for _, name := range []string{"control.db-wal", "control.db-shm"} {
		if err := lifecycle.ValidatePrivatePath(filepath.Join(controlRoot, name), "regular-file", true); err != nil {
			db.Close()
			return nil, err
		}
	}
	var exists int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='control_schema'`).Scan(&exists); err != nil {
		db.Close()
		return nil, identityDBError()
	}
	if exists == 0 {
		schema, err := migrations.ControlSchema()
		if err != nil {
			db.Close()
			return nil, err
		}
		tx, err := db.Begin()
		if err != nil {
			db.Close()
			return nil, identityDBError()
		}
		if _, err := tx.Exec(schema); err != nil {
			tx.Rollback()
			db.Close()
			return nil, identityDBError()
		}
		if err := tx.Commit(); err != nil {
			db.Close()
			return nil, identityDBError()
		}
	}
	var version int
	if err := db.QueryRow(`SELECT schema_version FROM control_schema WHERE singleton=1`).Scan(&version); err != nil || version != 1 {
		db.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "身份控制库schema不受支持")
	}
	return db, nil
}
