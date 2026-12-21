package trafficguard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

// GuardRuntime 只由本域可信装配提供；预算key独立于可轮换的服务签名key。
// 预算key及前期别名必须覆盖30日ban过渡，不随业务数据快照替换。
type GuardRuntime struct {
	Store                 *PolicyStore
	Identity              platform.AuthorizationClient
	WriteWindow           platform.WriteWindowConfig
	AdmitBusiness         platform.WorkAdmission
	BindOutboxEventScope  func(context.Context, platform.OutboxRow) (context.Context, func(), error)
	Runtime               func(context.Context) (platform.RuntimeView, error)
	SigningKey, BudgetKey platform.SigningKey
	PreviousBudgetKeys    []platform.SigningKey
	Anchors               platform.TrustAnchors
	Turnstile             TurnstileConfig
}
type guardRuntimeKey struct{}
type guardTransactionKey struct{}
type guardAuthorizationKey struct{}
type guardAuthorizationMark struct {
	operationID, action string
}

func WithGuardRuntime(ctx context.Context, runtime GuardRuntime) context.Context {
	return context.WithValue(WithPolicyStore(ctx, runtime.Store), guardRuntimeKey{}, runtime)
}

type guardTransaction struct {
	runtime GuardRuntime
	store   *PolicyStore
	tx      *sql.Tx
	ctx     context.Context
	op      platform.OperationContext
	site    string
	now     time.Time
	owned   bool
	cancel  context.CancelFunc
}

// beginGuardTransaction 在任何本地锁之前建立当前写窗口；组合准入复用同一事务。
func beginGuardTransaction(ctx context.Context, op platform.OperationContext, write bool) (_ *guardTransaction, caught error) {
	defer try.Return(&caught)
	if existing, ok := ctx.Value(guardTransactionKey{}).(*guardTransaction); ok {
		nested := *existing
		nested.owned = false
		return &nested, nil
	}
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.Store == nil, platform.CodeDependencyUnavailable, true, "风控运行依赖未装配")
	try.RejectIf(op.Actor.SiteID == "", platform.CodeForbidden, false, "可信站点上下文缺失")
	work := ctx
	cancel := context.CancelFunc(func() {})
	if write {
		try.RejectIf(runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "风控写窗口未装配")
		var view platform.RuntimeView
		var err error
		work, view, cancel, err = lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow)
		try.Check(err)
		if view.DataEpoch != op.DataEpoch {
			cancel()
			return nil, platform.NewError(platform.CodeVersionMismatch, false, "风控写入代次已变化")
		}
	}
	store := runtime.Store
	store.mu.RLock()
	if store.db == nil || !store.JournalRecovered {
		store.mu.RUnlock()
		cancel()
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "风控私有库尚未恢复")
	}
	if store.openedDataEpoch != op.DataEpoch {
		store.mu.RUnlock()
		cancel()
		return nil, platform.NewError(platform.CodeVersionMismatch, false, "风控打开代次已变化")
	}
	tx, err := store.db.BeginTx(work, nil)
	if err != nil {
		store.mu.RUnlock()
		cancel()
		return nil, loginDBError()
	}
	transaction := &guardTransaction{runtime: runtime, store: store, tx: tx, ctx: work, op: op, site: op.Actor.SiteID, now: time.Now().UTC(), owned: true, cancel: cancel}
	transaction.ctx = context.WithValue(work, guardTransactionKey{}, transaction)
	return transaction, nil
}
func (t *guardTransaction) close() {
	if t.owned {
		_ = t.tx.Rollback()
		t.store.mu.RUnlock()
		t.cancel()
	}
}
func (t *guardTransaction) commit() error {
	if !t.owned {
		return nil
	}
	if err := t.tx.Commit(); err != nil {
		return loginDBError()
	}
	return nil
}

func authorizeGuardManagement(ctx context.Context, op platform.OperationContext, action string) (caught error) {
	defer try.Return(&caught)
	if checked, ok := ctx.Value(guardAuthorizationKey{}).(guardAuthorizationMark); ok && checked.operationID == op.OperationID && checked.action == action {
		return nil
	}
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.Identity == nil, platform.CodeDependencyUnavailable, true, "风控即时授权客户端未装配")
	try.RejectIf(op.Actor.Kind != "admin" || op.Actor.SessionID == "", platform.CodeForbidden, false, "需要当前后台管理权限")
	return apivalidate.NewIdentityAuthorizer(runtime.Identity)(ctx, op, "guard.manage", "traffic-guard:"+action)
}

func readGuardReceipt(t *guardTransaction, kind string, input any, result any) (_ bool, caught error) {
	defer try.Return(&caught)
	account := ""
	if t.op.Actor.Kind == "admin" {
		account = t.op.Actor.SubjectID
	}
	canonical, err := platform.CanonicalJSON(map[string]any{"account": account, "input": input})
	try.RejectIf(err != nil, platform.CodeValidation, false, "风控操作输入无法编码")
	var digest string
	var raw []byte
	err = t.tx.QueryRowContext(t.ctx, `SELECT input_hash,result_json FROM guard_operation_receipts WHERE site_id=? AND data_epoch=? AND caller=? AND operation_kind=? AND operation_id=?`, t.site, t.op.DataEpoch, t.op.CallerService, kind, t.op.OperationID).Scan(&digest, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	try.Replace(err, loginDBError)
	try.RejectIf(digest != platform.HashBytes(canonical), platform.CodeConflict, false, "同操作已绑定其他风控输入")
	try.RejectIf(json.Unmarshal(raw, result) != nil, platform.CodeIntegrityError, false, "风控原回执损坏")
	return true, nil
}
func saveGuardReceipt(t *guardTransaction, kind string, input any, result any) (caught error) {
	defer try.Return(&caught)
	account := ""
	if t.op.Actor.Kind == "admin" {
		account = t.op.Actor.SubjectID
	}
	canonical, err := platform.CanonicalJSON(map[string]any{"account": account, "input": input})
	try.RejectIf(err != nil, platform.CodeValidation, false, "风控操作输入无法编码")
	raw, err := json.Marshal(result)
	try.RejectIf(err != nil, platform.CodeInternal, false, "风控回执无法编码")
	try.Replace(platform.Exec(t.ctx, t.tx, `INSERT INTO guard_operation_receipts(site_id,data_epoch,caller,operation_kind,operation_id,input_hash,result_json,created_at_ns) VALUES(?,?,?,?,?,?,?,?)`, t.site, t.op.DataEpoch, t.op.CallerService, kind, t.op.OperationID, platform.HashBytes(canonical), raw, t.now.UnixNano()), loginDBError)
	return nil
}
func enqueueGuardEvent(t *guardTransaction, eventType, subject string, revision int64, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "风控事件无法编码")
	}
	return outbox.EnqueueEvent(t.tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: eventType, EventVersion: 1, Producer: "traffic-guard", SubjectID: subject, Revision: revision, OccurredAt: t.now.Format(time.RFC3339Nano), DataEpoch: t.op.DataEpoch, Payload: raw})
}
func readGuardPolicy(t *guardTransaction) (_ GuardPolicy, _ int64, caught error) {
	defer try.Return(&caught)
	var raw []byte
	var revision int64
	var epoch string
	err := t.tx.QueryRowContext(t.ctx, `SELECT policy_json,revision,data_epoch FROM guard_policy WHERE site_id=?`, t.site).Scan(&raw, &revision, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		// 站长还没在后台保存过策略时按默认值执行（修订号 0），与后台防滥用页显示的默认值一致。
		return defaultGuardPolicy(), 0, nil
	}
	try.Replace(err, loginDBError)
	try.RejectIf(epoch != t.op.DataEpoch, platform.CodeVersionMismatch, false, "风控策略代次不一致")
	var policy GuardPolicy
	try.RejectIf(json.Unmarshal(raw, &policy) != nil, platform.CodeIntegrityError, false, "风控策略损坏")
	if policy.QaPerNetworkPerMinute == nil {
		rate := 600
		policy.QaPerNetworkPerMinute = &rate
	}
	return policy, revision, nil
}

// defaultGuardPolicy 是未保存策略时的默认值。
func defaultGuardPolicy() GuardPolicy {
	network := 60
	return GuardPolicy{QaPerSubjectPerMinute: 30, QaBurst: 5, QaPerSitePerMinute: 600, QaSubjectConcurrency: 1, QaSiteConcurrency: 30, ChallengeEnabled: true, QaPerNetworkPerMinute: &network}
}
