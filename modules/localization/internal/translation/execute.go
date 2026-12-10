package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

var errTranslationCancelled = errors.New("翻译已被取消")
var errTranslationSuperseded = errors.New("翻译来源已被新发布替换")

// executing 记着本进程里正在翻的译文，同一份不会被翻两次。
var executing sync.Map

// ExecuteTranslation 把一份 queued 译文翻译完成：按批调用模型、逐条校验、写出权威译文对象并置 ready；失败置 failed。
// 进程重启后接着翻 running 的译文也走这里：已完成的批次按幂等键由模型网关复用，不重复花钱。
func ExecuteTranslation(ctx context.Context, op OperationContext, translationID string) {
	run, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if _, busy := executing.LoadOrStore(translationID, stop); busy {
		return
	}
	defer executing.Delete(translationID)
	work, cancel := context.WithTimeout(run, 15*time.Minute)
	defer cancel()
	work = maintenance.WithPromptRun(work)
	if err := runTranslation(work, op, translationID); errors.Is(err, errTranslationCancelled) || errors.Is(context.Cause(work), errTranslationCancelled) {
		return
	} else if errors.Is(err, errTranslationSuperseded) {
		if err = language.WriteData(ctx, op, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE translation_manifests SET state='stale',updated_at=?
				WHERE translation_id=? AND data_epoch=? AND state IN('queued','running')`, platform.Now(), translationID, op.DataEpoch)
			return language.StorageError(err)
		}); err != nil {
			maintenance.Report(op, maintenance.FromError("localization", "retire-translation", translationID, err))
		}
		return
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "翻译失败 translation=%s err=%v\n", translationID, err)
		fail, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		fault := maintenance.FromError("localization", "translate-document", translationID, err)
		fault.PromptVersions = maintenance.PromptVersions(work)
		var publication json.RawMessage
		var target string
		if commitErr := language.WriteData(fail, op, func(tx *sql.Tx) error {
			var ref string
			err := tx.QueryRowContext(fail, `UPDATE translation_manifests SET state='failed',updated_at=?
				WHERE translation_id=? AND data_epoch=? AND state IN('queued','running') RETURNING publication_ref,target_language`,
				platform.Now(), translationID, op.DataEpoch).Scan(&ref, &target)
			publication = json.RawMessage(ref)
			return language.StorageError(err)
		}); commitErr != nil {
			maintenance.Report(op, maintenance.FromError("localization", "record-translation-failure", translationID, commitErr))
			return
		}
		details := map[string]any{"document": publication, "targetLanguage": target, "translationId": translationID}
		var invalid *translationValidationError
		if errors.As(err, &invalid) {
			ids := slices.Sorted(maps.Keys(invalid.Units))
			samples := make(map[string]translationCorrection)
			for _, id := range ids[:min(3, len(ids))] {
				samples[id] = invalid.Units[id]
			}
			details["invalidUnitCount"], details["units"] = len(ids), samples
		}
		fault.Details, _ = json.Marshal(details)
		maintenance.Report(op, fault)
	}
}

func runTranslation(ctx context.Context, op OperationContext, translationID string) error {
	var document gen.PublishedRevisionRef
	var target string
	err := language.WriteData(ctx, op, func(tx *sql.Tx) error {
		var ref string
		if err := tx.QueryRowContext(ctx, `SELECT publication_ref,target_language FROM translation_manifests WHERE translation_id=? AND data_epoch=?`, translationID, op.DataEpoch).Scan(&ref, &target); err != nil {
			return language.StorageError(err)
		}
		if json.Unmarshal([]byte(ref), &document) != nil {
			return platform.NewError(platform.CodeIntegrityError, false, "译文来源引用损坏")
		}
		_, err := tx.ExecContext(ctx, `UPDATE translation_manifests SET state='running',updated_at=? WHERE translation_id=? AND state='queued'`, platform.Now(), translationID)
		return language.StorageError(err)
	})
	if err != nil {
		return err
	}
	source, err := localizationruntime.FetchPublishedSnapshot(ctx, op, document)
	if err != nil {
		return translationSourceError(err)
	}
	split, err := SplitTranslationUnits(ctx, op, SplitTranslationUnitsInput{Document: document, Source: string(source.Body), TargetLanguage: target})
	if err != nil {
		return err
	}
	route, err := localizationruntime.ResolvePlanTaskRoute(ctx, op, "localization.document")
	if err != nil {
		return err
	}
	prompt, err := maintenance.UsePrompt(ctx, documentPromptName)
	if err != nil {
		return err
	}
	memory := platform.MemoryContext{TaskID: "localization.document", Language: target, VersionHash: platform.HashBytes(nil)}
	// 这篇文档上一份完成的译文里，原文没变的单元直接沿用，只把新增或改过的单元交给模型。
	// 人工改过或受保护的单元（及受保护整块下新出现的单元）不交给模型，规则同 PlanIncrementalTranslation。
	previous := map[string]gen.TranslationUnit{}
	wholeProtected, rowProtected := map[string]bool{}, map[string]bool{}
	err = language.ReadData(ctx, op, func(tx *sql.Tx) error {
		prior, found, err := LatestManifest(ctx, tx, op, document.DocumentId, target, true)
		if err != nil || !found || prior.ID == translationID {
			return err
		}
		object, err := ReadObject(ctx, tx, op, prior.ID)
		if err != nil {
			return err
		}
		for _, unit := range object.Units {
			if unit.Status == "fallback" {
				continue
			}
			previous[unit.UnitId] = unit
			if protectedUnit(unit) {
				if unit.ParentBlockId == nil || *unit.ParentBlockId == unit.UnitId {
					wholeProtected[unit.UnitId] = true
				} else {
					rowProtected[*unit.ParentBlockId] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	translated := make([]gen.TranslationUnit, 0, len(split.Units))
	// 每次调用模型之前都确认译文没被取消，正文批次和标题一样。
	templates := make(map[string]UnitTemplate, len(split.Templates))
	for _, template := range split.Templates {
		templates[template.UnitId] = template
	}
	var batches [][]gen.TranslationUnit
	var batch []gen.TranslationUnit
	size := 0
	// 表格按行交给模型、译完再拼回的整表单元，及其各行的临时单元 ID（即行的 rowId）。
	type tableParts struct {
		unit gen.TranslationUnit
		rows []string
	}
	var tables []tableParts
	flush := func() {
		if len(batch) == 0 {
			return
		}
		batches = append(batches, batch)
		batch, size = nil, 0
	}
	// 每批控制在约 1500 字节原文：日文等语言的译文词元多，批太大时一次回复要写很久，容易超出请求超时。
	enqueue := func(unit gen.TranslationUnit, text string) {
		if size+len(text) > 1500 || len(batch) >= 12 {
			flush()
		}
		batch = append(batch, unit)
		size += len(text)
	}
	for i, unit := range split.Units {
		text := *unit.SourceText
		parent := unit.UnitId
		if unit.ParentBlockId != nil {
			parent = *unit.ParentBlockId
		}
		prior, ok := previous[unit.UnitId]
		if ok && protectedUnit(prior) {
			// previousTargetText 不为空表示上一轮起人工旧译就已套不进原文，还在等人重新对齐。
			pending := prior.PreviousTargetText
			fits := pending == nil
			if fits && prior.SourceHash != unit.SourceHash {
				_, parseErr := ParseSlotValues(split.Templates[i].Slots, prior.TargetText)
				fits = parseErr == nil
			}
			if fits {
				// 原文变了但旧译文还套得进新原文的标签结构：沿用并标待复核。
				if prior.SourceHash != unit.SourceHash {
					prior.SourceHash, prior.Status = unit.SourceHash, "review"
				}
				prior.Document, prior.TargetLanguage, prior.SourceText, prior.PreviousTargetText = document, unit.TargetLanguage, unit.SourceText, nil
				translated = append(translated, prior)
				continue
			}
			// 套不进（如原文局部加粗后文本段数变了）：不交给模型，也不省略。
			// 本单元先显示原文并标待复核、保持保护，人工旧译放进 previousTargetText 留待对齐。
			if pending == nil {
				old := prior.TargetText
				pending = &old
			}
			unit.Origin, unit.Protected, unit.Status, unit.PreviousTargetText = prior.Origin, true, "review", pending
			unit.Version, unit.HumanGeneration = prior.Version, prior.HumanGeneration
			translated = append(translated, unit)
			continue
		}
		if !ok && (wholeProtected[parent] || (unit.UnitId == parent && rowProtected[parent])) {
			// 受保护整块下新出现的单元同样不交给模型：先显示原文，标保护和待复核。
			unit.Protected, unit.Status = true, "review"
			translated = append(translated, unit)
			continue
		}
		if ok && prior.SourceHash == unit.SourceHash {
			prior.Document, prior.TargetLanguage, prior.SourceText, prior.PreviousTargetText = document, unit.TargetLanguage, unit.SourceText, nil
			translated = append(translated, prior)
			continue
		}
		if VisibleCharacterCount(text) == 0 && strings.TrimSpace(inlineTokenPattern.ReplaceAllString(text, "")) == "" {
			// 没有可见文字（只有编号标签或空白）的单元不必翻译，沿用原文。
			unit.TargetText = text
			unit.TargetHash = platform.HashBytes([]byte(text))
			unit.Origin, unit.Status = "machine", "normal"
			translated = append(translated, unit)
			continue
		}
		// 表格按行翻译和校验，各行完成后拼回整表单元。
		if rows := split.Templates[i].Rows; len(rows) > 1 {
			parts := tableParts{unit: unit}
			for _, row := range rows {
				slots := split.Templates[i].Slots[row.Start:row.End]
				rowText := SlotText(slots)
				part := unit
				part.UnitId, part.SourceText, part.ParentBlockId = row.RowId, &rowText, &unit.UnitId
				templates[row.RowId] = UnitTemplate{UnitId: row.RowId, ParentBlockId: unit.UnitId, Slots: slots}
				parts.rows = append(parts.rows, row.RowId)
				if VisibleCharacterCount(rowText) == 0 && strings.TrimSpace(inlineTokenPattern.ReplaceAllString(rowText, "")) == "" {
					part.TargetText, part.TargetHash, part.Origin, part.Status = rowText, platform.HashBytes([]byte(rowText)), "machine", "normal"
					translated = append(translated, part)
					continue
				}
				enqueue(part, rowText)
			}
			tables = append(tables, parts)
			continue
		}
		enqueue(unit, text)
	}
	flush()
	// 标题、摘要和各正文批次共享档位槽位，结果按原文顺序组装。
	var metadata []gen.TranslationUnit
	for _, field := range []struct{ prefix, text string }{{"title.", source.Title}, {"description.", source.Description}} {
		if text := field.text; strings.TrimSpace(text) != "" {
			hash := platform.HashBytes([]byte(text))
			metadata = append(metadata, gen.TranslationUnit{UnitId: field.prefix + hash[:16], SourceText: &text, SourceHash: hash, TargetLanguage: target})
		}
	}
	var metaResult []gen.TranslationUnit
	count := len(batches)
	if len(metadata) > 0 {
		count++
	}
	results := make([][]gen.TranslationUnit, len(batches))
	err = platform.RunParallel(ctx, count, route.Concurrency, func(work context.Context, index int) error {
		if index == len(batches) {
			var err error
			metaResult, err = translateBatch(work, op, translationID, route, memory, source, templates, metadata, prompt.Body)
			return err
		}
		done, err := translateBatch(work, op, translationID, route, memory, source, templates, batches[index], prompt.Body)
		results[index] = done
		return err
	})
	if ctx.Err() == nil {
		if _, visibilityErr := localizationruntime.CheckPublication(ctx, op, document, nil); visibilityErr != nil {
			sourceErr := translationSourceError(visibilityErr)
			if errors.Is(sourceErr, errTranslationSuperseded) || err == nil {
				return sourceErr
			}
		}
	}
	if err != nil {
		return err
	}
	for _, result := range results {
		translated = append(translated, result...)
	}
	// 将完成校验的表格行拼回整表。
	if len(tables) > 0 {
		byID := make(map[string]gen.TranslationUnit, len(translated))
		for _, unit := range translated {
			byID[unit.UnitId] = unit
		}
		for _, table := range tables {
			var text strings.Builder
			status := table.unit.Status
			status = "normal"
			for _, id := range table.rows {
				row := byID[id]
				if row.Status == "review" {
					status = row.Status
				}
				delete(byID, id)
				text.WriteString(row.TargetText)
			}
			unit := table.unit
			unit.TargetText, unit.Origin, unit.Status = text.String(), "machine", status
			unit.TargetHash = platform.HashBytes([]byte(unit.TargetText))
			byID[unit.UnitId] = unit
		}
		ordered := make([]gen.TranslationUnit, 0, len(split.Units))
		for _, unit := range split.Units {
			if done, found := byID[unit.UnitId]; found {
				ordered = append(ordered, done)
			}
		}
		translated = ordered
	}
	title, description := "", ""
	for _, unit := range metaResult {
		if strings.HasPrefix(unit.UnitId, "title.") {
			title = strings.TrimSpace(unit.TargetText)
		} else {
			description = strings.TrimSpace(unit.TargetText)
		}
	}
	return language.WriteData(ctx, op, func(tx *sql.Tx) error {
		// 最后一批调用期间被取消的，不再写出结果。
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM translation_manifests WHERE translation_id=?`, translationID).Scan(&state); err != nil {
			return language.StorageError(err)
		}
		if state != "running" {
			return errTranslationCancelled
		}
		finished := "ready"
		for _, unit := range translated {
			if unit.Status == "review" {
				finished = "review"
				break
			}
		}
		object := TranslationObject{Title: title, Description: description,
			Translation: gen.Translation{TranslationId: translationID, Document: document, TargetLanguage: target, State: gen.TranslationState(finished), Total: len(translated), Completed: len(translated), MemoryVersionHash: memory.VersionHash},
			SourceTree:  split.SourceTree, Units: translated,
		}
		if _, err := WriteObject(ctx, tx, op, object, 0); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE translation_manifests SET state=?,updated_at=? WHERE translation_id=? AND state='running'`, finished, platform.Now(), translationID)
		return language.StorageError(err)
	})
}

func translationSourceError(err error) error {
	var failure *platform.Error
	if errors.As(err, &failure) && (failure.Code == platform.CodeStaleResult || failure.Code == platform.CodeNotFound) {
		return errTranslationSuperseded
	}
	return err
}

// protectedUnit 人工改过或标了保护的译文单元，不能被机器译文覆盖。
func protectedUnit(unit gen.TranslationUnit) bool {
	return unit.Protected || unit.Origin == "human"
}

// translationValidationError 向维护信箱附上格式校验结果，由维护任务选择下一步。
type translationValidationError struct {
	Problem *platform.Error
	Units   map[string]translationCorrection
}

func (e *translationValidationError) Error() string { return e.Problem.Error() }
func (e *translationValidationError) Unwrap() error { return e.Problem }

func translateBatch(ctx context.Context, op OperationContext, translationID string, route localizationruntime.PlanTaskRoute, memory platform.MemoryContext, source localizationruntime.PublishedSnapshot, templates map[string]UnitTemplate, batch []gen.TranslationUnit, instruction string) ([]gen.TranslationUnit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if translationCancelled(ctx, op, translationID) {
		return nil, errTranslationCancelled
	}
	segments := make(map[string][]string, len(batch))
	for _, unit := range batch {
		if template, ok := templates[unit.UnitId]; ok {
			for _, slot := range template.Slots {
				if !slot.Fixed {
					segments[unit.UnitId] = append(segments[unit.UnitId], slot.Value)
				}
			}
		} else {
			segments[unit.UnitId] = []string{*unit.SourceText}
		}
	}
	prompt, err := BuildTranslationPrompt(ctx, op, BuildTranslationPromptInput{
		SourceUnits: batch, SectionTitle: source.Title, Memory: memory, PromptBody: instruction, TextSegments: segments,
	})
	if err != nil {
		return nil, err
	}
	request := platform.CreateInvocationInput{
		TaskID: "localization.document", ProfileID: route.ProfileID, ExpectedRouteVersion: route.RouteVersion,
		Capability: platform.CapabilityChat, Messages: prompt.Messages, MaximumOutputTokens: 4000,
	}
	raw, err := platform.CanonicalJSON(request)
	if err != nil {
		return nil, err
	}
	key := "translate." + platform.HashBytes(append([]byte(translationID+":"), raw...))
	request.IDempotencyKey = key
	outcome, err := localizationruntime.InvokeModel(ctx, op, platform.InvokeModelRequest{IDempotencyKey: key, Request: request})
	if err != nil {
		return nil, err
	}
	if outcome.State != "completed" {
		for _, event := range outcome.Events {
			if event.Code != "" {
				return nil, platform.NewError(event.Code, false, "翻译模型调用失败")
			}
		}
		return nil, platform.NewError(platform.CodeDependencyUnavailable, false, "翻译模型未返回可用结果")
	}
	issues := make(map[string]translationCorrection)
	invalid := func() ([]gen.TranslationUnit, error) {
		return nil, &translationValidationError{Problem: platform.NewError(platform.CodeValidation, false, "译文格式校验失败"), Units: issues}
	}
	var reply struct {
		Units []struct {
			UnitID   string   `json:"unitId"`
			Segments []string `json:"segments"`
		} `json:"units"`
	}
	if outcome.CurrentSnapshot == nil || outcome.CurrentSnapshot.Output == nil || outcome.CurrentSnapshot.Output.Text == nil ||
		json.Unmarshal([]byte(stripCodeFence(*outcome.CurrentSnapshot.Output.Text)), &reply) != nil {
		issues[batch[0].UnitId] = translationCorrection{Reason: "模型结果缺少有效的 units JSON 数组"}
		return invalid()
	}
	answers := make(map[string][]string, len(reply.Units))
	duplicates := make(map[string]bool)
	for _, item := range reply.Units {
		if _, exists := answers[item.UnitID]; exists {
			duplicates[item.UnitID] = true
		}
		answers[item.UnitID] = item.Segments
	}
	var done []gen.TranslationUnit
	for _, unit := range batch {
		if duplicates[unit.UnitId] {
			issues[unit.UnitId] = translationCorrection{Reason: "同一 unitId 返回多条译文"}
			continue
		}
		values, found := answers[unit.UnitId]
		if !found {
			issues[unit.UnitId] = translationCorrection{Reason: "缺少该单元的译文"}
			continue
		}
		if len(values) != len(segments[unit.UnitId]) {
			issues[unit.UnitId] = translationCorrection{Reason: "模型返回的文本片段数量与原文不一致"}
			continue
		}
		template := templates[unit.UnitId]
		text := ""
		if template.UnitId == "" {
			text = values[0]
		} else {
			slots := slices.Clone(template.Slots)
			index := 0
			for i := range slots {
				if !slots[i].Fixed {
					slots[i].Value = values[index]
					index++
				}
			}
			text = SlotText(slots)
		}
		if err := validateTranslatedTemplate(template, *unit.SourceText, text); err != nil {
			problem := maintenance.FromError("localization", "validate-markdown", unit.UnitId, err)
			issues[unit.UnitId] = translationCorrection{Reason: problem.Summary}
			continue
		}
		checked, err := ValidateTranslationOutput(ctx, op, ValidateTranslationOutputInput{SourceUnits: []gen.TranslationUnit{unit}, TranslatedUnits: []gen.TranslationUnit{{UnitId: unit.UnitId, TargetText: text}}, SourceLanguage: source.SourceLanguage})
		if err != nil {
			problem := maintenance.FromError("localization", "validate-translation", unit.UnitId, err)
			issues[unit.UnitId] = translationCorrection{Reason: problem.Summary}
			continue
		}
		done = append(done, checked.Units...)
	}
	if len(answers) > len(batch) {
		issues[batch[0].UnitId] = translationCorrection{Reason: "模型返回了本批范围外的单元"}
	}
	if len(issues) > 0 {
		return invalid()
	}
	return done, nil
}

func validateTranslatedTemplate(template UnitTemplate, source, target string) error {
	if template.UnitId == "" {
		return checkMarkdownStructure(source, target)
	}
	values, err := ParseSlotValues(template.Slots, target)
	if err != nil {
		return err
	}
	originals, replaced := map[string]string{}, map[string]string{}
	for i, slot := range template.Slots {
		if len(slot.Path) == 0 {
			continue
		}
		if err := checkMarkdownStructure(slot.Value, values[i]); err != nil {
			return err
		}
		key := strings.Join(slot.Path, "\x00")
		originals[key] += slot.Value
		replaced[key] += values[i]
	}
	for key, original := range originals {
		if original != "" && replaced[key] == "" {
			return platform.NewError(platform.CodeIntegrityError, false, "给原文有文字的节点提供完整译文")
		}
	}
	return nil
}

// stripCodeFence 去掉模型偶尔包在 JSON 外面的 ```json 代码围栏。
func stripCodeFence(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		text = text[strings.Index(text, "\n")+1:]
		text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	}
	return text
}
