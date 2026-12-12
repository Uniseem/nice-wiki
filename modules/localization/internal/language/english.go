package language

import (
	"context"
	"database/sql"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// EnabledEnglish 返回站点启用的英文标签（en、en-US 等）；没有启用英文时返回 NOT_FOUND。
func EnabledEnglish(ctx context.Context, tx *sql.Tx, op OperationContext) (_ string, caught error) {
	defer try.Return(&caught)
	rows, err := tx.QueryContext(ctx, `SELECT language_tag FROM languages WHERE enabled=1 AND data_epoch=? ORDER BY language_tag`, string(op.DataEpoch))
	try.Map(err, StorageError)
	defer rows.Close()
	for rows.Next() {
		var tag string
		try.Map(rows.Scan(&tag), StorageError)
		if platform.IsEnglishTag(tag) {
			return tag, nil
		}
	}
	try.Map(rows.Err(), StorageError)
	return "", platform.NewError(platform.CodeNotFound, false, "站点没有启用英文")
}
