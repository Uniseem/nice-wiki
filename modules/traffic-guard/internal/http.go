package trafficguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
)

// NewLoginHandlers 只供统一NewServiceHandler装配；服务身份、当前runtime、
// 维护、schema和路径值由该入口建立。其余业务缺失时不能单独启动本组。
func NewLoginHandlers(runtime GuardRuntime) map[string]http.Handler {
	return map[string]http.Handler{
		"beginLoginAttempt": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input BeginLoginAttemptInput
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				writeLoginResponse(w, op.RequestID, nil, platform.NewError(platform.CodeValidation, false, "登录预留请求绑定失败"))
				return
			}
			result, err := BeginLoginAttempt(WithGuardRuntime(r.Context(), runtime), op, input)
			writeLoginResponse(w, op.RequestID, result, err)
		}),
		"finishLoginAttempt": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input FinishLoginAttemptInput
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				writeLoginResponse(w, op.RequestID, nil, platform.NewError(platform.CodeValidation, false, "登录终局请求绑定失败"))
				return
			}
			result, err := FinishLoginAttempt(WithGuardRuntime(r.Context(), runtime), op, r.PathValue("attemptId"), input)
			writeLoginResponse(w, op.RequestID, result, err)
		}),
	}
}

func writeLoginResponse(w http.ResponseWriter, requestID Identifier, result any, err error) {
	if err != nil {
		_ = problem.WriteProblem(w, problem.FromError(err, requestID))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(result)
}

type HandleAdmissionInput struct {
	IP           string `json:"ip"`
	RequestID    string `json:"requestId"`
	Action       string `json:"action"`
	VisitorToken string `json:"visitorToken"`
	DataEpoch    string `json:"-"`
}
type HandleAdmissionResult struct {
	Permit platform.AdmissionPermit `json:"permit"`
}
type admissionRateError struct {
	cause        error
	retryAfterMs int64
}

func (e *admissionRateError) Error() string { return e.cause.Error() }
func (e *admissionRateError) Unwrap() error { return e.cause }

// HandleAdmission 需挑战时只返回公共码，不创建挑战或把ID塞入Problem文本。
func HandleAdmission(ctx context.Context, op OperationContext, in HandleAdmissionInput) (_ HandleAdmissionResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal", platform.CodeForbidden, false, "仅可信入口可创建匿名准入")
	try.RejectIf(in.RequestID != op.RootOperationID, platform.CodeValidation, false, "准入必须使用原逻辑请求根")
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "匿名风控运行配置未装配")
	subject := try.Value(DeriveSubject(ctx, op, DeriveSubjectInput{VisitorToken: in.VisitorToken, SiteID: op.Actor.SiteID, KeyEpoch: runtime.BudgetKey.KeyID}))
	ip := try.Value(bindAdmissionIP(ctx, op, subject.SubjectKey, in.IP))
	evaluated := try.Value(EvaluateAdmission(ctx, op, EvaluateAdmissionInput{RequestID: in.RequestID, SubjectKey: subject.SubjectKey, Action: in.Action, DataEpoch: op.DataEpoch}))
	switch evaluated.Decision {
	case "allow":
		try.Check(storeAdmissionIP(ctx, op, evaluated.Permit.AdmissionID, ip))
		return HandleAdmissionResult{Permit: *evaluated.Permit}, nil
	case "challenge":
		return HandleAdmissionResult{}, platform.NewError(platform.CodeChallengeRequired, false, "请先完成既有人机验证")
	case "deny", "queue":
		if evaluated.ReasonCode == platform.CodeRateLimited {
			return HandleAdmissionResult{}, &admissionRateError{cause: platform.NewError(platform.CodeRateLimited, true, "当前频率或并发已满"), retryAfterMs: evaluated.RetryAfterMs}
		}
		return HandleAdmissionResult{}, platform.NewError(platform.CodeForbidden, false, "该网络AI功能暂被限制")
	default:
		return HandleAdmissionResult{}, platform.NewError(platform.CodeIntegrityError, false, "准入决策不符合登记协议")
	}
}

// NewGuardHandlers 只交给公共NewServiceHandler；权限、服务身份、epoch和schema由入口建立。
// 管理动作的私有marker表示本次公共边界已即时查权，领域函数不再重复查询identity。
func NewGuardHandlers(runtime GuardRuntime) map[string]http.Handler {
	handlers := NewLoginHandlers(runtime)
	for _, operation := range []string{"getPolicy", "updatePolicy", "createBan", "revokeBan", "listBans", "listRiskEvents", "reportModelRisk", "queueSessionAdmission", "createAdmission", "renewAdmission", "releaseAdmission", "consumeAdmission", "verifyAdmission", "issueChallenge", "verifyChallenge"} {
		handlers[operation] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			ctx := WithGuardRuntime(r.Context(), runtime)
			switch operation {
			case "getPolicy", "updatePolicy", "createBan", "revokeBan", "listBans", "listRiskEvents":
				ctx = context.WithValue(ctx, guardAuthorizationKey{}, guardAuthorizationMark{op.OperationID, operation})
			}
			bind := func(value any) error {
				if json.NewDecoder(r.Body).Decode(value) != nil {
					return platform.NewError(platform.CodeValidation, false, "风控请求绑定失败")
				}
				return nil
			}
			var result any
			var err error
			switch operation {
			case "getPolicy":
				result, err = GetPolicy(ctx, op, GetPolicyInput{op.Actor.SiteID, op.DataEpoch})
			case "updatePolicy":
				var input UpdatePolicyInput
				if err = bind(&input); err == nil {
					input.DataEpoch = op.DataEpoch
					result, err = UpdatePolicy(ctx, op, input)
				}
			case "createBan":
				var input CreateBanInput
				if err = bind(&input); err == nil {
					input.DataEpoch = op.DataEpoch
					result, err = CreateBan(ctx, op, input)
				}
			case "revokeBan":
				var input struct {
					ExpectedRevision int64 `json:"expectedRevision"`
				}
				if err = bind(&input); err == nil {
					result, err = RevokeBan(ctx, op, RevokeBanInput{r.PathValue("banId"), input.ExpectedRevision, op.DataEpoch})
				}
			case "listBans":
				limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
				result, err = ListBans(ctx, op, ListBansInput{r.URL.Query().Get("cursor"), limit, op.DataEpoch})
			case "listRiskEvents":
				limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
				result, err = ListRiskEvents(ctx, op, ListRiskEventsInput{Page: GuardPageRequest{Limit: limit, Cursor: r.URL.Query().Get("cursor")}, Since: r.URL.Query().Get("since")})
			case "reportModelRisk":
				var input ReportQuestionSignalsInput
				if err = bind(&input); err == nil {
					input.DataEpoch = op.DataEpoch
					result, err = ReportQuestionSignals(ctx, op, input)
				}
			case "queueSessionAdmission":
				var input QueueSessionAdmissionInput
				if err = bind(&input); err == nil {
					input.DataEpoch = op.DataEpoch
					result, err = QueueSessionAdmission(ctx, op, input)
				}
			case "issueChallenge":
				var body struct {
					RequestID    string `json:"requestId"`
					Method       string `json:"method"`
					VisitorToken string `json:"visitorToken"`
				}
				if err = bind(&body); err == nil {
					var subject DeriveSubjectResult
					subject, err = DeriveSubject(ctx, op, DeriveSubjectInput{body.VisitorToken, op.Actor.SiteID, runtime.BudgetKey.KeyID})
					if err == nil {
						result, err = IssueChallenge(ctx, op, IssueChallengeInput{subject.SubjectKey, body.RequestID, body.Method, op.DataEpoch})
					}
				}
			case "verifyChallenge":
				var body struct {
					Proof        string `json:"proof"`
					VisitorToken string `json:"visitorToken"`
				}
				if err = bind(&body); err == nil {
					var subject DeriveSubjectResult
					subject, err = DeriveSubject(ctx, op, DeriveSubjectInput{body.VisitorToken, op.Actor.SiteID, runtime.BudgetKey.KeyID})
					if err == nil {
						result, err = VerifyChallenge(ctx, op, VerifyChallengeInput{r.PathValue("challengeId"), subject.SubjectKey, body.Proof, op.DataEpoch, subject.SessionID})
					}
				}
			case "createAdmission":
				var input HandleAdmissionInput
				if err = bind(&input); err == nil {
					input.DataEpoch = op.DataEpoch
					result, err = HandleAdmission(ctx, op, input)
				}
			case "renewAdmission":
				var body struct {
					CallerService string `json:"callerService"`
				}
				if err = bind(&body); err == nil {
					result, err = RenewPermit(ctx, op, RenewPermitInput{r.PathValue("admissionId"), op.CallerService, op.DataEpoch})
				}
			case "releaseAdmission":
				var body struct {
					CallerService string `json:"callerService"`
				}
				if err = bind(&body); err == nil {
					result, err = ReleasePermit(ctx, op, ReleasePermitInput{r.PathValue("admissionId"), op.CallerService, op.DataEpoch})
				}
			case "consumeAdmission":
				var body struct {
					RequestID     string `json:"requestId"`
					CallerService string `json:"callerService"`
				}
				if err = bind(&body); err == nil {
					result, err = ConsumeAdmission(ctx, op, ConsumeAdmissionInput{r.PathValue("admissionId"), body.RequestID, op.CallerService, op.DataEpoch})
				}
			case "verifyAdmission":
				var body struct {
					RequestID string  `json:"requestId"`
					Token     *string `json:"token"`
				}
				if err = bind(&body); err == nil {
					result, err = VerifyAdmissionHTTP(ctx, op, VerifyAdmissionHTTPInput{r.PathValue("admissionId"), body.RequestID, op.DataEpoch, body.Token})
				}

			}
			var limited *admissionRateError
			if errors.As(err, &limited) && limited.retryAfterMs > 0 {
				w.Header().Set("Retry-After", strconv.FormatInt((limited.retryAfterMs+999)/1000, 10))
			}
			writeLoginResponse(w, op.RequestID, result, err)
		})
	}
	return handlers
}

type VerifyAdmissionHTTPInput struct {
	AdmissionID, RequestID string
	DataEpoch              string
	Token                  *string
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
