package siteconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/theme"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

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
