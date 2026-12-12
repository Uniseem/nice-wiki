package translation

import (
	"context"
	"html"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var inlineTokenPattern = regexp.MustCompile(`</?i[0-9]+>|<v[0-9]+/>`)
var markupPattern = regexp.MustCompile(`<[^>]*>`)

// CheckInlineTokens 要求编号标签完整有序；其余HTML不进入译文。
func CheckInlineTokens(source, target string) (caught error) {
	defer try.Return(&caught)
	a, b := inlineTokenPattern.FindAllString(source, -1), inlineTokenPattern.FindAllString(target, -1)
	try.RejectIf(len(a) != len(b), platform.CodeIntegrityError, false, "译文编号标签数量不一致")
	for i := range a {
		try.RejectIf(a[i] != b[i], platform.CodeIntegrityError, false, "译文编号标签顺序不一致")
	}
	try.RejectIf(markupPattern.MatchString(inlineTokenPattern.ReplaceAllString(target, "")), platform.CodeIntegrityError, false, "译文包含未登记的HTML标签")
	if len(a) > 0 {
		shape := []InlineSlot{}
		for i := 0; i < len(a); i++ {
			token := a[i]
			if strings.HasPrefix(token, "<v") {
				number, err := strconv.Atoi(token[2 : len(token)-2])
				try.RejectIf(err != nil, platform.CodeIntegrityError, false, "源编号值标签不合法")
				shape = append(shape, InlineSlot{Index: number, Fixed: true})
				continue
			}
			try.RejectIf(!strings.HasPrefix(token, "<i"), platform.CodeIntegrityError, false, "源文本编号边界不合法")
			number, err := strconv.Atoi(token[2 : len(token)-1])
			try.RejectIf(err != nil || i+1 >= len(a) || a[i+1] != "</i"+strconv.Itoa(number)+">", platform.CodeIntegrityError, false, "源文本编号未配对")
			shape = append(shape, InlineSlot{Index: number})
			i++
		}
		if _, err := ParseSlotValues(shape, target); err != nil {
			return err
		}
	}
	return nil
}

type ValidateTranslationOutputInput struct {
	SourceUnits     []gen.TranslationUnit `json:"sourceUnits"`
	TranslatedUnits []gen.TranslationUnit `json:"translatedUnits"`
	SourceLanguage  string                `json:"sourceLanguage"`
}
type ValidateTranslationOutputResult struct {
	Valid bool                  `json:"valid"`
	Units []gen.TranslationUnit `json:"units"`
}

func ValidateTranslationOutput(ctx context.Context, op OperationContext, input ValidateTranslationOutputInput) (_ ValidateTranslationOutputResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.SourceLanguage == "", platform.CodeDependencyUnavailable, false, "译文校验缺少已固定原文语言")
	sourceLanguage := try.Value(language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: input.SourceLanguage}))
	try.RejectIf(len(input.SourceUnits) != len(input.TranslatedUnits), platform.CodeIntegrityError, false, "译文块集合不完整")
	byID := map[string]gen.TranslationUnit{}
	for _, u := range input.TranslatedUnits {
		if _, exists := byID[u.UnitId]; exists {
			return ValidateTranslationOutputResult{}, platform.NewError(platform.CodeIntegrityError, false, "译文包含重复块标识")
		}
		byID[u.UnitId] = u
	}
	result := ValidateTranslationOutputResult{Valid: true, Units: []gen.TranslationUnit{}}
	for _, source := range input.SourceUnits {
		translated, ok := byID[source.UnitId]
		try.RejectIf(!ok, platform.CodeIntegrityError, false, "译文缺少本批源块")
		try.RejectIf(source.SourceText == nil, platform.CodeDependencyUnavailable, false, "源块没有固定原文文本")
		try.RejectIf(source.Protected, platform.CodeForbidden, false, "机翻候选不能写入人工保护单元")
		try.Check(CheckInlineTokens(*source.SourceText, translated.TargetText))
		try.RejectIf(!utf8.ValidString(translated.TargetText) || strings.TrimSpace(translated.TargetText) == "" || utf8.RuneCountInString(translated.TargetText) > 65536, platform.CodeIntegrityError, false, "译文正文为空或不是UTF8")
		unit := source
		unit.TargetText = translated.TargetText
		unit.TargetHash = platform.HashBytes([]byte(unit.TargetText))
		unit.Origin = "machine"
		unit.Status = "normal"
		// 专名、产品名和原文中本来就使用目标语言的段落允许保留，长段标记待复核。
		if VisibleCharacterCount(*source.SourceText) >= 20 && sourceLanguage.Tag != source.TargetLanguage && *source.SourceText == translated.TargetText {
			unit.Status = "review"
		}
		result.Units = append(result.Units, unit)
	}
	return result, nil
}

// VisibleCharacterCount 对可翻译原文计Unicode字符，不把编号标签/HTML转义或只读URL算入20字阈值。
func VisibleCharacterCount(text string) int {
	return utf8.RuneCountInString(html.UnescapeString(inlineTokenPattern.ReplaceAllString(text, "")))
}
