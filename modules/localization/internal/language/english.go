package language

import (
	"context"
	"database/sql"

	"nice-wiki/libs/platform"
)

// EnabledEnglish 返回站点启用的英文标签（en、en-US 等）；没有启用英文时返回 NOT_FOUND。
func EnabledEnglish(ctx context.Context, tx *sql.Tx, op OperationContext) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT language_tag FROM languages WHERE enabled=1 AND data_epoch=? ORDER BY language_tag`, string(op.DataEpoch))
	if err != nil {
		return "", StorageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return "", StorageError(err)
		}
		if platform.IsEnglishTag(tag) {
			return tag, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", StorageError(err)
	}
	return "", platform.NewError(platform.CodeNotFound, false, "站点没有启用英文")
}
