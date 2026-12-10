package publicsite

import (
	"context"
	"encoding/json"
	"net/url"

	"nice-wiki/libs/platform/theme"
)

type landingPage struct {
	homePage
	Layout   string
	Image    string
	ImageAlt string
	Sections []landingSection
	Actions  []landingLink
}

type landingSection struct {
	Kind  string
	Title string
	Text  string
	Links []landingLink
}

type landingLink struct {
	Title     string
	Text      string
	Href      string
	Secondary bool
}

func buildLanding(ctx context.Context, page homePage, meta siteMeta, nodes []NavigationNode) landingPage {
	home := meta.Theme.Home
	if home == nil {
		home = &theme.Home{Layout: "centered", Sections: []theme.HomeSection{{Kind: "hero"}, {Kind: "documents"}}}
	}
	out := landingPage{homePage: page, Layout: home.Layout, Actions: landingActions(ctx, page, len(meta.Home.Buttons) > 0)}
	out.HasFooter = true
	if meta.Home.PageLayout != "" {
		out.Layout = meta.Home.PageLayout
	}
	if home.Image != "" {
		out.Image, out.ImageAlt = meta.Theme.AssetBase+home.Image, home.ImageAlt.In(page.Locale)
	}
	for _, block := range home.Sections {
		section := landingSection{Kind: block.Kind, Title: block.Title.In(page.Locale), Text: block.Text.In(page.Locale)}
		switch block.Kind {
		case "documents":
			if section.Title == "" {
				section.Title = page.T("文档")
			}
			limit := block.Limit
			if limit == 0 {
				limit = 6
			}
			for _, node := range nodes[:min(limit, len(nodes))] {
				section.Links = append(section.Links, landingLink{Title: node.Title, Href: node.CanonicalPath})
			}
			if len(section.Links) == 0 {
				continue
			}
		case "links":
			for _, link := range block.Links {
				href := link.Href
				switch href {
				case "$docs":
					href = page.WikiURL
				case "$ask":
					href = page.AskURL
				}
				if href != "" {
					section.Links = append(section.Links, landingLink{Title: link.Title.In(page.Locale), Text: link.Text.In(page.Locale), Href: href})
				}
			}
			if len(section.Links) == 0 {
				continue
			}
		}
		out.Sections = append(out.Sections, section)
	}
	return out
}

func landingActions(ctx context.Context, page homePage, hasCustomActions bool) []landingLink {
	var actions []landingLink
	if hasCustomActions {
		directory, err := directoryFrom(ctx)
		if err == nil && directory.SiteConfig != nil {
			raw, err := directory.SiteConfig.ReadPublicHome(ctx, url.Values{"language": {page.Locale}})
			var snapshot struct {
				Home struct {
					Buttons []struct {
						Text     string
						Style    string
						Disabled bool
						Href     string
					}
				}
			}
			if err == nil && json.Unmarshal(raw, &snapshot) == nil {
				for _, button := range snapshot.Home.Buttons {
					if !button.Disabled && button.Href != "" {
						actions = append(actions, landingLink{Title: button.Text, Href: button.Href, Secondary: button.Style == "secondary"})
					}
				}
			}
		}
	}
	if len(actions) == 0 {
		if page.WikiURL != "" {
			actions = append(actions, landingLink{Title: page.T("进入文档"), Href: page.WikiURL})
		}
		if page.AskURL != "" {
			actions = append(actions, landingLink{Title: page.T("AI 问答"), Href: page.AskURL, Secondary: page.WikiURL != ""})
		}
	}
	return actions
}
