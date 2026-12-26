// Package identity 提供身份域的受信私有仓库上下文。
package identity

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/audit"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
)

// ReadRegistrationStateInput 是决定后台显示首次注册或登录的输入。
type ReadRegistrationStateInput struct{}

// ReadRegistrationStateResult 是注册状态的脱敏快照。
type ReadRegistrationStateResult struct {
	RegistrationOpen bool                 `json:"registrationOpen"`
	Initialized      bool                 `json:"initialized"`
	SiteID           *platform.Identifier `json:"siteId"`
}

// RegisterFirstSuperadminInput 是首个注册账户输入。
type RegisterFirstSuperadminInput struct {
	AccountName          AccountName `json:"accountName"`
	Password             Password    `json:"password"`
	PasswordConfirmation Password    `json:"passwordConfirmation"`
}

// SessionTokens 是注册结果需要返回给 cookie adapter 的敏感会话结果。
// 由 IssueSessionTokens 签发，敏感字段不进入普通回执、日志或前端状态。
type SessionTokens struct {
	SessionID          platform.Identifier  `json:"sessionId"`
	AccessToken        string               `json:"accessToken"`
	RefreshToken       string               `json:"refreshToken"`
	CSRFToken          string               `json:"csrfToken"`
	Auth               platform.AuthContext `json:"auth"`
	MustChangePassword bool                 `json:"mustChangePassword"`
	ExpiresAt          platform.Timestamp   `json:"expiresAt"`
}

// RegisterFirstSuperadminResult 是首个注册账户结果。
type RegisterFirstSuperadminResult struct {
	Account   Account       `json:"account"`
	Tokens    SessionTokens `json:"tokens"`
	NextRoute string        `json:"nextRoute"`
}

// InitializationStatus 是 site-config 读取的最小可信边界。
type InitializationStatus struct {
	Initialized bool
	SiteID      *platform.Identifier
}

// RegistrationRuntime 由装配层注入 site-config 的初始化状态读取；不把
// 未知状态转换为允许注册。
type RegistrationRuntime interface {
	ReadInitializationStatus(context.Context, platform.OperationContext) (InitializationStatus, error)
}

type registrationRuntimeContextKey struct{}

// WithRegistrationRuntime 注入 site-config 初始化状态读取边界。
func WithRegistrationRuntime(ctx context.Context, runtime RegistrationRuntime) context.Context {
	return context.WithValue(ctx, registrationRuntimeContextKey{}, runtime)
}

func registrationRuntimeFromContext(ctx context.Context) RegistrationRuntime {
	runtime, _ := ctx.Value(registrationRuntimeContextKey{}).(RegistrationRuntime)
	return runtime
}

// ReadRegistrationState 读取唯一超管索引与 site-config 初始化状态。
// 注册开关只由账户权威决定；初始化状态不会在已有账户后重开注册。
func ReadRegistrationState(ctx context.Context, op platform.OperationContext, input ReadRegistrationStateInput) (_ ReadRegistrationStateResult, caught error) {
	defer try.Return(&caught)
	_ = input
	try.Check(validateIdentityOperation(ctx, op))
	store, ok := identityStoreFromContext(ctx)
	runtime := registrationRuntimeFromContext(ctx)
	try.RejectIf(!ok || runtime == nil, platform.CodeDependencyUnavailable, true, "身份注册依赖尚未装配")
	initialization, err := runtime.ReadInitializationStatus(ctx, op)
	try.Map(err, mapRegistrationDependencyError)

	var accountCount int
	try.RejectIf(store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&accountCount) != nil, platform.CodeDependencyUnavailable, true, "账户权威表不可读")
	result := ReadRegistrationStateResult{
		RegistrationOpen: accountCount == 0,
		Initialized:      initialization.Initialized,
	}
	if accountCount == 0 {
		_, claimed := try.Pair(readBootstrapClaim(ctx, store.control))
		result.RegistrationOpen = !claimed
		return result, nil
	}
	var siteID string
	var superadminCount int
	try.RejectIf(store.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(site_id), '') FROM accounts WHERE is_superadmin = 1`).Scan(&superadminCount, &siteID) != nil, platform.CodeDependencyUnavailable, true, "超管索引不可读")
	try.RejectIf(superadminCount != 1 || !platform.ValidIdentifier(siteID), platform.CodeIntegrityError, false, "唯一超管索引不一致")
	result.SiteID = &siteID
	return result, nil
}

// RegisterFirstSuperadmin 先持久control不可逆决定，再提交active唯一超管与会话。
// 跨库以安全回执及控制决定恢复，不把cookie明文放入普通回执。
func RegisterFirstSuperadmin(ctx context.Context, op platform.OperationContext, input RegisterFirstSuperadminInput) (_ RegisterFirstSuperadminResult, caught error) {
	defer try.Return(&caught)
	ctx, op, err := anonymousIdentityOperation(ctx, op)
	try.Check(err)
	normalized := try.Value(NormalizeAccountName(NormalizeAccountNameInput{AccountName: input.AccountName}))
	try.RejectIf(subtle.ConstantTimeCompare([]byte(input.Password), []byte(input.PasswordConfirmation)) != 1, platform.CodeValidation, false, "两次口令不一致")
	attempt := try.Value(beginIdentityLogin(ctx, op, normalized.Normalized, "bootstrap", "", ""))
	outcomeSent := false
	defer func() {
		if !outcomeSent {
			_ = finishIdentityLogin(ctx, op, attempt, "aborted")
		}
	}()
	store, ok := identityStoreFromContext(ctx)
	runtime := registrationRuntimeFromContext(ctx)
	try.RejectIf(!ok || runtime == nil, platform.CodeDependencyUnavailable, true, "注册依赖尚未装配")
	digest, keyID := try.Pair(privateIdentityDigest(ctx, op, "registerFirstSuperadmin", input))
	initialized := try.Value(runtime.ReadInitializationStatus(ctx, op))
	try.RejectIf(initialized.Initialized || initialized.SiteID != nil, platform.CodeConflict, false, "站点已有初始化身份，不能重新注册")
	hashed := try.Value(HashPassword(ctx, op, HashPasswordInput{Password: input.Password}))
	try.Check(outbox.EnsureSchema(ctx, store.db))
	store.accountMu.Lock()
	defer store.accountMu.Unlock()
	claim := try.Value(reserveBootstrap(ctx, op, store, digest, keyID))
	tx, err := store.db.BeginTx(ctx, nil)
	try.Replace(err, identityDBError)
	defer tx.Rollback()
	try.Check(store.verifyAdmin(ctx, tx))
	var receipt sensitiveOperationReceipt
	if found := try.Value(readIdentityReceipt(ctx, op, tx, digest, keyID, &receipt)); found {
		tx.Rollback()
		try.Check(markBootstrapCommitted(ctx, store, claim))
		outcomeSent = true
		return RegisterFirstSuperadminResult{}, sensitiveReplayError()
	}
	try.RejectIf(claim.State == "committed", platform.CodeConflict, false, "站点已完成首次注册，禁止重开")
	var count int
	try.Replace(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&count), identityDBError)
	try.RejectIf(count != 0, platform.CodeConflict, false, "首次注册已关闭")
	account := Account{AccountID: claim.AccountID, SiteID: claim.SiteID, AccountName: normalized.Normalized, IsSuperadmin: true,
		Permissions: selectedPermissionNames(nil), Status: AccountStatusActive, Revision: 1, PermissionRevision: 1,
		CreatedAt: claim.ClaimedAt, UpdatedAt: platform.Now()}
	try.Check(insertAccount(ctx, tx, account, hashed.EncodedHash))
	session, auth := try.Pair(insertSession(ctx, tx, account, 1, ""))
	inner := WithIdentityTransaction(ctx, tx)
	issued := try.Value(IssueSessionTokens(inner, op, IssueSessionTokensInput{Session: session, Auth: auth}))
	eventOp := op
	eventOp.Actor = platform.AuthContext{Kind: "service", SubjectID: account.AccountID, SiteID: account.SiteID}
	try.Value(PublishIdentityEvent(inner, eventOp, PublishIdentityEventInput{EventID: platform.NewIdentifier(), Event: IdentityChanged{
		AccountID: account.AccountID, SiteID: account.SiteID, PermissionRevision: 1, CredentialRevision: 1, Reason: "permissions", OccurredAt: account.UpdatedAt}}))
	receipt = sensitiveOperationReceipt{AccountID: account.AccountID, SessionID: session.SessionID, CredentialRevision: 1}
	try.Check(saveIdentityReceipt(ctx, op, tx, digest, keyID, receipt))
	outcomeSent = true
	try.Check(finishIdentityLogin(ctx, op, attempt, "authenticated"))
	try.Check(store.commitCredential(ctx, tx, true))
	try.Check(markBootstrapCommitted(ctx, store, claim))
	audit.RecordAdminAction("identity", op, account.SiteID, account.AccountID, "registerFirstSuperadmin", account.AccountID)
	return RegisterFirstSuperadminResult{Account: account, Tokens: issued.Tokens, NextRoute: "/admin/setup"}, nil
}

func validateIdentityOperation(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "操作上下文缺失")
	if err := ctx.Err(); err != nil {
		try.RejectIf(err == context.DeadlineExceeded, platform.CodeDeadlineExceeded, true, "操作期限已到")
		return platform.NewError(platform.CodeCancelled, true, "操作已取消")
	}
	try.RejectIf(op.DataEpoch == "", platform.CodeValidation, false, "数据代次缺失")
	try.RejectIf(op.Deadline == "", platform.CodeValidation, false, "操作期限缺失")
	deadline := try.Value(platform.ParseTimestamp(op.Deadline))
	try.RejectIf(!deadline.After(time.Now().UTC()), platform.CodeDeadlineExceeded, true, "操作期限已到")
	return nil
}

func mapRegistrationDependencyError(err error) error {
	if err == nil {
		return platform.NewError(platform.CodeDependencyUnavailable, true, "注册状态依赖不可用")
	}
	if problem, ok := err.(*platform.Error); ok {
		return problem
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "注册状态依赖不可用")
}

type bootstrapClaim struct {
	OperationID       string
	CallerService     string
	ActorID           string
	ActorSiteID       string
	RequestDigest     string
	DigestKeyID       string
	DataEpoch         string
	AccountID, SiteID string
	ClaimedAt, State  string
}

func readBootstrapClaim(ctx context.Context, control *sql.DB) (bootstrapClaim, bool, error) {
	var claim bootstrapClaim
	err := control.QueryRowContext(ctx, `SELECT operation_id,caller_service,actor_id,actor_site_id,request_digest,digest_key_id,
        data_epoch,account_id,site_id,claimed_at,state FROM bootstrap_claim WHERE singleton=1`).
		Scan(&claim.OperationID, &claim.CallerService, &claim.ActorID, &claim.ActorSiteID, &claim.RequestDigest, &claim.DigestKeyID,
			&claim.DataEpoch, &claim.AccountID, &claim.SiteID, &claim.ClaimedAt, &claim.State)
	if errors.Is(err, sql.ErrNoRows) {
		return bootstrapClaim{}, false, nil
	}
	if err != nil {
		return bootstrapClaim{}, false, identityDBError()
	}
	return claim, true, nil
}

func reserveBootstrap(ctx context.Context, op platform.OperationContext, store *Store, digest, keyID string) (_ bootstrapClaim, caught error) {
	defer try.Return(&caught)
	claim, found := try.Pair(readBootstrapClaim(ctx, store.control))
	if found {
		try.RejectIf(claim.OperationID != op.OperationID || claim.CallerService != op.CallerService || claim.RequestDigest != digest ||
			claim.DigestKeyID != keyID || claim.DataEpoch != op.DataEpoch || claim.ActorID != op.Actor.SubjectID || claim.ActorSiteID != op.Actor.SiteID, platform.CodeConflict, false, "首次注册已由另一不可逆决定保留")
		return claim, nil
	}
	claim = bootstrapClaim{OperationID: op.OperationID, CallerService: op.CallerService, ActorID: op.Actor.SubjectID, ActorSiteID: op.Actor.SiteID,
		RequestDigest: digest, DigestKeyID: keyID, DataEpoch: op.DataEpoch, AccountID: platform.NewIdentifier(), SiteID: platform.NewIdentifier(), ClaimedAt: platform.Now(), State: "reserved"}
	try.Replace(platform.Exec(ctx, store.control, `INSERT INTO bootstrap_claim(singleton,schema_version,operation_id,caller_service,actor_id,actor_site_id,
        request_digest,digest_key_id,data_epoch,account_id,site_id,claimed_at,state) VALUES(1,1,?,?,?,?,?,?,?,?,?,?,?)`,
		claim.OperationID, claim.CallerService, claim.ActorID, claim.ActorSiteID, claim.RequestDigest, claim.DigestKeyID, claim.DataEpoch,
		claim.AccountID, claim.SiteID, claim.ClaimedAt, claim.State), identityDBError)
	return claim, nil
}

func markBootstrapCommitted(ctx context.Context, store *Store, claim bootstrapClaim) error {
	changed, err := store.control.ExecContext(ctx, `UPDATE bootstrap_claim SET state='committed' WHERE singleton=1 AND operation_id=?
        AND request_digest=? AND digest_key_id=? AND data_epoch=?`, claim.OperationID, claim.RequestDigest, claim.DigestKeyID, claim.DataEpoch)
	if err != nil {
		return identityDBError()
	}
	if count, err := changed.RowsAffected(); err != nil || count != 1 {
		return platform.NewError(platform.CodeIntegrityError, false, "首次注册控制决定不一致")
	}
	return nil
}

func recoverBootstrapClaim(store *Store) (caught error) {
	defer try.Return(&caught)
	ctx := context.Background()
	claim, found, err := readBootstrapClaim(ctx, store.control)
	if err != nil || !found {
		return err
	}
	var accountID, siteID string
	err = store.db.QueryRow(`SELECT account_id,site_id FROM accounts WHERE is_superadmin=1`).Scan(&accountID, &siteID)
	if errors.Is(err, sql.ErrNoRows) {
		try.RejectIf(claim.State == "committed", platform.CodeIntegrityError, false, "已注册控制决定缺少活动超管，禁止重开注册")
		return nil
	}
	try.Replace(err, identityDBError)
	try.RejectIf(accountID != claim.AccountID || siteID != claim.SiteID, platform.CodeIntegrityError, false, "活动超管与不可逆控制身份不一致")
	if claim.State == "committed" {
		return nil
	}
	var digest, keyID, resultHash, state string
	var raw sql.NullString
	try.RejectIf(store.db.QueryRow(`SELECT input_digest,digest_key_id,result_hash,state,result_json FROM operation_receipts WHERE site_id=? AND actor_id=? AND operation_id=?`,
		claim.ActorSiteID, claim.ActorID, claim.OperationID).Scan(&digest, &keyID, &resultHash, &state, &raw) != nil, platform.CodeIntegrityError, false, "注册活动提交缺少安全回执")
	var receipt sensitiveOperationReceipt
	try.RejectIf(digest != claim.RequestDigest || keyID != claim.DigestKeyID || state != "committed" || !raw.Valid ||
		platform.HashBytes([]byte(raw.String)) != resultHash || json.Unmarshal([]byte(raw.String), &receipt) != nil || receipt.AccountID != claim.AccountID, platform.CodeIntegrityError, false, "注册安全回执与控制决定不一致")
	return markBootstrapCommitted(ctx, store, claim)
}

// RegistrationClient 读取site-config的安全初始化阶段；未知状态不转成未初始化。
type RegistrationClient struct {
	Client *serviceclient.SiteConfigClient
}

func (runtime RegistrationClient) ReadInitializationStatus(ctx context.Context, op platform.OperationContext) (_ InitializationStatus, caught error) {
	defer try.Return(&caught)
	try.RejectIf(runtime.Client == nil, platform.CodeDependencyUnavailable, true, "初始化客户端尚未装配")
	raw := try.Value(runtime.Client.ReadInitializationStatus(platform.WithOperationContext(ctx, op)))
	var response struct {
		Initialized  *bool           `json:"initialized"`
		State        json.RawMessage `json:"state"`
		Coordination *struct {
			SiteID *string `json:"siteId"`
		} `json:"coordination"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || response.Initialized == nil || len(response.State) == 0 || response.Coordination == nil, platform.CodeDependencyUnavailable, true, "初始化权威响应不完整")
	var phase struct {
		Phase string `json:"phase"`
	}
	try.RejectIf(json.Unmarshal(response.State, &phase) != nil, platform.CodeDependencyUnavailable, true, "初始化阶段响应不可用")
	switch phase.Phase {
	case "uninitialized", "preparing", "config_committed", "completed", "aborting", "aborted", "blocked":
	default:
		return InitializationStatus{}, platform.NewError(platform.CodeDependencyUnavailable, true, "初始化阶段未知")
	}
	try.RejectIf(response.Coordination.SiteID != nil && !platform.ValidIdentifier(*response.Coordination.SiteID), platform.CodeIntegrityError, false, "站点身份响应无效")
	try.RejectIf(*response.Initialized && response.Coordination.SiteID == nil, platform.CodeIntegrityError, false, "已初始化站点缺少身份归属")
	return InitializationStatus{Initialized: *response.Initialized, SiteID: response.Coordination.SiteID}, nil
}

// identityStoreContextKey 只供本域启动装配把受信私有存储交给业务函数。
type identityStoreContextKey struct{}

// WithIdentityStore 将本域私有存储放入受信调用上下文；不会把句柄编码到网络请求。
func WithIdentityStore(ctx context.Context, store *Store) context.Context {
	return context.WithValue(ctx, identityStoreContextKey{}, store)
}

func identityStoreFromContext(ctx context.Context) (*Store, bool) {
	store, ok := ctx.Value(identityStoreContextKey{}).(*Store)
	return store, ok && store != nil
}

// checkIdentityRepositoryContext 校验所有私有事务函数的取消、期限和数据代次。
func checkIdentityRepositoryContext(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "身份操作上下文为空")
	select {
	case <-ctx.Done():
		try.RejectIf(errors.Is(ctx.Err(), context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "身份操作已超过期限")
		return platform.NewError(platform.CodeCancelled, true, "身份操作已取消")
	default:
	}
	try.RejectIf(!platform.ValidIdentifier(op.OperationID) || !platform.ValidIdentifier(op.DataEpoch), platform.CodeDependencyUnavailable, true, "身份操作缺少可信代次或操作标识")
	try.RejectIf(op.Deadline == "", platform.CodeDependencyUnavailable, true, "身份操作缺少期限")
	deadline, err := platform.ParseTimestamp(op.Deadline)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "身份操作期限不可用")
	try.RejectIf(!time.Now().UTC().Before(deadline), platform.CodeDeadlineExceeded, true, "身份操作已超过期限")
	return nil
}

const identityAuthorizationChangedEvent = "identity.authorization.changed"

// RelayOutboxInput 是持续转发循环的单批参数。
type RelayOutboxInput struct {
	BatchLimit int `json:"batchLimit"`
}

// RelayOutboxResult 只在转发循环因进程上下文取消而安全退出时返回。
type RelayOutboxResult struct {
	Relayed     int64 `json:"relayed"`
	Pending     int64 `json:"pending"`
	Quarantined int64 `json:"quarantined"`
}

type relayRuntimeContextKey struct{}

type relayRuntime struct {
	store      platform.OutboxStore
	publisher  platform.EventPublisher
	admission  *lifecycle.Admission
	siteConfig platform.SiteConfigClient
}

// WithRelayRuntime 由本域启动装配注入真实存储、jobs客户端、运行权威和快照
// scope。这里只保存进程内句柄，不允许网络输入提供这些依赖。
func WithRelayRuntime(ctx context.Context, store *Store, publisher platform.EventPublisher, admission *lifecycle.Admission, siteConfig platform.SiteConfigClient) context.Context {
	var outboxStore platform.OutboxStore
	if store != nil && store.db != nil {
		outboxStore = outbox.NewStore(store.db)
	}
	return context.WithValue(ctx, relayRuntimeContextKey{}, relayRuntime{
		store: outboxStore, publisher: publisher, admission: admission, siteConfig: siteConfig,
	})
}

func relayRuntimeFromContext(ctx context.Context) (relayRuntime, bool) {
	runtime, ok := ctx.Value(relayRuntimeContextKey{}).(relayRuntime)
	return runtime, ok && runtime.store != nil && runtime.publisher != nil && runtime.admission != nil && runtime.siteConfig != nil
}

// IdentityChanged 是身份撤销事件载荷；不包含口令、IP或正文。
type IdentityChanged struct {
	AccountID          platform.Identifier `json:"accountId"`
	SiteID             platform.Identifier `json:"siteId"`
	PermissionRevision platform.Revision   `json:"permissionRevision"`
	CredentialRevision platform.Revision   `json:"credentialRevision"`
	Reason             string              `json:"reason"`
	OccurredAt         platform.Timestamp  `json:"occurredAt"`
}

// PublishIdentityEventInput 是身份撤销事件登记参数。
type PublishIdentityEventInput struct {
	Event   IdentityChanged     `json:"event"`
	EventID platform.Identifier `json:"eventId"`
}

// PublishIdentityEventResult 表示事件已在本域事务中排队。
type PublishIdentityEventResult struct {
	Queued bool `json:"queued"`
}

type identityTransactionContextKey struct{}

// WithIdentityTransaction 允许业务提交事务把事件登记与自身写入保持原子。
// 事务所有权仍归调用方；PublishIdentityEvent 不会提交或回滚外部事务。
func WithIdentityTransaction(ctx context.Context, tx *sql.Tx) context.Context {
	return context.WithValue(ctx, identityTransactionContextKey{}, tx)
}

func identityTransactionFromContext(ctx context.Context) (*sql.Tx, bool) {
	tx, ok := ctx.Value(identityTransactionContextKey{}).(*sql.Tx)
	return tx, ok && tx != nil
}

// PublishIdentityEvent 在身份业务事务内登记唯一事件和幂等回执。
// 提交后的投递由 RelayOutbox 经 jobs 完成，本函数不直接调用 jobs。
func PublishIdentityEvent(ctx context.Context, op platform.OperationContext, input PublishIdentityEventInput) (_ PublishIdentityEventResult, caught error) {
	defer try.Return(&caught)
	try.Check(checkIdentityRepositoryContext(ctx, op))
	try.Check(validateIdentityChanged(input, op))

	var (
		tx          *sql.Tx
		ownedTx     bool
		store       *Store
		requestHash = platform.HashBytes(mustJSON(input))
		resultHash  = platform.HashBytes([]byte(`{"queued":true}`))
	)
	if externalTx, ok := identityTransactionFromContext(ctx); ok {
		tx = externalTx
	} else {
		var ok bool
		store, ok = identityStoreFromContext(ctx)
		try.RejectIf(!ok || store.db == nil, platform.CodeDependencyUnavailable, true, "身份私有存储尚未装配")
		try.RejectIf(outbox.EnsureSchema(ctx, store.db) != nil, platform.CodeDependencyUnavailable, true, "身份事件outbox不可用")
		var err error
		tx, err = store.db.BeginTx(ctx, nil)
		try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "身份事件事务不可用")
		ownedTx = true
	}
	if ownedTx {
		defer func() { _ = tx.Rollback() }()
	}

	// 外部业务事务拥有请求摘要和完整结果回执，本函数只追加事件。
	// 自有事务仍维持事件登记操作本身的幂等回执。
	var existingDigest, state string
	var err error
	if ownedTx {
		err = tx.QueryRowContext(ctx, `
		SELECT input_digest, state
		FROM operation_receipts
		WHERE site_id = ? AND actor_id = ? AND operation_id = ?`,
			op.Actor.SiteID, op.Actor.SubjectID, op.OperationID,
		).Scan(&existingDigest, &state)
		switch {
		case err == nil:
			try.RejectIf(existingDigest != requestHash, platform.CodeConflict, false, "幂等操作摘要不一致")
			try.RejectIf(state != "committed", platform.CodeConflict, false, "幂等回执状态不一致")
		case errors.Is(err, sql.ErrNoRows):
			// 首次登记，继续在同一事务写入outbox和receipt。
		case err != nil:
			return PublishIdentityEventResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "幂等回执不可读")
		}
	}
	try.Map(ctx.Err(), identityContextError)

	payload, err := json.Marshal(input.Event)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "身份事件载荷不可编码")
	envelope := platform.EventEnvelope{
		EventID:      input.EventID,
		EventType:    identityAuthorizationChangedEvent,
		EventVersion: 1,
		Producer:     "identity",
		SubjectID:    input.Event.AccountID,
		Revision:     input.Event.PermissionRevision,
		OccurredAt:   input.Event.OccurredAt,
		DataEpoch:    op.DataEpoch,
		Payload:      payload,
	}
	try.Map(outbox.EnqueueEvent(tx, envelope), mapIdentityOutboxError)
	if ownedTx && existingDigest == "" {
		try.Map(ctx.Err(), identityContextError)
		if err := platform.Exec(ctx, tx, `
			INSERT INTO operation_receipts
			(operation_id, site_id, actor_id, input_digest, result_hash, state, created_at)
			VALUES (?, ?, ?, ?, ?, 'committed', ?)`,
			op.OperationID, op.Actor.SiteID, op.Actor.SubjectID, requestHash, resultHash, platform.Now()); err != nil {
			try.RejectIf(stringsContains(err.Error(), "UNIQUE constraint failed"), platform.CodeConflict, false, "幂等回执已被其他请求提交")
			return PublishIdentityEventResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "写入幂等回执失败")
		}
	}
	if ownedTx {
		try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "提交身份事件事务失败")
	}
	return PublishIdentityEventResult{Queued: true}, nil
}

// RelayOutbox 只装配本域持久outbox、jobs发布端口与Admission真实scope，
// 单批领取、重试、隔离和旧代次处理由平台统一实现。
func RelayOutbox(ctx context.Context, op platform.OperationContext, input RelayOutboxInput) (_ RelayOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.BatchLimit < 1 || input.BatchLimit > 100, platform.CodeValidation, false, "outbox批量上限不合法")
	try.Check(checkIdentityRepositoryContext(ctx, op))
	try.RejectIf(op.CallerService != "identity" || op.Actor.Kind != "service" || !platform.ValidIdentifier(op.Actor.SiteID), platform.CodeForbidden, false, "outbox转发只允许身份服务后台")
	runtime, ok := relayRuntimeFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "outbox转发运行依赖尚未装配")
	relayCtx := platform.WithOperationContext(ctx, op)
	view := try.Value(runtime.siteConfig.ReadRuntimeState(relayCtx))
	try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "outbox转发代次与运行权威不一致")

	result := try.Value(outbox.RunRelayBatch(relayCtx, runtime.store, runtime.publisher, platform.RelayConfig{
		BatchLimit:     input.BatchLimit,
		PollMillis:     1000,
		AdmitBatch:     runtime.admission.AdmitBusiness,
		BindEventScope: runtime.admission.BindOutboxEventScope,
		Runtime:        runtime.admission.WriteRuntime,
	}))
	return RelayOutboxResult{
		Relayed:     result.Relayed,
		Pending:     result.Pending,
		Quarantined: result.Quarantined,
	}, nil
}

func validateIdentityChanged(input PublishIdentityEventInput, op platform.OperationContext) error {
	event := input.Event
	if !platform.ValidIdentifier(input.EventID) || !platform.ValidIdentifier(event.AccountID) ||
		!platform.ValidIdentifier(event.SiteID) || event.SiteID != op.Actor.SiteID ||
		event.PermissionRevision < 0 || event.CredentialRevision < 0 ||
		!platform.ValidIdentifier(op.Actor.SiteID) || !platform.ValidIdentifier(op.Actor.SubjectID) {
		return platform.NewError(platform.CodeValidation, false, "身份事件字段不合法")
	}
	if _, err := platform.ParseTimestamp(event.OccurredAt); err != nil {
		return platform.NewError(platform.CodeValidation, false, "身份事件时间不合法")
	}
	switch event.Reason {
	case "permissions", "status", "password", "server_reset", "restore", "session":
	default:
		return platform.NewError(platform.CodeValidation, false, "身份事件原因不合法")
	}
	return nil
}

func mapIdentityOutboxError(err error) error {
	var platformErr *platform.Error
	if errors.As(err, &platformErr) {
		if platformErr.Code == platform.CodeConflict || platformErr.Code == platform.CodeValidation {
			return platform.NewError(platform.CodeIntegrityError, false, "身份事件outbox不一致")
		}
		return platform.NewError(platform.CodeDependencyUnavailable, true, "身份事件outbox不可用")
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "身份事件outbox不可用")
}

func mustJSON(value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return raw
}

func stringsContains(value, fragment string) bool {
	for i := 0; i+len(fragment) <= len(value); i++ {
		if value[i:i+len(fragment)] == fragment {
			return true
		}
	}
	return false
}
