package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
)

type GetBuildInput struct {
	BuildID string `json:"buildId" path:"buildId"`
}
type GetBuildResult = gen.GetBuildResult
type ListBuildsInput struct {
	DocumentID string `json:"documentId,omitempty" query:"documentId"`
	Cursor     string `json:"cursor,omitempty" query:"cursor"`
	Limit      int    `json:"limit" query:"limit"`
}
type ListBuildsResult = gen.ListBuildsResult

type adminRuntimeKey struct{}

func WithAdminSigningKey(ctx context.Context, key platform.SigningKey) context.Context {
	return context.WithValue(ctx, adminRuntimeKey{}, key)
}
func AuthorizeAdmin(op platform.OperationContext) error {
	if op.Actor.Kind != "admin" || op.CallerService != "portal" || !slices.Contains(op.Actor.Grants, "knowledge.manage") {
		return platform.NewError(platform.CodeForbidden, false, "当前账户没有索引管理权限")
	}
	return nil
}
func beginAdminRead(ctx context.Context, op platform.OperationContext) (_ *sql.Tx, caught error) {
	defer try.Return(&caught)
	try.Check(AuthorizeAdmin(op))
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	tx, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "索引管理快照读取失败")
	var site, epoch string
	if err := tx.QueryRowContext(ctx, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&site, &epoch); err != nil {
		tx.Rollback()
		return nil, platform.NewError(platform.CodeIntegrityError, false, "索引存储身份缺失")
	}
	if site != op.Actor.SiteID || epoch != op.DataEpoch {
		tx.Rollback()
		return nil, platform.NewError(platform.CodeStaleResult, false, "索引管理快照身份已改变")
	}
	return tx, nil
}

func GetBuild(ctx context.Context, op platform.OperationContext, input GetBuildInput) (_ GetBuildResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(beginAdminRead(ctx, op))
	defer tx.Rollback()
	record := try.Value(indexer.ReadBuildRecord(ctx, tx, op, input.BuildID))
	return GetBuildResult{Build: record.Build}, nil
}

// ListBuilds 只按 buildId keyset 扫描；游标签名绑定管理主体、代次及过滤条件。
func ListBuilds(ctx context.Context, op platform.OperationContext, input ListBuildsInput) (_ ListBuildsResult, caught error) {
	defer try.Return(&caught)
	if input.Limit == 0 {
		input.Limit = 20
	}
	try.RejectIf(input.Limit < 1 || input.Limit > 100, platform.CodeValidation, false, "索引管理分页数量不合法")
	tx := try.Value(beginAdminRead(ctx, op))
	defer tx.Rollback()
	key, ok := ctx.Value(adminRuntimeKey{}).(platform.SigningKey)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "管理游标签名器未装配")
	binding, _ := platform.CanonicalJSON([]any{op.Actor.SubjectID, op.Actor.SiteID, op.Actor.SessionID, op.Actor.SessionRevision, op.Actor.PermissionRevision, op.DataEpoch, input.DocumentID, input.Limit})

	scope := "knowledge.builds.v1:" + platform.HashBytes(binding)
	position := ""
	if input.Cursor != "" {
		raw := try.Value(serviceauth.VerifyCursor(key, scope, input.Cursor))
		try.RejectIf(json.Unmarshal(raw, &position) != nil || !platform.ValidIdentifier(position), platform.CodeValidation, false, "索引管理游标不合法")
	}
	rows, err := tx.QueryContext(ctx, `SELECT build_id FROM builds WHERE site_id=? AND data_epoch=? AND build_id>? AND (?='' OR document_id=?) ORDER BY build_id LIMIT ?`, op.Actor.SiteID, op.DataEpoch, position, input.DocumentID, input.DocumentID, input.Limit+1)
	try.IO(err, platform.CodeInternal, false, "构建列表读取失败")
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return ListBuildsResult{}, platform.NewError(platform.CodeInternal, false, "构建列表损坏")
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	try.IO(err, platform.CodeInternal, false, "构建列表读取中断")
	result := ListBuildsResult{Builds: make([]gen.IndexBuild, 0)}
	for _, id := range ids[:min(input.Limit, len(ids))] {
		record := try.Value(indexer.ReadBuildRecord(ctx, tx, op, id))
		result.Builds = append(result.Builds, record.Build)
	}
	if len(ids) > input.Limit {
		raw, _ := json.Marshal(ids[input.Limit-1])
		cursor := try.Value(serviceauth.SignCursor(key, scope, raw))
		result.NextCursor = &cursor
	}
	return result, nil
}

type RedactDiagnosticsInput struct {
	BuildID       string `json:"buildId" path:"buildId"`
	IncludeCounts bool   `json:"includeCounts" query:"includeCounts"`
}
type RedactDiagnosticsResult = gen.RedactDiagnosticsResult

// RedactDiagnostics 仅投影固定安全状态、空间身份与计数，不读取源文本或触发模型。
func RedactDiagnostics(ctx context.Context, op platform.OperationContext, input RedactDiagnosticsInput) (_ RedactDiagnosticsResult, caught error) {
	defer try.Return(&caught)
	tx := try.Value(beginAdminRead(ctx, op))
	defer tx.Rollback()
	record := try.Value(indexer.ReadBuildRecord(ctx, tx, op, input.BuildID))
	result := RedactDiagnosticsResult{BuildId: input.BuildID, State: string(record.Build.State), SpaceId: record.Build.Space.SpaceId, Counts: make([]int, 0)}
	if input.IncludeCounts {
		var chunks, terms, vectors int
		try.IO(tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM chunks WHERE build_id=?),(SELECT COUNT(*) FROM vectors WHERE build_id=?),(SELECT COUNT(*) FROM terms WHERE build_id=?)`, input.BuildID, input.BuildID, input.BuildID).Scan(&chunks, &vectors, &terms), platform.CodeInternal, false, "索引诊断计数读取失败")
		result.Counts = []int{chunks, vectors, terms}
	}
	return result, nil
}

type ReadIndexOptionsInput struct{}
type IndexProfileOption struct {
	ProfileID  string              `json:"profileId"`
	Tier       string              `json:"tier"`
	CostClass  string              `json:"costClass"`
	Label      string              `json:"label"`
	ModelID    string              `json:"modelId,omitempty"`
	Space      *gen.EmbeddingSpace `json:"space,omitempty"`
	Usable     bool                `json:"usable"`
	ReasonCode string              `json:"reasonCode,omitempty"`
}
type IndexDocumentOption struct {
	DocumentID         string                   `json:"documentId"`
	Title              string                   `json:"title"`
	Reference          gen.PublishedRevisionRef `json:"reference"`
	VisibilityRevision int                      `json:"visibilityRevision"`
}
type ReadIndexOptionsResult struct {
	BaseLanguage      string                `json:"baseLanguage"`
	ModelsState       string                `json:"modelsState"`
	DocumentsState    string                `json:"documentsState"`
	ModelErrorCode    string                `json:"modelErrorCode,omitempty"`
	DocumentErrorCode string                `json:"documentErrorCode,omitempty"`
	Profiles          []IndexProfileOption  `json:"profiles"`
	Documents         []IndexDocumentOption `json:"documents"`
	TreeRevision      *int                  `json:"treeRevision,omitempty"`
	SiteOverview      string                `json:"siteOverview,omitempty"`
	OverviewUpdatedAt string                `json:"siteOverviewUpdatedAt,omitempty"`
}

// ReadIndexOptions 为现有管理选择框提供真实安全声明，不把跨域故障伪装成空目录。
func ReadIndexOptions(ctx context.Context, op platform.OperationContext, input ReadIndexOptionsInput) (_ ReadIndexOptionsResult, caught error) {
	defer try.Return(&caught)
	try.Check(AuthorizeAdmin(op))
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.BaseLanguage == "", platform.CodeDependencyUnavailable, false, "站点基准语言未装配")
	result := ReadIndexOptionsResult{BaseLanguage: runtime.BaseLanguage, ModelsState: "unavailable", DocumentsState: "unavailable", Profiles: []IndexProfileOption{}, Documents: []IndexDocumentOption{}}
	// 全站概括（每天由层级摘要合成）一起给后台展示；还没生成时不提供。
	_ = runtime.DB.QueryRowContext(ctx, `SELECT overview,updated_at FROM site_overview WHERE site_id=? AND data_epoch=?`, op.Actor.SiteID, op.DataEpoch).Scan(&result.SiteOverview, &result.OverviewUpdatedAt)
	catalog, err := indexer.ReadModelCatalog(ctx, op, runtime)
	if err != nil {
		result.ModelErrorCode = optionErrorCode(err)
	} else {
		result.ModelsState = "ready"
		for _, profile := range catalog.Profiles {
			if profile.Tier != "embedding" && profile.Tier != "rerank" && profile.Tier != "fast" {
				continue
			}
			option := IndexProfileOption{ProfileID: profile.ProfileID, Tier: profile.Tier, CostClass: profile.CostClass, Label: profile.Tier, ReasonCode: platform.CodeNotFound}
			if len(profile.Models) > 0 {
				for _, model := range catalog.Models {
					if model.ModelID != profile.Models[0] {
						continue
					}
					option.ModelID = model.ModelID
					option.Label = model.ModelVersion
					option.Space = model.EmbeddingSpace
					capability := "chat"
					if profile.Tier == "embedding" {
						capability = "embedding"
					}
					if profile.Tier == "rerank" {
						capability = "rerank"
					}
					option.Usable = model.Enabled && slices.Contains(model.Capabilities, capability)
					if profile.Tier == "embedding" {
						option.Usable = option.Usable && model.EmbeddingSpace != nil
					}
					if option.Usable {
						option.ReasonCode = ""
					} else {
						option.ReasonCode = platform.CodeUnsupportedCapability
					}
					if profile.Tier == "embedding" && option.Space != nil {
						switch option.Space.PreprocessingVersion {
						case "none;tiktoken-go@v0.7.0;cl100k_base", "none;tiktoken-go@v0.7.0;o200k_base":
						default:
							option.Usable = false
							option.ReasonCode = platform.CodeUnsupportedSchema
						}
					}
					break
				}
			}
			result.Profiles = append(result.Profiles, option)
		}
	}
	if runtime.Content == nil || runtime.Validators["ContentReadPublicTreeResult"] == nil {
		result.DocumentErrorCode = platform.CodeDependencyUnavailable
		return result, nil
	}
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	raw, err := runtime.Content.ReadPublicTree(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service))
	if err != nil {
		result.DocumentErrorCode = optionErrorCode(err)
		return result, nil
	}
	if err = runtime.Validators["ContentReadPublicTreeResult"](raw); err != nil {
		result.DocumentErrorCode = optionErrorCode(err)
		return result, nil
	}
	var tree struct {
		Nodes []struct {
			DocumentID         string                   `json:"documentId"`
			Title              string                   `json:"title"`
			Reference          gen.PublishedRevisionRef `json:"reference"`
			VisibilityRevision int                      `json:"visibilityRevision"`
		} `json:"nodes"`
		TreeRevision int `json:"treeRevision"`
	}
	if json.Unmarshal(raw, &tree) != nil {
		result.DocumentErrorCode = platform.CodeIntegrityError
		return result, nil
	}
	for _, node := range tree.Nodes {
		if node.Reference.DataEpoch != op.DataEpoch || node.Reference.DocumentId != node.DocumentID {
			result.DocumentErrorCode = platform.CodeStaleResult
			return result, nil
		}
	}
	for _, node := range tree.Nodes {
		result.Documents = append(result.Documents, IndexDocumentOption{node.DocumentID, node.Title, node.Reference, node.VisibilityRevision})
	}
	result.TreeRevision = &tree.TreeRevision
	result.DocumentsState = "ready"
	return result, nil
}
func optionErrorCode(err error) string {
	var failure *platform.Error
	if errors.As(err, &failure) {
		return failure.Code
	}
	return platform.CodeDependencyUnavailable
}
