package history

import (
	"context"
	"encoding/json"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

// LoadSession 读取会话上一轮结束时导出的 pi 会话；新会话或旧会话（改用 pi 之前）为空。
func LoadSession(ctx context.Context, op platform.OperationContext, conversationID string) (_ json.RawMessage, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	var raw []byte
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT pi_session_json FROM conversations WHERE conversation_id=?`, conversationID).Scan(&raw), qaruntime.StorageError)
	if len(raw) == 0 {
		return nil, nil
	}
	return json.RawMessage(raw), nil
}

// SaveSession 保存本轮结束时 pi 导出的会话，下一轮原样交回 pi。
func SaveSession(ctx context.Context, op platform.OperationContext, conversationID string, session json.RawMessage) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE conversations SET pi_session_json=? WHERE conversation_id=?`, []byte(session), conversationID), qaruntime.StorageError)
	return tx.Commit()
}
