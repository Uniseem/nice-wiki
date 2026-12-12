// Package translation 维护绑定不可变源修订的译文对象；数据库不能替代权威文件。
package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type OperationContext = platform.OperationContext
type TranslationObject struct {
	SchemaVersion    int                   `json:"schemaVersion"`
	Translation      gen.Translation       `json:"translation"`
	SourceTree       json.RawMessage       `json:"sourceTree"`
	Body             json.RawMessage       `json:"body"`
	BodyHash         string                `json:"bodyHash"`
	FallbackBlockIds []string              `json:"fallbackBlockIds"`
	Title            string                `json:"title,omitempty"`       // 目标语言的文档标题（没有则公开页沿用原文）
	Description      string                `json:"description,omitempty"` // 目标语言的搜索摘要（没有则公开页沿用原文）
	Units            []gen.TranslationUnit `json:"units"`
}

func objectPath(root string, t gen.Translation) (_ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!platform.ValidIdentifier(t.Document.DocumentId) || t.Document.DocumentId == "." || t.Document.DocumentId == "..", platform.CodeIntegrityError, false, "译文来源标识不是安全路径段")
	tag := try.Value(language.NormalizeLanguageTag(context.Background(), OperationContext{}, language.NormalizeLanguageTagInput{Tag: t.TargetLanguage}))
	try.RejectIf(tag.Tag != t.TargetLanguage, platform.CodeIntegrityError, false, "译文对象目标语言未规范")
	return filepath.Join(root, "active", "objects", tag.Tag, t.Document.DocumentId, strconv.Itoa(t.Generation)+".json"), nil
}
func ReadObject(ctx context.Context, tx *sql.Tx, op OperationContext, id string) (_ TranslationObject, caught error) {
	defer try.Return(&caught)
	var refJSON sql.NullString
	var epoch string
	err := tx.QueryRowContext(ctx, `SELECT file_ref,data_epoch FROM translation_manifests WHERE translation_id=?`, id).Scan(&refJSON, &epoch)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "译文不存在")
	try.Map(err, language.StorageError)
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "译文数据代次已变化")
	try.RejectIf(!refJSON.Valid, platform.CodeNotFound, false, "译文正文尚未生成")
	var ref gen.ObjectRef
	try.RejectIf(json.Unmarshal([]byte(refJSON.String), &ref) != nil || ref.Owner != "localization" || ref.ObjectId != id, platform.CodeIntegrityError, false, "译文manifest对象引用不合法")
	// 由已提交元数据决定路径，不接受引用中的任意路径。
	var target, documentJSON string
	var generation int
	err = tx.QueryRowContext(ctx, `SELECT target_language,publication_ref,generation FROM translation_manifests WHERE translation_id=?`, id).Scan(&target, &documentJSON, &generation)
	try.Map(err, language.StorageError)
	var document gen.PublishedRevisionRef
	try.RejectIf(json.Unmarshal([]byte(documentJSON), &document) != nil, platform.CodeIntegrityError, false, "译文来源索引损坏")
	store, _ := localizationruntime.LanguageGateway()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "译文存储未装配")
	path, err := objectPath(store.Root(), gen.Translation{TargetLanguage: target, Document: document, Generation: generation})
	try.Check(err)
	info, err := os.Lstat(path)
	try.RejectIf(err != nil || !info.Mode().IsRegular() || info.Size() != int64(ref.ByteSize) || info.Size() > 64<<20, platform.CodeIntegrityError, false, "译文权威对象大小或类型不一致")
	raw, err := os.ReadFile(path)
	try.RejectIf(err != nil || platform.HashBytes(raw) != ref.Sha256, platform.CodeIntegrityError, false, "译文权威对象摘要不一致")
	var object TranslationObject
	try.RejectIf(json.Unmarshal(raw, &object) != nil || object.SchemaVersion != 1 || object.Translation.TranslationId != id || object.Translation.Generation != generation || object.Translation.Document != document || object.Translation.TargetLanguage != target, platform.CodeIntegrityError, false, "译文对象与激活manifest不一致")
	try.RejectIf(len(object.SourceTree) == 0 || string(object.SourceTree) == "null", platform.CodeIntegrityError, false, "译文权威对象缺少完整源树")
	try.RejectIf(len(object.Body) > 16<<20 || object.BodyHash != platform.HashBytes(object.Body), platform.CodeIntegrityError, false, "译文目标树摘要或渲染预算不一致")
	seen := map[string]bool{}
	for i := range object.Units {
		u := &object.Units[i]
		try.RejectIf(seen[u.UnitId] || u.Document != document || u.TargetLanguage != target, platform.CodeIntegrityError, false, "译文单元归属或唯一性不一致")
		seen[u.UnitId] = true
		try.RejectIf(u.TargetHash != platform.HashBytes([]byte(u.TargetText)), platform.CodeIntegrityError, false, "译文单元正文摘要不一致")
		u.FileRef = &ref
		var indexedHash string
		err = tx.QueryRowContext(ctx, `SELECT target_hash,origin,protected,version,human_generation,status FROM translation_units WHERE translation_id=? AND unit_id=? AND data_epoch=?`, id, u.UnitId, op.DataEpoch).Scan(&indexedHash, &u.Origin, &u.Protected, &u.Version, &u.HumanGeneration, &u.Status)
		try.Map(err, language.StorageError)
		try.RejectIf(indexedHash != u.TargetHash, platform.CodeIntegrityError, false, "译文正文索引与权威对象不一致")
	}
	err = tx.QueryRowContext(ctx, `SELECT state FROM translation_manifests WHERE translation_id=?`, id).Scan(&object.Translation.State)
	try.Map(err, language.StorageError)
	return object, nil
}
func WriteObject(ctx context.Context, tx *sql.Tx, op OperationContext, object TranslationObject, previousGeneration int) (_ TranslationObject, caught error) {
	defer try.Return(&caught)
	store, _ := localizationruntime.LanguageGateway()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "译文存储未装配")
	try.RejectIf(len(object.SourceTree) == 0 || string(object.SourceTree) == "null", platform.CodeIntegrityError, false, "译文写入缺少完整源树")
	split := try.Value(SplitTranslationUnits(ctx, op, SplitTranslationUnitsInput{Document: object.Translation.Document, Source: string(object.SourceTree), TargetLanguage: object.Translation.TargetLanguage}))
	targetBody := try.Value(RestoreSourceTree(object.SourceTree, split.Templates, object.Units))
	try.RejectIf(len(targetBody) > 16<<20, platform.CodeBudgetExceeded, false, "目标正文超过公开渲染16MiB预算")
	object.Body = targetBody
	object.BodyHash = platform.HashBytes(targetBody)
	object.FallbackBlockIds = split.FallbackBlockIds
	// 在激活和未来任何付费新批次前，以完整对象真实字节核预算。
	preview, previewErr := platform.CanonicalJSON(object)
	try.RejectIf(previewErr != nil || len(preview) > 64<<20, platform.CodeBudgetExceeded, false, "译文聚合对象超过64MiB预算")
	generation := try.Value(store.ReserveObjectGeneration(object.Translation.TargetLanguage+"/"+object.Translation.Document.DocumentId, previousGeneration+1))
	sourceBytes, sourceErr := platform.CanonicalJSON(object.SourceTree)
	try.RejectIf(sourceErr != nil || platform.HashBytes(sourceBytes) != object.Translation.Document.ContentHash, platform.CodeIntegrityError, false, "译文源树与发布引用摘要不一致")
	object.SchemaVersion = 1
	object.Translation.Generation = generation
	for i := range object.Units {
		object.Units[i].FileRef = nil
		object.Units[i].TargetHash = platform.HashBytes([]byte(object.Units[i].TargetText))
	}
	raw, err := platform.CanonicalJSON(object)
	try.RejectIf(err != nil, platform.CodeInternal, false, "译文对象编码失败")
	try.RejectIf(len(raw) > 64<<20, platform.CodeBudgetExceeded, false, "译文聚合对象超过64MiB预算")
	path, err := objectPath(store.Root(), object.Translation)
	try.Check(err)
	err = os.MkdirAll(filepath.Dir(path), 0700)
	try.Map(err, language.StorageError)
	if existing, readErr := os.ReadFile(path); readErr == nil && string(existing) != string(raw) {
		return TranslationObject{}, platform.NewError(platform.CodeIntegrityError, false, "预留译文对象路径已有不同不可变内容")
	} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return TranslationObject{}, language.StorageError(readErr)
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".translation-")
	try.Map(err, language.StorageError)
	defer os.Remove(temp.Name())
	if _, err = temp.Write(raw); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}
	try.Map(err, language.StorageError)
	err = os.Rename(temp.Name(), path)
	try.Map(err, language.StorageError)
	// 从文件父目录一直同步到active，确保新语言/文档目录也先于SQL提交持久化。
	active := filepath.Join(store.Root(), "active")
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		handle, openErr := os.Open(dir)
		try.Map(openErr, language.StorageError)
		err = handle.Sync()
		_ = handle.Close()
		try.Map(err, language.StorageError)
		if dir == active {
			break
		}
	}
	ref := gen.ObjectRef{Owner: "localization", ObjectId: object.Translation.TranslationId, Version: object.Translation.Generation, Sha256: platform.HashBytes(raw), MediaType: "application/json", ByteSize: len(raw)}
	refRaw, _ := json.Marshal(ref)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE translation_manifests SET generation=?,file_ref=?,updated_at=? WHERE translation_id=? AND generation=? AND data_epoch=?`, object.Translation.Generation, string(refRaw), now, object.Translation.TranslationId, previousGeneration, op.DataEpoch)
	try.Map(err, language.StorageError)
	n, _ := result.RowsAffected()
	try.RejectIf(n != 1, platform.CodeVersionMismatch, false, "译文目标代数已变化")
	for i := range object.Units {
		u := &object.Units[i]
		u.FileRef = &ref
		try.RejectIf(u.SourceText == nil, platform.CodeIntegrityError, false, "译文单元缺少固定原文")
		_, err = tx.ExecContext(ctx, `UPDATE translation_units SET target_file_ref=?,target_text=?,target_hash=?,origin=?,protected=?,version=?,human_generation=?,status=?,previous_target_text=?,updated_at=? WHERE translation_id=? AND unit_id=? AND data_epoch=?`, string(refRaw), u.TargetText, u.TargetHash, u.Origin, u.Protected, u.Version, u.HumanGeneration, u.Status, u.PreviousTargetText, now, object.Translation.TranslationId, u.UnitId, op.DataEpoch)
		try.Map(err, language.StorageError)
	}
	return object, nil
}
