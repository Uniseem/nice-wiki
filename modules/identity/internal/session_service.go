package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/identity/internal/gen"
)

// Session 是不含令牌、摘要、网络地址的会话元数据。
type Session struct {
	SessionID                  platform.Identifier `json:"sessionId"`
	AccountID                  platform.Identifier `json:"accountId"`
	SiteID                     platform.Identifier `json:"siteId"`
	CredentialRevision         platform.Revision   `json:"credentialRevision"`
	PermissionRevision         platform.Revision   `json:"permissionRevision"`
	IssuedAt                   platform.Timestamp  `json:"issuedAt"`
	ExpiresAt                  platform.Timestamp  `json:"expiresAt"`
	AbsoluteExpiresAt          platform.Timestamp  `json:"absoluteExpiresAt"`
	DeviceLabel                string              `json:"deviceLabel"`
	RestrictedToPasswordChange bool                `json:"restrictedToPasswordChange"`
	RevokedAt                  *platform.Timestamp `json:"revokedAt"`
	Revision                   platform.Revision   `json:"revision"`
}

// SessionPageRequest 使用公共分页协议；零值 limit 按默认20处理。
type SessionPageRequest struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// SessionPageInfo 保留公共分页响应的省略语义。
type SessionPageInfo struct {
	NextCursor string `json:"nextCursor,omitempty"`
	HasMore    bool   `json:"hasMore"`
}

type ReadSessionsInput struct {
	Page SessionPageRequest `json:"page"`
}

type ReadSessionsResult struct {
	Sessions []Session       `json:"sessions"`
	PageInfo SessionPageInfo `json:"pageInfo"`
}

// SessionPageCursor 是受签名保护的私有分页位置；不能直接作为网络参数使用。
type SessionPageCursor struct {
	IssuedAt  platform.Timestamp  `json:"issuedAt"`
	SessionID platform.Identifier `json:"sessionId"`
}

type sessionCursorKey struct{}

// WithSessionCursorKey 注入本服务游标签名密钥引用；签名与验签统一由平台处理。
func WithSessionCursorKey(ctx context.Context, key platform.SigningKey) context.Context {
	return context.WithValue(ctx, sessionCursorKey{}, key)
}

// ReadSessions 仅查询当前主体的会话，按签发时间、会话ID升序进行键集分页。
func ReadSessions(ctx context.Context, op OperationContext, input ReadSessionsInput) (_ ReadSessionsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || !hasGrant(op.Actor.Grants, "account.self"), platform.CodeUnauthenticated, false, "需要账户自身会话")
	store, ok := identityStoreFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "会话私有存储尚未装配")
	readTx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话列表快照不可用")
	defer readTx.Rollback()
	snapshot, err := readSessionSnapshot(ctx, readTx, op.Actor.SessionID)
	try.Check(err)
	try.RejectIf(snapshot.Session.AccountID != op.Actor.SubjectID || snapshot.Session.SiteID != op.Actor.SiteID || snapshot.Status != "active" ||
		op.Actor.SessionRevision <= 0 || snapshot.Session.Revision != op.Actor.SessionRevision, platform.CodeUnauthenticated, false, "账户当前会话不匹配")
	try.Check(validateSessionSnapshot(snapshot, op.DataEpoch, true))
	try.RejectIf(snapshot.MustChangePassword, platform.CodeForbidden, false, "初始口令必须先修改")
	limit := input.Page.Limit
	if limit == 0 {
		limit = 20
	}
	// Identifier不含竖线，分隔后的作用域无歧义，并在平台信封中一并签名。
	scope := "identity.sessions|" + op.Actor.SiteID + "|" + op.Actor.SubjectID + "|" + op.DataEpoch
	cursor := SessionPageCursor{}
	key, signed := ctx.Value(sessionCursorKey{}).(platform.SigningKey)
	if input.Page.Cursor != "" {
		try.RejectIf(!signed, platform.CodeDependencyUnavailable, true, "会话游标签名器尚未装配")
		raw := try.Value(serviceauth.VerifyCursor(key, scope, input.Page.Cursor))
		var position SessionPageCursor
		try.RejectIf(json.Unmarshal(raw, &position) != nil, platform.CodeValidation, false, "会话游标载荷不合法")

		cursor = position
	}
	rows, err := readTx.QueryContext(ctx, `
        SELECT session_id, account_id, site_id, credential_revision, permission_revision,
            issued_at, expires_at, absolute_expires_at, device_label,
            restricted_to_password_change, revoked_at, revision
        FROM sessions WHERE account_id = ? AND site_id = ?
            AND (issued_at > ? OR (issued_at = ? AND session_id > ?))
        ORDER BY issued_at, session_id LIMIT ?`,
		op.Actor.SubjectID, op.Actor.SiteID, cursor.IssuedAt, cursor.IssuedAt, cursor.SessionID, limit+1)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话列表不可读")
	defer rows.Close()
	result := ReadSessionsResult{Sessions: make([]Session, 0, limit)}
	for rows.Next() {
		var session Session
		var revoked sql.NullString
		try.RejectIf(rows.Scan(&session.SessionID, &session.AccountID, &session.SiteID,
			&session.CredentialRevision, &session.PermissionRevision, &session.IssuedAt,
			&session.ExpiresAt, &session.AbsoluteExpiresAt, &session.DeviceLabel,
			&session.RestrictedToPasswordChange, &revoked, &session.Revision) != nil, platform.CodeIntegrityError, false, "会话记录不可读")
		if len(result.Sessions) == limit {
			result.PageInfo.HasMore = true
			continue
		}
		if revoked.Valid {
			session.RevokedAt = &revoked.String
		}
		result.Sessions = append(result.Sessions, session)
	}
	try.RejectIf(rows.Err() != nil, platform.CodeDependencyUnavailable, true, "会话列表读取失败")
	if result.PageInfo.HasMore {
		try.RejectIf(!signed, platform.CodeDependencyUnavailable, true, "会话游标签名器尚未装配")
		last := result.Sessions[len(result.Sessions)-1]
		cursor.IssuedAt, cursor.SessionID = last.IssuedAt, last.SessionID
		raw, _ := json.Marshal(cursor)
		result.PageInfo.NextCursor, err = serviceauth.SignCursor(key, scope, raw)
		try.Check(err)
	}
	return result, nil
}

// SessionRuntime 由启动装配注入签名引用、公钥表与固定公开Origin。
type SessionRuntime struct {
	Key          platform.SigningKey
	Anchors      platform.TrustAnchors
	PublicOrigin string
}

type sessionRuntimeContextKey struct{}

// WithSessionRuntime 只把受信进程配置放入本域上下文，不接受请求自报配置。
func WithSessionRuntime(ctx context.Context, runtime SessionRuntime) context.Context {
	return context.WithValue(ctx, sessionRuntimeContextKey{}, runtime)
}

func sessionRuntimeFromContext(ctx context.Context) (SessionRuntime, error) {
	runtime, ok := ctx.Value(sessionRuntimeContextKey{}).(SessionRuntime)
	if !ok {
		return SessionRuntime{}, platform.NewError(platform.CodeDependencyUnavailable, true, "会话运行配置尚未装配")
	}
	return runtime, nil
}

type IssueSessionTokensInput struct {
	Session Session              `json:"session"`
	Auth    platform.AuthContext `json:"auth"`
}

type IssueSessionTokensResult struct {
	Tokens SessionTokens `json:"tokens"`
}

// IssueSessionTokens 在外层私有事务内轮换独立秘密，只将摘要写入数据库。
func IssueSessionTokens(ctx context.Context, op OperationContext, input IssueSessionTokensInput) (_ IssueSessionTokensResult, caught error) {
	defer try.Return(&caught)
	tx, ok := identityTransactionFromContext(ctx)
	try.RejectIf(!ok, platform.CodeForbidden, false, "会话签发仅允许身份私有事务")
	runtime := try.Value(sessionRuntimeFromContext(ctx))
	if _, err := tx.ExecContext(ctx, `INSERT INTO auth_state (singleton, auth_epoch) VALUES (1, ?)
        ON CONFLICT (singleton) DO NOTHING`, platform.NewIdentifier()); err != nil {
		return IssueSessionTokensResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "认证代次初始化失败")
	}
	var authEpoch platform.Identifier
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT auth_epoch FROM auth_state WHERE singleton = 1`).Scan(&authEpoch) != nil, platform.CodeDependencyUnavailable, true, "认证代次不可读")
	absolute, err := platform.ParseTimestamp(input.Session.AbsoluteExpiresAt)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "会话绝对期限损坏")
	issued, err := platform.ParseTimestamp(input.Session.IssuedAt)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "会话签发时间损坏")
	if cap := issued.Add(7 * 24 * time.Hour); cap.Before(absolute) {
		absolute = cap
	}
	now := time.Now().UTC().Truncate(time.Second)
	expires := now.Add(15 * time.Minute)
	if absolute.Before(expires) {
		expires = absolute.Truncate(time.Second)
	}
	try.RejectIf(!now.Before(expires), platform.CodeUnauthenticated, false, "会话绝对期限已到")
	secrets, err := serviceauth.GenerateSessionSecrets()
	try.Check(err)
	token, err := serviceauth.SignSessionAccess(runtime.Key, platform.SessionAccessClaims{
		SessionID: input.Session.SessionID, AccountID: input.Session.AccountID, SiteID: input.Session.SiteID,
		CredentialRevision: input.Session.CredentialRevision, PermissionRevision: input.Session.PermissionRevision,
		SessionRevision: input.Session.Revision, AuthEpoch: authEpoch, DataEpoch: op.DataEpoch,
		IssuedAt: now.Unix(), ExpiresAt: expires.Unix(), TokenID: secrets.AccessNonce,
	})
	try.Check(err)
	var familyID, oldDigest string
	var familyRevision platform.Revision
	var revoked sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT family_id, refresh_digest, revision, revoked_at
        FROM session_families WHERE session_id = ?`, input.Session.SessionID).
		Scan(&familyID, &oldDigest, &familyRevision, &revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `INSERT INTO session_families
            (family_id, session_id, auth_epoch, data_epoch, refresh_digest, access_digest, csrf_digest, revision)
            VALUES (?, ?, ?, ?, ?, ?, ?, 1)`, platform.NewIdentifier(), input.Session.SessionID, authEpoch, op.DataEpoch,
			platform.HashBytes([]byte(secrets.RefreshToken)), platform.HashBytes([]byte(token)), platform.HashBytes([]byte(secrets.CSRFToken))); err != nil {
			return IssueSessionTokensResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "会话秘密摘要写入失败")
		}
	case err != nil:
		return IssueSessionTokensResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "会话族不可读")
	default:
		try.RejectIf(revoked.Valid, platform.CodeUnauthenticated, false, "会话族已撤销")
		if _, err := tx.ExecContext(ctx, `INSERT INTO consumed_refresh_tokens (refresh_digest, family_id, consumed_at)
            VALUES (?, ?, ?)`, oldDigest, familyID, platform.Now()); err != nil {
			return IssueSessionTokensResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "已消费会话摘要写入失败")
		}
		changed, err := tx.ExecContext(ctx, `UPDATE session_families SET refresh_digest = ?, access_digest = ?, csrf_digest = ?,
            auth_epoch = ?, data_epoch = ?, revision = revision + 1 WHERE family_id = ? AND revision = ? AND revoked_at IS NULL`,
			platform.HashBytes([]byte(secrets.RefreshToken)), platform.HashBytes([]byte(token)), platform.HashBytes([]byte(secrets.CSRFToken)),
			authEpoch, op.DataEpoch, familyID, familyRevision)
		try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话秘密轮换失败")
		count, err := changed.RowsAffected()
		try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "会话族版本已变化")
	}
	expiresAt := platform.Timestamp(expires.Format(time.RFC3339Nano))
	changed, err := tx.ExecContext(ctx, `UPDATE sessions SET expires_at = ? WHERE session_id = ? AND revision = ? AND revoked_at IS NULL`,
		expiresAt, input.Session.SessionID, input.Session.Revision)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话访问期限写入失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "会话版本已变化")
	auth := input.Auth
	auth.ExpiresAt = expiresAt
	auth.SessionRevision = input.Session.Revision
	return IssueSessionTokensResult{Tokens: SessionTokens{SessionID: input.Session.SessionID, AccessToken: token,
		RefreshToken: secrets.RefreshToken, CSRFToken: secrets.CSRFToken, Auth: auth,
		MustChangePassword: input.Session.RestrictedToPasswordChange, ExpiresAt: expiresAt}}, nil
}

type RefreshSessionInput struct {
	RefreshToken string `json:"refreshToken"`
}
type RefreshSessionResult struct {
	Tokens SessionTokens `json:"tokens"`
}

// RefreshSession 单次消费refresh；重用旧值须先提交族撤销，再返回未认证。
func RefreshSession(ctx context.Context, op OperationContext, input RefreshSessionInput) (_ RefreshSessionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal", platform.CodeForbidden, false, "会话刷新仅允许portal")
	store, ok := identityStoreFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "会话私有存储尚未装配")
	try.Check(outbox.EnsureSchema(ctx, store.db))
	tx, err := store.db.BeginTx(ctx, nil)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话刷新事务不可用")
	defer tx.Rollback()
	digest := platform.HashBytes([]byte(input.RefreshToken))
	var sessionID string
	err = tx.QueryRowContext(ctx, `SELECT session_id FROM session_families WHERE refresh_digest = ?`, digest).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		var familyID, accountID, siteID string
		err = tx.QueryRowContext(ctx, `SELECT c.family_id, s.account_id, s.site_id FROM consumed_refresh_tokens c
            JOIN session_families f ON f.family_id = c.family_id JOIN sessions s ON s.session_id = f.session_id
            WHERE c.refresh_digest = ?`, digest).Scan(&familyID, &accountID, &siteID)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeUnauthenticated, false, "会话刷新凭据无效")
		try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话刷新摘要不可读")
		revokeOp := op
		revokeOp.Actor = platform.AuthContext{Kind: "service", SubjectID: accountID, SiteID: siteID}
		if _, err := RevokeSessionFamily(WithIdentityTransaction(ctx, tx), revokeOp,
			RevokeSessionFamilyInput{FamilyID: familyID, Reason: "refresh_reuse"}); err != nil {
			return RefreshSessionResult{}, err
		}
		try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "旧会话凭据撤销提交失败")
		return RefreshSessionResult{}, platform.NewError(platform.CodeUnauthenticated, false, "会话刷新凭据已被消费")
	}
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话刷新权威不可读")
	snapshot, err := readSessionSnapshot(ctx, tx, sessionID)
	try.Check(err)
	try.Check(validateSessionSnapshot(snapshot, op.DataEpoch, false))
	try.RejectIf(snapshot.Status != "active", platform.CodeUnauthenticated, false, "账户不可登录")
	auth, err := sessionAuthContext(ctx, tx, snapshot)
	try.Check(err)
	changed, err := tx.ExecContext(ctx, `UPDATE sessions SET permission_revision = ?, revision = revision + 1 WHERE session_id = ? AND revision = ? AND revoked_at IS NULL`,
		snapshot.CurrentPermissionRevision, snapshot.Session.SessionID, snapshot.Session.Revision)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话轮换水位写入失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count != 1, platform.CodeConflict, false, "会话版本已变化")
	snapshot.Session.Revision++
	snapshot.Session.PermissionRevision = snapshot.CurrentPermissionRevision
	issued, err := IssueSessionTokens(WithIdentityTransaction(ctx, tx), op,
		IssueSessionTokensInput{Session: snapshot.Session, Auth: auth})
	try.Check(err)
	try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "会话刷新提交失败")
	return RefreshSessionResult{Tokens: issued.Tokens}, nil
}

type CreateSessionInput struct {
	AccountName    AccountName `json:"accountName"`
	Password       string      `json:"password"`
	DeviceLabel    string      `json:"deviceLabel"`
	ChallengeID    string      `json:"challengeId,omitempty"`
	ChallengeProof string      `json:"challengeProof,omitempty"`
}
type CreateSessionResult struct {
	Tokens    SessionTokens `json:"tokens"`
	NextRoute string        `json:"nextRoute"`
}

// LoginRuntime 只持有按版本化合同签名调用的风控客户端，不接收浏览器伪造的作用域。
type LoginRuntime struct{ Client *gen.TrafficGuardClient }
type loginRuntimeContextKey struct{}
type loginAttempt struct {
	AttemptID string             `json:"attemptId"`
	ExpiresAt platform.Timestamp `json:"expiresAt"`
	Revision  platform.Revision  `json:"revision"`
}

func WithLoginRuntime(ctx context.Context, runtime LoginRuntime) context.Context {
	return context.WithValue(ctx, loginRuntimeContextKey{}, runtime)
}

// challengeID/challengeProof 是账号近期多次失败后风控要求的 login-pow 证明，平时为空。
func beginIdentityLogin(ctx context.Context, op OperationContext, accountName, action, challengeID, challengeProof string) (_ loginAttempt, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(loginRuntimeContextKey{}).(LoginRuntime)
	try.RejectIf(!ok || runtime.Client == nil, platform.CodeDependencyUnavailable, true, "登录风控尚未装配")
	try.RejectIf(op.CallerService != "portal" || len(op.LoginNetworkScopes) < 1 || len(op.LoginNetworkScopes) > 2, platform.CodeForbidden, false, "登录缺少受信网络作用域")
	session := try.Value(sessionRuntimeFromContext(ctx))
	accountKey := try.Value(serviceauth.PrivateOperationDigest(session.Key, "login-account/v1", []byte(accountName)))
	body := struct {
		RequestID      string          `json:"requestId"`
		AccountKey     string          `json:"accountKey"`
		NetworkKeys    []platform.Hash `json:"networkKeys"`
		Action         string          `json:"action"`
		ChallengeID    string          `json:"challengeId,omitempty"`
		ChallengeProof string          `json:"challengeProof,omitempty"`
	}{
		op.OperationID, accountKey, op.LoginNetworkScopes, action, challengeID, challengeProof}
	raw := try.Value(runtime.Client.BeginLoginAttempt(platform.WithOperationContext(ctx, op), body, op.OperationID))
	var attempt loginAttempt
	try.RejectIf(json.Unmarshal(raw, &attempt) != nil || !platform.ValidIdentifier(attempt.AttemptID) || attempt.Revision < 1, platform.CodeDependencyUnavailable, true, "登录风控响应不可用")
	expires, err := platform.ParseTimestamp(attempt.ExpiresAt)
	try.RejectIf(err != nil || !time.Now().UTC().Before(expires), platform.CodeUnauthenticated, false, "登录准入已到期")
	return attempt, nil
}

func finishIdentityLogin(ctx context.Context, op OperationContext, attempt loginAttempt, outcome string) (caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(loginRuntimeContextKey{}).(LoginRuntime)
	try.RejectIf(!ok || runtime.Client == nil, platform.CodeDependencyUnavailable, true, "登录风控尚未装配")
	body := struct {
		Outcome string `json:"outcome"`
	}{outcome}
	raw := try.Value(runtime.Client.FinishLoginAttempt(platform.WithOperationContext(ctx, op), attempt.AttemptID, body, op.OperationID))
	var response struct {
		Accepted  bool   `json:"accepted"`
		AttemptID string `json:"attemptId"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil || !response.Accepted || response.AttemptID != attempt.AttemptID, platform.CodeDependencyUnavailable, true, "登录风控终局响应不可用")
	return nil
}

func insertSession(ctx context.Context, tx *sql.Tx, account Account, credentialRevision platform.Revision, deviceLabel string) (_ Session, _ platform.AuthContext, caught error) {
	defer try.Return(&caught)
	now := time.Now().UTC()
	session := Session{SessionID: platform.NewIdentifier(), AccountID: account.AccountID, SiteID: account.SiteID,
		CredentialRevision: credentialRevision, PermissionRevision: account.PermissionRevision,
		IssuedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(15 * time.Minute).Format(time.RFC3339Nano),
		AbsoluteExpiresAt: now.Add(7 * 24 * time.Hour).Format(time.RFC3339Nano), DeviceLabel: deviceLabel, RestrictedToPasswordChange: account.MustChangePassword, Revision: 1}
	_, err := tx.ExecContext(ctx, `INSERT INTO sessions(session_id,account_id,site_id,credential_revision,permission_revision,
        issued_at,expires_at,absolute_expires_at,device_label,restricted_to_password_change,revision) VALUES(?,?,?,?,?,?,?,?,?,?,1)`,
		session.SessionID, session.AccountID, session.SiteID, session.CredentialRevision, session.PermissionRevision,
		session.IssuedAt, session.ExpiresAt, session.AbsoluteExpiresAt, session.DeviceLabel, session.RestrictedToPasswordChange)
	try.Replace(err, identityDBError)
	mapped, err := MapFunctionGrants(MapFunctionGrantsInput{Permissions: toFunctionPermissions(account.Permissions), IsSuperadmin: account.IsSuperadmin})
	try.Check(err)
	grants := mapped.Grants
	if account.MustChangePassword {
		grants = []string{"account.self"}
	}
	auth := platform.AuthContext{SubjectID: account.AccountID, Kind: "admin", SiteID: account.SiteID, SessionID: session.SessionID,
		SessionRevision: 1, PermissionRevision: account.PermissionRevision, Grants: grants, ExpiresAt: session.ExpiresAt}
	return session, auth, nil
}

// CreateSession 先完成账号与网络的风控终局，再原子签发本次唯一敏感结果。
func CreateSession(ctx context.Context, op OperationContext, input CreateSessionInput) (_ CreateSessionResult, caught error) {
	defer try.Return(&caught)
	ctx, op, err := anonymousIdentityOperation(ctx, op)
	try.Check(err)
	normalized, err := NormalizeAccountName(NormalizeAccountNameInput{AccountName: input.AccountName})
	try.Check(err)
	attempt, err := beginIdentityLogin(ctx, op, normalized.Normalized, "login", input.ChallengeID, input.ChallengeProof)
	try.Check(err)
	outcomeSent := false
	defer func() {
		if !outcomeSent {
			_ = finishIdentityLogin(ctx, op, attempt, "aborted")
		}
	}()
	store, ok := identityStoreFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "会话存储尚未装配")
	digest, keyID, err := privateIdentityDigest(ctx, op, "createSession", input)
	try.Check(err)
	readTx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, identityDBError)
	var receipt sensitiveOperationReceipt
	found, err := readIdentityReceipt(ctx, op, readTx, digest, keyID, &receipt)
	if err != nil {
		readTx.Rollback()
		return CreateSessionResult{}, err
	}
	if found {
		readTx.Rollback()
		outcomeSent = true
		return CreateSessionResult{}, sensitiveReplayError()
	}
	var accountID, siteID, passwordHash, status string
	var credentialRevision platform.Revision
	err = readTx.QueryRowContext(ctx, `SELECT a.account_id,a.site_id,c.password_hash,c.credential_revision,a.status FROM accounts a JOIN credentials c ON c.account_id=a.account_id WHERE a.account_name=?`, normalized.Normalized).
		Scan(&accountID, &siteID, &passwordHash, &credentialRevision, &status)
	readTx.Rollback()
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := VerifyPassword(VerifyPasswordInput{Password: input.Password, EncodedHash: dummyPasswordHash}); err != nil {
			return CreateSessionResult{}, err
		}
		outcomeSent = true
		try.Check(finishIdentityLogin(ctx, op, attempt, "rejected"))
		return CreateSessionResult{}, platform.NewError(platform.CodeUnauthenticated, false, "账号或口令不正确")
	}
	try.Replace(err, identityDBError)
	verified, err := VerifyPassword(VerifyPasswordInput{Password: input.Password, EncodedHash: passwordHash})
	try.Check(err)
	if !verified.Valid || status != "active" {
		outcomeSent = true
		try.Check(finishIdentityLogin(ctx, op, attempt, "rejected"))
		return CreateSessionResult{}, platform.NewError(platform.CodeUnauthenticated, false, "账号或口令不正确")
	}
	rehashed := ""
	if verified.NeedsRehash {
		hash := try.Value(HashPassword(ctx, op, HashPasswordInput{Password: input.Password}))
		rehashed = hash.EncodedHash
	}
	runtime := registrationRuntimeFromContext(ctx)
	try.RejectIf(runtime == nil, platform.CodeDependencyUnavailable, true, "初始化状态客户端尚未装配")
	initialization, err := runtime.ReadInitializationStatus(ctx, op)
	try.Check(err)
	try.RejectIf(initialization.SiteID != nil && *initialization.SiteID != siteID, platform.CodeIntegrityError, false, "站点配置与账号归属不一致")
	outcomeSent = true
	try.Check(finishIdentityLogin(ctx, op, attempt, "authenticated"))
	tx, err := store.db.BeginTx(ctx, nil)
	try.Replace(err, identityDBError)
	defer tx.Rollback()
	found, err = readIdentityReceipt(ctx, op, tx, digest, keyID, &receipt)
	try.Check(err)
	if found {
		return CreateSessionResult{}, sensitiveReplayError()
	}
	account, err := readAccount(ctx, tx, accountID, siteID)
	try.Check(err)
	var currentRevision platform.Revision
	try.Replace(tx.QueryRowContext(ctx, `SELECT credential_revision FROM credentials WHERE account_id=?`, accountID).Scan(&currentRevision), identityDBError)
	try.RejectIf(account.Status != AccountStatusActive || currentRevision != credentialRevision, platform.CodeUnauthenticated, false, "账号或口令不正确")
	if rehashed != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE credentials SET password_hash=? WHERE account_id=? AND credential_revision=? AND password_hash=?`, rehashed, accountID, credentialRevision, passwordHash); err != nil {
			return CreateSessionResult{}, identityDBError()
		}
	}
	session, auth, err := insertSession(ctx, tx, account, credentialRevision, input.DeviceLabel)
	try.Check(err)
	issued, err := IssueSessionTokens(WithIdentityTransaction(ctx, tx), op, IssueSessionTokensInput{Session: session, Auth: auth})
	try.Check(err)
	receipt = sensitiveOperationReceipt{AccountID: accountID, SessionID: session.SessionID, CredentialRevision: credentialRevision}
	try.Check(saveIdentityReceipt(ctx, op, tx, digest, keyID, receipt))
	try.Replace(tx.Commit(), identityDBError)
	next := "/admin"
	if account.MustChangePassword {
		next = "/admin/me"
	} else if !initialization.Initialized {
		next = "/admin/setup"
	}
	return CreateSessionResult{Tokens: issued.Tokens, NextRoute: next}, nil
}

// anonymousIdentityOperation 固定匿名凭证动作的幂等主体，不因可选cookie或委托变化。
func anonymousIdentityOperation(ctx context.Context, op OperationContext) (context.Context, OperationContext, error) {
	if op.CallerService != "portal" {
		return nil, OperationContext{}, platform.NewError(platform.CodeForbidden, false, "匿名凭证入口仅允许portal")
	}
	op.Actor = platform.AuthContext{Kind: "service", SubjectID: "portal", SiteID: "system", Grants: []string{}, ExpiresAt: op.Deadline}
	ctx = platform.WithPortalProof(ctx, "")
	return platform.WithOperationContext(ctx, op), op, nil
}

// PortalPreferences 只保存本人界面选择，不承载业务授权或会话秘密。
type PortalPreferences struct {
	Theme        string            `json:"theme"`
	Locale       string            `json:"locale"`
	DefaultRoute string            `json:"defaultRoute"`
	Revision     platform.Revision `json:"revision"`
}

type ReadPreferencesInput struct{}
type ReadPreferencesResult struct {
	Preferences PortalPreferences `json:"preferences"`
}
type UpdatePreferencesInput struct {
	Preferences      PortalPreferences `json:"preferences"`
	ExpectedRevision platform.Revision `json:"expectedRevision"`
}
type UpdatePreferencesResult struct {
	Preferences PortalPreferences `json:"preferences"`
}

// ReadPreferences 在同一授权快照读取本人偏好；未保存过时不创建默认行。
func ReadPreferences(ctx context.Context, op OperationContext, input ReadPreferencesInput) (_ ReadPreferencesResult, caught error) {
	defer try.Return(&caught)
	store, ok := identityStoreFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "偏好私有存储尚未装配")
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, identityDBError)
	defer tx.Rollback()
	if _, _, err := readActorAccount(ctx, op, tx, "portal.use", "identity:readPreferences"); err != nil {
		return ReadPreferencesResult{}, err
	}
	preferences, _, err := readPreferenceRecord(ctx, tx, op.Actor.SubjectID)
	try.Check(err)
	return ReadPreferencesResult{Preferences: preferences}, nil
}

// UpdatePreferences 只在本人事务写偏好与原安全结果，不改变账号或认证水位。
func UpdatePreferences(ctx context.Context, op OperationContext, input UpdatePreferencesInput) (_ UpdatePreferencesResult, caught error) {
	defer try.Return(&caught)
	store, ok := identityStoreFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "偏好私有存储尚未装配")
	digest, keyID := try.Pair(privateIdentityDigest(ctx, op, "updatePreferences", input))
	tx, err := store.db.BeginTx(ctx, nil)
	try.Replace(err, identityDBError)
	defer tx.Rollback()
	_, account, err := readActorAccount(ctx, op, tx, "portal.use", "identity:updatePreferences")
	try.Check(err)
	var result UpdatePreferencesResult
	found, err := readIdentityReceipt(ctx, op, tx, digest, keyID, &result)
	try.Check(err)
	if found {
		return result, nil
	}
	try.RejectIf(input.Preferences.Revision != input.ExpectedRevision, platform.CodeValidation, false, "偏好输入版本必须等于expectedRevision")
	try.Check(validatePreferenceSelection(input.Preferences, account))
	current, exists, err := readPreferenceRecord(ctx, tx, op.Actor.SubjectID)
	try.Check(err)
	try.RejectIf(current.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "偏好版本已变化")
	result.Preferences = input.Preferences
	result.Preferences.Revision = current.Revision + 1
	if exists {
		changed, err := tx.ExecContext(ctx, `UPDATE preferences SET theme=?,locale=?,default_route=?,revision=? WHERE account_id=? AND revision=?`,
			result.Preferences.Theme, result.Preferences.Locale, result.Preferences.DefaultRoute, result.Preferences.Revision, op.Actor.SubjectID, input.ExpectedRevision)
		try.Replace(err, identityDBError)
		if n, err := changed.RowsAffected(); err != nil || n != 1 {
			return UpdatePreferencesResult{}, platform.NewError(platform.CodeVersionMismatch, false, "偏好版本已变化")
		}
	} else {
		if _, err := tx.ExecContext(ctx, `INSERT INTO preferences(account_id,theme,locale,default_route,revision) VALUES(?,?,?,?,?)`,
			op.Actor.SubjectID, result.Preferences.Theme, result.Preferences.Locale, result.Preferences.DefaultRoute, result.Preferences.Revision); err != nil {
			return UpdatePreferencesResult{}, identityDBError()
		}
	}
	try.Check(saveIdentityReceipt(ctx, op, tx, digest, keyID, result))
	try.Replace(tx.Commit(), identityDBError)
	return result, nil
}

func readPreferenceRecord(ctx context.Context, query sessionQueryer, accountID string) (PortalPreferences, bool, error) {
	var preferences PortalPreferences
	err := query.QueryRowContext(ctx, `SELECT theme,locale,default_route,revision FROM preferences WHERE account_id=?`, accountID).
		Scan(&preferences.Theme, &preferences.Locale, &preferences.DefaultRoute, &preferences.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return PortalPreferences{Theme: "system", Locale: "zh-Hans", DefaultRoute: "dashboard", Revision: 0}, false, nil
	}
	if err != nil {
		return PortalPreferences{}, false, identityDBError()
	}
	return preferences, true, nil
}

// validatePreferenceSelection 只核目标页当前权限；允许的locale/key已由公共入口校验。
func validatePreferenceSelection(preferences PortalPreferences, account Account) error {
	mapped, err := MapFunctionGrants(MapFunctionGrantsInput{Permissions: toFunctionPermissions(account.Permissions), IsSuperadmin: account.IsSuperadmin})
	if err != nil {
		return err
	}
	for _, route := range gen.AdminRoutes {
		if route.Key != preferences.DefaultRoute {
			continue
		}
		for _, permission := range route.Permissions {
			if hasGrant(mapped.Grants, permission) {
				return nil
			}
		}
		break
	}
	return platform.NewError(platform.CodeForbidden, false, "当前账户没有默认后台页所需权限")
}
