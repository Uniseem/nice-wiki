CREATE TABLE mcp_tokens (
    token_id TEXT PRIMARY KEY,
    token_digest TEXT NOT NULL UNIQUE,
    label TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('read', 'write', 'deployment')),
    account_id TEXT NOT NULL REFERENCES accounts(account_id),
    site_id TEXT NOT NULL,
    data_epoch TEXT NOT NULL,
    auth_epoch TEXT NOT NULL,
    credential_revision INTEGER NOT NULL,
    permission_revision INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX mcp_tokens_site_epoch ON mcp_tokens(site_id, data_epoch);
