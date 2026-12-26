package publicsite

import (
	"context"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// 每行以简体中文为键。英文也用于组合文案替换，按行序匹配，整句在片段之前。
//
//go:embed ui.csv
var messages string

var builtinUI, englishUI = loadMessages()

func loadMessages() (map[string]map[string]string, *strings.Replacer) {
	rows, err := csv.NewReader(strings.NewReader(messages)).ReadAll()
	if err != nil {
		panic(err)
	}
	locales := rows[0][1:]
	catalog := make(map[string]map[string]string, len(locales))
	for _, locale := range locales {
		catalog[locale] = make(map[string]string)
	}
	type pair struct{ k, v string }
	var pairs []pair
	for _, row := range rows[1:] {
		if row[1] != "" {
			pairs = append(pairs, pair{row[0], row[1]})
		}
		for i, value := range row[1:] {
			if value != "" {
				catalog[locales[i]][row[0]] = value
			}
		}
	}
	// 长键优先，避免兜底替换时短词截胡长句（如“搜索文档”截胡“搜索文档标题和正文”）。
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].k) > len(pairs[j].k) })
	english := make([]string, 0, len(pairs)*2)
	for _, p := range pairs {
		english = append(english, p.k, p.v)
	}
	return catalog, strings.NewReplacer(english...)
}

// simplifiedChinese 判断页面语言是不是界面原文所用的简体中文。
func simplifiedChinese(locale string) bool {
	return locale == "zh" || locale == "zh-Hans" || locale == "zh-CN" || locale == "zh-SG"
}

// uiText：简体中文页面原样返回；其他语言依次查后台翻译过的界面字典、内置译文，都没有就退回英文。
func uiText(locale string, catalog map[string]string, key string) string {
	if simplifiedChinese(locale) {
		return key
	}
	if value, ok := catalog[key]; ok && value != "" {
		return value
	}
	if value, ok := builtinUI[locale][key]; ok {
		return value
	}
	return englishUI.Replace(key)
}

var uiCache = struct {
	sync.Mutex
	entries map[string]uiCacheEntry
}{entries: map[string]uiCacheEntry{}}

type uiCacheEntry struct {
	strings map[string]string
	expires time.Time
}

// loadUIStrings 读取某语言已翻译的界面字典（key=中文原文，value=译文，只含确实翻译过的条目），缓存一分钟；读不到就当没有。
func loadUIStrings(ctx context.Context, locale string) map[string]string {
	if simplifiedChinese(locale) {
		return nil
	}
	uiCache.Lock()
	if entry, ok := uiCache.entries[locale]; ok && time.Now().Before(entry.expires) {
		uiCache.Unlock()
		return entry.strings
	}
	uiCache.Unlock()
	result := map[string]string{}
	if directory, err := directoryFrom(ctx); err == nil && directory.Localization != nil {
		if raw, err := directory.Localization.ReadInterfaceCatalog(ctx, locale); err == nil {
			var reply struct {
				Strings []struct {
					Key    string `json:"key"`
					Value  string `json:"value"`
					Origin string `json:"origin"`
				} `json:"strings"`
			}
			if json.Unmarshal(raw, &reply) == nil {
				for _, item := range reply.Strings {
					if item.Origin != "builtin" && item.Value != "" && item.Value != item.Key {
						result[item.Key] = item.Value
					}
				}
			}
		}
	}
	uiCache.Lock()
	uiCache.entries[locale] = uiCacheEntry{result, time.Now().Add(time.Minute)}
	uiCache.Unlock()
	return result
}

// translatedTitle 是一篇文档在某语言下的标题译文和搜索摘要译文（摘要还没译出时为空），对应发布修订 revision。
type translatedTitle struct{ revision, title, description string }

var titleCache = struct {
	sync.Mutex
	entries map[string]titleCacheEntry
}{entries: map[string]titleCacheEntry{}}

type titleCacheEntry struct {
	titles  map[string]translatedTitle
	expires time.Time
}

// loadTranslatedTitles 读取某语言各文档的标题和摘要译文（文档 ID → 对应发布修订与译文），缓存一分钟；读不到就当没有，页面沿用原文标题。
func loadTranslatedTitles(ctx context.Context, locale string) map[string]translatedTitle {
	titleCache.Lock()
	if entry, ok := titleCache.entries[locale]; ok && time.Now().Before(entry.expires) {
		titleCache.Unlock()
		return entry.titles
	}
	titleCache.Unlock()
	result := map[string]translatedTitle{}
	if directory, err := directoryFrom(ctx); err == nil && directory.Localization != nil {
		if raw, err := directory.Localization.ListTranslationTitles(ctx, url.Values{"targetLanguage": {locale}}); err == nil {
			var reply struct {
				Titles []struct {
					DocumentID          string `json:"documentId"`
					PublishedRevisionID string `json:"publishedRevisionId"`
					Title               string `json:"title"`
					Description         string `json:"description"`
				} `json:"titles"`
			}
			if json.Unmarshal(raw, &reply) == nil {
				for _, item := range reply.Titles {
					result[item.DocumentID] = translatedTitle{item.PublishedRevisionID, item.Title, item.Description}
				}
			}
		}
	}
	titleCache.Lock()
	titleCache.entries[locale] = titleCacheEntry{result, time.Now().Add(time.Minute)}
	titleCache.Unlock()
	return result
}
