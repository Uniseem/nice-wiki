package siteconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/theme"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

// 站点外观（docs/theme-standard.md）：内置外观来自 libs/platform/theme；上传或从市场装的外观包存在 theme_packages，
// 当前选择存在 site_appearance（没有记录时用默认外观、访客明暗跟随系统）。公开站按摘要取包渲染样式。

// maxInstalledThemes 是最多装的外观包数（内置外观不算）。
const maxInstalledThemes = 20

func appearanceStore() (*ActiveStore, error) {
	store := currentActiveStore()
	if store == nil {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "active业务库不可用")
	}
	return store, nil
}

func appearanceStorageError(err error) error {
	return platform.NormalizeIOError(err, platform.CodeDependencyUnavailable, true, "外观数据不可用")
}

func builtinEntry(pkg *theme.Package) gen.ThemeEntry {
	return gen.ThemeEntry{Digest: pkg.Digest, Builtin: true, ByteSize: pkg.Size(), Manifest: pkg.ManifestObject()}
}

// ReadAppearance 返回当前选择和全部可选外观（内置在前，装的按安装时间倒序）。
func ReadAppearance(ctx context.Context, op platform.OperationContext, _ struct{}) (_ gen.ReadAppearanceResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := try.Value(appearanceStore())
	current := try.Value(store.readAppearance(ctx))
	themes := make([]gen.ThemeEntry, 0, len(theme.Builtins()))
	for _, pkg := range theme.Builtins() {
		themes = append(themes, builtinEntry(pkg))
	}
	rows, err := store.db.QueryContext(ctx, `SELECT digest, manifest, byte_size, installed_at FROM theme_packages ORDER BY installed_at DESC`)
	try.Map(err, appearanceStorageError)
	defer rows.Close()
	for rows.Next() {
		var digest, manifest, installed string
		var size int
		try.Map(rows.Scan(&digest, &manifest, &size, &installed), appearanceStorageError)
		entry := gen.ThemeEntry{Digest: digest, ByteSize: size, Manifest: map[string]any{}}
		_ = json.Unmarshal([]byte(manifest), &entry.Manifest)
		if at, err := time.Parse(time.RFC3339Nano, installed); err == nil {
			entry.InstalledAt = &at
		}
		themes = append(themes, entry)
	}
	try.Map(rows.Err(), appearanceStorageError)
	return gen.ReadAppearanceResult{Appearance: current, Themes: themes}, nil
}

// UpdateAppearance 切换外观或访客默认明暗；选的外观必须是内置的或已装的。
func UpdateAppearance(ctx context.Context, op platform.OperationContext, input gen.UpdateAppearanceInput) (_ gen.Appearance, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := try.Value(appearanceStore())
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.Appearance{}, err
	}
	id := ""
	if pkg := theme.Builtin(input.ThemeDigest); pkg != nil {
		id = pkg.Manifest.ID
	} else if err := store.db.QueryRowContext(ctx, `SELECT theme_id FROM theme_packages WHERE digest = ?`, input.ThemeDigest).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return gen.Appearance{}, platform.NewError(platform.CodeNotFound, false, "这个外观没有装在本站")
	} else if err != nil {
		return gen.Appearance{}, appearanceStorageError(err)
	}
	now := time.Now().UTC()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO site_appearance(id, theme_id, theme_digest, color_scheme, updated_at) VALUES(1, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET theme_id = excluded.theme_id, theme_digest = excluded.theme_digest, color_scheme = excluded.color_scheme, updated_at = excluded.updated_at`,
		id, input.ThemeDigest, string(input.ColorScheme), now.Format(time.RFC3339Nano)); err != nil {
		return gen.Appearance{}, appearanceStorageError(err)
	}
	return gen.Appearance{ThemeDigest: input.ThemeDigest, ColorScheme: gen.AppearanceColorScheme(input.ColorScheme), UpdatedAt: &now}, nil
}

// InstallTheme 校验上传的外观包并装到本站；同一内容重复上传得到同一条记录。
func InstallTheme(ctx context.Context, op platform.OperationContext, raw []byte) (_ gen.InstallThemeResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	pkg := try.Value(theme.Parse(raw))
	return installPackage(ctx, op, pkg)
}

// installPackage 把校验过的外观包存进本站（上传和从市场安装共用）。
func installPackage(ctx context.Context, op platform.OperationContext, pkg *theme.Package) (_ gen.InstallThemeResult, caught error) {
	defer try.Return(&caught)
	store := try.Value(appearanceStore())
	if builtin := theme.Builtin(pkg.Digest); builtin != nil {
		return gen.InstallThemeResult{Theme: builtinEntry(builtin)}, nil
	}
	if theme.Reserved(pkg.Manifest.ID) {
		return gen.InstallThemeResult{}, platform.NewError(platform.CodeValidation, false, "外观 id「%s」和内置外观重复，请在 theme.json 里换一个 id", pkg.Manifest.ID)
	}
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.InstallThemeResult{}, err
	}
	var count int
	try.Map(store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM theme_packages WHERE digest <> ?`, pkg.Digest).Scan(&count), appearanceStorageError)
	if count >= maxInstalledThemes {
		return gen.InstallThemeResult{}, platform.NewError(platform.CodeConflict, false, "最多装 %d 个外观包，先删掉不用的", maxInstalledThemes)
	}
	now := time.Now().UTC()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO theme_packages(digest, theme_id, version, manifest, package, byte_size, installed_at) VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(digest) DO NOTHING`, pkg.Digest, pkg.Manifest.ID, pkg.Manifest.Version, string(pkg.Files["theme.json"]), pkg.Zip(), pkg.Size(), now.Format(time.RFC3339Nano)); err != nil {
		return gen.InstallThemeResult{}, appearanceStorageError(err)
	}
	return gen.InstallThemeResult{Theme: gen.ThemeEntry{Digest: pkg.Digest, ByteSize: pkg.Size(), InstalledAt: &now, Manifest: pkg.ManifestObject()}}, nil
}

// DeleteTheme 删掉装的外观包；内置外观和正在用的外观不能删。
func DeleteTheme(ctx context.Context, op platform.OperationContext, digest string) (_ gen.DeleteThemeResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := try.Value(appearanceStore())
	try.RejectIf(theme.Builtin(digest) != nil, platform.CodeValidation, false, "内置外观不能删除")
	current := try.Value(store.readAppearance(ctx))
	try.RejectIf(current.ThemeDigest == digest, platform.CodeConflict, false, "正在使用的外观不能删除，先换成别的外观")
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.DeleteThemeResult{}, err
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM theme_packages WHERE digest = ?`, digest); err != nil {
		return gen.DeleteThemeResult{}, appearanceStorageError(err)
	}
	return gen.DeleteThemeResult{Deleted: digest}, nil
}

// ReadPublicAppearance 给公开站：当前外观的摘要（一定能取到包）与访客默认明暗。
func ReadPublicAppearance(ctx context.Context, op platform.OperationContext, _ struct{}) (_ gen.PublicAppearance, caught error) {
	defer try.Return(&caught)
	store := try.Value(appearanceStore())
	current := try.Value(store.readAppearance(ctx))
	return gen.PublicAppearance{ThemeDigest: current.ThemeDigest, ColorScheme: gen.PublicAppearanceColorScheme(current.ColorScheme)}, nil
}

// ReadThemePackage 按摘要返回外观包 zip（内置外观现打包）。
func ReadThemePackage(ctx context.Context, op platform.OperationContext, digest string) ([]byte, error) {
	if pkg := theme.Builtin(digest); pkg != nil {
		return pkg.Zip(), nil
	}
	store, err := appearanceStore()
	if err != nil {
		return nil, err
	}
	var raw []byte
	if err := store.db.QueryRowContext(ctx, `SELECT package FROM theme_packages WHERE digest = ?`, digest).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, platform.NewError(platform.CodeNotFound, false, "外观包不存在")
	} else if err != nil {
		return nil, appearanceStorageError(err)
	}
	return raw, nil
}

// readAppearance 读当前选择，并换成现在可用的包：内置外观随程序升级换了内容时按 id 接上新版；
// 找不到（不该发生，删除时已挡住正在用的）就回到默认外观。
func (s *ActiveStore) readAppearance(ctx context.Context) (_ gen.Appearance, caught error) {
	defer try.Return(&caught)
	var id, digest, scheme, updated string
	err := s.db.QueryRowContext(ctx, `SELECT theme_id, theme_digest, color_scheme, updated_at FROM site_appearance WHERE id = 1`).Scan(&id, &digest, &scheme, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return gen.Appearance{ThemeDigest: theme.Default().Digest, ColorScheme: gen.AppearanceColorSchemeSystem}, nil
	}
	try.Map(err, appearanceStorageError)
	result := gen.Appearance{ThemeDigest: digest, ColorScheme: gen.AppearanceColorScheme(scheme)}
	if at, err := time.Parse(time.RFC3339Nano, updated); err == nil {
		result.UpdatedAt = &at
	}
	if theme.Builtin(digest) != nil {
		return result, nil
	}
	var found int
	try.Map(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM theme_packages WHERE digest = ?`, digest).Scan(&found), appearanceStorageError)
	if found > 0 {
		return result, nil
	}
	result.ThemeDigest = theme.Default().Digest
	for _, pkg := range theme.Builtins() {
		if pkg.Manifest.ID == id {
			result.ThemeDigest = pkg.Digest
		}
	}
	return result, nil
}

// 外观市场可以使用独立静态目录或已有市场接口。服务端统一获取索引、预览和安装包。

var marketClient = &http.Client{Timeout: 20 * time.Second}

// ReadThemeMarket 返回市场地址和市场里已上架的外观；没配地址时列表为空，拉取失败时在 problem 里说明。
func ReadThemeMarket(ctx context.Context, op platform.OperationContext, _ struct{}) (_ gen.ReadThemeMarketResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := try.Value(appearanceStore())
	market := try.Value(store.marketURL(ctx))
	result := gen.ReadThemeMarketResult{MarketUrl: market, Themes: []gen.MarketTheme{}}
	if market == "" {
		return result, nil
	}
	// 市场拉不到时照常返回地址并说明原因，后台可以改地址。
	raw, _, err := fetchMarket(ctx, marketIndexURL(market), 2<<20)
	var failure *platform.Error
	if errors.As(err, &failure) {
		result.Problem = &failure.Message
		return result, nil
	}
	var list struct {
		Themes []gen.MarketTheme `json:"themes"`
	}
	if json.Unmarshal(raw, &list) != nil {
		problem := "外观市场返回的数据无法识别，请检查市场地址"
		result.Problem = &problem
		return result, nil
	}
	if list.Themes != nil {
		result.Themes = list.Themes
	}
	return result, nil
}

// UpdateThemeMarket 保存静态索引或已有市场的地址。
func UpdateThemeMarket(ctx context.Context, op platform.OperationContext, input gen.UpdateThemeMarketInput) (_ gen.UpdateThemeMarketResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := try.Value(appearanceStore())
	market := strings.TrimRight(strings.TrimSpace(input.MarketUrl), "/")
	if market != "" {
		parsed, err := url.Parse(market)
		try.RejectIf(err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "", platform.CodeValidation, false, "市场地址要写成 https://域名 的形式")
	}
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.UpdateThemeMarketResult{}, err
	}
	pkg := theme.Default()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO site_appearance(id, theme_id, theme_digest, color_scheme, market_url, updated_at) VALUES(1, ?, ?, 'system', ?, ?)
		ON CONFLICT(id) DO UPDATE SET market_url = excluded.market_url`, pkg.Manifest.ID, pkg.Digest, market, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return gen.UpdateThemeMarketResult{}, appearanceStorageError(err)
	}
	return gen.UpdateThemeMarketResult{MarketUrl: market}, nil
}

// ReadMarketThemePreview 代取市场里某个外观版本的预览图，返回图片字节与类型。
func ReadMarketThemePreview(ctx context.Context, op platform.OperationContext, themeID, version string) (_ []byte, _ string, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	market := try.Value(configuredMarket(ctx))
	raw, header := try.Pair(fetchMarket(ctx, marketVersionURL(market, themeID, version, "preview"), theme.MaxFileBytes))
	contentType := header.Get("Content-Type")
	if strings.HasSuffix(market, "/market.json") {
		contentType = http.DetectContentType(raw)
	}
	try.RejectIf(contentType != "image/png" && contentType != "image/jpeg" && contentType != "image/webp", platform.CodeValidation, false, "市场预览应为 PNG、JPEG 或 WebP 图片")
	return raw, contentType, nil
}

// InstallMarketTheme 从市场下载外观包，核对 id、版本和摘要与市场列表一致后装到本站。
func InstallMarketTheme(ctx context.Context, op platform.OperationContext, input gen.InstallMarketThemeInput) (_ gen.InstallThemeResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	market := try.Value(configuredMarket(ctx))
	raw, _ := try.Pair(fetchMarket(ctx, marketVersionURL(market, input.ThemeId, input.Version, "package"), theme.MaxPackageBytes))
	pkg := try.Value(theme.Parse(raw))
	try.RejectIf(pkg.Digest != input.Digest || pkg.Manifest.ID != input.ThemeId || pkg.Manifest.Version != input.Version, platform.CodeConflict, false, "市场里的外观包和列表对不上，请刷新后再装")
	return installPackage(ctx, op, pkg)
}

func configuredMarket(ctx context.Context) (_ string, caught error) {
	defer try.Return(&caught)
	store := try.Value(appearanceStore())
	market := try.Value(store.marketURL(ctx))
	try.RejectIf(market == "", platform.CodeValidation, false, "还没有填外观市场地址")
	return market, nil
}

func marketIndexURL(market string) string {
	if strings.HasSuffix(market, "/market.json") {
		return market
	}
	return market + "/v1/theme-market"
}

func marketVersionURL(market, themeID, version, file string) string {
	path := url.PathEscape(themeID) + "/" + url.PathEscape(version)
	if base, static := strings.CutSuffix(market, "/market.json"); static {
		if file == "preview" {
			return base + "/previews/" + path
		}
		return base + "/packages/" + path + ".zip"
	}
	return market + "/v1/theme-market/" + path + "/" + file
}

// fetchMarket 向市场发 GET，读不超过 limit 字节。
func fetchMarket(ctx context.Context, target string, limit int64) (_ []byte, _ http.Header, caught error) {
	defer try.Return(&caught)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	try.RejectIf(err != nil, platform.CodeValidation, false, "市场地址不可用")
	response, err := marketClient.Do(request)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "连不上外观市场，请检查市场地址或网络")
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusNotFound:
		return nil, nil, platform.NewError(platform.CodeNotFound, false, "外观市场里没有这个外观")
	case response.StatusCode != http.StatusOK:
		return nil, nil, platform.NewError(platform.CodeDependencyUnavailable, true, "外观市场暂时不可用（HTTP %d）", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "读取外观市场失败")
	try.RejectIf(int64(len(raw)) > limit, platform.CodeValidation, false, "外观市场返回的内容超出上限")
	return raw, response.Header, nil
}

func (s *ActiveStore) marketURL(ctx context.Context) (string, error) {
	var market string
	err := s.db.QueryRowContext(ctx, `SELECT market_url FROM site_appearance WHERE id = 1`).Scan(&market)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", appearanceStorageError(err)
	}
	return market, nil
}

type homeDocumentTarget struct {
	ButtonID   gen.Identifier
	DocumentID gen.Identifier
	BlockID    *gen.Identifier
}

type homeAssetUse struct {
	ReferenceID string
	Asset       gen.AssetVersionRef
}

type homeLinkValue struct {
	Kind       string          `json:"kind"`
	DocumentID gen.Identifier  `json:"documentId"`
	BlockID    *gen.Identifier `json:"blockId"`
	URL        string          `json:"url"`
}

// decodeHomeTarget 只转换已通过入口或持久schema校验的判别联合体。
func decodeHomeTarget(target gen.LinkTarget) (homeLinkValue, error) {
	raw, err := target.MarshalJSON()
	if err != nil {
		return homeLinkValue{}, platform.NewError(platform.CodeValidation, false, "首页按钮目标无法读取")
	}
	var value homeLinkValue
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, platform.NewError(platform.CodeValidation, false, "首页按钮目标无法转换")
	}
	return value, nil
}

// validateHomeStructure 不访问远端，不把文档ID猜成当前公开路径。
func validateHomeStructure(home gen.HomeConfig) (_ []homeDocumentTarget, _ []homeAssetUse, caught error) {
	defer try.Return(&caught)
	documents := []homeDocumentTarget{}
	assets := []homeAssetUse{}
	ids := map[string]bool{}
	if home.HeaderLinks != nil {
		for _, link := range *home.HeaderLinks {
			if strings.HasPrefix(link.Url, "/") {
				path, err := url.Parse(link.Url)
				if err == nil && path.Host == "" && strings.HasPrefix(path.Path, "/") && !strings.HasPrefix(path.Path, "//") &&
					!strings.Contains(path.Path, `\`) && strings.IndexFunc(link.Url, unicode.IsControl) < 0 {
					continue
				}
				return nil, nil, platform.NewError(platform.CodeValidation, false, "菜单链接的站内路径不合法")
			}
			try.Check(validateConfigWebLink(link.Url, false))
		}
	}
	for _, button := range home.Buttons {
		try.RejectIf(ids[button.ButtonId], platform.CodeValidation, false, "hero按钮ID重复")
		ids[button.ButtonId] = true
		target := try.Value(decodeHomeTarget(button.Target))
		switch target.Kind {
		case "document":
			documents = append(documents, homeDocumentTarget{ButtonID: button.ButtonId, DocumentID: target.DocumentID, BlockID: target.BlockID})
		case "external":
			try.Check(validateConfigWebLink(target.URL, true))
		}
	}
	raw, err := home.Background.MarshalJSON()
	try.RejectIf(err != nil, platform.CodeValidation, false, "首页背景无法读取")
	var background struct {
		Kind   string               `json:"kind"`
		Asset  *gen.AssetVersionRef `json:"asset"`
		Poster *gen.AssetVersionRef `json:"poster"`
	}
	try.RejectIf(json.Unmarshal(raw, &background) != nil, platform.CodeValidation, false, "首页背景无法转换")
	switch background.Kind {
	case "image", "animation":
		try.RejectIf(!strings.HasPrefix(background.Asset.MediaType, "image/"), platform.CodeValidation, false, "首页图片背景必须引用图像资源")
		assets = append(assets, homeAssetUse{ReferenceID: "home.background", Asset: *background.Asset})
	case "video":
		try.RejectIf(!strings.HasPrefix(background.Asset.MediaType, "video/") || !strings.HasPrefix(background.Poster.MediaType, "image/"), platform.CodeValidation, false, "首页视频和封面资源类型不符")
		assets = append(assets, homeAssetUse{ReferenceID: "home.background", Asset: *background.Asset}, homeAssetUse{ReferenceID: "home.poster", Asset: *background.Poster})
	}
	return documents, assets, nil
}

type ValidateHomeLinksInput struct {
	Home     gen.HomeConfig `json:"home"`
	SiteID   string         `json:"siteId"`
	Language string         `json:"language"`
}

type ValidateHomeLinksResult struct {
	DocumentRefs []gen.PublishedRevisionRef `json:"documentRefs"`
	AssetIDs     []string                   `json:"assetIds"`
}

// ValidateHomeLinks 只读取免费权威，不获取pin、不触发模型或资源处理。
func ValidateHomeLinks(ctx context.Context, op platform.OperationContext, input ValidateHomeLinksInput) (_ ValidateHomeLinksResult, caught error) {
	defer try.Return(&caught)
	documents, uses := try.Pair(validateHomeStructure(input.Home))
	s := currentActiveStore()
	try.RejectIf(s == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	runtime := s.homeDependencies()
	result := ValidateHomeLinksResult{DocumentRefs: []gen.PublishedRevisionRef{}, AssetIDs: []string{}}
	for _, target := range documents {
		resolved, err := resolveHomeDocument(ctx, op, runtime, input.SiteID, input.Language, homeLinkValue{Kind: "document", DocumentID: target.DocumentID, BlockID: target.BlockID})
		if err != nil {
			return result, err
		}
		if !resolved.Visible {
			return result, platform.NewError(platform.CodeNotFound, false, "首页文档目标、语言或锚点当前不可公开")
		}
		result.DocumentRefs = append(result.DocumentRefs, *resolved.Publication)
	}
	remoteCtx, _ := homeServiceContext(ctx, op, input.SiteID)
	seen := map[string]bool{}
	for _, use := range uses {
		if runtime.Media == nil {
			return result, platform.NewError(platform.CodeDependencyUnavailable, true, "媒体资源客户端未装配")
		}
		raw, err := runtime.Media.ReadAsset(remoteCtx, use.Asset.AssetId, url.Values{"version": []string{strconv.Itoa(use.Asset.Version)}})
		if err != nil {
			return result, err
		}
		var response struct {
			Asset struct {
				Ref      gen.AssetVersionRef `json:"ref"`
				SiteID   string              `json:"siteId"`
				Kind     string              `json:"kind"`
				State    string              `json:"state"`
				Animated bool                `json:"animated"`
			} `json:"asset"`
		}
		if json.Unmarshal(raw, &response) != nil {
			return result, platform.NewError(platform.CodeIntegrityError, false, "媒体资源响应损坏")
		}
		asset := response.Asset
		if asset.SiteID != input.SiteID || asset.Ref != use.Asset || asset.State != "ready" {
			return result, platform.NewError(platform.CodeValidation, false, "首页资源不属于本站、版本不符或尚未ready")
		}
		if strings.HasPrefix(use.Asset.MediaType, "video/") {
			if asset.Kind != "video" {
				return result, platform.NewError(platform.CodeValidation, false, "首页视频资源种类不符")
			}
		} else if asset.Kind != "image" {
			return result, platform.NewError(platform.CodeValidation, false, "首页图片资源种类不符")
		}
		if use.ReferenceID == "home.background" {
			var background struct {
				Kind string `json:"kind"`
			}
			value, _ := input.Home.Background.MarshalJSON()
			_ = json.Unmarshal(value, &background)
			if (background.Kind == "animation" && !asset.Animated) || (background.Kind == "image" && asset.Animated) {
				return result, platform.NewError(platform.CodeValidation, false, "首页动图声明与资源权威不符")
			}
		}
		if !seen[asset.Ref.AssetId] {
			result.AssetIDs = append(result.AssetIDs, asset.Ref.AssetId)
			seen[asset.Ref.AssetId] = true
		}
	}
	return result, nil
}
