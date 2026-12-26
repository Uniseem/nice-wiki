package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

// 严格模式把超管凭据的校验值放在业务库之外。仅凭 SQLite 写权限不能为新口令生成可信记录。
const (
	adminGuardFile = "strict-admin.json"
	adminGuardLock = "strict-admin.lock"
)

type deploymentReset struct {
	password    Password
	operationID platform.Hash
}

type adminGuard struct {
	mu      sync.Mutex
	current string
}

type adminGuardRecord struct {
	Current string `json:"current"`
	Pending string `json:"pending,omitempty"`
}

// ConfigureAdmin 在开放登录和启动观察任务前确定模式。已有严格记录的站点不能通过重建容器降级。
func (s *Store) ConfigureAdmin(ctx context.Context, mode string, key platform.SigningKey) (caught error) {
	defer try.Return(&caught)
	if mode == "" {
		mode = os.Getenv("NW_ADMIN_MODE")
	}
	try.RejectIf(mode != "" && mode != "standard" && mode != "strict", platform.CodeValidation, false, "NW_ADMIN_MODE 只能是 standard 或 strict")
	password := os.Getenv("NW_ADMIN_RESET_PASSWORD")
	if password != "" {
		try.Check(os.Unsetenv("NW_ADMIN_RESET_PASSWORD"))
	}
	dir := try.Value(resetControlDir(s.dataRoot))
	root := try.Value(lifecycle.OpenPrivateDirectory(dir, false))
	defer root.Close()
	info, err := root.Lstat(adminGuardFile)
	missing := errors.Is(err, os.ErrNotExist)
	try.RejectIf(err != nil && !missing, platform.CodeIntegrityError, false, "无法检查严格模式记录")
	// 单独保留锁定标志，校验记录丢失时不能把现有数据库当作首次启用的可信来源。
	_, lockErr := root.Lstat(adminGuardLock)
	noLock := errors.Is(lockErr, os.ErrNotExist)
	try.RejectIf(lockErr != nil && !noLock, platform.CodeIntegrityError, false, "无法检查严格模式标志")
	try.RejectIf(missing && !noLock, platform.CodeIntegrityError, false, "严格模式记录缺失，请恢复同一份完整备份")
	if missing && mode != "strict" {
		if password == "" {
			return nil
		}
		try.RejectIf(!validPassword(password) || strings.ContainsAny(password, "\r\n"), platform.CodeValidation, false, "重置密码须为 8 至 256 个字符且不能换行")
		try.RejectIf(!try.Value(s.HasSuperadmin(ctx)), platform.CodeValidation, false, "请先注册超级管理员，再使用部署重置")
		_, err := root.Lstat(superadminResetFileName)
		try.RejectIf(!errors.Is(err, os.ErrNotExist), platform.CodeValidation, false, "请勿同时使用环境变量和文件重置")
		// 回执只记录由身份服务密钥计算的操作号，重复部署同一值不会覆盖用户后来设置的密码。
		id := try.Value(serviceauth.PrivateOperationDigest(key, "superadmin-deployment-reset/v1", []byte(password)))
		s.deployReset = &deploymentReset{password: password, operationID: id}
		return nil
	}
	try.RejectIf(mode == "standard", platform.CodeValidation, false, "本站已锁定严格模式，不能切换为 standard")
	try.RejectIf(password != "", platform.CodeValidation, false, "严格模式不允许部署重置密码")
	current := try.Value(adminCredentialDigest(ctx, s.db))
	rewrite := missing
	if !missing {
		try.RejectIf(!info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0, platform.CodeIntegrityError, false, "严格模式记录权限异常")
		raw := try.Value(lifecycle.ReadPrivateFile(root, adminGuardFile, 512))
		var rec adminGuardRecord
		try.RejectIf(json.Unmarshal(raw, &rec) != nil || !platform.ValidHash(rec.Current) || (rec.Pending != "" && !platform.ValidHash(rec.Pending)), platform.CodeIntegrityError, false, "严格模式记录格式错误")
		try.RejectIf(current != rec.Current && current != rec.Pending, platform.CodeIntegrityError, false, "超级管理员凭据与严格模式记录不一致，请恢复同一份完整备份")
		rewrite = rec.Pending != ""
	}
	if rewrite {
		try.Check(saveAdminGuard(s.dataRoot, adminGuardRecord{Current: current}))
	}
	if noLock {
		try.Check(lifecycle.WritePrivateFile(root, adminGuardLock, []byte("strict\n"), true, 16))
	}
	s.guard = &adminGuard{current: current}
	return nil
}

func adminCredentialDigest(ctx context.Context, q sessionQueryer) (_ string, caught error) {
	defer try.Return(&caught)
	digest := platform.HashBytes(nil)
	found := false
	for rows, err := range platform.Rows(q.QueryContext(ctx, `SELECT a.account_id,a.site_id,a.account_name,a.status,c.password_hash,c.credential_revision,a.must_change_password
		FROM accounts a LEFT JOIN credentials c ON c.account_id=a.account_id WHERE a.is_superadmin=1`)) {
		try.Replace(err, identityDBError)
		try.RejectIf(found, platform.CodeIntegrityError, false, "严格模式要求超级管理员唯一")
		var id, site, name, status, hash string
		var revision platform.Revision
		var mustChange bool
		try.RejectIf(rows.Scan(&id, &site, &name, &status, &hash, &revision, &mustChange) != nil, platform.CodeIntegrityError, false, "严格模式无法读取完整的超级管理员凭据")
		digest = platform.HashBytes(mustJSON([]any{id, site, name, status, hash, revision, mustChange}))
		found = true
	}
	return digest, nil
}

func saveAdminGuard(dataRoot string, record adminGuardRecord) (caught error) {
	defer try.Return(&caught)
	root := try.Value(lifecycle.OpenPrivateDirectory(filepath.Join(dataRoot, "control"), false))
	defer root.Close()
	return lifecycle.WritePrivateFile(root, adminGuardFile, mustJSON(record), false, 512)
}

func (s *Store) verifyAdmin(ctx context.Context, tx sessionQueryer) (caught error) {
	defer try.Return(&caught)
	if s.guard == nil {
		return nil
	}
	digest := try.Value(adminCredentialDigest(ctx, tx))
	s.guard.mu.Lock()
	defer s.guard.mu.Unlock()
	try.RejectIf(s.guard.current != digest, platform.CodeIntegrityError, false, "超级管理员凭据与严格模式记录不一致")
	return nil
}

// 先持久化两种可能的提交结果，SQLite 提交后再只保留新值。进程中断时由启动流程按实际提交结果收敛。
func (s *Store) commitCredential(ctx context.Context, tx *sql.Tx, adminChanged bool) (caught error) {
	defer try.Return(&caught)
	if s.guard == nil || !adminChanged {
		try.Replace(tx.Commit(), identityDBError)
		return nil
	}
	next := try.Value(adminCredentialDigest(ctx, tx))
	g := s.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	try.Check(saveAdminGuard(s.dataRoot, adminGuardRecord{Current: g.current, Pending: next}))
	try.Replace(tx.Commit(), identityDBError)
	g.current = next
	return saveAdminGuard(s.dataRoot, adminGuardRecord{Current: next})
}
