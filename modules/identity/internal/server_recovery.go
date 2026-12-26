// Package identity 提供服务器本机恢复所需的账号索引与超管口令重置边界。
//
// 账号索引只保留可供人工查找的账号元数据，不复制 credential、session
// 或任何口令相关字段。重置口令只在内存中读取，回执提交后删除固定文件。
// 两类文件都位于 control 区，control 区不随业务数据恢复替换。
package identity

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

const (
	superadminResetFileName = "reset-superadmin.txt"
	maxIndexedAccounts      = 10000
	maxSuperadminResetBytes = passwordMaxRunes * utf8.UTFMax
	superadminResetInterval = 5000 * time.Millisecond
	outboxRelayInterval     = 1000 * time.Millisecond
	outboxRelayBatchLimit   = 100
)

var (
	superadminResetMu sync.Mutex
)

func isCode(err error, code string) bool {
	var problem *platform.Error
	return errors.As(err, &problem) && problem.Code == code
}

type serverAccountIndexContextKey struct{}

// serverAccountIndexContext 是本机运维调用的受信存储边界。数据根和活动
// 代次由进程装配层提供，不能由账号索引输入或浏览器请求自声明。
type serverAccountIndexContext struct {
	dataRoot    string
	dataEpoch   platform.Identifier
	phase       string
	maintenance bool
}

// WithServerAccountIndexContext 为本机账号索引操作装入固定数据根和运行代次。
// 这是启动入口与后续身份业务装配之间的内部边界，不是HTTP输入。
func WithServerAccountIndexContext(ctx context.Context, dataRoot string, dataEpoch platform.Identifier, phase string, maintenance bool) context.Context {
	return context.WithValue(ctx, serverAccountIndexContextKey{}, serverAccountIndexContext{
		dataRoot:    dataRoot,
		dataEpoch:   dataEpoch,
		phase:       phase,
		maintenance: maintenance,
	})
}

// ReadServerAccountIndexInput 是服务器运维查明文账号索引的输入。
type ReadServerAccountIndexInput struct{}

// ReadServerAccountIndexResult 是服务器运维查明文账号索引的结果。
type ReadServerAccountIndexResult struct {
	Index AccountIndex `json:"index"`
}

// AccountIndex 是服务器账号命令的脱敏输出。
type AccountIndex struct {
	Revision platform.Revision   `json:"revision"`
	Accounts []AccountIndexEntry `json:"accounts"`
}

// AccountIndexEntry 是供服务器人工查找的最小账号记录。
type AccountIndexEntry struct {
	AccountID    platform.Identifier `json:"accountId"`
	AccountName  AccountName         `json:"accountName"`
	IsSuperadmin bool                `json:"isSuperadmin"`
	Status       AccountStatus       `json:"status"`
}

// ReadServerAccountIndex 从账号权威库生成最小索引，不再维护独立索引水位。
func ReadServerAccountIndex(ctx context.Context, op platform.OperationContext, input ReadServerAccountIndexInput) (_ ReadServerAccountIndexResult, caught error) {
	defer try.Return(&caught)
	state := try.Value(accountIndexContext(ctx, op, false))
	authority := try.Value(readAccountAuthority(ctx, state.dataRoot))
	index := AccountIndex{Revision: authority.revision, Accounts: make([]AccountIndexEntry, 0, len(authority.accounts))}
	for _, account := range authority.accounts {
		index.Accounts = append(index.Accounts, AccountIndexEntry{AccountID: account.AccountID, AccountName: account.AccountName, IsSuperadmin: account.IsSuperadmin, Status: account.Status})
	}
	return ReadServerAccountIndexResult{Index: index}, nil
}

type accountAuthority struct {
	accounts []Account
	revision platform.Revision
}

func readAccountAuthority(ctx context.Context, dataRoot string) (_ accountAuthority, caught error) {
	defer try.Return(&caught)
	path := filepath.Join(dataRoot, "active", databaseName)
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(3000)")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账号权威库不可打开")
	defer db.Close()
	db.SetMaxOpenConns(1)
	try.RejectIf(db.PingContext(ctx) != nil, platform.CodeDependencyUnavailable, true, "账号权威库不可用")
	return readAccountAuthorityQuery(ctx, db)
}

// readAccountAuthorityQuery 读取账号权威元数据。
func readAccountAuthorityQuery(ctx context.Context, query sessionQueryer) (_ accountAuthority, caught error) {
	defer try.Return(&caught)
	rows, err := query.QueryContext(ctx, `SELECT account_id, account_name, is_superadmin, status, revision FROM accounts ORDER BY account_id`)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账号权威记录不可读")
	defer rows.Close()
	result := accountAuthority{accounts: make([]Account, 0)}
	superadminCount := 0
	for rows.Next() {
		try.RejectIf(len(result.accounts) >= maxIndexedAccounts, platform.CodeIntegrityError, false, "账号权威记录数量超限")
		var account Account
		var superadmin int
		try.RejectIf(rows.Scan(&account.AccountID, &account.AccountName, &superadmin, &account.Status, &account.Revision) != nil, platform.CodeIntegrityError, false, "账号权威记录损坏")
		try.RejectIf(superadmin != 0 && superadmin != 1, platform.CodeIntegrityError, false, "账号超管标记损坏")
		account.IsSuperadmin = superadmin == 1
		if account.IsSuperadmin {
			superadminCount++
		}
		try.RejectIf(!platform.ValidIdentifier(account.AccountID) || account.AccountName == "" || !validAccountStatus(account.Status), platform.CodeIntegrityError, false, "账号权威记录不合法")
		result.accounts = append(result.accounts, account)
		// 账号集合水位取 Σ(revision+1)：账户只做墓碑不物理删除、revision 只增，
		// 因此新建账户或任一账户状态变化都会严格推高水位；取最大值会让新建的
		// revision=1 子账号与旧索引同水位却内容不同，被误判为完整性错误。
		result.revision += account.Revision + 1
	}
	try.RejectIf(rows.Err() != nil, platform.CodeDependencyUnavailable, true, "账号权威记录读取失败")
	try.RejectIf(len(result.accounts) == 0 || superadminCount != 1, platform.CodeDependencyUnavailable, true, "尚未存在账号权威记录")
	return result, nil
}

func accountIndexContext(ctx context.Context, op platform.OperationContext, _ bool) (_ serverAccountIndexContext, caught error) {
	defer try.Return(&caught)
	try.Check(contextOperationError(ctx, op))
	state, ok := ctx.Value(serverAccountIndexContextKey{}).(serverAccountIndexContext)
	try.RejectIf(!ok || !filepath.IsAbs(state.dataRoot) || !platform.ValidIdentifier(state.dataEpoch) || state.phase == "", platform.CodeDependencyUnavailable, true, "账号索引运行权威未装配")
	try.RejectIf(state.dataEpoch != op.DataEpoch, platform.CodeVersionMismatch, true, "账号索引数据代次不一致")
	return state, nil
}

func contextOperationError(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "账号索引上下文缺失")
	select {
	case <-ctx.Done():
		try.RejectIf(errors.Is(ctx.Err(), context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "账号索引操作已超时")
		return platform.NewError(platform.CodeCancelled, true, "账号索引操作已取消")
	default:
	}
	try.RejectIf(!platform.ValidIdentifier(op.DataEpoch) || op.Deadline == "", platform.CodeDependencyUnavailable, true, "账号索引缺少运行代次或操作期限")
	deadline, err := platform.ParseTimestamp(op.Deadline)
	try.RejectIf(err != nil || !deadline.After(time.Now().UTC()), platform.CodeDeadlineExceeded, true, "账号索引操作已超过期限")
	return nil
}

// ObserveSuperadminResetFileInput 是检测服务器超管重置文件的输入。
type ObserveSuperadminResetFileInput struct{}

// ServerResetCandidate 是固定重置文件的内存候选，不写入回执或日志。
type ServerResetCandidate struct {
	CandidateID platform.Identifier `json:"candidateId"`
	Password    Password            `json:"password"`
	FileHash    platform.Hash       `json:"fileHash"`
	ObservedAt  platform.Timestamp  `json:"observedAt"`
}

// ObserveSuperadminResetFileResult 是检测服务器超管重置文件的结果。
// 文件不存在时 candidate 为 null。
type ObserveSuperadminResetFileResult struct {
	Candidate *ServerResetCandidate `json:"candidate"`
}

// ApplySuperadminResetInput 是用服务器文件恢复唯一超管口令的输入。
type ApplySuperadminResetInput struct {
	Candidate ServerResetCandidate `json:"candidate"`
}

// ApplySuperadminResetResult 是用服务器文件恢复唯一超管口令的结果。
type ApplySuperadminResetResult struct {
	Completed bool `json:"completed"`
}

type superadminResetAccount struct {
	AccountID, SiteID platform.Identifier
	Status            AccountStatus
}

type superadminResetDigestInput struct {
	FileHash platform.Hash `json:"fileHash"`
}

// ObserveSuperadminResetFile 持锁检查重置文件并应用通过校验的候选凭据。
func ObserveSuperadminResetFile(ctx context.Context, op platform.OperationContext, input ObserveSuperadminResetFileInput) (_ ObserveSuperadminResetFileResult, caught error) {
	defer try.Return(&caught)
	superadminResetMu.Lock()
	defer superadminResetMu.Unlock()
	try.Check(checkSuperadminResetContext(ctx, op))
	store := try.Value(superadminResetStore(ctx))
	try.RejectIf(store.guard != nil, platform.CodeForbidden, false, "严格模式禁用部署重置")
	candidate, missing, err := readSuperadminResetFile(store.dataRoot)
	if err != nil || missing {
		return ObserveSuperadminResetFileResult{}, err
	}
	op.OperationID = candidate.CandidateID
	try.Value(applySuperadminResetLocked(ctx, op, ApplySuperadminResetInput{Candidate: *candidate}))
	return ObserveSuperadminResetFileResult{Candidate: candidate}, nil
}

func applySuperadminResetLocked(ctx context.Context, op platform.OperationContext, input ApplySuperadminResetInput) (_ ApplySuperadminResetResult, caught error) {
	defer try.Return(&caught)
	try.Check(checkSuperadminResetContext(ctx, op))
	try.RejectIf(!validSuperadminResetCandidate(input.Candidate) || op.OperationID != input.Candidate.CandidateID, platform.CodeIntegrityError, false, "重置候选与文件哈希不一致")
	store := try.Value(superadminResetStore(ctx))
	try.RejectIf(store.guard != nil, platform.CodeForbidden, false, "严格模式禁用部署重置")
	current, missing, err := readSuperadminResetFile(store.dataRoot)
	if err != nil {
		try.RejectIf(isCode(err, platform.CodeValidation), platform.CodeIntegrityError, false, "重置文件与候选不一致")
		return ApplySuperadminResetResult{}, err
	}
	try.RejectIf(!missing && !resetFileMatches(current, input.Candidate), platform.CodeIntegrityError, false, "重置文件与候选不一致")
	account, found := try.Pair(lookupSuperadminReset(ctx, store, op, input.Candidate.FileHash))
	try.RejectIf(account.SiteID != op.Actor.SiteID, platform.CodeForbidden, false, "超管重置站点与可信scope不一致")
	if found {
		return finishSuperadminResetFile(store.dataRoot, input.Candidate.FileHash, missing)
	}
	try.RejectIf(missing, platform.CodeIntegrityError, false, "重置文件缺失且没有原回执")
	try.Map(ctx.Err(), identityContextError)
	try.Check(resetPassword(ctx, op, store, account, input.Candidate.Password, input.Candidate.FileHash))
	return finishSuperadminResetFile(store.dataRoot, input.Candidate.FileHash, false)
}

func resetPassword(ctx context.Context, op platform.OperationContext, store *Store, account superadminResetAccount, password Password, operationID platform.Hash) (caught error) {
	defer try.Return(&caught)
	resetOp := superadminResetOperation(op, account, operationID)
	try.Check(outbox.EnsureSchema(ctx, store.db))
	digest, keyID := try.Pair(privateIdentityDigest(ctx, resetOp, "applySuperadminReset", superadminResetDigestInput{FileHash: operationID}))
	hashed, err := HashPassword(ctx, resetOp, HashPasswordInput{Password: password})
	if err != nil {
		try.RejectIf(isCode(err, platform.CodeValidation), platform.CodeIntegrityError, false, "重置口令与口令规则不一致")
		return err
	}
	try.Value(commitSuperadminReset(ctx, store, resetOp, account, hashed.EncodedHash, digest, keyID))
	return nil
}

func finishSuperadminResetFile(dataRoot string, fileHash platform.Hash, missing bool) (ApplySuperadminResetResult, error) {
	if missing {
		return ApplySuperadminResetResult{Completed: true}, nil
	}
	if err := consumeSuperadminResetFile(dataRoot, fileHash); err != nil {
		return ApplySuperadminResetResult{}, err
	}
	return ApplySuperadminResetResult{Completed: true}, nil
}

func checkSuperadminResetContext(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	try.Check(checkIdentityRepositoryContext(ctx, op))
	try.RejectIf(op.CallerService != "identity" || op.Actor.Kind != "service" || !platform.ValidIdentifier(op.Actor.SiteID), platform.CodeForbidden, false, "超管重置只允许本机身份进程")
	return nil
}

func superadminResetStore(ctx context.Context) (*Store, error) {
	store, ok := identityStoreFromContext(ctx)
	if !ok || store.db == nil || store.dataRoot == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "超管重置存储尚未装配")
	}
	return store, nil
}

func validSuperadminResetCandidate(candidate ServerResetCandidate) bool {
	if !platform.ValidHash(candidate.FileHash) || candidate.CandidateID != candidate.FileHash || !validPassword(candidate.Password) {
		return false
	}
	_, err := platform.ParseTimestamp(candidate.ObservedAt)
	return err == nil
}

func resetFileMatches(file *ServerResetCandidate, given ServerResetCandidate) bool {
	if file == nil || file.FileHash != given.FileHash || file.CandidateID != given.CandidateID {
		return false
	}
	left := []byte(file.Password)
	right := []byte(given.Password)
	if len(left) != len(right) {
		clear(left)
		clear(right)
		return false
	}
	matched := subtle.ConstantTimeCompare(left, right) == 1
	clear(left)
	clear(right)
	return matched
}

func superadminResetOperation(op platform.OperationContext, account superadminResetAccount, fileHash platform.Hash) platform.OperationContext {
	op.CallerService = "identity"
	op.OperationID = fileHash
	op.Actor.Kind = "service"
	op.Actor.SiteID = account.SiteID
	op.Actor.SubjectID = account.AccountID
	op.Actor.SessionID = ""
	op.Actor.Grants = nil
	return op
}

func lookupSuperadminReset(ctx context.Context, store *Store, op platform.OperationContext, fileHash platform.Hash) (_ superadminResetAccount, _ bool, caught error) {
	defer try.Return(&caught)
	readTx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, identityDBError)
	defer readTx.Rollback()
	account := try.Value(readUniqueSuperadmin(ctx, readTx))
	resetOp := superadminResetOperation(op, account, fileHash)
	found := try.Value(readSuperadminResetReceipt(ctx, readTx, resetOp))
	return account, found, nil
}

// readSuperadminResetFile 只读取 identity 私有 control/reset-superadmin.txt。
// 权限异常沿用同一 control 区规则：拒绝符号链接、目录、硬链接和组/其他权限位。
// 合同未写死八进制模式，因此不另选具体文件权限。内容按 Password 校验且不 trim。
func readSuperadminResetFile(dataRoot string) (_ *ServerResetCandidate, _ bool, caught error) {
	defer try.Return(&caught)
	path := try.Value(superadminResetPath(dataRoot))
	if err := lifecycle.ValidatePrivatePath(path, "regular-file", true); err != nil {
		var platformErr *platform.Error
		try.RejectIf(errors.As(err, &platformErr) && platformErr.Message == "私有权威路径不可读取", platform.CodeDependencyUnavailable, true, "重置文件不可检查")
		return nil, false, platform.NewError(platform.CodeValidation, false, "重置文件类型或路径不合法")
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, true, nil
		}
		return nil, false, platform.NewError(platform.CodeDependencyUnavailable, true, "重置文件不可检查")
	}
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0, platform.CodeValidation, false, "重置文件类型或权限不合法")
	file, err := os.Open(path)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "重置文件不可读取")
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxSuperadminResetBytes+1))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "重置文件读取失败")
	defer clear(raw)
	// echo 写文件总会带一个换行，口令本身不会以换行结尾，去掉这一个再校验。
	password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	try.RejectIf(len(raw) > maxSuperadminResetBytes || !utf8.Valid(raw) || !validPassword(password), platform.CodeValidation, false, "重置文件不是合法口令")
	fileHash := platform.HashBytes(raw)
	observedAt := info.ModTime().UTC().Format(time.RFC3339Nano)
	return &ServerResetCandidate{
		CandidateID: fileHash,
		Password:    password,
		FileHash:    fileHash,
		ObservedAt:  observedAt,
	}, false, nil
}

func superadminResetPath(dataRoot string) (_ string, caught error) {
	defer try.Return(&caught)
	dir := try.Value(resetControlDir(dataRoot))
	return filepath.Join(dir, superadminResetFileName), nil
}

func resetControlDir(dataRoot string) (string, error) {
	dir := filepath.Join(filepath.Clean(dataRoot), "control")
	if err := lifecycle.ValidatePrivatePath(dir, "directory", false); err != nil {
		return "", platform.NewError(platform.CodeValidation, false, "重置文件控制目录不安全")
	}
	return dir, nil
}

// readUniqueSuperadmin 以账户权威表为准，不读取账号索引。
func readUniqueSuperadmin(ctx context.Context, query sessionQueryer) (_ superadminResetAccount, caught error) {
	defer try.Return(&caught)
	var found superadminResetAccount
	count := 0
	for rows, queryErr := range platform.Rows(query.QueryContext(ctx, `
		SELECT account_id, site_id, status
		FROM accounts WHERE is_superadmin = 1`)) {
		try.Replace(queryErr, identityDBError)
		count++
		try.RejectIf(count > 1, platform.CodeIntegrityError, false, "唯一超管权威不唯一")
		try.RejectIf(rows.Scan(&found.AccountID, &found.SiteID, &found.Status) != nil, platform.CodeIntegrityError, false, "唯一超管权威记录损坏")
	}
	try.RejectIf(count == 0, platform.CodeIntegrityError, false, "缺少唯一超管权威")
	try.RejectIf(found.Status != AccountStatusActive || !platform.ValidIdentifier(found.AccountID) || !platform.ValidIdentifier(found.SiteID), platform.CodeIntegrityError, false, "唯一超管权威不合法")
	return found, nil
}

func readSuperadminResetReceipt(ctx context.Context, query sessionQueryer, op platform.OperationContext) (_ bool, caught error) {
	defer try.Return(&caught)
	var resultHash, state string
	var raw sql.NullString
	err := query.QueryRowContext(ctx, `
		SELECT result_hash, state, result_json
		FROM operation_receipts
		WHERE site_id = ? AND actor_id = ? AND operation_id = ?`,
		op.Actor.SiteID, op.Actor.SubjectID, op.OperationID).Scan(&resultHash, &state, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	try.Replace(err, identityDBError)
	try.RejectIf(state != "committed" || !raw.Valid || platform.HashBytes([]byte(raw.String)) != resultHash, platform.CodeIntegrityError, false, "超管重置回执不一致")
	var result ApplySuperadminResetResult
	try.RejectIf(json.Unmarshal([]byte(raw.String), &result) != nil || !result.Completed, platform.CodeIntegrityError, false, "超管重置回执不一致")
	return true, nil
}

func commitSuperadminReset(ctx context.Context, store *Store, op platform.OperationContext, account superadminResetAccount, encodedHash, digest, keyID string) (_ bool, caught error) {
	defer try.Return(&caught)
	store.accountMu.Lock()
	defer store.accountMu.Unlock()
	tx, err := store.db.BeginTx(ctx, nil)
	try.Replace(err, identityDBError)
	defer tx.Rollback()
	current := try.Value(readUniqueSuperadmin(ctx, tx))
	try.RejectIf(current.AccountID != account.AccountID || current.SiteID != account.SiteID, platform.CodeIntegrityError, false, "唯一超管权威已变化")
	if found := try.Value(readSuperadminResetReceipt(ctx, tx, op)); found {
		return true, nil
	}
	var revision platform.Revision
	err = tx.QueryRowContext(ctx, `SELECT credential_revision FROM credentials WHERE account_id = ?`, account.AccountID).Scan(&revision)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeIntegrityError, false, "超管凭据权威缺失")
	try.Replace(err, identityDBError)
	changed, err := tx.ExecContext(ctx, `
		UPDATE credentials
		SET password_hash = ?, credential_revision = credential_revision + 1
		WHERE account_id = ? AND credential_revision = ?`, encodedHash, account.AccountID, revision)
	try.Replace(err, identityDBError)
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		return false, platform.NewError(platform.CodeDependencyUnavailable, true, "超管凭据版本已变化")
	}
	// 账号索引直接读取账号表，不包含强改标记。
	changed, err = tx.ExecContext(ctx, `
		UPDATE accounts
		SET must_change_password = 1, updated_at = ?
		WHERE account_id = ? AND site_id = ? AND is_superadmin = 1 AND status = ?`,
		platform.Now(), account.AccountID, account.SiteID, AccountStatusActive)
	try.Replace(err, identityDBError)
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		return false, platform.NewError(platform.CodeIntegrityError, false, "唯一超管权威无法更新")
	}
	try.Value(RevokeAllSessions(WithIdentityTransaction(ctx, tx), op, RevokeAllSessionsInput{AccountID: account.AccountID, Reason: "server_reset"}))
	try.Check(saveIdentityReceipt(ctx, op, tx, digest, keyID, ApplySuperadminResetResult{Completed: true}))
	try.Replace(tx.Commit(), identityDBError)
	return false, nil
}

// consumeSuperadminResetFile 在回执提交后只删除哈希仍匹配的固定文件。
// 文件已消失视为消费完成；哈希或类型变化时保留文件，避免删掉新的重置请求。
func consumeSuperadminResetFile(dataRoot string, fileHash platform.Hash) (caught error) {
	defer try.Return(&caught)
	candidate, missing, err := readSuperadminResetFile(dataRoot)
	if missing {
		return nil
	}
	if err != nil {
		try.RejectIf(isCode(err, platform.CodeValidation), platform.CodeIntegrityError, false, "重置文件不能按原哈希删除")
		return err
	}
	try.RejectIf(candidate.FileHash != fileHash, platform.CodeIntegrityError, false, "重置文件哈希已变化")
	path := try.Value(superadminResetPath(dataRoot))
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return platform.NewError(platform.CodeDependencyUnavailable, true, "重置文件不可检查")
	}
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0, platform.CodeIntegrityError, false, "重置文件类型或权限不合法")
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return platform.NewError(platform.CodeDependencyUnavailable, true, "重置文件删除失败")
	}
	return nil
}

// NewBackgroundTasks 只返回具有真实运行权威和Admission scope的入口。
// 完整启动装配在保护接口冻结后调用；缺任一依赖时不登记后台任务。
func NewBackgroundTasks(store *Store, siteConfig platform.SiteConfigClient, admission *lifecycle.Admission, publisher platform.EventPublisher, dataEpoch platform.Identifier, session SessionRuntime) ([]platform.BackgroundTask, error) {
	if store == nil || store.db == nil || siteConfig == nil || admission == nil || publisher == nil || !platform.ValidIdentifier(dataEpoch) {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "身份后台任务真实运行依赖尚未装配")
	}
	tasks := []platform.BackgroundTask{
		{
			Name: "identity.outbox",
			Run: func(ctx context.Context) error {
				return runOutboxRelay(ctx, store, siteConfig, admission, publisher, dataEpoch)
			},
		},
	}
	if store.guard == nil {
		tasks = append(tasks, platform.BackgroundTask{Name: "identity.superadmin-reset", Run: func(ctx context.Context) error {
			return runSuperadminResetObserver(ctx, store, admission, dataEpoch, session)
		}})
	}
	return tasks, nil
}

// runSuperadminResetObserver 先用只读发现取得唯一超管所属站点，再把真实
// identity 操作放入公共恢复循环；业务文件读取和凭据写入仅在本批准入期间执行。
func runSuperadminResetObserver(ctx context.Context, store *Store, admission *lifecycle.Admission, dataEpoch platform.Identifier, session SessionRuntime) (caught error) {
	defer try.Return(&caught)
	siteID := try.Value(waitForIdentitySite(ctx, store, superadminResetInterval))
	if ctx.Err() != nil {
		return nil
	}
	return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{
		AdmitBatch: admission.AdmitBusiness,
		PollMillis: int(superadminResetInterval / time.Millisecond),
		Runtime:    admission.WriteRuntime,
		Recover: func(work context.Context) error {
			op := platform.BackgroundOperation("identity", siteID, dataEpoch, time.Now().UTC().Add(time.Minute))
			// 重置要按本域签名密钥算回执摘要，和 HTTP 入口一样带上会话运行配置。
			work = WithSessionRuntime(WithIdentityStore(platform.WithOperationContext(work, op), store), session)
			if reset := store.deployReset; reset != nil {
				if err := checkSuperadminResetContext(work, op); err != nil {
					return err
				}
				account, found, err := lookupSuperadminReset(work, store, op, reset.operationID)
				if err != nil {
					return err
				}
				if account.SiteID != siteID {
					return platform.NewError(platform.CodeForbidden, false, "重置账号不属于当前站点")
				}
				if !found {
					if err := resetPassword(work, op, store, account, reset.password, reset.operationID); err != nil {
						return err
					}
				}
				store.deployReset = nil
				return nil
			}
			_, err := ObserveSuperadminResetFile(work, op, ObserveSuperadminResetFileInput{})
			return err
		},
	})
}

// runOutboxRelay 只负责把单批RelayOutbox交给公共恢复循环调度；
// 轮询、批次准入、运行权威与写窗口均由platform实现。
func runOutboxRelay(ctx context.Context, store *Store, siteConfig platform.SiteConfigClient, admission *lifecycle.Admission, publisher platform.EventPublisher, dataEpoch platform.Identifier) (caught error) {
	defer try.Return(&caught)
	siteID := try.Value(waitForIdentitySite(ctx, store, outboxRelayInterval))
	if ctx.Err() != nil {
		return nil
	}
	return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{
		AdmitBatch: admission.AdmitBusiness,
		PollMillis: int(outboxRelayInterval / time.Millisecond),
		Runtime:    admission.WriteRuntime,
		Recover: func(work context.Context) error {
			op := platform.BackgroundOperation("identity", siteID, dataEpoch, time.Now().UTC().Add(time.Minute))
			relayCtx := WithRelayRuntime(platform.WithOperationContext(work, op), store, publisher, admission, siteConfig)
			_, err := RelayOutbox(relayCtx, op, RelayOutboxInput{BatchLimit: outboxRelayBatchLimit})
			return err
		},
	})
}

// waitForIdentitySite 只做本域权威读取，不触碰reset文件或产生业务写入。
// 超管出现后其站点身份不可变，因此后续真实后台循环可固定绑定该scope。
func waitForIdentitySite(ctx context.Context, store *Store, interval time.Duration) (_ platform.Identifier, caught error) {
	defer try.Return(&caught)
	for {
		var count int
		try.Replace(store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE is_superadmin = 1`).Scan(&count), identityDBError)
		switch count {
		case 0:
		case 1:
			account := try.Value(readUniqueSuperadmin(ctx, store.db))
			return account.SiteID, nil
		default:
			return "", platform.NewError(platform.CodeIntegrityError, false, "唯一超管权威不唯一")
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", nil
		case <-timer.C:
		}
	}
}

func identityContextError(err error) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(errors.Is(err, context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "身份操作已超过期限")
	try.RejectIf(errors.Is(err, context.Canceled), platform.CodeCancelled, true, "身份操作已取消")
	return platform.NewError(platform.CodeDependencyUnavailable, true, "身份操作上下文不可用")
}
