package siteconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

type ReadSiteConfigInput struct{}

// ReadSiteConfig 只返回已完成初始化且head/COMMITTED/SQL一致的权威文件。
func ReadSiteConfig(ctx context.Context, op platform.OperationContext, input ReadSiteConfigInput) (_ gen.ReadSiteConfigResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigRead(op, false))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	config, err := store.loadCurrentConfig(ctx, op)
	return gen.ReadSiteConfigResult{Config: config}, err
}

// UpdateSiteConfig 将稳定候选材料与原始请求身份持久化后复用文件提交链路。
// 同操作已成功时读原修订，后续更新和维护不会改写原始结果。
func UpdateSiteConfig(ctx context.Context, op platform.OperationContext, input gen.UpdateSiteConfigInput) (_ gen.UpdateSiteConfigResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.settingsMu.Lock()
	defer store.settingsMu.Unlock()
	store.stateMu.RLock()
	localHTTP := store.allowLocalHTTP
	store.stateMu.RUnlock()
	requestHash, err := hashInput(struct {
		Kind  string                    `json:"kind"`
		Input gen.UpdateSiteConfigInput `json:"input"`
	}{"settings", input})
	try.Check(err)
	receipt, err := ResolveConfigOperation(ctx, op, ResolveConfigOperationInput{OperationId: op.OperationID, RequestHash: requestHash})
	try.Check(err)
	if receipt.State == "committed" {
		config, err := store.readConfigOperationResult(ctx, op, requestHash, receipt.ResultRevision)
		return gen.UpdateSiteConfigResult{Config: config}, err
	}
	// 维护白名单只为旧成功回执读取开放；任何候选读取/持久化和
	// PREPARED文件IO之前，新操作与未完成操作先失败关闭。
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.UpdateSiteConfigResult{}, err
	}
	normalized, err := NormalizeBaseURL(NormalizeBaseURLInput{URL: input.PublicBaseURL, AllowLocalHTTP: localHTTP})
	try.Check(err)
	input.PublicBaseURL = normalized.Normalized
	var candidate configCandidate
	if receipt.State == "in_progress" {
		candidate, err = store.readConfigCandidate(ctx, store.db, op.OperationID, "settings")
		if err == nil {
			materialInput := gen.UpdateSiteConfigInput{PublicBaseURL: candidate.Config.PublicBaseURL, TitleTemplate: candidate.Config.TitleTemplate, Description: candidate.Config.Description,
				IndexingEnabled: candidate.Config.IndexingEnabled, ResourceLimits: candidate.Config.ResourceLimits, SecurityPolicy: candidate.Config.SecurityPolicy, ExpectedRevision: candidate.Config.Revision - 1}
			try.RejectIf(materialInput != input, platform.CodeIntegrityError, false, "配置候选材料与原始设置字段不一致")
			if _, err := ValidateSiteConfig(ValidateSiteConfigInput{Config: candidate.Config, AllowLocalHTTP: localHTTP}); err != nil {
				return gen.UpdateSiteConfigResult{}, err
			}
		}
	} else {
		current := try.Value(store.loadCurrentConfig(ctx, op))
		config := current
		try.RejectIf(config.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "配置expectedRevision已变化")
		config.PublicBaseURL, config.TitleTemplate, config.Description = input.PublicBaseURL, input.TitleTemplate, input.Description
		config.IndexingEnabled, config.ResourceLimits, config.SecurityPolicy = input.IndexingEnabled, input.ResourceLimits, input.SecurityPolicy
		config.Revision, config.UpdatedAt = config.Revision+1, time.Now().UTC()
		if _, err := ValidateSiteConfig(ValidateSiteConfigInput{Config: config, AllowLocalHTTP: localHTTP}); err != nil {
			return gen.UpdateSiteConfigResult{}, err
		}
		candidate, err = store.reserveConfigCandidate(ctx, op, "settings", requestHash, config)
	}
	try.Check(err)
	try.RejectIf(candidate.Config.SiteId != op.Actor.SiteID || candidate.Config.Revision != input.ExpectedRevision+1, platform.CodeIntegrityError, false, "配置候选材料与原始请求不一致")
	written, err := WriteConfigRevision(ctx, op, WriteConfigRevisionInput{Config: candidate.Config, RevisionId: candidate.RevisionID})
	try.Check(err)
	committed, err := CommitConfigHead(ctx, op, CommitConfigHeadInput{Object: written.Object, ExpectedRevision: input.ExpectedRevision, RequestHash: requestHash,
		ChangedSections: []string{"identity", "seo", "limits", "security"}})
	try.Check(err)
	return gen.UpdateSiteConfigResult{Config: committed.Config}, nil
}

func authorizeConfigWrite(op platform.OperationContext) error {
	if op.Actor.Kind != "admin" || op.Actor.SessionID == "" || op.Actor.SiteID == "" || op.Actor.SubjectID == "" || (!slices.Contains(op.Actor.Grants, "site.manage") && !slices.Contains(op.Actor.Grants, "superadmin")) {
		return platform.NewError(platform.CodeForbidden, false, "没有管理站点配置的会话权限")
	}
	return nil
}

func authorizeConfigRead(op platform.OperationContext, object bool) error {
	if op.Actor.Kind == "service" {
		allowed := []string{"portal", "public-site", "content", "media", "localization", "identity", "knowledge", "model-gateway", "memory", "qa", "analytics", "traffic-guard", "jobs"}
		if object {
			allowed = []string{"public-site"}
		}
		if slices.Contains(allowed, op.CallerService) {
			return nil
		}
	} else if op.Actor.Kind == "admin" && op.Actor.SessionID != "" && op.Actor.SiteID != "" && op.Actor.SubjectID != "" &&
		(slices.Contains(op.Actor.Grants, "site.read") || slices.Contains(op.Actor.Grants, "superadmin")) {
		return nil
	}
	return platform.NewError(platform.CodeForbidden, false, "没有读取站点配置的权限")
}

func (s *ActiveStore) loadCurrentConfig(ctx context.Context, op platform.OperationContext) (gen.SiteConfig, error) {
	s.configMu.Lock()
	defer s.configMu.Unlock()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return gen.SiteConfig{}, platform.NewError(platform.CodeDependencyUnavailable, true, "打开配置读取事务失败")
	}
	defer tx.Rollback()
	config, _, err := s.readCurrentConfig(ctx, op, tx)
	return config, err
}

// readCurrentConfig 共享读取聚合权威边界；调用方持有configMu及只读事务。
func (s *ActiveStore) readCurrentConfig(ctx context.Context, op platform.OperationContext, tx *sql.Tx) (gen.SiteConfig, configJournalRecord, error) {
	siteID, revision, revisionID, err := s.readConfigWatermark(ctx, op, tx)
	if err != nil {
		return gen.SiteConfig{}, configJournalRecord{}, err
	}
	return s.readConfigAtWatermark(ctx, op, tx, siteID, revision, revisionID)
}

// readConfigAtWatermark 复用同一文件权威边界；调用方已按私有或公开入口核准水位。
func (s *ActiveStore) readConfigAtWatermark(ctx context.Context, op platform.OperationContext, tx *sql.Tx, siteID string, revision gen.Revision, revisionID string) (gen.SiteConfig, configJournalRecord, error) {
	config, record, _, err := s.readIndexedConfig(ctx, tx, revisionID)
	if err != nil {
		var failure *platform.Error
		if errors.As(err, &failure) && failure.Code == platform.CodeNotFound {
			return config, record, platform.NewError(platform.CodeIntegrityError, false, "配置当前水位对应的索引缺失")
		}
		return config, record, err
	}
	if record.SiteID != siteID || record.Object.Version != revision || record.DataEpoch != op.DataEpoch {
		return config, record, platform.NewError(platform.CodeIntegrityError, false, "配置当前索引与水位不一致")
	}
	head, err := readConfigRecord(configHeadPath(s.activeRoot, siteID))
	if err != nil {
		return config, record, err
	}
	left, _ := canonicalConfigJSON(head)
	right, _ := canonicalConfigJSON(record)
	if string(left) != string(right) {
		return config, record, platform.NewError(platform.CodeIntegrityError, false, "配置head与已完成权威水位不一致")
	}
	return config, record, nil
}

func (s *ActiveStore) readConfigWatermark(ctx context.Context, op platform.OperationContext, tx *sql.Tx) (_ string, _ gen.Revision, _ string, caught error) {
	defer try.Return(&caught)
	var epoch string
	var initialized, revision int
	var siteID, revisionID sql.NullString
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT data_epoch,initialized,site_id,config_revision,config_revision_id FROM site_config_state WHERE singleton=1`).Scan(&epoch, &initialized, &siteID, &revision, &revisionID) != nil, platform.CodeIntegrityError, false, "站点配置水位不可读")
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "配置dataEpoch已变化")
	try.RejectIf(initialized != 1, platform.CodeNotFound, false, "站点尚未完成初始化")
	try.RejectIf(!siteID.Valid || !revisionID.Valid || revision < 1, platform.CodeIntegrityError, false, "已初始化配置缺少权威引用")
	try.RejectIf(op.Actor.Kind != "service" && op.Actor.SiteID != siteID.String, platform.CodeForbidden, false, "配置站点与委托主体不一致")
	return siteID.String, revision, revisionID.String, nil
}

func (s *ActiveStore) readConfigOperationResult(ctx context.Context, op platform.OperationContext, requestHash string, revision *gen.Revision) (_ gen.SiteConfig, caught error) {
	defer try.Return(&caught)
	try.RejectIf(revision == nil, platform.CodeIntegrityError, false, "配置成功回执缺少原始修订")
	s.configMu.Lock()
	defer s.configMu.Unlock()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开配置原始结果事务失败")
	defer tx.Rollback()
	siteID, current, _, err := s.readConfigWatermark(ctx, op, tx)
	try.Check(err)
	try.RejectIf(current < *revision, platform.CodeIntegrityError, false, "配置回执超出已完成水位")
	var revisionID string
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT revision_id FROM config_revision_index WHERE site_id=? AND revision=?`, siteID, *revision).Scan(&revisionID) != nil, platform.CodeIntegrityError, false, "配置原始结果权威索引缺失")
	config, record, _, err := s.readIndexedConfig(ctx, tx, revisionID)
	if err != nil {
		return config, err
	}
	if record.OperationID != op.OperationID || record.ActorID != op.Actor.SubjectID || record.RequestHash != requestHash || record.DataEpoch != op.DataEpoch {
		return config, platform.NewError(platform.CodeIntegrityError, false, "配置原始结果与操作回执不一致")
	}
	return config, nil
}

// loadPublicHomeConfig 是独立匿名首页入口，不改变私有readConfigWatermark的站点授权。
// 仅本域ReadPublicHome使用返回的内部配置，HTTP结果由明确公开字段投影构造。
func (s *ActiveStore) loadPublicHomeConfig(ctx context.Context, op platform.OperationContext) (_ gen.SiteConfig, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal" && op.CallerService != "public-site", platform.CodeForbidden, false, "公开首页只允许登记入口读取")
	s.configMu.Lock()
	defer s.configMu.Unlock()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开公开首页读取事务失败")
	defer tx.Rollback()
	var epoch string
	var initialized, revision int
	var siteID, revisionID sql.NullString
	try.RejectIf(tx.QueryRowContext(ctx, `SELECT data_epoch,initialized,site_id,config_revision,config_revision_id FROM site_config_state WHERE singleton=1`).Scan(&epoch, &initialized, &siteID, &revision, &revisionID) != nil, platform.CodeIntegrityError, false, "公开首页水位不可读")
	try.RejectIf(epoch != op.DataEpoch, platform.CodeVersionMismatch, false, "公开首页不属于活动dataEpoch")
	try.RejectIf(initialized != 1, platform.CodeNotFound, false, "站点尚未完成初始化")
	try.RejectIf(!siteID.Valid || !revisionID.Valid || revision < 1, platform.CodeIntegrityError, false, "公开首页缺少正式配置引用")
	config, _, err := s.readConfigAtWatermark(ctx, op, tx, siteID.String, revision, revisionID.String)
	return config, err
}

type NormalizeBaseURLInput struct {
	URL            gen.SafeURL `json:"url"`
	AllowLocalHTTP bool        `json:"allowLocalHTTP"`
}
type NormalizeBaseURLResult struct {
	Normalized gen.SafeURL `json:"normalized"`
}

type ValidateSiteConfigInput struct {
	Config         gen.SiteConfig `json:"config"`
	AllowLocalHTTP bool           `json:"allowLocalHTTP"`
}
type ValidateSiteConfigResult struct {
	Valid bool `json:"valid"`
}

// NormalizeBaseURL 将受信能力传给平台统一URL/IDNA边界，不手造URL解析机制。
func NormalizeBaseURL(input NormalizeBaseURLInput) (NormalizeBaseURLResult, error) {
	normalized, err := lifecycle.NormalizePublicURL(input.URL, input.AllowLocalHTTP)
	if err != nil {
		return NormalizeBaseURLResult{}, err
	}
	return NormalizeBaseURLResult{Normalized: normalized}, nil
}

// ValidateSiteConfig 信任入口或持久IO已经校验的结构，仅检查聚合语义。
func ValidateSiteConfig(input ValidateSiteConfigInput) (_ ValidateSiteConfigResult, caught error) {
	defer try.Return(&caught)
	config := input.Config
	if _, err := NormalizeBaseURL(NormalizeBaseURLInput{URL: config.PublicBaseURL, AllowLocalHTTP: input.AllowLocalHTTP}); err != nil {
		return ValidateSiteConfigResult{}, err
	}
	language := try.Value(ValidateLanguageTag(ValidateLanguageTagInput{Language: config.BaseLanguage}))
	try.RejectIf(language.Canonical != config.BaseLanguage, platform.CodeValidation, false, "配置基准语言必须使用规范tag")
	template := strings.NewReplacer("{title}", "", "{site}", "").Replace(config.TitleTemplate)
	try.RejectIf(strings.ContainsAny(template, "{}"), platform.CodeValidation, false, "标题模板只允许title/site占位符")
	if _, _, err := validateHomeStructure(config.Home); err != nil {
		return ValidateSiteConfigResult{}, err
	}
	ids := map[string]bool{}
	for _, link := range config.Footer.Links {
		try.RejectIf(ids[link.LinkId], platform.CodeValidation, false, "页脚链接ID重复")
		ids[link.LinkId] = true
		try.Check(validateConfigLink(link.Target))
	}
	try.Check(validateConfigWebLink(config.Footer.SourceCodeURL, false))
	if config.Footer.IcpLink != nil {
		try.Check(validateConfigWebLink(*config.Footer.IcpLink, false))
	}
	if config.Banner != nil {
		try.RejectIf(config.Banner.SiteId != config.SiteId, platform.CodeValidation, false, "公告不属于当前站点")
		try.RejectIf(config.Banner.StartsAt != nil && config.Banner.EndsAt != nil && config.Banner.EndsAt.Before(*config.Banner.StartsAt), platform.CodeValidation, false, "公告结束时间早于开始时间")
	}
	return ValidateSiteConfigResult{Valid: true}, nil
}

func validateConfigLink(target gen.LinkTarget) (caught error) {
	defer try.Return(&caught)
	raw, err := target.MarshalJSON()
	try.RejectIf(err != nil, platform.CodeValidation, false, "配置链接无法序列化")
	var link struct {
		Kind string `json:"kind"`
		URL  string `json:"url"`
	}
	try.RejectIf(json.Unmarshal(raw, &link) != nil, platform.CodeValidation, false, "配置链接不合法")
	if link.Kind == "external" {
		return validateConfigWebLink(link.URL, true)
	}
	return nil
}

func validateConfigWebLink(raw string, allowMail bool) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(strings.IndexFunc(raw, unicode.IsControl) >= 0, platform.CodeValidation, false, "配置链接含控制字符")
	parsed, err := url.Parse(raw)
	try.RejectIf(err != nil || parsed.User != nil, platform.CodeValidation, false, "配置链接不合法")
	if parsed.Scheme == "mailto" && allowMail && parsed.Opaque != "" {
		return nil
	}
	try.RejectIf((parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.Opaque != "", platform.CodeValidation, false, "配置链接协议不受支持")
	return nil
}

// ValidateLanguageTagInput 是 ValidateLanguageTag 的严格输入。
// 该类型未出现在 OpenAPI 生成目录中，因为它只被内部纯函数使用；字段
// 与 contracts/types.json 的 ValidateLanguageTagInput 保持一致。
type ValidateLanguageTagInput struct {
	Language string `json:"language"`
}

// ValidateLanguageTagResult 是 ValidateLanguageTag 的规范化结果。
type ValidateLanguageTagResult struct {
	Canonical string `json:"canonical"`
}

// ValidateLanguageTag 按 BCP47 的结构校验语言标签，并规范语言、脚本、
// 区域及扩展子标签的大小写。它不访问模型或翻译供应方，也不把未知
// 子标签静默丢弃。
func ValidateLanguageTag(input ValidateLanguageTagInput) (_ ValidateLanguageTagResult, caught error) {
	defer try.Return(&caught)
	parts := strings.Split(input.Language, "-")
	try.RejectIf(len(input.Language) < 2 || len(input.Language) > 35 || len(parts) == 0, platform.CodeValidation, false, "语言标签格式不合法")

	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		try.RejectIf(part == "" || !isLanguageSubtag(part), platform.CodeValidation, false, "语言标签格式不合法")
		key := strings.ToLower(part)
		if _, exists := seen[key]; exists {
			return ValidateLanguageTagResult{}, platform.NewError(platform.CodeValidation, false, "语言标签含重复子标签")
		}
		seen[key] = struct{}{}
	}

	canonical, ok := canonicalLanguageParts(parts)
	try.RejectIf(!ok || len(strings.Join(canonical, "-")) > 35, platform.CodeValidation, false, "语言标签格式不合法")
	return ValidateLanguageTagResult{Canonical: strings.Join(canonical, "-")}, nil
}

func canonicalLanguageParts(parts []string) ([]string, bool) {
	if len(parts) == 0 || !isAlpha(parts[0], 2, 8) {
		return nil, false
	}
	canonical := []string{strings.ToLower(parts[0])}
	index := 1

	// language 后最多允许三个 extlang 子标签。
	for index < len(parts) && len(canonical) <= 3 && isAlpha(parts[index], 3, 3) {
		canonical = append(canonical, strings.ToLower(parts[index]))
		index++
	}
	if index < len(parts) && isAlpha(parts[index], 4, 4) {
		part := parts[index]
		canonical = append(canonical, strings.ToUpper(part[:1])+strings.ToLower(part[1:]))
		index++
	}
	if index < len(parts) && (isAlpha(parts[index], 2, 2) || isDigits(parts[index], 3, 3)) {
		part := parts[index]
		if isAlpha(part, 2, 2) {
			part = strings.ToUpper(part)
		}
		canonical = append(canonical, part)
		index++
	}

	for index < len(parts) && isVariant(parts[index]) {
		canonical = append(canonical, strings.ToLower(parts[index]))
		index++
	}

	for index < len(parts) && isSingleton(parts[index]) && !strings.EqualFold(parts[index], "x") {
		canonical = append(canonical, strings.ToLower(parts[index]))
		index++
		start := index
		for index < len(parts) && !isSingleton(parts[index]) {
			if !isExtensionSubtag(parts[index]) {
				return nil, false
			}
			canonical = append(canonical, strings.ToLower(parts[index]))
			index++
		}
		if start == index {
			return nil, false
		}
	}

	if index < len(parts) && strings.EqualFold(parts[index], "x") {
		canonical = append(canonical, "x")
		index++
		start := index
		for index < len(parts) {
			if !isExtensionSubtag(parts[index]) {
				return nil, false
			}
			canonical = append(canonical, strings.ToLower(parts[index]))
			index++
		}
		if start == index {
			return nil, false
		}
	}

	return canonical, index == len(parts)
}

func isLanguageSubtag(value string) bool {
	return isAlphaNumeric(value, 1, 8)
}

func isVariant(value string) bool {
	if len(value) >= 5 && len(value) <= 8 {
		return isLanguageSubtag(value)
	}
	return len(value) == 4 && value[0] >= '0' && value[0] <= '9' && isLanguageSubtag(value[1:])
}

func isExtensionSubtag(value string) bool {
	return isAlphaNumeric(value, 2, 8)
}

func isSingleton(value string) bool {
	return len(value) == 1 && isLanguageSubtag(value)
}

func isAlpha(value string, min, max int) bool {
	if len(value) < min || len(value) > max {
		return false
	}
	for i := 0; i < len(value); i++ {
		if !((value[i] >= 'a' && value[i] <= 'z') || (value[i] >= 'A' && value[i] <= 'Z')) {
			return false
		}
	}
	return true
}

func isDigits(value string, min, max int) bool {
	if len(value) < min || len(value) > max {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func isAlphaNumeric(value string, min, max int) bool {
	if len(value) < min || len(value) > max {
		return false
	}
	for i := 0; i < len(value); i++ {
		if !((value[i] >= 'a' && value[i] <= 'z') ||
			(value[i] >= 'A' && value[i] <= 'Z') ||
			(value[i] >= '0' && value[i] <= '9')) {
			return false
		}
	}
	return true
}

// CheckWriteEpochInput 是业务写入前运行状态与数据代次检查的输入。
type CheckWriteEpochInput struct {
	DataEpoch gen.Identifier `json:"dataEpoch"`
}

// CheckWriteEpochResult 是运行状态与数据代次检查结果。
type CheckWriteEpochResult struct {
	Allowed bool `json:"allowed"`
}

// CheckWriteEpoch 在提交业务写入前核对权威运行状态和当前数据代次。
func CheckWriteEpoch(ctx context.Context, op platform.OperationContext, input CheckWriteEpochInput) (_ CheckWriteEpochResult, caught error) {
	defer try.Return(&caught)
	try.Check(checkOperationDeadline(ctx, op))
	store := activeRuntimeStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "运行控制库不可用")
	state := try.Value(store.readState(ctx))
	try.RejectIf(state.Phase != gen.Running || state.Maintenance, platform.CodeLocked, false, "运行状态处于维护阶段")
	try.RejectIf(input.DataEpoch == "" || input.DataEpoch != state.DataEpoch || op.DataEpoch != input.DataEpoch, platform.CodeVersionMismatch, false, "写入dataEpoch已变化")
	active := currentActiveStore()
	try.RejectIf(active == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	return CheckWriteEpochResult{Allowed: true}, nil
}
