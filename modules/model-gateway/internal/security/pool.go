package security

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/mcpauth"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"slices"
	"strconv"
	"strings"
)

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
