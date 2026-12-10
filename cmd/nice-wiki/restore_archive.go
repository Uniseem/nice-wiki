package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"nice-wiki/libs/platform"
)

// 恢复到新数据目录，部署者在核对后用该目录启动站点。
func restoreArchive(archive, destination, secretsDir string) error {
	target, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("恢复目标必须是尚未创建的数据目录")
	}
	stage, err := os.MkdirTemp(filepath.Dir(target), ".wiki-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer z.Close()
	reader := tar.NewReader(z)
	modules := map[string]bool{}
	for _, spec := range append(append([]platform.ServiceSpec{}, bootstrapServices...), siteServices...) {
		modules[spec.Module] = true
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer root.Close()
	found := map[string]bool{}
	for {
		entry, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		slug, relative, ok := strings.Cut(entry.Name, "/")
		if !ok || path.Clean(entry.Name) != entry.Name || !filepath.IsLocal(relative) || strings.Contains(relative, "\\") ||
			entry.Typeflag != tar.TypeReg || (!modules[slug] && slug != "secrets") {
			return errors.New("备份归档包含不支持的文件路径或类型")
		}
		filePath := filepath.Join("data", slug, filepath.FromSlash(relative))
		if slug == "secrets" {
			filePath = filepath.Join(slug, filepath.FromSlash(relative))
		}
		if err := root.MkdirAll(filepath.Dir(filePath), 0700); err != nil {
			return err
		}
		out, err := root.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, writeErr := io.Copy(out, reader)
		if err := errors.Join(writeErr, out.Close()); err != nil {
			return err
		}
		found[slug] = true
	}
	// 完整读完 gzip 尾部，验证校验和。
	if _, err := io.Copy(io.Discard, z); err != nil {
		return err
	}
	for _, slug := range []string{"site-config", "identity", "content", "localization", "media"} {
		if !found[slug] {
			return fmt.Errorf("备份归档缺少 %s 数据", slug)
		}
	}
	if !found["secrets"] {
		if secretsDir == "" {
			return errors.New("备份未包含密钥，请用 --restore-secrets-dir 指定原站点密钥目录")
		}
		if err := os.CopyFS(filepath.Join(stage, "secrets"), os.DirFS(secretsDir)); err != nil {
			return err
		}
		if err := filepath.WalkDir(filepath.Join(stage, "secrets"), func(file string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return os.Chmod(file, 0700)
			}
			return os.Chmod(file, 0600)
		}); err != nil {
			return err
		}
	}
	if !hasRestoreKeys(root) {
		return errors.New("原站点密钥目录缺少必要密钥")
	}
	if err := root.Close(); err != nil {
		return err
	}
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("恢复目标已经存在")
	}
	return os.Rename(stage, target)
}

func hasRestoreKeys(root *os.Root) bool {
	for _, file := range []string{"secrets/model-gateway/master-key", "secrets/data-protection/master-key"} {
		if info, err := root.Stat(file); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}
