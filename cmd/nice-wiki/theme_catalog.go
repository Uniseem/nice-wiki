package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nice-wiki/libs/platform/theme"
)

func packTheme(source, output string) error {
	files := map[string][]byte{}
	total := 0
	err := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == "." || name == "assets" {
				return nil
			}
			if strings.HasPrefix(name, "assets/") {
				return errors.New("assets 仅支持一层文件")
			}
			return filepath.SkipDir
		}
		if !strings.HasPrefix(name, "assets/") && !isThemePackageFile(name) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > theme.MaxFileBytes || len(files) >= theme.MaxFiles || total+int(info.Size()) > theme.MaxTotalBytes {
			return fmt.Errorf("外观包文件或大小超限 %s", name)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total += len(raw)
		files[name] = raw
		return nil
	})
	if err != nil {
		return err
	}
	pkg, err := theme.FromFiles(files)
	if err != nil {
		return err
	}
	raw := pkg.Zip()
	if len(raw) > theme.MaxPackageBytes {
		return errors.New("外观压缩包不得超过 2 MiB")
	}
	if err := writeNewThemeFile(output, raw); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{"themeId": pkg.Manifest.ID, "version": pkg.Manifest.Version, "digest": pkg.Digest})
}

func isThemePackageFile(name string) bool {
	switch name {
	case "theme.json", "theme.css", "preview.png", "preview.jpg", "preview.webp", "README.md", "LICENSE", "LICENSE.md", "LICENSE.txt":
		return true
	}
	return false
}

type catalogEntry struct {
	Repository  string    `json:"repository"`
	Version     string    `json:"version"`
	Asset       string    `json:"asset"`
	Digest      string    `json:"digest"`
	PublishedAt time.Time `json:"publishedAt"`
}

type catalogTheme struct {
	ThemeID     string         `json:"themeId"`
	Version     string         `json:"version"`
	Digest      string         `json:"digest"`
	Manifest    theme.Manifest `json:"manifest"`
	ByteSize    int            `json:"byteSize"`
	Publisher   string         `json:"publisher"`
	PublishedAt time.Time      `json:"publishedAt"`
}

var (
	catalogRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	catalogVersion    = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)
	catalogAsset      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,90}\.zip$`)
	catalogID         = regexp.MustCompile(`^[a-z][a-z0-9-]{1,38}[a-z0-9]$`)
)

func buildThemeCatalog(source, output string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return errors.New("市场输出目录需为新的目录")
	}
	staging, err := os.MkdirTemp(filepath.Dir(output), ".theme-market-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		host := req.URL.Host
		if len(via) > 4 || req.URL.Scheme != "https" || req.URL.User != nil ||
			(host != "release-assets.githubusercontent.com" && host != "objects.githubusercontent.com") {
			return errors.New("发布附件的跳转地址不合法")
		}
		return nil
	}}
	themes := make([]catalogTheme, 0)
	for _, file := range entries {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok {
			continue
		}
		if len(themes) >= 256 || !catalogID.MatchString(id) {
			return fmt.Errorf("索引条目或主题数量不合法 %s", file.Name())
		}
		entry, err := readCatalogEntry(filepath.Join(source, file.Name()), file)
		if err != nil {
			return fmt.Errorf("%s %w", file.Name(), err)
		}
		for _, builtin := range theme.Builtins() {
			if builtin.Manifest.ID == id {
				return fmt.Errorf("%s 是内置主题标识", id)
			}
		}
		pkg, err := fetchCatalogTheme(client, id, entry)
		if err != nil {
			return fmt.Errorf("%s %w", file.Name(), err)
		}
		archive := pkg.Zip()
		if len(archive) > theme.MaxPackageBytes {
			return fmt.Errorf("%s 打包后超过 2 MiB", file.Name())
		}
		if err := writeCatalogFile(staging, filepath.Join("packages", id, entry.Version+".zip"), archive); err != nil {
			return err
		}
		if preview := pkg.Manifest.Preview; preview != "" {
			if err := writeCatalogFile(staging, filepath.Join("previews", id, entry.Version), pkg.Files[preview]); err != nil {
				return err
			}
		}
		publisher, _, _ := strings.Cut(entry.Repository, "/")
		themes = append(themes, catalogTheme{ThemeID: id, Version: entry.Version, Digest: pkg.Digest, Manifest: pkg.Manifest, ByteSize: pkg.Size(), Publisher: publisher, PublishedAt: entry.PublishedAt.UTC()})
	}
	raw, err := json.MarshalIndent(struct {
		Themes []catalogTheme `json:"themes"`
	}{themes}, "", "  ")
	if err != nil {
		return err
	}
	if len(raw) > 2<<20 {
		return errors.New("market.json 不得超过 2 MiB")
	}
	if err := writeCatalogFile(staging, "market.json", append(raw, '\n')); err != nil {
		return err
	}
	if err := writeCatalogFile(staging, ".nojekyll", nil); err != nil {
		return err
	}
	if err := os.Chmod(staging, 0755); err != nil {
		return err
	}
	return os.Rename(staging, output)
}

func readCatalogEntry(path string, file os.DirEntry) (catalogEntry, error) {
	var entry catalogEntry
	info, err := file.Info()
	if err != nil {
		return entry, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return entry, errors.New("市场条目需要 4 KiB 以内的 JSON 文件")
	}
	body, err := os.Open(path)
	if err != nil {
		return entry, err
	}
	defer body.Close()
	decoder := json.NewDecoder(io.LimitReader(body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entry); err != nil || decoder.Decode(new(any)) != io.EOF {
		return entry, errors.New("市场条目 JSON 不合法")
	}
	if !catalogRepository.MatchString(entry.Repository) || !catalogVersion.MatchString(entry.Version) ||
		!catalogAsset.MatchString(entry.Asset) || !theme.ValidDigest(entry.Digest) || entry.PublishedAt.IsZero() {
		return entry, errors.New("请填有效的 GitHub 仓库、版本、附件、主题摘要和发布日期")
	}
	return entry, nil
}

func fetchCatalogTheme(client *http.Client, id string, entry catalogEntry) (*theme.Package, error) {
	target := "https://github.com/" + entry.Repository + "/releases/download/v" + entry.Version + "/" + entry.Asset
	res, err := client.Get(target)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("读取 GitHub 发布附件失败 HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, theme.MaxPackageBytes+1))
	if err != nil {
		return nil, err
	}
	pkg, err := theme.Parse(raw)
	if err != nil {
		return nil, err
	}
	if pkg.Manifest.ID != id || pkg.Manifest.Version != entry.Version || pkg.Digest != entry.Digest {
		return nil, errors.New("附件的主题标识、版本或摘要与目录条目不一致")
	}
	if len(pkg.Files["LICENSE"]) == 0 && len(pkg.Files["LICENSE.md"]) == 0 && len(pkg.Files["LICENSE.txt"]) == 0 {
		return nil, errors.New("市场主题包须包含许可证文本")
	}
	return pkg, nil
}

func writeCatalogFile(root, name string, raw []byte) error {
	target := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	return writeNewThemeFile(target, raw)
}

func writeNewThemeFile(name string, raw []byte) error {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, err = file.Write(raw)
	return errors.Join(err, file.Close())
}
