package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	maxminddb "github.com/oschwald/maxminddb-golang"
	_ "modernc.org/sqlite"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/analytics/migrations"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Runtime只由可信启动装配；公开请求不能构造句柄、站点或密钥。
type Runtime struct {
	Consumer            platform.EventConsumerClient
	UsageGateway        *UsageGateway
	Jobs                platform.WorkerJobsClient
	Submitter           JobSubmitter
	ValidateCreateJob   func(json.RawMessage) error
	GeoIP               *maxminddb.Reader
	DB                  *sql.DB
	Root, Epoch, SiteID string
	Key                 platform.SigningKey
	Window              platform.WriteWindowConfig
	Authorize           func(context.Context, OperationContext, string, string) error
	ValidateEvent       func(string, int, json.RawMessage) error
	Publisher           platform.EventPublisher
	mu                  sync.Mutex
	flushMu             sync.Mutex
	exportMu            sync.Mutex
	queue               []beaconRow
	dropped             int64
	rateMinute          int64
	rateCount           int
	salts               map[string][]byte
	CountingLocation    *time.Location
	closeOnce           sync.Once
	closeErr            error
}
type analyticsRuntimeKey struct{}
type beaconRow struct {
	VisitorID, IP, UserAgent                                                       string
	ID, DocumentID, Locale, EventType, Bucket, DayHash, Source, Country, At, Epoch string
	Status                                                                         int64
	QueuedAt                                                                       time.Time
}

const analyticsTimeLayout = "2006-01-02T15:04:05.000000000Z"

func WithRuntime(ctx context.Context, runtime *Runtime) context.Context {
	return context.WithValue(ctx, analyticsRuntimeKey{}, runtime)
}

// OpenStore连续事务迁移本域私有库；控制屏障不放active，盐不进业务快照。
func OpenStore(ctx context.Context, root, siteID, epoch string, key platform.SigningKey) (_ *Runtime, caught error) {
	defer try.Return(&caught)
	for _, name := range []string{"active", "control", "restore", "active/exports"} {
		path := filepath.Join(root, name)
		try.Check(lifecycle.ValidatePrivatePath(path, "directory", true))
		try.Map(os.MkdirAll(path, 0700), storageError)
		try.Check(syncDirectory(path, root))
	}
	path := filepath.Join(root, "active", "analytics.db")
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", true))
	db, err := platform.OpenSQLite(path, platform.SQLiteOptions{})
	try.Map(err, storageError)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	success := false
	defer func() {
		if !success {
			_ = db.Close()
		}
	}()
	err = db.PingContext(ctx)
	try.Map(err, storageError)
	var version int
	err = db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version)
	try.Map(err, storageError)
	try.RejectIf(version > 7, platform.CodeUnsupportedSchema, false, "统计schema高于当前版本")
	if version == 0 {
		var tables int
		err = db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&tables)
		try.Map(err, storageError)
		try.RejectIf(tables != 0, platform.CodeLocked, false, "未知未版本化统计库须先明确验证迁移")
		tx, txErr := db.BeginTx(ctx, nil)
		try.Map(txErr, storageError)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, migrations.Schema)
		try.Map(err, storageError)
		_, err = tx.ExecContext(ctx, `PRAGMA user_version=1`)
		try.Map(err, storageError)
		err = tx.Commit()
		try.Map(err, storageError)
	}
	if version < 2 {
		tx, txErr := db.BeginTx(ctx, nil)
		try.Map(txErr, storageError)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, migrations.OriginsAndPeriods)
		try.Map(err, storageError)
		_, err = tx.ExecContext(ctx, `UPDATE analytics_meta SET schema_version=2 WHERE singleton=1`)
		try.Map(err, storageError)
		_, err = tx.ExecContext(ctx, `PRAGMA user_version=2`)
		try.Map(err, storageError)
		err = tx.Commit()
		try.Map(err, storageError)
	}
	if version < 3 {
		tx, e := db.BeginTx(ctx, nil)
		try.Map(e, storageError)
		defer tx.Rollback()
		_, e = tx.ExecContext(ctx, migrations.AggregateJobs)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `UPDATE analytics_meta SET schema_version=3 WHERE singleton=1`)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `PRAGMA user_version=3`)
		try.Map(e, storageError)
		e = tx.Commit()
		try.Map(e, storageError)
	}
	if version < 4 {
		var old int64
		try.Map(db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM qa_turn_counts WHERE count<>0)+(SELECT count(*) FROM unanswered_records)`).Scan(&old), storageError)
		try.RejectIf(old != 0, platform.CodeUnsupportedSchema, false, "旧问答汇总缺可证明的来源修订，须明确迁移")
		tx, e := db.BeginTx(ctx, nil)
		try.Map(e, storageError)
		defer tx.Rollback()
		_, e = tx.ExecContext(ctx, migrations.QaProjection)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `UPDATE analytics_meta SET schema_version=4 WHERE singleton=1`)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `PRAGMA user_version=4`)
		try.Map(e, storageError)
		e = tx.Commit()
		try.Map(e, storageError)
	}
	if version < 5 {
		var old int64
		try.Map(db.QueryRowContext(ctx, `SELECT count(*) FROM export_runs`).Scan(&old), storageError)
		try.RejectIf(old != 0, platform.CodeUnsupportedSchema, false, "旧导出缺类型主体代次与journal，须明确迁移")
		tx, e := db.BeginTx(ctx, nil)
		try.Map(e, storageError)
		defer tx.Rollback()
		_, e = tx.ExecContext(ctx, migrations.ExportJournal)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `UPDATE analytics_meta SET schema_version=5 WHERE singleton=1`)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `PRAGMA user_version=5`)
		try.Map(e, storageError)
		e = tx.Commit()
		try.Map(e, storageError)
	}
	if version < 6 {
		tx, e := db.BeginTx(ctx, nil)
		try.Map(e, storageError)
		defer tx.Rollback()
		var old int64
		e = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM usage_projection)+(SELECT count(*) FROM daily_usage)+(SELECT count(*) FROM aggregation_watermarks WHERE source LIKE 'usage%')`).Scan(&old)
		try.Map(e, storageError)
		try.RejectIf(old != 0, platform.CodeUnsupportedSchema, false, "旧费用投影缺完整V2权威来源，须先明确隔离或迁移，不静默升级")
		_, e = tx.ExecContext(ctx, migrations.UsageStatisticsV2)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `UPDATE analytics_meta SET schema_version=6 WHERE singleton=1`)
		try.Map(e, storageError)
		_, e = tx.ExecContext(ctx, `PRAGMA user_version=6`)
		try.Map(e, storageError)
		e = tx.Commit()
		try.Map(e, storageError)
	}
	if version < 7 {
		tx, e := db.BeginTx(ctx, nil)
		try.Map(e, storageError)
		defer tx.Rollback()
		_, e = tx.ExecContext(ctx, migrations.Visitors)
		try.Map(e, storageError)
		e = tx.Commit()
		try.Map(e, storageError)
	}
	_, err = db.ExecContext(ctx, `INSERT OR IGNORE INTO analytics_meta(singleton,schema_version,site_id,data_epoch) VALUES(1,7,?,?)`, siteID, epoch)
	try.Map(err, storageError)
	var storedSite, storedEpoch string
	err = db.QueryRowContext(ctx, `SELECT schema_version,site_id,data_epoch FROM analytics_meta WHERE singleton=1`).Scan(&version, &storedSite, &storedEpoch)
	try.Map(err, storageError)
	try.RejectIf(version != 7, platform.CodeUnsupportedSchema, false, "统计schema标记未知")
	try.RejectIf(storedSite != siteID || storedEpoch != epoch, platform.CodeVersionMismatch, false, "统计站点或代次与运行权威不符")
	err = inbox.EnsureSchema(ctx, db)
	try.Check(err)
	err = outbox.EnsureSchema(ctx, db)
	try.Check(err)
	geoPath := filepath.Join(root, "control", "geoip.mmdb")
	var geo *maxminddb.Reader
	if _, e := os.Lstat(geoPath); e == nil {
		err = lifecycle.ValidatePrivatePath(geoPath, "regular-file", false)
		try.Check(err)
		geo, err = maxminddb.Open(geoPath)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "离线国家数据库损坏")
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, storageError(e)
	}
	success = true
	return &Runtime{GeoIP: geo, DB: db, Root: root, Epoch: epoch, SiteID: siteID, Key: key, salts: map[string][]byte{}, queue: make([]beaconRow, 0, 4096)}, nil
}
func (rt *Runtime) Close() error {
	rt.closeOnce.Do(func() {
		rt.closeErr = rt.DB.Close()
		if rt.GeoIP != nil {
			if e := rt.GeoIP.Close(); rt.closeErr == nil {
				rt.closeErr = e
			}
		}
		rt.mu.Lock()
		for _, salt := range rt.salts {
			clear(salt)
		}
		rt.salts = nil
		rt.mu.Unlock()
	})
	return storageError(rt.closeErr)
}
func runtimeFrom(ctx context.Context, op OperationContext) (_ *Runtime, caught error) {
	defer try.Return(&caught)
	rt, ok := ctx.Value(analyticsRuntimeKey{}).(*Runtime)
	try.RejectIf(!ok || rt == nil, platform.CodeDependencyUnavailable, true, "统计私有存储未装配")
	try.RejectIf(rt.Epoch != op.DataEpoch || rt.SiteID != op.Actor.SiteID, platform.CodeVersionMismatch, false, "统计站点或代次不一致")
	return rt, nil
}
func storageError(err error) error {
	if err == nil {
		return nil
	}
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "统计私有存储失败")
}
func syncDirectory(path, root string) (caught error) {
	defer try.Return(&caught)
	for {
		f, err := os.Open(path)
		try.Map(err, storageError)
		err = f.Sync()
		_ = f.Close()
		try.Map(err, storageError)
		if path == root {
			return nil
		}
		next := filepath.Dir(path)
		try.RejectIf(next == path, platform.CodeIntegrityError, false, "统计同步路径超出私有根")
		path = next
	}
}

// beginWrite复用平台当前窗口，缺安全机制不假装可写；维护draining窗口由公共Manager替换装配。
func beginWrite(ctx context.Context, op OperationContext) (_ context.Context, _ *Runtime, _ *sql.Tx, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	try.RejectIf(rt.Window == nil, platform.CodeDependencyUnavailable, true, "统计安全写窗口未装配")
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), rt.Window))
	if view.DataEpoch != rt.Epoch {
		cancel()
		return nil, nil, nil, nil, platform.NewError(platform.CodeVersionMismatch, false, "统计写入代次已变化")
	}
	tx, err := rt.DB.BeginTx(work, nil)
	if err != nil {
		cancel()
		return nil, nil, nil, nil, storageError(err)
	}
	return work, rt, tx, cancel, nil
}
func advanceWatermark(ctx context.Context, tx *sql.Tx, source string) (int64, error) {
	var revision int64
	if err := tx.QueryRowContext(ctx, `UPDATE analytics_meta SET revision=revision+1 WHERE singleton=1 AND revision<9223372036854775807 RETURNING revision`).Scan(&revision); err != nil {
		return 0, storageError(err)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO aggregation_watermarks(source,revision,updated_at) VALUES(?,?,?) ON CONFLICT(source) DO UPDATE SET revision=excluded.revision,updated_at=excluded.updated_at`, source, revision, time.Now().UTC().Format(analyticsTimeLayout))
	return revision, storageError(err)
}
