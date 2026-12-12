// Package interfacecatalog 维护固定源界面key及严格插值字典。
package interfacecatalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/localization/internal/gen"
	"nice-wiki/modules/localization/internal/language"
	localizationruntime "nice-wiki/modules/localization/internal/runtime"
)

type RequestInterfaceTranslationInput = gen.RequestInterfaceTranslationInput
type RequestInterfaceTranslationResult = gen.RequestInterfaceTranslationResult

// RequestInterfaceTranslation 给启用语言补译还没有译文（且没有人工保护）的界面字符串：
// 立即返回，翻译在本进程里异步完成，结果写入界面字典并推进字典代数。
func RequestInterfaceTranslation(ctx context.Context, op OperationContext, input RequestInterfaceTranslationInput) (_ RequestInterfaceTranslationResult, caught error) {
	defer try.Return(&caught)
	try.Check(language.RequireAdministrator(op))
	var target string
	var missing []gen.InterfaceString
	err := language.ReadData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		var err error
		target, err = EnabledLanguage(ctx, tx, input.Language)
		try.Check(err)
		merged, err := ReadMerged(ctx, tx, op, target)
		try.Check(err)
		source, err := SourceCatalog(ctx, tx)
		try.Check(err)
		for _, s := range merged {
			if s.Origin == "builtin" && s.Value == source[s.Key].Value {
				missing = append(missing, source[s.Key])
			}
		}
		return nil
	})
	try.Check(err)
	state := "succeeded"
	if len(missing) > 0 {
		state = "running"
		execution := op
		execution.CostClass = platform.CostClassBackground
		execution.Deadline = time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339Nano)
		execution.Actor.ExpiresAt = execution.Deadline
		go runInterfaceTranslation(context.Background(), execution, target, missing)
	}
	return RequestInterfaceTranslationResult{Job: gen.AcceptedJob{JobId: platform.NewIdentifier(), OperationId: op.OperationID, State: state}}, nil
}

func runInterfaceTranslation(ctx context.Context, op OperationContext, target string, missing []gen.InterfaceString) {
	work, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := translateInterface(work, op, target, missing); err != nil && os.Getenv("NW_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "界面文字翻译失败 language=%s err=%v\n", target, err)
	}
}

func translateInterface(ctx context.Context, op OperationContext, target string, missing []gen.InterfaceString) error {
	route, err := localizationruntime.ResolvePlanTaskRoute(ctx, op, "localization.ui")
	if err != nil {
		return err
	}
	var batches [][]gen.InterfaceString
	for batch := range slices.Chunk(missing, 32) {
		batches = append(batches, batch)
	}
	return platform.RunParallel(ctx, len(batches), route.Concurrency, func(work context.Context, index int) error {
		return translateInterfaceBatch(work, op, target, batches[index], route)
	})
}

func translateInterfaceBatch(ctx context.Context, op OperationContext, target string, missing []gen.InterfaceString, route localizationruntime.PlanTaskRoute) (caught error) {
	defer try.Return(&caught)
	type item struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	sources := make([]item, 0, len(missing))
	for _, s := range missing {
		sources = append(sources, item{Key: s.Key, Value: s.Value})
	}
	payload, _ := json.Marshal(map[string]any{"items": sources})
	key := "ui." + platform.NewIdentifier() // 每次点击都是一次新的付费请求，不复用旧调用（含失败的）
	messages := []platform.GatewayMessage{
		{Role: "system", Content: "把每项 value 译为 " + target + " 的简洁界面用语。返回单个 JSON 对象 {\"items\":[{\"key\":字符串,\"value\":字符串}]}。每项沿用原始 key、占位符、标点和 Markdown、AI 等术语。value 为纯文本。"},
		{Role: "user", Content: string(payload)},
	}
	outcome := try.Value(localizationruntime.InvokeModel(ctx, op, platform.InvokeModelRequest{IDempotencyKey: key, Request: platform.CreateInvocationInput{TaskID: "localization.ui", ProfileID: route.ProfileID, ExpectedRouteVersion: route.RouteVersion, Capability: platform.CapabilityChat, Messages: messages, MaximumOutputTokens: 4000, IDempotencyKey: key}}))
	try.RejectIf(outcome.State != "completed" || outcome.CurrentSnapshot == nil || outcome.CurrentSnapshot.Output == nil || outcome.CurrentSnapshot.Output.Text == nil, platform.CodeDependencyUnavailable, false, "模型翻译结果未完成")
	var reply struct {
		Items []item `json:"items"`
	}
	try.RejectIf(json.Unmarshal([]byte(*outcome.CurrentSnapshot.Output.Text), &reply) != nil, platform.CodeUnsupportedSchema, false, "模型翻译结果不是约定的JSON")
	bySource := map[string]gen.InterfaceString{}
	for _, s := range missing {
		bySource[s.Key] = s
	}
	return language.WriteData(ctx, op, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		saved := 0
		for _, got := range reply.Items {
			source, known := bySource[got.Key]
			if !known || got.Value == "" {
				continue
			}
			candidate := gen.InterfaceString{Key: source.Key, SourceHash: source.SourceHash, Value: got.Value, Placeholders: []string{}}
			if err := CheckString(candidate, source); err != nil {
				continue // 模型改坏了占位符或夹了HTML的条目丢弃，其余照存
			}
			var version int
			var protected bool
			err := tx.QueryRowContext(ctx, `SELECT version,protected FROM interface_catalog WHERE language=? AND key=? AND data_epoch=?`, target, source.Key, op.DataEpoch).Scan(&version, &protected)
			if err != nil && err != sql.ErrNoRows {
				return language.StorageError(err)
			}
			if protected {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO interface_catalog(language,key,source_hash,value_text,placeholders,generation,origin,protected,version,data_epoch,updated_at) VALUES(?,?,?,?,'[]',0,'machine',0,?,?,?) ON CONFLICT(language,key) DO UPDATE SET source_hash=excluded.source_hash,value_text=excluded.value_text,origin='machine',version=excluded.version,updated_at=excluded.updated_at WHERE interface_catalog.data_epoch=excluded.data_epoch AND interface_catalog.protected=0`, target, source.Key, source.SourceHash, got.Value, version+1, op.DataEpoch, platform.Now()); err != nil {
				return language.StorageError(err)
			}
			saved++
		}
		if saved == 0 {
			return nil
		}
		var generation int
		if _, err := tx.ExecContext(ctx, `UPDATE domain_versions SET catalog_generation=catalog_generation+1 WHERE singleton=1`); err != nil {
			return language.StorageError(err)
		}
		try.Map(tx.QueryRowContext(ctx, `SELECT catalog_generation FROM domain_versions WHERE singleton=1`).Scan(&generation), language.StorageError)
		if _, err := tx.ExecContext(ctx, `UPDATE interface_catalog SET generation=? WHERE language=? AND data_epoch=? AND generation=0`, generation, target, op.DataEpoch); err != nil {
			return language.StorageError(err)
		}
		merged := try.Value(ReadMerged(ctx, tx, op, target))
		raw, _ := platform.CanonicalJSON(merged)
		return language.EmitReference(tx, op, "interface-catalog.changed", "interface-catalog", generation, map[string]any{"language": target, "generation": generation, "catalogHash": platform.HashBytes(raw), "dataEpoch": op.DataEpoch})
	})
}

// builtinStrings 是公开页和问答小部件里固定出现的界面文字（中文原文即字典 key）。
// public-site 用同一批原文做替换，所以这里的 key 必须与页面上实际出现的文字一致。
var builtinStrings = []string{
	"当前语言的译文尚未完成，部分内容显示旧译文或原文。", "复制失败，请打开 Markdown 版本",
	"打开本页目录", "打开文档树", "本页目录", "文档树", "相邻文档", "面包屑",
	"AI 未启用", "AI 问答", "亮 / 暗", "复制为 Markdown", "Markdown 版本", "已复制",
	"上一篇", "下一篇", "最后更新", "首页", "源代码", "视频播放器", "文档", "语言", "还没有已发布文档。",
	"目标暂不可用", "资源暂不可用", "打开视频", "点击播放", "画板",
	"新对话", "发送", "关闭", "问问这个站点的文档…", "来源：", "思考过程", "理解问题", "阅读当前页面", "查找已有回答", "命中缓存", "放大", "还原", "回到最新", "检索相关文档", "整理回答", "当前页面",
	"这次没有回答成功（", "），请稍后再试。", "回答连接失败（", "请求失败（",
	"人机验证没有完成", "人机验证无法在此浏览器运行",
	"跳到正文", "复制代码", "停止", "有帮助", "没帮助", "感谢反馈", "思考中…", "回答由 AI 生成，可能有误，请以文档原文为准。",
	"浅色", "深色", "跟随系统", "向这个站点的文档提问，回答会附上来源。", "公开问答暂未开放。", "需要启用 JavaScript 才能使用 AI 问答。", "开始阅读",
	"页面不存在", "地址可能有误，或这篇文档还没有发布。", "页面已删除", "这篇文档已经被删除。", "页面暂时无法访问", "请稍后刷新重试。", "回到首页",
	"要切换到这种语言阅读吗？", "切换", "保持当前语言",
	"搜索", "搜索文档", "搜索文档标题…", "没有找到相关文档",
}

// installSource 在给定事务里把固定界面源目录写入 interface_sources（已存在的不动）。
// 目录缺条目时由 SourceCatalog 自动补装；站点没初始化时本域拿不到已核本站，所以不在启动时装。
func installSource(ctx context.Context, tx *sql.Tx) error {
	for _, text := range builtinStrings {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO interface_sources(key,value_text,source_hash,placeholders) VALUES(?,?,?,'[]')`, text, text, platform.HashBytes([]byte(text))); err != nil {
			return language.StorageError(err)
		}
	}
	return nil
}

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

type PutInterfaceStringInput = gen.PutInterfaceStringInput
type PutInterfaceStringResult = gen.PutInterfaceStringResult

func PutInterfaceString(ctx context.Context, op OperationContext, input PutInterfaceStringInput) (PutInterfaceStringResult, error) {
	if err := language.RequireAdministrator(op); err != nil {
		return PutInterfaceStringResult{}, err
	}
	var result PutInterfaceStringResult
	err := language.Mutate(ctx, op, "localization.PutInterfaceString", input.IdempotencyKey, input, &result, func(tx *sql.Tx) (caught error) {
		defer try.Return(&caught)
		target, err := EnabledLanguage(ctx, tx, input.Language)
		try.Check(err)
		_, err = ValidateInSnapshot(ctx, tx, []gen.InterfaceString{input.String})
		try.Check(err)
		var current int
		err = tx.QueryRowContext(ctx, `SELECT version FROM interface_catalog WHERE language=? AND key=? AND data_epoch=?`, target, input.String.Key, op.DataEpoch).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return language.StorageError(err)
		}
		try.RejectIf(current != input.ExpectedVersion, platform.CodeVersionMismatch, false, "界面字符串版本已变化")
		value := input.String
		value.Origin = "human"
		value.Protected = true
		value.Version = current + 1
		_, err = tx.ExecContext(ctx, `UPDATE domain_versions SET catalog_generation=catalog_generation+1 WHERE singleton=1`)
		try.Map(err, language.StorageError)
		var generation int
		err = tx.QueryRowContext(ctx, `SELECT catalog_generation FROM domain_versions WHERE singleton=1`).Scan(&generation)
		try.Map(err, language.StorageError)
		placeholders, _ := json.Marshal(value.Placeholders)
		saved, err := tx.ExecContext(ctx, `INSERT INTO interface_catalog(language,key,source_hash,value_text,placeholders,generation,origin,protected,version,data_epoch,updated_at) VALUES(?,?,?,?,?,?,'human',1,?,?,?) ON CONFLICT(language,key) DO UPDATE SET source_hash=excluded.source_hash,value_text=excluded.value_text,placeholders=excluded.placeholders,generation=excluded.generation,origin='human',protected=1,version=excluded.version,updated_at=excluded.updated_at WHERE interface_catalog.data_epoch=excluded.data_epoch`, target, value.Key, value.SourceHash, value.Value, string(placeholders), generation, value.Version, op.DataEpoch, platform.Now())
		try.Map(err, language.StorageError)
		changed, _ := saved.RowsAffected()
		try.RejectIf(changed != 1, platform.CodeVersionMismatch, false, "界面字符串属于不同数据代次")
		merged, err := ReadMerged(ctx, tx, op, target)
		try.Check(err)
		raw, _ := platform.CanonicalJSON(merged)
		result.String = value
		return language.EmitReference(tx, op, "interface-catalog.changed", "interface-catalog", generation, map[string]any{"language": target, "generation": generation, "catalogHash": platform.HashBytes(raw), "dataEpoch": op.DataEpoch})
	})
	return result, err
}

func NewInterfaceHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"putInterfaceString": language.JSONHandler(PutInterfaceString, func(i *PutInterfaceStringInput, r *http.Request) error {
			if i.Language != r.PathValue("language") || i.String.Key != r.PathValue("key") {
				return platform.NewError(platform.CodeValidation, false, "界面字符串路径与正文不一致")
			}
			return nil
		}),
		"requestInterfaceTranslation": language.JSONHandler(RequestInterfaceTranslation, func(i *RequestInterfaceTranslationInput, r *http.Request) error {
			if i.Language != r.PathValue("language") {
				return platform.NewError(platform.CodeValidation, false, "界面翻译路径与正文不一致")
			}
			return nil
		}),
		"readInterfaceCatalog": language.JSONHandler(ReadInterfaceCatalog, func(i *ReadInterfaceCatalogInput, r *http.Request) error {
			i.Language = r.PathValue("language")
			if r.URL.Query().Has("knownGeneration") {
				v, _ := strconv.Atoi(r.URL.Query().Get("knownGeneration"))
				i.KnownGeneration = &v
			}
			return nil
		}),
	}
}
