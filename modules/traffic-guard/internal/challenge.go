package trafficguard

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

type IssueChallengeInput struct {
	SubjectKey string
	RequestID  string
	Method     string
	DataEpoch  string
}
type IssueChallengeResult struct {
	ChallengeID string `json:"challengeId"`
	Nonce       string `json:"nonce"`
	Difficulty  int    `json:"difficulty"`
	ExpiresAt   string `json:"expiresAt"`
	Method      string `json:"method"`
	SiteKey     string `json:"siteKey"`
	Interactive bool   `json:"interactive"`
}
type VerifyChallengeInput struct {
	ChallengeID string
	SubjectKey  string
	Proof       string
	DataEpoch   string
	SessionID   string
}
type VerifyChallengeResult struct {
	PassedToken string `json:"passedToken"`
	ExpiresAt   string `json:"expiresAt"`
}

// loginChallengeMethod 是登录专用的工作量挑战：不受问答人机验证开关影响，只能用来换一次登录尝试，不能当问答通过证明。
const (
	loginChallengeMethod     = "login-pow"
	loginChallengeDifficulty = 18
)

type challengeRecord struct {
	id, subject, session, request, inputHash, method, nonceHash, state string
	difficulty, attempts                                               int
	expires, created                                                   int64
}

// IssueChallenge 只保存nonce哈希；相同请求重构原nonce，不新增活跃挑战。
func IssueChallenge(ctx context.Context, op OperationContext, in IssueChallengeInput) (_ IssueChallengeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal", platform.CodeForbidden, false, "挑战仅接受可信入口")
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	policy, _, err := readGuardPolicy(t)
	try.Check(err)
	switch in.Method {
	case loginChallengeMethod:
	case "pow":
		try.RejectIf(!policy.ChallengeEnabled, platform.CodeValidation, false, "工作量挑战未启用")
	case "turnstile":
		try.RejectIf(!policy.ExternalChallengeEnabled, platform.CodeValidation, false, "外部挑战未启用")
		try.RejectIf(t.runtime.Turnstile.SiteKey == "" || t.runtime.Turnstile.SecretRef == "" || t.runtime.Turnstile.ExpectedHostname == "", platform.CodeDependencyUnavailable, true, "外部挑战配置未装配")
	default:
		return IssueChallengeResult{}, platform.NewError(platform.CodeValidation, false, "未知挑战方式")
	}
	encoded, _ := platform.CanonicalJSON(in)
	digest := platform.HashBytes(encoded)
	var id string
	err = t.tx.QueryRowContext(t.ctx, `SELECT challenge_id FROM guard_challenges WHERE site_id=? AND data_epoch=? AND subject_key=? AND request_id=?`, t.site, op.DataEpoch, in.SubjectKey, in.RequestID).Scan(&id)
	if err == nil {
		row, err := readChallengeRecord(t, id)
		try.Check(err)
		try.RejectIf(row.inputHash != digest, platform.CodeConflict, false, "同挑战请求已绑定其他方式")
		err = checkIssuedChallenge(row, t.now)
		try.Check(err)
		nonce, err := challengeNonce(t.runtime, t.site, op.DataEpoch, row)
		try.Check(err)
		return challengeResult(t.runtime, row, nonce), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return IssueChallengeResult{}, loginDBError()
	}
	difficulty := loginChallengeDifficulty
	if in.Method != loginChallengeMethod {
		signals := try.Value(LoadSignals(t.ctx, op, LoadSignalsInput{SubjectKey: in.SubjectKey, Action: "qa.ask", NowMs: t.now.UnixMilli()}))
		risk := try.Value(ComputeRisk(t.ctx, op, ComputeRiskInput{ChallengePassed: signals.ChallengePassed, ActiveBan: signals.ActiveBan, ModelVerdict: signals.ModelVerdict}))
		try.RejectIf(risk.Decision == "deny", platform.CodeForbidden, false, "该网络AI功能暂被限制")
		difficulty = risk.Difficulty
	}
	var recent, active int
	if t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM guard_challenges WHERE site_id=? AND data_epoch=? AND subject_key=? AND created_at_ns>?`, t.site, op.DataEpoch, in.SubjectKey, t.now.Add(-time.Minute).UnixNano()).Scan(&recent) != nil {
		return IssueChallengeResult{}, loginDBError()
	}
	// active上限包含前一分钟创建且仍在120秒有效期内的挑战。
	if t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM guard_challenges WHERE site_id=? AND data_epoch=? AND subject_key=? AND state='issued' AND expires_at_ns>?`, t.site, op.DataEpoch, in.SubjectKey, t.now.UnixNano()).Scan(&active) != nil {
		return IssueChallengeResult{}, loginDBError()
	}
	try.RejectIf(recent >= 6 || active >= 2, platform.CodeRateLimited, true, "挑战请求过于频繁")
	var session string
	if t.tx.QueryRowContext(t.ctx, `SELECT session_key FROM guard_subjects WHERE site_id=? AND data_epoch=? AND subject_key=?`, t.site, op.DataEpoch, in.SubjectKey).Scan(&session) != nil {
		return IssueChallengeResult{}, loginDBError()
	}
	row := challengeRecord{id: platform.NewIdentifier(), subject: in.SubjectKey, session: session, request: in.RequestID, inputHash: digest, method: in.Method, difficulty: difficulty, expires: t.now.Add(120 * time.Second).UnixNano(), created: t.now.UnixNano(), state: "issued"}
	nonce, err := challengeNonce(t.runtime, t.site, op.DataEpoch, row)
	try.Check(err)
	row.nonceHash = platform.HashBytes([]byte(nonce))
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_challenges(challenge_id,site_id,data_epoch,subject_key,session_key,request_id,input_hash,method,difficulty,nonce_hash,expires_at_ns,created_at_ns,state)
  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'issued')`, row.id, t.site, op.DataEpoch, row.subject, row.session, row.request, row.inputHash, row.method, row.difficulty, row.nonceHash, row.expires, row.created)
	try.Replace(err, loginDBError)
	err = t.commit()
	try.Check(err)
	return challengeResult(t.runtime, row, nonce), nil
}

// VerifyChallenge 在短事务外调用供应方；提交issued→consumed后才返回通过证明。
func VerifyChallenge(ctx context.Context, op OperationContext, in VerifyChallengeInput) (_ VerifyChallengeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "portal", platform.CodeForbidden, false, "挑战仅接受可信入口")
	row, runtime, site, err := readChallengeSnapshot(ctx, op, in.ChallengeID)
	try.Check(err)
	try.RejectIf(row.subject != in.SubjectKey, platform.CodeForbidden, false, "挑战不属于当前匿名主体")
	try.RejectIf(row.method == loginChallengeMethod, platform.CodeValidation, false, "登录挑战只能随登录请求提交")
	err = checkIssuedChallenge(row, time.Now().UTC())
	try.Check(err)
	nonce, err := challengeNonce(runtime, site, op.DataEpoch, row)
	try.Check(err)
	valid := false
	if row.method == "pow" {
		proof := try.Value(VerifyPoW(ctx, op, VerifyPoWInput{nonce, in.Proof, row.difficulty}))
		valid = proof.Valid
	} else {
		proof := try.Value(VerifyExternalChallenge(ctx, op, VerifyExternalChallengeInput{ResponseToken: in.Proof, ExpectedAction: "traffic_guard", SubjectKey: in.SubjectKey, ChallengeID: row.id}))
		valid = proof.Valid
	}
	// 通过后的会话ID只存在内存及签名cookie；新匿名浏览器各获独立会话，不共享网络会话。
	sessionID := in.SessionID
	subject, session := row.subject, row.session
	if valid {
		expected := row.subject
		if sessionID == "" {
			sessionID = platform.NewIdentifier()
			expected = ""
		}
		subject, session, err = deriveSessionScopes(runtime, site, sessionID, expected)
		try.Check(err)
	}
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	current, err := readChallengeRecord(t, row.id)
	try.Check(err)
	err = checkIssuedChallenge(current, t.now)
	try.Check(err)
	if !valid {
		_, err = t.tx.ExecContext(t.ctx, `UPDATE guard_challenges SET attempts=attempts+1 WHERE challenge_id=? AND site_id=? AND data_epoch=? AND state='issued' AND attempts=?`, row.id, t.site, op.DataEpoch, current.attempts)
		try.Replace(err, loginDBError)
		err = t.commit()
		try.Check(err)
		return VerifyChallengeResult{}, platform.NewError(platform.CodeValidation, false, "挑战证明不正确")
	}
	// 外部调用期间可能产生ban，成功证明不能绕过新AI禁令。
	signals, err := LoadSignals(t.ctx, op, LoadSignalsInput{SubjectKey: row.subject, Action: "qa.ask", NowMs: t.now.UnixMilli()})
	try.Check(err)
	try.RejectIf(signals.ActiveBan, platform.CodeForbidden, false, "该网络AI功能暂被限制")
	expires := t.now.Add(10 * time.Minute)
	_, err = t.tx.ExecContext(t.ctx, `UPDATE guard_challenges SET state='consumed' WHERE challenge_id=? AND site_id=? AND data_epoch=? AND state='issued' AND attempts=?`, row.id, t.site, op.DataEpoch, current.attempts)
	try.Replace(err, loginDBError)
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_subjects(site_id,data_epoch,subject_key,session_key,network_key,challenge_passed_until_ns,model_verdict,questions_since_challenge,challenge_level,suspicious_until_ns,updated_at_ns)
  SELECT site_id,data_epoch,?,?,network_key,?,model_verdict,0,?,suspicious_until_ns,? FROM guard_subjects WHERE site_id=? AND data_epoch=? AND subject_key=?
  ON CONFLICT(site_id,data_epoch,subject_key) DO UPDATE SET challenge_passed_until_ns=excluded.challenge_passed_until_ns,questions_since_challenge=0,challenge_level=excluded.challenge_level,updated_at_ns=excluded.updated_at_ns`, subject, session, expires.UnixNano(), row.difficulty, t.now.UnixNano(), t.site, op.DataEpoch, row.subject)
	try.Replace(err, loginDBError)
	if subject != row.subject {
		_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_network_aliases(site_id,data_epoch,subject_key,network_key,last_seen_at_ns)
   SELECT site_id,data_epoch,?,network_key,? FROM guard_network_aliases WHERE site_id=? AND data_epoch=? AND subject_key=?`, subject, t.now.UnixNano(), t.site, op.DataEpoch, row.subject)
		try.Replace(err, loginDBError)
	}
	expiry := expires.Format(time.RFC3339Nano)
	token, err := serviceauth.SignGuardSession(t.runtime.SigningKey, platform.GuardSessionClaims{SubjectID: subject, SiteID: t.site, DataEpoch: op.DataEpoch, ExpiresAt: expiry, SessionID: sessionID})
	try.Check(err)
	err = t.commit()
	try.Check(err)
	return VerifyChallengeResult{PassedToken: token, ExpiresAt: expiry}, nil
}

func readChallengeRecord(t *guardTransaction, id string) (_ challengeRecord, caught error) {
	defer try.Return(&caught)
	var row challengeRecord
	err := t.tx.QueryRowContext(t.ctx, `SELECT challenge_id,subject_key,session_key,request_id,input_hash,method,difficulty,nonce_hash,expires_at_ns,created_at_ns,state,attempts FROM guard_challenges WHERE challenge_id=? AND site_id=? AND data_epoch=?`, id, t.site, t.op.DataEpoch).Scan(&row.id, &row.subject, &row.session, &row.request, &row.inputHash, &row.method, &row.difficulty, &row.nonceHash, &row.expires, &row.created, &row.state, &row.attempts)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "挑战不存在")
	try.Replace(err, loginDBError)
	return row, nil
}
func readChallengeSnapshot(ctx context.Context, op OperationContext, id string) (_ challengeRecord, _ GuardRuntime, _ string, caught error) {
	defer try.Return(&caught)
	t := try.Value(beginGuardTransaction(ctx, op, false))
	defer t.close()
	row := try.Value(readChallengeRecord(t, id))
	return row, t.runtime, t.site, nil
}
func checkIssuedChallenge(row challengeRecord, now time.Time) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(row.state == "consumed", platform.CodeConflict, false, "挑战已经消费")
	try.RejectIf(row.state != "issued" || row.expires <= now.UnixNano(), platform.CodeStaleResult, false, "挑战已过期")
	try.RejectIf(row.attempts >= 5, platform.CodeConflict, false, "挑战失败次数已满，请取得新挑战")
	return nil
}
func challengeNonce(runtime GuardRuntime, site, epoch string, row challengeRecord) (string, error) {
	payload, _ := platform.CanonicalJSON(map[string]string{"challengeId": row.id, "siteId": site, "dataEpoch": epoch, "subjectKey": row.subject, "requestId": row.request, "method": row.method})
	keys := append([]platform.SigningKey{runtime.BudgetKey}, runtime.PreviousBudgetKeys...)
	for _, key := range keys {
		nonce, err := serviceauth.PrivateOperationDigest(key, "guard.challenge.v1", payload)
		if err != nil {
			return "", err
		}
		if row.nonceHash == "" || platform.HashBytes([]byte(nonce)) == row.nonceHash {
			return nonce, nil
		}
	}
	return "", platform.NewError(platform.CodeVersionMismatch, false, "挑战预算key过渡材料缺失")
}
func challengeResult(runtime GuardRuntime, row challengeRecord, nonce string) IssueChallengeResult {
	siteKey := ""
	if row.method == "turnstile" {
		siteKey = runtime.Turnstile.SiteKey
	}
	return IssueChallengeResult{ChallengeID: row.id, Nonce: nonce, Difficulty: row.difficulty, ExpiresAt: time.Unix(0, row.expires).UTC().Format(time.RFC3339Nano), Method: row.method, SiteKey: siteKey, Interactive: row.difficulty == 22}
}

// TurnstileConfig 仅可信装配提供；secret仅外部引用，不随业务快照导出。
type TurnstileConfig struct {
	SiteKey          string
	SecretRef        string
	ExpectedHostname string
	Client           *http.Client
}
type VerifyExternalChallengeInput struct {
	ResponseToken  string
	ExpectedAction string
	SubjectKey     string
	ChallengeID    string
}
type VerifyExternalChallengeResult struct{ Valid bool }

// VerifyExternalChallenge 根据供应方公开协议编写，不包含第三方实现代码。
// 协议来源：https://developers.cloudflare.com/turnstile/get-started/server-side-validation/
func VerifyExternalChallenge(ctx context.Context, op OperationContext, in VerifyExternalChallengeInput) (_ VerifyExternalChallengeResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.Turnstile.SiteKey == "" || runtime.Turnstile.SecretRef == "" || runtime.Turnstile.ExpectedHostname == "", platform.CodeDependencyUnavailable, true, "外部挑战配置未装配")
	if len(in.ResponseToken) == 0 || len(in.ResponseToken) > 2048 {
		return VerifyExternalChallengeResult{Valid: false}, nil
	}
	secret, err := os.ReadFile(runtime.Turnstile.SecretRef)
	try.RejectIf(err != nil || len(strings.TrimSpace(string(secret))) == 0, platform.CodeDependencyUnavailable, true, "外部挑战密钥引用不可用")
	work, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	// 固定HTTPS供应方地址，不接请求或配置中的任意回调URL；不传原IP。
	form := url.Values{"secret": {strings.TrimSpace(string(secret))}, "response": {in.ResponseToken}}
	request, err := http.NewRequestWithContext(work, http.MethodPost, "https://challenges.cloudflare.com/turnstile/v0/siteverify", strings.NewReader(form.Encode()))
	try.RejectIf(err != nil, platform.CodeInternal, false, "外部挑战请求构造失败")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := http.Client{}
	if runtime.Turnstile.Client != nil {
		client = *runtime.Turnstile.Client
	}
	client.Timeout = 2500 * time.Millisecond
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "外部挑战验证暂不可用")
	defer response.Body.Close()
	try.RejectIf(response.StatusCode != http.StatusOK, platform.CodeDependencyUnavailable, true, "外部挑战验证暂不可用")
	raw, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	try.RejectIf(err != nil || len(raw) > 65536, platform.CodeDependencyUnavailable, true, "外部挑战响应不可用")
	var result struct {
		Success     bool   `json:"success"`
		Hostname    string `json:"hostname"`
		Action      string `json:"action"`
		CData       string `json:"cdata"`
		ChallengeTS string `json:"challenge_ts"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil, platform.CodeDependencyUnavailable, true, "外部挑战响应不可用")
	if !result.Success {
		return VerifyExternalChallengeResult{Valid: false}, nil
	}
	issued, err := time.Parse(time.RFC3339, result.ChallengeTS)
	now := time.Now().UTC()
	valid := err == nil && !issued.After(now) && now.Sub(issued) <= 5*time.Minute && result.Hostname == runtime.Turnstile.ExpectedHostname && result.Action == in.ExpectedAction && result.CData == in.ChallengeID
	return VerifyExternalChallengeResult{Valid: valid}, nil
}

type VerifyPoWInput struct {
	Nonce      string
	Solution   string
	Difficulty int
}
type VerifyPoWResult struct{ Valid bool }

// VerifyPoW 只计算一次SHA256；求解循环由浏览器现有worker拥有。
func VerifyPoW(ctx context.Context, op OperationContext, in VerifyPoWInput) (VerifyPoWResult, error) {
	if len(in.Solution) == 0 || len(in.Solution) > 64 {
		return VerifyPoWResult{Valid: false}, nil
	}
	for _, b := range []byte(in.Solution) {
		if b < 33 || b > 126 {
			return VerifyPoWResult{Valid: false}, nil
		}
	}
	digest := sha256.Sum256([]byte(in.Nonce + ":" + in.Solution))
	for bit := 0; bit < in.Difficulty; bit++ {
		if digest[bit/8]&(1<<uint(7-bit%8)) != 0 {
			return VerifyPoWResult{Valid: false}, nil
		}
	}
	return VerifyPoWResult{Valid: true}, nil
}
