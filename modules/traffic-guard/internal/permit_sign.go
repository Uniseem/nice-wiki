package trafficguard

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
	"time"
)

type SignPermitInput struct {
	AdmissionID string
	ExpiresAt   *string
}
type SignPermitResult struct {
	Token  string
	Permit platform.AdmissionPermit
}
type ValidatePermitInput struct {
	Token          string
	ExpectedAction string
	CallerService  string
	DataEpoch      string
	RequestID      string
}
type ValidatePermitResult struct {
	AdmissionID string
	Valid       bool
	ExpiresAt   string
}

// SignPermit 只有同根消费后的QA持久行能生成模型凭证；分配阶段不签名。
func SignPermit(ctx context.Context, op OperationContext, in SignPermitInput) (_ SignPermitResult, caught error) {
	defer try.Return(&caught)
	t := try.Value(beginGuardTransaction(ctx, op, false))
	defer t.close()
	row := try.Value(readPermitRecord(t, in.AdmissionID))
	try.RejectIf(op.CallerService != "qa" || row.owner != "qa" || (row.action != "qa.ask" && row.action != "qa.followup") || row.consumed != row.requestID || row.requestID != op.RootOperationID, platform.CodeForbidden, false, "只有原根已消费问答许可可签模型凭证")
	try.RejectIf(row.state != "active" || row.expires <= t.now.UnixNano(), platform.CodeStaleResult, false, "已终止许可不得重签")
	permit := permitMetadata(row, op.DataEpoch)
	if in.ExpiresAt != nil {
		expiry := try.Value(platform.ParseTimestamp(*in.ExpiresAt))
		try.RejectIf(expiry.UnixNano() > row.expires || expiry.UnixNano() > row.hardDeadline || !expiry.After(t.now), platform.CodeStaleResult, false, "原回执期限不在当前已获准租约内")
		permit.ExpiresAt = expiry.UTC().Format(time.RFC3339Nano)
	}
	signed := try.Value(serviceauth.SignAdmissionPermit(t.runtime.SigningKey, permit))
	return SignPermitResult{Token: signed.Token, Permit: signed}, nil
}

// ValidatePermit 验原签名后逐持久字段核对，不把二跳qa服务主体替代匿名原主体。
func ValidatePermit(ctx context.Context, op OperationContext, in ValidatePermitInput) (_ ValidatePermitResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "qa" || in.CallerService != op.CallerService || in.RequestID != op.RootOperationID, platform.CodeForbidden, false, "许可验证必须由原QA根调用")
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "风控验签配置未装配")
	signed := try.Value(serviceauth.VerifyAdmissionPermit(runtime.Anchors, in.Token))
	t := try.Value(beginGuardTransaction(ctx, op, false))
	defer t.close()
	row := try.Value(readPermitRecord(t, signed.AdmissionID))
	try.RejectIf(row.owner != "qa" || (row.action != "qa.ask" && row.action != "qa.followup") || row.consumed != row.requestID || row.requestID != in.RequestID || signed.RequestID != in.RequestID || signed.DataEpoch != op.DataEpoch || (in.ExpectedAction != "" && signed.Action != in.ExpectedAction), platform.CodeForbidden, false, "签名许可不属于原QA主体和根")
	expiry := try.Value(platform.ParseTimestamp(signed.ExpiresAt))
	expected := permitMetadata(row, op.DataEpoch)
	expected.ExpiresAt = signed.ExpiresAt
	expected.Token = signed.Token
	try.RejectIf(expected != signed || expiry.UnixNano() > row.expires || expiry.UnixNano() > row.hardDeadline, platform.CodeForbidden, false, "签名许可与持久绑定不一致")
	if row.state != "active" || row.expires <= t.now.UnixNano() {
		return ValidatePermitResult{AdmissionID: row.admissionID, Valid: false, ExpiresAt: signed.ExpiresAt}, nil
	}
	banned, _ := try.Pair(CheckBan(t, row.networks))
	return ValidatePermitResult{AdmissionID: row.admissionID, Valid: !banned, ExpiresAt: signed.ExpiresAt}, nil
}
