package interfacecatalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	"sort"
)

type ReadInterfaceCatalogInput struct {
	Language        string `json:"language"`
	KnownGeneration *int   `json:"knownGeneration,omitempty"`
}
type ReadInterfaceCatalogResult = gen.ReadInterfaceCatalogResult

func EnabledLanguage(ctx context.Context, tx *sql.Tx, tag string) (_ string, caught error) {
	defer try.Return(&caught)
	wanted := try.Value(language.NormalizeLanguageTag(ctx, OperationContext{}, language.NormalizeLanguageTagInput{Tag: tag}))
	rows, err := tx.QueryContext(ctx, `SELECT language_tag,enabled FROM languages ORDER BY language_tag`)
	try.Map(err, language.StorageError)
	defer rows.Close()
	for rows.Next() {
		var stored string
		var enabled bool
		err = rows.Scan(&stored, &enabled)
		try.Map(err, language.StorageError)
		normalized, err := language.NormalizeLanguageTag(ctx, OperationContext{}, language.NormalizeLanguageTagInput{Tag: stored})
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "语言配置不是有效BCP47")
		if normalized.Tag == wanted.Tag {
			try.RejectIf(!enabled, platform.CodeNotFound, false, "目标语言未启用")
			return wanted.Tag, nil
		}
	}
	err = rows.Err()
	try.Map(err, language.StorageError)
	return "", platform.NewError(platform.CodeNotFound, false, "目标语言未配置")
}
func ReadMerged(ctx context.Context, tx *sql.Tx, op OperationContext, target string) (_ []gen.InterfaceString, caught error) {
	defer try.Return(&caught)
	source := try.Value(SourceCatalog(ctx, tx))
	rows, err := tx.QueryContext(ctx, `SELECT key,source_hash,value_text,placeholders,origin,protected,version FROM interface_catalog WHERE language=? AND data_epoch=? ORDER BY key`, target, op.DataEpoch)
	try.Map(err, language.StorageError)
	defer rows.Close()
	for rows.Next() {
		var value gen.InterfaceString
		var raw []byte
		err = rows.Scan(&value.Key, &value.SourceHash, &value.Value, &raw, &value.Origin, &value.Protected, &value.Version)
		try.Map(err, language.StorageError)
		try.RejectIf(json.Unmarshal(raw, &value.Placeholders) != nil, platform.CodeIntegrityError, false, "界面字典插值索引损坏")
		original, known := source[value.Key]
		try.RejectIf(!known, platform.CodeIntegrityError, false, "持久字典包含未知源key")
		if value.SourceHash != original.SourceHash {
			continue
		}
		err = CheckString(value, original)
		try.Check(err)
		source[value.Key] = value
	}
	err = rows.Err()
	try.Map(err, language.StorageError)
	list := make([]gen.InterfaceString, 0, len(source))
	for _, s := range source {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
	return list, nil
}
func ReadInterfaceCatalog(ctx context.Context, op OperationContext, input ReadInterfaceCatalogInput) (ReadInterfaceCatalogResult, error) {
	result := ReadInterfaceCatalogResult{Strings: []gen.InterfaceString{}}
	err := language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		tag, err := EnabledLanguage(ctx, tx, input.Language)
		try.Check(err)
		err = tx.QueryRowContext(ctx, `SELECT catalog_generation FROM domain_versions WHERE singleton=1`).Scan(&result.Generation)
		try.Map(err, language.StorageError)
		// 未安装源字典不能凭版本号伪造304。
		_, err = SourceCatalog(ctx, tx)
		try.Check(err)
		if input.KnownGeneration != nil && *input.KnownGeneration == result.Generation {
			result.NotModified = true
			return nil
		}
		result.Strings, err = ReadMerged(ctx, tx, op, tag)
		return err
	})
	return result, err
}
