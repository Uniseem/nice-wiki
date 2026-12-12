package trafficguard

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"time"
)

type VerifyAdmissionHTTPInput struct {
	AdmissionID string
	RequestID   string
	DataEpoch   string
	Token       *string
}
type VerifyAdmissionHTTPResult struct {
	AdmissionID string `json:"admissionId"`
	Valid       bool   `json:"valid"`
	ExpiresAt   string `json:"expiresAt"`
}

func VerifyAdmissionHTTP(ctx context.Context, op OperationContext, in VerifyAdmissionHTTPInput) (_ VerifyAdmissionHTTPResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "qa" || in.RequestID != op.RootOperationID, platform.CodeForbidden, false, "只允许原QA问题根验证")
	if in.Token != nil {
		checked := try.Value(ValidatePermit(ctx, op, ValidatePermitInput{Token: *in.Token, ExpectedAction: "", CallerService: op.CallerService, DataEpoch: op.DataEpoch, RequestID: in.RequestID}))
		try.RejectIf(checked.AdmissionID != in.AdmissionID, platform.CodeForbidden, false, "签名许可与路径不一致")
		return VerifyAdmissionHTTPResult{AdmissionID: checked.AdmissionID, Valid: checked.Valid, ExpiresAt: checked.ExpiresAt}, nil
	}
	t := try.Value(beginGuardTransaction(ctx, op, false))
	defer t.close()
	row := try.Value(readPermitRecord(t, in.AdmissionID))
	try.RejectIf(row.owner != "qa" || row.requestID != in.RequestID || row.consumed != in.RequestID, platform.CodeForbidden, false, "许可不属于当前QA问题")
	result := VerifyAdmissionHTTPResult{AdmissionID: row.admissionID, Valid: row.state == "active" && row.expires > t.now.UnixNano(), ExpiresAt: time.Unix(0, row.expires).UTC().Format(time.RFC3339Nano)}
	if !result.Valid {
		return result, nil
	}
	banned, _ := try.Pair(CheckBan(t, row.networks))
	result.Valid = !banned
	return result, nil
}
