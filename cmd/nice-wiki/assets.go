package main

import (
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"nice-wiki/libs/platform"
)

func prepareAssets(root string) (web fs.FS, node, worker string, err error) {
	files := bundle()
	if files == nil {
		return nil, "", "", nil
	}
	web, err = fs.Sub(files, "web")
	if err != nil {
		return nil, "", "", err
	}
	if _, err := fs.Stat(web, "index.html"); err != nil {
		return nil, "", "", err
	}
	stamp, err := fs.ReadFile(files, "runtime/version")
	if err != nil {
		return nil, "", "", err
	}
	version := strings.TrimSpace(string(stamp))
	if !platform.ValidHash(version) {
		return nil, "", "", fmt.Errorf("内嵌运行时版本无效")
	}
	directory := filepath.Join(root, "runtime", version)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, "", "", err
	}
	node = filepath.Join(directory, "node")
	worker = filepath.Join(directory, "worker.mjs")
	if err := installAsset(files, "runtime/node.gz", node, 0700, true); err != nil {
		return nil, "", "", err
	}
	if err := installAsset(files, "runtime/worker.mjs", worker, 0600, false); err != nil {
		return nil, "", "", err
	}
	return web, node, worker, nil
}

func installAsset(files fs.FS, name, destination string, mode fs.FileMode, compressed bool) error {
	if info, err := os.Lstat(destination); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == mode && info.Size() > 0 {
		return nil
	}
	input, err := files.Open(name)
	if err != nil {
		return err
	}
	defer input.Close()
	var source io.Reader = input
	if compressed {
		unpacked, err := gzip.NewReader(input)
		if err != nil {
			return err
		}
		defer unpacked.Close()
		source = unpacked
	}
	return writeFile(destination, mode, func(output *os.File) error {
		_, err := io.Copy(output, source)
		return err
	})
}

func writeLicenses(output io.Writer, files fs.FS) error {
	if files == nil {
		_, err := fmt.Fprintln(output, "开发构建使用环境中的前端与 Node.js。")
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
	for _, name := range []string{"THIRD_PARTY_NOTICES.md", "runtime/THIRD_PARTY_NOTICES.txt"} {
		if err := printFile(name); err != nil {
			return err
		}
	}
	return fs.WalkDir(files, "runtime/licenses", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		return printFile(path)
	})
}
