package publicsite

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/public-site/internal/gen"
)

type LoadPublishedBundleInput struct {
	Publication gen.PublishedRevisionRef
	Locale      string
}
type LoadPublishedBundleResult struct {
	Document             TiptapDocument
	Title                string
	UpdatedAt            time.Time
	MediaRefs            []AssetVersionRef
	UntranslatedBlockIDs []string
	Publication          gen.PublishedRevisionRef
	Description          string
	SourceLanguage       string
	ShareImage           *AssetVersionRef
}

// LoadPublishedBundle 读取精确发布对象；复杂富文本无已确认回填规则时保留原文并明确提示。
// 当前只实现不丢失格式的纯文本译文子集，本函数完整翻译合同仍为partial。
func LoadPublishedBundle(ctx context.Context, op platform.OperationContext, in LoadPublishedBundleInput) (_ LoadPublishedBundleResult, caught error) {
	defer try.Return(&caught)
	directory := try.Value(directoryFrom(ctx))
	raw := try.Value(directory.Content.ReadPublishedRevision(ctx, in.Publication.DocumentId, url.Values{"publishedRevisionId": []string{in.Publication.PublishedRevisionId}}))
	var envelope struct {
		Reference gen.PublishedRevisionRef `json:"reference"`
		Body      json.RawMessage          `json:"body"`
		Metadata  *struct {
			Title           string           `json:"title"`
			SourceLanguage  string           `json:"sourceLanguage"`
			SEODescription  *string          `json:"seoDescription"`
			LastPublishedAt *time.Time       `json:"lastPublishedAt"`
			ShareImage      *AssetVersionRef `json:"shareImage"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Metadata == nil || envelope.Metadata.LastPublishedAt == nil {
		return LoadPublishedBundleResult{}, dependency("公开正文元数据权威不完整")
	}
	if !samePublication(envelope.Reference, in.Publication) {
		return LoadPublishedBundleResult{}, stale()
	}
	try.Check(verifyPublishedBody(envelope.Body, in.Publication))
	parsed := try.Value(ParseTiptapDocument(ctx, op, ParseTiptapDocumentInput{envelope.Body, publishedBodyLimit}))
	result := LoadPublishedBundleResult{Document: parsed.Document, Title: envelope.Metadata.Title, UpdatedAt: *envelope.Metadata.LastPublishedAt, MediaRefs: parsed.MediaRefs, UntranslatedBlockIDs: []string{}, Publication: in.Publication, SourceLanguage: envelope.Metadata.SourceLanguage}
	if envelope.Metadata.SEODescription != nil {
		result.Description = *envelope.Metadata.SEODescription
	}
	result.ShareImage = envelope.Metadata.ShareImage
	if in.Locale != result.SourceLanguage {
		translatedTree := false
		translated, readErr := directory.Localization.ReadTranslation(ctx, map[string]any{"document": in.Publication, "targetLanguage": in.Locale})
		units := make(map[string]string)
		if readErr == nil {
			var payload struct {
				Translation *struct {
					Document       gen.PublishedRevisionRef `json:"document"`
					TargetLanguage string                   `json:"targetLanguage"`
				} `json:"translation"`
				Title       *string         `json:"title"`
				Description *string         `json:"description"`
				Body        json.RawMessage `json:"body"`
				Units       []struct {
					UnitID             string                   `json:"unitId"`
					Document           gen.PublishedRevisionRef `json:"document"`
					TargetLanguage     string                   `json:"targetLanguage"`
					TargetText         string                   `json:"targetText"`
					TargetHash         string                   `json:"targetHash"`
					Status             string                   `json:"status"`
					PreviousTargetText string                   `json:"previousTargetText"`
				} `json:"units"`
			}
			if json.Unmarshal(translated, &payload) != nil || payload.Translation == nil || !samePublication(payload.Translation.Document, in.Publication) || payload.Translation.TargetLanguage != in.Locale {
				return LoadPublishedBundleResult{}, dependency("译文来源无法核验")
			}
			if payload.Title != nil && strings.TrimSpace(*payload.Title) != "" {
				result.Title = *payload.Title // 译文带标题就用译文标题，否则沿用原文标题
			}
			if payload.Description != nil && strings.TrimSpace(*payload.Description) != "" {
				result.Description = *payload.Description // 搜索摘要同理
			}
			translatedBody := payload.Body
			for _, unit := range payload.Units {
				if !samePublication(unit.Document, in.Publication) || unit.TargetLanguage != in.Locale {
					return LoadPublishedBundleResult{}, stale()
				}
				text := unit.TargetText
				if unit.Status == "fallback" {
					text = unit.PreviousTargetText
				}
				try.RejectIf(text != "" && unit.Status != "fallback" && string(platform.HashBytes([]byte(text))) != unit.TargetHash, platform.CodeIntegrityError, false, "TRANSLATION_HASH_MISMATCH")
				units[unit.UnitID] = text
				if unit.Status == "fallback" {
					result.UntranslatedBlockIDs = append(result.UntranslatedBlockIDs, unit.UnitID)
				}
			}
			// 译文服务已按块还原好完整目标树：直接用它，保留行内格式；只有没有目标树时才逐块替换文字。
			if len(translatedBody) > 0 {
				if tree, treeErr := ParseTiptapDocument(ctx, op, ParseTiptapDocumentInput{translatedBody, publishedBodyLimit}); treeErr == nil {
					result.Document = tree.Document
					translatedTree = true
				}
			}
		}
		if readErr != nil {
			var problem *platform.Error
			if !errors.As(readErr, &problem) || problem.Code != platform.CodeNotFound {
				return LoadPublishedBundleResult{}, readErr
			}
		}
		var apply func(*TiptapNode)
		apply = func(node *TiptapNode) {
			id := attrString(node.Attrs, "blockId")
			text, exists := units[id]
			simple := (node.Type == "paragraph" || node.Type == "heading") && len(node.Content) == 1 && node.Content[0].Type == "text" && len(node.Content[0].Marks) == 0
			if exists && text != "" && simple {
				node.Content[0].Text = text
				return
			}
			if id != "" && nodeText(*node) != "" {
				result.UntranslatedBlockIDs = append(result.UntranslatedBlockIDs, id)
			}
			for i := range node.Content {
				apply(&node.Content[i])
			}
		}
		// 用了完整译文树时，缺译的块已按 fallback 单元记下，不再逐块比对（否则所有块都会被当成未翻译）。
		if !translatedTree {
			for i := range result.Document.Content {
				apply(&result.Document.Content[i])
			}
		}
	}
	revision := in.Publication.Revision
	checked := try.Value(CheckPublication(ctx, op, CheckPublicationInput{in.Publication.DocumentId, in.Locale, &revision, string(op.DataEpoch)}))
	if !samePublication(checked.Publication, in.Publication) {
		return LoadPublishedBundleResult{}, stale()
	}
	return result, nil
}

type ResolvePublicMediaInput struct {
	MediaRefs   []AssetVersionRef
	Publication gen.PublishedRevisionRef
}
type ResolvePublicMediaResult struct{ Assets []PublicAsset }

// ResolvePublicMedia 只接收精确发布引用，不从单个revision数字推断文档权限。
// media不可达时返回空清单，渲染器依合同输出固定占位，不生成未知地址。
func ResolvePublicMedia(ctx context.Context, op platform.OperationContext, in ResolvePublicMediaInput) (_ ResolvePublicMediaResult, caught error) {
	defer try.Return(&caught)
	if len(in.MediaRefs) == 0 {
		return ResolvePublicMediaResult{[]PublicAsset{}}, nil
	}
	directory := try.Value(directoryFrom(ctx))
	if directory.Media == nil {
		return ResolvePublicMediaResult{[]PublicAsset{}}, nil
	}
	raw, err := directory.Media.BuildDeliveryManifest(ctx, map[string]any{"assets": in.MediaRefs, "publishedReference": in.Publication, "previewId": nil, "previewToken": nil})
	if err != nil {
		var failure *platform.Error
		if errors.As(err, &failure) && failure.Code == platform.CodeDependencyUnavailable {
			return ResolvePublicMediaResult{[]PublicAsset{}}, nil
		}
		return ResolvePublicMediaResult{}, err
	}
	var response struct {
		Manifest *struct {
			PublishedReference *gen.PublishedRevisionRef `json:"publishedReference"`
			Items              []struct {
				Asset       AssetVersionRef `json:"asset"`
				URL         string          `json:"url"`
				CachePolicy string          `json:"cachePolicy"`
				Width       int             `json:"width"`
				Height      int             `json:"height"`
				Variants    []struct {
					Width  int             `json:"width"`
					Height int             `json:"height"`
					Asset  AssetVersionRef `json:"asset"`
				} `json:"variants"`
			} `json:"items"`
		} `json:"manifest"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Manifest == nil || response.Manifest.PublishedReference == nil || !samePublication(*response.Manifest.PublishedReference, in.Publication) {
		return ResolvePublicMediaResult{}, dependency("公开资源manifest来源无法核验")
	}
	requested := make(map[AssetVersionRef]bool, len(in.MediaRefs))
	for _, asset := range in.MediaRefs {
		requested[asset] = true
	}
	assets := make([]PublicAsset, 0, len(response.Manifest.Items))
	for _, item := range response.Manifest.Items {
		try.RejectIf(!requested[item.Asset] || item.CachePolicy != "immutable_public" || !safeLink(item.URL), platform.CodeIntegrityError, false, "MEDIA_MANIFEST_MISMATCH")
		asset := PublicAsset{Asset: item.Asset, URL: item.URL, Width: item.Width, Height: item.Height, Srcset: []ImageSource{}}
		for _, variant := range item.Variants {
			asset.Srcset = append(asset.Srcset, ImageSource{Width: variant.Width, URL: "/v1/assets/" + variant.Asset.AssetID + "/bytes?sha=" + variant.Asset.SHA256})
		}
		if len(asset.Srcset) > 0 && item.Width > 0 {
			asset.Srcset = append(asset.Srcset, ImageSource{Width: item.Width, URL: item.URL})
		}
		assets = append(assets, asset)
	}
	return ResolvePublicMediaResult{assets}, nil
}
