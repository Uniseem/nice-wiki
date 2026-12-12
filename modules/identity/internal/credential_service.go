package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

// Password 与 types.json 的敏感口令标量对应；本域不记录其原值。
type Password = string

// OperationContext 是服务间可信操作上下文的本域别名。
type OperationContext = platform.OperationContext

// HashPasswordInput 是生成口令哈希的输入。
type HashPasswordInput struct {
	Password Password `json:"password"`
}

// HashPasswordResult 是生成口令哈希的结果。
type HashPasswordResult struct {
	EncodedHash string `json:"encodedHash"`
}

// VerifyPasswordInput 是核对口令的输入。
type VerifyPasswordInput struct {
	Password    string `json:"password"`
	EncodedHash string `json:"encodedHash"`
}

// VerifyPasswordResult 是核对口令的结果。
type VerifyPasswordResult struct {
	Valid       bool `json:"valid"`
	NeedsRehash bool `json:"needsRehash"`
}

// ValidatePasswordChangeInput 是改密三输入规则的输入。
type ValidatePasswordChangeInput struct {
	OldPassword  string   `json:"oldPassword"`
	NewPassword  Password `json:"newPassword"`
	Confirmation Password `json:"confirmation"`
}

// ValidatePasswordChangeResult 是改密三输入规则的结果。
type ValidatePasswordChangeResult struct {
	Valid bool `json:"valid"`
}

const (
	argonMemoryKiB      = uint32(65536)
	argonTime           = uint32(3)
	argonParallelism    = uint8(4)
	argonHashBytes      = uint32(32)
	argonSaltBytes      = 16
	argonMinSaltBytes   = 8
	argonMaxSaltBytes   = 64
	argonMaxHashBytes   = 64
	passwordMaxRunes    = 256
	passwordMinRunes    = 8
	verifyMinRunes      = 1
	passwordConcurrency = 4

	// 未知账号仍执行一次与真实凭据相同成本的校验，避免登录耗时暴露账号是否存在。
	dummyPasswordHash = "$argon2id$v=19$m=65536,t=3,p=4$aWRlbnRpdHktZHVtbXkhIQ$/jAVsYll50/iROkHJ9TDvm1shH4nHBDSKSkLncDhO4g"
)

// Argon2id 需要有界并发，避免多个登录/改密请求同时消耗过多内存。
var passwordSlots = make(chan struct{}, passwordConcurrency)

// HashPassword 使用合同固定参数生成 PHC Argon2id v19 编码哈希。
func HashPassword(ctx context.Context, op OperationContext, input HashPasswordInput) (_ HashPasswordResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!validPassword(input.Password), platform.CodeValidation, false, "口令不合法")

	workCtx, cancel := try.Pair(credentialContext(ctx, op))
	defer cancel()
	try.Check(acquirePasswordSlot(workCtx))
	defer func() { <-passwordSlots }()

	salt := make([]byte, argonSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return HashPasswordResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "随机源不可用")
	}
	defer clear(salt)

	passwordBytes := []byte(input.Password)
	defer clear(passwordBytes)
	derived := argon2.IDKey(passwordBytes, salt, argonTime, argonMemoryKiB, argonParallelism, argonHashBytes)
	if err := credentialContextError(workCtx.Err()); err != nil {
		clear(derived)
		return HashPasswordResult{}, err
	}
	encoded := encodeArgonHash(salt, derived)
	clear(derived)
	return HashPasswordResult{EncodedHash: encoded}, nil
}

// VerifyPassword 按 PHC 编码派生并以常量时间核对口令；超出当前成本上限
// 的编码或损坏编码一律隔离为完整性错误，不执行降级算法。
func VerifyPassword(input VerifyPasswordInput) (_ VerifyPasswordResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!validVerifyPassword(input.Password) || len(input.EncodedHash) == 0 || len(input.EncodedHash) > 512 || !utf8.ValidString(input.EncodedHash), platform.CodeIntegrityError, false, "口令哈希不合法")
	parsed := try.Value(parseArgonHash(input.EncodedHash))

	try.Check(acquirePasswordSlot(context.Background()))
	defer func() { <-passwordSlots }()

	passwordBytes := []byte(input.Password)
	defer clear(passwordBytes)
	expected := argon2.IDKey(passwordBytes, parsed.salt, parsed.time, parsed.memory, parsed.parallelism, uint32(len(parsed.digest)))
	defer clear(expected)
	valid := subtle.ConstantTimeCompare(expected, parsed.digest) == 1
	return VerifyPasswordResult{
		Valid:       valid,
		NeedsRehash: valid && (parsed.memory != argonMemoryKiB || parsed.time != argonTime || parsed.parallelism != argonParallelism || uint32(len(parsed.digest)) != argonHashBytes),
	}, nil
}

// ValidatePasswordChange 校验改密的长度、两次新口令一致且不同于旧口令。
// 语义不满足时返回 valid=false；输入超出 schema 时返回 VALIDATION，且不回显口令。
func ValidatePasswordChange(input ValidatePasswordChangeInput) (ValidatePasswordChangeResult, error) {
	if !validNonEmptyPassword(input.OldPassword) || !validPassword(input.NewPassword) || !validPassword(input.Confirmation) {
		return ValidatePasswordChangeResult{}, platform.NewError(platform.CodeValidation, false, "口令不合法")
	}
	if subtle.ConstantTimeCompare([]byte(input.NewPassword), []byte(input.Confirmation)) != 1 {
		return ValidatePasswordChangeResult{Valid: false}, nil
	}
	if !passwordEqual(input.OldPassword, input.NewPassword) {
		return ValidatePasswordChangeResult{Valid: true}, nil
	}
	return ValidatePasswordChangeResult{Valid: false}, nil
}

type parsedArgonHash struct {
	memory      uint32
	time        uint32
	parallelism uint8
	salt        []byte
	digest      []byte
}

func validPassword(password string) bool {
	return validUTF8Runes(password, passwordMinRunes, passwordMaxRunes)
}

func validNonEmptyPassword(password string) bool {
	return validUTF8Runes(password, verifyMinRunes, passwordMaxRunes)
}

func validVerifyPassword(password string) bool {
	return validUTF8Runes(password, verifyMinRunes, passwordMaxRunes)
}

func validUTF8Runes(value string, min, max int) bool {
	if !utf8.ValidString(value) {
		return false
	}
	length := utf8.RuneCountInString(value)
	return length >= min && length <= max
}

func passwordEqual(left, right string) bool {
	leftDigest := sha256.Sum256([]byte(left))
	rightDigest := sha256.Sum256([]byte(right))
	return subtle.ConstantTimeCompare(leftDigest[:], rightDigest[:]) == 1
}

func encodeArgonHash(salt, digest []byte) string {
	encoding := base64.RawStdEncoding
	return "$argon2id$v=19$m=65536,t=3,p=4$" + encoding.EncodeToString(salt) + "$" + encoding.EncodeToString(digest)
}

func parseArgonHash(encoded string) (_ parsedArgonHash, caught error) {
	defer try.Return(&caught)
	parts := strings.Split(encoded, "$")
	try.RejectIf(len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19", platform.CodeIntegrityError, false, "口令哈希编码不合法")

	var parsed parsedArgonHash
	var seenMemory, seenTime, seenParallel bool
	for _, parameter := range strings.Split(parts[3], ",") {
		name, value, ok := strings.Cut(parameter, "=")
		try.RejectIf(!ok || value == "", platform.CodeIntegrityError, false, "口令哈希参数不合法")
		parsedValue, err := strconv.ParseUint(value, 10, 32)
		try.RejectIf(err != nil || parsedValue == 0, platform.CodeIntegrityError, false, "口令哈希参数不合法")
		switch name {
		case "m":
			try.RejectIf(seenMemory, platform.CodeIntegrityError, false, "口令哈希参数重复")
			parsed.memory, seenMemory = uint32(parsedValue), true
		case "t":
			try.RejectIf(seenTime, platform.CodeIntegrityError, false, "口令哈希参数重复")
			parsed.time, seenTime = uint32(parsedValue), true
		case "p":
			try.RejectIf(seenParallel || parsedValue > uint64(^uint8(0)), platform.CodeIntegrityError, false, "口令哈希参数不合法")
			parsed.parallelism, seenParallel = uint8(parsedValue), true
		default:
			return parsedArgonHash{}, platform.NewError(platform.CodeIntegrityError, false, "口令哈希参数不支持")
		}
	}
	try.RejectIf(!seenMemory || !seenTime || !seenParallel || parsed.memory > argonMemoryKiB || parsed.time > argonTime || parsed.parallelism > argonParallelism || parsed.memory < 8*uint32(parsed.parallelism), platform.CodeIntegrityError, false, "口令哈希成本不合法")

	var err error
	parsed.salt, err = decodeArgonBase64(parts[4])
	try.RejectIf(err != nil || len(parsed.salt) < argonMinSaltBytes || len(parsed.salt) > argonMaxSaltBytes, platform.CodeIntegrityError, false, "口令哈希盐不合法")
	parsed.digest, err = decodeArgonBase64(parts[5])
	try.RejectIf(err != nil || len(parsed.digest) == 0 || len(parsed.digest) > argonMaxHashBytes, platform.CodeIntegrityError, false, "口令哈希摘要不合法")
	return parsed, nil
}

func decodeArgonBase64(value string) ([]byte, error) {
	decoded, err := base64.RawStdEncoding.DecodeString(value)
	if err == nil {
		return decoded, nil
	}
	return base64.StdEncoding.DecodeString(value)
}

func credentialContext(ctx context.Context, op OperationContext) (_ context.Context, _ context.CancelFunc, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "口令计算上下文缺失")
	try.Check(credentialContextError(ctx.Err()))
	if op.Deadline == "" {
		return ctx, func() {}, nil
	}
	deadline := try.Value(platform.ParseTimestamp(op.Deadline))
	try.RejectIf(!deadline.After(time.Now()), platform.CodeDeadlineExceeded, true, "口令计算已超时")
	workCtx, cancel := context.WithDeadline(ctx, deadline)
	return workCtx, cancel, nil
}

func acquirePasswordSlot(ctx context.Context) error {
	select {
	case passwordSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return credentialContextError(ctx.Err())
	}
}

func credentialContextError(err error) error {
	switch err {
	case nil:
		return nil
	case context.Canceled:
		return platform.NewError(platform.CodeCancelled, true, "口令计算已取消")
	case context.DeadlineExceeded:
		return platform.NewError(platform.CodeDeadlineExceeded, true, "口令计算已超时")
	default:
		return platform.NewError(platform.CodeDependencyUnavailable, true, "口令计算上下文不可用")
	}
}

// ChangePasswordInput 只包含口令与凭据CAS，主体固定取可信当前会话。
type ChangePasswordInput struct {
	OldPassword                string            `json:"oldPassword"`
	NewPassword                Password          `json:"newPassword"`
	Confirmation               Password          `json:"confirmation"`
	ExpectedCredentialRevision platform.Revision `json:"expectedCredentialRevision"`
}
type ChangePasswordResult struct {
	Account              Account       `json:"account"`
	CurrentSessionTokens SessionTokens `json:"currentSessionTokens"`
}
type sensitiveOperationReceipt struct {
	AccountID          string            `json:"accountId"`
	SessionID          string            `json:"sessionId"`
	CredentialRevision platform.Revision `json:"credentialRevision"`
}

// ChangePassword 原子更新凭据与当前设备，并撤销其他设备；回执只保存安全引用。
func ChangePassword(ctx context.Context, op OperationContext, input ChangePasswordInput) (_ ChangePasswordResult, caught error) {
	defer try.Return(&caught)
	valid := try.Value(ValidatePasswordChange(ValidatePasswordChangeInput{OldPassword: input.OldPassword, NewPassword: input.NewPassword, Confirmation: input.Confirmation}))
	try.RejectIf(!valid.Valid, platform.CodeValidation, false, "新口令须一致且与旧口令不同")
	store, ok := identityStoreFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "账户存储尚未装配")
	digest, keyID := try.Pair(privateIdentityDigest(ctx, op, "changePassword", input))
	readTx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, identityDBError)
	var receipt sensitiveOperationReceipt
	found, err := readIdentityReceipt(ctx, op, readTx, digest, keyID, &receipt)
	if err != nil {
		readTx.Rollback()
		return ChangePasswordResult{}, err
	}
	if found {
		readTx.Rollback()
		return ChangePasswordResult{}, sensitiveReplayError()
	}
	snapshot, _, err := readActorAccount(ctx, op, readTx, "account.self", "identity:changePassword")
	if err != nil {
		readTx.Rollback()
		return ChangePasswordResult{}, err
	}
	if snapshot.CurrentCredentialRevision != input.ExpectedCredentialRevision {
		readTx.Rollback()
		return ChangePasswordResult{}, platform.NewError(platform.CodeConflict, false, "凭据版本已变化")
	}
	var passwordHash string
	err = readTx.QueryRowContext(ctx, `SELECT password_hash FROM credentials WHERE account_id=?`, op.Actor.SubjectID).Scan(&passwordHash)
	readTx.Rollback()
	try.Replace(err, identityDBError)
	verified, err := VerifyPassword(VerifyPasswordInput{Password: input.OldPassword, EncodedHash: passwordHash})
	try.Check(err)
	try.RejectIf(!verified.Valid, platform.CodeUnauthenticated, false, "原口令不正确")
	hashed, err := HashPassword(ctx, op, HashPasswordInput{Password: input.NewPassword})
	try.Check(err)
	try.Check(outbox.EnsureSchema(ctx, store.db))
	store.accountMu.Lock()
	defer store.accountMu.Unlock()
	tx, err := store.db.BeginTx(ctx, nil)
	try.Replace(err, identityDBError)
	defer tx.Rollback()
	found, err = readIdentityReceipt(ctx, op, tx, digest, keyID, &receipt)
	try.Check(err)
	if found {
		return ChangePasswordResult{}, sensitiveReplayError()
	}
	snapshot, account, err := readActorAccount(ctx, op, tx, "account.self", "identity:changePassword")
	try.Check(err)
	try.RejectIf(snapshot.CurrentCredentialRevision != input.ExpectedCredentialRevision, platform.CodeConflict, false, "凭据版本已变化")
	changed, err := tx.ExecContext(ctx, `UPDATE credentials SET password_hash=?,credential_revision=credential_revision+1 WHERE account_id=? AND credential_revision=?`, hashed.EncodedHash, account.AccountID, input.ExpectedCredentialRevision)
	try.Replace(err, identityDBError)
	if count, err := changed.RowsAffected(); err != nil || count != 1 {
		return ChangePasswordResult{}, platform.NewError(platform.CodeConflict, false, "凭据版本已变化")
	}
	account.Revision++
	account.MustChangePassword = false
	account.UpdatedAt = platform.Now()
	changed, err = tx.ExecContext(ctx, `UPDATE accounts SET must_change_password=0,revision=?,updated_at=? WHERE account_id=? AND revision=?`, account.Revision, account.UpdatedAt, account.AccountID, account.Revision-1)
	try.Replace(err, identityDBError)
	if count, err := changed.RowsAffected(); err != nil || count != 1 {
		return ChangePasswordResult{}, platform.NewError(platform.CodeConflict, false, "账户版本已变化")
	}
	inner := WithIdentityTransaction(ctx, tx)
	if _, err := RevokeOtherSessions(inner, op, RevokeOtherSessionsInput{AccountID: account.AccountID, KeepSessionID: op.Actor.SessionID}); err != nil {
		return ChangePasswordResult{}, err
	}
	current, err := readSessionSnapshot(ctx, tx, op.Actor.SessionID)
	try.Check(err)
	auth, err := sessionAuthContext(ctx, tx, current)
	try.Check(err)
	issued, err := IssueSessionTokens(inner, op, IssueSessionTokensInput{Session: current.Session, Auth: auth})
	try.Check(err)
	if _, err := PublishIdentityEvent(inner, op, PublishIdentityEventInput{EventID: platform.NewIdentifier(), Event: IdentityChanged{
		AccountID: account.AccountID, SiteID: account.SiteID, PermissionRevision: account.PermissionRevision,
		CredentialRevision: input.ExpectedCredentialRevision + 1, Reason: "password", OccurredAt: account.UpdatedAt}}); err != nil {
		return ChangePasswordResult{}, err
	}
	receipt = sensitiveOperationReceipt{AccountID: account.AccountID, SessionID: op.Actor.SessionID, CredentialRevision: input.ExpectedCredentialRevision + 1}
	try.Check(saveIdentityReceipt(ctx, op, tx, digest, keyID, receipt))
	try.Check(commitAccountWrite(ctx, op, store, tx))
	return ChangePasswordResult{Account: account, CurrentSessionTokens: issued.Tokens}, nil
}

func sensitiveReplayError() error {
	return platform.NewError(platform.CodeConflict, false, "该操作已提交；敏感会话响应不可重放，请重新登录")
}

type RevokeAllSessionsInput struct {
	AccountID platform.Identifier `json:"accountId"`
	Reason    string              `json:"reason"`
}

type RevokeAllSessionsResult struct {
	Count int64 `json:"count"`
}

// RevokeAllSessions 在账户状态迁移的私有事务内或经超管授权后撤销全部登录。
// 同一operation重放读取原结果，不能把首次提交后建立的新会话一起撤销。
func RevokeAllSessions(ctx context.Context, op OperationContext, input RevokeAllSessionsInput) (_ RevokeAllSessionsResult, caught error) {
	defer try.Return(&caught)
	externalTx, external := identityTransactionFromContext(ctx)
	try.RejectIf(!external && (op.Actor.Kind != "admin" || !hasGrant(op.Actor.Grants, "superadmin")), platform.CodeForbidden, false, "撤销全部会话需要超管或身份私有事务")
	tx := externalTx
	if !external {
		store, ok := identityStoreFromContext(ctx)
		try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "会话私有存储尚未装配")
		try.Check(outbox.EnsureSchema(ctx, store.db))
		var err error
		tx, err = store.db.BeginTx(ctx, nil)
		try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话撤销事务不可用")
		defer tx.Rollback()
	}
	requestHash := platform.HashBytes(mustJSON(struct {
		Action    string                 `json:"action"`
		Caller    string                 `json:"caller"`
		DataEpoch platform.Identifier    `json:"dataEpoch"`
		Input     RevokeAllSessionsInput `json:"input"`
	}{"identity.RevokeAllSessions", op.CallerService, op.DataEpoch, input}))
	var err error
	if !external {
		var digest, resultHash, state string
		var resultJSON sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT input_digest, result_hash, state, result_json
        FROM operation_receipts WHERE site_id = ? AND actor_id = ? AND operation_id = ?`,
			op.Actor.SiteID, op.Actor.SubjectID, op.OperationID).Scan(&digest, &resultHash, &state, &resultJSON)
		if err == nil {
			try.RejectIf(digest != requestHash, platform.CodeConflict, false, "幂等操作摘要不一致")
			var result RevokeAllSessionsResult
			try.RejectIf(state != "committed" || !resultJSON.Valid || platform.HashBytes([]byte(resultJSON.String)) != resultHash ||
				json.Unmarshal([]byte(resultJSON.String), &result) != nil, platform.CodeIntegrityError, false, "会话撤销回执不完整")
			return result, nil
		}
		try.RejectIf(!errors.Is(err, sql.ErrNoRows), platform.CodeDependencyUnavailable, true, "会话撤销回执不可读")
	}
	var permissionRevision, credentialRevision platform.Revision
	err = tx.QueryRowContext(ctx, `SELECT a.permission_revision, c.credential_revision
        FROM accounts a JOIN credentials c ON c.account_id = a.account_id
        WHERE a.account_id = ? AND a.site_id = ?`, input.AccountID, op.Actor.SiteID).
		Scan(&permissionRevision, &credentialRevision)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeForbidden, false, "账户不属于当前站点")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账户权威记录不可读")
	now := platform.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE session_families SET revoked_at = ?, revision = revision + 1
        WHERE revoked_at IS NULL AND session_id IN (SELECT session_id FROM sessions WHERE account_id = ? AND site_id = ?)`,
		now, input.AccountID, op.Actor.SiteID); err != nil {
		return RevokeAllSessionsResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "账户会话族撤销失败")
	}
	changed, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_at = ?, revision = revision + 1
        WHERE account_id = ? AND site_id = ? AND revoked_at IS NULL`, now, input.AccountID, op.Actor.SiteID)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话撤销写入失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "会话撤销计数不可读")
	reason := input.Reason
	switch reason {
	case "disabled", "deleted":
		reason = "status"
	case "admin_reset":
		reason = "password"
	}
	_, err = PublishIdentityEvent(WithIdentityTransaction(ctx, tx), op, PublishIdentityEventInput{
		EventID: platform.NewIdentifier(),
		Event: IdentityChanged{AccountID: input.AccountID, SiteID: op.Actor.SiteID,
			PermissionRevision: permissionRevision, CredentialRevision: credentialRevision,
			Reason: reason, OccurredAt: now},
	})
	try.Check(err)
	result := RevokeAllSessionsResult{Count: count}
	// 嵌入调用时由外层用例统一登记幂等回执并提交。
	if external {
		return result, nil
	}
	raw, _ := json.Marshal(result)
	_, err = tx.ExecContext(ctx, `INSERT INTO operation_receipts
        (operation_id, site_id, actor_id, input_digest, result_hash, state, created_at, result_json)
        VALUES (?, ?, ?, ?, ?, 'committed', ?, ?)`, op.OperationID, op.Actor.SiteID, op.Actor.SubjectID,
		requestHash, platform.HashBytes(raw), now, string(raw))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话撤销回执写入失败")
	try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "会话撤销事务提交失败")
	return result, nil
}

// RevokeSessionFamily 只在本域事务中撤销一个设备族；事务由外层用例提交。
func RevokeSessionFamily(ctx context.Context, op OperationContext, input RevokeSessionFamilyInput) (_ RevokeSessionFamilyResult, caught error) {
	defer try.Return(&caught)
	tx, ok := identityTransactionFromContext(ctx)
	try.RejectIf(!ok, platform.CodeForbidden, false, "会话族撤销仅允许身份私有事务")
	var sessionID, accountID, siteID string
	var permissionRevision, credentialRevision platform.Revision
	var revoked sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT f.session_id, s.account_id, s.site_id,
        a.permission_revision, c.credential_revision, f.revoked_at
        FROM session_families f JOIN sessions s ON s.session_id = f.session_id
        JOIN accounts a ON a.account_id = s.account_id
        JOIN credentials c ON c.account_id = a.account_id
        WHERE f.family_id = ?`, input.FamilyID).Scan(&sessionID, &accountID, &siteID,
		&permissionRevision, &credentialRevision, &revoked)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeUnauthenticated, false, "会话族不存在")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话族权威不可读")
	if revoked.Valid {
		return RevokeSessionFamilyResult{Count: 0}, nil
	}
	now := platform.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE session_families SET revoked_at = ?, revision = revision + 1
        WHERE family_id = ? AND revoked_at IS NULL`, now, input.FamilyID); err != nil {
		return RevokeSessionFamilyResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "会话族撤销失败")
	}
	changed, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_at = ?, revision = revision + 1
        WHERE session_id = ? AND revoked_at IS NULL`, now, sessionID)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话撤销失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "会话撤销计数不可读")
	_, err = PublishIdentityEvent(ctx, op, PublishIdentityEventInput{EventID: platform.NewIdentifier(),
		Event: IdentityChanged{AccountID: accountID, SiteID: siteID,
			PermissionRevision: permissionRevision, CredentialRevision: credentialRevision,
			Reason: "session", OccurredAt: now}})
	try.Check(err)
	return RevokeSessionFamilyResult{Count: count}, nil
}

type RevokeSessionFamilyInput struct {
	FamilyID platform.Identifier `json:"familyId"`
	Reason   string              `json:"reason"`
}

type RevokeSessionFamilyResult struct {
	Count int64 `json:"count"`
}

type RevokeSessionInput struct {
	SessionID platform.Identifier `json:"sessionId"`
}
type RevokeSessionResult struct {
	Revoked bool `json:"revoked"`
}

// RevokeSession 撤销当前账户的指定设备，并保存不含敏感值的完整幂等回执。
func RevokeSession(ctx context.Context, op OperationContext, input RevokeSessionInput) (_ RevokeSessionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.Actor.Kind != "admin" || !hasGrant(op.Actor.Grants, "account.self"), platform.CodeUnauthenticated, false, "需要账户自身会话")
	store, ok := identityStoreFromContext(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "会话私有存储尚未装配")
	try.Check(outbox.EnsureSchema(ctx, store.db))
	tx, err := store.db.BeginTx(ctx, nil)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话撤销事务不可用")
	defer tx.Rollback()
	digest := platform.HashBytes(mustJSON(struct {
		Action    string              `json:"action"`
		Caller    string              `json:"caller"`
		DataEpoch platform.Identifier `json:"dataEpoch"`
		Input     RevokeSessionInput  `json:"input"`
	}{"identity.RevokeSession", op.CallerService, op.DataEpoch, input}))
	var previousDigest, resultHash, state string
	var resultJSON sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT input_digest, result_hash, state, result_json FROM operation_receipts
        WHERE site_id = ? AND actor_id = ? AND operation_id = ?`, op.Actor.SiteID, op.Actor.SubjectID, op.OperationID).
		Scan(&previousDigest, &resultHash, &state, &resultJSON)
	if err == nil {
		try.RejectIf(previousDigest != digest, platform.CodeConflict, false, "幂等操作摘要不一致")
		var result RevokeSessionResult
		try.RejectIf(state != "committed" || !resultJSON.Valid || platform.HashBytes([]byte(resultJSON.String)) != resultHash ||
			json.Unmarshal([]byte(resultJSON.String), &result) != nil, platform.CodeIntegrityError, false, "会话撤销回执不完整")
		return result, nil
	}
	try.RejectIf(!errors.Is(err, sql.ErrNoRows), platform.CodeDependencyUnavailable, true, "会话撤销回执不可读")
	snapshot, err := readSessionSnapshot(ctx, tx, op.Actor.SessionID)
	try.Check(err)
	try.RejectIf(snapshot.Session.AccountID != op.Actor.SubjectID || snapshot.Session.SiteID != op.Actor.SiteID || snapshot.Status != "active" ||
		op.Actor.SessionRevision <= 0 || snapshot.Session.Revision != op.Actor.SessionRevision, platform.CodeUnauthenticated, false, "账户当前会话不匹配")
	try.Check(validateSessionSnapshot(snapshot, op.DataEpoch, true))
	try.RejectIf(snapshot.MustChangePassword && input.SessionID != op.Actor.SessionID, platform.CodeForbidden, false, "初始口令只允许退出当前会话")

	var familyID sql.NullString
	var permissionRevision, credentialRevision platform.Revision
	err = tx.QueryRowContext(ctx, `SELECT f.family_id, a.permission_revision, c.credential_revision
        FROM sessions s JOIN accounts a ON a.account_id = s.account_id
        JOIN credentials c ON c.account_id = a.account_id
        LEFT JOIN session_families f ON f.session_id = s.session_id
        WHERE s.session_id = ? AND s.account_id = ? AND s.site_id = ?`,
		input.SessionID, op.Actor.SubjectID, op.Actor.SiteID).Scan(&familyID, &permissionRevision, &credentialRevision)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeForbidden, false, "会话不属于当前账户")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话权威不可读")
	if familyID.Valid {
		if _, err := RevokeSessionFamily(WithIdentityTransaction(ctx, tx), op, RevokeSessionFamilyInput{FamilyID: familyID.String, Reason: "logout"}); err != nil {
			return RevokeSessionResult{}, err
		}
	} else {
		now := platform.Now()
		changed, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_at = ?, revision = revision + 1
            WHERE session_id = ? AND revoked_at IS NULL`, now, input.SessionID)
		try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "会话撤销失败")
		count, err := changed.RowsAffected()
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "会话撤销计数不可读")
		if count != 0 {
			_, err = PublishIdentityEvent(WithIdentityTransaction(ctx, tx), op, PublishIdentityEventInput{EventID: platform.NewIdentifier(),
				Event: IdentityChanged{AccountID: op.Actor.SubjectID, SiteID: op.Actor.SiteID,
					PermissionRevision: permissionRevision, CredentialRevision: credentialRevision, Reason: "session", OccurredAt: now}})
			try.Check(err)
		}
	}
	result := RevokeSessionResult{Revoked: true}
	raw, _ := json.Marshal(result)
	if _, err := tx.ExecContext(ctx, `INSERT INTO operation_receipts
        (operation_id, site_id, actor_id, input_digest, result_hash, state, created_at, result_json)
        VALUES (?, ?, ?, ?, ?, 'committed', ?, ?)`, op.OperationID, op.Actor.SiteID, op.Actor.SubjectID,
		digest, platform.HashBytes(raw), platform.Now(), string(raw)); err != nil {
		return RevokeSessionResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "会话撤销回执写入失败")
	}
	try.RejectIf(tx.Commit() != nil, platform.CodeDependencyUnavailable, true, "会话撤销事务提交失败")
	return result, nil
}

type RevokeOtherSessionsInput struct {
	AccountID     platform.Identifier `json:"accountId"`
	KeepSessionID platform.Identifier `json:"keepSessionId"`
}
type RevokeOtherSessionsResult struct {
	Count int64 `json:"count"`
}

// RevokeOtherSessions 在外层改密事务内保留当前设备，更新其凭据水位。
func RevokeOtherSessions(ctx context.Context, op OperationContext, input RevokeOtherSessionsInput) (_ RevokeOtherSessionsResult, caught error) {
	defer try.Return(&caught)
	tx, ok := identityTransactionFromContext(ctx)
	try.RejectIf(!ok || input.AccountID != op.Actor.SubjectID || input.KeepSessionID != op.Actor.SessionID, platform.CodeForbidden, false, "保留设备仅允许自身改密私有事务")
	var revision, credentialRevision, permissionRevision platform.Revision
	var restricted bool
	var expiresAt platform.Timestamp
	var revoked sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT s.revision, c.credential_revision, a.permission_revision,
        a.must_change_password, s.absolute_expires_at, s.revoked_at
        FROM sessions s JOIN accounts a ON a.account_id = s.account_id
        JOIN credentials c ON c.account_id = a.account_id
        WHERE s.session_id = ? AND s.account_id = ? AND s.site_id = ? AND a.status = 'active'`,
		input.KeepSessionID, input.AccountID, op.Actor.SiteID).
		Scan(&revision, &credentialRevision, &permissionRevision, &restricted, &expiresAt, &revoked)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeUnauthenticated, false, "当前设备不可保留")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "当前设备权威不可读")
	expiry, err := platform.ParseTimestamp(expiresAt)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "会话期限损坏")
	now := platform.Now()
	nowTime, _ := platform.ParseTimestamp(now)
	try.RejectIf(revoked.Valid || !nowTime.Before(expiry), platform.CodeUnauthenticated, false, "当前设备已失效")
	if _, err := tx.ExecContext(ctx, `UPDATE session_families SET revoked_at = ?, revision = revision + 1
        WHERE revoked_at IS NULL AND session_id IN
        (SELECT session_id FROM sessions WHERE account_id = ? AND site_id = ? AND session_id <> ?)`,
		now, input.AccountID, op.Actor.SiteID, input.KeepSessionID); err != nil {
		return RevokeOtherSessionsResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "其他会话族撤销失败")
	}
	changed, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_at = ?, revision = revision + 1
        WHERE account_id = ? AND site_id = ? AND session_id <> ? AND revoked_at IS NULL`,
		now, input.AccountID, op.Actor.SiteID, input.KeepSessionID)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "其他会话撤销失败")
	count, err := changed.RowsAffected()
	try.RejectIf(err != nil || count > 10000, platform.CodeIntegrityError, false, "其他会话撤销数量超出合同")
	changed, err = tx.ExecContext(ctx, `UPDATE sessions SET credential_revision = ?, permission_revision = ?,
        restricted_to_password_change = ?, revision = revision + 1 WHERE session_id = ? AND revision = ?`,
		credentialRevision, permissionRevision, restricted, input.KeepSessionID, revision)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "当前设备水位写入失败")
	affected, err := changed.RowsAffected()
	try.RejectIf(err != nil || affected != 1, platform.CodeConflict, false, "当前设备版本已变化")
	return RevokeOtherSessionsResult{Count: count}, nil
}
