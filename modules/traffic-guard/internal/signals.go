package trafficguard

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

type LoadSignalsInput struct {
	SubjectKey string
	Action     string
	NowMs      int64
}
type LoadSignalsResult struct {
	Denials10m           int64
	ChallengePassed      bool
	ActiveBan            bool
	ExactRepeatCount     int64
	SimilarityScore      *int64
	RegularIntervalCount int64
	ModelVerdict         string
}

// LoadSignals 在同一快照中读取匿名信号；已过期ban不依赖异步sweeper才失效。
func LoadSignals(ctx context.Context, op OperationContext, in LoadSignalsInput) (_ LoadSignalsResult, caught error) {
	defer try.Return(&caught)
	t, err := beginGuardTransaction(ctx, op, false)
	try.Check(err)
	defer t.close()
	var session, verdict string
	var passedUntil, suspiciousUntil int64
	var count, level int
	err = t.tx.QueryRowContext(t.ctx, `SELECT session_key,model_verdict,challenge_passed_until_ns,questions_since_challenge,challenge_level,suspicious_until_ns
  FROM guard_subjects WHERE site_id=? AND data_epoch=? AND subject_key=?`, t.site, op.DataEpoch, in.SubjectKey).Scan(&session, &verdict, &passedUntil, &count, &level, &suspiciousUntil)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "匿名主体不存在")
	try.Replace(err, loginDBError)
	now := time.UnixMilli(in.NowMs)
	if suspiciousUntil > now.UnixNano() {
		verdict = "suspicious"
	}
	if verdict == "suspicious" && suspiciousUntil <= now.UnixNano() {
		verdict = "normal"
	}
	required := 18
	if verdict == "suspicious" {
		required = 22
	}
	result := LoadSignalsResult{ModelVerdict: verdict, ChallengePassed: passedUntil > now.UnixNano() && level >= required && (verdict != "suspicious" || count < 5)}
	var bans int
	err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM guard_bans WHERE site_id=? AND data_epoch=? AND scope='ai' AND state='active'
  AND starts_at_ns<=? AND expires_at_ns>? AND network_key IN
  (SELECT network_key FROM guard_network_aliases WHERE site_id=? AND data_epoch=? AND subject_key=?)`, t.site, op.DataEpoch, now.UnixNano(), now.UnixNano(), t.site, op.DataEpoch, in.SubjectKey).Scan(&bans)
	try.Replace(err, loginDBError)
	result.ActiveBan = bans > 0
	if verdict == "abuse" && !result.ActiveBan {
		result.ModelVerdict = "normal"
	}
	err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM guard_risk_events WHERE site_id=? AND data_epoch=? AND action=? AND occurred_at_ns>?
  AND network_key IN (SELECT network_key FROM guard_network_aliases WHERE site_id=? AND data_epoch=? AND subject_key=?)`, t.site, op.DataEpoch, in.Action, now.Add(-10*time.Minute).UnixNano(), t.site, op.DataEpoch, in.SubjectKey).Scan(&result.Denials10m)
	try.Replace(err, loginDBError)
	var similarity sql.NullInt64
	err = t.tx.QueryRowContext(t.ctx, `SELECT MAX(similarity_score) FROM guard_question_signals WHERE site_id=? AND data_epoch=? AND session_key=? AND occurred_at_ns>?`, t.site, op.DataEpoch, session, now.Add(-10*time.Minute).UnixNano()).Scan(&similarity)
	try.Replace(err, loginDBError)
	if similarity.Valid {
		value := similarity.Int64
		result.SimilarityScore = &value
	}
	for _, metric := range []struct {
		column string
		target *int64
	}{{"question_hash", &result.ExactRepeatCount}, {"interval_ms", &result.RegularIntervalCount}} {
		// 列名只取本文件固定两项，不拼入调用方字段或任意SQL。
		query := `SELECT COALESCE(MAX(n),0) FROM (SELECT COUNT(*) n FROM guard_question_signals WHERE site_id=? AND data_epoch=? AND session_key=? AND occurred_at_ns>? AND ` + metric.column + ` IS NOT NULL GROUP BY ` + metric.column + `)`
		if t.tx.QueryRowContext(t.ctx, query, t.site, op.DataEpoch, session, now.Add(-10*time.Minute).UnixNano()).Scan(metric.target) != nil {
			return LoadSignalsResult{}, loginDBError()
		}
	}
	return result, nil
}

type ReportQuestionSignalsInput struct {
	SessionKey      string `json:"sessionKey"`
	NetworkKey      string `json:"networkKey"`
	QuestionHash    string `json:"questionHash"`
	SimilarityScore *int64 `json:"similarityScore,omitempty"`
	IntervalMs      *int64 `json:"intervalMs,omitempty"`
	ModelVerdict    string `json:"modelVerdict"`
	DataEpoch       string `json:"-"`
}
type ReportQuestionSignalsResult struct {
	Decision     string `json:"decision"`
	BanExpiresAt string `json:"banExpiresAt,omitempty"`
}

// ReportQuestionSignals 只接收QA主Agent的滥用信号，不重新调用模型，不持久问题正文。
func ReportQuestionSignals(ctx context.Context, op OperationContext, in ReportQuestionSignalsInput) (_ ReportQuestionSignalsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "qa", platform.CodeForbidden, false, "仅QA可提交既有风险信号")
	t := try.Value(beginGuardTransaction(ctx, op, true))
	defer t.close()
	originalOperation := t.op.OperationID
	t.op.OperationID = op.RootOperationID
	var result ReportQuestionSignalsResult
	found, err := readGuardReceipt(t, "signals.report", in, &result)
	t.op.OperationID = originalOperation
	try.Check(err)
	if found {
		return result, nil
	}
	var subject, ip string
	err = t.tx.QueryRowContext(t.ctx, `SELECT subject_key,ip FROM guard_permits WHERE site_id=? AND data_epoch=? AND owner_caller='qa' AND action='qa.ask' AND request_id=? AND session_key=? AND network_key=? AND ip<>''`, t.site, op.DataEpoch, op.RootOperationID, in.SessionKey, in.NetworkKey).Scan(&subject, &ip)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "已验证匿名会话与网络引用不存在")
	try.Replace(err, loginDBError)
	digest, _ := platform.CanonicalJSON(in)
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_question_signals(signal_id,site_id,data_epoch,question_operation_id,input_hash,session_key,network_key,question_hash,similarity_score,interval_ms,model_verdict,occurred_at_ns,ip)
  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, platform.NewIdentifier(), t.site, op.DataEpoch, op.RootOperationID, platform.HashBytes(digest), in.SessionKey, in.NetworkKey, in.QuestionHash, in.SimilarityScore, in.IntervalMs, in.ModelVerdict, t.now.UnixNano(), ip)
	try.Replace(err, loginDBError)
	suspiciousUntil := int64(0)
	if in.ModelVerdict != "normal" {
		suspiciousUntil = t.now.Add(10 * time.Minute).UnixNano()
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE guard_subjects SET model_verdict=?,
  suspicious_until_ns=MAX(suspicious_until_ns,?),updated_at_ns=? WHERE site_id=? AND data_epoch=? AND subject_key=?`, in.ModelVerdict, suspiciousUntil, t.now.UnixNano(), t.site, op.DataEpoch, subject)
	try.Replace(err, loginDBError)
	result = ReportQuestionSignalsResult{Decision: "allow", BanExpiresAt: ""}
	var attacks int
	err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(DISTINCT question_operation_id) FROM guard_question_signals WHERE site_id=? AND data_epoch=? AND ip=? AND model_verdict='abuse' AND occurred_at_ns>?`, t.site, op.DataEpoch, ip, t.now.Add(-10*time.Minute).UnixNano()).Scan(&attacks)
	try.Replace(err, loginDBError)
	if in.ModelVerdict == "abuse" && attacks >= 3 {
		_, err = createIPBan(t, ip, 600, "abuse")
		try.Check(err)
		result.Decision = "deny"
		result.BanExpiresAt = t.now.Add(10 * time.Minute).Format(time.RFC3339Nano)
	}
	signals, err := LoadSignals(t.ctx, op, LoadSignalsInput{subject, "qa.ask", t.now.UnixMilli()})
	try.Check(err)
	policy, _, err := readGuardPolicy(t)
	try.Check(err)
	// 站点没开挑战时没有可通过的挑战，视同已通过（与准入判定一致），否则每个问题都会被要求验证。
	verdict := signals.ModelVerdict
	if verdict == "abuse" && attacks < 3 {
		verdict = "suspicious"
		_, err = t.tx.ExecContext(t.ctx, `UPDATE guard_subjects SET model_verdict='suspicious' WHERE site_id=? AND data_epoch=? AND subject_key=?`, t.site, op.DataEpoch, subject)
		try.Replace(err, loginDBError)
	}
	risk, err := ComputeRisk(t.ctx, op, ComputeRiskInput{Denials10m: signals.Denials10m, ChallengePassed: signals.ChallengePassed || !policy.ChallengeEnabled, ActiveBan: signals.ActiveBan, ExactRepeatCount: signals.ExactRepeatCount, SimilarityScore: signals.SimilarityScore, RegularIntervalCount: signals.RegularIntervalCount, ModelVerdict: verdict})
	try.Check(err)
	if result.BanExpiresAt == "" {
		result.Decision = risk.Decision
	}
	if signals.ActiveBan {
		var expires int64
		if t.tx.QueryRowContext(t.ctx, `SELECT MAX(expires_at_ns) FROM guard_bans WHERE site_id=? AND data_epoch=? AND state='active' AND expires_at_ns>? AND network_key IN (SELECT network_key FROM guard_network_aliases WHERE site_id=? AND data_epoch=? AND subject_key=?)`, t.site, op.DataEpoch, t.now.UnixNano(), t.site, op.DataEpoch, subject).Scan(&expires) != nil {
			return ReportQuestionSignalsResult{}, loginDBError()
		}
		result.BanExpiresAt = time.Unix(0, expires).UTC().Format(time.RFC3339Nano)
	}
	_, err = t.tx.ExecContext(t.ctx, `DELETE FROM guard_question_signals WHERE site_id=? AND data_epoch=? AND session_key=?
  AND signal_id NOT IN (SELECT signal_id FROM guard_question_signals WHERE site_id=? AND data_epoch=? AND session_key=? AND occurred_at_ns>?
  ORDER BY occurred_at_ns DESC,signal_id DESC LIMIT 8)`, t.site, op.DataEpoch, in.SessionKey, t.site, op.DataEpoch, in.SessionKey, t.now.Add(-10*time.Minute).UnixNano())
	try.Replace(err, loginDBError)
	if in.ModelVerdict != "normal" {
		_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_risk_events(event_id,site_id,data_epoch,action,decision,network_key,occurred_at_ns,ip) VALUES(?,?,?,'qa.agent',?,?,?,?)`, platform.NewIdentifier(), t.site, op.DataEpoch, result.Decision, in.NetworkKey, t.now.UnixNano(), ip)
		try.Replace(err, loginDBError)
	}
	t.op.OperationID = op.RootOperationID
	err = saveGuardReceipt(t, "signals.report", in, result)
	try.Check(err)
	t.op.OperationID = originalOperation
	err = t.commit()
	try.Check(err)
	return result, nil
}
