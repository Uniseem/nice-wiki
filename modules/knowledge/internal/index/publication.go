package index

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	"time"
)

func ValidatePublication(ctx context.Context, op OperationContext, client *gen.ContentClient, validate func(json.RawMessage) error, ref gen.PublishedRevisionRef) (_ time.Time, _ int, caught error) {
	defer try.Return(&caught)
	// 发布可见性只允许纯服务读取：以 knowledge 自身身份发出，不带后台用户的委托。
	service := op
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	raw := try.Value(client.ValidatePublications(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service), struct {
		Refs []gen.PublishedRevisionRef `json:"refs"`
	}{[]gen.PublishedRevisionRef{ref}}))
	observed := time.Now()
	var result struct {
		Validations []struct {
			Reference          gen.PublishedRevisionRef `json:"reference"`
			Visible            bool                     `json:"visible"`
			MatchesCurrent     bool                     `json:"matchesCurrent"`
			CurrentRevision    int                      `json:"currentRevision"`
			VisibilityRevision int                      `json:"visibilityRevision"`
		} `json:"validations"`
	}
	try.RejectIf(validate(raw) != nil || json.Unmarshal(raw, &result) != nil || len(result.Validations) != 1, platform.CodeDependencyUnavailable, false, "发布校验回执不完整")
	proof := result.Validations[0]
	try.RejectIf(proof.Reference != ref || proof.VisibilityRevision < 0, platform.CodeDependencyUnavailable, false, "发布校验回执身份不一致")
	try.RejectIf(!proof.Visible || !proof.MatchesCurrent || proof.CurrentRevision != ref.Revision || ref.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "发布修订已撤回或替代")
	return observed, proof.VisibilityRevision, nil
}
