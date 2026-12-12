package siteconfig

import (
	"context"
	"strings"
	"time"
	"unicode"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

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
