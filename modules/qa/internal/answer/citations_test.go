package answer

import (
	"strings"
	"testing"

	"nice-wiki/modules/qa/internal/gen"
)

func TestOnlyCompleteAllowedMarkersCountAsCitations(t *testing.T) {
	id := "citation." + strings.Repeat("a", 64)
	unknown := "citation." + strings.Repeat("b", 64)
	text, used := FinalizeCitations("裸ID "+id+"；结论 [["+strings.Replace(id, ".", ":", 1)+"]]；虚构 [["+unknown+"]]、[[citation.doc-backup]] 和 [[citationId:doc-backup]]", []gen.Citation{{CitationId: id}})
	if len(used) != 1 || used[0].CitationId != id || strings.Contains(text, unknown) || strings.Contains(text, "doc-backup") || !strings.Contains(text, "[["+id+"]]") {
		t.Fatal("引用没有按完整白名单标识核对")
	}
	_, used = FinalizeCitations("仅提到 "+id, []gen.Citation{{CitationId: id}})
	if len(used) != 0 {
		t.Fatal("裸ID被错误记成有依据引用")
	}
}
