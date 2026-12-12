// Package translation 维护绑定不可变源修订的译文对象；数据库不能替代权威文件。
package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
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

type ReuseTranslationMemoryInput struct {
	SourceHash        string              `json:"sourceHash"`
	SourceText        string              `json:"sourceText"`
	TargetLanguage    string              `json:"targetLanguage"`
	MinimumCharacters int                 `json:"minimumCharacters"`
	Candidate         gen.TranslationUnit `json:"candidate"`
}
type ReuseTranslationMemoryResult struct {
	Unit   *gen.TranslationUnit `json:"unit,omitempty"`
	Reused bool                 `json:"reused"`
}

func ReuseInSnapshot(ctx context.Context, tx *sql.Tx, op OperationContext, input ReuseTranslationMemoryInput) (_ ReuseTranslationMemoryResult, caught error) {
	defer try.Return(&caught)
	if VisibleCharacterCount(input.SourceText) < input.MinimumCharacters {
		return ReuseTranslationMemoryResult{}, nil
	}
	var translationID, unitID string
	err := tx.QueryRowContext(ctx, `SELECT u.translation_id,u.unit_id FROM translation_units u JOIN translation_manifests m ON m.translation_id=u.translation_id CROSS JOIN domain_versions v WHERE v.singleton=1 AND u.source_hash=? AND u.source_text=? AND u.target_language=? AND u.status='normal' AND m.state='ready' AND m.glossary_generation=v.glossary_generation AND u.data_epoch=? AND m.data_epoch=? ORDER BY m.generation DESC,u.translation_id,u.unit_id LIMIT 1`, input.SourceHash, input.SourceText, input.TargetLanguage, op.DataEpoch, op.DataEpoch).Scan(&translationID, &unitID)
	if errors.Is(err, sql.ErrNoRows) {
		return ReuseTranslationMemoryResult{}, nil
	}
	try.Map(err, language.StorageError)
	object, err := ReadObject(ctx, tx, op, translationID)
	try.Check(err)
	for _, stored := range object.Units {
		if stored.UnitId == unitID {
			try.RejectIf(stored.SourceHash != input.SourceHash || stored.SourceText == nil || *stored.SourceText != input.SourceText || stored.Status != "normal", platform.CodeIntegrityError, false, "翻译记忆索引与权威正文不一致")
			unit := input.Candidate
			unit.TargetText = stored.TargetText
			unit.TargetHash = stored.TargetHash
			unit.Origin = "machine"
			unit.Status = "normal"
			return ReuseTranslationMemoryResult{Unit: &unit, Reused: true}, nil
		}
	}
	return ReuseTranslationMemoryResult{}, platform.NewError(platform.CodeIntegrityError, false, "翻译记忆权威对象缺少索引单元")
}

type protectedField struct {
	Values []string
	Fixed  []bool
	Human  bool
}
type slotField struct {
	Key     string
	Anchor  string
	Shape   string
	Indices []int
}
type ProtectedProjection struct {
	Tree   any
	Fields map[string]protectedField
	Shapes map[string]string
	Units  map[string]bool
	Whole  map[string]bool
	Rows   map[string]bool
}

var sourceNodeIDAttributes = map[string]string{"paragraph": "blockId", "heading": "blockId", "blockquote": "blockId", "horizontalRule": "blockId", "bulletList": "blockId", "orderedList": "blockId", "taskList": "blockId", "table": "blockId", "codeBlock": "blockId", "mathBlock": "blockId", "callout": "blockId", "image": "blockId", "attachment": "blockId", "drawing": "blockId", "video": "blockId", "columns": "blockId", "listItem": "itemId", "taskItem": "itemId", "tableRow": "rowId", "tableCell": "cellId", "tableHeader": "cellId", "column": "columnId"}

// ProtectedAnchorShape 保留无ID子树节点类型/字段/数组形状；真实稳定子节点独立定锚。
func ProtectedAnchorShape(root any) string {
	var shape func(any, bool) any
	shape = func(value any, anchored bool) any {
		switch node := value.(type) {
		case map[string]any:
			kind, _ := node["type"].(string)
			if !anchored && sourceNodeIDAttributes[kind] != "" {
				return nil
			}
			result := map[string]any{}
			for key, item := range node {
				if key == "type" {
					result[key] = item
				} else {
					result[key] = shape(item, false)
				}
			}
			return result
		case []any:
			result := []any{}
			for _, item := range node {
				if child := shape(item, false); child != nil {
					result = append(result, child)
				}
			}
			return result
		case string:
			return "string"
		case json.Number:
			return "number"
		case bool:
			return "boolean"
		default:
			return "null"
		}
	}
	raw, _ := platform.CanonicalJSON(shape(root, true))
	return platform.HashBytes(raw)
}

// StableSlotKey 只使用最深真实节点身份及该节点内路径；祖先数组位置不参与对应。
func StableSlotKey(tree any, path []string) (_ string, _ any, caught error) {
	defer try.Return(&caught)
	cursor := tree
	anchor := []string{}
	relative := []string{}
	var anchored any
	for index := 0; index <= len(path); index++ {
		if node, ok := cursor.(map[string]any); ok {
			if attrs, ok := node["attrs"].(map[string]any); ok {
				identity := []string{}
				kind, _ := node["type"].(string)
				name := sourceNodeIDAttributes[kind]
				if id, ok := attrs[name].(string); name != "" && ok && id != "" {
					identity = append(identity, name, id)
				}
				if len(identity) > 0 {
					anchor = append([]string{kind}, identity...)
					relative = []string{}
					anchored = node
				}
			}
		}
		if index == len(path) {
			break
		}
		segment := path[index]
		relative = append(relative, segment)
		switch node := cursor.(type) {
		case map[string]any:
			cursor = node[segment]
		case []any:
			position, err := strconv.Atoi(segment)
			try.RejectIf(err != nil || position < 0 || position >= len(node), platform.CodeIntegrityError, false, "保护模板路径不属于原树")
			cursor = node[position]
		default:
			return "", nil, platform.NewError(platform.CodeIntegrityError, false, "保护模板路径无法定位")
		}
	}
	try.RejectIf(len(anchor) == 0, platform.CodeIntegrityError, false, "保护文本没有真实稳定节点身份")
	raw, _ := platform.CanonicalJSON(struct{ Anchor, Path []string }{anchor, relative})
	return string(raw), anchored, nil
}

// CollectSlotFields 把同一text/alt的URL分段放在一起，不能用段号跨字段猜译文。
func CollectSlotFields(tree any, slots []InlineSlot) (_ []slotField, caught error) {
	defer try.Return(&caught)
	result := []slotField{}
	byPath := map[string]int{}
	byStable := map[string]string{}
	shapes := map[string]string{}
	for index, slot := range slots {
		if len(slot.Path) == 0 {
			continue
		}
		raw, _ := json.Marshal(slot.Path)
		path := string(raw)
		if position, found := byPath[path]; found {
			result[position].Indices = append(result[position].Indices, index)
			continue
		}
		key, anchored := try.Pair(StableSlotKey(tree, slot.Path))
		var identity struct{ Anchor, Path []string }
		try.RejectIf(json.Unmarshal([]byte(key), &identity) != nil, platform.CodeIntegrityError, false, "稳定字段身份无法编码")
		anchorBytes, _ := platform.CanonicalJSON(identity.Anchor)
		anchor := string(anchorBytes)
		signature, known := shapes[anchor]
		if !known {
			signature = ProtectedAnchorShape(anchored)
			shapes[anchor] = signature
		}
		if prior, found := byStable[key]; found && prior != path {
			return nil, platform.NewError(platform.CodeIntegrityError, false, "真实节点身份不能唯一定位保护字段")
		}
		byStable[key] = path
		byPath[path] = len(result)
		result = append(result, slotField{Key: key, Anchor: anchor, Shape: signature, Indices: []int{index}})
	}
	return result, nil
}

// BuildProtectedProjection 当前对象优先于上一完整代；只读取真实人工/保护单元。
func BuildProtectedProjection(ctx context.Context, op OperationContext, current json.RawMessage, objects []TranslationObject) (_ ProtectedProjection, caught error) {
	defer try.Return(&caught)
	result := ProtectedProjection{Fields: map[string]protectedField{}, Shapes: map[string]string{}, Units: map[string]bool{}, Whole: map[string]bool{}, Rows: map[string]bool{}}
	decoder := json.NewDecoder(strings.NewReader(string(current)))
	decoder.UseNumber()
	try.RejectIf(decoder.Decode(&result.Tree) != nil, platform.CodeIntegrityError, false, "当前保护投影缺少完整源树")
	for _, object := range objects {
		if object.Translation.TranslationId == "" {
			continue
		}
		protected := map[string]gen.TranslationUnit{}
		for _, unit := range object.Units {
			if !unit.Protected && unit.Origin != "human" {
				continue
			}
			protected[unit.UnitId] = unit
			result.Units[unit.UnitId] = true
			parent := unit.UnitId
			if unit.ParentBlockId != nil {
				parent = *unit.ParentBlockId
			}
			if parent == unit.UnitId {
				result.Whole[parent] = true
			} else {
				result.Rows[parent] = true
			}
		}
		if len(protected) == 0 {
			continue
		}
		split := try.Value(SplitTranslationUnits(ctx, op, SplitTranslationUnitsInput{Document: object.Translation.Document, Source: string(object.SourceTree), TargetLanguage: object.Translation.TargetLanguage}))
		var tree any
		decoder = json.NewDecoder(strings.NewReader(string(object.SourceTree)))
		decoder.UseNumber()
		try.RejectIf(decoder.Decode(&tree) != nil, platform.CodeIntegrityError, false, "人工译文原树损坏")
		priorAnchors := map[string]bool{}
		for anchor := range result.Shapes {
			priorAnchors[anchor] = true
		}
		for _, template := range split.Templates {
			unit, found := protected[template.UnitId]
			if !found {
				continue
			}
			try.RejectIf(unit.Status == "fallback", platform.CodeDependencyUnavailable, false, "人工或受保护旧译缺少可恢复结果")
			values := try.Value(ParseSlotValues(template.Slots, unit.TargetText))
			fields := try.Value(CollectSlotFields(tree, template.Slots))
			for _, field := range fields {
				if priorAnchors[field.Anchor] {
					continue
				}
				result.Shapes[field.Anchor] = field.Shape
				if _, newer := result.Fields[field.Key]; newer {
					continue
				}
				value := protectedField{Values: []string{}, Fixed: []bool{}, Human: unit.Origin == "human"}
				for _, index := range field.Indices {
					value.Values = append(value.Values, values[index])
					value.Fixed = append(value.Fixed, template.Slots[index].Fixed)
				}
				result.Fields[field.Key] = value
			}
		}
	}
	// 当前节点即使已没有任何可译text/alt也核形状，不能跳过整个旧人工单元。
	known := map[string]string{}
	for anchor := range result.Shapes {
		var identity []string
		try.RejectIf(json.Unmarshal([]byte(anchor), &identity) != nil || len(identity) != 3, platform.CodeIntegrityError, false, "保护节点身份损坏")
		known[identity[1]+":"+identity[2]] = anchor
	}
	var inspect func(any) error
	inspect = func(value any) (caught error) {
		defer try.Return(&caught)
		switch node := value.(type) {
		case map[string]any:
			kind, _ := node["type"].(string)
			name := sourceNodeIDAttributes[kind]
			if attrs, ok := node["attrs"].(map[string]any); ok && name != "" {
				if id, ok := attrs[name].(string); ok {
					if anchor, found := known[name+":"+id]; found {
						raw, _ := platform.CanonicalJSON([]string{kind, name, id})
						try.RejectIf(string(raw) != anchor || ProtectedAnchorShape(node) != result.Shapes[anchor], platform.CodeDependencyUnavailable, false, "同一稳定节点的无ID结构已变化，旧人工文本归属不能证明")
					}
				}
			}
			for _, child := range node {
				try.Check(inspect(child))
			}
		case []any:
			for _, child := range node {
				try.Check(inspect(child))
			}
		}
		return nil
	}
	try.Check(inspect(result.Tree))
	return result, nil
}

// ProjectProtectedUnit 只复用证明同归属且段形状一致的译值，固定值永远取当前源。
func ProjectProtectedUnit(projection ProtectedProjection, template UnitTemplate, candidate gen.TranslationUnit) (_ gen.TranslationUnit, _ bool, _ bool, caught error) {
	defer try.Return(&caught)
	fields := try.Value(CollectSlotFields(projection.Tree, template.Slots))
	parent := template.ParentBlockId
	inherited := projection.Whole[parent] || (template.UnitId == parent && projection.Rows[parent])
	values := make([]string, len(template.Slots))
	for index, slot := range template.Slots {
		values[index] = slot.Value
	}
	reused := false
	human := false
	partial := false
	for _, field := range fields {
		if oldShape, known := projection.Shapes[field.Anchor]; known && oldShape != field.Shape {
			return gen.TranslationUnit{}, false, false, platform.NewError(platform.CodeDependencyUnavailable, false, "同一稳定节点内的无ID字段形状已改变，不能按数组位置归属人工译值")
		}
		old, found := projection.Fields[field.Key]
		translatable := false
		for _, index := range field.Indices {
			if !template.Slots[index].Fixed {
				translatable = true
			}
		}
		if !translatable {
			continue
		}
		if !found {
			partial = true
			continue
		}
		try.RejectIf(len(old.Values) != len(field.Indices), platform.CodeDependencyUnavailable, false, "人工字段的URL或代码分段形状已改变")
		for position, index := range field.Indices {
			slot := template.Slots[index]
			try.RejectIf(old.Fixed[position] != slot.Fixed, platform.CodeDependencyUnavailable, false, "人工字段的固定值归属无法证明")
			if !slot.Fixed {
				values[index] = old.Values[position]
				reused = true
				human = human || old.Human
			}
		}
	}
	if !reused && !inherited {
		try.RejectIf(projection.Units[candidate.UnitId], platform.CodeDependencyUnavailable, false, "人工单元仍在当前源但原文本归属无法证明")
		return candidate, false, false, nil
	}
	var target strings.Builder
	characters := 0
	for index, slot := range template.Slots {
		number := strconv.Itoa(slot.Index)
		encoded := "<v" + number + "/>"
		if !slot.Fixed {
			encoded = "<i" + number + ">" + html.EscapeString(values[index]) + "</i" + number + ">"
		}
		characters += utf8.RuneCountInString(encoded)
		try.RejectIf(characters > 65536, platform.CodeBudgetExceeded, false, "保护译文投影超过单元65536字符预算")
		target.WriteString(encoded)
	}
	candidate.TargetText = target.String()
	candidate.TargetHash = platform.HashBytes([]byte(candidate.TargetText))
	candidate.Protected = true
	candidate.Status = "review"
	if human {
		candidate.Origin = "human"
	}
	return candidate, true, partial, nil
}
