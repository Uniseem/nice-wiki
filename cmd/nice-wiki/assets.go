package main

import (
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
)

// prepareAssets 返回内嵌的前端静态文件；开发构建没有内嵌资源时返回空。
func prepareAssets() (fs.FS, error) {
	files := bundle()
	if files == nil {
		return nil, nil
	}
	web, err := fs.Sub(files, "web")
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(web, "index.html"); err != nil {
		return nil, err
	}
	return web, nil
}

func writeLicenses(output io.Writer, files fs.FS) error {
	if files == nil {
		_, err := fmt.Fprintln(output, "开发构建使用环境中的前端。")
		return err
	}
	printFile := func(name string) error {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(output, "\n--- %s ---\n%s\n", filepath.Base(name), data)
		return err
	}
	if err := printFile("THIRD_PARTY_NOTICES.md"); err != nil {
		return err
	}
	return fs.WalkDir(files, "runtime/licenses", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		return printFile(path)
	})
}
