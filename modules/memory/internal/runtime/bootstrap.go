// Package runtime 负责 memory 域私有存储。
package runtime

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/migration"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/memory/internal/gen"
	memorymigrations "nice-wiki/modules/memory/migrations"
)

type OperationContext = platform.OperationContext

// Store 持有本域业务库、控制库和权威 Markdown 对象。
type Store struct {
	db, controlDB *sql.DB
	objectsRoot   string
	dataEpoch     platform.Identifier
	window        platform.WriteWindowConfig
	jobs          *gen.JobsClient
	writeMu       sync.Mutex
	closeOnce     sync.Once
	closeErr      error
}

var installed struct {
	sync.RWMutex
	store *Store
}

// CurrentStore 返回已打开的本域存储。
func CurrentStore() *Store {
	installed.RLock()
	defer installed.RUnlock()
	return installed.store
}

// LoadRuntime 打开数据库、执行只追加迁移并核对全部记忆对象。
func LoadRuntime(ctx context.Context, dataDirectory string, dataEpoch platform.Identifier) (_ *Store, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!filepath.IsAbs(dataDirectory) || !platform.ValidIdentifier(dataEpoch), platform.CodeValidation, false, "记忆存储参数不合法")
	store := try.Value(OpenStore(ctx, dataDirectory, dataEpoch))
	if err := store.validateEntries(ctx); err != nil {
		_ = store.Close()
		return nil, err
	}
	installed.Lock()
	previous := installed.store
	installed.store = store
	installed.Unlock()
	if previous != nil {
		_ = previous.Close()
	}
	return store, nil
}

// OpenStore 打开私有目录并迁移业务库和控制库。
func OpenStore(ctx context.Context, dataDirectory string, dataEpoch platform.Identifier) (_ *Store, caught error) {
	defer try.Return(&caught)
	for _, directory := range []string{"active", "control", "restore", "active/objects"} {
		try.RejectIf(os.MkdirAll(filepath.Join(dataDirectory, directory), 0o700) != nil, platform.CodeInternal, false, "建立私有数据目录失败")
	}
	store := &Store{objectsRoot: filepath.Join(dataDirectory, "active", "objects"), dataEpoch: dataEpoch}
	closeOnError := func(err error) (*Store, error) {
		_ = store.Close()
		return nil, err
	}
	var err error
	store.db, err = openSQLite(filepath.Join(dataDirectory, "active", "memory.db"), ctx)
	if err != nil {
		return closeOnError(err)
	}
	store.controlDB, err = openSQLite(filepath.Join(dataDirectory, "control", "control.db"), ctx)
	if err != nil {
		return closeOnError(err)
	}
	active, err := memorymigrations.All()
	if err != nil {
		return closeOnError(DBError(err))
	}
	control, err := memorymigrations.Control()
	if err != nil {
		return closeOnError(DBError(err))
	}
	for _, item := range []struct {
		db         *sql.DB
		migrations []memorymigrations.Migration
	}{{store.db, active}, {store.controlDB, control}} {
		pending := try.Value(migration.Pending(ctx, item.db, "记忆", item.migrations))
		try.Check(migration.Apply(ctx, item.db, pending, "记忆"))
	}
	try.Check(outbox.EnsureSchema(ctx, store.db))
	try.Check(inbox.EnsureSchema(ctx, store.db))
	var epoch string
	err = store.db.QueryRowContext(ctx, `SELECT data_epoch FROM runtime_state WHERE id=1`).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		try.Map(platform.Exec(ctx, store.db, `INSERT INTO runtime_state(id,schema_version,memory_generation,data_epoch,mapping_revision,updated_at) VALUES(1,1,1,?,0,?)`, dataEpoch, platform.Now()), DBError)
	} else {
		try.Map(err, DBError)
		try.RejectIf(epoch != dataEpoch, platform.CodeVersionMismatch, false, "记忆数据代次不匹配")
	}
	return store, nil
}

func openSQLite(path string, ctx context.Context) (_ *sql.DB, caught error) {
	defer try.Return(&caught)
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(3000)")
	try.Map(err, DBError)
	db.SetMaxOpenConns(1)
	try.Map(db.PingContext(ctx), DBError)
	return db, nil
}

func (s *Store) validateEntries(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	rows, err := s.db.QueryContext(ctx, `SELECT site_id,entry_id,version FROM memory_entries ORDER BY site_id,entry_id,version`)
	try.Map(err, DBError)
	defer rows.Close()
	type revision struct {
		site, id string
		version  int
	}
	revisions := []revision{}
	for rows.Next() {
		var item revision
		try.Map(rows.Scan(&item.site, &item.id, &item.version), DBError)
		revisions = append(revisions, item)
	}
	try.Map(rows.Err(), DBError)
	for _, item := range revisions {
		try.Value(s.ReadEntryObject(ctx, s.db, item.site, item.id, &item.version))
	}
	return nil
}

// Close 关闭本域数据库。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		for _, db := range []*sql.DB{s.controlDB, s.db} {
			if db != nil {
				if err := db.Close(); err != nil && s.closeErr == nil {
					s.closeErr = DBError(err)
				}
			}
		}
	})
	installed.Lock()
	if installed.store == s {
		installed.store = nil
	}
	installed.Unlock()
	return s.closeErr
}

// Configure 装配公共运行窗口和事件转发客户端。
func Configure(window platform.WriteWindowConfig, jobs *gen.JobsClient) error {
	s := CurrentStore()
	if s == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "记忆存储未打开")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.window, s.jobs = window, jobs
	return nil
}

// WriteWindow 返回已装配的公共运行窗口。
func (s *Store) WriteWindow(ctx context.Context) (platform.RuntimeView, error) {
	s.writeMu.Lock()
	window := s.window
	s.writeMu.Unlock()
	return window(ctx)
}
