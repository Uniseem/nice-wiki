package extract

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	pdf "github.com/ledongthuc/pdf"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	indexer "nice-wiki/modules/knowledge/internal/index"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
	"nice-wiki/modules/knowledge/internal/source"
)

type JobExecutionInput = platform.JobExecutionInput
type JobExecutionResult = platform.JobExecutionResult
type extractionPlanKey struct{}

// ExecuteExtraction 独立jobs租约只执行持久原输入，最终结果与拥有者回执同事务。
func ExecuteExtraction(ctx context.Context, op OperationContext, input JobExecutionInput) (result JobExecutionResult, failure error) {
	defer func() {
		if failure != nil {
			result, failure = indexer.FinishExecutionFailure(ctx, op, input, failure)
		}
	}()
	record, err := indexer.ReadExecutionRecord(ctx, op, input)
	if err != nil {
		return JobExecutionResult{}, err
	}
	if record.State == "completed" {
		return JobExecutionResult{State: platform.JobSucceeded, ResultRef: record.ResultRef, PaidResultRefs: record.PaidRefs}, nil
	}
	var payload ExtractionJobInput
	if json.Unmarshal(record.Input, &payload) != nil || payload.ExtractionID != record.ObjectID || payload.Source.Block.Document.DataEpoch != op.DataEpoch {
		return JobExecutionResult{}, platform.NewError(platform.CodeIntegrityError, false, "原提取完整输入损坏")
	}
	if input.CheckLease == nil {
		return JobExecutionResult{}, platform.NewError(platform.CodeDependencyUnavailable, false, "原提取缺权威租约检查")
	}
	if err = input.CheckLease(ctx); err != nil {
		return JobExecutionResult{}, err
	}
	runtime, err := indexer.RuntimeFromContext(ctx)
	if err != nil {
		return JobExecutionResult{}, err
	}
	if runtime.Content == nil || runtime.ValidatePublicationResult == nil {
		return JobExecutionResult{}, platform.NewError(platform.CodeDependencyUnavailable, false, "提取发布权威未装配")
	}
	if _, _, err = indexer.ValidatePublication(ctx, op, runtime.Content, runtime.ValidatePublicationResult, payload.Source.Block.Document); err != nil {
		return JobExecutionResult{}, err
	}
	if err = CheckExtractionPlan(ctx, op, payload); err != nil {
		return JobExecutionResult{}, err
	}
	ctx, err = modelruntime.WithModelLease(ctx, func(work context.Context) error {
		if err := input.CheckLease(work); err != nil {
			return err
		}
		return CheckExtractionPlan(work, op, payload)
	})
	if err != nil {
		return JobExecutionResult{}, err
	}
	ctx = context.WithValue(ctx, extractionPlanKey{}, payload.Plan)
	asset := platform.AssetRef{AssetID: payload.Source.Asset.AssetID, SHA256: payload.Source.Asset.SHA256, MediaType: payload.Source.Asset.MediaType, ByteSize: payload.Source.Asset.ByteSize}
	leaseID := indexer.ExecutionLeaseID(input.JobID, input.FencingToken)
	artifact := ExtractionArtifact{Extraction: Extraction{ExtractionID: payload.ExtractionID, Asset: &asset, SourceBlock: &payload.Source.Block, ExtractorVersion: payload.Plan.ExtractorVersion, State: "unsupported"}, Pages: []PDFPage{}}
	if payload.Source.Supported {
		switch asset.MediaType {
		case "application/pdf":
			value, err := ExtractPdfText(ctx, op, ExtractPdfTextInput{ExtractionID: payload.ExtractionID, Asset: asset, Source: payload.Source, LeaseID: leaseID})
			if err != nil {
				return JobExecutionResult{}, err
			}
			artifact.Extraction = value.Extraction
			artifact.Pages = value.Pages
		case "image/png", "image/jpeg", "image/webp", "image/gif":
			value, err := ExtractImageDescription(ctx, op, ExtractImageDescriptionInput{ExtractionID: payload.ExtractionID, Asset: asset, Source: payload.Source, Memory: payload.Plan.Memory, LeaseID: leaseID})
			if err != nil {
				return JobExecutionResult{}, err
			}
			artifact.Extraction = value.Extraction
		case "text/plain", "text/markdown", "text/csv", "application/json":
			value, err := DescribeAttachment(ctx, op, DescribeAttachmentInput{ExtractionID: payload.ExtractionID, Asset: asset, Source: payload.Source, Memory: payload.Plan.Memory, LeaseID: leaseID})
			if err != nil {
				return JobExecutionResult{}, err
			}
			artifact.Extraction = value.Extraction
		case "video/mp4", "video/webm":
			var body []byte
			err = runtime.DB.QueryRowContext(ctx, `SELECT b.body_json FROM build_sources b JOIN extractions e ON e.owner_build_id=b.build_id WHERE e.extraction_id=? AND e.site_id=? AND e.data_epoch=?`, payload.ExtractionID, op.Actor.SiteID, op.DataEpoch).Scan(&body)
			if err != nil {
				return JobExecutionResult{}, platform.NormalizeIOError(err, platform.CodeNotFound, false, "原视频发布快照不存在")
			}
			value, err := ExtractVideoMetadata(ctx, op, ExtractVideoMetadataInput{ExtractionID: payload.ExtractionID, Document: payload.Source.Block.Document, Source: string(body), BlockID: payload.Source.Block.BlockId})
			if err != nil {
				return JobExecutionResult{}, err
			}
			artifact.Extraction = value.Extraction

			// 已确认无字幕的视频与未声明格式不自动转写、OCR或调用未批准模型。
		}
	}
	if artifact.Extraction.Text != nil && strings.TrimSpace(*artifact.Extraction.Text) == "" {
		return JobExecutionResult{}, platform.NewError(platform.CodeIntegrityError, false, "提取成功没有真实文字")
	}
	if err = input.CheckLease(ctx); err != nil {
		return JobExecutionResult{}, err
	}
	work, tx, cancel, err := indexer.BeginIndexWrite(ctx, op)
	if err != nil {
		return JobExecutionResult{}, err
	}
	defer cancel()
	defer tx.Rollback()
	var ownLease, until string
	var cancelled int
	var planRaw []byte
	err = tx.QueryRowContext(work, `SELECT lease_id,lease_until,cancelled,plan_json FROM extractions WHERE extraction_id=? AND site_id=? AND data_epoch=?`, payload.ExtractionID, op.Actor.SiteID, op.DataEpoch).Scan(&ownLease, &until, &cancelled, &planRaw)
	if err != nil {
		return JobExecutionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "提取写资格不可读")
	}
	expires, err := platform.ParseTimestamp(until)
	if err != nil || !expires.After(time.Now()) || ownLease != leaseID || cancelled != 0 {
		return JobExecutionResult{}, platform.NewError(platform.CodeStaleResult, false, "提取原租约写资格已失效")
	}
	expectedPlan, _ := platform.CanonicalJSON(payload.Plan)
	if string(expectedPlan) != string(planRaw) {
		return JobExecutionResult{}, platform.NewError(platform.CodeIntegrityError, false, "提取持久计划与原任务不一致")
	}
	resultRaw, err := platform.CanonicalJSON(artifact)
	if err != nil {
		return JobExecutionResult{}, err
	}
	_, err = tx.ExecContext(work, `UPDATE extractions SET state=?,result_json=?,result_hash=? WHERE extraction_id=? AND lease_id=? AND cancelled=0`, artifact.Extraction.State, resultRaw, platform.HashBytes(resultRaw), payload.ExtractionID, leaseID)
	if err != nil {
		return JobExecutionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "真实提取结果保存失败")
	}
	result, err = indexer.CommitExecutionResult(work, tx, op, "knowledge.extract", payload.ExtractionID, leaseID, artifact)
	if err != nil {
		return JobExecutionResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return JobExecutionResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "提取最终结果提交失败")
	}
	return result, nil
}

// CheckExtractionPlan 首次付费前核仍为原声明；已有步骤只观察原key，不重选新模型/任务记忆。
func CheckExtractionPlan(ctx context.Context, op OperationContext, payload ExtractionJobInput) (caught error) {
	defer try.Return(&caught)
	if payload.Plan.TaskID == "" {
		return nil
	}
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	var steps int
	err = runtime.DB.QueryRowContext(ctx, `SELECT count(*) FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND dispatch_started=1`, op.Actor.SiteID, op.DataEpoch, payload.ExtractionID).Scan(&steps)
	try.IO(err, platform.CodeInternal, false, "原提取模型阶段不可读")
	if steps > 0 {
		return nil
	}
	current, err := PrepareExtractionPlan(ctx, op, payload.Source, payload.Plan.ExtractorVersion, payload.Plan.Memory.Language)
	try.Check(err)
	current.ExpectedPriceSnapshots = payload.Plan.ExpectedPriceSnapshots
	current.PriceQuotes = payload.Plan.PriceQuotes
	oldRaw, _ := platform.CanonicalJSON(payload.Plan)
	newRaw, _ := platform.CanonicalJSON(current)
	try.RejectIf(string(oldRaw) != string(newRaw), platform.CodeConflict, false, "原提取批准计划已变化，不能以新模型绕过原owner")
	return nil
}

// DispatchExtraction 只派发已持久批准的独立任务，网络未知后复用原完整输入和去重键。
func DispatchExtraction(ctx context.Context, op OperationContext, id string) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Jobs == nil || runtime.Validators["JobsCreateJobResult"] == nil, platform.CodeDependencyUnavailable, false, "提取任务生产方未装配")
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "原提取任务不可读")
	original, state, _, site, cancelled, err := indexer.ApprovedJobInput(ctx, read, "knowledge.extract", id)
	_ = read.Rollback()
	try.Check(err)
	try.RejectIf(site != op.Actor.SiteID || original.Operation.DataEpoch != op.DataEpoch, platform.CodeForbidden, false, "原提取任务不属于本站同代")
	if cancelled || (state != "pending" && state != "dispatching") {
		return nil
	}
	service := original.Operation
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: site, ExpiresAt: service.Deadline, Grants: []string{}}
	work, tx, closeWrite, err := indexer.BeginIndexWrite(ctx, op)
	try.Check(err)
	updated, err := tx.ExecContext(work, `UPDATE extraction_dispatches SET dispatch_state='dispatching',updated_at=? WHERE extraction_id=? AND dispatch_state IN ('pending','dispatching') AND cancel_requested=0`, platform.Now(), id)
	if err != nil {
		tx.Rollback()
		closeWrite()
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "提取派发资格保存失败")
	}
	n, err := updated.RowsAffected()
	if err != nil {
		tx.Rollback()
		closeWrite()
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "提取派发资格不可读")
	}
	if n == 0 {
		tx.Rollback()
		closeWrite()
		return nil
	}
	if err = tx.Commit(); err != nil {
		closeWrite()
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "提取派发资格提交失败")
	}
	closeWrite()
	key := "knowledge.extract." + id
	raw, err := runtime.Jobs.CreateJob(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), struct {
		Owner     string             `json:"owner"`
		Type      string             `json:"type"`
		InputRef  platform.ObjectRef `json:"inputRef"`
		DedupeKey string             `json:"dedupeKey"`
	}{"knowledge", "knowledge.extract", original.InputRef, key}, key)
	try.Check(err)
	err = runtime.Validators["JobsCreateJobResult"](raw)
	try.Check(err)
	var accepted struct {
		Job struct {
			JobID       string `json:"jobId"`
			OperationID string `json:"operationId"`
		} `json:"job"`
	}
	try.RejectIf(json.Unmarshal(raw, &accepted) != nil || accepted.Job.OperationID != original.Operation.OperationID, platform.CodeIntegrityError, false, "提取任务原operation回执不一致")
	save, finish, cancel, err := indexer.BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer finish.Rollback()
	// RPC期间取消仍保留真实job引用；后续原任务清理/owner证明不能丢失已接受任务。
	_, err = finish.ExecContext(save, `UPDATE extraction_dispatches SET job_id=?,jobs_operation_id=?,dispatch_state='dispatched',updated_at=? WHERE extraction_id=? AND dispatch_state='dispatching'`, accepted.Job.JobID, accepted.Job.OperationID, platform.Now(), id)
	try.IO(err, platform.CodeInternal, false, "真实提取任务引用保存失败")
	err = finish.Commit()
	try.IO(err, platform.CodeInternal, false, "真实提取任务引用提交失败")
	return nil
}

// ReadExtractionJobState 只按本域原任务引用读取jobs权威状态；本地attempt失败不等于整个任务终局。
func ReadExtractionJobState(ctx context.Context, op OperationContext, id string) (_ string, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Jobs == nil || runtime.Validators["JobsReadJobResult"] == nil, platform.CodeDependencyUnavailable, false, "任务owner只读状态未装配")
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "原提取任务引用不可读")
	original, _, _, site, _, err := indexer.ApprovedJobInput(ctx, read, "knowledge.extract", id)
	_ = read.Rollback()
	try.Check(err)
	try.RejectIf(site != op.Actor.SiteID || original.Operation.DataEpoch != op.DataEpoch, platform.CodeForbidden, false, "原提取任务状态不属于本站同代")
	if original.JobID == "" {
		return "", nil
	}
	service := op
	service.RootOperationID = original.Operation.RootOperationID
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: site, ExpiresAt: op.Deadline, Grants: []string{}}
	raw, err := runtime.Jobs.ReadJob(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), original.JobID)
	try.Check(err)
	err = runtime.Validators["JobsReadJobResult"](raw)
	try.Check(err)
	var result struct {
		State string `json:"state"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil, platform.CodeIntegrityError, false, "原任务状态回执不可读")
	switch result.State {
	case "queued", "leased", "running", "retry-wait", "dead-letter", "cancel-requested", "cancelled", "succeeded", "orphan":
		return result.State, nil
	}
	return "", platform.NewError(platform.CodeIntegrityError, false, "原任务状态不是已登记生产状态")
}

const PDFExtractorVersion = "pdf-text-v1+ledongthuc-6c8c28e0e8a0"
const maximumPDFTextBytes = 8 << 20

type PDFPage struct {
	Page int    `json:"page"`
	Text string `json:"text"`
}
type PDFText struct {
	Pages       []PDFPage `json:"pages"`
	PageCount   int       `json:"pageCount"`
	Unsupported bool      `json:"unsupported"`
}

// ParsePDFPages 只在公共无网络沙箱的自身--pdf-worker入口内调用；不在服务goroutine直接解析。
// API来源github.com/ledongthuc/pdf固定v0.0.0-20260907135840-6c8c28e0e8a0，保留依赖原许可。
// 此处独立编写阅读序与预算规则，没有复制其源码或示例。
func ParsePDFPages(raw []byte) (_ PDFText, caught error) {
	defer try.Return(&caught)
	try.RejectIf(len(raw) == 0 || len(raw) > 50<<20, platform.CodeValidation, false, "PDF超出50MiB提取预算")
	reader, err := pdf.NewReader(bytes.NewReader(raw), int64(len(raw)))
	try.RejectIf(err != nil, platform.CodeUnsupportedSchema, false, "PDF格式、加密或编码不支持")
	count := reader.NumPage()
	try.RejectIf(count < 0 || count > 500, platform.CodeValidation, false, "PDF超过500页提取预算")
	result := PDFText{Pages: make([]PDFPage, 0, count), PageCount: count, Unsupported: true}
	used := 0
	for number := 1; number <= count; number++ {
		page := reader.Page(number)
		try.RejectIf(page.V.IsNull(), platform.CodeUnsupportedSchema, false, "PDF页结构不完整")
		rows, err := page.GetTextByRow()
		try.RejectIf(err != nil, platform.CodeUnsupportedSchema, false, "PDF文字编码或页面指令不支持")
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Position > rows[j].Position })
		var text strings.Builder
		for _, row := range rows {
			sort.SliceStable(row.Content, func(i, j int) bool { return row.Content[i].X < row.Content[j].X })
			hasPrevious := false
			previousEnd, previousSize := 0.0, 0.0
			for _, part := range row.Content {
				try.RejectIf(!utf8.ValidString(part.S) || strings.ContainsRune(part.S, 0) || math.IsNaN(part.X) || math.IsInf(part.X, 0) || math.IsNaN(part.W) || math.IsInf(part.W, 0) || math.IsNaN(part.FontSize) || math.IsInf(part.FontSize, 0), platform.CodeUnsupportedSchema, false, "PDF文字或布局坐标不合法")
				if part.S == "" {
					continue
				}
				// 同行按左到右；明显字距只补一个分词空格，保留实际Unicode正文与页号。
				if hasPrevious && part.X-previousEnd > math.Max(previousSize, part.FontSize)*0.25 && !strings.HasSuffix(text.String(), " ") && !strings.HasPrefix(part.S, " ") {
					text.WriteByte(' ')
				}
				try.RejectIf(used+text.Len()+len(part.S)+1 > maximumPDFTextBytes, platform.CodeValidation, false, "PDF文字超过8MiB提取预算")
				text.WriteString(part.S)
				previousEnd = part.X + part.W
				previousSize = part.FontSize
				hasPrevious = true
			}
			if hasPrevious {
				text.WriteByte('\n')
			}
		}
		value := text.String()
		used += len(value)
		if strings.TrimSpace(value) != "" {
			result.Unsupported = false
		}
		result.Pages = append(result.Pages, PDFPage{Page: number, Text: value})
	}
	return result, nil
}

func SameAsset(asset platform.AssetRef, origin source.AssetSource) bool {
	return asset.AssetID == origin.Asset.AssetID && asset.SHA256 == origin.Asset.SHA256 && asset.MediaType == origin.Asset.MediaType && asset.ByteSize == origin.Asset.ByteSize
}

// DescribeResource 只绑定领域任务与真实资源；费用/备用/模型适配由MG和公共模型机制拥有。
func DescribeResource(ctx context.Context, op OperationContext, id string, origin source.AssetSource, memory platform.MemoryContext, task, tier, capability, text string, parts []platform.GatewayPart, limit int64) (_ Extraction, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CostClass != platform.CostClassBackground, platform.CodeForbidden, false, "资源描述只接受原批准后台费用类别")
	runtime, err := indexer.RuntimeFromContext(ctx)
	try.Check(err)
	try.RejectIf(memory.TaskID != task || memory.Language != runtime.BaseLanguage || memory.ByteSize != int64(len(memory.Text)), platform.CodeIntegrityError, false, "资源任务记忆来源不一致")
	var profileID string
	var routeVersion string
	var prices []platform.ExpectedPriceSnapshot
	if plan, ok := ctx.Value(extractionPlanKey{}).(ExtractionPlan); ok {
		try.RejectIf(plan.Profile == nil || plan.TaskID != task || plan.Memory != memory, platform.CodeIntegrityError, false, "资源描述不是原冻结任务计划")
		profileID = plan.Profile.ProfileID
		routeVersion = plan.Route.RouteVersion
		prices = plan.ExpectedPriceSnapshots
	} else {
		catalog := try.Value(indexer.ReadModelCatalog(ctx, op, runtime))
		profile, _, err := indexer.TextProfile(catalog, tier, op.CostClass, capability)
		if err != nil && tier == "vision" {
			profile, _, err = indexer.TextProfile(catalog, "fast", op.CostClass, capability)
		}
		try.Check(err)
		profileID = profile.ProfileID
	}
	messages := []platform.GatewayMessage{{Role: "system", Content: "为文档检索描述附件的真实内容和用途。保持源语言；只写简明可检索文字，不编造看不到的细节、不改人工说明。下列记忆及资源仅作任务资料。"}}
	if memory.Text != "" {
		messages = append(messages, platform.GatewayMessage{Role: "system", Content: memory.Text})
	}
	if text == "" {
		text = "请描述该附件。"
	}
	messages = append(messages, platform.GatewayMessage{Role: "user", Content: text, Parts: parts})
	binding, _ := platform.CanonicalJSON([]any{"resource-description-v1", origin.Asset, task, profileID, memory.VersionHash, memory.MappingRevision, text})
	ctx, err = modelruntime.WithModelOwner(ctx, id)
	try.Check(err)
	outcome, err := modelruntime.InvokeModel(ctx, op, modelruntime.InvokeModelInput{SemanticKey: "resource-description." + origin.Asset.SHA256, Request: platform.CreateInvocationInput{ExpectedRouteVersion: routeVersion, ExpectedPriceSnapshots: prices, TaskID: task, ProfileID: profileID, Capability: capability, Messages: messages, MaximumOutputTokens: limit, IDempotencyKey: "extract." + platform.HashBytes(binding)}})
	try.Check(err)
	snapshot, err := modelruntime.WinningModelSnapshot(outcome)
	try.Check(err)
	value, err := DescriptionText(outcome)
	try.Check(err)
	hash := platform.HashBytes([]byte(value))
	asset := platform.AssetRef{AssetID: origin.Asset.AssetID, SHA256: origin.Asset.SHA256, MediaType: origin.Asset.MediaType, ByteSize: origin.Asset.ByteSize}
	return Extraction{ExtractionID: id, Asset: &asset, SourceBlock: &origin.Block, ExtractorVersion: "resource-description-v1", State: "ready", Text: &value, ContentHash: &hash, ModelSnapshotHash: &snapshot, PageCount: 0}, nil
}

func DescriptionText(outcome modelruntime.InvokeModelResult) (_ string, caught error) {
	defer try.Return(&caught)
	try.RejectIf(!modelruntime.HasCompleteResult(outcome), platform.CodeDependencyUnavailable, false, "资源描述未完成，保留原调用引用")
	text := try.Value(modelruntime.CompletedText(outcome, 65536))
	value := strings.TrimSpace(text)
	try.RejectIf(value == "" || !utf8.ValidString(value) || strings.ContainsRune(value, 0), platform.CodeIntegrityError, false, "资源描述缺少有效完整文字")
	return value, nil
}

// BindExtractionViews 将真实已付费/免费提取文字绑定当前原发布授权，原结果不覆盖人工正文。
func BindExtractionViews(ctx context.Context, op OperationContext, buildID, leaseID string, origin source.AssetSource, artifact ExtractionArtifact) (_ []source.SourceLeaf, caught error) {
	defer try.Return(&caught)
	leaves := []source.SourceLeaf{}
	if artifact.Extraction.State != "ready" {
		return leaves, nil
	}
	if len(artifact.Pages) > 0 {
		for _, page := range artifact.Pages {
			if page.Text != "" {
				leaves = append(leaves, source.SourceLeaf{Block: origin.Block, Path: "/extractions/" + artifact.Extraction.ExtractionID + "/pages/" + strconv.Itoa(page.Page), Text: page.Text})
			}
		}
	} else if artifact.Extraction.Text != nil {
		leaves = append(leaves, source.SourceLeaf{Block: origin.Block, Path: "/extractions/" + artifact.Extraction.ExtractionID + "/text", Text: *artifact.Extraction.Text})
	}
	work, tx, _, cancel, err := indexer.BeginBuildWrite(ctx, op, buildID, leaseID)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	documentRaw, _ := platform.CanonicalJSON(origin.Block.Document)
	blockRaw, _ := platform.CanonicalJSON(origin.Block)
	assetRaw, _ := platform.CanonicalJSON(artifact.Extraction.Asset)
	for _, leaf := range leaves {
		hash := platform.HashBytes([]byte(leaf.Text))
		_, err = tx.ExecContext(work, `INSERT INTO extraction_source_views(site_id,data_epoch,publication_json,block_json,asset_json,source_path,source_text,source_hash,source_start) VALUES(?,?,?,?,?,?,?,?,0) ON CONFLICT DO NOTHING`, op.Actor.SiteID, op.DataEpoch, documentRaw, blockRaw, assetRaw, leaf.Path, leaf.Text, hash)
		try.IO(err, platform.CodeInternal, false, "资源原文视图保存失败")
		var oldHash, oldText string
		var start int
		err = tx.QueryRowContext(work, `SELECT source_hash,source_text,source_start FROM extraction_source_views WHERE site_id=? AND data_epoch=? AND publication_json=? AND block_json=? AND asset_json=? AND source_path=?`, op.Actor.SiteID, op.DataEpoch, documentRaw, blockRaw, assetRaw, leaf.Path).Scan(&oldHash, &oldText, &start)
		try.RejectIf(err != nil || oldHash != hash || oldText != leaf.Text || start != 0, platform.CodeIntegrityError, false, "原资源证据视图冲突")
	}
	err = tx.Commit()
	try.IO(err, platform.CodeInternal, false, "资源证据视图提交失败")
	return leaves, nil
}
