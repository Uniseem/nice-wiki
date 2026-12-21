// Package index 是知识库的私有存储和公共依赖：SQLite、写窗口、事件收件箱、任务路由和记忆。
package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	_ "modernc.org/sqlite"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	"nice-wiki/modules/knowledge/migrations"
)

// Runtime 是知识库请求和后台任务共用的装配。
type Runtime struct {
	DB           *sql.DB
	DataRoot     string
	Gateway      *serviceclient.ModelGatewayClient
	Jobs         *serviceclient.JobsClient
	Content      *serviceclient.ContentClient
	BaseLanguage string
	Validators   map[string]func(json.RawMessage) error
	WriteWindow  platform.WriteWindowConfig
	// PageIndexRuntime 是解好的 PageIndex 运行时目录；开发构建为空。
	PageIndexRuntime string
}
type runtimeKey struct{}

// NewRuntime 补齐上游响应校验器。
func NewRuntime(runtime Runtime) (_ Runtime, caught error) {
	defer try.Return(&caught)
	runtime.Validators = try.Value(apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"GatewayResolveTaskRouteResult", "JobsAcknowledgeEventResult",
		"ContentReadPublishedRevisionResult", "ContentReadPublicTreeResult", "PublicationChangedPayload", "PublicationWithdrawnPayload",
	))
	return runtime, nil
}

func WithRuntime(ctx context.Context, runtime Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, runtime)
}

func RuntimeFromContext(ctx context.Context) (Runtime, error) {
	runtime, ok := ctx.Value(runtimeKey{}).(Runtime)
	if !ok || runtime.DB == nil {
		return Runtime{}, platform.NewError(platform.CodeDependencyUnavailable, false, "知识库存储未装配")
	}
	return runtime, nil
}

func storageError(err error) error {
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "知识库存储不可用")
}

// OpenRepository 打开本域 active 库并执行只追加迁移；代次不匹配不重标旧库。
func OpenRepository(ctx context.Context, dataRoot, site, epoch string) (_ *sql.DB, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!filepath.IsAbs(dataRoot) || site == "" || epoch == "", platform.CodeValidation, false, "知识库目录或可信身份未建立")
	active := filepath.Join(dataRoot, "active")
	try.Map(os.MkdirAll(active, 0700), storageError)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(active, "knowledge.db")+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(3000)")
	try.Map(err, storageError)
	db.SetMaxOpenConns(1)
	fail := func(err error) (*sql.DB, error) { _ = db.Close(); return nil, err }
	if err = platform.Exec(ctx, db, `CREATE TABLE IF NOT EXISTS schema_migrations(name TEXT PRIMARY KEY)`); err != nil {
		return fail(storageError(err))
	}
	entries, err := migrations.Files.ReadDir(".")
	if err != nil {
		return fail(storageError(err))
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		var present int
		if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name=?`, entry.Name()).Scan(&present); err != nil {
			return fail(storageError(err))
		}
		if present != 0 {
			continue
		}
		raw, err := migrations.Files.ReadFile(entry.Name())
		if err != nil {
			return fail(storageError(err))
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fail(storageError(err))
		}
		if err = platform.Exec(ctx, tx, string(raw)); err == nil {
			err = platform.Exec(ctx, tx, `INSERT INTO schema_migrations(name) VALUES(?)`, entry.Name())
		}
		if err != nil {
			_ = tx.Rollback()
			return fail(storageError(err))
		}
		if err = tx.Commit(); err != nil {
			return fail(storageError(err))
		}
	}
	if err = outbox.EnsureSchema(ctx, db); err != nil {
		return fail(err)
	}
	if err = inbox.EnsureSchema(ctx, db); err != nil {
		return fail(err)
	}
	if err = platform.Exec(ctx, db, `INSERT INTO index_identity(singleton,site_id,data_epoch) VALUES(1,?,?) ON CONFLICT(singleton) DO NOTHING`, site, epoch); err != nil {
		return fail(storageError(err))
	}
	var storedSite, storedEpoch string
	if err = db.QueryRowContext(ctx, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&storedSite, &storedEpoch); err != nil {
		return fail(storageError(err))
	}
	if storedSite != site || storedEpoch != epoch {
		return fail(platform.NewError(platform.CodeVersionMismatch, false, "知识库存储代次或站点不匹配，需完成恢复装配"))
	}
	return db, nil
}

// BeginWrite 在 SQL 事务前取得平台当前安全窗口；私有身份不可从请求覆盖。
func BeginWrite(ctx context.Context, op platform.OperationContext) (_ context.Context, _ *sql.Tx, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(RuntimeFromContext(ctx))
	work, view, cancel := try.Triple(lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow))
	if view.DataEpoch != op.DataEpoch {
		cancel()
		return nil, nil, nil, platform.NewError(platform.CodeStaleResult, false, "知识库写入代次已变化")
	}
	tx, err := runtime.DB.BeginTx(work, nil)
	if err != nil {
		cancel()
		return nil, nil, nil, storageError(err)
	}
	return work, tx, cancel, nil
}

// ConsumeInbox 在业务事务里登记已核验的 content 发布事件，保证收件箱和业务写入同一次提交。
func ConsumeInbox(ctx context.Context, op platform.OperationContext, event platform.EventEnvelope, tx *sql.Tx) (_ bool, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "knowledge" || op.Actor.Kind != "service" || event.Producer != "content" || event.EventVersion != 1 || (event.EventType != "content.publication.changed" && event.EventType != "content.publication.withdrawn"), platform.CodeForbidden, false, "知识库只接受登记的content发布事件")
	try.RejectIf(event.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "知识库事件代次不一致")
	return try.Value(inbox.ClaimInboxBeforeWrite(ctx, tx, event, tx.Commit)), nil
}

// ServiceOperation 以知识库自己的服务身份调用上游，不带后台用户委托。
func ServiceOperation(ctx context.Context, op platform.OperationContext) context.Context {
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	return platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service)
}
