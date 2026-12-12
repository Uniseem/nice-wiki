package trafficguard

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

type ConsumeAdmissionInput struct {
	AdmissionID   string
	RequestID     string
	CallerService string
	DataEpoch     string
}
type ConsumeAdmissionResult struct {
	Consumed bool                     `json:"consumed"`
	Permit   platform.AdmissionPermit `json:"permit"`
}

// ConsumeAdmission 不接收token；只在持久原根消费状态可提交后生成签名凭证。
func ConsumeAdmission(ctx context.Context, op OperationContext, in ConsumeAdmissionInput) (_ ConsumeAdmissionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "qa" || in.CallerService != op.CallerService || in.RequestID != op.RootOperationID, platform.CodeForbidden, false, "只有原QA问题根可消费许可")
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	row, err := readPermitRecord(t, in.AdmissionID)
	try.Check(err)
	try.RejectIf(row.owner != "qa" || row.requestID != in.RequestID, platform.CodeConflict, false, "许可已绑定其他拥有者或请求")
	try.RejectIf(row.state != "active" || row.expires <= t.now.UnixNano(), platform.CodeStaleResult, false, "已终止许可不能消费或复活")
	banned, _, err := CheckBan(t, row.networks)
	try.Check(err)
	try.RejectIf(banned, platform.CodeForbidden, false, "该网络AI功能暂被限制")
	try.RejectIf(row.consumed != "" && row.consumed != in.RequestID, platform.CodeConflict, false, "许可已经由其他根消费")
	if row.consumed == "" {
		_, err = t.tx.ExecContext(t.ctx, `UPDATE guard_permits SET consumed_request_id=?,revision=revision+1
   WHERE admission_id=? AND site_id=? AND data_epoch=? AND revision=? AND state='active' AND consumed_request_id IS NULL`, in.RequestID, row.admissionID, t.site, op.DataEpoch, row.revision)
		try.Replace(err, loginDBError)
	}
	permit := permitMetadata(row, op.DataEpoch)
	if row.action == "qa.ask" || row.action == "qa.followup" {
		signed := try.Value(SignPermit(t.ctx, op, SignPermitInput{AdmissionID: row.admissionID}))
		permit = signed.Permit
	}
	err = t.commit()
	try.Check(err)
	return ConsumeAdmissionResult{Consumed: true, Permit: permit}, nil
}
