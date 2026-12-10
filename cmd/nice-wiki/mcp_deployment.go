package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type mcpDeploymentManifest struct {
	Root  string   `json:"root"`
	Files []string `json:"files"`
}

func readMCPDeployment(manifestPath, dataRoot string) (mcpDeploymentManifest, error) {
	var manifest mcpDeploymentManifest
	path, err := filepath.Abs(manifestPath)
	if err != nil {
		return manifest, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return manifest, err
	}
	file, err := os.Open(path)
	if err != nil {
		return manifest, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || decoder.Decode(new(any)) != io.EOF || manifest.Root == "" || len(manifest.Files) < 1 || len(manifest.Files) > 32 {
		return manifest, errors.New("MCP 部署清单需要一个目录和 1 至 32 个文件名")
	}
	if !filepath.IsAbs(manifest.Root) {
		manifest.Root = filepath.Join(filepath.Dir(path), manifest.Root)
	}
	manifest.Root, err = filepath.EvalSymlinks(manifest.Root)
	if err != nil {
		return manifest, err
	}
	if containsPath(dataRoot, manifest.Root) || containsPath(manifest.Root, dataRoot) {
		return manifest, errors.New("MCP 部署文件目录需要独立于站点数据目录")
	}
	root, err := os.OpenRoot(manifest.Root)
	if err != nil {
		return manifest, err
	}
	defer root.Close()
	for _, name := range manifest.Files {
		if !filepath.IsLocal(name) || name != filepath.Base(name) || strings.HasPrefix(name, ".") || filepath.Join(manifest.Root, name) == path {
			return manifest, errors.New("MCP 部署清单仅接受目录下逐个登记的文件")
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			return manifest, errors.New("MCP 部署清单中的文件需要是现有普通文件")
		}
	}
	slices.Sort(manifest.Files)
	manifest.Files = slices.Compact(manifest.Files)
	return manifest, nil
}

func containsPath(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(relative)
}
