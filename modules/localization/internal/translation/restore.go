package translation

import (
	"encoding/json"
	"html"
	"regexp"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

// RestoreSourceTree 只替换模板指向的text/alt，原链接、代码、公式与全部结构属性保留。
func RestoreSourceTree(source json.RawMessage, templates []UnitTemplate, translated []gen.TranslationUnit) (_ json.RawMessage, caught error) {
	defer try.Return(&caught)
	var tree any
	d := json.NewDecoder(strings.NewReader(string(source)))
	d.UseNumber()
	try.RejectIf(d.Decode(&tree) != nil, platform.CodeIntegrityError, false, "译文还原缺少完整源树")
	byID := map[string]gen.TranslationUnit{}
	known := map[string]bool{}
	for _, template := range templates {
		known[template.UnitId] = true
	}
	for _, unit := range translated {
		try.RejectIf(!known[unit.UnitId], platform.CodeIntegrityError, false, "译文还原包含未知块或表格行")
		if _, exists := byID[unit.UnitId]; exists {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "译文还原存在重复单元")
		}
		byID[unit.UnitId] = unit
	}
	for _, template := range templates {
		unit, exists := byID[template.UnitId]
		if !exists {
			continue
		}
		values, err := ParseSlotValues(template.Slots, unit.TargetText)
		try.Check(err)
		paths := map[string][]string{}
		originals := map[string]string{}
		replacement := map[string]string{}
		order := []string{}
		for i, slot := range template.Slots {
			if len(slot.Path) == 0 {
				continue
			}
			keyBytes, _ := json.Marshal(slot.Path)
			key := string(keyBytes)
			if _, seen := paths[key]; !seen {
				paths[key] = slot.Path
				order = append(order, key)
			}
			originals[key] += slot.Value
			replacement[key] += values[i]
		}
		for _, key := range order {
			err = ReplaceSourceText(tree, paths[key], originals[key], replacement[key])
			try.Check(err)
		}
	}
	raw, err := platform.CanonicalJSON(tree)
	try.RejectIf(err != nil, platform.CodeInternal, false, "译文树还原编码失败")
	err = localizationruntime.ValidateSourcePayload("ContentDocumentBody", raw)
	try.Check(err)
	return raw, nil
}
func ParseSlotValues(slots []InlineSlot, target string) (_ []string, caught error) {
	defer try.Return(&caught)
	result := make([]string, 0, len(slots))
	rest := target
	for _, slot := range slots {
		number := strconv.Itoa(slot.Index)
		if slot.Fixed {
			token := "<v" + number + "/>"
			try.RejectIf(!strings.HasPrefix(rest, token), platform.CodeIntegrityError, false, "译文固定值标签不一致")
			rest = strings.TrimPrefix(rest, token)
			result = append(result, slot.Value)
			continue
		}
		open, close := "<i"+number+">", "</i"+number+">"
		try.RejectIf(!strings.HasPrefix(rest, open), platform.CodeIntegrityError, false, "译文文本标签边界不一致")
		rest = strings.TrimPrefix(rest, open)
		end := strings.Index(rest, close)
		try.RejectIf(end < 0, platform.CodeIntegrityError, false, "译文文本标签缺少结束")
		value := rest[:end]
		try.RejectIf(strings.Contains(value, "<"), platform.CodeIntegrityError, false, "译文文本值含未转义标签")
		result = append(result, html.UnescapeString(value))
		rest = rest[end+len(close):]
	}
	try.RejectIf(rest != "", platform.CodeIntegrityError, false, "译文标签之外含未归属文本")
	return result, nil
}

var textTagPattern = regexp.MustCompile(`</?i\d+/?>`)

func ReplaceSourceText(root any, path []string, expected, replacement string) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(path) == 0 || (path[len(path)-1] != "text" && path[len(path)-1] != "alt"), platform.CodeIntegrityError, false, "译文模板只能定位text或alt")
	cursor := root
	for _, segment := range path[:len(path)-1] {
		switch current := cursor.(type) {
		case map[string]any:
			cursor = current[segment]
		case []any:
			index, err := strconv.Atoi(segment)
			try.RejectIf(err != nil || index < 0 || index >= len(current), platform.CodeIntegrityError, false, "译文模板数组路径不合法")
			cursor = current[index]
		default:
			return platform.NewError(platform.CodeIntegrityError, false, "译文模板路径不是完整源树")
		}
	}
	object, ok := cursor.(map[string]any)
	try.RejectIf(!ok, platform.CodeIntegrityError, false, "译文模板文本节点不合法")
	field := path[len(path)-1]
	value, ok := object[field].(string)
	try.RejectIf(!ok || value != expected, platform.CodeIntegrityError, false, "译文模板与原始文本不一致")
	object[field] = replacement
	return nil
}
