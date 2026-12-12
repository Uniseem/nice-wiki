// Package migrations 只内嵌 memory 的 SQL，应用顺序由本域存储层控制。
package migrations

import (
	"embed"

	"nice-wiki/libs/platform/migration"
)

type Migration = migration.Migration

//go:embed *.sql
var files embed.FS

func All() ([]Migration, error) {
	return migration.Load(files, ".")
}

// 控制库迁移独立编号，恢复时不随业务数据替换。
//
//go:embed control/*.sql
var controlFiles embed.FS

func Control() ([]Migration, error) {
	return migration.Load(controlFiles, "control")
}
