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
	hashed := len(all) > 0 && all[0].SHA256 != ""
	for _, step := range all {
		try.RejectIf(hashed != (step.SHA256 != ""), platform.CodeIntegrityError, false, label+"迁移校验方式不一致")
	}
	query := `SELECT version, name FROM schema_migrations`
	if hashed {
		query = `SELECT version, name, sha256 FROM schema_migrations`
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil && strings.Contains(err.Error(), "no such table") {
		return all, nil
	}
	type record struct{ name, hash string }
	applied := map[int64]record{}
	for row, readErr := range platform.Rows(rows, err) {
		try.RejectIf(readErr != nil, platform.CodeIntegrityError, false, "读取"+label+"迁移记录失败")
		var version int64
		var item record
		if hashed {
			try.RejectIf(row.Scan(&version, &item.name, &item.hash) != nil, platform.CodeIntegrityError, false, label+"迁移记录损坏")
		} else {
			try.RejectIf(row.Scan(&version, &item.name) != nil, platform.CodeIntegrityError, false, label+"迁移记录损坏")
		}
		applied[version] = item
	}
	if hashed {
		try.RejectIf(len(applied) == 0, platform.CodeIntegrityError, false, label+"迁移记录为空")
		try.RejectIf(len(applied) > len(all), platform.CodeIntegrityError, false, label+"迁移版本未知")
		for version := int64(1); version <= int64(len(applied)); version++ {
			try.RejectIf(applied[version].name != all[version-1].Name || applied[version].hash != all[version-1].SHA256, platform.CodeIntegrityError, false, label+"迁移版本或内容不连续")
		}
	}
	for version, item := range applied {
		try.RejectIf(version < 1 || version > int64(len(all)) || all[version-1].Name != item.name, platform.CodeIntegrityError, false, label+"迁移版本未知")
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
	if step.SHA256 == "" {
		try.RejectIf(platform.Exec(ctx, tx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`, step.Version, step.Name, platform.Now()) != nil, platform.CodeInternal, false, "登记"+label+"迁移失败")
	} else {
		try.RejectIf(platform.Exec(ctx, tx, `INSERT INTO schema_migrations (version, name, sha256, applied_at) VALUES (?, ?, ?, ?)`, step.Version, step.Name, step.SHA256, platform.Now()) != nil, platform.CodeInternal, false, "登记"+label+"迁移失败")
	}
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

// Migrate 校验并应用完整迁移集，调用方继续负责打开和关闭数据库。
func Migrate(ctx context.Context, db *sql.DB, label string, all []Migration) (caught error) {
	defer try.Return(&caught)
	pending := try.Value(Pending(ctx, db, label, all))
	return Apply(ctx, db, pending, label)
}
