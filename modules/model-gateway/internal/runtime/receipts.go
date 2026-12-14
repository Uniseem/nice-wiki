package runtime

import (
	"bytes"
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// OperationReceipt 是目录配置命令的七天内幂等回执。
type OperationReceipt struct {
	InputHash   string
	ResultJSON  []byte
	Sensitive   bool
	Validate    func([]byte) error
	StorageFail func(error) error
}

// ReadOperationReceipt 核对原输入、有效期和原结果。
func ReadOperationReceipt(ctx context.Context, tx *sql.Tx, op platform.OperationContext, function, key string, expected OperationReceipt) (_ []byte, _ bool, caught error) {
	defer try.Return(&caught)
	storageFail := expected.StorageFail
	if storageFail == nil {
		storageFail = ExecutionStorageError
	}
	var storedHash, createdAt string
	var resultJSON []byte
	var resultHash sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT input_hash,result_json,created_at,result_hash FROM operation_receipts
		WHERE site_id=? AND actor_id=? AND function_id=? AND idempotency_key=?`,
		op.Actor.SiteID, op.Actor.SubjectID, function, key).Scan(&storedHash, &resultJSON, &createdAt, &resultHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	try.Map(err, storageFail)
	created, err := platform.ParseTimestamp(platform.Timestamp(createdAt))
	now := time.Now().UTC()
	try.RejectIf(err != nil || created.After(now), platform.CodeIntegrityError, false, "原操作回执时间损坏")
	if now.Sub(created) > 7*24*time.Hour {
		return nil, false, nil
	}
	if expected.Sensitive {
		try.RejectIf(!hmac.Equal([]byte(storedHash), []byte(expected.InputHash)), platform.CodeConflict, false, "幂等输入或部署主密钥协议不一致")
	} else {
		try.RejectIf(storedHash != expected.InputHash, platform.CodeConflict, false, "幂等键已绑定不同输入或代次")
	}
	if resultHash.Valid {
		try.RejectIf(resultHash.String != platform.HashBytes(resultJSON), platform.CodeIntegrityError, false, "原操作回执损坏")
	} else {
		try.RejectIf(!bytes.Equal(resultJSON, expected.ResultJSON), platform.CodeIntegrityError, false, "原结果与摘要不一致")
	}
	if expected.Validate != nil {
		try.Check(expected.Validate(resultJSON))
	}
	return resultJSON, true, nil
}

// SaveOperationReceipt 只替换已读取到的过期回执，调用方须先完成读取。
func SaveOperationReceipt(ctx context.Context, tx *sql.Tx, op platform.OperationContext, function, key, inputHash string, result any, storageFail func(error) error) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "原操作回执编码失败")
	}
	if storageFail == nil {
		storageFail = ExecutionStorageError
	}
	if err := platform.Exec(ctx, tx, `DELETE FROM operation_receipts WHERE site_id=? AND actor_id=? AND function_id=? AND idempotency_key=?`,
		op.Actor.SiteID, op.Actor.SubjectID, function, key); err != nil {
		return storageFail(err)
	}
	if err := platform.Exec(ctx, tx, `INSERT INTO operation_receipts(site_id,actor_id,function_id,idempotency_key,input_hash,result_json,created_at,result_hash) VALUES(?,?,?,?,?,?,?,?)`,
		op.Actor.SiteID, op.Actor.SubjectID, function, key, inputHash, raw, platform.Now(), platform.HashBytes(raw)); err != nil {
		return storageFail(err)
	}
	return nil
}
