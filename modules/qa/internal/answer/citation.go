package answer

import (
	"regexp"
	"strings"

	"nice-wiki/modules/qa/internal/gen"
)

var citationSpelling = regexp.MustCompile(`(?i)\bcitation[.:]([0-9a-f]{8,64})\b`)
var citationMarker = regexp.MustCompile(`(?i)\[\[(citation[.:][a-z0-9_.:-]{1,256}|citationid(?:[.:][a-z0-9_.:-]{1,256})?|[0-9a-f]{16,64})\]\]`)

// normalizeCitationSpelling 只修正分隔符与大小写；来源仍须精确匹配本轮引用白名单，不猜测或补齐ID。
func normalizeCitationSpelling(text string) string {
	return citationSpelling.ReplaceAllStringFunc(text, func(marker string) string {
		return "citation." + strings.ToLower(marker[len("citation."):])
	})
}

// FinalizeCitations 只保留完整且精确命中来源白名单的引用；裸ID、文档ID和虚构标识会清理掉，不会裸露在回答中。
func FinalizeCitations(text string, allowed []gen.Citation) (string, []gen.Citation) {
	byID := map[string]gen.Citation{}
	byDocID := map[string]gen.Citation{}
	for _, citation := range allowed {
		byID[citation.CitationId] = citation
		if citation.Document.DocumentId != "" {
			if _, exists := byDocID[string(citation.Document.DocumentId)]; !exists {
				byDocID[string(citation.Document.DocumentId)] = citation
			}
		}
	}
	used := []gen.Citation{}
	seen := map[string]bool{}
	text = citationMarker.ReplaceAllStringFunc(normalizeCitationSpelling(text), func(marker string) string {
		id := strings.ToLower(marker[2 : len(marker)-2])
		citation, ok := byID[id]
		if !ok {
			if matched, found := byDocID[id]; found {
				citation = matched
				id = matched.CitationId
				ok = true
			}
		}
		if !ok {
			return ""
		}
		if !seen[id] {
			seen[id] = true
			used = append(used, citation)
		}
		return "[[" + id + "]]"
	})
	return text, used
}
