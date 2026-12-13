// Package migrations 内嵌content只追加SQL迁移；已交付文件不能修改或删除。
package migrations

import (
	"embed"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/migration"
)

type Migration = migration.Migration

//go:embed *.sql
var files embed.FS

// All 只返回内嵌SQL，编号必须从1起连续；hash阻止修改已应用迁移。
func All() ([]Migration, error) {
	all, err := migration.LoadFour(files)
	if err == nil {
		for i := range all {
			all[i].SHA256 = platform.HashBytes([]byte(all[i].SQL))
		}
	}
	return all, err
}
