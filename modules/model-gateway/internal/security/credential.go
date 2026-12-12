// Package security保存本域凭据密文，不连接供应方或记录请求正文。
package security

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/mcpauth"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

type OperationContext = platform.OperationContext
type PutCredentialInput = gen.PutCredentialInput
type PutCredentialResult = gen.PutCredentialResult
type RotateCredentialInput = gen.RotateCredentialInput
type RotateCredentialResult = gen.RotateCredentialResult

type credentialCommand struct {
	ProviderID      string
	Secret          string
	ExpectedVersion int
	IdempotencyKey  string
	Rotate          bool
	Append          bool
	Label           string
}

type credentialWriteResult struct {
	Version        int
	RetiredVersion int
	Fingerprint    string
}

// PutCredential 加密保存新密钥，可加入轮询池或替换最新条目。
func PutCredential(ctx context.Context, op OperationContext, input PutCredentialInput) (PutCredentialResult, error) {
	result, err := writeCredential(ctx, op, credentialCommand{ProviderID: input.ProviderId, Secret: input.Secret, ExpectedVersion: input.ExpectedVersion, IdempotencyKey: input.IdempotencyKey, Append: input.Append != nil && *input.Append, Label: credentialLabel(input.Label)})
	if err != nil {
		return PutCredentialResult{}, err
	}
	return PutCredentialResult{CredentialVersion: result.Version, Fingerprint: result.Fingerprint}, nil
}

// RotateCredential切换新版本；只有全部真实原引用释放后才销毁旧密文并保留审计。
func RotateCredential(ctx context.Context, op OperationContext, input RotateCredentialInput) (RotateCredentialResult, error) {
	result, err := writeCredential(ctx, op, credentialCommand{ProviderID: input.ProviderId, Secret: input.NewSecret, ExpectedVersion: input.ExpectedVersion, IdempotencyKey: input.IdempotencyKey, Rotate: true})
	if err != nil {
		return RotateCredentialResult{}, err
	}
	return RotateCredentialResult{CredentialVersion: result.Version, RetiredVersion: result.RetiredVersion}, nil
}

func writeCredential(ctx context.Context, op OperationContext, input credentialCommand) (_ credentialWriteResult, caught error) {
	defer try.Return(&caught)
	try.Check(requireCredentialAdmin(op))
	store := gatewayruntime.CurrentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "凭据存储尚未装配")
	masterKey, err := loadCredentialMasterKey(store.MasterKeyRef())
	try.Check(err)
	defer clear(masterKey)
	functionID := "model-gateway.PutCredential"
	if input.Rotate {
		functionID = "model-gateway.RotateCredential"
	}
	digest, err := credentialDigest(masterKey, "receipt", struct {
		CallerService   string `json:"callerService"`
		DataEpoch       string `json:"dataEpoch"`
		FunctionID      string `json:"functionId"`
		ProviderID      string `json:"providerId"`
		ExpectedVersion int    `json:"expectedVersion"`
		Secret          string `json:"secret"`
		Append          bool   `json:"append,omitempty"`
		Label           string `json:"label,omitempty"`
	}{op.CallerService, op.DataEpoch, functionID, input.ProviderID, input.ExpectedVersion, input.Secret, input.Append, input.Label})
	try.Check(err)
	result := credentialWriteResult{Version: input.ExpectedVersion + 1, RetiredVersion: input.ExpectedVersion}
	var receiptResult any
	if input.Rotate {
		receiptResult = RotateCredentialResult{CredentialVersion: result.Version, RetiredVersion: result.RetiredVersion}
	} else {
		result.Fingerprint, err = credentialFingerprint(masterKey, input.ProviderID, input.Secret)
		try.Check(err)
		receiptResult = PutCredentialResult{CredentialVersion: result.Version, Fingerprint: result.Fingerprint}
	}
	resultJSON, err := json.Marshal(receiptResult)
	try.RejectIf(err != nil, platform.CodeInternal, false, "凭据脱敏结果编码失败")
	tx, err := store.BeginTx(ctx)
	try.Map(err, credentialStorageError)
	defer tx.Rollback()
	var epoch string
	try.Map(tx.QueryRowContext(ctx, `SELECT data_epoch FROM runtime_meta WHERE singleton=1`).Scan(&epoch), credentialStorageError)
	try.RejectIf(epoch == "", platform.CodeDependencyUnavailable, true, "凭据当前代次尚未知")
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "凭据当前代次已变化")
	if found, err := readCredentialReceipt(ctx, op, tx, functionID, input.IdempotencyKey, digest, resultJSON); err != nil {
		return credentialWriteResult{}, err
	} else if found {
		return result, nil
	}
	var blocked bool
	try.Map(tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM barriers WHERE state<>'released')`).Scan(&blocked), credentialStorageError)
	try.RejectIf(blocked, platform.CodeLocked, false, "凭据配置屏障尚未释放")
	var providerVersion, currentVersion int
	var providerEpoch string
	var enabled bool
	err = tx.QueryRowContext(ctx, `SELECT version,credential_version,data_epoch,enabled FROM providers WHERE provider_id=?`, input.ProviderID).Scan(&providerVersion, &currentVersion, &providerEpoch, &enabled)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "凭据供应方不存在")
	try.Map(err, credentialStorageError)
	try.RejectIf(providerEpoch != op.DataEpoch || currentVersion != input.ExpectedVersion, platform.CodeVersionMismatch, false, "供应方凭据版本或代次已变化")
	try.RejectIf(providerVersion >= 9007199254740991, platform.CodeVersionMismatch, false, "供应方版本已达到上限")
	if input.Rotate {
		var oldEpoch string
		var nonceSize, ciphertextSize int
		err := tx.QueryRowContext(ctx, `SELECT data_epoch,length(nonce),length(ciphertext) FROM credentials WHERE provider_id=? AND credential_version=?`, input.ProviderID, currentVersion).Scan(&oldEpoch, &nonceSize, &ciphertextSize)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeIntegrityError, false, "当前凭据材料缺失，不能轮转")
		try.Map(err, credentialStorageError)
		try.RejectIf(oldEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "当前凭据代次已变化")
		if nonceSize != 12 || ciphertextSize <= 16 {
			redacted := try.Value(gatewayruntime.IsRedactedMaterial(ctx, tx, "credential", input.ProviderID+"|"+strconv.Itoa(currentVersion)))
			try.RejectIf(!redacted || nonceSize != 0 || ciphertextSize != 0, platform.CodeIntegrityError, false, "当前凭据材料不完整")
		}
	}
	var reused bool
	try.Map(tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credentials WHERE provider_id=? AND credential_version=?) OR EXISTS(SELECT 1 FROM credential_retirements WHERE provider_id=? AND credential_version=?)`, input.ProviderID, result.Version, input.ProviderID, result.Version).Scan(&reused), credentialStorageError)
	try.RejectIf(reused, platform.CodeIntegrityError, false, "新凭据版本已存在历史材料")

	block, err := aes.NewCipher(masterKey)
	try.RejectIf(err != nil, platform.CodeInternal, false, "凭据加密初始化失败")
	gcm, err := cipher.NewGCM(block)
	try.RejectIf(err != nil, platform.CodeInternal, false, "凭据加密初始化失败")
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return credentialWriteResult{}, platform.NewError(platform.CodeDependencyUnavailable, true, "凭据随机材料不可用")
	}
	aad, err := platform.CanonicalJSON(struct {
		Format            string `json:"format"`
		ProviderID        string `json:"providerId"`
		CredentialVersion int    `json:"credentialVersion"`
	}{"credential-aes256gcm-v1", input.ProviderID, result.Version})
	try.RejectIf(err != nil, platform.CodeInternal, false, "凭据认证材料编码失败")
	plaintext := []byte(input.Secret)
	defer clear(plaintext)
	ciphertext := gcm.Seal(nil, nonce, plaintext, aad)
	if input.Append {
		var count int
		try.Map(tx.QueryRowContext(ctx, `SELECT count(*) FROM credentials WHERE provider_id=? AND data_epoch=? AND pool_member=1`, input.ProviderID, op.DataEpoch).Scan(&count), credentialStorageError)
		try.RejectIf(count >= 64, platform.CodeBudgetExceeded, false, "每个供应方最多可管理 64 个密钥")
	} else if _, err := tx.ExecContext(ctx, `UPDATE credentials SET pool_member=0 WHERE provider_id=? AND credential_version=? AND data_epoch=?`, input.ProviderID, currentVersion, op.DataEpoch); err != nil {
		return credentialWriteResult{}, credentialStorageError(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO credentials(provider_id,credential_version,nonce,ciphertext,data_epoch,pool_member,label) VALUES(?,?,?,?,?,1,?)`, input.ProviderID, result.Version, nonce, ciphertext, op.DataEpoch, input.Label); err != nil {
		return credentialWriteResult{}, credentialStorageError(err)
	}
	now := platform.Now()
	updated, err := tx.ExecContext(ctx, `UPDATE providers SET credential_version=?,version=version+1,updated_at=? WHERE provider_id=? AND version=? AND credential_version=? AND data_epoch=?`, result.Version, now, input.ProviderID, providerVersion, input.ExpectedVersion, op.DataEpoch)
	try.Map(err, credentialStorageError)
	affected, err := updated.RowsAffected()
	try.Map(err, credentialStorageError)
	try.RejectIf(affected != 1, platform.CodeVersionMismatch, false, "供应方或凭据版本已变化")
	payload, err := json.Marshal(struct {
		ProviderID string `json:"providerId"`
		Version    int    `json:"version"`
		Enabled    bool   `json:"enabled"`
		DataEpoch  string `json:"dataEpoch"`
	}{input.ProviderID, providerVersion + 1, enabled, op.DataEpoch})
	try.RejectIf(err != nil, platform.CodeInternal, false, "供应方凭据事件编码失败")
	try.Check(outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: platform.NewIdentifier(), EventType: "provider.changed", EventVersion: 1, Producer: "model-gateway", SubjectID: input.ProviderID, Revision: platform.Revision(providerVersion + 1), OccurredAt: now, DataEpoch: op.DataEpoch, Payload: payload}))
	if _, err := tx.ExecContext(ctx, `DELETE FROM operation_receipts WHERE site_id=? AND actor_id=? AND function_id=? AND idempotency_key=?`, op.Actor.SiteID, op.Actor.SubjectID, functionID, input.IdempotencyKey); err != nil {
		return credentialWriteResult{}, credentialStorageError(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO operation_receipts(site_id,actor_id,function_id,idempotency_key,input_hash,result_json,created_at) VALUES(?,?,?,?,?,?,?)`, op.Actor.SiteID, op.Actor.SubjectID, functionID, input.IdempotencyKey, digest, resultJSON, now); err != nil {
		return credentialWriteResult{}, credentialStorageError(err)
	}
	try.Check(gatewayruntime.DestroyRetiredSecrets(ctx, op, tx))
	try.Map(tx.Commit(), credentialStorageError)
	return result, nil
}

func loadCredentialMasterKey(ref string) (_ []byte, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ref == "" || !filepath.IsAbs(ref), platform.CodeDependencyUnavailable, true, "凭据主密钥引用尚未装配")
	before, err := os.Lstat(ref)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "凭据主密钥不可读取")
	try.Check(lifecycle.ValidatePrivatePath(ref, "regular-file", false))
	file, err := lifecycle.OpenFileNoFollow(ref)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "凭据主密钥不可打开")
	defer file.Close()
	opened, err := file.Stat()
	try.RejectIf(err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened), platform.CodeIntegrityError, false, "凭据主密钥打开期间身份变化")
	raw, err := io.ReadAll(io.LimitReader(file, 33))
	valid := false
	defer func() {
		if !valid {
			clear(raw)
		}
	}()
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "凭据主密钥不可读取")
	try.RejectIf(len(raw) != 32, platform.CodeValidation, false, "凭据主密钥必须恰好32字节")
	try.Check(lifecycle.ValidatePrivatePath(ref, "regular-file", false))
	current, err := os.Lstat(ref)
	try.RejectIf(err != nil || !os.SameFile(current, opened) || current.Size() != 32 || !current.ModTime().Equal(opened.ModTime()), platform.CodeIntegrityError, false, "凭据主密钥路径或内容身份变化")
	valid = true
	return raw, nil
}

func credentialDigest(key []byte, purpose string, value any) (string, error) {
	raw, err := platform.CanonicalJSON(value)
	if err != nil {
		return "", platform.NewError(platform.CodeInternal, false, "凭据敏感摘要编码失败")
	}
	defer clear(raw)
	derive := hmac.New(sha256.New, key)
	_, _ = derive.Write([]byte("nice-wiki.model-gateway.credential." + purpose + ".v1"))
	subkey := derive.Sum(nil)
	defer clear(subkey)
	mac := hmac.New(sha256.New, subkey)
	_, _ = mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func credentialFingerprint(key []byte, providerID, secret string) (string, error) {
	digest, err := credentialDigest(key, "fingerprint", struct {
		ProviderID string `json:"providerId"`
		Secret     string `json:"secret"`
	}{providerID, secret})
	if err != nil {
		return "", err
	}
	suffix := ""
	if utf8.RuneCountInString(secret) > 8 {
		start := len(secret)
		for range 4 {
			_, size := utf8.DecodeLastRuneInString(secret[:start])
			start -= size
		}
		suffix = secret[start:]
	}
	return "****" + suffix + "#" + digest[:12], nil
}

func readCredentialReceipt(ctx context.Context, op OperationContext, tx *sql.Tx, functionID, key, digest string, expectedJSON []byte) (_ bool, caught error) {
	defer try.Return(&caught)
	var storedHash, createdAt string
	var resultJSON []byte
	err := tx.QueryRowContext(ctx, `SELECT input_hash,result_json,created_at FROM operation_receipts WHERE site_id=? AND actor_id=? AND function_id=? AND idempotency_key=?`, op.Actor.SiteID, op.Actor.SubjectID, functionID, key).Scan(&storedHash, &resultJSON, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	try.Map(err, credentialStorageError)
	created, err := platform.ParseTimestamp(createdAt)
	now := time.Now().UTC()
	try.RejectIf(err != nil || created.After(now), platform.CodeIntegrityError, false, "凭据回执时间损坏")
	if now.Sub(created) > 7*24*time.Hour {
		return false, nil
	}
	try.RejectIf(!hmac.Equal([]byte(storedHash), []byte(digest)), platform.CodeConflict, false, "凭据幂等输入或部署主密钥协议不一致")
	try.RejectIf(!bytes.Equal(resultJSON, expectedJSON), platform.CodeIntegrityError, false, "凭据脱敏原结果回执损坏")
	return true, nil
}

func credentialStorageError(err error) (caught error) {
	defer try.Return(&caught)
	var public *platform.Error
	if errors.As(err, &public) {
		return public
	}
	try.RejectIf(errors.Is(err, context.Canceled), platform.CodeCancelled, false, "凭据存储操作已取消")
	try.RejectIf(errors.Is(err, context.DeadlineExceeded), platform.CodeDeadlineExceeded, false, "凭据存储操作已到截止")
	return platform.NewError(platform.CodeDependencyUnavailable, true, "凭据权威存储暂不可用")
}

// NewCredentialHandlers只做真实凭据写入绑定，授权与严格schema由公共入口完成。
func NewCredentialHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"listProviderCredentials":      credentialPoolHandler(false),
		"setProviderCredentialEnabled": credentialPoolHandler(true),
		"putCredential": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			op, ok := platform.OperationContextFrom(r.Context())
			if !ok {
				_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeUnauthenticated, false, "缺少可信服务操作上下文"), platform.NewIdentifier()))
				return
			}
			var input PutCredentialInput
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "凭据输入不可读"), op.RequestID))
				return
			}
			if r.PathValue("providerId") != input.ProviderId || (r.Header.Get("Idempotency-Key") != "" && r.Header.Get("Idempotency-Key") != input.IdempotencyKey) {
				_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "凭据路径或幂等头与正文不一致"), op.RequestID))
				return
			}
			result, err := PutCredential(r.Context(), op, input)
			if err != nil {
				_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(result)
		}),
		"rotateCredential": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			op, ok := platform.OperationContextFrom(r.Context())
			if !ok {
				_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeUnauthenticated, false, "缺少可信服务操作上下文"), platform.NewIdentifier()))
				return
			}
			var input RotateCredentialInput
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "凭据输入不可读"), op.RequestID))
				return
			}
			if r.PathValue("providerId") != input.ProviderId || (r.Header.Get("Idempotency-Key") != "" && r.Header.Get("Idempotency-Key") != input.IdempotencyKey) {
				_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "凭据路径或幂等头与正文不一致"), op.RequestID))
				return
			}
			result, err := RotateCredential(r.Context(), op, input)
			if err != nil {
				_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_ = json.NewEncoder(w).Encode(result)
		}),
	}
}

func requireCredentialAdmin(op OperationContext) error {
	if op.CallerService != "portal" || op.Actor.Kind != "admin" || !slices.Contains(op.Actor.Grants, "superadmin") || mcpauth.IsSession(op.Actor.SessionID) {
		return platform.NewError(platform.CodeForbidden, false, "密钥管理仅供后台超管使用")
	}
	return nil
}

func credentialLabel(label *string) string {
	if label == nil {
		return ""
	}
	return strings.TrimSpace(*label)
}

// ListProviderCredentials 返回当前密钥池的管理状态。
func ListProviderCredentials(ctx context.Context, op OperationContext, providerID string) (gen.ListProviderCredentialsResult, error) {
	var result gen.ListProviderCredentialsResult
	if err := requireCredentialAdmin(op); err != nil {
		return result, err
	}
	tx, err := gatewayruntime.BeginExecution(ctx, op, false)
	if err != nil {
		return result, err
	}
	defer tx.Close()
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT version,credential_version FROM providers WHERE provider_id=? AND data_epoch=?`, providerID, op.DataEpoch).Scan(&result.ProviderVersion, &result.CredentialVersion)
	if err != nil {
		return result, credentialPoolError(err)
	}
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT credential_version,label,enabled,length(nonce)=12 AND length(ciphertext)>16
		FROM credentials WHERE provider_id=? AND data_epoch=? AND pool_member=1 ORDER BY credential_version`, providerID, op.DataEpoch)
	if err != nil {
		return result, credentialStorageError(err)
	}
	defer rows.Close()
	result.Keys = make([]gen.ProviderCredentialStatus, 0)
	for rows.Next() {
		var key gen.ProviderCredentialStatus
		if err := rows.Scan(&key.CredentialVersion, &key.Label, &key.Enabled, &key.Configured); err != nil {
			return result, credentialStorageError(err)
		}
		result.Keys = append(result.Keys, key)
	}
	if err := rows.Err(); err != nil {
		return result, credentialStorageError(err)
	}
	return result, nil
}

// SetProviderCredentialEnabled 更新密钥参与轮询的状态和供应方版本。
func SetProviderCredentialEnabled(ctx context.Context, op OperationContext, providerID string, credentialVersion int, input gen.SetProviderCredentialEnabledInput) (gen.ProviderCredentialStatus, error) {
	var result gen.ProviderCredentialStatus
	if err := requireCredentialAdmin(op); err != nil {
		return result, err
	}
	tx, err := gatewayruntime.BeginExecution(ctx, op, true)
	if err != nil {
		return result, err
	}
	defer tx.Close()
	const function = "model-gateway.SetProviderCredentialEnabled"
	canonical := struct {
		ProviderID        string
		CredentialVersion int
		ActorID           string
		Input             gen.SetProviderCredentialEnabledInput
	}{providerID, credentialVersion, op.Actor.SubjectID, input}
	replay, err := gatewayruntime.ReplayExecutionReceipt(tx, op, function, input.IdempotencyKey, canonical, &result)
	if err != nil || replay {
		return result, err
	}
	var providerVersion int
	var providerEnabled bool
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT version,enabled FROM providers WHERE provider_id=? AND data_epoch=?`, providerID, op.DataEpoch).Scan(&providerVersion, &providerEnabled)
	if err != nil {
		return result, credentialPoolError(err)
	}
	if providerVersion != input.ExpectedProviderVersion || providerVersion >= 9007199254740991 {
		return result, platform.NewError(platform.CodeVersionMismatch, false, "供应方版本已变化")
	}
	result.CredentialVersion = credentialVersion
	result.Enabled = input.Enabled
	err = tx.Tx.QueryRowContext(tx.Context, `UPDATE credentials SET enabled=?
		WHERE provider_id=? AND credential_version=? AND data_epoch=? AND pool_member=1
		RETURNING label,length(nonce)=12 AND length(ciphertext)>16`, input.Enabled, providerID, credentialVersion, op.DataEpoch).Scan(&result.Label, &result.Configured)
	if err != nil {
		return result, credentialPoolError(err)
	}
	providerVersion++
	if _, err := tx.Tx.ExecContext(tx.Context, `UPDATE providers SET version=?,updated_at=? WHERE provider_id=? AND data_epoch=?`, providerVersion, platform.Now(), providerID, op.DataEpoch); err != nil {
		return result, credentialStorageError(err)
	}
	payload := struct {
		ProviderID string `json:"providerId"`
		Version    int    `json:"version"`
		Enabled    bool   `json:"enabled"`
		DataEpoch  string `json:"dataEpoch"`
	}{providerID, providerVersion, providerEnabled, op.DataEpoch}
	if err := gatewayruntime.EnqueueExecutionEvent(tx, op, "provider.changed", providerID, providerVersion, payload); err != nil {
		return result, err
	}
	if err := gatewayruntime.SaveExecutionReceipt(tx, op, function, input.IdempotencyKey, canonical, result); err != nil {
		return result, err
	}
	return result, tx.Commit()
}

func credentialPoolError(err error) error {
	if err == sql.ErrNoRows {
		return platform.NewError(platform.CodeNotFound, false, "供应方或密钥不存在")
	}
	return credentialStorageError(err)
}

func credentialPoolHandler(toggle bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		op, _ := platform.OperationContextFrom(r.Context())
		providerID := r.PathValue("providerId")
		var result any
		var err error
		if toggle {
			version, versionErr := strconv.Atoi(r.PathValue("credentialVersion"))
			var input gen.SetProviderCredentialEnabledInput
			if versionErr != nil || json.NewDecoder(r.Body).Decode(&input) != nil {
				err = platform.NewError(platform.CodeValidation, false, "密钥启用状态输入不可读")
			} else if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
				err = platform.NewError(platform.CodeValidation, false, "密钥幂等头与正文不一致")
			} else {
				result, err = SetProviderCredentialEnabled(r.Context(), op, providerID, version, input)
			}
		} else {
			result, err = ListProviderCredentials(r.Context(), op, providerID)
		}
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_ = json.NewEncoder(w).Encode(result)
	})
}
