package admission

import (
	"context"
	"encoding/json"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
	"time"
)

type OperationContext = platform.OperationContext
type ValidateAdmissionInput struct {
	Admission      platform.AdmissionPermit `json:"admission"`
	ConversationID string                   `json:"conversationId"`
	Action         string                   `json:"action"`
}
type ValidateAdmissionResult struct {
	Valid          bool                     `json:"valid"`
	VisitorSubject string                   `json:"visitorSubject"`
	Permit         platform.AdmissionPermit `json:"permit"`
}

// ValidateAdmission 在线核对并消费guard原许可，绝不把客户端许可当可信费用上下文。
func ValidateAdmission(ctx context.Context, op OperationContext, input ValidateAdmissionInput) (_ ValidateAdmissionResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Guard == nil, platform.CodeDependencyUnavailable, false, "访客准入权威未装配")
	permit := input.Admission
	freeConversation := input.Action == "qa.conversation"
	try.RejectIf(!freeConversation && input.Action != "qa.ask" && input.Action != "qa.followup", platform.CodeForbidden, false, "未登记的问答准入动作")
	try.RejectIf(freeConversation && permit.Token != "", platform.CodeForbidden, false, "创建会话许可不能携带模型token")
	expires, err := platform.ParseTimestamp(permit.ExpiresAt)
	try.RejectIf(err != nil || !expires.After(time.Now()) || permit.SubjectID != op.Actor.SubjectID || permit.RequestID != op.RootOperationID || permit.DataEpoch != op.DataEpoch || permit.Action != input.Action || permit.Audience != "model-gateway" || op.Actor.Kind != "visitor", platform.CodeForbidden, false, "准入许可与当前动作或主体不匹配")
	request := struct {
		RequestID string `json:"requestId"`
	}{op.RootOperationID}
	raw, err := runtime.Guard.ConsumeAdmission(qaruntime.ServiceReadContext(ctx, op), permit.AdmissionID, request, op.OperationID+":consume")
	try.Check(err)
	var consumed struct {
		Consumed bool                     `json:"consumed"`
		Permit   platform.AdmissionPermit `json:"permit"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "GuardConsumeAdmissionResult", raw, &consumed))
	signedExpires, err := platform.ParseTimestamp(consumed.Permit.ExpiresAt)
	try.RejectIf(!consumed.Consumed || err != nil || !signedExpires.After(time.Now()), platform.CodeForbidden, false, "准入消费回执缺少有效消费状态或保留期")
	try.RejectIf(freeConversation && consumed.Permit.Token != "", platform.CodeForbidden, false, "免费会话消费不得签发模型token")
	try.RejectIf(!freeConversation && consumed.Permit.Token == "", platform.CodeForbidden, false, "付费问答消费回执缺少模型准入签名")
	// mint只有分配元数据；付费消费才签名，免费创建会话消费后仍为空token。
	expectedPermit := permit
	expectedPermit.Token = consumed.Permit.Token
	expectedPermit.ExpiresAt = consumed.Permit.ExpiresAt
	expected, _ := json.Marshal(expectedPermit)
	actual, _ := json.Marshal(consumed.Permit)
	try.RejectIf(string(expected) != string(actual), platform.CodeForbidden, false, "准入消费回执与原分配元数据不一致")
	raw, err = runtime.Guard.VerifyAdmission(qaruntime.ServiceReadContext(ctx, op), permit.AdmissionID, request, op.OperationID+":verify-consumed")
	try.Check(err)
	var verification struct {
		AdmissionID string `json:"admissionId"`
		Valid       bool   `json:"valid"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "GuardValidatePermitResult", raw, &verification))
	try.RejectIf(!verification.Valid || verification.AdmissionID != permit.AdmissionID, platform.CodeForbidden, false, "已消费准入状态已失效")
	return ValidateAdmissionResult{Valid: true, VisitorSubject: permit.SubjectID, Permit: consumed.Permit}, nil
}
