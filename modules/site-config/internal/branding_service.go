package siteconfig

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

var themeColorPattern = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

type brandingRequest struct {
	Kind  string                  `json:"kind"`
	Input gen.UpdateBrandingInput `json:"input"`
}

type brandingAssetUse struct {
	ReferenceID string
	Asset       gen.AssetVersionRef
	Kind        string
	Animated    *bool
}

// brandingReferenceMaterial 复用首页引用结构；空切片仍参与 digest，以便媒体签发空 pin。
func brandingReferenceMaterial(config gen.SiteConfig, revisionID string) ([]homeResourceReference, string, error) {
	sourceID := referenceSourceObjectID("branding", config.SiteId)
	uses := []struct {
		id    string
		asset *gen.AssetVersionRef
	}{
		{"branding.logo", config.Logo},
		{"branding.favicon", config.Favicon},
		{"branding.share", config.DefaultShareImage},
	}
	references := make([]homeResourceReference, 0)
	for _, use := range uses {
		if use.asset == nil {
			continue
		}
		references = append(references, homeResourceReference{SourceService: "site-config", SourceObjectID: sourceID,
			SourceRevisionID: revisionID, SourceVersion: config.Revision, ReferenceID: use.id, Asset: *use.asset, Kind: "pending_pin"})
	}
	sort.Slice(references, func(i, j int) bool {
		left, right := references[i], references[j]
		if left.ReferenceID != right.ReferenceID {
			return left.ReferenceID < right.ReferenceID
		}
		if left.Asset.AssetId != right.Asset.AssetId {
			return left.Asset.AssetId < right.Asset.AssetId
		}
		if left.Asset.Version != right.Asset.Version {
			return left.Asset.Version < right.Asset.Version
		}
		return left.Asset.Sha256 < right.Asset.Sha256
	})
	raw, err := platform.CanonicalJSON(references)
	if err != nil {
		return nil, "", err
	}
	return references, platform.HashBytes(raw), nil
}

func brandingAssets(config gen.SiteConfig) []brandingAssetUse {
	uses := make([]brandingAssetUse, 0)
	if config.Logo != nil {
		uses = append(uses, brandingAssetUse{ReferenceID: "branding.logo", Asset: *config.Logo, Kind: "image"})
	}
	if config.Favicon != nil {
		uses = append(uses, brandingAssetUse{ReferenceID: "branding.favicon", Asset: *config.Favicon, Kind: "image"})
	}
	if config.DefaultShareImage != nil {
		uses = append(uses, brandingAssetUse{ReferenceID: "branding.share", Asset: *config.DefaultShareImage, Kind: "image"})
	}
	return uses
}

func validateBrandingInput(input gen.UpdateBrandingInput) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(len([]rune(input.Name)) < 1 || len([]rune(input.Name)) > 120 || strings.IndexFunc(input.Name, unicode.IsControl) >= 0 || !themeColorPattern.MatchString(input.ThemeColor), platform.CodeValidation, false, "站名或主题色格式不合法")
	for _, asset := range []*gen.AssetVersionRef{input.Logo, input.Favicon, input.DefaultShareImage} {
		try.RejectIf(asset != nil && !strings.HasPrefix(asset.MediaType, "image/"), platform.CodeValidation, false, "品牌资源必须是图片")
	}
	return nil
}

func validateBrandingAssets(ctx context.Context, op platform.OperationContext, siteID string, config gen.SiteConfig) error {
	return validateMediaAssets(ctx, op, siteID, brandingAssets(config))
}

func validateMediaAssets(ctx context.Context, op platform.OperationContext, siteID string, uses []brandingAssetUse) error {
	missing := make([]string, 0)
	for _, use := range uses {
		err := readReadyMediaAsset(ctx, op, siteID, use)
		if err == nil {
			continue
		}
		var failure *platform.Error
		if errors.As(err, &failure) && (failure.Code == platform.CodeValidation || failure.Code == platform.CodeNotFound) {
			missing = append(missing, use.ReferenceID)
			continue
		}
		return err
	}
	if len(missing) > 0 {
		return platform.NewError(platform.CodeValidation, false, "资源引用缺失或未就绪：%s", strings.Join(missing, "、"))
	}
	return nil
}

func readReadyMediaAsset(ctx context.Context, op platform.OperationContext, siteID string, use brandingAssetUse) (caught error) {
	defer try.Return(&caught)
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	client := store.homeDependencies().Media
	try.RejectIf(client == nil, platform.CodeDependencyUnavailable, true, "媒体资源客户端未装配")
	remoteCtx, _ := homeServiceContext(ctx, op, siteID)
	raw, err := client.ReadAsset(remoteCtx, use.Asset.AssetId, url.Values{"version": []string{strconv.Itoa(use.Asset.Version)}})
	if err != nil {
		var failure *platform.Error
		try.RejectIf(errors.As(err, &failure) && failure.Code == platform.CodeNotFound, platform.CodeValidation, false, "资源不存在或版本不符")
		return err
	}
	var response struct {
		Asset struct {
			Ref      gen.AssetVersionRef `json:"ref"`
			SiteID   string              `json:"siteId"`
			Kind     string              `json:"kind"`
			State    string              `json:"state"`
			Animated bool                `json:"animated"`
		} `json:"asset"`
	}
	try.RejectIf(json.Unmarshal(raw, &response) != nil, platform.CodeIntegrityError, false, "媒体资源响应损坏")
	asset := response.Asset
	try.RejectIf(asset.SiteID != siteID || asset.Ref != use.Asset || asset.State != "ready" || asset.Kind != use.Kind, platform.CodeValidation, false, "资源不属于本站、版本不符或尚未ready")
	try.RejectIf(use.Animated != nil && asset.Animated != *use.Animated, platform.CodeValidation, false, "资源动图声明与权威不符")
	return nil
}

func brandingInputMatches(config gen.SiteConfig, input gen.UpdateBrandingInput) bool {
	return config.Revision == input.ExpectedRevision+1 && config.Name == input.Name && config.ThemeColor == input.ThemeColor &&
		sameAssetRef(config.Logo, input.Logo) && sameAssetRef(config.Favicon, input.Favicon) && sameAssetRef(config.DefaultShareImage, input.DefaultShareImage)
}

// UpdateBranding 把品牌资源接到既有 settings 提交链和首页 pin 决定表。
func UpdateBranding(ctx context.Context, op platform.OperationContext, input gen.UpdateBrandingInput) (_ gen.UpdateBrandingResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.settingsMu.Lock()
	defer store.settingsMu.Unlock()
	requestRaw, err := platform.CanonicalJSON(brandingRequest{Kind: "branding", Input: input})
	try.Check(err)
	requestHash := platform.HashBytes(requestRaw)
	receipt, err := ResolveConfigOperation(ctx, op, ResolveConfigOperationInput{OperationId: op.OperationID, RequestHash: requestHash})
	try.Check(err)
	if receipt.State == "committed" {
		config, err := store.readConfigOperationResult(ctx, op, requestHash, receipt.ResultRevision)
		return gen.UpdateBrandingResult{Config: config}, err
	}
	if receipt.State == "in_progress" {
		intent := try.Value(store.readHomeReferenceIntent(ctx, store.db, op.OperationID))
		store.configMu.Lock()
		decided, decisionErr := store.committedHomeReference(ctx, intent)
		store.configMu.Unlock()
		try.Check(decisionErr)
		if decided {
			if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
				return gen.UpdateBrandingResult{}, err
			}
			record := try.Value(readConfigRecord(configRecordPath(store.activeRoot, intent.SourceRevisionID, "COMMITTED")))
			completed, err := CommitConfigHead(ctx, op, CommitConfigHeadInput{Object: record.Object, ExpectedRevision: record.ExpectedRevision, RequestHash: requestHash, ChangedSections: record.ChangedSections})
			return gen.UpdateBrandingResult{Config: completed.Config}, err
		}
		if intent.Decision == "aborted" || intent.Decision == "rejected" {
			return gen.UpdateBrandingResult{}, homeTerminatedError(intent)
		}
	}
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.UpdateBrandingResult{}, err
	}
	try.Check(validateBrandingInput(input))
	var candidate configCandidate
	if receipt.State == "in_progress" {
		candidate, err = store.readConfigCandidate(ctx, store.db, op.OperationID, "branding")
		if err == nil && !brandingInputMatches(candidate.Config, input) {
			err = platform.NewError(platform.CodeIntegrityError, false, "品牌候选与原始请求不一致")
		}
	} else {
		current := try.Value(store.loadCurrentConfig(ctx, op))
		try.RejectIf(current.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "配置expectedRevision已变化")
		config := current
		config.Name, config.Logo, config.Favicon, config.ThemeColor, config.DefaultShareImage = input.Name, input.Logo, input.Favicon, input.ThemeColor, input.DefaultShareImage
		config.Revision, config.UpdatedAt = current.Revision+1, time.Now().UTC()
		candidate = configCandidate{Config: config}
	}
	try.Check(err)
	try.Check(validateBrandingAssets(ctx, op, candidate.Config.SiteId, candidate.Config))
	if receipt.State != "in_progress" {
		candidate, err = store.reserveConfigCandidate(ctx, op, "branding", requestHash, candidate.Config)
		try.Check(err)
	}
	intent, err := store.readHomeReferenceIntent(ctx, store.db, op.OperationID)
	try.Check(err)
	intent, err = store.acquireHomePin(ctx, op, intent)
	if err != nil {
		return gen.UpdateBrandingResult{}, store.finishHomeFailure(ctx, op, err)
	}
	written, err := WriteConfigRevision(ctx, op, WriteConfigRevisionInput{Config: candidate.Config, RevisionId: candidate.RevisionID})
	if err != nil {
		return gen.UpdateBrandingResult{}, store.finishHomeFailure(ctx, op, err)
	}
	committed, err := CommitConfigHead(ctx, op, CommitConfigHeadInput{Object: written.Object, ExpectedRevision: input.ExpectedRevision, RequestHash: requestHash, ChangedSections: []string{"branding"}})
	if err != nil {
		return gen.UpdateBrandingResult{}, store.finishHomeFailure(ctx, op, err)
	}
	return gen.UpdateBrandingResult{Config: committed.Config}, nil
}

type bannerRequest struct {
	Kind  string                `json:"kind"`
	Input gen.UpdateBannerInput `json:"input"`
}

// UpdateBanner 写入不可变公告正文后，把横幅指针放进同一条 settings 提交。
func UpdateBanner(ctx context.Context, op platform.OperationContext, input gen.UpdateBannerInput) (_ gen.UpdateBannerResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.settingsMu.Lock()
	defer store.settingsMu.Unlock()
	validated, err := ValidateAnnouncementBody(ValidateAnnouncementBodyInput{Body: input.Body})
	try.Check(err)
	try.Check(validateBannerWindow(input))
	requestRaw, err := platform.CanonicalJSON(bannerRequest{Kind: "banner", Input: input})
	try.Check(err)
	requestHash := platform.HashBytes(requestRaw)
	receipt, err := ResolveConfigOperation(ctx, op, ResolveConfigOperationInput{OperationId: op.OperationID, RequestHash: requestHash})
	try.Check(err)
	if receipt.State == "committed" {
		config, err := store.readConfigOperationResult(ctx, op, requestHash, receipt.ResultRevision)
		return gen.UpdateBannerResult{Config: config}, err
	}
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.UpdateBannerResult{}, err
	}
	var candidate configCandidate
	var current gen.SiteConfig
	if receipt.State == "in_progress" {
		candidate, err = store.readConfigCandidate(ctx, store.db, op.OperationID, "banner")
		if err == nil && !bannerCandidateMatches(candidate.Config, input, validated.Hash) {
			err = platform.NewError(platform.CodeIntegrityError, false, "公告候选与原始请求不一致")
		}
	} else {
		current, err = store.loadCurrentConfig(ctx, op)
		try.Check(err)
		try.RejectIf(current.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "配置expectedRevision已变化")
		announcementID, visibility := try.Pair(bannerIdentity(current, input, validated.Hash))
		config := try.Value(bannerFromInput(current, input, announcementID, gen.Identifier(platform.NewIdentifier()), visibility, time.Now().UTC(), validated.Hash))
		candidate, err = store.reserveConfigCandidate(ctx, op, "banner", requestHash, config)
	}
	try.Check(err)
	try.RejectIf(candidate.Config.Banner == nil, platform.CodeIntegrityError, false, "公告候选缺少横幅")
	writtenBody, err := WriteAnnouncementRevision(ctx, op, WriteAnnouncementRevisionInput{
		AnnouncementId: candidate.Config.Banner.AnnouncementId, RevisionId: candidate.Config.Banner.RevisionId, Body: input.Body, BodyHash: validated.Hash,
	})
	try.Check(err)
	var expected *gen.Identifier
	if input.AnnouncementId != nil {
		if receipt.State == "in_progress" {
			current, err = store.loadCurrentConfig(ctx, op)
			try.Check(err)
		}
		try.RejectIf(current.Banner == nil || current.Banner.AnnouncementId != *input.AnnouncementId, platform.CodeValidation, false, "公告标识与当前横幅不一致")
		id := current.Banner.RevisionId
		expected = &id
	}
	if _, err := CommitAnnouncementHead(ctx, op, CommitAnnouncementHeadInput{AnnouncementId: candidate.Config.Banner.AnnouncementId, Object: writtenBody.Object, ExpectedDraftRevisionId: expected}); err != nil {
		return gen.UpdateBannerResult{}, err
	}
	written, err := WriteConfigRevision(ctx, op, WriteConfigRevisionInput{Config: candidate.Config, RevisionId: candidate.RevisionID})
	try.Check(err)
	committed, err := CommitConfigHead(ctx, op, CommitConfigHeadInput{Object: written.Object, ExpectedRevision: input.ExpectedRevision, RequestHash: requestHash, ChangedSections: []string{"banner"}})
	try.Check(err)
	return gen.UpdateBannerResult{Config: committed.Config}, nil
}

func validateBannerWindow(input gen.UpdateBannerInput) (caught error) {
	defer try.Return(&caught)
	try.RejectIf((input.StartsAt != nil && input.StartsAt.IsZero()) || (input.EndsAt != nil && input.EndsAt.IsZero()), platform.CodeValidation, false, "公告时间窗不合法")
	try.RejectIf(input.StartsAt != nil && input.EndsAt != nil && input.EndsAt.Before(*input.StartsAt), platform.CodeValidation, false, "公告结束时间早于开始时间")
	return nil
}

func bannerIdentity(current gen.SiteConfig, input gen.UpdateBannerInput, hash gen.Hash) (_ gen.Identifier, _ gen.Revision, caught error) {
	defer try.Return(&caught)
	if input.AnnouncementId == nil {
		return gen.Identifier(platform.NewIdentifier()), 1, nil
	}
	try.RejectIf(!platform.ValidIdentifier(string(*input.AnnouncementId)) || current.Banner == nil || current.Banner.AnnouncementId != *input.AnnouncementId, platform.CodeValidation, false, "公告标识与当前横幅不一致")
	visibility := current.Banner.VisibilityRevision
	try.RejectIf(visibility < 1, platform.CodeIntegrityError, false, "当前公告可见性修订不合法")
	if current.Banner.BodyHash != hash || current.Banner.Enabled != input.Enabled || !sameConfigTime(current.Banner.StartsAt, input.StartsAt) || !sameConfigTime(current.Banner.EndsAt, input.EndsAt) {
		visibility++
	}
	return *input.AnnouncementId, visibility, nil
}

func bannerFromInput(current gen.SiteConfig, input gen.UpdateBannerInput, announcementID, revisionID gen.Identifier, visibility gen.Revision, updatedAt time.Time, hash gen.Hash) (gen.SiteConfig, error) {
	config := current
	config.Revision = current.Revision + 1
	config.UpdatedAt = updatedAt.UTC()
	config.Banner = &gen.Announcement{
		AnnouncementId: announcementID, BodyHash: hash, Enabled: input.Enabled, EndsAt: input.EndsAt, Revision: config.Revision,
		RevisionId: revisionID, SiteId: config.SiteId, StartsAt: input.StartsAt, UpdatedAt: config.UpdatedAt, VisibilityRevision: visibility,
	}
	return config, nil
}

func bannerCandidateMatches(config gen.SiteConfig, input gen.UpdateBannerInput, hash gen.Hash) bool {
	banner := config.Banner
	if banner == nil || config.Revision != input.ExpectedRevision+1 || banner.BodyHash != hash || banner.Enabled != input.Enabled {
		return false
	}
	if input.AnnouncementId != nil && *input.AnnouncementId != banner.AnnouncementId {
		return false
	}
	return sameConfigTime(banner.StartsAt, input.StartsAt) && sameConfigTime(banner.EndsAt, input.EndsAt)
}

type footerRequest struct {
	Kind  string                `json:"kind"`
	Input gen.UpdateFooterInput `json:"input"`
}

// UpdateFooter 只改页脚字段，并走既有 settings 回执、CAS 与 outbox。
func UpdateFooter(ctx context.Context, op platform.OperationContext, input gen.UpdateFooterInput) (_ gen.UpdateFooterResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.settingsMu.Lock()
	defer store.settingsMu.Unlock()
	if input.Footer.Links == nil {
		input.Footer.Links = []gen.FooterLink{}
	}
	requestRaw, err := platform.CanonicalJSON(footerRequest{Kind: "footer", Input: input})
	try.Check(err)
	requestHash := platform.HashBytes(requestRaw)
	receipt, err := ResolveConfigOperation(ctx, op, ResolveConfigOperationInput{OperationId: op.OperationID, RequestHash: requestHash})
	try.Check(err)
	if receipt.State == "committed" {
		config, err := store.readConfigOperationResult(ctx, op, requestHash, receipt.ResultRevision)
		return gen.UpdateFooterResult{Config: config}, err
	}
	if _, err := CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}); err != nil {
		return gen.UpdateFooterResult{}, err
	}
	try.Check(validateFooterUpdate(input.Footer))
	var candidate configCandidate
	if receipt.State == "in_progress" {
		candidate, err = store.readConfigCandidate(ctx, store.db, op.OperationID, "footer")
		if err == nil && !footerInputMatches(candidate.Config, input) {
			err = platform.NewError(platform.CodeIntegrityError, false, "页脚候选与原始请求不一致")
		}
	} else {
		current := try.Value(store.loadCurrentConfig(ctx, op))
		try.RejectIf(current.Revision != input.ExpectedRevision, platform.CodeVersionMismatch, false, "配置expectedRevision已变化")
		config := current
		config.Footer = input.Footer
		config.Revision, config.UpdatedAt = current.Revision+1, time.Now().UTC()
		store.stateMu.RLock()
		localHTTP := store.allowLocalHTTP
		store.stateMu.RUnlock()
		if _, err := ValidateSiteConfig(ValidateSiteConfigInput{Config: config, AllowLocalHTTP: localHTTP}); err != nil {
			return gen.UpdateFooterResult{}, err
		}
		candidate, err = store.reserveConfigCandidate(ctx, op, "footer", requestHash, config)
	}
	try.Check(err)
	written, err := WriteConfigRevision(ctx, op, WriteConfigRevisionInput{Config: candidate.Config, RevisionId: candidate.RevisionID})
	try.Check(err)
	committed, err := CommitConfigHead(ctx, op, CommitConfigHeadInput{Object: written.Object, ExpectedRevision: input.ExpectedRevision, RequestHash: requestHash, ChangedSections: []string{"footer"}})
	try.Check(err)
	return gen.UpdateFooterResult{Config: committed.Config}, nil
}

func validateFooterUpdate(footer gen.FooterConfig) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(footer.Links == nil, platform.CodeValidation, false, "页脚链接必须是数组")
	if footer.IcpNumber != nil {
		try.RejectIf(len([]rune(*footer.IcpNumber)) < 1 || len([]rune(*footer.IcpNumber)) > 100 || strings.ContainsAny(*footer.IcpNumber, "<>") || strings.IndexFunc(*footer.IcpNumber, unicode.IsControl) >= 0, platform.CodeValidation, false, "备案号须为纯文本")
	}
	for _, link := range footer.Links {
		try.Check(validateConfigLink(link.Target))
	}
	if footer.IcpLink != nil {
		try.Check(validateConfigWebLink(*footer.IcpLink, false))
	}
	return validateConfigWebLink(footer.SourceCodeURL, false)
}

func footerInputMatches(config gen.SiteConfig, input gen.UpdateFooterInput) bool {
	if config.Revision != input.ExpectedRevision+1 {
		return false
	}
	left, err := platform.CanonicalJSON(config.Footer)
	if err != nil {
		return false
	}
	right, err := platform.CanonicalJSON(input.Footer)
	if err != nil {
		return false
	}
	return string(left) == string(right)
}

type ReadConfigObjectInput struct {
	ObjectId     gen.Identifier `json:"objectId"`
	Version      gen.Revision   `json:"version"`
	ExpectedHash gen.Hash       `json:"expectedHash"`
}

// ReadConfigObjectResult 仅在本进程流转；HTTP根据Object输出绑定头并消费Reader。
type ReadConfigObjectResult struct {
	Object gen.ObjectRef `json:"object"`
	Reader io.ReadCloser `json:"-"`
}

// ReadConfigObject 只读取已有COMMITTED和正式索引的settings不可变对象。
// 有界字节快照不依赖HTTP生命周期内文件继续存在，不引入全局句柄表。
func ReadConfigObject(ctx context.Context, op platform.OperationContext, input ReadConfigObjectInput) (_ ReadConfigObjectResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigRead(op, true))
	store := currentActiveStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "active业务库不可用")
	store.configMu.Lock()
	defer store.configMu.Unlock()
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "打开配置对象读取事务失败")
	defer tx.Rollback()
	siteID, current, _, err := store.readConfigWatermark(ctx, op, tx)
	try.Check(err)
	_, record, raw, err := store.readIndexedConfig(ctx, tx, input.ObjectId)
	if err != nil {
		if result, ok := store.readAnnouncementObject(input); ok {
			return result, nil
		}
		return ReadConfigObjectResult{}, err
	}
	try.RejectIf(record.SiteID != siteID || record.Object.Version > current || record.DataEpoch != op.DataEpoch, platform.CodeIntegrityError, false, "配置对象超出当前权威水位")
	try.RejectIf(record.Object.Version != input.Version || record.Object.Sha256 != input.ExpectedHash, platform.CodeIntegrityError, false, "配置对象与指定版本或hash不一致")
	return ReadConfigObjectResult{Object: record.Object, Reader: io.NopCloser(bytes.NewReader(raw))}, nil
}

// readIndexedConfig 将SQL索引、文件决定、原始回执和正文视作同一读取边界。
// 调用方持有configMu；所有文件操作复用config_files.go的目录能力与大小上限。
func (s *ActiveStore) readIndexedConfig(ctx context.Context, tx *sql.Tx, objectID string) (_ gen.SiteConfig, _ configJournalRecord, _ []byte, caught error) {
	defer try.Return(&caught)
	var siteID, revisionID, hash string
	var size, revision int
	err := tx.QueryRowContext(ctx, `SELECT site_id,revision_id,sha256,byte_size,revision FROM config_revision_index WHERE object_id=?`, objectID).Scan(&siteID, &revisionID, &hash, &size, &revision)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "配置对象尚无完成提交索引")
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "配置对象索引不可读")
	try.RejectIf(!configPathID(siteID) || !configPathID(revisionID), platform.CodeIntegrityError, false, "配置对象索引标识不合法")
	record, err := readConfigRecord(configRecordPath(s.activeRoot, revisionID, "COMMITTED"))
	if err != nil {
		return gen.SiteConfig{}, record, nil, err
	}
	expected := gen.ObjectRef{Owner: "site-config", ObjectId: objectID, Version: revision, Sha256: hash, ByteSize: size, MediaType: "application/json"}
	if record.State != "COMMITTED" || record.SiteID != siteID || record.RevisionID != revisionID || record.Object != expected {
		return gen.SiteConfig{}, record, nil, platform.NewError(platform.CodeIntegrityError, false, "配置对象索引与COMMITTED不一致")
	}
	if err := verifyConfigReceipt(ctx, tx, record); err != nil {
		return gen.SiteConfig{}, record, nil, err
	}
	raw, err := readConfigFile(configObjectPath(s.activeRoot, siteID, revisionID))
	if err != nil {
		return gen.SiteConfig{}, record, nil, err
	}
	config, err := decodeCommittedConfig(raw, expected)
	if err != nil {
		return config, record, nil, err
	}
	if config.SiteId != siteID {
		return config, record, nil, platform.NewError(platform.CodeIntegrityError, false, "配置正文站点与索引不一致")
	}
	return config, record, raw, nil
}

func configHeadPath(root, siteID string) string {
	return filepath.Join(root, "settings", siteID, "head.json")
}

// readAnnouncementObject 公告正文不在settings索引里：按修订号在公告目录下找已提交的正文，hash必须吻合。
func (s *ActiveStore) readAnnouncementObject(input ReadConfigObjectInput) (ReadConfigObjectResult, bool) {
	if !configPathID(string(input.ObjectId)) {
		return ReadConfigObjectResult{}, false
	}
	matches, err := filepath.Glob(filepath.Join(s.activeRoot, "announcements", "*", string(input.ObjectId)+".json"))
	if err != nil || len(matches) != 1 {
		return ReadConfigObjectResult{}, false
	}
	raw, err := readConfigFile(matches[0])
	if err != nil || platform.HashBytes(raw) != input.ExpectedHash {
		return ReadConfigObjectResult{}, false
	}
	object := gen.ObjectRef{Owner: "site-config", ObjectId: input.ObjectId, Version: input.Version, Sha256: input.ExpectedHash, ByteSize: len(raw), MediaType: "application/json"}
	return ReadConfigObjectResult{Object: object, Reader: io.NopCloser(bytes.NewReader(raw))}, true
}
