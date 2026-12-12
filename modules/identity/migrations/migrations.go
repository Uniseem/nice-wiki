// Package migrations 内嵌本域只追加SQL迁移（ADR0005）。
//
// 迁移文件按 NNNN_name.sql 编号放在本目录，发布后不得修改或删除；
// 已应用记录写入数据库 schema_migrations 表，由装配层按编号顺序
// 在事务中执行未应用的部分。
package migrations

import (
	"embed"
	"fmt"

	"nice-wiki/libs/platform/migration"
)

type Migration = migration.Migration

//go:embed *.sql control/*.sql
var files embed.FS

func All() ([]Migration, error) {
	return migration.LoadFour(files)
}

// ControlSchema 返回独立control库的初始schema；未来变更须单独升级版本。
func ControlSchema() (string, error) {
	raw, err := files.ReadFile("control/0001_bootstrap.sql")
	if err != nil {
		return "", fmt.Errorf("读取控制库迁移失败")
	}
	return string(raw), nil
}
