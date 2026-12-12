// Package extract 生成机器派生检索材料，不覆盖人工正文或资源说明。
package extract

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	"nice-wiki/modules/knowledge/internal/source"
)

type CreateExtractionInput struct {
	ApprovedPlan     *ExtractionPlan    `json:"-"`
	BuildID          string             `json:"buildId"`
	LeaseID          string             `json:"leaseId"`
	Asset            platform.AssetRef  `json:"asset"`
	Source           source.AssetSource `json:"source"`
	ExtractorVersion string             `json:"extractorVersion"`
	IDempotencyKey   string             `json:"idempotencyKey"`
}
type CreateExtractionResult struct {
	Extraction Extraction `json:"extraction"`
}
type ExtractionPlan struct {
	Route                  indexer.TaskRoute                `json:"route"`
	ExpectedPriceSnapshots []platform.ExpectedPriceSnapshot `json:"expectedPriceSnapshots,omitempty"`
	PriceQuotes            map[string]json.RawMessage       `json:"priceQuotes,omitempty"`
	TaskID                 string                           `json:"taskId"`
	Memory                 platform.MemoryContext           `json:"memory"`
	Profile                *indexer.ProfileDeclaration      `json:"profile,omitempty"`
	Assignment             *indexer.TaskAssignment          `json:"assignment,omitempty"`
	ModelSnapshots         []string                         `json:"modelSnapshots"`
	ExtractorVersion       string                           `json:"extractorVersion"`
}
type ExtractionJobInput struct {
	ExtractionID string             `json:"extractionId"`
	Source       source.AssetSource `json:"source"`
	Plan         ExtractionPlan     `json:"plan"`
}
type ExtractionArtifact struct {
	Extraction Extraction `json:"extraction"`
	Pages      []PDFPage  `json:"pages"`
}

// CreateExtraction 原构建批准下冻结提取任务，重放先读原关联，绝不因记忆变化另开付费owner。
func CreateExtraction(ctx context.Context, op OperationContext, input CreateExtractionInput) (_ CreateExtractionResult, caught error) {
	defer try.Return(&caught)
	_, initial, build, closeInitial, err := indexer.BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	originRaw, _ := platform.CanonicalJSON(input.Source)
	originHash := platform.HashBytes(originRaw)
	if !SameAsset(input.Asset, input.Source) || input.Source.Block.Document != build.Build.Document {
		initial.Rollback()
		closeInitial()
		return CreateExtractionResult{}, platform.NewError(platform.CodeIntegrityError, false, "提取资源不属于原构建授权")
	}
	var previous string
	err = initial.QueryRowContext(ctx, `SELECT extraction_id FROM extraction_origins WHERE build_id=? AND source_hash=?`, input.BuildID, originHash).Scan(&previous)
	_ = initial.Rollback()
	closeInitial()
	if err == nil {
		value, err := ReadExtraction(ctx, op, previous, input.Source)
		if err == nil {
			err = DispatchExtraction(ctx, op, previous)
		}
		return CreateExtractionResult{Extraction: value.Extraction}, err
	}
	if err != sql.ErrNoRows {
		return CreateExtractionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "原提取关联不可读")
	}
	plan, err := PrepareExtractionPlan(ctx, op, input.Source, input.ExtractorVersion, build.Language)
	try.Check(err)
	if input.ApprovedPlan != nil {
		approved := *input.ApprovedPlan
		plan.ExpectedPriceSnapshots = approved.ExpectedPriceSnapshots
		plan.PriceQuotes = approved.PriceQuotes
		expected, _ := platform.CanonicalJSON(approved)
		actual, _ := platform.CanonicalJSON(plan)
		try.RejectIf(string(expected) != string(actual), platform.CodeConflict, false, "资源提取当前任务计划与全量重建明批不一致")
	}
	resourceRaw, _ := platform.CanonicalJSON([]any{input.Asset.SHA256, input.Asset.MediaType, input.Asset.ByteSize, plan.TaskID, plan.Memory.VersionHash, plan.Memory.MappingRevision, plan.ExtractorVersion})
	resourceKey := platform.HashBytes(resourceRaw)
	planRaw, _ := platform.CanonicalJSON(plan)
	cacheKey := platform.HashBytes(append(append([]byte{}, resourceRaw...), planRaw...))
	semanticRaw, _ := platform.CanonicalJSON([]any{input.Asset.SHA256, input.Asset.MediaType, input.Asset.ByteSize, plan.TaskID, plan.ExtractorVersion})
	intentKey := "semantic-v1:" + platform.HashBytes(semanticRaw)
	resolution, err := InspectFailedExtraction(ctx, op, input.BuildID, intentKey, input.Source, plan)
	try.Check(err)
	work, tx, _, cancel, err := indexer.BeginBuildWrite(ctx, op, input.BuildID, input.LeaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	err = tx.QueryRowContext(work, `SELECT extraction_id FROM extraction_origins WHERE build_id=? AND source_hash=?`, input.BuildID, originHash).Scan(&previous)
	if err != nil && err != sql.ErrNoRows {
		return CreateExtractionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "并发提取关联不可读")
	}
	id := previous
	if err == sql.ErrNoRows {
		// 先免费恢复原paid完整结果；不冒充旧jobs完成，不改原模型或费用证据。
		err = SaveRecoveredExtraction(work, tx, op, resolution)
		try.Check(err)
		// 只复用当前模型安全声明覆盖的真实winning结果；从不把计划主模型冒充实际模型。
		rows, err := tx.QueryContext(work, `SELECT e.extraction_id,COALESCE(r.artifact_json,e.result_json),COALESCE(r.artifact_hash,e.result_hash) FROM extractions e LEFT JOIN extraction_recovered_results r ON r.extraction_id=e.extraction_id WHERE e.site_id=? AND e.data_epoch=? AND e.resource_key=? AND (e.state IN ('ready','unsupported') OR r.extraction_id IS NOT NULL) ORDER BY e.created_at,e.extraction_id`, op.Actor.SiteID, op.DataEpoch, resourceKey)
		try.IO(err, platform.CodeInternal, false, "原提取缓存不可读")
		for rows.Next() {
			var candidate string
			var raw []byte
			var hash string
			if err = rows.Scan(&candidate, &raw, &hash); err != nil {
				rows.Close()
				return CreateExtractionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "原提取缓存不可读")
			}
			var saved ExtractionArtifact
			if platform.HashBytes(raw) != hash || json.Unmarshal(raw, &saved) != nil {
				rows.Close()
				return CreateExtractionResult{}, platform.NewError(platform.CodeIntegrityError, false, "原提取结果损坏")
			}
			eligible := plan.TaskID == ""
			if saved.Extraction.ModelSnapshotHash != nil {
				for _, snapshot := range plan.ModelSnapshots {
					if *saved.Extraction.ModelSnapshotHash == snapshot {
						eligible = true
						break
					}
				}
			}
			if eligible {
				id = candidate
				break
			}
		}
		err = rows.Err()
		rows.Close()
		try.IO(err, platform.CodeInternal, false, "原提取缓存读取失败")
		if id == "" {
			if resolution.PreviousID != "" {
				_, err = tx.ExecContext(work, `INSERT INTO extraction_cache_intents(site_id,data_epoch,cache_key,extraction_id) VALUES(?,?,?,?) ON CONFLICT(site_id,data_epoch,cache_key) DO NOTHING`, op.Actor.SiteID, op.DataEpoch, intentKey, resolution.PreviousID)
				try.IO(err, platform.CodeInternal, false, "旧资源语义意图保存失败")
			}
			err = tx.QueryRowContext(work, `SELECT extraction_id FROM extraction_cache_intents WHERE site_id=? AND data_epoch=? AND cache_key=?`, op.Actor.SiteID, op.DataEpoch, intentKey).Scan(&id)
			if err != nil && err != sql.ErrNoRows {
				return CreateExtractionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "原提取意图不可读")
			}
			try.RejectIf(id != "" && id != resolution.PreviousID, platform.CodeConflict, false, "资源语义拥有者并发变化，须重新读取原费用证明")
			try.RejectIf(id != "" && resolution.Blocked, platform.CodeConflict, false, "同资源原计划未终局，不能用记忆或模型变化绕过原owner")
		}
		replacing := ""
		if resolution.Replace && id == resolution.PreviousID {
			replacing = id
			id = ""
		}
		if id == "" {
			id = platform.NewIdentifier()
			payload, _ := platform.CanonicalJSON(ExtractionJobInput{id, input.Source, plan})
			ref := platform.ObjectRef{Owner: "knowledge", ObjectID: id, Version: 1, SHA256: platform.HashBytes(payload), MediaType: "application/json", ByteSize: int64(len(payload))}
			refRaw, _ := platform.CanonicalJSON(ref)
			var buildOperation []byte
			err = tx.QueryRowContext(work, `SELECT operation_json FROM build_dispatches WHERE build_id=?`, input.BuildID).Scan(&buildOperation)
			try.IO(err, platform.CodeInternal, false, "原构建批准身份不可读")
			// 提取任务以自己的幂等键作为 jobs 操作号，沿用构建批准身份时要换成这个号。
			var extractionOperation OperationContext
			try.RejectIf(json.Unmarshal(buildOperation, &extractionOperation) != nil, platform.CodeIntegrityError, false, "原构建批准身份损坏")
			extractionOperation.OperationID = "knowledge.extract." + id
			buildOperation, _ = json.Marshal(extractionOperation)
			_, err = tx.ExecContext(work, `INSERT INTO extractions(extraction_id,site_id,data_epoch,cache_key,resource_key,owner_build_id,source_json,plan_json,state,created_at) VALUES(?,?,?,?,?,?,?,?,'queued',?)`, id, op.Actor.SiteID, op.DataEpoch, cacheKey, resourceKey, input.BuildID, originRaw, planRaw, platform.Now())
			try.IO(err, platform.CodeInternal, false, "原提取任务保存失败")
			if replacing == "" {
				_, err = tx.ExecContext(work, `INSERT INTO extraction_cache_intents(site_id,data_epoch,cache_key,extraction_id) VALUES(?,?,?,?)`, op.Actor.SiteID, op.DataEpoch, intentKey, id)
				try.IO(err, platform.CodeInternal, false, "原提取意图保存失败")
			} else {
				changed, err := tx.ExecContext(work, `UPDATE extraction_cache_intents SET extraction_id=? WHERE site_id=? AND data_epoch=? AND cache_key=? AND extraction_id=? AND EXISTS(SELECT 1 FROM extractions e WHERE e.extraction_id=? AND e.state IN ('failed','ready','unsupported') AND e.owner_build_id<>?)`, id, op.Actor.SiteID, op.DataEpoch, intentKey, replacing, replacing, input.BuildID)
				try.IO(err, platform.CodeInternal, false, "新明确批准替换失败提取意图失败")
				count, err := changed.RowsAffected()
				try.IO(err, platform.CodeInternal, false, "失败提取意图CAS不可读")
				try.RejectIf(count != 1, platform.CodeConflict, false, "失败提取意图已变化，保留原paid结果")
			}
			_, err = tx.ExecContext(work, `INSERT INTO extraction_dispatches(extraction_id,input_json,input_ref_json,operation_json,dedupe_key,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, id, payload, refRaw, buildOperation, "knowledge.extract."+id, platform.Now(), platform.Now())
			try.IO(err, platform.CodeInternal, false, "原提取派发保存失败")
		}
		_, err = tx.ExecContext(work, `INSERT INTO extraction_origins(extraction_id,build_id,source_hash,source_json) VALUES(?,?,?,?)`, id, input.BuildID, originHash, originRaw)
		try.IO(err, platform.CodeInternal, false, "原提取授权关联保存失败")
	}
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "原提取接受提交失败")
	value, err := ReadExtraction(ctx, op, id, input.Source)
	try.Check(err)
	// 原已提交意图可续派；只用其原input/root/key，不把未知派发换成新任务。
	err = DispatchExtraction(ctx, op, id)
	try.Check(err)
	return CreateExtractionResult{Extraction: value.Extraction}, nil
}

func PrepareExtractionPlan(ctx context.Context, op OperationContext, origin source.AssetSource, version, language string) (ExtractionPlan, error) {
	plan := ExtractionPlan{ExtractorVersion: version, ModelSnapshots: []string{}}
	if op.CostClass != platform.CostClassBackground {
		return plan, platform.NewError(platform.CodeForbidden, false, "资源提取只接受原构建批准费用类别")
	}
	switch origin.Asset.MediaType {
	case "application/pdf":
		if version != PDFExtractorVersion {
			return plan, platform.NewError(platform.CodeUnsupportedSchema, false, "PDF提取器版本不支持")
		}
		return plan, nil
	case "video/mp4", "video/webm":
		if version != "video-published-metadata-v1" {
			return plan, platform.NewError(platform.CodeUnsupportedSchema, false, "视频元数据版本不支持")
		}
		return plan, nil
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		plan.TaskID = "knowledge.describe-visual"
	case "text/plain", "text/markdown", "text/csv", "application/json":
		plan.TaskID = "knowledge.describe"
	default:
		return plan, nil
	}
	if version != "resource-description-v1" {
		return plan, platform.NewError(platform.CodeUnsupportedSchema, false, "资源描述提取器版本不支持")
	}
	runtime, err := indexer.RuntimeFromContext(ctx)
	if err != nil {
		return plan, err
	}
	memory, err := indexer.ResolveTaskMemory(ctx, op, plan.TaskID, language)
	if err != nil {
		return plan, err
	}
	plan.Memory = memory
	route, err := indexer.ReadTaskRoute(ctx, op, runtime, plan.TaskID)
	if err != nil {
		return plan, err
	}
	plan.Route = route
	plan.Profile = &route.Profile
	plan.Assignment = route.Assignment
	for _, model := range route.Models {
		plan.ModelSnapshots = append(plan.ModelSnapshots, model.ModelSnapshotHash)
	}
	if len(plan.ModelSnapshots) == 0 {
		return plan, platform.NewError(platform.CodeDependencyUnavailable, false, "资源模型计划缺真实snapshot证明")
	}
	return plan, nil
}

// ReadExtraction 原已付费文本只变更当前授权来源视图，不改原结果及原模型证明。
func ReadExtraction(ctx context.Context, op OperationContext, id string, origin source.AssetSource) (_ ExtractionArtifact, caught error) {
	defer try.Return(&caught)
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	var raw []byte
	var hash, site, epoch, state, version string
	err = runtime.DB.QueryRowContext(ctx, `SELECT COALESCE(r.artifact_json,e.result_json),COALESCE(r.artifact_hash,e.result_hash),e.site_id,e.data_epoch,e.state,e.plan_json FROM extractions e LEFT JOIN extraction_recovered_results r ON r.extraction_id=e.extraction_id WHERE e.extraction_id=?`, id).Scan(&raw, &hash, &site, &epoch, &state, &version)
	try.IO(err, platform.CodeNotFound, false, "原提取不存在")
	try.RejectIf(site != op.Actor.SiteID || epoch != op.DataEpoch, platform.CodeForbidden, false, "原提取不属于本站同代")
	originRaw, _ := platform.CanonicalJSON(origin)
	var authorized int
	err = runtime.DB.QueryRowContext(ctx, `SELECT count(*) FROM extraction_origins o JOIN builds b ON b.build_id=o.build_id WHERE o.extraction_id=? AND o.source_json=? AND b.site_id=? AND b.data_epoch=?`, id, originRaw, op.Actor.SiteID, op.DataEpoch).Scan(&authorized)
	try.IO(err, platform.CodeInternal, false, "原提取授权关联不可读")
	try.RejectIf(authorized == 0, platform.CodeForbidden, false, "原提取没有该精确发布资源授权")

	var plan ExtractionPlan
	try.RejectIf(json.Unmarshal([]byte(version), &plan) != nil, platform.CodeIntegrityError, false, "原提取计划损坏")
	result := ExtractionArtifact{Extraction: Extraction{ExtractionID: id, SourceBlock: &origin.Block, ExtractorVersion: plan.ExtractorVersion, State: state}, Pages: []PDFPage{}}
	asset := platform.AssetRef{AssetID: origin.Asset.AssetID, SHA256: origin.Asset.SHA256, MediaType: origin.Asset.MediaType, ByteSize: origin.Asset.ByteSize}
	result.Extraction.Asset = &asset
	if len(raw) > 0 {
		try.RejectIf(platform.HashBytes(raw) != hash || json.Unmarshal(raw, &result) != nil, platform.CodeIntegrityError, false, "原提取结果损坏")
		result.Extraction.SourceBlock = &origin.Block
		result.Extraction.Asset = &asset
	}
	return result, nil
}

type OperationContext = platform.OperationContext
type Extraction struct {
	ModelSnapshotHash *string            `json:"modelSnapshotHash,omitempty"`
	ExtractionID      string             `json:"extractionId"`
	Asset             *platform.AssetRef `json:"asset,omitempty"`
	SourceBlock       *gen.BlockRef      `json:"sourceBlock,omitempty"`
	ExtractorVersion  string             `json:"extractorVersion"`
	State             string             `json:"state"`
	Text              *string            `json:"text,omitempty"`
	ContentHash       *string            `json:"contentHash,omitempty"`
	PageCount         int                `json:"pageCount"`
}

// DownloadExtractionAsset 只读原发布引用明确授权的精确version；有界读/核hash并关闭流。
func DownloadExtractionAsset(ctx context.Context, op OperationContext, origin source.AssetSource) (_ []byte, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Media == nil, platform.CodeDependencyUnavailable, false, "资源权威未装配")
	ref := origin.Asset
	try.RejectIf(ref.ByteSize < 0 || ref.ByteSize > 50<<20 || origin.Block.Document.DataEpoch != op.DataEpoch, platform.CodeValidation, false, "资源版本或50MiB提取预算不合法")
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	response := try.Value(runtime.Media.ReadAssetBytes(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), ref.AssetID, url.Values{"version": {strconv.FormatInt(ref.Version, 10)}, "publicationDocumentId": {origin.Block.Document.DocumentId}, "publishedRevisionId": {origin.Block.Document.PublishedRevisionId}}))
	defer response.Body.Close()
	try.RejectIf(response.StatusCode != http.StatusOK, platform.CodeIntegrityError, false, "精确资源读取返回非完整内容")
	raw, err := io.ReadAll(io.LimitReader(response.Body, ref.ByteSize+1))
	try.IO(err, platform.CodeDependencyUnavailable, false, "资源授权流读取失败")
	try.RejectIf(int64(len(raw)) != ref.ByteSize || platform.HashBytes(raw) != ref.SHA256, platform.CodeIntegrityError, false, "资源完整长度或原hash不一致")
	return raw, nil
}

type DescribeAttachmentInput struct {
	ExtractionID string                 `json:"extractionId"`
	Asset        platform.AssetRef      `json:"asset"`
	Source       source.AssetSource     `json:"source"`
	SourceText   string                 `json:"sourceText,omitempty"`
	Memory       platform.MemoryContext `json:"memory"`
	LeaseID      string                 `json:"leaseId"`
}
type DescribeAttachmentResult struct {
	Extraction Extraction `json:"extraction"`
}

// DescribeAttachment PDF原生文件分支只用于已批准的附件任务，不作为无文字PDF的自动OCR回退。
func DescribeAttachment(ctx context.Context, op OperationContext, input DescribeAttachmentInput) (_ DescribeAttachmentResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!SameAsset(input.Asset, input.Source), platform.CodeIntegrityError, false, "附件原资源与授权版本不一致")
	raw := try.Value(DownloadExtractionAsset(ctx, op, input.Source))
	task, tier, capability := "knowledge.describe", "fast", platform.CapabilityChat
	var parts []platform.GatewayPart
	text := input.SourceText
	switch input.Asset.MediaType {
	case "text/plain", "text/markdown", "text/csv", "application/json":
		try.RejectIf(!utf8.Valid(raw) || strings.ContainsRune(string(raw), 0), platform.CodeUnsupportedSchema, false, "文本附件编码不支持")
		original := string(raw)
		try.RejectIf(text != "" && text != original, platform.CodeIntegrityError, false, "文本附件来源不完整或被替换")
		text = original
	case "application/pdf":
		if text == "" {
			task = "knowledge.extract-attachment"
			tier = "vision"
			capability = platform.CapabilityVision
			parts = []platform.GatewayPart{{Kind: "file", File: &input.Asset}}
		}
	default:
		return DescribeAttachmentResult{}, platform.NewError(platform.CodeUnsupportedCapability, false, "模型未声明此附件格式的原生受控输入")
	}
	try.RejectIf(text != "" && utf8.RuneCountInString(text) > 65536, platform.CodeValidation, false, "完整附件文字超过模型消息预算")
	limit := int64(800)
	if task == "knowledge.extract-attachment" {
		limit = 1500
	}
	extraction := try.Value(DescribeResource(ctx, op, input.ExtractionID, input.Source, input.Memory, task, tier, capability, text, parts, limit))
	return DescribeAttachmentResult{Extraction: extraction}, nil
}

type ExtractImageDescriptionInput struct {
	ExtractionID string                 `json:"extractionId"`
	Asset        platform.AssetRef      `json:"asset"`
	Source       source.AssetSource     `json:"source"`
	Memory       platform.MemoryContext `json:"memory"`
	LeaseID      string                 `json:"leaseId"`
}
type ExtractImageDescriptionResult struct {
	Extraction Extraction `json:"extraction"`
}

// ExtractImageDescription 只接已发布任务批准的真实视觉资源，机器描述不覆盖caption。
func ExtractImageDescription(ctx context.Context, op OperationContext, input ExtractImageDescriptionInput) (_ ExtractImageDescriptionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!SameAsset(input.Asset, input.Source), platform.CodeIntegrityError, false, "视觉资源与授权版本不一致")
	switch input.Asset.MediaType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
	default:
		return ExtractImageDescriptionResult{}, platform.NewError(platform.CodeUnsupportedCapability, false, "该资源没有声明的原生视觉输入格式")
	}
	if _, err := DownloadExtractionAsset(ctx, op, input.Source); err != nil {
		return ExtractImageDescriptionResult{}, err
	}
	extraction := try.Value(DescribeResource(ctx, op, input.ExtractionID, input.Source, input.Memory, "knowledge.describe-visual", "vision", platform.CapabilityVision, "", []platform.GatewayPart{{Kind: "image", Image: &input.Asset}}, 800))
	return ExtractImageDescriptionResult{Extraction: extraction}, nil
}

type ExtractPdfTextInput struct {
	ExtractionID string             `json:"extractionId"`
	Asset        platform.AssetRef  `json:"asset"`
	Source       source.AssetSource `json:"source"`
	LeaseID      string             `json:"leaseId"`
}
type ExtractPdfTextResult struct {
	Extraction Extraction `json:"extraction"`
	Pages      []PDFPage  `json:"pages"`
}

// ExtractPdfText 的独立提取租约由执行器拥有；此函数无业务写入或模型调用。
func ExtractPdfText(ctx context.Context, op OperationContext, input ExtractPdfTextInput) (_ ExtractPdfTextResult, caught error) {
	defer try.Return(&caught)
	origin := input.Source.Asset
	try.RejectIf(origin.AssetID != input.Asset.AssetID || origin.SHA256 != input.Asset.SHA256 || origin.ByteSize != input.Asset.ByteSize || origin.MediaType != input.Asset.MediaType || origin.MediaType != "application/pdf", platform.CodeIntegrityError, false, "PDF提取来源与原资源不一致")
	raw := try.Value(DownloadExtractionAsset(ctx, op, input.Source))
	parsed := try.Value(lifecycle.RunBoundedParser(ctx, "pdf-text-v1", raw))
	var result PDFText
	decoder := json.NewDecoder(bytes.NewReader(parsed))
	decoder.DisallowUnknownFields()
	try.RejectIf(decoder.Decode(&result) != nil || decoder.Decode(&struct{}{}) != io.EOF || result.PageCount != len(result.Pages) || result.PageCount > 500, platform.CodeIntegrityError, false, "隔离PDF提取结果结构不一致")
	var text strings.Builder
	for i, page := range result.Pages {
		try.RejectIf(page.Page != i+1, platform.CodeIntegrityError, false, "隔离PDF原页号不一致")
		if i > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString(page.Text)
	}
	value := text.String()
	try.RejectIf(len(value) > maximumPDFTextBytes, platform.CodeValidation, false, "PDF正文超过8MiB提取预算")
	extraction := Extraction{ExtractionID: input.ExtractionID, Asset: &input.Asset, SourceBlock: &input.Source.Block, ExtractorVersion: PDFExtractorVersion, State: "unsupported", PageCount: result.PageCount}
	hasText := strings.TrimSpace(value) != ""
	try.RejectIf(hasText == result.Unsupported, platform.CodeIntegrityError, false, "隔离PDF正文与unsupported声明不一致")
	if hasText {
		hash := platform.HashBytes([]byte(value))
		extraction.State = "ready"
		extraction.Text = &value
		extraction.ContentHash = &hash
	}
	return ExtractPdfTextResult{Extraction: extraction, Pages: result.Pages}, nil
}

// RunPDFParserChild 必须在任何服务配置、数据库或密钥加载之前由main调用。
func RunPDFParserChild() (bool, error) {
	return lifecycle.RunParserChild("pdf-text-v1", func(raw []byte) ([]byte, error) {
		parsed, err := ParsePDFPages(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(parsed)
	})
}

type ExtractVideoMetadataInput struct {
	ExtractionID string                   `json:"extractionId"`
	Document     gen.PublishedRevisionRef `json:"document"`
	Source       string                   `json:"source"`
	BlockID      string                   `json:"blockId"`
}
type VideoMetadata struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	SourceKind  string `json:"sourceKind"`
}
type ExtractVideoMetadataResult struct {
	Extraction      Extraction    `json:"extraction"`
	Metadata        VideoMetadata `json:"metadata"`
	TranscriptState string        `json:"transcriptState"`
}

// ExtractVideoMetadata 只读已核固定发布正文，metadata就绪不表示存在字幕，不重抓平台URL。
func ExtractVideoMetadata(ctx context.Context, op OperationContext, input ExtractVideoMetadataInput) (_ ExtractVideoMetadataResult, caught error) {
	defer try.Return(&caught)
	canonical := try.Value(platform.CanonicalJSON(json.RawMessage(input.Source)))
	try.RejectIf(len(canonical) > 16<<20 || input.Document.DataEpoch != op.DataEpoch || platform.HashBytes(canonical) != input.Document.ContentHash, platform.CodeIntegrityError, false, "视频元数据不属于固定发布正文")
	raw, found := try.Pair(FindVideoBlock(canonical, input.BlockID))
	try.RejectIf(!found, platform.CodeNotFound, false, "固定正文不存在原视频块")
	var node struct {
		Attrs struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			Source      struct {
				Kind  string                 `json:"kind"`
				Asset source.AssetVersionRef `json:"asset"`
			} `json:"source"`
		} `json:"attrs"`
	}
	try.RejectIf(json.Unmarshal(raw, &node) != nil, platform.CodeIntegrityError, false, "视频源节点不可读")
	try.RejectIf(node.Attrs.Source.Kind != "uploaded" && node.Attrs.Source.Kind != "platform", platform.CodeUnsupportedSchema, false, "视频来源种类不支持")
	block := gen.BlockRef{Document: input.Document, BlockId: input.BlockID, BlockHash: platform.HashBytes(raw)}
	extraction := Extraction{ExtractionID: input.ExtractionID, SourceBlock: &block, ExtractorVersion: "video-published-metadata-v1", State: "unsupported", PageCount: 0}
	if node.Attrs.Source.Kind == "uploaded" {
		ref := node.Attrs.Source.Asset
		extraction.Asset = &platform.AssetRef{AssetID: ref.AssetID, SHA256: ref.SHA256, MediaType: ref.MediaType, ByteSize: ref.ByteSize}
	}
	value := strings.TrimSpace(node.Attrs.Title + "\n" + node.Attrs.Description)
	if value != "" {
		hash := platform.HashBytes([]byte(value))
		extraction.State = "ready"
		extraction.Text = &value
		extraction.ContentHash = &hash
	}
	return ExtractVideoMetadataResult{Extraction: extraction, Metadata: VideoMetadata{node.Attrs.Title, node.Attrs.Description, node.Attrs.Source.Kind}, TranscriptState: "unsupported"}, nil
}

func FindVideoBlock(raw json.RawMessage, blockID string) (json.RawMessage, bool, error) {
	var node struct {
		Type  string `json:"type"`
		Attrs struct {
			BlockID string `json:"blockId"`
		} `json:"attrs"`
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &node) != nil {
		return nil, false, platform.NewError(platform.CodeIntegrityError, false, "视频正文节点不可读")
	}
	if node.Type == "video" && node.Attrs.BlockID == blockID {
		canonical, err := platform.CanonicalJSON(raw)
		return canonical, true, err
	}
	for _, child := range node.Content {
		found, ok, err := FindVideoBlock(child, blockID)
		if err != nil || ok {
			return found, ok, err
		}
	}
	return nil, false, nil
}
