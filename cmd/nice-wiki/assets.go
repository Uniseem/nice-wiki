package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"nice-wiki/libs/platform"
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

// preparePageIndex 将内嵌的 Python、PageIndex 和调用脚本解到只读运行时目录。
func preparePageIndex(root string) (string, error) {
	return prepareRuntime(root, "pageindex", "pageindex_worker.py")
}

// prepareRuntime 按版本把 runtime/<name>.tar.gz 解到 <root>/runtime/<name>-<版本>，已解好时直接复用。
func prepareRuntime(root, name, marker string) (string, error) {
	files := bundle()
	if files == nil {
		return "", errors.New("用 make single 构建含内嵌运行时的发布文件")
	}
	stamp, err := fs.ReadFile(files, "runtime/"+name+"-version")
	if err != nil {
		return "", fmt.Errorf("发布文件缺少 %s 运行时", name)
	}
	version := strings.TrimSpace(string(stamp))
	if !platform.ValidHash(version) {
		return "", fmt.Errorf("%s 运行时版本不合法", name)
	}
	target := filepath.Join(root, "runtime", name+"-"+version)
	if info, err := os.Stat(filepath.Join(target, marker)); err == nil && info.Mode().IsRegular() {
		return target, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), "."+name+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	archive, err := files.Open("runtime/" + name + ".tar.gz")
	if err != nil {
		return "", err
	}
	defer archive.Close()
	reader, err := gzip.NewReader(archive)
	if err != nil {
		return "", err
	}
	defer reader.Close()
	tarReader := tar.NewReader(reader)
	for {
		entry, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		name := entry.Name
		if entry.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !fs.ValidPath(name) || name == "." {
			return "", fmt.Errorf("%s 运行时归档路径不合法", name)
		}
		path := filepath.Join(staging, filepath.FromSlash(name))
		switch entry.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0700); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := writeFile(path, fs.FileMode(entry.Mode&0700)|0400, func(file *os.File) error {
				_, err := io.Copy(file, tarReader)
				return err
			}); err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("%s 运行时归档含非普通文件", name)
		}
	}
	return target, os.Rename(staging, target)
}
