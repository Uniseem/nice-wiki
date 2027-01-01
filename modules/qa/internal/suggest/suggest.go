// Package suggest 维护每日推荐问题：每天定点按已发布文档出题，并用同一只读 Agent 预先算好回答缓存起来。
// 访客点开推荐问题时页面只演示思考过程，回答直接取缓存，不再调用模型；置顶的问题不被每日更新替换。
package suggest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/answer"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type ListSuggestionsInput struct{}
type ListSuggestionsResult = gen.ListSuggestionsResult
type UpdateSuggestionsInput = gen.UpdateSuggestionsInput
type ListPublicSuggestionsInput struct {
	Language string
}
type ListPublicSuggestionsResult = gen.ListPublicSuggestionsResult
type RecordSuggestionClickInput = gen.RecordSuggestionClickInput
type RecordSuggestionClickResult = gen.RecordSuggestionClickResult

// ListSuggestions 后台读取今天的推荐问题和更新计划。
func ListSuggestions(ctx context.Context, op platform.OperationContext, _ ListSuggestionsInput) (_ ListSuggestionsResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	return readAll(tx, op)
}

// UpdateSuggestions 后台调整计划、顺序、置顶、删除和手动添加；需要新回答或重新出题时交给后台循环处理。
func UpdateSuggestions(ctx context.Context, op platform.OperationContext, input UpdateSuggestionsInput) (_ ListSuggestionsResult, caught error) {
	defer try.Return(&caught)
	try.Check(qaruntime.RequireAdmin(op, "qa.manage"))
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	var result ListSuggestionsResult
	if replay, err := qaruntime.ReplayReceipt(tx, op, "qa.UpdateSuggestions", input.IdempotencyKey, input, &result); err != nil || replay {
		return result, err
	}
	// 先按顺序收集语句，最后在本函数里逐条执行。
	type statement struct {
		query string
		args  []any
	}
	var statements []statement
	exec := func(query string, args ...any) { statements = append(statements, statement{query, args}) }
	if input.Schedule != nil {
		exec(`UPDATE suggestion_schedule SET enabled=?,hour=?,count=? WHERE singleton=1`, input.Schedule.Enabled, input.Schedule.Hour, input.Schedule.Count)
	}
	for _, id := range deref(input.Remove) {
		var question string
		if tx.Tx.QueryRowContext(tx.Context, `SELECT question FROM suggestions WHERE suggestion_id=? AND site_id=? AND data_epoch=?`, id, op.Actor.SiteID, op.DataEpoch).Scan(&question) == nil {
			exec(`INSERT OR REPLACE INTO suggestion_blocklist(site_id,data_epoch,question_hash,until_ns) VALUES(?,?,?,?)`, op.Actor.SiteID, op.DataEpoch, questionHash(question), time.Now().Add(30*24*time.Hour).UnixNano())
		}
		exec(`DELETE FROM suggestions WHERE suggestion_id=? AND site_id=? AND data_epoch=?`, id, op.Actor.SiteID, op.DataEpoch)
		exec(`DELETE FROM suggestion_translations WHERE suggestion_id=?`, id)
	}
	for _, id := range deref(input.Pin) {
		exec(`UPDATE suggestions SET pinned=1 WHERE suggestion_id=? AND site_id=? AND data_epoch=?`, id, op.Actor.SiteID, op.DataEpoch)
	}
	for _, id := range deref(input.Unpin) {
		exec(`UPDATE suggestions SET pinned=0 WHERE suggestion_id=? AND site_id=? AND data_epoch=?`, id, op.Actor.SiteID, op.DataEpoch)
	}
	for index, id := range deref(input.Order) {
		exec(`UPDATE suggestions SET position=? WHERE suggestion_id=? AND site_id=? AND data_epoch=?`, index, id, op.Actor.SiteID, op.DataEpoch)
	}
	added := false
	for _, question := range deref(input.Add) {
		question = strings.TrimSpace(question)
		if question == "" {
			continue
		}
		exec(`INSERT INTO suggestions(suggestion_id,site_id,data_epoch,question,state,pinned,position,generated_at) VALUES(?,?,?,?, 'pending',1,(SELECT COALESCE(MAX(position),0)+1 FROM suggestions WHERE site_id=? AND data_epoch=?),?)`,
			platform.NewIdentifier(), op.Actor.SiteID, op.DataEpoch, question, op.Actor.SiteID, op.DataEpoch, platform.Now())
		added = true
	}
	if (input.Regenerate != nil && *input.Regenerate) || added {
		exec(`UPDATE suggestion_schedule SET requested=requested+1 WHERE singleton=1`)
	}
	for _, item := range statements {
		try.Map(platform.Exec(tx.Context, tx.Tx, item.query, item.args...), qaruntime.StorageError)
	}
	result = try.Value(readAll(tx, op))
	try.Check(qaruntime.SaveReceipt(tx, op, "qa.UpdateSuggestions", input.IdempotencyKey, input, result))
	try.Check(tx.Commit())
	return result, nil
}

// ListPublicSuggestions 公开站与访客读取已缓存回答的推荐问题；只读，不调用模型。
func ListPublicSuggestions(ctx context.Context, op platform.OperationContext, input ListPublicSuggestionsInput) (_ ListPublicSuggestionsResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	defer tx.Close()
	if !try.Value(qaruntime.ReadPolicy(tx)).Enabled {
		return ListPublicSuggestionsResult{Items: []gen.PublicSuggestion{}}, nil
	}
	all := try.Value(readAll(tx, op))
	target := strings.TrimSpace(input.Language)
	useTranslated := target != "" && runtime.BaseLanguage != "" && !strings.EqualFold(target, runtime.BaseLanguage)
	translated := map[string]translatedSuggestion{}
	if useTranslated {
		rows, err := tx.Tx.QueryContext(tx.Context, `SELECT t.suggestion_id,t.question,t.source_title,t.answer FROM suggestion_translations t
			JOIN suggestions s ON s.suggestion_id=t.suggestion_id WHERE s.site_id=? AND s.data_epoch=? AND t.language=?`, op.Actor.SiteID, op.DataEpoch, target)
		try.Map(err, qaruntime.StorageError)
		defer rows.Close()
		for rows.Next() {
			var id string
			var tr translatedSuggestion
			try.Map(rows.Scan(&id, &tr.Question, &tr.SourceTitle, &tr.Answer), qaruntime.StorageError)
			translated[id] = tr
		}
		try.Map(rows.Err(), qaruntime.StorageError)
	}
	rewriteHref := func(href string) string {
		if !useTranslated || href == "" {
			return href
		}
		prefix := "/" + runtime.BaseLanguage + "/"
		if strings.HasPrefix(href, prefix) {
			return "/" + target + "/" + strings.TrimPrefix(href, prefix)
		}
		return href
	}
	result := ListPublicSuggestionsResult{Items: []gen.PublicSuggestion{}}
	for _, item := range all.Items {
		if item.State != gen.SuggestionStateReady {
			continue
		}
		pub := gen.PublicSuggestion{
			SuggestionId: item.SuggestionId, Question: item.Question, SourceTitle: item.SourceTitle,
			SourceHref: rewriteHref(item.SourceHref), Answer: item.Answer, Citations: item.Citations,
		}
		if tr, ok := translated[item.SuggestionId]; ok {
			pub.Question, pub.SourceTitle, pub.Answer = tr.Question, tr.SourceTitle, tr.Answer
		}
		if useTranslated && len(pub.Citations) > 0 {
			rewritten := make([]gen.Citation, len(pub.Citations))
			for i, c := range pub.Citations {
				c.Href = rewriteHref(c.Href)
				rewritten[i] = c
			}
			pub.Citations = rewritten
		}
		result.Items = append(result.Items, pub)
	}
	return result, nil
}

// RecordSuggestionClick 访客点开推荐问题时计一次点击。
func RecordSuggestionClick(ctx context.Context, op platform.OperationContext, input RecordSuggestionClickInput) (_ RecordSuggestionClickResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	result, err := tx.Tx.ExecContext(tx.Context, `UPDATE suggestions SET clicks=clicks+1 WHERE suggestion_id=? AND site_id=? AND data_epoch=?`, input.SuggestionId, op.Actor.SiteID, op.DataEpoch)
	try.Map(err, qaruntime.StorageError)
	changed, _ := result.RowsAffected()
	try.RejectIf(changed == 0, platform.CodeNotFound, false, "推荐问题不存在")
	try.Check(tx.Commit())
	return RecordSuggestionClickResult{Recorded: true}, nil
}

func readAll(tx *qaruntime.Transaction, op platform.OperationContext) (_ ListSuggestionsResult, caught error) {
	defer try.Return(&caught)
	result := ListSuggestionsResult{Items: []gen.Suggestion{}}
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT suggestion_id,question,source_title,source_href,answer,citations_json,state,pinned,position,clicks,generated_at FROM suggestions WHERE site_id=? AND data_epoch=? ORDER BY pinned DESC,position,generated_at LIMIT 12`, op.Actor.SiteID, op.DataEpoch)
	try.Map(err, qaruntime.StorageError)
	defer rows.Close()
	for rows.Next() {
		var item gen.Suggestion
		var citations []byte
		var state, generated string
		try.Map(rows.Scan(&item.SuggestionId, &item.Question, &item.SourceTitle, &item.SourceHref, &item.Answer, &citations, &state, &item.Pinned, &item.Position, &item.Clicks, &generated), qaruntime.StorageError)
		item.State = gen.SuggestionState(state)
		item.Citations = []gen.Citation{}
		_ = json.Unmarshal(citations, &item.Citations)
		item.GeneratedAt, _ = platform.ParseTimestamp(generated)
		result.Items = append(result.Items, item)
	}
	try.Map(rows.Err(), qaruntime.StorageError)
	schedule := try.Value(readSchedule(tx.Context, tx.Tx))
	result.Schedule = schedule.public(time.Now())
	return result, nil
}

type schedule struct {
	enabled              bool
	hour, count          int
	lastRunAt, lastState string
	lastNote             string
	requested            int64
}

func readSchedule(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (schedule, error) {
	var s schedule
	err := q.QueryRowContext(ctx, `SELECT enabled,hour,count,last_run_at,last_run_state,last_run_note,requested FROM suggestion_schedule WHERE singleton=1`).Scan(&s.enabled, &s.hour, &s.count, &s.lastRunAt, &s.lastState, &s.lastNote, &s.requested)
	return s, qaruntime.StorageError(err)
}

// nextRun 是严格晚于 after 的下一个整点；按服务器本地时区（单文件部署即站点所在机器）。
func (s schedule) nextRun(after time.Time) time.Time {
	local := after.Local()
	next := time.Date(local.Year(), local.Month(), local.Day(), s.hour, 0, 0, 0, local.Location())
	if !next.After(local) {
		next = next.Add(24 * time.Hour)
	}
	return next
}

func (s schedule) public(now time.Time) gen.SuggestionSchedule {
	out := gen.SuggestionSchedule{Enabled: s.enabled, Hour: s.hour, Count: s.count, LastRunState: gen.SuggestionScheduleLastRunState(s.lastState), LastRunNote: s.lastNote}
	if s.lastRunAt != "" {
		value := s.lastRunAt
		out.LastRunAt = &value
	}
	if s.enabled {
		next := s.nextRun(now).UTC().Format(time.RFC3339)
		out.NextRunAt = &next
	}
	return out
}

func questionHash(question string) string {
	return platform.HashBytes([]byte(strings.ToLower(strings.Join(strings.Fields(question), " "))))
}

func deref[T any](values *[]T) []T {
	if values == nil {
		return nil
	}
	return *values
}

// Runner 由后台循环每分钟调用：到了每日更新时间、或管理员要求重新生成时出题；还有待生成回答的问题时逐个补齐回答。
type Runner struct{ handled int64 }

func (r *Runner) Tick(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	policy, err := qaruntime.ReadPolicy(tx)
	tx.Close()
	try.Check(err)
	if !policy.Enabled {
		return nil
	}
	s := try.Value(readSchedule(ctx, runtime.DB))
	last, _ := time.Parse(time.RFC3339Nano, s.lastRunAt)
	due := s.enabled && (s.lastRunAt == "" || !s.nextRun(last).After(time.Now()))
	if due || s.requested != r.handled {
		r.handled = s.requested
		note, err := refresh(ctx, op, s.count)
		state := "succeeded"
		if err != nil {
			state, note = "failed", platform.Clip(err.Error(), 200)
		}
		try.Check(writeRun(ctx, op, state, note))
	}
	if err := fillAnswers(ctx, op); err != nil {
		return err
	}
	return fillTranslations(ctx, op)
}

func writeRun(ctx context.Context, op platform.OperationContext, state, note string) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE suggestion_schedule SET last_run_at=?,last_run_state=?,last_run_note=? WHERE singleton=1`, platform.Now(), state, note), qaruntime.StorageError)
	return tx.Commit()
}

type candidate struct{ Question, Source string }

// refresh 让模型按已发布文档标题出题，替换未置顶的问题；删掉过的问题 30 天内不再选。
func refresh(ctx context.Context, op platform.OperationContext, count int) (_ string, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.BaseLanguage == "", platform.CodeDependencyUnavailable, true, "站点基准语言暂不可读")
	docs := try.Value(publishedTitles(ctx, op))
	if len(docs) == 0 {
		return "还没有已发布文档", nil
	}
	pinned := try.Value(countPinned(ctx, op))
	want := count - pinned
	if want <= 0 {
		return "置顶问题已占满", nil
	}
	titles := make([]string, 0, len(docs))
	for _, doc := range docs {
		titles = append(titles, doc.title)
	}
	payload, _ := json.Marshal(map[string]any{"documents": titles, "count": want + 3})
	instruction := "任务：为文档站挑出访客最可能问的问题。读取输入 JSON：documents 是已发布文档标题。" +
		"用语言代码 " + runtime.BaseLanguage + " 对应的语言写出 count 个具体、可以从文档里找到答案的问题，每个不超过 40 字，互不重复；" +
		"source 填最相关的那篇文档标题（必须原样取自 documents）。返回单个 JSON 对象：{\"items\":[{\"question\":\"…\",\"source\":\"…\"}]}。"
	profile := try.Value(qaruntime.ResolveTaskProfile(ctx, op, "qa.answer"))
	outcome := try.Value(qaruntime.InvokeModel(ctx, op, qaruntime.InvokeModelInput{Request: platform.CreateInvocationInput{
		TaskID: "qa.answer", ProfileID: platform.Identifier(profile), Capability: platform.CapabilityChat, MaximumOutputTokens: 1500,
		IDempotencyKey: "suggest." + time.Now().UTC().Format("2006010215"),
		Messages:       []platform.GatewayMessage{{Role: "system", Content: instruction}, {Role: "user", Content: string(payload)}},
	}}))
	text := try.Value(qaruntime.ModelText(outcome))
	text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"))
	var parsed struct {
		Items []candidate `json:"items"`
	}
	try.RejectIf(json.Unmarshal([]byte(text), &parsed) != nil, platform.CodeUnsupportedSchema, false, "出题结果不是有效 JSON")
	hrefs := map[string]string{}
	for _, doc := range docs {
		hrefs[doc.title] = doc.href
	}
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	// 先按顺序收集语句，最后在本函数里逐条执行。
	type statement struct {
		query string
		args  []any
	}
	var statements []statement
	exec := func(query string, args ...any) { statements = append(statements, statement{query, args}) }
	exec(`DELETE FROM suggestion_blocklist WHERE until_ns<?`, time.Now().UnixNano())
	exec(`DELETE FROM suggestion_translations WHERE suggestion_id IN (SELECT suggestion_id FROM suggestions WHERE site_id=? AND data_epoch=? AND pinned=0)`, op.Actor.SiteID, op.DataEpoch)
	exec(`DELETE FROM suggestions WHERE site_id=? AND data_epoch=? AND pinned=0`, op.Actor.SiteID, op.DataEpoch)
	added := 0
	seen := map[string]bool{}
	for _, item := range parsed.Items {
		question := strings.TrimSpace(item.Question)
		hash := questionHash(question)
		if question == "" || utf8.RuneCountInString(question) > 200 || seen[hash] || added >= want {
			continue
		}
		var blocked int
		_ = tx.Tx.QueryRowContext(tx.Context, `SELECT COUNT(*) FROM suggestion_blocklist WHERE site_id=? AND data_epoch=? AND question_hash=?`, op.Actor.SiteID, op.DataEpoch, hash).Scan(&blocked)
		if blocked > 0 {
			continue
		}
		seen[hash] = true
		exec(`INSERT INTO suggestions(suggestion_id,site_id,data_epoch,question,source_title,source_href,state,pinned,position,generated_at) VALUES(?,?,?,?,?,?,'pending',0,?,?)`,
			platform.NewIdentifier(), op.Actor.SiteID, op.DataEpoch, question, item.Source, hrefs[item.Source], 100+added, platform.Now())
		added++
	}
	for _, item := range statements {
		try.Map(platform.Exec(tx.Context, tx.Tx, item.query, item.args...), qaruntime.StorageError)
	}
	try.Check(tx.Commit())
	return "生成了 " + strconv.Itoa(added) + " 个问题", nil
}

func countPinned(ctx context.Context, op platform.OperationContext) (int, error) {
	runtime, err := qaruntime.FromContext(ctx)
	if err != nil {
		return 0, err
	}
	var n int
	err = runtime.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM suggestions WHERE site_id=? AND data_epoch=? AND pinned=1`, op.Actor.SiteID, op.DataEpoch).Scan(&n)
	return n, qaruntime.StorageError(err)
}

type docTitle struct{ title, href string }

// publishedTitles 读取公开目录里每篇文档的标题和基准语言下的公开地址。
func publishedTitles(ctx context.Context, op platform.OperationContext) (_ []docTitle, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Content == nil, platform.CodeDependencyUnavailable, false, "正文权威未装配")
	raw := try.Value(runtime.Content.ReadPublicTree(qaruntime.ServiceReadContext(ctx, op)))
	var tree struct {
		Nodes []struct {
			Reference gen.PublishedRevisionRef `json:"reference"`
		} `json:"nodes"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "ContentReadPublicTreeResult", raw, &tree))
	out := []docTitle{}
	for _, node := range tree.Nodes {
		if len(out) >= 60 {
			break
		}
		doc, err := qaruntime.ReadPublishedDocument(ctx, op, node.Reference)
		if err != nil {
			continue
		}
		out = append(out, docTitle{title: doc.Metadata.Title, href: qaruntime.PublicDocumentHref(ctx, op, node.Reference, runtime.BaseLanguage)})
	}
	return out, nil
}

// fillAnswers 每次补齐一个还没有回答的问题：运行与访客问答同一只读 Agent，结果连同引用缓存起来。
func fillAnswers(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	var id, question string
	err := runtime.DB.QueryRowContext(ctx, `SELECT suggestion_id,question FROM suggestions WHERE site_id=? AND data_epoch=? AND state='pending' ORDER BY pinned DESC,position LIMIT 1`, op.Actor.SiteID, op.DataEpoch).Scan(&id, &question)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	try.Map(err, qaruntime.StorageError)
	text, citations, answerErr := generate(ctx, op, id, question)
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	if answerErr != nil {
		try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE suggestions SET state='failed' WHERE suggestion_id=?`, id), qaruntime.StorageError)
	} else {
		raw, _ := json.Marshal(citations)
		try.Map(platform.Exec(tx.Context, tx.Tx, `UPDATE suggestions SET state='ready',answer=?,citations_json=?,generated_at=? WHERE suggestion_id=?`, text, raw, platform.Now(), id), qaruntime.StorageError)
	}
	return tx.Commit()
}

// fillTranslations 只为已开启自动翻译的目标语言生成推荐问答译文。
func fillTranslations(ctx context.Context, op platform.OperationContext) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	if runtime.Localization == nil || runtime.BaseLanguage == "" {
		return nil
	}
	raw := try.Value(runtime.Localization.ListLanguages(qaruntime.ServiceReadContext(ctx, op), url.Values{"includeDisabled": {"false"}}))
	var langResp struct {
		Languages []struct {
			Tag                  string `json:"tag"`
			Enabled              bool   `json:"enabled"`
			AutomaticTranslation bool   `json:"automaticTranslation"`
		} `json:"languages"`
	}
	try.RejectIf(json.Unmarshal(raw, &langResp) != nil || langResp.Languages == nil, platform.CodeUnsupportedSchema, false, "启用语言列表不可读")
	for _, lang := range langResp.Languages {
		if !lang.Enabled || !lang.AutomaticTranslation || strings.EqualFold(lang.Tag, runtime.BaseLanguage) {
			continue
		}
		target := lang.Tag
		for range 12 {
			var id, question, sourceTitle, answerText string
			err := runtime.DB.QueryRowContext(ctx, `SELECT s.suggestion_id,s.question,s.source_title,s.answer FROM suggestions s
				LEFT JOIN suggestion_translations t ON t.suggestion_id=s.suggestion_id AND t.language=?
				WHERE s.site_id=? AND s.data_epoch=? AND s.state='ready' AND t.suggestion_id IS NULL
				ORDER BY s.pinned DESC,s.position LIMIT 1`, target, op.Actor.SiteID, op.DataEpoch).Scan(&id, &question, &sourceTitle, &answerText)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			try.Map(err, qaruntime.StorageError)
			tr := try.Value(translateSuggestion(ctx, op, target, question, sourceTitle, answerText))
			tx := try.Value(qaruntime.BeginWrite(ctx, op))
			err = platform.Exec(tx.Context, tx.Tx, `INSERT INTO suggestion_translations(suggestion_id,language,question,source_title,answer,generated_at)
				SELECT suggestion_id,?,?,?,?,? FROM suggestions WHERE suggestion_id=? AND site_id=? AND data_epoch=?`,
				target, tr.Question, tr.SourceTitle, tr.Answer, platform.Now(), id, op.Actor.SiteID, op.DataEpoch)
			if err != nil {
				tx.Close()
				return qaruntime.StorageError(err)
			}
			err = tx.Commit()
			tx.Close()
			try.Check(err)
		}
	}
	return nil
}

type translatedSuggestion struct {
	Question    string `json:"question"`
	SourceTitle string `json:"sourceTitle"`
	Answer      string `json:"answer"`
}

func translateSuggestion(ctx context.Context, op platform.OperationContext, targetLang, question, sourceTitle, answerText string) (_ translatedSuggestion, caught error) {
	defer try.Return(&caught)
	profile := try.Value(qaruntime.ResolveTaskProfile(ctx, op, "qa.answer"))
	payload, _ := json.Marshal(map[string]string{"question": question, "sourceTitle": sourceTitle, "answer": answerText})
	instruction := "任务：翻译推荐问答，目标语言为 " + targetLang + "。翻译 JSON 中的 question、sourceTitle 和 answer，空字段保持为空。" +
		"原样保留 Markdown 语法、代码块、命令和 [[citation.<id>]] 引用标记。只返回与输入字段相同的 JSON 对象。"
	outcome := try.Value(qaruntime.InvokeModel(ctx, op, qaruntime.InvokeModelInput{Request: platform.CreateInvocationInput{
		TaskID: "qa.answer", ProfileID: platform.Identifier(profile), Capability: platform.CapabilityChat, MaximumOutputTokens: 3000,
		IDempotencyKey: "suggest.tr." + platform.HashBytes([]byte(profile+instruction+string(payload))),
		Messages:       []platform.GatewayMessage{{Role: "system", Content: instruction}, {Role: "user", Content: string(payload)}},
	}}))
	text := try.Value(qaruntime.ModelText(outcome))
	text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"))
	var parsed translatedSuggestion
	try.RejectIf(json.Unmarshal([]byte(text), &parsed) != nil, platform.CodeUnsupportedSchema, false, "推荐问题翻译结果不是有效 JSON")
	parsed.Question = strings.TrimSpace(parsed.Question)
	parsed.SourceTitle = strings.TrimSpace(parsed.SourceTitle)
	parsed.Answer = strings.TrimSpace(parsed.Answer)
	try.RejectIf(parsed.Question == "" || parsed.Answer == "" || (sourceTitle != "" && parsed.SourceTitle == ""), platform.CodeUnsupportedSchema, false, "推荐问答译文缺少内容")
	return parsed, nil
}

func generate(ctx context.Context, op platform.OperationContext, id, question string) (_ string, _ []gen.Citation, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	tx := try.Value(qaruntime.BeginRead(ctx, op))
	policy := try.Value(qaruntime.ReadPolicy(tx))
	tx.Close()
	memory := qaruntime.ResolveMemory(ctx, op, "qa.answer", runtime.BaseLanguage)
	profile := try.Value(qaruntime.ResolveTaskProfile(ctx, op, "qa.answer"))
	library := try.Value(answer.PrepareLibrary(ctx, op, runtime.LibraryRoot))
	generated := try.Value(answer.GenerateAgentAnswer(ctx, op, answer.AgentAnswerInput{TurnID: id, TaskID: "qa.answer", ProfileID: profile, Policy: policy, Memory: memory, Library: library, Question: question}))
	text, citations := answer.FinalizeCitations(generated.Text, generated.Citations)
	checked := try.Value(qaruntime.ValidateCitations(ctx, op, citations, runtime.BaseLanguage))
	return text, checked, nil
}
