package runtime

import (
	"database/sql"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// SelectProviderCredential 按版本轮询启用的密钥。人工诊断可以指定停用的密钥，且不移动轮询位置。
func SelectProviderCredential(tx *ExecutionTransaction, op OperationContext, providerID string, requested *int, advance bool) (_ int, caught error) {
	defer try.Return(&caught)
	var version int
	var err error
	if requested != nil {
		err = tx.Tx.QueryRowContext(tx.Context, `SELECT credential_version FROM credentials
			WHERE provider_id=? AND data_epoch=? AND credential_version=? AND pool_member=1
			AND length(nonce)=12 AND length(ciphertext)>16`, providerID, op.DataEpoch, *requested).Scan(&version)
	} else {
		err = tx.Tx.QueryRowContext(tx.Context, `SELECT c.credential_version FROM credentials c
			JOIN providers p ON p.provider_id=c.provider_id AND p.data_epoch=c.data_epoch
			WHERE c.provider_id=? AND c.data_epoch=? AND c.pool_member=1 AND c.enabled=1
			AND length(c.nonce)=12 AND length(c.ciphertext)>16
			ORDER BY c.credential_version<=p.credential_cursor,c.credential_version LIMIT 1`, providerID, op.DataEpoch).Scan(&version)
	}
	try.RejectIf(err == sql.ErrNoRows, platform.CodeDependencyUnavailable, false, "没有可用的供应方密钥")
	try.Map(err, ExecutionStorageError)
	if advance {
		_, err = tx.Tx.ExecContext(tx.Context, `UPDATE providers SET credential_cursor=? WHERE provider_id=? AND data_epoch=? AND credential_cursor<>?`, version, providerID, op.DataEpoch, version)
	}
	return version, ExecutionStorageError(err)
}
