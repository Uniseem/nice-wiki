package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/billing"
	"nice-wiki/modules/model-gateway/internal/catalog/bundled"
	"nice-wiki/modules/model-gateway/internal/gen"
	"nice-wiki/modules/model-gateway/internal/provider"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
)

// Model 复用OpenAPI生成的模型类型。
type Model = gen.Model

// EmbeddingSpace 是公共schema中用于跨域比较边界的最小本域表示。
// 其spaceId只由供应方、不可变模型版本、维度和预处理版本计算。
type EmbeddingSpace struct {
	SpaceID              platform.Hash `json:"spaceId"`
	Provider             string        `json:"provider"`
	ModelVersion         string        `json:"modelVersion"`
	Dimensions           int           `json:"dimensions"`
	PreprocessingVersion string        `json:"preprocessingVersion"`
}

type ValidateModelInput struct {
	Model Model `json:"model"`
}

type ValidateModelResult struct {
	Valid          bool            `json:"valid"`
	EmbeddingSpace *EmbeddingSpace `json:"embeddingSpace,omitempty"`
}

type PutModelInput struct {
	Model           Model                `json:"model"`
	ExpectedVersion int                  `json:"expectedVersion"`
	IdempotencyKey  string               `json:"idempotencyKey"`
	ManualPrice     *billing.ManualPrice `json:"manualPrice,omitempty"`
}

type PutModelResult struct {
	Model Model `json:"model"`
}

const (
	modelFunctionID       = "model-gateway.PutModel"
	modelEventType        = "model.changed"
	modelEventVersion     = 1
	maxModelStringRunes   = 65536
	maxCapabilityRunes    = 4096
	maxCapabilities       = 256
	maxEmbeddingDimension = 65536
)

// ValidateModel 是无网络、无收费的模型能力与嵌入空间身份校验。
func ValidateModel(ctx context.Context, op OperationContext, input ValidateModelInput) (_ ValidateModelResult, caught error) {
	defer try.Return(&caught)
	model := input.Model
	try.RejectIf(!platform.ValidIdentifier(model.ModelId) || !platform.ValidIdentifier(model.ProviderId) || model.Version < 0 ||
		!validModelString(model.ProviderModelVersion) || !validModelString(model.PreprocessorVersion) ||
		model.MaxInputTokens < 0 || model.MaxOutputTokens < 0 || len(model.Capabilities) == 0 || len(model.Capabilities) > maxCapabilities, platform.CodeValidation, false, "模型声明基础字段不合法")
	try.RejectIf(!validCatalogOrigin(model.CatalogOrigin), platform.CodeValidation, false, "模型目录来源不合法")
	capabilities := make(map[string]struct{}, len(model.Capabilities))
	for _, capability := range model.Capabilities {
		try.RejectIf(!validCapability(capability) || !validBoundedString(capability, maxCapabilityRunes), platform.CodeValidation, false, "模型能力不在允许集合")
		capabilities[capability] = struct{}{}
	}
	if _, isFile := capabilities["file"]; isFile {
		if _, isVision := capabilities["vision"]; !isVision || model.MaxInputTokens < 1 {
			return ValidateModelResult{}, platform.NewError(platform.CodeValidation, false, "file声明必须同时vision并给完整输入窗口")
		}
	}
	try.RejectIf(model.CatalogRef != nil && (!validModelString(model.CatalogRef.ProviderId) || !validModelString(model.CatalogRef.ModelId)), platform.CodeValidation, false, "公开目录来源身份不合法")
	_, isEmbedding := capabilities["embedding"]
	if isEmbedding {
		try.RejectIf(model.Dimension < 1 || model.Dimension > maxEmbeddingDimension, platform.CodeValidation, false, "嵌入维度不合法")
	} else if model.Dimension != 0 {
		return ValidateModelResult{}, platform.NewError(platform.CodeValidation, false, "非嵌入模型维度必须为零")
	}
	if _, isChat := capabilities["chat"]; isChat && model.MaxOutputTokens < 1 {
		return ValidateModelResult{}, platform.NewError(platform.CodeValidation, false, "chat模型输出上限必须为正")
	}
	if _, isTranslation := capabilities["translation"]; isTranslation && model.MaxOutputTokens < 1 {
		return ValidateModelResult{}, platform.NewError(platform.CodeValidation, false, "翻译模型输出上限必须为正")
	}
	result := ValidateModelResult{Valid: true}
	if isEmbedding {
		spaceID, err := embeddingSpaceID(model)
		try.RejectIf(err != nil, platform.CodeInternal, false, "嵌入空间摘要计算失败")
		result.EmbeddingSpace = &EmbeddingSpace{
			SpaceID:              spaceID,
			Provider:             string(model.ProviderId),
			ModelVersion:         model.ProviderModelVersion,
			Dimensions:           model.Dimension,
			PreprocessingVersion: model.PreprocessorVersion,
		}
	}
	return result, nil
}

// PutModel 在单个SQLite事务内保存模型身份和model.changed outbox。
// 真实模型目录刷新、连接探测、调用及费用预留不在本切片内。
func PutModel(ctx context.Context, op OperationContext, input PutModelInput) (_ PutModelResult, caught error) {
	defer try.Return(&caught)
	try.Check(requireSuperadmin(op))
	try.RejectIf(input.ExpectedVersion >= 9007199254740991 || input.Model.Version != input.ExpectedVersion+1, platform.CodeVersionMismatch, false, "模型版本必须为预期版本加一")
	store := gatewayruntime.CurrentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "模型网关数据库尚未装配")
	snapshot := try.Value(beginAvailabilitySnapshot(ctx, op, store))
	tx := snapshot.tx
	defer tx.Rollback()
	inputHash, err := hashJSON(struct {
		CallerService   string               `json:"callerService"`
		DataEpoch       platform.Identifier  `json:"dataEpoch"`
		Model           Model                `json:"model"`
		ExpectedVersion int                  `json:"expectedVersion"`
		ManualPrice     *billing.ManualPrice `json:"manualPrice,omitempty"`
	}{op.CallerService, op.DataEpoch, input.Model, input.ExpectedVersion, input.ManualPrice})
	try.RejectIf(err != nil, platform.CodeInternal, false, "模型输入摘要计算失败")
	if result, found, err := readModelReceipt(ctx, op, tx, input.IdempotencyKey, inputHash, input.Model); err != nil {
		return PutModelResult{}, err
	} else if found {
		return result, nil
	}
	var blocked bool
	try.Map(tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM barriers WHERE state <> 'released')`).Scan(&blocked), availabilityReadError)
	try.RejectIf(blocked, platform.CodeLocked, false, "模型配置屏障尚未释放")
	validation, err := ValidateModel(ctx, op, ValidateModelInput{Model: input.Model})
	try.Check(err)
	var providerEpoch string
	if err := tx.QueryRowContext(ctx, `SELECT data_epoch FROM providers WHERE provider_id = ?`, input.Model.ProviderId).Scan(&providerEpoch); errors.Is(err, sql.ErrNoRows) {
		return PutModelResult{}, platform.NewError(platform.CodeNotFound, false, "模型供应方不存在")
	} else if err != nil {
		return PutModelResult{}, availabilityReadError(err)
	}
	try.RejectIf(providerEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "模型供应方代次已变化")
	var currentVersion, dimension int
	var currentEpoch, providerID, modelVersion, preprocessorVersion string
	err = tx.QueryRowContext(ctx, `SELECT version, data_epoch, provider_id, provider_model_version, dimension, preprocessor_version
		FROM models WHERE model_id = ?`, input.Model.ModelId).Scan(&currentVersion, &currentEpoch, &providerID, &modelVersion, &dimension, &preprocessorVersion)
	switch {
	case errors.Is(err, sql.ErrNoRows) && input.ExpectedVersion != 0:
		return PutModelResult{}, platform.NewError(platform.CodeNotFound, false, "模型不存在")
	case err == nil && (currentEpoch != op.DataEpoch || currentVersion != input.ExpectedVersion):
		return PutModelResult{}, platform.NewError(platform.CodeVersionMismatch, false, "模型版本或代次已变化")
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return PutModelResult{}, availabilityReadError(err)
	}
	try.RejectIf(err == nil && (providerID != input.Model.ProviderId || modelVersion != input.Model.ProviderModelVersion ||
		dimension != input.Model.Dimension || preprocessorVersion != input.Model.PreprocessorVersion), platform.CodeConflict, false, "模型身份变化必须使用新的模型ID")
	model := input.Model
	var catalogProvider, catalogModel any
	if model.CatalogRef != nil {
		catalogProvider = model.CatalogRef.ProviderId
		catalogModel = model.CatalogRef.ModelId
	}
	capabilities, _ := json.Marshal(model.Capabilities)
	saved, err := tx.ExecContext(ctx, `
		INSERT INTO models (
			model_id, version, provider_id, provider_model_version, capabilities_json,
			dimension, preprocessor_version, max_input_tokens, max_output_tokens,
			catalog_origin, manual_override, enabled, data_epoch, updated_at, catalog_provider_id, catalog_model_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(model_id) DO UPDATE SET
			version = excluded.version, capabilities_json = excluded.capabilities_json,
			max_input_tokens = excluded.max_input_tokens, max_output_tokens = excluded.max_output_tokens,
			catalog_origin = excluded.catalog_origin, manual_override = excluded.manual_override,
			enabled = excluded.enabled, updated_at = excluded.updated_at, catalog_provider_id=excluded.catalog_provider_id, catalog_model_id=excluded.catalog_model_id
		WHERE models.version = ? AND models.data_epoch = ?`,
		model.ModelId, model.Version, model.ProviderId, model.ProviderModelVersion, capabilities,
		model.Dimension, model.PreprocessorVersion, model.MaxInputTokens, model.MaxOutputTokens,
		model.CatalogOrigin, model.ManualOverride, model.Enabled, op.DataEpoch, platform.Now(), catalogProvider, catalogModel, input.ExpectedVersion, op.DataEpoch)
	try.Map(err, availabilityReadError)
	if count, err := saved.RowsAffected(); err != nil {
		return PutModelResult{}, availabilityReadError(err)
	} else if count != 1 {
		return PutModelResult{}, platform.NewError(platform.CodeVersionMismatch, false, "模型保存条件已变化")
	}
	payload, err := json.Marshal(struct {
		ModelID   string          `json:"modelId"`
		Version   int             `json:"version"`
		Space     *EmbeddingSpace `json:"space,omitempty"`
		DataEpoch string          `json:"dataEpoch"`
	}{model.ModelId, model.Version, validation.EmbeddingSpace, op.DataEpoch})
	try.RejectIf(err != nil, platform.CodeInternal, false, "模型事件编码失败")
	now := platform.Now()
	try.Map(outbox.EnqueueEvent(tx, platform.EventEnvelope{
		EventID: platform.NewIdentifier(), EventType: modelEventType, EventVersion: modelEventVersion,
		Producer: "model-gateway", SubjectID: model.ModelId, Revision: platform.Revision(model.Version),
		OccurredAt: now, DataEpoch: op.DataEpoch, Payload: payload,
	}), availabilityReadError)
	if input.ManualPrice != nil {
		try.Check(billing.SaveManualPrice(ctx, op, tx, model.ModelId, model.Version, *input.ManualPrice))
	}
	result := PutModelResult{Model: model}
	resultJSON, err := json.Marshal(result)
	try.RejectIf(err != nil, platform.CodeInternal, false, "模型回执编码失败")
	if _, err := tx.ExecContext(ctx, `DELETE FROM operation_receipts WHERE site_id=? AND actor_id=? AND function_id=? AND idempotency_key=?`,
		op.Actor.SiteID, op.Actor.SubjectID, modelFunctionID, input.IdempotencyKey); err != nil {
		return PutModelResult{}, availabilityReadError(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO operation_receipts
		(site_id, actor_id, function_id, idempotency_key, input_hash, result_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		op.Actor.SiteID, op.Actor.SubjectID, modelFunctionID, input.IdempotencyKey, inputHash, resultJSON, now); err != nil {
		return PutModelResult{}, availabilityReadError(err)
	}
	try.Map(tx.Commit(), availabilityReadError)
	return result, nil
}

func validModelString(value string) bool {
	return validBoundedString(value, maxModelStringRunes)
}

func validCatalogOrigin(origin gen.ModelCatalogOrigin) bool {
	switch string(origin) {
	case "bundled", "remote", "manual":
		return true
	default:
		return false
	}
}

func validCapability(capability string) bool {
	switch capability {
	case "chat", "vision", "file", "structured", "reasoning", "embedding", "rerank", "translation", "decision":
		return true
	default:
		return false
	}
}

func embeddingSpaceID(model Model) (platform.Hash, error) {
	canonical := struct {
		Provider             string `json:"provider"`
		ModelVersion         string `json:"modelVersion"`
		Dimensions           int    `json:"dimensions"`
		PreprocessingVersion string `json:"preprocessingVersion"`
	}{string(model.ProviderId), model.ProviderModelVersion, model.Dimension, model.PreprocessorVersion}
	return hashJSON(canonical)
}

func readModelReceipt(ctx context.Context, op OperationContext, tx *sql.Tx, key string, inputHash platform.Hash, expected Model) (_ PutModelResult, _ bool, caught error) {
	defer try.Return(&caught)
	var storedHash, createdAt string
	var resultJSON []byte
	err := tx.QueryRowContext(ctx, `SELECT input_hash, result_json, created_at FROM operation_receipts
		WHERE site_id=? AND actor_id=? AND function_id=? AND idempotency_key=?`,
		op.Actor.SiteID, op.Actor.SubjectID, modelFunctionID, key).Scan(&storedHash, &resultJSON, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PutModelResult{}, false, nil
	}
	try.Map(err, availabilityReadError)
	created, err := platform.ParseTimestamp(createdAt)
	now := time.Now().UTC()
	try.RejectIf(err != nil || created.After(now), platform.CodeIntegrityError, false, "模型回执时间损坏")
	if now.Sub(created) > 7*24*time.Hour {
		return PutModelResult{}, false, nil
	}
	try.RejectIf(storedHash != inputHash, platform.CodeConflict, false, "幂等键已绑定不同模型输入或代次")
	expectedJSON, _ := json.Marshal(PutModelResult{Model: expected})
	try.RejectIf(!bytes.Equal(resultJSON, expectedJSON), platform.CodeIntegrityError, false, "模型原结果与摘要不一致")
	return PutModelResult{Model: expected}, true, nil
}

// ModelEmbeddingSpace 是本域唯一五字段空间生产者，保留已有有序JSON哈希算法。
func ModelEmbeddingSpace(model Model) (_ EmbeddingSpace, caught error) {
	defer try.Return(&caught)
	try.RejectIf(model.Dimension < 1 || model.Dimension > maxEmbeddingDimension || model.ProviderId == "" || model.ProviderModelVersion == "" || model.PreprocessorVersion == "", platform.CodeIntegrityError, false, "嵌入模型空间配置不完整")
	id := try.Value(embeddingSpaceID(model))
	return EmbeddingSpace{SpaceID: id, Provider: model.ProviderId, ModelVersion: model.ProviderModelVersion, Dimensions: model.Dimension, PreprocessingVersion: model.PreprocessorVersion}, nil
}

// ReadInputBudgetModel只读当前epoch模型声明，为非文本输入提供真实窗口上界，不声称实际token数。
func ReadInputBudgetModel(ctx context.Context, op OperationContext, modelID string) (_ Model, caught error) {
	defer try.Return(&caught)
	store := gatewayruntime.CurrentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, false, "媒体预算模型未装配")
	snapshot, err := beginAvailabilitySnapshot(ctx, op, store)
	try.Check(err)
	defer snapshot.tx.Rollback()
	var model Model
	var raw []byte
	var epoch string
	err = snapshot.tx.QueryRowContext(ctx, `SELECT model_id,capabilities_json,max_input_tokens,data_epoch FROM models WHERE model_id=? AND enabled=1`, modelID).Scan(&model.ModelId, &raw, &model.MaxInputTokens, &epoch)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "媒体预算模型不存在或已停用")
	try.Map(err, availabilityReadError)
	try.RejectIf(epoch != snapshot.epoch, platform.CodeVersionMismatch, false, "媒体预算模型代际已变化")
	try.RejectIf(json.Unmarshal(raw, &model.Capabilities) != nil || model.MaxInputTokens < 1 || model.MaxInputTokens > 9007199254740991, platform.CodeIntegrityError, false, "媒体输入窗口声明损坏")
	return model, nil
}

// ReadTokenizerModel 只读取已启用的同代嵌入模型与其不可变预处理声明。
func ReadTokenizerModel(ctx context.Context, op OperationContext, modelID string) (_ Model, caught error) {
	defer try.Return(&caught)
	store := gatewayruntime.CurrentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "模型目录尚未装配")
	var model Model
	var modelEpoch, currentEpoch string
	err := store.DB().QueryRowContext(ctx, `SELECT m.model_id, m.provider_id, m.provider_model_version, m.dimension, m.preprocessor_version, m.data_epoch, r.data_epoch
 FROM models m CROSS JOIN runtime_meta r WHERE m.model_id=? AND m.enabled=1 AND r.singleton=1`, modelID).Scan(&model.ModelId, &model.ProviderId, &model.ProviderModelVersion, &model.Dimension, &model.PreprocessorVersion, &modelEpoch, &currentEpoch)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "可用嵌入模型不存在")
	try.Map(err, availabilityReadError)
	try.RejectIf(modelEpoch != op.DataEpoch || currentEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "模型目录代次不一致")
	try.RejectIf(model.Dimension == 0, platform.CodeValidation, false, "分词只支持明确的嵌入模型")
	return model, nil
}

type RefreshModelCatalogInput = gen.RefreshModelCatalogInput
type RefreshModelCatalogResult struct {
	CatalogVersion     int    `json:"catalogVersion"`
	Updated            int    `json:"updated"`
	PreservedOverrides int    `json:"preservedOverrides"`
	Source             string `json:"source,omitempty"`
	SourceVersion      string `json:"sourceVersion,omitempty"`
	Fallback           string `json:"fallback,omitempty"`
}
type CatalogSource struct {
	Snapshot           CatalogSnapshot
	Normalized         []byte
	Origin, SourceHash string
	DownloadedNS       int64
	Fallback           string
}

// CatalogModel是公开目录中已核的必要事实；未提供费率/上界仍缺失，不替换成零。
type CatalogModel struct {
	ProviderID       string              `json:"providerId"`
	ModelID          string              `json:"modelId"`
	InputLimit       *int                `json:"inputLimit,omitempty"`
	OutputLimit      *int                `json:"outputLimit,omitempty"`
	Price            billing.ManualPrice `json:"price"`
	InputModalities  []string            `json:"inputModalities"`
	OutputModalities []string            `json:"outputModalities"`
}
type CatalogSnapshot map[string]CatalogModel

// DownloadModelCatalog仅固定公开GET，不携站点内容/服务断言/管理员凭据，不重定向。
func DownloadModelCatalog(ctx context.Context) (_ []byte, caught error) {
	defer try.Return(&caught)
	work, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(work, http.MethodGet, "https://models.dev/api.json", nil)
	try.RejectIf(err != nil, platform.CodeInternal, false, "公开目录请求构造失败")
	request.Header.Set("Accept", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "固定公开模型目录暂不可达，原目录保留")
	defer response.Body.Close()
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	try.RejectIf(response.StatusCode != http.StatusOK || err != nil || mediaType != "application/json", platform.CodeIntegrityError, false, "公开目录响应状态或MIME不符合固定协议")
	raw, err := io.ReadAll(io.LimitReader(response.Body, (10<<20)+1))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "公开目录下载未完成")
	try.RejectIf(len(raw) > 10<<20, platform.CodeBudgetExceeded, false, "公开目录超过10MiB预算")
	return raw, nil
}

// NormalizeModelCatalog只解释公开API明确字段；上游扩展字段不变成本站模型能力/收费事实。
func NormalizeModelCatalog(raw []byte) (_ CatalogSnapshot, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!utf8.Valid(raw), platform.CodeIntegrityError, false, "公开目录非UTF8")
	type remoteModel struct {
		ID   string `json:"id"`
		Cost *struct {
			Input  json.Number `json:"input"`
			Output json.Number `json:"output"`
		} `json:"cost"`
		Limit struct {
			Context *int `json:"context"`
			Input   *int `json:"input"`
			Output  *int `json:"output"`
		} `json:"limit"`
		Modalities struct {
			Input  []string `json:"input"`
			Output []string `json:"output"`
		} `json:"modalities"`
	}
	var source map[string]struct {
		Models map[string]remoteModel `json:"models"`
	}
	try.RejectIf(json.Unmarshal(raw, &source) != nil || len(source) == 0 || len(source) > 1000, platform.CodeIntegrityError, false, "公开目录根映射损坏或超界")
	result := make(CatalogSnapshot)
	for providerID, entry := range source {
		try.RejectIf(!validModelString(providerID) || strings.ContainsRune(providerID, 0), platform.CodeIntegrityError, false, "公开目录渠道身份非法")
		for modelID, model := range entry.Models {
			try.RejectIf(len(result) >= 50000 || !validModelString(modelID) || strings.ContainsRune(modelID, 0) || (model.ID != "" && model.ID != modelID), platform.CodeIntegrityError, false, "公开目录模型身份不一致或超界")
			normalized := CatalogModel{ProviderID: providerID, ModelID: modelID, InputLimit: model.Limit.Input, OutputLimit: model.Limit.Output, InputModalities: append([]string{}, model.Modalities.Input...), OutputModalities: append([]string{}, model.Modalities.Output...)}
			if normalized.InputLimit == nil {
				normalized.InputLimit = model.Limit.Context
			}
			for _, bound := range []*int{normalized.InputLimit, normalized.OutputLimit} {
				try.RejectIf(bound != nil && (*bound < 0 || *bound > 9007199254740991), platform.CodeIntegrityError, false, "公开目录token窗口越界")
			}
			try.RejectIf(len(normalized.InputModalities) > 256 || len(normalized.OutputModalities) > 256, platform.CodeIntegrityError, false, "公开目录模态集合超界")
			for _, mode := range append(append([]string{}, normalized.InputModalities...), normalized.OutputModalities...) {
				try.RejectIf(!validBoundedString(mode, 128), platform.CodeIntegrityError, false, "公开目录模态字符串非法")
			}
			if model.Cost != nil {
				var err error
				normalized.Price.InputPerMillionCost, err = provider.ProviderReportedCost(model.Cost.Input)
				try.Check(err)
				normalized.Price.OutputPerMillionCost, err = provider.ProviderReportedCost(model.Cost.Output)
				try.Check(err)
			}
			// models.dev的token费率未明确本站每次固定费，保留nil，管理员可明确配置0/真实固定费。
			result[providerID+"\x00"+modelID] = normalized
		}
	}
	try.RejectIf(len(result) == 0, platform.CodeIntegrityError, false, "公开目录没有有效模型事实")
	return result, nil
}

// ReadCatalogSource保留最近真实源；网络不可用不把旧目录冒充新鲜下载。
func ReadCatalogSource(ctx context.Context, op OperationContext) (_ CatalogSource, caught error) {
	defer try.Return(&caught)
	raw, err := DownloadModelCatalog(ctx)
	if err == nil {
		snapshot := try.Value(NormalizeModelCatalog(raw))
		normalized, e := platform.CanonicalJSON(snapshot)
		try.RejectIf(e != nil, platform.CodeIntegrityError, false, "公开目录规范事实不能编码")
		try.RejectIf(len(normalized) > 10<<20, platform.CodeBudgetExceeded, false, "公开目录规范事实超过10MiB")
		return CatalogSource{Snapshot: snapshot, Normalized: normalized, Origin: "remote", SourceHash: platform.HashBytes(raw), DownloadedNS: time.Now().UnixNano()}, nil
	}
	var failure *platform.Error
	if !errors.As(err, &failure) || failure.Code != platform.CodeDependencyUnavailable {
		return CatalogSource{}, err
	}
	tx, e := gatewayruntime.BeginExecution(ctx, op, false)
	try.Check(e)
	var source CatalogSource
	var normalizedHash string
	var size int64
	e = tx.Tx.QueryRowContext(tx.Context, `SELECT source,source_hash,normalized_hash,substr(normalized_json,1,10485761),length(normalized_json),downloaded_ns FROM model_catalog_downloads WHERE data_epoch=? ORDER BY version DESC LIMIT 1`, op.DataEpoch).Scan(&source.Origin, &source.SourceHash, &normalizedHash, &source.Normalized, &size, &source.DownloadedNS)
	tx.Close()
	if e == nil {
		try.RejectIf(size > 10<<20 || size < 1, platform.CodeBudgetExceeded, false, "持久模型目录规范事实超过10MiB")
		try.RejectIf(!platform.ValidHash(source.SourceHash) || source.DownloadedNS <= 0 || (source.Origin != "remote" && source.Origin != "bundled") || platform.HashBytes(source.Normalized) != normalizedHash || json.Unmarshal(source.Normalized, &source.Snapshot) != nil || len(source.Snapshot) == 0, platform.CodeIntegrityError, false, "最近持久模型目录来源或摘要损坏")
		canonical, _ := platform.CanonicalJSON(source.Snapshot)
		try.RejectIf(platform.HashBytes(canonical) != normalizedHash, platform.CodeIntegrityError, false, "最近持久模型目录含不可丢弃字段")
		source.Fallback = "cached"
		return source, nil
	}
	if e != sql.ErrNoRows {
		return CatalogSource{}, gatewayruntime.ExecutionStorageError(e)
	}
	raw, metadata, e := bundled.ReadSnapshot()
	try.Check(e)
	snapshot, e := NormalizeModelCatalog(raw)
	try.Check(e)
	normalized, e := platform.CanonicalJSON(snapshot)
	try.RejectIf(e != nil, platform.CodeIntegrityError, false, "编译目录规范事实不能编码")
	try.RejectIf(len(normalized) > 10<<20, platform.CodeBudgetExceeded, false, "编译目录规范事实超过10MiB")
	retrieved, _ := time.Parse(time.RFC3339Nano, metadata.RetrievedAt)
	return CatalogSource{Snapshot: snapshot, Normalized: normalized, Origin: "bundled", SourceHash: metadata.SHA256, DownloadedNS: retrieved.UnixNano(), Fallback: "bundled"}, nil
}

func RefreshModelCatalog(ctx context.Context, op OperationContext, input RefreshModelCatalogInput) (_ RefreshModelCatalogResult, caught error) {
	defer try.Return(&caught)
	background := op.CallerService == "model-gateway" && op.Actor.Kind == "service" && op.Actor.SubjectID == "model-gateway"
	if !background {
		try.Check(requireSuperadmin(op))
	}
	try.RejectIf(input.SourceUrl != "https://models.dev/api.json", platform.CodeValidation, false, "公开目录来源必须固定models.dev/api.json")
	tx := try.Value(gatewayruntime.BeginExecution(ctx, op, false))
	var result RefreshModelCatalogResult
	replay, err := gatewayruntime.ReplayExecutionReceipt(tx, op, "model-gateway.RefreshModelCatalog", input.IdempotencyKey, input, &result)
	tx.Close()
	if err != nil || replay {
		return result, err
	}
	source, err := ReadCatalogSource(ctx, op)
	if err != nil {
		return result, err
	}
	snapshot, normalized := source.Snapshot, source.Normalized
	write, err := gatewayruntime.BeginExecution(ctx, op, true)
	if err != nil {
		return result, err
	}
	defer write.Close()
	replay, err = gatewayruntime.ReplayExecutionReceipt(write, op, "model-gateway.RefreshModelCatalog", input.IdempotencyKey, input, &result)
	if err != nil || replay {
		return result, err
	}
	var previousHash, previousOrigin, previousSourceHash string
	var previousVersion int
	rows, err := write.Tx.QueryContext(write.Context, `SELECT version,normalized_hash,source,source_hash FROM model_catalog_downloads WHERE data_epoch=? ORDER BY version DESC LIMIT 1`, op.DataEpoch)
	if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	if rows.Next() {
		if err := rows.Scan(&previousVersion, &previousHash, &previousOrigin, &previousSourceHash); err != nil {
			rows.Close()
			return result, gatewayruntime.ExecutionStorageError(err)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, gatewayruntime.ExecutionStorageError(err)
	}
	hash := platform.HashBytes(normalized)
	if source.Fallback != "" && previousVersion > 0 && (previousHash != hash || previousOrigin != source.Origin || previousSourceHash != source.SourceHash) {
		return result, platform.NewError(platform.CodeVersionMismatch, true, "降级目录选定后最近源已改变，不能覆盖较新真实源")
	}
	result.CatalogVersion = previousVersion
	if previousHash != hash || previousOrigin != source.Origin || previousSourceHash != source.SourceHash {
		inserted, err := write.Tx.ExecContext(write.Context, `INSERT INTO model_catalog_downloads(data_epoch,source,source_hash,normalized_hash,normalized_json,downloaded_ns) VALUES(?,?,?,?,?,?)`, op.DataEpoch, source.Origin, source.SourceHash, hash, normalized, source.DownloadedNS)
		if err != nil {
			return result, gatewayruntime.ExecutionStorageError(err)
		}
		version, err := inserted.LastInsertId()
		if err != nil || version > 9007199254740991 {
			return result, platform.NewError(platform.CodeIntegrityError, false, "公开目录版本不可表示")
		}
		result.CatalogVersion = int(version)
	}
	updated, preserved, err := ApplyCatalogSnapshot(write, op, snapshot, source.Origin)
	if err != nil {
		return result, err
	}
	result.Source = source.Origin
	result.SourceVersion = "sha256:" + source.SourceHash
	result.Fallback = source.Fallback
	result.Updated = updated
	result.PreservedOverrides = preserved
	if err := gatewayruntime.SaveExecutionReceipt(write, op, "model-gateway.RefreshModelCatalog", input.IdempotencyKey, input, result); err != nil {
		return result, err
	}
	try.Check(write.Commit())
	return result, nil
}

func ApplyCatalogSnapshot(tx *gatewayruntime.ExecutionTransaction, op OperationContext, snapshot CatalogSnapshot, origin string) (_ int, _ int, caught error) {
	defer try.Return(&caught)
	var oldEpoch bool
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT EXISTS(SELECT 1 FROM models WHERE data_epoch<>?)`, op.DataEpoch).Scan(&oldEpoch), gatewayruntime.ExecutionStorageError)
	try.RejectIf(oldEpoch, platform.CodeStaleResult, false, "模型目录含未迁移的旧代身份")
	type current struct {
		ID, Origin                       string
		Version, InputLimit, OutputLimit int
		Override                         bool
		Provider, Model                  string
		BindingHash                      string
		Capabilities                     []byte
	}
	rows, err := tx.Tx.QueryContext(tx.Context, `SELECT m.model_id,m.version,m.max_input_tokens,m.max_output_tokens,m.manual_override,m.catalog_origin,COALESCE(m.catalog_provider_id,''),COALESCE(m.catalog_model_id,''),COALESCE(b.source_hash,''),m.capabilities_json FROM models m LEFT JOIN model_catalog_bindings b ON b.model_id=m.model_id AND b.data_epoch=m.data_epoch AND b.provider_id=m.catalog_provider_id AND b.source_model_id=m.catalog_model_id ORDER BY m.model_id`)
	try.Map(err, gatewayruntime.ExecutionStorageError)
	items := make([]current, 0)
	for rows.Next() {
		var item current
		if len(items) >= 1000 {
			rows.Close()
			return 0, 0, platform.NewError(platform.CodeBudgetExceeded, false, "当前模型超过目录更新预算")
		}
		if err := rows.Scan(&item.ID, &item.Version, &item.InputLimit, &item.OutputLimit, &item.Override, &item.Origin, &item.Provider, &item.Model, &item.BindingHash, &item.Capabilities); err != nil {
			rows.Close()
			return 0, 0, gatewayruntime.ExecutionStorageError(err)
		}
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	try.Map(err, gatewayruntime.ExecutionStorageError)
	updated, preserved := 0, 0
	for _, item := range items {
		if item.Override {
			preserved++
			continue
		}
		if (item.Origin != "remote" && item.Origin != "bundled") || item.Provider == "" || item.Model == "" {
			continue
		}
		remote, exists := snapshot[item.Provider+"\x00"+item.Model]
		if !exists {
			continue
		}
		remoteRaw, _ := platform.CanonicalJSON(remote)
		sourceHash := platform.HashBytes(remoteRaw)
		try.RejectIf(item.Version >= 9007199254740991, platform.CodeIntegrityError, false, "模型版本达到上限")
		inputLimit, outputLimit := item.InputLimit, item.OutputLimit
		if remote.InputLimit != nil {
			inputLimit = *remote.InputLimit
		}
		if remote.OutputLimit != nil {
			outputLimit = *remote.OutputLimit
		}
		if item.BindingHash == sourceHash && inputLimit == item.InputLimit && outputLimit == item.OutputLimit && item.Origin == origin {
			continue
		}
		var capabilities []string
		try.RejectIf(json.Unmarshal(item.Capabilities, &capabilities) != nil, platform.CodeIntegrityError, false, "原模型能力证据损坏")
		for _, capability := range capabilities {
			try.RejectIf(((capability == "file" || capability == "vision") && inputLimit < 1) || ((capability == "chat" || capability == "translation") && outputLimit < 1), platform.CodeIntegrityError, false, "远端上界与模型已声明能力矛盾")
		}
		// 空间/渠道/预处理与管理员声明能力不从attachment或模型名推断、改写。
		changed, err := tx.Tx.ExecContext(tx.Context, `UPDATE models SET version=version+1,max_input_tokens=?,max_output_tokens=?,catalog_origin=?,updated_at=? WHERE model_id=? AND version=? AND data_epoch=? AND manual_override=0 AND catalog_provider_id=? AND catalog_model_id=?`, inputLimit, outputLimit, origin, platform.Now(), item.ID, item.Version, op.DataEpoch, item.Provider, item.Model)
		try.Map(err, gatewayruntime.ExecutionStorageError)
		count, err := changed.RowsAffected()
		try.Map(err, gatewayruntime.ExecutionStorageError)
		try.RejectIf(count != 1, platform.CodeVersionMismatch, false, "目录模型CAS已变化")
		try.Check(SaveCatalogPrice(tx, op, item.ID, item.Version+1, remote.Price, origin))
		if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO model_catalog_bindings(model_id,data_epoch,provider_id,source_model_id,source_hash) VALUES(?,?,?,?,?) ON CONFLICT(model_id,data_epoch) DO UPDATE SET provider_id=excluded.provider_id,source_model_id=excluded.source_model_id,source_hash=excluded.source_hash`, item.ID, op.DataEpoch, item.Provider, item.Model, sourceHash); err != nil {
			return 0, 0, gatewayruntime.ExecutionStorageError(err)
		}
		payload := struct {
			ModelID string `json:"modelId"`
			Version int    `json:"version"`
			Epoch   string `json:"dataEpoch"`
		}{item.ID, item.Version + 1, op.DataEpoch}
		try.Check(gatewayruntime.EnqueueExecutionEvent(tx, op, "model.changed", item.ID, item.Version+1, payload))
		updated++
	}
	return updated, preserved, nil
}
func SaveCatalogPrice(tx *gatewayruntime.ExecutionTransaction, op OperationContext, modelID string, version int, price billing.ManualPrice, origin string) error {
	now := time.Now().UTC()
	snapshot, err := billing.MakePriceSnapshot(tx.Context, op, modelID, version, origin, now, price)
	if err != nil {
		return err
	}
	raw, _ := platform.CanonicalJSON(snapshot)
	_, err = tx.Tx.ExecContext(tx.Context, `INSERT INTO price_book_entries(price_snapshot_id,model_id,model_version,data_epoch,source,effective_seconds,effective_nanos,snapshot_json,snapshot_hash) VALUES(?,?,?,?,?,?,?,?,?)`, snapshot.PriceSnapshotId, modelID, version, op.DataEpoch, origin, now.Unix(), now.Nanosecond(), string(raw), platform.HashBytes(raw))
	return gatewayruntime.ExecutionStorageError(err)
}
func NewCatalogRefreshHandlers() map[string]http.Handler {
	return map[string]http.Handler{"refreshModelCatalog": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, _ := platform.OperationContextFrom(r.Context())
		var input RefreshModelCatalogInput
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "目录刷新输入不可读"), op.RequestID))
			return
		}
		if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeValidation, false, "目录刷新幂等头不一致"), op.RequestID))
			return
		}
		result, err := RefreshModelCatalog(r.Context(), op, input)
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})}
}
