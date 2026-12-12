package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	interfacecatalog "nice-wiki/modules/localization/internal/interface"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

type ReadTranslationInput = gen.ReadTranslationInput
type ReadTranslationResult struct {
	Translation gen.Translation       `json:"translation"`
	Units       []gen.TranslationUnit `json:"units"`
	Partial     bool                  `json:"partial"`
	NoticeKey   *string               `json:"noticeKey,omitempty"`
	Title       *string               `json:"title,omitempty"`
	Description *string               `json:"description,omitempty"`
	Body        json.RawMessage       `json:"body"`
	BodyHash    string                `json:"bodyHash"`
}
type manifestWatermark struct {
	ID         string
	Generation int
	State      string
}

func LatestManifest(ctx context.Context, tx *sql.Tx, op OperationContext, document, target string, completedOnly bool) (manifestWatermark, bool, error) {
	query := `SELECT translation_id,generation,state FROM translation_manifests WHERE json_extract(publication_ref,'$.documentId')=? AND target_language=? AND data_epoch=? AND file_ref IS NOT NULL AND file_ref<>'' AND state IN('ready','review','stale','queued','running')`
	if completedOnly {
		query += ` AND state IN('ready','review','stale')`
	}
	// 发布顺序优先，旧任务晚完成也只会留在自己的发布修订下。
	query += ` ORDER BY CAST(json_extract(publication_ref,'$.revision') AS INTEGER) DESC,generation DESC,translation_id DESC LIMIT 1`
	var m manifestWatermark
	err := tx.QueryRowContext(ctx, query, document, target, op.DataEpoch).Scan(&m.ID, &m.Generation, &m.State)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, language.StorageError(err)
}
func ReadTranslation(ctx context.Context, op OperationContext, input ReadTranslationInput) (_ ReadTranslationResult, caught error) {
	defer try.Return(&caught)
	// 公开站点读访客要看的译文；问答只读英文译文，给决策模型筛选材料用。
	try.RejectIf(op.Actor.Kind != "service" || op.Actor.SubjectID != op.CallerService || (op.CallerService != "public-site" && op.CallerService != "qa"), platform.CodeForbidden, false, "公开译文只接受公开站点和问答服务读取")
	source, err := localizationruntime.FetchPublishedSnapshot(ctx, op, input.Document)
	try.Check(err)
	split, err := SplitTranslationUnits(ctx, op, SplitTranslationUnitsInput{Document: input.Document, Source: string(source.Body), TargetLanguage: input.TargetLanguage})
	try.Check(err)
	var latest, prior manifestWatermark
	var selected []manifestWatermark
	var current, previous TranslationObject
	var glossary int
	target := ""
	err = language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var err error
		target, err = interfacecatalog.EnabledLanguage(ctx, tx, input.TargetLanguage)
		if err != nil && op.CallerService == "qa" && platform.IsEnglishTag(input.TargetLanguage) {
			// 问答只说要英文，不知道站点用的是 en 还是 en-US。
			target, err = language.EnabledEnglish(ctx, tx, op)
		}
		try.Check(err)
		var found bool
		latest, found, err = LatestManifest(ctx, tx, op, input.Document.DocumentId, target, false)
		try.Check(err)
		try.RejectIf(!found, platform.CodeNotFound, false, "本语言暂无可交付译文")
		selected = append(selected, latest)
		prior, found, err = LatestManifest(ctx, tx, op, input.Document.DocumentId, target, true)
		try.Check(err)
		if found && prior.ID != latest.ID {
			selected = append(selected, prior)
		}
		total := int64(0)
		for _, m := range selected {
			var size int64
			err = tx.QueryRowContext(ctx, `SELECT json_extract(file_ref,'$.byteSize') FROM translation_manifests WHERE translation_id=?`, m.ID).Scan(&size)
			try.Map(err, language.StorageError)
			total += size
		}
		try.RejectIf(total > 64<<20, platform.CodeBudgetExceeded, false, "新旧译文对象读取超过64MiB预算")
		current, err = ReadObject(ctx, tx, op, latest.ID)
		try.Check(err)
		if len(selected) > 1 {
			previous, err = ReadObject(ctx, tx, op, prior.ID)
			try.Check(err)
		}
		return language.StorageError(tx.QueryRowContext(ctx, `SELECT glossary_generation FROM domain_versions WHERE singleton=1`).Scan(&glossary))
	})
	try.Check(err)
	newest := map[string]gen.TranslationUnit{}
	old := map[string]gen.TranslationUnit{}
	var projectionSources []TranslationObject
	for _, object := range []TranslationObject{current, previous} {
		if object.Translation.Document == input.Document {
			projectionSources = append(projectionSources, object)
		}
	}
	projection, err := BuildProtectedProjection(ctx, op, source.Body, projectionSources)
	try.Check(err)
	for _, id := range split.FallbackBlockIds {
		try.RejectIf(projection.Whole[id] || projection.Rows[id], platform.CodeDependencyUnavailable, false, "受保护块超出可恢复模板范围，保留既有译文等待人工处理")
	}
	for _, u := range current.Units {
		newest[u.UnitId] = u
	}
	for _, u := range previous.Units {
		old[u.UnitId] = u
	}
	result := ReadTranslationResult{Translation: current.Translation, Units: []gen.TranslationUnit{}, Partial: len(split.FallbackBlockIds) > 0}
	result.Translation.Document = input.Document
	result.Translation.TargetLanguage = target
	if current.Translation.Document == input.Document && current.Title != "" {
		title := current.Title
		result.Title = &title
	}
	if current.Translation.Document == input.Document && current.Description != "" {
		description := current.Description
		result.Description = &description
	}
	result.Translation.Total = len(split.Units) + len(split.FallbackBlockIds)
	result.Translation.Completed = 0
	for i, candidate := range split.Units {
		chosen, exists := newest[candidate.UnitId]
		if !exists || chosen.Status == "fallback" || chosen.SourceHash != candidate.SourceHash {
			if p, found := old[candidate.UnitId]; found && p.Status != "fallback" && p.SourceHash == candidate.SourceHash {
				chosen = p
				exists = true
			}
		}
		try.RejectIf(exists && chosen.Status == "fallback" && (chosen.Protected || chosen.Origin == "human"), platform.CodeDependencyUnavailable, false, "人工或受保护旧译未形成可恢复正文")
		if !exists || chosen.SourceHash != candidate.SourceHash || chosen.Status == "fallback" {
			projected, found, partial := try.Triple(ProjectProtectedUnit(projection, split.Templates[i], candidate))
			if found {
				result.Units = append(result.Units, projected)
				result.Partial = result.Partial || partial
				if !partial {
					result.Translation.Completed++
				}
				continue
			}
		}
		if exists && chosen.Status != "fallback" && chosen.SourceHash == candidate.SourceHash {
			if _, parseErr := ParseSlotValues(split.Templates[i].Slots, chosen.TargetText); parseErr == nil {
				// 相同原文块可沿用旧译文，并使用本次发布引用。
				chosen.Document = input.Document
				result.Units = append(result.Units, chosen)
				result.Translation.Completed++
				continue
			}
			try.RejectIf(chosen.Protected || chosen.Origin == "human", platform.CodeDependencyUnavailable, false, "源模板变化后无法安全恢复人工或受保护译文")
			priorText := chosen.TargetText
			candidate.PreviousTargetText = &priorText
		}
		candidate.Status = "fallback"
		result.Partial = true
		result.Units = append(result.Units, candidate)
	}
	for _, unit := range result.Units {
		if unit.Status == "review" {
			result.Translation.State = "review"
			break
		}
	}
	result.Body, err = RestoreSourceTree(source.Body, split.Templates, result.Units)
	try.Check(err)
	try.RejectIf(len(result.Body) > 16<<20, platform.CodeBudgetExceeded, false, "目标正文超过公开渲染16MiB预算")
	result.BodyHash = platform.HashBytes(result.Body)
	if result.Partial {
		key := "translation.partial"
		result.NoticeKey = &key
	}
	_, err = localizationruntime.CheckPublication(ctx, op, input.Document, &source.VisibilityRevision)
	try.Check(err)
	// 远程IO之后再核本地精确水位，不能把新旧片段混装成新成功结果。
	err = language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		now, found, err := LatestManifest(ctx, tx, op, input.Document.DocumentId, target, false)
		try.Check(err)
		try.RejectIf(!found || now != latest, platform.CodeStaleResult, false, "译文读取期间目标水位改变")
		for _, m := range selected {
			var generation int
			var state string
			err = tx.QueryRowContext(ctx, `SELECT generation,state FROM translation_manifests WHERE translation_id=?`, m.ID).Scan(&generation, &state)
			try.Map(err, language.StorageError)
			try.RejectIf(generation != m.Generation || state != m.State, platform.CodeStaleResult, false, "译文读取期间状态改变")
		}
		var g int
		err = tx.QueryRowContext(ctx, `SELECT glossary_generation FROM domain_versions WHERE singleton=1`).Scan(&g)
		try.Map(err, language.StorageError)
		try.RejectIf(g != glossary, platform.CodeStaleResult, false, "译文读取期间术语代数改变")
		return nil
	})
	try.Check(err)
	return result, nil
}

type EditTranslationUnitInput = gen.EditTranslationUnitInput
type EditTranslationUnitResult = gen.EditTranslationUnitResult
type SetUnitProtectionInput = gen.SetUnitProtectionInput
type SetUnitProtectionResult = gen.SetUnitProtectionResult

func EditTranslationUnit(ctx context.Context, op OperationContext, input EditTranslationUnitInput) (EditTranslationUnitResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return EditTranslationUnitResult{}, err
	}
	var result EditTranslationUnitResult
	err := language.Mutate(ctx, op, "localization.EditTranslationUnit", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		object, err := ReadObject(ctx, tx, op, input.TranslationId)
		try.Check(err)
		found := -1
		for i := range object.Units {
			if object.Units[i].UnitId == input.UnitId {
				found = i
				break
			}
		}
		try.RejectIf(found < 0, platform.CodeNotFound, false, "译文单元不存在")
		unit := &object.Units[found]
		try.RejectIf(unit.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "译文单元版本已变化")
		try.RejectIf(unit.SourceText == nil, platform.CodeDependencyUnavailable, false, "译文单元缺少来源，不能核验插值")
		err = CheckInlineTokens(*unit.SourceText, input.TargetText)
		try.Check(err)
		unit.TargetText = input.TargetText
		unit.TargetHash = platform.HashBytes([]byte(input.TargetText))
		unit.Version++
		unit.HumanGeneration++
		unit.Origin = "human"
		unit.Protected = true
		unit.Status = "normal"
		unit.PreviousTargetText = nil
		saved, err := WriteObject(ctx, tx, op, object, object.Translation.Generation)
		try.Check(err)
		result.Unit = saved.Units[found]
		_, err = tx.ExecContext(ctx, `UPDATE translation_jobs SET human_generation=human_generation+1,state=CASE WHEN state IN('queued','running') THEN 'superseded' ELSE state END,updated_at=? WHERE job_id=? AND data_epoch=?`, platform.Now(), input.TranslationId, op.DataEpoch)
		return language.StorageError(err)
	})
	return result, err
}
func SetUnitProtection(ctx context.Context, op OperationContext, input SetUnitProtectionInput) (SetUnitProtectionResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return SetUnitProtectionResult{}, err
	}
	var result SetUnitProtectionResult
	err := language.Mutate(ctx, op, "localization.SetUnitProtection", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		object, err := ReadObject(ctx, tx, op, input.TranslationId)
		try.Check(err)
		found := -1
		for i := range object.Units {
			if object.Units[i].UnitId == input.UnitId {
				found = i
				break
			}
		}
		try.RejectIf(found < 0, platform.CodeNotFound, false, "译文单元不存在")
		unit := &object.Units[found]
		try.RejectIf(unit.Version != input.ExpectedVersion, platform.CodeVersionMismatch, false, "译文单元版本已变化")
		unit.Protected = input.Protected
		unit.Version++
		unit.HumanGeneration++
		saved, err := WriteObject(ctx, tx, op, object, object.Translation.Generation)
		try.Check(err)
		result.Unit = saved.Units[found]
		_, err = tx.ExecContext(ctx, `UPDATE translation_jobs SET human_generation=human_generation+1,state=CASE WHEN state IN('queued','running') THEN 'superseded' ELSE state END,updated_at=? WHERE job_id=? AND data_epoch=?`, platform.Now(), input.TranslationId, op.DataEpoch)
		return language.StorageError(err)
	})
	return result, err
}

func NewTranslationHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"readTranslation": language.JSONHandler(ReadTranslation),
		"listTranslationTitles": language.JSONHandler(ListTranslationTitles, func(i *ListTranslationTitlesInput, r *http.Request) error {
			i.TargetLanguage = r.URL.Query().Get("targetLanguage")
			return nil
		}),
		"createTranslation": language.JSONHandler(CreateTranslation),
		"cancelTranslation": language.JSONHandler(CancelTranslation, func(i *CancelTranslationInput, r *http.Request) error {
			if i.TranslationId != r.PathValue("translationId") {
				return platform.NewError(platform.CodeValidation, false, "取消路径与正文译文不一致")
			}
			return nil
		}),
		"estimateLanguagePlan": language.JSONHandler(EstimateLanguagePlan, func(i *EstimateLanguagePlanInput, r *http.Request) error {
			if i.Language != r.PathValue("tag") {
				return platform.NewError(platform.CodeValidation, false, "语言估价路径与正文语言不一致")
			}
			return nil
		}),
		"approveLanguagePlan": language.JSONHandler(ApproveLanguagePlan, func(i *ApproveLanguagePlanInput, r *http.Request) error {
			if i.Language != r.PathValue("tag") {
				return platform.NewError(platform.CodeValidation, false, "语言批准路径与正文语言不一致")
			}
			return nil
		}),
		"listTranslationProgress": language.JSONHandler(ListTranslationProgress, func(i *ListTranslationProgressInput, r *http.Request) error {
			if r.URL.Query().Has("language") {
				tag := r.URL.Query().Get("language")
				i.Language = &tag
			}
			return nil
		}),
		"readTranslationUnits": language.JSONHandler(ReadTranslationUnits, func(i *ReadTranslationUnitsInput, r *http.Request) error {
			i.TranslationId = r.PathValue("translationId")
			i.Page.Limit = 20
			if r.URL.Query().Has("limit") {
				i.Page.Limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
			}
			if r.URL.Query().Has("cursor") {
				cursor := r.URL.Query().Get("cursor")
				i.Page.Cursor = &cursor
			}
			return nil
		}),
		"editTranslationUnit": language.JSONHandler(EditTranslationUnit, func(i *EditTranslationUnitInput, r *http.Request) error {
			if i.TranslationId != r.PathValue("translationId") || i.UnitId != r.PathValue("unitId") {
				return platform.NewError(platform.CodeValidation, false, "译文路径与正文对象不一致")
			}
			return nil
		}),
		"setUnitProtection": language.JSONHandler(SetUnitProtection, func(i *SetUnitProtectionInput, r *http.Request) error {
			if i.TranslationId != r.PathValue("translationId") || i.UnitId != r.PathValue("unitId") {
				return platform.NewError(platform.CodeValidation, false, "保护操作路径与正文对象不一致")
			}
			return nil
		}),
	}
}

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
