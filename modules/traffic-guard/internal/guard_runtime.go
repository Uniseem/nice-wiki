package trafficguard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/traffic-guard/internal/gen"
)

// GuardRuntime 只由本域可信装配提供；预算key独立于可轮换的服务签名key。
// 预算key及前期别名必须覆盖30日ban过渡，不随业务数据快照替换。
type GuardRuntime struct {
	Store                 *PolicyStore
	Identity              platform.AuthorizationClient
	WriteWindow           platform.WriteWindowConfig
	Runtime               func(context.Context) (platform.RuntimeView, error)
	SigningKey            platform.SigningKey
	BudgetKey             platform.SigningKey
	PreviousBudgetKeys    []platform.SigningKey
	Anchors               platform.TrustAnchors
	ValidateIdentityEvent func(json.RawMessage) error
	Turnstile             TurnstileConfig
	Jobs                  *gen.JobsClient
}
type guardRuntimeKey struct{}
type guardTransactionKey struct{}
type guardAuthorizationKey struct{}
type guardAuthorizationMark struct {
	operationID string
	action      string
}

func WithGuardRuntime(ctx context.Context, runtime GuardRuntime) context.Context {
	return context.WithValue(WithPolicyStore(ctx, runtime.Store), guardRuntimeKey{}, runtime)
}

type guardTransaction struct {
	runtime GuardRuntime
	store   *PolicyStore
	tx      *sql.Tx
	ctx     context.Context
	op      OperationContext
	site    string
	now     time.Time
	owned   bool
	cancel  context.CancelFunc
}

// beginGuardTransaction 在任何本地锁之前建立当前写窗口；组合准入复用同一事务。
func beginGuardTransaction(ctx context.Context, op OperationContext, write bool) (_ *guardTransaction, caught error) {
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

func authorizeGuardManagement(ctx context.Context, op OperationContext, action string) (caught error) {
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
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_operation_receipts(site_id,data_epoch,caller,operation_kind,operation_id,input_hash,result_json,created_at_ns) VALUES(?,?,?,?,?,?,?,?)`, t.site, t.op.DataEpoch, t.op.CallerService, kind, t.op.OperationID, platform.HashBytes(canonical), raw, t.now.UnixNano())
	try.Replace(err, loginDBError)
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
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "当前站点尚未保存风控策略")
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

type ConsumeIdentityEventInput struct{ Event platform.EventEnvelope }
type ConsumeIdentityEventResult struct{ Accepted bool }

// ConsumeIdentityEvent 只存撤销通知的最大修订；管理写入仍即时查询identity权威。
func ConsumeIdentityEvent(ctx context.Context, op OperationContext, in ConsumeIdentityEventInput) (_ ConsumeIdentityEventResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "traffic-guard" || in.Event.Producer != "identity" || in.Event.EventType != "identity.authorization.changed" || in.Event.EventVersion != 1, platform.CodeForbidden, false, "身份通知来源或版本不符")
	try.RejectIf(in.Event.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "身份通知代次不一致")
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.ValidateIdentityEvent == nil, platform.CodeDependencyUnavailable, true, "身份通知载荷校验未装配")
	try.Check(runtime.ValidateIdentityEvent(in.Event.Payload))
	var payload struct {
		AccountID          string `json:"accountId"`
		SiteID             string `json:"siteId"`
		PermissionRevision int64  `json:"permissionRevision"`
	}
	try.RejectIf(json.Unmarshal(in.Event.Payload, &payload) != nil, platform.CodeValidation, false, "身份通知不可读")
	try.RejectIf(payload.SiteID != op.Actor.SiteID || payload.AccountID != in.Event.SubjectID || payload.PermissionRevision != in.Event.Revision, platform.CodeValidation, false, "身份通知主题或修订不一致")
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	claimed, err := inbox.ClaimInboxBeforeWrite(ctx, t.tx, in.Event, t.commit)
	try.Check(err)
	if claimed {
		_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_identity_revisions(site_id,data_epoch,account_id,permission_revision) VALUES(?,?,?,?)
   ON CONFLICT(site_id,data_epoch,account_id) DO UPDATE SET permission_revision=MAX(guard_identity_revisions.permission_revision,excluded.permission_revision)`, t.site, op.DataEpoch, payload.AccountID, payload.PermissionRevision)
		try.Replace(err, loginDBError)
	}
	err = t.commit()
	try.Check(err)
	return ConsumeIdentityEventResult{Accepted: true}, nil
}

type PublishGuardEventsInput struct {
	BatchSize int
	NowMs     int64
}
type PublishGuardEventsResult struct{ PublishedCount int64 }

// PublishGuardEvents 只装配本域参数；领取、重试、确认、代次隔离由公共relay拥有。
func PublishGuardEvents(ctx context.Context, op OperationContext, in PublishGuardEventsInput) (_ PublishGuardEventsResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.Store == nil || runtime.Jobs == nil || runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "风控事件转发依赖未装配")
	try.RejectIf(op.CallerService != "traffic-guard", platform.CodeForbidden, false, "仅本域后台可转发风控事件")
	store := runtime.Store
	store.mu.RLock()
	defer store.mu.RUnlock()
	try.RejectIf(store.db == nil || !store.JournalRecovered, platform.CodeDependencyUnavailable, true, "风控事件库尚未恢复")
	try.RejectIf(store.openedDataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "风控事件打开代次已变化")
	config := platform.RelayConfig{BatchLimit: in.BatchSize, PollMillis: 1000, Runtime: func(work context.Context) (_ platform.RuntimeView, caught error) {
		defer try.Return(&caught)
		view := try.Value(runtime.WriteWindow(work))
		try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "风控事件运行代次已变化")
		return view, nil
	}}
	result := try.Value(outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(store.db), outbox.NewEventPublisher(runtime.Jobs), config))
	return PublishGuardEventsResult{PublishedCount: result.Relayed}, nil
}
