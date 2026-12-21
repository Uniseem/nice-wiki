// 装配问答域：私有 SQLite、生产方客户端与已实现的 HTTP 处理函数。
package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	_ "modernc.org/sqlite"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/migration"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/events"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"nice-wiki/modules/qa/internal/suggest"
	"nice-wiki/modules/qa/internal/transport"
	"nice-wiki/modules/qa/internal/turn"
	"nice-wiki/modules/qa/migrations"
)

// ModuleSlug 是本域固定的服务身份。
const ModuleSlug = "qa"

var identityOnce sync.Once

// BuildApplication 校验 qa 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (_ *Application, caught error) {
	defer try.Return(&caught)
	try.RejectIf(config.Module != ModuleSlug || !filepath.IsAbs(config.DataRoot) || config.Listen == "", platform.CodeValidation, false, "本域配置不合法")
	try.Check(lifecycle.EnsureDataLayout(config.DataRoot))
	anchors, key := try.Pair(lifecycle.LoadServiceIdentity(config))
	runtimeAuthority, view := try.Pair(lifecycle.OpenRuntime(ctx, config, key))
	db := try.Value(openDatabase(config.DataRoot))
	retain := false
	defer func() {
		if !retain {
			_ = db.Close()
		}
	}()
	window := lifecycle.CachedRuntime(runtimeAuthority)
	dep := func(name string) string { return config.Dependencies[name] }
	siteConfig := serviceclient.NewSiteConfigClient(dep("site-config"), ModuleSlug, key)
	runtime := try.Value(qaruntime.NewRuntime(qaruntime.Runtime{
		DB: db, WriteWindow: window, SigningKey: key,
		SiteConfig:          siteConfig,
		Guard:               serviceclient.NewTrafficGuardClient(dep("traffic-guard"), ModuleSlug, key),
		Content:             serviceclient.NewContentClient(dep("content"), ModuleSlug, key),
		PublicSite:          serviceclient.NewPublicSiteClient(dep("public-site"), ModuleSlug, key),
		Knowledge:           serviceclient.NewKnowledgeClient(dep("knowledge"), ModuleSlug, key),
		Memory:              serviceclient.NewMemoryClient(dep("memory"), ModuleSlug, key),
		Localization:        serviceclient.NewLocalizationClient(dep("localization"), ModuleSlug, key),
		Agents:              serviceclient.NewAgentClient(dep("agent"), ModuleSlug, key),
		Models:              serviceclient.NewModelGatewayClient(dep("model-gateway"), ModuleSlug, key),
		Jobs:                serviceclient.NewJobsClient(dep("jobs"), ModuleSlug, key),
		AnswerContextTokens: 4096, PreflightContextTokens: 2048,
	}))
	// 站点基准语言以 site-config 为准：站点初始化前读不到就留空，用到它的问答接口报依赖暂不可用；读到后不再变化。
	var baseLanguage atomic.Value
	withBaseLanguage := func(c context.Context, op platform.OperationContext) qaruntime.Runtime {
		current := runtime
		if cached, ok := baseLanguage.Load().(string); ok {
			current.BaseLanguage = cached
			return current
		}
		raw, readErr := siteConfig.ReadSiteConfig(qaruntime.ServiceReadContext(c, op))
		var site struct {
			Config struct {
				BaseLanguage string `json:"baseLanguage"`
			} `json:"config"`
		}
		if readErr == nil {
			readErr = qaruntime.DecodeResponse(runtime, "SiteConfigReadSiteConfigResult", raw, &site)
		}
		if readErr == nil && site.Config.BaseLanguage != "" {
			baseLanguage.Store(site.Config.BaseLanguage)
			current.BaseLanguage = site.Config.BaseLanguage
		} else if os.Getenv("NW_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "站点基准语言暂不可读：%v\n", readErr)
		}
		return current
	}
	spec, err := gen.GetSwagger()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "本域内嵌接口规格不可读")
	identity := serviceclient.NewIdentityClient(dep("identity"), ModuleSlug, key)
	handler, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self: ModuleSlug, Anchors: anchors, Runtime: window, OpenedDataEpoch: view.DataEpoch,
		Authorize:      apivalidate.NewIdentityAuthorizer(identity),
		AllowedCallers: callers(spec),
		ServiceActorCallers: map[string][]string{
			"readPublicCapability": {"portal", "public-site", "site-config"}, "readCacheTranslationSource": {"localization"}, "listPublicSuggestions": {"portal", "public-site"},
		},
		MaintenanceOperations: map[string]bool{"getConversation": true, "readPublicCapability": true},
	}, transport.NewOperationHandlers(func(c context.Context) context.Context {
		// 本域私有存储的站点身份取自首个带真实站点的请求，之后不再变化。
		op, ok := platform.OperationContextFrom(c)
		if ok && op.Actor.SiteID != "" && op.Actor.SiteID != "system" {
			identityOnce.Do(func() { _ = ensureIdentity(c, db, op.Actor.SiteID, view.DataEpoch) })
		}
		if !ok {
			return qaruntime.WithRuntime(c, runtime)
		}
		return qaruntime.WithRuntime(c, withBaseLanguage(c, op))
	}))
	try.Check(err)
	paths := map[string][]string{}
	for path, item := range spec.Paths.Map() {
		for method := range item.Operations() {
			paths[path] = append(paths[path], method)
		}
	}
	application := NewApplication(config, anchors, runtimeAuthority, view.DataEpoch)
	// serviceOp 后台任务以本服务身份操作本站数据；还没有任何请求建立站点身份时返回 false。
	serviceOp := func(tick context.Context) (context.Context, platform.OperationContext, bool) {
		var site string
		if err := db.QueryRowContext(tick, `SELECT site_id FROM qa_identity WHERE singleton=1`).Scan(&site); err != nil {
			return nil, platform.OperationContext{}, false
		}
		deadline := time.Now().UTC().Add(30 * time.Second)
		id := platform.NewIdentifier()
		op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug, Deadline: deadline.Format(time.RFC3339Nano), DataEpoch: view.DataEpoch,
			Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: site, ExpiresAt: deadline.Format(time.RFC3339Nano), Grants: []string{}}}
		ctx := platform.WithOperationContext(tick, op)
		return qaruntime.WithRuntime(ctx, withBaseLanguage(ctx, op)), op, true
	}
	started := time.Now().UnixNano()
	interruptedHandled := false
	application.SetBackgroundTasks([]platform.BackgroundTask{{Name: "qa.outbox", Run: func(work context.Context) error {
		return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 1000, Runtime: window, Recover: func(tick context.Context) error {
			ctx, op, ok := serviceOp(tick)
			if !ok {
				return nil
			}
			_, err := events.PublishOutbox(ctx, op, events.PublishOutboxInput{Limit: 100})
			return err
		}})
	}}, {Name: "qa.housekeeping", Run: func(work context.Context) error {
		// 启动后先收尾上次进程中断的轮次，之后每分钟按保留期清理过期会话、诊断记录和已终止轮次的事件。
		return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 60000, Runtime: window, Recover: func(tick context.Context) error {
			ctx, op, ok := serviceOp(tick)
			if !ok {
				return nil
			}
			if !interruptedHandled {
				if err := turn.FailInterruptedTurns(ctx, op, started); err != nil {
					return err
				}
				interruptedHandled = true
			}
			_, err := qaruntime.PruneExpiredRecords(ctx, op, qaruntime.PruneExpiredRecordsInput{Now: time.Now(), Limit: 200})
			return err
		}})
	}}, {Name: "qa.suggestions", Run: func(work context.Context) error {
		// 每日推荐问题：到点出题，再逐个用只读 Agent 预先算好回答（后台任务费用类别）。
		var runner suggest.Runner
		return lifecycle.RunRecoveryLoop(work, platform.RecoveryLoopConfig{PollMillis: 60000, Runtime: window, Recover: func(tick context.Context) error {
			ctx, op, ok := serviceOp(tick)
			if !ok {
				return nil
			}
			op.CostClass = platform.CostClassBackground
			op.Deadline = time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339Nano)
			op.Actor.ExpiresAt = op.Deadline
			work, cancel := context.WithTimeout(platform.WithOperationContext(ctx, op), 5*time.Minute)
			defer cancel()
			return runner.Tick(work, op)
		}})
	}}})
	retain = true
	application.Mount(handler, paths, func() { _ = db.Close() })
	return application, nil
}

// callers 为规格里每个业务接口指定调用方：访客与后台操作都经 portal，其余服务接口固定到对应服务。
func callers(spec *openapi3.T) map[string][]string {
	special := map[string][]string{
		"readPublicCapability": {"portal", "public-site", "site-config"}, "readCacheTranslationSource": {"localization"}, "listPublicSuggestions": {"portal", "public-site"},
	}
	result := map[string][]string{}
	for _, item := range spec.Paths.Map() {
		for _, operation := range item.Operations() {
			id := strings.ToLower(operation.OperationID[:1]) + operation.OperationID[1:]
			if id == "health" || id == "ready" {
				continue
			}
			if who, ok := special[id]; ok {
				result[id] = who
			} else {
				result[id] = []string{"portal"}
			}
		}
	}
	return result
}

func openDatabase(dataRoot string) (*sql.DB, error) {
	db, err := platform.OpenSQLite(filepath.Join(dataRoot, "active", "qa.db"), platform.SQLiteOptions{})
	if err != nil {
		return nil, platform.NewError(platform.CodeInternal, false, "打开问答数据库失败")
	}
	db.SetMaxOpenConns(1)
	if err = db.Ping(); err != nil {
		_ = db.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "问答数据库不可用")
	}
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations(version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT)`); err != nil {
		_ = db.Close()
		return nil, platform.NewError(platform.CodeInternal, false, "建立迁移记录失败")
	}
	// 旧版本登记表没有时间列，只在新库创建完整表，旧库按现状补齐。
	var hasAppliedAt int
	if err = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('schema_migrations') WHERE name='applied_at'`).Scan(&hasAppliedAt); err != nil {
		_ = db.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "读取迁移记录失败")
	}
	if hasAppliedAt == 0 {
		if _, err = db.Exec(`ALTER TABLE schema_migrations ADD COLUMN applied_at TEXT`); err != nil {
			_ = db.Close()
			return nil, platform.NewError(platform.CodeInternal, false, "补齐迁移记录失败")
		}
	}
	all, err := migrations.All()
	if err != nil {
		_ = db.Close()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "问答迁移集不合法")
	}
	err = migration.Migrate(context.Background(), db, "问答", all)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := outbox.EnsureSchema(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// ensureIdentity 写入本域私有存储的站点/代次身份与默认策略（默认关闭公开问答）。
func ensureIdentity(ctx context.Context, db *sql.DB, siteID, epoch platform.Identifier) (caught error) {
	defer try.Return(&caught)
	policy, _ := json.Marshal(map[string]any{
		"version": 0, "enabled": false, "profileId": "unconfigured",
		"retrievalSpace":      map[string]any{"spaceId": platform.HashBytes([]byte("unconfigured")), "provider": "unconfigured", "modelVersion": "unconfigured", "dimensions": 1, "preprocessingVersion": "1"},
		"maximumOutputTokens": 4000, "maximumHistoryTokens": 2048, "maximumContextTokens": 16000, "maximumQuestionCharacters": 500, "maximumRetrievalRounds": 12, "maximumToolCalls": 48, "recordRetentionDays": 15,
		"compactionEnabled": true, "retainedRecentTokens": 15000, "contextReservePercent": 10})
	tx, err := db.BeginTx(ctx, nil)
	try.RejectIf(err != nil, platform.CodeInternal, false, "问答存储不可写")
	defer tx.Rollback()
	try.RejectIf(platform.Exec(ctx, tx, `INSERT INTO qa_identity(singleton,site_id,data_epoch) VALUES(1,?,?) ON CONFLICT(singleton) DO UPDATE SET data_epoch=excluded.data_epoch WHERE site_id=excluded.site_id`, siteID, epoch) != nil, platform.CodeInternal, false, "写入问答存储身份失败")
	try.RejectIf(platform.Exec(ctx, tx, `INSERT OR IGNORE INTO qa_policy(singleton,version,policy_json) VALUES(1,0,?)`, policy) != nil, platform.CodeInternal, false, "写入问答默认策略失败")
	return tx.Commit()
}
