package identity

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/mcpauth"
	"nice-wiki/modules/identity/internal/gen"
)

type CreateMCPTokenInput = gen.CreateMCPTokenInput
type CreateMCPTokenResult = gen.CreateMCPTokenResult
type ListMCPTokensInput struct{}
type ListMCPTokensResult = gen.ListMCPTokensResult
type RevokeMCPTokenInput struct {
	TokenId string
}
type RevokeMCPTokenResult = gen.RevokeMCPTokenResult

func mcpTokenStore(ctx context.Context, op OperationContext) (*Store, error) {
	if op.CallerService != "portal" || op.Actor.Kind != "admin" || !hasGrant(op.Actor.Grants, "superadmin") || mcpauth.IsSession(op.Actor.SessionID) {
		return nil, platform.NewError(platform.CodeForbidden, false, "MCP 令牌由后台超管管理")
	}
	store, ok := identityStoreFromContext(ctx)
	if !ok {
		return nil, mcpStoreError()
	}
	return store, nil
}

func ListMCPTokens(ctx context.Context, op OperationContext, input ListMCPTokensInput) (ListMCPTokensResult, error) {
	store, err := mcpTokenStore(ctx, op)
	if err != nil {
		return ListMCPTokensResult{}, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT t.token_id,t.label,t.scope,t.created_at,t.expires_at FROM mcp_tokens t
		JOIN auth_state au ON au.singleton=1 AND au.auth_epoch=t.auth_epoch
		WHERE t.site_id=? AND t.data_epoch=? AND t.expires_at>?
		ORDER BY t.created_at DESC,t.token_id`, op.Actor.SiteID, op.DataEpoch, mcpTime(time.Now()))
	if err != nil {
		return ListMCPTokensResult{}, mcpStoreError()
	}
	defer rows.Close()
	result := ListMCPTokensResult{Tokens: make([]gen.MCPTokenSummary, 0)}
	for rows.Next() {
		var item gen.MCPTokenSummary
		var created, expires string
		if err := rows.Scan(&item.TokenId, &item.Label, &item.Scope, &created, &expires); err != nil {
			return ListMCPTokensResult{}, mcpStoreError()
		}
		item.CreatedAt, err = time.Parse(time.RFC3339, created)
		if err != nil {
			return ListMCPTokensResult{}, mcpStoreError()
		}
		item.ExpiresAt, err = time.Parse(time.RFC3339, expires)
		if err != nil {
			return ListMCPTokensResult{}, mcpStoreError()
		}
		result.Tokens = append(result.Tokens, item)
	}
	if rows.Err() != nil {
		return ListMCPTokensResult{}, mcpStoreError()
	}
	return result, nil
}

func CreateMCPToken(ctx context.Context, op OperationContext, input CreateMCPTokenInput) (CreateMCPTokenResult, error) {
	store, err := mcpTokenStore(ctx, op)
	if err != nil {
		return CreateMCPTokenResult{}, err
	}
	label := strings.TrimSpace(input.Label)
	if label == "" {
		return CreateMCPTokenResult{}, platform.NewError(platform.CodeValidation, false, "请输入 MCP 令牌名称")
	}
	now := time.Now().UTC()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	token := "nw_mcp_" + base64.RawURLEncoding.EncodeToString(raw)
	clear(raw)
	id := mcpauth.SessionPrefix + platform.NewIdentifier()
	item := gen.MCPTokenSummary{TokenId: id, Label: label, Scope: gen.MCPTokenSummaryScope(input.Scope), CreatedAt: now.Truncate(time.Second), ExpiresAt: now.AddDate(0, 0, input.ExpiresInDays).Truncate(time.Second)}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return CreateMCPTokenResult{}, mcpStoreError()
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_tokens WHERE site_id=? AND (expires_at<=? OR data_epoch<>? OR auth_epoch<>(SELECT auth_epoch FROM auth_state WHERE singleton=1))`, op.Actor.SiteID, mcpTime(item.CreatedAt), op.DataEpoch); err != nil {
		return CreateMCPTokenResult{}, mcpStoreError()
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM mcp_tokens WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch).Scan(&count); err != nil {
		return CreateMCPTokenResult{}, mcpStoreError()
	}
	if count >= 64 {
		return CreateMCPTokenResult{}, platform.NewError(platform.CodeBudgetExceeded, false, "站点最多保留 64 个 MCP 令牌")
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO mcp_tokens(token_id,token_digest,label,scope,account_id,site_id,data_epoch,auth_epoch,credential_revision,permission_revision,created_at,expires_at)
		SELECT ?,?,?,?,a.account_id,a.site_id,?,au.auth_epoch,c.credential_revision,a.permission_revision,?,?
		FROM accounts a JOIN credentials c ON c.account_id=a.account_id JOIN auth_state au ON au.singleton=1
		WHERE a.account_id=? AND a.site_id=? AND a.status='active' AND a.is_superadmin=1 AND a.must_change_password=0 AND a.permission_revision=?`,
		id, platform.HashBytes([]byte(token)), label, input.Scope, op.DataEpoch, mcpTime(item.CreatedAt), mcpTime(item.ExpiresAt),
		op.Actor.SubjectID, op.Actor.SiteID, op.Actor.PermissionRevision)
	if err != nil {
		return CreateMCPTokenResult{}, mcpStoreError()
	}
	if changed, err := res.RowsAffected(); err != nil || changed != 1 {
		return CreateMCPTokenResult{}, platform.NewError(platform.CodeForbidden, false, "签发账户权限已变化")
	}
	if err := tx.Commit(); err != nil {
		return CreateMCPTokenResult{}, mcpStoreError()
	}
	return CreateMCPTokenResult{Credential: item, Token: token}, nil
}

func RevokeMCPToken(ctx context.Context, op OperationContext, input RevokeMCPTokenInput) (RevokeMCPTokenResult, error) {
	store, err := mcpTokenStore(ctx, op)
	if err != nil {
		return RevokeMCPTokenResult{}, err
	}
	_, err = store.db.ExecContext(ctx, `DELETE FROM mcp_tokens WHERE token_id=? AND site_id=? AND data_epoch=?`, input.TokenId, op.Actor.SiteID, op.DataEpoch)
	if err != nil {
		return RevokeMCPTokenResult{}, mcpStoreError()
	}
	return RevokeMCPTokenResult{Revoked: true}, nil
}

func authorizeMCP(ctx context.Context, tx *sql.Tx, op OperationContext, input AuthorizationRequest) (AuthorizationDecision, error) {
	var id, digest string
	if input.MCPToken != "" {
		if op.CallerService != "portal" || input.Action != mcpauth.Connect || input.Permission != "portal.use" {
			return AuthorizationDecision{}, platform.NewError(platform.CodeForbidden, false, "MCP 令牌须经本站 MCP 入口核对")
		}
		digest = platform.HashBytes([]byte(input.MCPToken))
	} else {
		if op.Actor.Kind != "admin" || input.SubjectID != op.Actor.SubjectID || input.SiteID != op.Actor.SiteID ||
			input.SessionID == nil || *input.SessionID != op.Actor.SessionID {
			return AuthorizationDecision{}, platform.NewError(platform.CodeForbidden, false, "MCP 授权主体与委托不符")
		}
		id = op.Actor.SessionID
	}
	var scope string
	var snap sessionSnapshot
	s := &snap.Session
	err := tx.QueryRowContext(ctx, `SELECT t.token_id,t.scope,a.account_id,a.site_id,a.account_name,a.permission_revision,t.expires_at
		FROM mcp_tokens t JOIN accounts a ON a.account_id=t.account_id AND a.site_id=t.site_id
		JOIN credentials c ON c.account_id=a.account_id AND c.credential_revision=t.credential_revision
		JOIN auth_state au ON au.singleton=1 AND au.auth_epoch=t.auth_epoch
		WHERE (t.token_id=? OR t.token_digest=?) AND t.data_epoch=? AND t.expires_at>?
		AND a.permission_revision=t.permission_revision AND a.status='active' AND a.is_superadmin=1 AND a.must_change_password=0`,
		id, digest, op.DataEpoch, mcpTime(time.Now())).Scan(&s.SessionID, &scope, &s.AccountID, &s.SiteID, &snap.AccountName, &snap.CurrentPermissionRevision, &s.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AuthorizationDecision{}, platform.NewError(platform.CodeUnauthenticated, false, "MCP 令牌已失效")
	}
	if err != nil {
		return AuthorizationDecision{}, mcpStoreError()
	}
	if id != "" && (s.AccountID != op.Actor.SubjectID || s.SiteID != op.Actor.SiteID || op.Actor.SessionRevision != 1 ||
		op.Actor.PermissionRevision != snap.CurrentPermissionRevision ||
		(input.ExpectedPermissionRevision != nil && *input.ExpectedPermissionRevision != snap.CurrentPermissionRevision)) {
		return AuthorizationDecision{}, platform.NewError(platform.CodeUnauthenticated, false, "MCP 委托与当前授权不一致")
	}
	s.Revision = 1
	snap.IsSuperadmin, snap.Status = true, "active"
	auth, err := sessionAuthContext(ctx, tx, snap)
	if err != nil {
		return AuthorizationDecision{}, err
	}
	decision := AuthorizationDecision{AccountName: snap.AccountName, Auth: auth, EvaluatedRevision: snap.CurrentPermissionRevision, MCPScope: scope, Reason: "missing_function"}
	if hasGrant(auth.Grants, input.Permission) && mcpauth.Allows(scope, input.Action) {
		decision.Authorized, decision.Reason = true, "allowed"
	}
	return decision, nil
}

func mcpTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func mcpStoreError() error {
	return platform.NewError(platform.CodeDependencyUnavailable, true, "MCP 令牌存储不可用")
}
