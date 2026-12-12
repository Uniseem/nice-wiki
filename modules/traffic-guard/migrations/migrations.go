// Package migrations 只内嵌 traffic-guard 的 SQL，应用顺序由本域存储层控制。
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
