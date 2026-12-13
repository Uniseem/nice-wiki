// Package migration 校验并在调用服务指定的数据库中执行本域内嵌 SQL 迁移。
package migration

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
)

// namePattern 迁移文件名格式：三或四位编号_小写字母数字下划线.sql。
var namePattern = regexp.MustCompile(`^([0-9]{3,4})_[a-z0-9_]+\.sql$`)

// Migration 一份编号迁移。
type Migration struct {
	Version   int64
	Name, SQL string
	SHA256    string
}

// Load 按编号升序返回目录内全部迁移，并校验编号从1起连续且不重复；
// 无法解析的文件名视为打包错误。
func Load(files fs.FS, dir string) ([]Migration, error) {
	return load(files, dir, false)
}

// LoadFour 保留只允许四位编号的存储格式。
func LoadFour(files fs.FS) ([]Migration, error) {
	return load(files, ".", true)
}

func load(files fs.FS, dir string, fourDigits bool) ([]Migration, error) {
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, fmt.Errorf("读取迁移目录失败: %w", err)
	}
	all := make([]Migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := namePattern.FindStringSubmatch(entry.Name())
		if match == nil || fourDigits && len(match[1]) != 4 {
			return nil, fmt.Errorf("迁移文件名不合法: %s", entry.Name())
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("迁移编号不合法: %s", entry.Name())
		}
		raw, err := fs.ReadFile(files, path.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("读取迁移文件失败: %s", entry.Name())
		}
		all = append(all, Migration{Version: version, Name: entry.Name(), SQL: string(raw)})
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("迁移目录为空: %s", dir)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Version < all[j].Version })
	for i, item := range all {
		if item.Version != int64(i+1) {
			return nil, fmt.Errorf("迁移编号必须从1起连续: %s", item.Name)
		}
	}
	return all, nil
}
