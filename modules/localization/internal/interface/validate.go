// Package interfacecatalog 维护固定源界面key及严格插值字典。
package interfacecatalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"slices"
	"sort"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
)

type OperationContext = platform.OperationContext

var placeholderPattern = regexp.MustCompile(`\{([A-Za-z][A-Za-z0-9_.]*)\}`)
var htmlPattern = regexp.MustCompile(`(?i)<[/!A-Za-z][^>]*>`)

func SourceCatalog(ctx context.Context, tx *sql.Tx) (_ map[string]gen.InterfaceString, caught error) {
	defer try.Return(&caught)
	var installed int
	try.Map(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM interface_sources`).Scan(&installed), language.StorageError)
	// 新版本加了固定文字时，已有站点也要补进来（已存在的不动）。
	if installed < len(builtinStrings) {
		try.Check(installSource(ctx, tx))
	}
	rows, err := tx.QueryContext(ctx, `SELECT key,value_text,source_hash,placeholders FROM interface_sources ORDER BY key`)
	try.Map(err, language.StorageError)
	defer rows.Close()
	source := map[string]gen.InterfaceString{}
	for rows.Next() {
		var s gen.InterfaceString
		var raw []byte
		err = rows.Scan(&s.Key, &s.Value, &s.SourceHash, &raw)
		try.Map(err, language.StorageError)
		try.RejectIf(json.Unmarshal(raw, &s.Placeholders) != nil || platform.HashBytes([]byte(s.Value)) != s.SourceHash, platform.CodeIntegrityError, false, "固定界面源目录损坏")
		err = CheckString(s, s)
		try.Check(err)
		s.Origin = "builtin"
		s.Protected = false
		s.Version = 0
		source[s.Key] = s
	}
	err = rows.Err()
	try.Map(err, language.StorageError)
	try.RejectIf(len(source) == 0, platform.CodeDependencyUnavailable, false, "固定界面源目录尚未安装")
	return source, nil
}
func CheckString(value gen.InterfaceString, source gen.InterfaceString) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(value.SourceHash != source.SourceHash, platform.CodeVersionMismatch, false, "界面字符串来源已变化")
	expected := append([]string{}, source.Placeholders...)
	actual := append([]string{}, value.Placeholders...)
	sort.Strings(expected)
	sort.Strings(actual)
	captured := []string{}
	for _, m := range placeholderPattern.FindAllStringSubmatch(value.Value, -1) {
		captured = append(captured, m[1])
	}
	sort.Strings(captured)
	try.RejectIf(!slices.Equal(expected, actual) || !slices.Equal(expected, captured), platform.CodeIntegrityError, false, "界面字符串插值名称或数量与来源不一致")
	try.RejectIf(htmlPattern.MatchString(value.Value), platform.CodeIntegrityError, false, "界面字符串禁止HTML")
	return nil
}
func ValidateInSnapshot(ctx context.Context, tx *sql.Tx, strings []gen.InterfaceString) (_ string, caught error) {
	defer try.Return(&caught)
	source, err := SourceCatalog(ctx, tx)
	try.Check(err)
	seen := map[string]bool{}
	for _, value := range strings {
		s, known := source[value.Key]
		try.RejectIf(!known || seen[value.Key], platform.CodeValidation, false, "界面字符串有未知或重复key")
		seen[value.Key] = true
		err = CheckString(value, s)
		try.Check(err)
	}
	ordered := append([]gen.InterfaceString{}, strings...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Key < ordered[j].Key })
	raw, err := platform.CanonicalJSON(ordered)
	try.RejectIf(err != nil, platform.CodeInternal, false, "界面字典编码失败")
	return platform.HashBytes(raw), nil
}
