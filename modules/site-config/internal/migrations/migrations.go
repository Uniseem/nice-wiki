// Package migrations 提供 site-config 控制库的只追加 SQL 迁移。
//
// 迁移文件发布后不得修改或删除；已应用版本记录在 control.db 的
// schema_migrations 表中，由存储装配层按编号顺序执行。
package migrations

import (
	"embed"

	"nice-wiki/libs/platform/migration"
)

type Migration = migration.Migration

//go:embed *.sql
var files embed.FS

func All() ([]Migration, error) {
	return migration.LoadFour(files)
}
