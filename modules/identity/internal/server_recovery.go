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
	"sort"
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
	accountIndexFileName    = "account-index.json"
	superadminResetFileName = "reset-superadmin.txt"
	maxAccountIndexBytes    = 16 << 20
	maxIndexedAccounts      = 10000
	maxSuperadminResetBytes = passwordMaxRunes * utf8.UTFMax
	superadminResetInterval = 5000 * time.Millisecond
	outboxRelayInterval     = 1000 * time.Millisecond
	outboxRelayBatchLimit   = 100
)

var (
	accountIndexWriteMu sync.Mutex
	superadminResetMu   sync.Mutex
)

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

// WriteAccountIndexInput 是维持服务器查账号能力的输入。
type WriteAccountIndexInput struct {
	Accounts []Account         `json:"accounts"`
	Revision platform.Revision `json:"revision"`
}

// WriteAccountIndexResult 是维持服务器查账号能力的结果。
type WriteAccountIndexResult struct {
	Index AccountIndex `json:"index"`
}

// AccountIndex 是control/account-index.json的脱敏内容。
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

// ReadServerAccountIndex 读取并核对固定私有control索引。索引过期时从
// active/identity.db的权威accounts表重建；无论读取还是重建都不输出口令哈希。
func ReadServerAccountIndex(ctx context.Context, op OperationContext, input ReadServerAccountIndexInput) (_ ReadServerAccountIndexResult, caught error) {
	defer try.Return(&caught)
	state := try.Value(accountIndexContext(ctx, op, false))

	index, _, err := readAccountIndexFile(state.dataRoot)
	missing := false
	if err != nil {
		// 固定索引文件尚不存在等同于最滞后的索引，由权威表首次建立；
		// 其他读取失败（损坏、权限不安全等）仍按原错误拒绝。
		if !isCode(err, platform.CodeDependencyUnavailable) || !accountIndexFileMissing(state.dataRoot) {
			return ReadServerAccountIndexResult{}, err
		}
		missing = true
	}
	authority, err := readAccountAuthority(ctx, state.dataRoot)
	try.Check(err)
	if !missing && accountIndexMatchesAuthority(index, authority) {
		return ReadServerAccountIndexResult{Index: index}, nil
	}

	// 只在索引缺失或结构完整但水位落后于权威表时重建；损坏索引在
	// 上面的读取阶段已经返回INTEGRITY_ERROR，不把未知状态当作允许。
	try.RejectIf(!missing && index.Revision > authority.revision, platform.CodeIntegrityError, false, "账号索引revision领先权威记录")
	rebuilt, err := WriteAccountIndex(ctx, op, WriteAccountIndexInput{
		Accounts: authority.accounts,
		Revision: authority.revision,
	})
	try.Check(err)
	return ReadServerAccountIndexResult{Index: rebuilt.Index}, nil
}

// WriteAccountIndex 从完整账号元数据中抽取最小索引，并以同目录临时文件、
// fsync、rename、目录fsync的顺序提交。低revision永不覆盖较新的索引。
func WriteAccountIndex(ctx context.Context, op OperationContext, input WriteAccountIndexInput) (_ WriteAccountIndexResult, caught error) {
	defer try.Return(&caught)
	accountIndexWriteMu.Lock()
	defer accountIndexWriteMu.Unlock()
	state := try.Value(accountIndexContext(ctx, op, true))
	index, encoded := try.Pair(encodeAccountIndex(input))

	controlDir := try.Value(ensurePrivateControlDir(state.dataRoot))
	path := filepath.Join(controlDir, accountIndexFileName)
	current, _, readErr := readAccountIndexFile(state.dataRoot)
	if readErr != nil && !isCode(readErr, platform.CodeDependencyUnavailable) {
		return WriteAccountIndexResult{}, readErr
	}
	if readErr == nil {
		if current.Revision > index.Revision {
			return WriteAccountIndexResult{Index: current}, nil
		}
		if current.Revision == index.Revision {
			canonicalCurrent, marshalErr := json.MarshalIndent(current, "", "  ")
			try.RejectIf(marshalErr != nil, platform.CodeIntegrityError, false, "现有账号索引不可编码")
			canonicalCurrent = append(canonicalCurrent, '\n')
			if string(canonicalCurrent) == string(encoded) || platform.HashBytes(canonicalCurrent) == platform.HashBytes(encoded) {
				return WriteAccountIndexResult{Index: current}, nil
			}
			return WriteAccountIndexResult{}, platform.NewError(platform.CodeIntegrityError, false, "同revision账号索引内容不一致")
		}
	} else if isCode(readErr, platform.CodeDependencyUnavailable) {
		// readAccountIndexFile将缺失文件也映射为DEPENDENCY_UNAVAILABLE；
		// 只有固定文件不存在时才允许首次建立。
		if _, statErr := os.Stat(path); statErr == nil || !os.IsNotExist(statErr) {
			return WriteAccountIndexResult{}, readErr
		}
	}

	try.Check(contextOperationError(ctx, op))
	temporary, err := os.CreateTemp(controlDir, ".account-index-*.tmp")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账号索引临时文件不可创建")
	temporaryName := temporary.Name()
	keepTemporary := true
	defer func() {
		if keepTemporary {
			_ = os.Remove(temporaryName)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return WriteAccountIndexResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "账号索引权限不可设置")
	}
	if _, err := temporary.Write(encoded); err != nil {
		_ = temporary.Close()
		return WriteAccountIndexResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "账号索引临时文件不可写入")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return WriteAccountIndexResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "账号索引fsync失败")
	}
	try.RejectIf(temporary.Close() != nil, platform.CodeDependencyUnavailable, true, "账号索引临时文件不可关闭")
	try.Check(contextOperationError(ctx, op))
	try.RejectIf(os.Rename(temporaryName, path) != nil, platform.CodeDependencyUnavailable, true, "账号索引替换失败")
	keepTemporary = false
	directory, err := os.Open(controlDir)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账号索引目录不可打开")
	syncErr := directory.Sync()
	closeErr := directory.Close()
	try.RejectIf(syncErr != nil || closeErr != nil, platform.CodeDependencyUnavailable, true, "账号索引目录fsync失败")
	return WriteAccountIndexResult{Index: index}, nil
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

// readAccountAuthorityQuery 可读取同一未提交账号事务，供提交前索引编码上限核对。
func readAccountAuthorityQuery(ctx context.Context, query sessionQueryer) (_ accountAuthority, caught error) {
	defer try.Return(&caught)
	rows, err := query.QueryContext(ctx, `SELECT account_id, account_name, is_superadmin, status, revision FROM accounts ORDER BY account_id`)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账号权威记录不可读")
	defer rows.Close()
	result := accountAuthority{accounts: make([]Account, 0)}
	seenIDs := map[string]struct{}{}
	seenNames := map[string]struct{}{}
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
		try.RejectIf(validateIndexAccount(account, seenIDs, seenNames) != nil, platform.CodeIntegrityError, false, "账号权威记录不合法")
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

func accountIndexContext(ctx context.Context, op OperationContext, writing bool) (_ serverAccountIndexContext, caught error) {
	defer try.Return(&caught)
	try.Check(contextOperationError(ctx, op))
	state, ok := ctx.Value(serverAccountIndexContextKey{}).(serverAccountIndexContext)
	try.RejectIf(!ok || !filepath.IsAbs(state.dataRoot) || !platform.ValidIdentifier(state.dataEpoch) || state.phase == "", platform.CodeDependencyUnavailable, true, "账号索引运行权威未装配")
	try.RejectIf(state.dataEpoch != op.DataEpoch, platform.CodeVersionMismatch, true, "账号索引数据代次不一致")
	try.RejectIf(writing && (state.maintenance || state.phase != platform.PhaseRunning), platform.CodeLocked, true, "恢复或维护期间禁止写账号索引")
	return state, nil
}

func contextOperationError(ctx context.Context, op OperationContext) (caught error) {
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

func buildAccountIndex(input WriteAccountIndexInput) (_ AccountIndex, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Revision < 0 || len(input.Accounts) < 1 || len(input.Accounts) > maxIndexedAccounts, platform.CodeValidation, false, "账号索引输入范围不合法")
	ids := map[string]struct{}{}
	names := map[string]struct{}{}
	entries := make([]AccountIndexEntry, 0, len(input.Accounts))
	for _, account := range input.Accounts {
		try.Check(validateIndexAccount(account, ids, names))
		entries = append(entries, AccountIndexEntry{
			AccountID:    account.AccountID,
			AccountName:  account.AccountName,
			IsSuperadmin: account.IsSuperadmin,
			Status:       account.Status,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].AccountID < entries[j].AccountID })
	return AccountIndex{Revision: input.Revision, Accounts: entries}, nil
}

func validateIndexAccount(account Account, ids, names map[string]struct{}) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!platform.ValidIdentifier(account.AccountID) || account.AccountName == "" || !validAccountStatus(account.Status) || account.Revision < 0, platform.CodeValidation, false, "账号索引账号元数据不合法")
	normalized, err := NormalizeAccountName(NormalizeAccountNameInput{AccountName: account.AccountName})
	try.RejectIf(err != nil || normalized.Normalized != account.AccountName, platform.CodeIntegrityError, false, "账号索引账号名不合法")
	if _, exists := ids[account.AccountID]; exists {
		return platform.NewError(platform.CodeIntegrityError, false, "账号索引包含重复账户")
	}
	if _, exists := names[account.AccountName]; exists {
		return platform.NewError(platform.CodeIntegrityError, false, "账号索引包含重复账号名")
	}
	ids[account.AccountID] = struct{}{}
	names[account.AccountName] = struct{}{}
	return nil
}

func accountIndexMatchesAuthority(index AccountIndex, authority accountAuthority) bool {
	if index.Revision != authority.revision || len(index.Accounts) != len(authority.accounts) {
		return false
	}
	expected, err := buildAccountIndex(WriteAccountIndexInput{Accounts: authority.accounts, Revision: authority.revision})
	if err != nil {
		return false
	}
	left, _ := json.Marshal(index)
	right, _ := json.Marshal(expected)
	return string(left) == string(right)
}

func readAccountIndexFile(dataRoot string) (_ AccountIndex, _ []byte, caught error) {
	defer try.Return(&caught)
	controlDir := try.Value(checkPrivateControlDir(dataRoot))
	path := filepath.Join(controlDir, accountIndexFileName)
	info, err := os.Lstat(path)
	if err != nil {
		try.RejectIf(os.IsNotExist(err), platform.CodeDependencyUnavailable, true, "账号索引不存在")
		return AccountIndex{}, nil, platform.NewError(platform.CodeDependencyUnavailable, true, "账号索引不可检查")
	}
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0, platform.CodeIntegrityError, false, "账号索引文件权限或类型不合法")
	file, err := os.Open(path)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账号索引不可读取")
	defer file.Close()
	limited := io.LimitReader(file, maxAccountIndexBytes+1)
	raw, err := io.ReadAll(limited)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "账号索引读取失败")
	try.RejectIf(len(raw) > maxAccountIndexBytes, platform.CodeIntegrityError, false, "账号索引过大")
	try.RejectIf(!utf8.Valid(raw), platform.CodeIntegrityError, false, "账号索引不是有效UTF-8")
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	var index AccountIndex
	try.RejectIf(decoder.Decode(&index) != nil, platform.CodeIntegrityError, false, "账号索引格式不合法")
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return AccountIndex{}, nil, platform.NewError(platform.CodeIntegrityError, false, "账号索引包含多余内容")
	}
	try.RejectIf(validateAccountIndex(index) != nil, platform.CodeIntegrityError, false, "账号索引内容不合法")
	return index, raw, nil
}

func validateAccountIndex(index AccountIndex) error {
	if index.Revision < 0 || len(index.Accounts) < 1 || len(index.Accounts) > maxIndexedAccounts {
		return errors.New("账号索引范围不合法")
	}
	ids := map[string]struct{}{}
	names := map[string]struct{}{}
	superadminCount := 0
	for _, entry := range index.Accounts {
		if err := validateIndexAccount(Account{
			AccountID:    entry.AccountID,
			AccountName:  entry.AccountName,
			IsSuperadmin: entry.IsSuperadmin,
			Status:       entry.Status,
		}, ids, names); err != nil {
			return err
		}
		if entry.IsSuperadmin {
			superadminCount++
		}
	}
	if superadminCount != 1 {
		return errors.New("账号索引超管数量不合法")
	}
	return nil
}

func ensurePrivateControlDir(dataRoot string) (_ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!filepath.IsAbs(dataRoot), platform.CodeValidation, false, "账号索引数据根不合法")
	controlDir := filepath.Join(filepath.Clean(dataRoot), "control")
	try.RejectIf(os.MkdirAll(controlDir, 0o700) != nil, platform.CodeDependencyUnavailable, true, "账号索引控制目录不可建立")
	info, err := os.Lstat(controlDir)
	try.RejectIf(err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0o077 != 0, platform.CodeIntegrityError, false, "账号索引控制目录不安全")
	return controlDir, nil
}

func checkPrivateControlDir(dataRoot string) (_ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!filepath.IsAbs(dataRoot), platform.CodeValidation, false, "账号索引数据根不合法")
	controlDir := filepath.Join(filepath.Clean(dataRoot), "control")
	info, err := os.Lstat(controlDir)
	if err != nil {
		try.RejectIf(os.IsNotExist(err), platform.CodeDependencyUnavailable, true, "账号索引控制目录不存在")
		return "", platform.NewError(platform.CodeDependencyUnavailable, true, "账号索引控制目录不可检查")
	}
	try.RejectIf(info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0o077 != 0, platform.CodeIntegrityError, false, "账号索引控制目录不安全")
	return controlDir, nil
}

// accountIndexFileMissing 判断固定索引文件（或其control目录）尚未建立。
func accountIndexFileMissing(dataRoot string) bool {
	_, err := os.Lstat(filepath.Join(filepath.Clean(dataRoot), "control", accountIndexFileName))
	return os.IsNotExist(err)
}

func isCode(err error, code string) bool {
	var platformErr *platform.Error
	return errors.As(err, &platformErr) && platformErr.Code == code
}

// encodeAccountIndex 由提交前检查与实际安装共用唯一编码和大小约束。
func encodeAccountIndex(input WriteAccountIndexInput) (_ AccountIndex, _ []byte, caught error) {
	defer try.Return(&caught)
	index := try.Value(buildAccountIndex(input))
	raw, err := json.MarshalIndent(index, "", "  ")
	try.RejectIf(err != nil, platform.CodeInternal, false, "账号索引不可编码")
	raw = append(raw, '\n')
	try.RejectIf(len(raw) > maxAccountIndexBytes, platform.CodeRateLimited, false, "账号索引达到容量上限")
	return index, raw, nil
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
	AccountID platform.Identifier
	SiteID    platform.Identifier
	Status    AccountStatus
}

type superadminResetDigestInput struct {
	FileHash platform.Hash `json:"fileHash"`
}

// ObserveSuperadminResetFile 持锁检查重置文件并应用通过校验的候选凭据。
func ObserveSuperadminResetFile(ctx context.Context, op OperationContext, input ObserveSuperadminResetFileInput) (_ ObserveSuperadminResetFileResult, caught error) {
	defer try.Return(&caught)
	superadminResetMu.Lock()
	defer superadminResetMu.Unlock()
	try.Check(checkSuperadminResetContext(ctx, op))
	store := try.Value(superadminResetStore(ctx))
	candidate, missing, err := readSuperadminResetFile(store.dataRoot)
	if err != nil || missing {
		return ObserveSuperadminResetFileResult{}, err
	}
	op.OperationID = candidate.CandidateID
	if _, err := applySuperadminResetLocked(ctx, op, ApplySuperadminResetInput{Candidate: *candidate}); err != nil {
		return ObserveSuperadminResetFileResult{}, err
	}
	return ObserveSuperadminResetFileResult{Candidate: candidate}, nil
}

func applySuperadminResetLocked(ctx context.Context, op OperationContext, input ApplySuperadminResetInput) (_ ApplySuperadminResetResult, caught error) {
	defer try.Return(&caught)
	try.Check(checkSuperadminResetContext(ctx, op))
	try.RejectIf(!validSuperadminResetCandidate(input.Candidate) || op.OperationID != input.Candidate.CandidateID, platform.CodeIntegrityError, false, "重置候选与文件哈希不一致")
	store := try.Value(superadminResetStore(ctx))
	current, missing, err := readSuperadminResetFile(store.dataRoot)
	if err != nil {
		try.RejectIf(isCode(err, platform.CodeValidation), platform.CodeIntegrityError, false, "重置文件与候选不一致")
		return ApplySuperadminResetResult{}, err
	}
	try.RejectIf(!missing && !resetFileMatches(current, input.Candidate), platform.CodeIntegrityError, false, "重置文件与候选不一致")
	account, found, err := lookupSuperadminReset(ctx, store, op, input.Candidate.FileHash)
	try.Check(err)
	try.RejectIf(account.SiteID != op.Actor.SiteID, platform.CodeForbidden, false, "超管重置站点与可信scope不一致")
	if found {
		return finishSuperadminResetFile(store.dataRoot, input.Candidate.FileHash, missing)
	}
	try.RejectIf(missing, platform.CodeIntegrityError, false, "重置文件缺失且没有原回执")
	try.Map(ctx.Err(), identityContextError)
	resetOp := superadminResetOperation(op, account, input.Candidate.FileHash)
	try.Check(outbox.EnsureSchema(ctx, store.db))
	digest, keyID, err := privateIdentityDigest(ctx, resetOp, "applySuperadminReset", superadminResetDigestInput{FileHash: input.Candidate.FileHash})
	try.Check(err)
	hashed, err := HashPassword(ctx, resetOp, HashPasswordInput{Password: input.Candidate.Password})
	if err != nil {
		try.RejectIf(isCode(err, platform.CodeValidation), platform.CodeIntegrityError, false, "重置口令与口令规则不一致")
		return ApplySuperadminResetResult{}, err
	}
	alreadyDone, err := commitSuperadminReset(ctx, store, resetOp, account, hashed.EncodedHash, digest, keyID)
	try.Check(err)
	if alreadyDone {
		return finishSuperadminResetFile(store.dataRoot, input.Candidate.FileHash, false)
	}
	try.Check(consumeSuperadminResetFile(store.dataRoot, input.Candidate.FileHash))
	return ApplySuperadminResetResult{Completed: true}, nil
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

func checkSuperadminResetContext(ctx context.Context, op OperationContext) (caught error) {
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

func superadminResetOperation(op OperationContext, account superadminResetAccount, fileHash platform.Hash) OperationContext {
	op.CallerService = "identity"
	op.OperationID = fileHash
	op.Actor.Kind = "service"
	op.Actor.SiteID = account.SiteID
	op.Actor.SubjectID = account.AccountID
	op.Actor.SessionID = ""
	op.Actor.Grants = nil
	return op
}

func lookupSuperadminReset(ctx context.Context, store *Store, op OperationContext, fileHash platform.Hash) (_ superadminResetAccount, _ bool, caught error) {
	defer try.Return(&caught)
	readTx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Replace(err, identityDBError)
	defer readTx.Rollback()
	account, err := readUniqueSuperadmin(ctx, readTx)
	try.Check(err)
	resetOp := superadminResetOperation(op, account, fileHash)
	found, err := readSuperadminResetReceipt(ctx, readTx, resetOp)
	try.Check(err)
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
	try.RejectIf(len(raw) > maxSuperadminResetBytes || !utf8.Valid(raw) || !validPassword(string(raw)), platform.CodeValidation, false, "重置文件不是合法口令")
	fileHash := platform.HashBytes(raw)
	observedAt := info.ModTime().UTC().Format(time.RFC3339Nano)
	return &ServerResetCandidate{
		CandidateID: fileHash,
		Password:    string(raw),
		FileHash:    fileHash,
		ObservedAt:  observedAt,
	}, false, nil
}

func superadminResetPath(dataRoot string) (string, error) {
	dir, err := resetControlDir(dataRoot)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, superadminResetFileName), nil
}

func resetControlDir(dataRoot string) (string, error) {
	dir, err := checkPrivateControlDir(dataRoot)
	if err == nil {
		return dir, nil
	}
	if isCode(err, platform.CodeDependencyUnavailable) {
		return "", platform.NewError(platform.CodeDependencyUnavailable, true, "重置文件控制目录不可用")
	}
	return "", platform.NewError(platform.CodeValidation, false, "重置文件控制目录不安全")
}

// readUniqueSuperadmin 以账户权威表为准，不读取账号索引。
func readUniqueSuperadmin(ctx context.Context, query sessionQueryer) (_ superadminResetAccount, caught error) {
	defer try.Return(&caught)
	rows, err := query.QueryContext(ctx, `
		SELECT account_id, site_id, status
		FROM accounts WHERE is_superadmin = 1`)
	try.Replace(err, identityDBError)
	defer rows.Close()
	var found superadminResetAccount
	count := 0
	for rows.Next() {
		count++
		try.RejectIf(count > 1, platform.CodeIntegrityError, false, "唯一超管权威不唯一")
		try.RejectIf(rows.Scan(&found.AccountID, &found.SiteID, &found.Status) != nil, platform.CodeIntegrityError, false, "唯一超管权威记录损坏")
	}
	try.Replace(rows.Err(), identityDBError)
	try.RejectIf(count == 0, platform.CodeIntegrityError, false, "缺少唯一超管权威")
	try.RejectIf(found.Status != AccountStatusActive || !platform.ValidIdentifier(found.AccountID) || !platform.ValidIdentifier(found.SiteID), platform.CodeIntegrityError, false, "唯一超管权威不合法")
	return found, nil
}

func readSuperadminResetReceipt(ctx context.Context, query sessionQueryer, op OperationContext) (_ bool, caught error) {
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

func commitSuperadminReset(ctx context.Context, store *Store, op OperationContext, account superadminResetAccount, encodedHash, digest, keyID string) (_ bool, caught error) {
	defer try.Return(&caught)
	store.accountMu.Lock()
	defer store.accountMu.Unlock()
	tx, err := store.db.BeginTx(ctx, nil)
	try.Replace(err, identityDBError)
	defer tx.Rollback()
	current, err := readUniqueSuperadmin(ctx, tx)
	try.Check(err)
	try.RejectIf(current.AccountID != account.AccountID || current.SiteID != account.SiteID, platform.CodeIntegrityError, false, "唯一超管权威已变化")
	found, err := readSuperadminResetReceipt(ctx, tx, op)
	try.Check(err)
	if found {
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
	// 索引不含强改标记。不提升账户 revision，避免一次口令恢复改写账号索引。
	changed, err = tx.ExecContext(ctx, `
		UPDATE accounts
		SET must_change_password = 1, updated_at = ?
		WHERE account_id = ? AND site_id = ? AND is_superadmin = 1 AND status = ?`,
		platform.Now(), account.AccountID, account.SiteID, AccountStatusActive)
	try.Replace(err, identityDBError)
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		return false, platform.NewError(platform.CodeIntegrityError, false, "唯一超管权威无法更新")
	}
	if _, err := RevokeAllSessions(WithIdentityTransaction(ctx, tx), op, RevokeAllSessionsInput{AccountID: account.AccountID, Reason: "server_reset"}); err != nil {
		return false, err
	}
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
	path, err := superadminResetPath(dataRoot)
	try.Check(err)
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
func NewBackgroundTasks(store *Store, siteConfig platform.SiteConfigClient, admission *lifecycle.Admission, publisher platform.EventPublisher, dataEpoch platform.Identifier) ([]platform.BackgroundTask, error) {
	if store == nil || store.db == nil || siteConfig == nil || admission == nil || publisher == nil || !platform.ValidIdentifier(dataEpoch) {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "身份后台任务真实运行依赖尚未装配")
	}
	return []platform.BackgroundTask{
		{
			Name: "identity.superadmin-reset",
			Run: func(ctx context.Context) error {
				return runSuperadminResetObserver(ctx, store, admission, dataEpoch)
			},
		},
		{
			Name: "identity.outbox",
			Run: func(ctx context.Context) error {
				return runOutboxRelay(ctx, store, siteConfig, admission, publisher, dataEpoch)
			},
		},
	}, nil
}

// runSuperadminResetObserver 先用只读发现取得唯一超管所属站点，再把真实
// identity 操作放入公共恢复循环；业务文件读取和凭据写入仅在本批准入期间执行。
func runSuperadminResetObserver(ctx context.Context, store *Store, admission *lifecycle.Admission, dataEpoch platform.Identifier) error {
	siteID, err := waitForIdentitySite(ctx, store, superadminResetInterval)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	op := identityBackgroundOperation(siteID, dataEpoch, time.Now().UTC().Add(time.Minute))
	return lifecycle.RunRecoveryLoop(platform.WithOperationContext(ctx, op), platform.RecoveryLoopConfig{
		AdmitBatch: admission.AdmitBusiness,
		PollMillis: int(superadminResetInterval / time.Millisecond),
		Runtime:    admission.WriteRuntime,
		Recover: func(work context.Context) error {
			op, ok := platform.OperationContextFrom(work)
			if !ok {
				return platform.NewError(platform.CodeDependencyUnavailable, true, "超管重置后台缺少受信操作上下文")
			}
			work = WithIdentityStore(work, store)
			_, err := ObserveSuperadminResetFile(work, op, ObserveSuperadminResetFileInput{})
			return err
		},
	})
}

// runOutboxRelay 只负责把单批RelayOutbox交给公共恢复循环调度；
// 轮询、批次准入、运行权威与写窗口均由platform实现。
func runOutboxRelay(ctx context.Context, store *Store, siteConfig platform.SiteConfigClient, admission *lifecycle.Admission, publisher platform.EventPublisher, dataEpoch platform.Identifier) error {
	siteID, err := waitForIdentitySite(ctx, store, outboxRelayInterval)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	op := identityBackgroundOperation(siteID, dataEpoch, time.Now().UTC().Add(time.Minute))
	return lifecycle.RunRecoveryLoop(platform.WithOperationContext(ctx, op), platform.RecoveryLoopConfig{
		AdmitBatch: admission.AdmitBusiness,
		PollMillis: int(outboxRelayInterval / time.Millisecond),
		Runtime:    admission.WriteRuntime,
		Recover: func(work context.Context) error {
			op, ok := platform.OperationContextFrom(work)
			if !ok {
				return platform.NewError(platform.CodeDependencyUnavailable, true, "outbox后台缺少受信操作上下文")
			}
			relayCtx := WithRelayRuntime(work, store, publisher, admission, siteConfig)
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

func identityBackgroundOperation(siteID, dataEpoch platform.Identifier, deadline time.Time) platform.OperationContext {
	operationID := platform.NewIdentifier()
	deadlineString := deadline.UTC().Format(time.RFC3339Nano)
	return platform.OperationContext{
		RequestID:       operationID,
		OperationID:     operationID,
		RootOperationID: operationID,
		CallerService:   "identity",
		Actor: platform.AuthContext{
			SubjectID: "identity",
			Kind:      "service",
			SiteID:    siteID,
			Grants:    []string{},
			ExpiresAt: deadlineString,
		},
		Deadline:  deadlineString,
		DataEpoch: dataEpoch,
	}
}

func identityContextError(err error) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(errors.Is(err, context.DeadlineExceeded), platform.CodeDeadlineExceeded, true, "身份操作已超过期限")
	try.RejectIf(errors.Is(err, context.Canceled), platform.CodeCancelled, true, "身份操作已取消")
	return platform.NewError(platform.CodeDependencyUnavailable, true, "身份操作上下文不可用")
}
