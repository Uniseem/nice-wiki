// Package config 管理入库参数，不以换配置自动触发付费重建。
package config

import (
	"context"
	"database/sql"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/admin"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	"slices"
)

type OperationContext = platform.OperationContext
type PutIndexConfigInput = gen.PutIndexConfigInput
type PutIndexConfigResult = gen.PutIndexConfigResult
type ReadIndexConfigInput struct{}
type ReadIndexConfigResult = gen.ReadIndexConfigResult

// PutIndexConfig 即时入口已核knowledge.manage；只保存已核MG声明及新版本，不改active。
func PutIndexConfig(ctx context.Context, op OperationContext, input PutIndexConfigInput) (_ PutIndexConfigResult, caught error) {
	defer try.Return(&caught)
	try.Check(admin.AuthorizeAdmin(op))
	try.RejectIf(input.Config.OverlapTokens >= input.Config.ChunkTokens || input.Config.Version != input.ExpectedVersion, platform.CodeValidation, false, "分块重叠或提交版本不合法")
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.BaseLanguage == "", platform.CodeDependencyUnavailable, false, "站点基准语言未装配")
	try.RejectIf(input.Config.Language != runtime.BaseLanguage, platform.CodeValidation, false, "只允许站点基准语言入库")
	// 原回执可重放，不因之后模型停用而把已提交配置操作改成失败。
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "配置原回执读取失败")
	var original PutIndexConfigResult
	found, err := indexer.ReadOperationReceipt(ctx, read, op, "PutIndexConfig", input.IdempotencyKey, input, &original)
	_ = read.Rollback()
	try.Check(err)
	if found {
		return original, nil
	}
	if input.Config.Enabled {
		err = validateConfiguredSpace(ctx, op, runtime, input.Config)
		try.Check(err)
	}
	work, tx, cancel, err := indexer.BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	found, err = indexer.ReadOperationReceipt(work, tx, op, "PutIndexConfig", input.IdempotencyKey, input, &original)
	try.Check(err)
	if found {
		return original, nil
	}
	var version int
	var id string
	err = tx.QueryRowContext(work, `SELECT version,config_id FROM index_config WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch).Scan(&version, &id)
	if err != nil && err != sql.ErrNoRows {
		return PutIndexConfigResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "配置水位读取失败")
	}
	try.RejectIf(version != input.ExpectedVersion || (id != "" && id != input.Config.ConfigId) || version == 9007199254740991, platform.CodeVersionMismatch, false, "索引配置版本已变化")
	next := input.Config
	next.Version = version + 1
	raw, _ := json.Marshal(next)
	_, err = tx.ExecContext(work, `INSERT INTO index_config(site_id,data_epoch,config_id,version,config_json) VALUES(?,?,?,?,?) ON CONFLICT(site_id) DO UPDATE SET version=excluded.version,config_json=excluded.config_json WHERE index_config.data_epoch=excluded.data_epoch AND index_config.version=?`, op.Actor.SiteID, op.DataEpoch, next.ConfigId, next.Version, raw, version)
	try.IO(err, platform.CodeInternal, false, "配置写入失败")
	result := PutIndexConfigResult{Config: next}
	err = indexer.SaveOperationReceipt(work, tx, op, "PutIndexConfig", input.IdempotencyKey, input, result)
	try.Check(err)
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "配置提交失败")
	return result, nil
}

func ReadIndexConfig(ctx context.Context, op OperationContext, input ReadIndexConfigInput) (_ ReadIndexConfigResult, caught error) {
	defer try.Return(&caught)
	try.Check(admin.AuthorizeAdmin(op))
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	tx, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "配置读取失败")
	defer tx.Rollback()
	config, err := indexer.ReadConfig(ctx, tx, op)
	try.Check(err)
	return ReadIndexConfigResult{Config: config, Version: config.Version}, nil
}

// validateConfiguredSpace 核固定档位的主模型与完整空间，不能只比较模型名或维度。
func validateConfiguredSpace(ctx context.Context, op OperationContext, runtime indexer.Runtime, config gen.IndexConfig) (caught error) {
	defer try.Return(&caught)
	catalog := try.Value(indexer.ReadModelCatalog(ctx, op, runtime))
	_, model, err := indexer.EmbeddingProfile(catalog, config.EmbeddingProfileId, platform.CostClassBackground, config.Space)
	try.RejectIf(err != nil, platform.CodeValidation, false, "嵌入档位与当前完整空间不兼容")
	switch config.Space.PreprocessingVersion {
	case "none;tiktoken-go@v0.7.0;cl100k_base", "none;tiktoken-go@v0.7.0;o200k_base":
	default:
		return platform.NewError(platform.CodeUnsupportedSchema, false, "嵌入模型未声明本域支持的真实分词器")
	}
	try.RejectIf(!slices.Contains(model.Capabilities, "embedding") || model.MaximumInputTokens < config.ChunkTokens, platform.CodeValidation, false, "嵌入主模型能力或输入预算不兼容")
	if config.RerankProfileId != nil {
		found := false
		for _, profile := range catalog.Profiles {
			if profile.ProfileID != *config.RerankProfileId || profile.CostClass != platform.CostClassQA || profile.Tier != "rerank" || len(profile.Models) == 0 {
				continue
			}
			for _, candidate := range catalog.Models {
				if candidate.ModelID == profile.Models[0] && candidate.Enabled && slices.Contains(candidate.Capabilities, "rerank") {
					found = true
				}
			}
		}
		try.RejectIf(!found, platform.CodeValidation, false, "重排档位没有兼容主模型")
	}
	return nil
}
