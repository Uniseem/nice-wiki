package migration

import (
	"context"
	"database/sql"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// Pending 仅返回尚未登记的迁移。校验全部历史后才允许写入，第一条迁移负责创建登记表。
func Pending(ctx context.Context, db *sql.DB, label string, all []Migration) (_ []Migration, caught error) {
	defer try.Return(&caught)
	rows, err := db.QueryContext(ctx, `SELECT version, name FROM schema_migrations`)
	if err != nil && strings.Contains(err.Error(), "no such table") {
		return all, nil
	}
	applied := map[int64]string{}
	for row, readErr := range platform.Rows(rows, err) {
		try.RejectIf(readErr != nil, platform.CodeIntegrityError, false, "读取"+label+"迁移记录失败")
		var version int64
		var name string
		try.RejectIf(row.Scan(&version, &name) != nil, platform.CodeIntegrityError, false, label+"迁移记录损坏")
		applied[version] = name
	}
	for version, name := range applied {
		try.RejectIf(version < 1 || version > int64(len(all)) || all[version-1].Name != name, platform.CodeIntegrityError, false, label+"迁移版本未知")
	}
	var pending []Migration
	for _, step := range all {
		if _, done := applied[step.Version]; !done {
			pending = append(pending, step)
		}
	}
	return pending, nil
}

// Install 在同一事务内执行脚本并登记版本，调用方决定何时提交。
func Install(ctx context.Context, tx *sql.Tx, step Migration, label string) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(platform.Exec(ctx, tx, step.SQL) != nil, platform.CodeIntegrityError, false, "执行"+label+"迁移失败")
	const register = `INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`
	try.RejectIf(platform.Exec(ctx, tx, register, step.Version, step.Name, platform.Now()) != nil, platform.CodeInternal, false, "登记"+label+"迁移失败")
	return nil
}

func Apply(ctx context.Context, db *sql.DB, pending []Migration, label string) (caught error) {
	defer try.Return(&caught)
	for _, step := range pending {
		tx, err := db.BeginTx(ctx, nil)
		try.RejectIf(err != nil, platform.CodeInternal, true, "开始"+label+"迁移事务失败")
		if err := Install(ctx, tx, step, label); err != nil {
			_ = tx.Rollback()
			return err
		}
		try.RejectIf(tx.Commit() != nil, platform.CodeInternal, false, "提交"+label+"迁移失败")
	}
	return nil
}
