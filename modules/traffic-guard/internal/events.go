package trafficguard

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/try"
)

type ConsumeIdentityEventInput struct{ Event platform.EventEnvelope }
type ConsumeIdentityEventResult struct{ Accepted bool }

// ConsumeIdentityEvent 只存撤销通知的最大修订；管理写入仍即时查询identity权威。
func ConsumeIdentityEvent(ctx context.Context, op OperationContext, in ConsumeIdentityEventInput) (_ ConsumeIdentityEventResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "traffic-guard" || in.Event.Producer != "identity" || in.Event.EventType != "identity.authorization.changed" || in.Event.EventVersion != 1, platform.CodeForbidden, false, "身份通知来源或版本不符")
	try.RejectIf(in.Event.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "身份通知代次不一致")
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.ValidateIdentityEvent == nil, platform.CodeDependencyUnavailable, true, "身份通知载荷校验未装配")
	try.Check(runtime.ValidateIdentityEvent(in.Event.Payload))
	var payload struct {
		AccountID          string `json:"accountId"`
		SiteID             string `json:"siteId"`
		PermissionRevision int64  `json:"permissionRevision"`
	}
	try.RejectIf(json.Unmarshal(in.Event.Payload, &payload) != nil, platform.CodeValidation, false, "身份通知不可读")
	try.RejectIf(payload.SiteID != op.Actor.SiteID || payload.AccountID != in.Event.SubjectID || payload.PermissionRevision != in.Event.Revision, platform.CodeValidation, false, "身份通知主题或修订不一致")
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	claimed, err := inbox.ClaimInboxBeforeWrite(ctx, t.tx, in.Event, t.commit)
	try.Check(err)
	if claimed {
		_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_identity_revisions(site_id,data_epoch,account_id,permission_revision) VALUES(?,?,?,?)
   ON CONFLICT(site_id,data_epoch,account_id) DO UPDATE SET permission_revision=MAX(guard_identity_revisions.permission_revision,excluded.permission_revision)`, t.site, op.DataEpoch, payload.AccountID, payload.PermissionRevision)
		try.Replace(err, loginDBError)
	}
	err = t.commit()
	try.Check(err)
	return ConsumeIdentityEventResult{Accepted: true}, nil
}
