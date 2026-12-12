package translation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
	"nice-wiki/libs/platform/privatehttp"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	interfacecatalog "nice-wiki/modules/localization/internal/interface"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

type CreateTranslationInput = gen.CreateTranslationInput
type CreateTranslationResult = gen.CreateTranslationResult

// CreateTranslation 为一个发布修订申请某语言的译文：登记 queued 译文与全部翻译单元，随后在本进程里异步翻译。
func CreateTranslation(ctx context.Context, op OperationContext, input CreateTranslationInput) (CreateTranslationResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return CreateTranslationResult{}, err
	}
	return createTranslation(ctx, op, input)
}

func createTranslation(ctx context.Context, op OperationContext, input CreateTranslationInput) (_ CreateTranslationResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.Document.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "发布引用不属于当前数据代次")
	source, err := localizationruntime.FetchPublishedSnapshot(ctx, op, input.Document)
	try.Check(err)
	split, err := SplitTranslationUnits(ctx, op, SplitTranslationUnitsInput{Document: input.Document, Source: string(source.Body), TargetLanguage: input.TargetLanguage})
	try.Check(err)
	var result CreateTranslationResult
	err = language.Mutate(ctx, op, "localization.CreateTranslation", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		target := try.Value(interfacecatalog.EnabledLanguage(ctx, tx, input.TargetLanguage))
		try.RejectIf(target == source.SourceLanguage, platform.CodeValidation, false, "目标语言与源语言相同，不需要翻译")
		id := platform.NewIdentifier()
		now := time.Now().UTC().Format(time.RFC3339Nano)
		ref, _ := json.Marshal(input.Document)
		if _, err := tx.ExecContext(ctx, `INSERT INTO translation_manifests(translation_id,publication_ref,target_language,generation,memory_hash,glossary_generation,state,data_epoch,updated_at) VALUES(?,?,?,0,?,0,'queued',?,?)`, id, string(ref), target, platform.HashBytes(nil), op.DataEpoch, now); err != nil {
			return language.StorageError(err)
		}
		for _, unit := range split.Units {
			try.RejectIf(unit.SourceText == nil, platform.CodeIntegrityError, false, "翻译单元缺少固定原文")
			if _, err := tx.ExecContext(ctx, `INSERT INTO translation_units(unit_id,translation_id,document_id,source_hash,source_text,target_language,target_file_ref,target_text,target_hash,origin,protected,version,human_generation,status,previous_target_text,data_epoch,updated_at) VALUES(?,?,?,?,?,?,NULL,'',?,'machine',0,0,0,'normal',NULL,?,?)`, unit.UnitId, id, input.Document.DocumentId, unit.SourceHash, *unit.SourceText, target, platform.HashBytes(nil), op.DataEpoch, now); err != nil {
				return language.StorageError(err)
			}
		}
		result = CreateTranslationResult{Translation: gen.Translation{TranslationId: id, Document: input.Document, TargetLanguage: target, State: gen.TranslationState("queued"), Total: len(split.Units), MemoryVersionHash: platform.HashBytes(nil)}}
		return nil
	})
	try.Check(err)
	go ExecuteTranslation(context.Background(), executionOperation(op, result.Translation.TranslationId), result.Translation.TranslationId)
	return result, nil
}

// executionOperation 是后台翻译用的操作上下文：按后台费用类别，给足 15 分钟。
// 根操作固定为译文 ID：模型网关按“根操作 + 幂等键”认同一次调用，进程重启后接着翻才能复用已完成的批次。
func executionOperation(op OperationContext, translationID string) OperationContext {
	execution := op
	execution.RootOperationID = translationID
	execution.CostClass = platform.CostClassBackground
	execution.Deadline = time.Now().UTC().Add(15 * time.Minute).Format(time.RFC3339Nano)
	execution.Actor.ExpiresAt = execution.Deadline
	return execution
}

type CancelTranslationInput = gen.CancelTranslationInput
type CancelTranslationResult = gen.CancelTranslationResult

// CancelTranslation 提交取消状态，再通知本进程正在执行的翻译批次。
func CancelTranslation(ctx context.Context, op OperationContext, input CancelTranslationInput) (CancelTranslationResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return CancelTranslationResult{}, err
	}
	var result CancelTranslationResult
	err := language.Mutate(ctx, op, "localization.CancelTranslation", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var ref, target, state string
		err := tx.QueryRowContext(ctx, `SELECT publication_ref,target_language,state FROM translation_manifests WHERE translation_id=? AND data_epoch=?`, input.TranslationId, op.DataEpoch).Scan(&ref, &target, &state)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "译文不存在")
		try.Map(err, language.StorageError)
		try.RejectIf(state != "queued" && state != "running", platform.CodeConflict, false, "只有排队或进行中的译文可以取消")
		if _, err := tx.ExecContext(ctx, `UPDATE translation_manifests SET state='cancelled',updated_at=? WHERE translation_id=? AND state IN('queued','running')`, platform.Now(), input.TranslationId); err != nil {
			return language.StorageError(err)
		}
		var document gen.PublishedRevisionRef
		try.RejectIf(json.Unmarshal([]byte(ref), &document) != nil, platform.CodeIntegrityError, false, "译文来源引用损坏")
		var total int
		try.Map(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM translation_units WHERE translation_id=?`, input.TranslationId).Scan(&total), language.StorageError)
		result = CancelTranslationResult{Translation: gen.Translation{TranslationId: input.TranslationId, Document: document, TargetLanguage: target, State: gen.TranslationState("cancelled"), Total: total, MemoryVersionHash: platform.HashBytes(nil)}}
		return nil
	})
	if err == nil {
		if stop, running := executing.Load(input.TranslationId); running {
			stop.(context.CancelCauseFunc)(errTranslationCancelled)
		}
	}
	return result, err
}

// translationCancelled 执行协程在每批调用模型之前检查，被取消就停止。
func translationCancelled(ctx context.Context, op OperationContext, translationID string) bool {
	cancelled := false
	_ = language.ReadData(ctx, op, func(tx *sql.Tx) error {
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM translation_manifests WHERE translation_id=?`, translationID).Scan(&state); err == nil {
			cancelled = state == "cancelled"
		}
		return nil
	})
	return cancelled
}

// AutoTranslate 先恢复排队译文，再按翻译档位为新发布修订安排首次翻译。
func AutoTranslate(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	var languages, unfinished []string
	err := language.ReadData(ctx, op, func(tx *sql.Tx) error {
		var err error
		if languages, err = queryStrings(ctx, tx, `SELECT language_tag FROM languages WHERE enabled=1 AND default_language=0 AND data_epoch=? ORDER BY language_tag`, op.DataEpoch); err != nil {
			return err
		}
		unfinished, err = queryStrings(ctx, tx, `SELECT translation_id FROM translation_manifests WHERE state IN('queued','running') AND data_epoch=? ORDER BY updated_at`, op.DataEpoch)
		return err
	})
	try.Check(err)
	if len(unfinished) == 0 && len(languages) == 0 {
		return nil
	}
	// 先确认正文（content）和模型网关都能用了再开始或接着翻：进程刚重启时它们可能还在启动，
	// 模型配置和正文就绪后开始处理。
	try.Check(privatehttp.AwaitReady(ctx, "content"))
	try.Check(privatehttp.AwaitReady(ctx, "model-gateway"))
	tree, err := localizationruntime.ReadPublicTree(ctx, op)
	try.Check(err)
	route, err := localizationruntime.ResolvePlanTaskRoute(ctx, op, "localization.document")
	if err != nil || route.Concurrency == 0 {
		return nil
	}
	maximumRunningTranslations := min(route.Concurrency, 32)
	running := 0
	for _, id := range unfinished {
		if running >= maximumRunningTranslations {
			return nil
		}
		if _, busy := executing.Load(id); !busy {
			go ExecuteTranslation(context.Background(), executionOperation(op, id), id)
		}
		running++
	}
	if len(languages) == 0 || running >= maximumRunningTranslations {
		return nil
	}
	// 一篇文档建不了译文（例如正文结构切不出翻译单元）不挡其他文档；第一个错误留给恢复循环记日志。
	var firstErr error
	for _, document := range tree.Documents {
		for _, tag := range languages {
			if running >= maximumRunningTranslations {
				return firstErr
			}
			due := try.Value(firstAttempt(ctx, op, document.DocumentID, document.Reference.PublishedRevisionId, tag))
			if !due {
				continue
			}
			key := "auto." + platform.HashBytes([]byte(tag+":"+document.Reference.PublishedRevisionId))
			reported := try.Value(maintenance.HasFault(ctx, op, "localization", "schedule-translation", key))
			if reported {
				continue
			}
			if _, err := createTranslation(ctx, op, gen.CreateTranslationInput{Document: document.Reference, TargetLanguage: tag, IdempotencyKey: key}); err != nil {
				fault := maintenance.FromError("localization", "schedule-translation", key, err)
				fault.Details, _ = json.Marshal(map[string]any{"document": document.Reference, "targetLanguage": tag})
				maintenance.Report(op, fault)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			running++
		}
	}
	return firstErr
}

// firstAttempt 只为新发布修订建立一次自动翻译；失败任务由维护信箱处理。
func firstAttempt(ctx context.Context, op OperationContext, documentID, revisionID, tag string) (bool, error) {
	var exists bool
	err := language.ReadData(ctx, op, func(tx *sql.Tx) error {
		return language.StorageError(tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM translation_manifests
			WHERE target_language=? AND data_epoch=?
			AND json_extract(publication_ref,'$.documentId')=? AND json_extract(publication_ref,'$.publishedRevisionId')=?)`,
			tag, op.DataEpoch, documentID, revisionID).Scan(&exists))
	})
	return !exists, err
}

func queryStrings(ctx context.Context, tx *sql.Tx, query string, args ...any) (_ []string, caught error) {
	defer try.Return(&caught)
	rows, err := tx.QueryContext(ctx, query, args...)
	try.Map(err, language.StorageError)
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		try.Map(rows.Scan(&value), language.StorageError)
		values = append(values, value)
	}
	return values, language.StorageError(rows.Err())
}

type ListTranslationProgressInput struct {
	Language *string `json:"language,omitempty"`
}
type LanguageProgress struct {
	Language       string `json:"language"`
	CompletedUnits int    `json:"completedUnits"`
	QueuedUnits    int    `json:"queuedUnits"`
	ReviewUnits    int    `json:"reviewUnits"`
}
type ActiveTranslation struct {
	TranslationID string `json:"translationId"`
	DocumentID    string `json:"documentId"`
	Language      string `json:"language"`
	State         string `json:"state"`
}
type DocumentTranslation struct {
	DocumentID string `json:"documentId"`
	Language   string `json:"language"`
	State      string `json:"state"`
	Previous   bool   `json:"previous"`
}
type ListTranslationProgressResult struct {
	Languages  []LanguageProgress    `json:"languages"`
	Active     []ActiveTranslation   `json:"active"`
	Documents  []DocumentTranslation `json:"documents"`
	ModelReady bool                  `json:"modelReady"`
}

func ListTranslationProgress(ctx context.Context, op OperationContext, input ListTranslationProgressInput) (_ ListTranslationProgressResult, caught error) {
	defer try.Return(&caught)
	try.Check(language.RequireAdministrator(op))
	filter := ""
	if input.Language != nil {
		parsed := try.Value(language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: *input.Language}))
		filter = parsed.Tag
	}
	result := ListTranslationProgressResult{Languages: []LanguageProgress{}, Active: []ActiveTranslation{}, Documents: []DocumentTranslation{}}
	err := language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		rows, err := tx.QueryContext(ctx, `SELECT language_tag FROM languages WHERE data_epoch=? ORDER BY language_tag`, op.DataEpoch)
		try.Map(err, language.StorageError)
		progress := map[string]LanguageProgress{}
		for rows.Next() {
			var tag string
			if err = rows.Scan(&tag); err != nil {
				rows.Close()
				return language.StorageError(err)
			}
			canonical, err := language.NormalizeLanguageTag(ctx, op, language.NormalizeLanguageTagInput{Tag: tag})
			if err != nil {
				rows.Close()
				return platform.NewError(platform.CodeIntegrityError, false, "语言进度配置的标签不合法")
			}
			progress[canonical.Tag] = LanguageProgress{Language: tag}
		}
		err = rows.Err()
		rows.Close()
		try.Map(err, language.StorageError)
		// 每个文档/目标仅统计最新manifest，历史结果与旧任务不重复累计。
		rows, err = tx.QueryContext(ctx, `SELECT u.target_language,SUM(CASE WHEN u.status='normal' THEN 1 ELSE 0 END),SUM(CASE WHEN u.status='fallback' AND m.state IN('queued','running') THEN 1 ELSE 0 END),SUM(CASE WHEN u.status='review' THEN 1 ELSE 0 END) FROM translation_units u JOIN translation_manifests m ON m.translation_id=u.translation_id WHERE u.data_epoch=? AND m.data_epoch=? AND NOT EXISTS(SELECT 1 FROM translation_manifests newer WHERE newer.target_language=m.target_language AND newer.data_epoch=m.data_epoch AND json_extract(newer.publication_ref,'$.documentId')=json_extract(m.publication_ref,'$.documentId') AND newer.generation>m.generation) GROUP BY u.target_language`, op.DataEpoch, op.DataEpoch)
		try.Map(err, language.StorageError)
		defer rows.Close()
		for rows.Next() {
			var tag string
			var done, queued, review int
			err = rows.Scan(&tag, &done, &queued, &review)
			try.Map(err, language.StorageError)
			p, exists := progress[tag]
			try.RejectIf(!exists, platform.CodeIntegrityError, false, "译文进度引用未登记语言")
			p.CompletedUnits = done
			p.QueuedUnits = queued
			p.ReviewUnits = review
			progress[tag] = p
		}
		err = rows.Err()
		try.Map(err, language.StorageError)
		for tag, p := range progress {
			if filter == "" || tag == filter {
				result.Languages = append(result.Languages, p)
			}
		}
		sort.Slice(result.Languages, func(i, j int) bool { return result.Languages[i].Language < result.Languages[j].Language })
		active, err := tx.QueryContext(ctx, `SELECT translation_id,json_extract(publication_ref,'$.documentId'),target_language,state FROM translation_manifests WHERE state IN('queued','running') AND data_epoch=? ORDER BY updated_at DESC,translation_id DESC LIMIT 50`, op.DataEpoch)
		try.Map(err, language.StorageError)
		defer active.Close()
		for active.Next() {
			var item ActiveTranslation
			err = active.Scan(&item.TranslationID, &item.DocumentID, &item.Language, &item.State)
			try.Map(err, language.StorageError)
			if filter == "" || item.Language == filter {
				result.Active = append(result.Active, item)
			}
		}
		return language.StorageError(active.Err())
	})
	if err != nil {
		return result, err
	}
	background := op
	background.CostClass = platform.CostClassBackground
	_, routeErr := localizationruntime.ResolvePlanTaskRoute(ctx, background, "localization.document")
	result.ModelReady = routeErr == nil
	result.Documents, err = documentStates(ctx, op, filter)
	return result, err
}

// documentStates 按当前发布修订给出每篇公开文档在每门自动翻译语言下的译文状态，和 AutoTranslate 的判断一致。
func documentStates(ctx context.Context, op OperationContext, filter string) (_ []DocumentTranslation, caught error) {
	defer try.Return(&caught)
	tree, err := localizationruntime.ReadPublicTree(ctx, op)
	try.Check(err)
	var languages []string
	states := map[string]string{}
	completed := map[string]bool{}
	err = language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var err error
		languages, err = queryStrings(ctx, tx, `SELECT language_tag FROM languages WHERE enabled=1 AND default_language=0 AND data_epoch=? ORDER BY language_tag`, op.DataEpoch)
		try.Check(err)
		rows, err := tx.QueryContext(ctx, `
			SELECT json_extract(m.publication_ref,'$.documentId'),
			       json_extract(m.publication_ref,'$.publishedRevisionId'),
			       m.target_language, m.state,
			       EXISTS(SELECT 1 FROM translation_units u
			              WHERE u.translation_id=m.translation_id AND u.data_epoch=m.data_epoch AND u.status='fallback')
			FROM translation_manifests m WHERE m.data_epoch=?`, op.DataEpoch)
		try.Map(err, language.StorageError)
		defer rows.Close()
		rank := map[string]int{"retrying": 1, "translating": 2, "translated": 3}
		for rows.Next() {
			var document, revision, tag, state string
			var needsRetry bool
			err = rows.Scan(&document, &revision, &tag, &state, &needsRetry)
			try.Map(err, language.StorageError)
			status := ""
			switch state {
			case "ready", "review", "stale":
				if needsRetry {
					status = "retrying"
				} else {
					status = "translated"
					completed[document+"\x00"+tag] = true
				}
			case "queued", "running":
				status = "translating"
			case "failed", "cancelled":
				status = "retrying"
			}
			key := document + "\x00" + revision + "\x00" + tag
			if rank[status] > rank[states[key]] {
				states[key] = status
			}
		}
		return language.StorageError(rows.Err())
	})
	try.Check(err)
	result := []DocumentTranslation{}
	for _, document := range tree.Documents {
		for _, tag := range languages {
			if filter != "" && tag != filter {
				continue
			}
			state := states[document.DocumentID+"\x00"+document.Reference.PublishedRevisionId+"\x00"+tag]
			if state == "" {
				state = "waiting"
			}
			result = append(result, DocumentTranslation{DocumentID: document.DocumentID, Language: tag, State: state, Previous: state != "translated" && completed[document.DocumentID+"\x00"+tag]})
		}
	}
	return result, nil
}
