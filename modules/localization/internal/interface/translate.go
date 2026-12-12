package interfacecatalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
