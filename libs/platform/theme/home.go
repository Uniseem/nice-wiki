package theme

import (
	"net/url"
	"path"
	"strings"
	"unicode"
)

// Home 定义公开首页的布局和有序区块。
type Home struct {
	Layout   string        `json:"layout"`
	Image    string        `json:"image,omitempty"`
	ImageAlt LocalizedText `json:"imageAlt,omitempty"`
	Sections []HomeSection `json:"sections"`
}

type LocalizedText map[string]string

func (t LocalizedText) In(locale string) string { return pick(t, locale) }

type HomeSection struct {
	Kind  string        `json:"kind"`
	Title LocalizedText `json:"title,omitempty"`
	Text  LocalizedText `json:"text,omitempty"`
	Limit int           `json:"limit,omitempty"`
	Links []HomeLink    `json:"links,omitempty"`
}

type HomeLink struct {
	Title LocalizedText `json:"title"`
	Text  LocalizedText `json:"text,omitempty"`
	Href  string        `json:"href"`
}

func checkHome(home Home, files map[string][]byte) error {
	if !oneOf(home.Layout, "centered", "split", "editorial") || len(home.Sections) < 1 || len(home.Sections) > 12 {
		return invalid("home 需要有效版式和 1–12 个区块")
	}
	if home.Image != "" && (!assetPattern.MatchString(home.Image) || files[home.Image] == nil || !strings.HasPrefix(assetTypes[path.Ext(home.Image)], "image/")) {
		return invalid("home.image 应指向包内图片")
	}
	if err := checkLocalized("home.imageAlt", home.ImageAlt, 160, false); err != nil {
		return err
	}
	heroes := 0
	for _, section := range home.Sections {
		if !oneOf(section.Kind, "hero", "documents", "links", "text") {
			return invalid("home.sections.kind 取值不合法")
		}
		if err := checkLocalized("home.sections.title", section.Title, 120, false); err != nil {
			return err
		}
		if err := checkLocalized("home.sections.text", section.Text, 1000, section.Kind == "text"); err != nil {
			return err
		}
		if section.Kind == "hero" {
			heroes++
		}
		if section.Limit < 0 || section.Limit > 12 || (section.Limit > 0 && section.Kind != "documents") {
			return invalid("文档区块可指定最多 12 条")
		}
		if len(section.Links) > 8 || (section.Kind == "links") != (len(section.Links) > 0) {
			return invalid("链接区块需要 1–8 个链接")
		}
		for _, link := range section.Links {
			if err := checkLocalized("home.links.title", link.Title, 120, true); err != nil {
				return err
			}
			if err := checkLocalized("home.links.text", link.Text, 400, false); err != nil {
				return err
			}
			if !validHomeHref(link.Href) {
				return invalid("首页链接应为站内绝对路径、HTTPS 地址、$docs 或 $ask")
			}
		}
	}
	if heroes != 1 {
		return invalid("首页需要一个 hero 区块")
	}
	return nil
}

func validHomeHref(href string) bool {
	if href == "$docs" || href == "$ask" {
		return true
	}
	if len(href) > 500 || strings.IndexFunc(href, unicode.IsSpace) >= 0 {
		return false
	}
	u, err := url.Parse(href)
	if err != nil || u.User != nil || strings.Contains(u.Path, `\`) || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return false
	}
	if strings.HasPrefix(href, "/") {
		return u.Host == "" && !strings.HasPrefix(u.Path, "//")
	}
	return u.Scheme == "https" && u.Hostname() != ""
}
