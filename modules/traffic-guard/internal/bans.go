package trafficguard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

type CreateBanInput struct {
	IP         string `json:"ip"`
	Scope      string `json:"-"`
	TTLSeconds int64  `json:"ttlSeconds"`
	ReasonCode string `json:"reasonCode"`
	DataEpoch  string `json:"-"`
}
type CreateBanResult struct {
	BanID    string `json:"banId"`
	Revision int64  `json:"revision"`
}
type RevokeBanInput struct {
	BanID            string
	ExpectedRevision int64
	DataEpoch        string
}
type RevokeBanResult struct {
	Revision int64  `json:"revision"`
	State    string `json:"state"`
}
type ListBansInput struct {
	Cursor    string
	Limit     int
	DataEpoch string
}
type BanRecord struct {
	IP         string `json:"ip"`
	BanID      string `json:"banId"`
	SubjectRef string `json:"subjectRef"`
	Scope      string `json:"scope"`
	ReasonCode string `json:"reasonCode"`
	StartsAt   string `json:"startsAt"`
	ExpiresAt  string `json:"expiresAt"`
	State      string `json:"state"`
	Revision   int64  `json:"revision"`
}
type ListBansResult struct {
	BanIDs     []string    `json:"banIds"`
	Items      []BanRecord `json:"items"`
	NextCursor string      `json:"nextCursor"`
}

// CreateBan 按单个IP和时长限制AI问答，不影响公开阅读和管理员登录。
func CreateBan(ctx context.Context, op OperationContext, in CreateBanInput) (_ CreateBanResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeGuardManagement(ctx, op, "createBan"))
	peer, err := netip.ParseAddr(in.IP)
	try.RejectIf(err != nil || peer.Zone() != "", platform.CodeValidation, false, "请输入单个IPv4或IPv6地址")
	in.IP = peer.Unmap().String()
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	var result CreateBanResult
	if found, err := readGuardReceipt(t, "ban.create", in, &result); err != nil {
		return CreateBanResult{}, err
	} else if found {
		return result, nil
	}
	ttl := in.TTLSeconds
	if ttl == 0 {
		ttl = 600
	}
	try.RejectIf(ttl < 1 || ttl > 2592000 || (in.ReasonCode != "manual" && in.ReasonCode != "abuse"), platform.CodeValidation, false, "INVALID_BAN")
	result, err = createIPBan(t, in.IP, ttl, in.ReasonCode)
	try.Check(err)
	err = saveGuardReceipt(t, "ban.create", in, result)
	try.Check(err)
	err = t.commit()
	try.Check(err)
	return result, nil
}

func RevokeBan(ctx context.Context, op OperationContext, in RevokeBanInput) (_ RevokeBanResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeGuardManagement(ctx, op, "revokeBan"))
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	var result RevokeBanResult
	if found, err := readGuardReceipt(t, "ban.revoke", in, &result); err != nil {
		return RevokeBanResult{}, err
	} else if found {
		return result, nil
	}
	var state string
	var revision int64
	err = t.tx.QueryRowContext(t.ctx, `SELECT state,revision FROM guard_bans WHERE ban_id=? AND site_id=? AND data_epoch=?`, in.BanID, t.site, op.DataEpoch).Scan(&state, &revision)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "禁令不存在")
	try.Replace(err, loginDBError)
	try.RejectIf(revision != in.ExpectedRevision || state != "active" || revision == 9223372036854775807, platform.CodeVersionMismatch, false, "禁令状态或修订已变化")
	result = RevokeBanResult{Revision: revision + 1, State: "revoked"}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE guard_bans SET state='revoked',revision=? WHERE ban_id=? AND site_id=? AND data_epoch=? AND revision=?`, result.Revision, in.BanID, t.site, op.DataEpoch, revision)
	try.Replace(err, loginDBError)
	err = saveGuardReceipt(t, "ban.revoke", in, result)
	try.Check(err)
	err = enqueueGuardEvent(t, "traffic-guard.ban-changed.v1", in.BanID, result.Revision, map[string]any{"banId": in.BanID, "banRevision": result.Revision, "state": result.State})
	try.Check(err)
	err = t.commit()
	try.Check(err)
	return result, nil
}

func ListBans(ctx context.Context, op OperationContext, in ListBansInput) (_ ListBansResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeGuardManagement(ctx, op, "listBans"))
	t := try.Value(beginGuardTransaction(ctx, op, false))
	defer t.close()
	limit := in.Limit
	if limit == 0 {
		limit = 20
	}
	try.RejectIf(limit < 1 || limit > 100, platform.CodeValidation, false, "INVALID_LIMIT")
	scope := "guard.bans:" + t.site + ":" + op.DataEpoch + ":" + op.Actor.SubjectID
	after := ""
	if in.Cursor != "" {
		raw := try.Value(serviceauth.VerifyCursor(t.runtime.SigningKey, scope, in.Cursor))
		try.RejectIf(json.Unmarshal(raw, &after) != nil, platform.CodeValidation, false, "INVALID_CURSOR")
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT ban_id,network_key,scope,reason_code,starts_at_ns,expires_at_ns,state,revision,ip FROM guard_bans
  WHERE site_id=? AND data_epoch=? AND ban_id>? ORDER BY ban_id LIMIT ?`, t.site, op.DataEpoch, after, limit+1)
	try.Replace(err, loginDBError)
	defer rows.Close()
	items := make([]BanRecord, 0, limit+1)
	for rows.Next() {
		var item BanRecord
		var starts, expires int64
		if rows.Scan(&item.BanID, &item.SubjectRef, &item.Scope, &item.ReasonCode, &starts, &expires, &item.State, &item.Revision, &item.IP) != nil {
			return ListBansResult{}, loginDBError()
		}
		item.StartsAt = time.Unix(0, starts).UTC().Format(time.RFC3339Nano)
		item.ExpiresAt = time.Unix(0, expires).UTC().Format(time.RFC3339Nano)
		items = append(items, item)
	}
	if rows.Err() != nil {
		return ListBansResult{}, loginDBError()
	}
	result := ListBansResult{BanIDs: []string{}, Items: items, NextCursor: ""}
	if len(items) > limit {
		result.Items = items[:limit]
		raw, _ := json.Marshal(result.Items[limit-1].BanID)
		result.NextCursor, err = serviceauth.SignCursor(t.runtime.SigningKey, scope, raw)
		try.Check(err)
	}
	for _, item := range result.Items {
		result.BanIDs = append(result.BanIDs, item.BanID)
	}
	return result, nil
}

// bindAdmissionIP 只接受portal签名的连接地址；不把IPv6前缀作为封禁对象。
func bindAdmissionIP(ctx context.Context, op OperationContext, subject, raw string) (_ string, caught error) {
	defer try.Return(&caught)
	peer, err := netip.ParseAddr(raw)
	try.RejectIf(err != nil || peer.Zone() != "", platform.CodeValidation, false, "准入连接地址不合法")
	ip := peer.Unmap().String()
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	_, err = t.tx.ExecContext(t.ctx, `UPDATE guard_subjects SET ip=? WHERE site_id=? AND data_epoch=? AND subject_key=?`, ip, t.site, op.DataEpoch, subject)
	try.Replace(err, loginDBError)
	var banned int
	err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM guard_bans WHERE site_id=? AND data_epoch=? AND ip=? AND state='active' AND expires_at_ns>?`, t.site, op.DataEpoch, ip, t.now.UnixNano()).Scan(&banned)
	try.Replace(err, loginDBError)
	err = t.commit()
	try.Check(err)
	try.RejectIf(banned > 0, platform.CodeForbidden, false, "该IP的AI功能暂被封禁")
	return ip, nil
}

// storeAdmissionIP 固定本次许可的连接IP，之后上报与撤销均按这份记录，不跟随会话的后续连接变化。
func storeAdmissionIP(ctx context.Context, op OperationContext, admissionID, ip string) (caught error) {
	defer try.Return(&caught)
	t := try.Value(beginGuardTransaction(ctx, op, true))
	defer t.close()
	result, err := t.tx.ExecContext(t.ctx, `UPDATE guard_permits SET ip=? WHERE admission_id=? AND site_id=? AND data_epoch=? AND request_id=? AND (ip='' OR ip=?)`, ip, admissionID, t.site, op.DataEpoch, op.RootOperationID, ip)
	try.Replace(err, loginDBError)
	changed, _ := result.RowsAffected()
	try.RejectIf(changed != 1, platform.CodeConflict, false, "本次准入已绑定其他连接IP")
	var banned int
	err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM guard_bans WHERE site_id=? AND data_epoch=? AND ip=? AND state='active' AND expires_at_ns>?`, t.site, op.DataEpoch, ip, t.now.UnixNano()).Scan(&banned)
	try.Replace(err, loginDBError)
	if banned > 0 {
		err = revokeIPPermits(t, ip)
		try.Check(err)
	}
	err = t.commit()
	try.Check(err)
	try.RejectIf(banned > 0, platform.CodeForbidden, false, "该IP的AI功能暂被封禁")
	return nil
}

func revokeIPPermits(t *guardTransaction, ip string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE guard_permits SET state='revoked',revision=revision+1 WHERE site_id=? AND data_epoch=? AND state='active' AND owner_caller='qa' AND ip=?`, t.site, t.op.DataEpoch, ip)
	if err != nil {
		return loginDBError()
	}
	return nil
}

func createIPBan(t *guardTransaction, ip string, ttl int64, reason string) (CreateBanResult, error) {
	result := CreateBanResult{BanID: platform.NewIdentifier(), Revision: 1}
	network, err := serviceauth.PrivateOperationDigest(t.runtime.BudgetKey, "guard.ip-ban.v1", []byte(t.site+":"+ip))
	if err != nil {
		return result, err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_bans(ban_id,site_id,data_epoch,network_key,scope,reason_code,starts_at_ns,expires_at_ns,state,revision,ip) VALUES(?,?,?,?,'ai',?,?,?,'active',1,?)`, result.BanID, t.site, t.op.DataEpoch, network, reason, t.now.UnixNano(), t.now.Add(time.Duration(ttl)*time.Second).UnixNano(), ip)
	if err != nil {
		return result, loginDBError()
	}
	if err = revokeIPPermits(t, ip); err != nil {
		return result, err
	}
	if err = enqueueGuardEvent(t, "traffic-guard.ban-changed.v1", result.BanID, 1, map[string]any{"banId": result.BanID, "banRevision": int64(1), "state": "active"}); err != nil {
		return result, err
	}
	return result, nil
}

type DeriveSubjectInput struct {
	VisitorToken string
	SiteID       string
	KeyEpoch     string
}
type DeriveSubjectResult struct {
	SubjectKey string
	NetworkKey string
	SessionKey string
	SessionID  string
}

// DeriveSubject 不重新解析代理链；只用公共入口已签名的30日网络预算作用域。
func DeriveSubject(ctx context.Context, op OperationContext, in DeriveSubjectInput) (_ DeriveSubjectResult, caught error) {
	defer try.Return(&caught)
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.BudgetKey.KeyID == "" || len(op.NetworkBudgetScopes) == 0, platform.CodeDependencyUnavailable, true, "可信网络或独立预算key未装配")
	try.RejectIf(op.CallerService != "portal" || in.SiteID != op.Actor.SiteID || in.KeyEpoch != runtime.BudgetKey.KeyID, platform.CodeForbidden, false, "匿名作用域只接受可信入口")
	sessionID := ""
	material := "anonymous:" + op.NetworkBudgetScopes[0]
	expectedSubject := ""
	if in.VisitorToken != "" {
		claims := try.Value(serviceauth.VerifyGuardSession(runtime.Anchors, in.VisitorToken))
		try.RejectIf(claims.SiteID != op.Actor.SiteID || claims.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "访客证明不属于当前站点代次")
		sessionID = claims.SessionID
		material = sessionID
		expectedSubject = claims.SubjectID
	}
	subject, session, err := deriveSessionScopes(runtime, op.Actor.SiteID, material, expectedSubject)
	try.Check(err)
	t, err := beginGuardTransaction(ctx, op, true)
	try.Check(err)
	defer t.close()
	if sessionID != "" {
		var stored string
		err = t.tx.QueryRowContext(t.ctx, `SELECT session_key FROM guard_subjects WHERE site_id=? AND data_epoch=? AND subject_key=?`, t.site, op.DataEpoch, subject).Scan(&stored)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeUnauthenticated, false, "访客证明的本域状态不存在，请重新验证")
		try.Replace(err, loginDBError)
		try.RejectIf(stored != session, platform.CodeIntegrityError, false, "匿名会话scope与持久身份不一致")
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_subjects(site_id,data_epoch,subject_key,session_key,network_key,updated_at_ns)
  VALUES(?,?,?,?,?,?) ON CONFLICT(site_id,data_epoch,subject_key) DO UPDATE SET network_key=excluded.network_key,updated_at_ns=excluded.updated_at_ns`, t.site, op.DataEpoch, subject, session, op.NetworkBudgetScopes[0], t.now.UnixNano())
	try.Replace(err, loginDBError)
	_, err = t.tx.ExecContext(t.ctx, `DELETE FROM guard_network_aliases WHERE site_id=? AND data_epoch=? AND subject_key=?`, t.site, op.DataEpoch, subject)
	try.Replace(err, loginDBError)
	seen := map[string]bool{}
	for _, network := range op.NetworkBudgetScopes {
		if seen[network] {
			continue
		}
		seen[network] = true
		_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guard_network_aliases(site_id,data_epoch,subject_key,network_key,last_seen_at_ns) VALUES(?,?,?,?,?)`, t.site, op.DataEpoch, subject, network, t.now.UnixNano())
		try.Replace(err, loginDBError)
	}
	err = t.commit()
	try.Check(err)
	return DeriveSubjectResult{SubjectKey: subject, NetworkKey: op.NetworkBudgetScopes[0], SessionKey: session, SessionID: sessionID}, nil
}

// deriveSessionScopes 保留前期预算key验证旧会话，绝不因服务签名key轮换重置预算身份。
func deriveSessionScopes(runtime GuardRuntime, site, sessionID, expectedSubject string) (_ string, _ string, caught error) {
	defer try.Return(&caught)
	payload, _ := platform.CanonicalJSON(map[string]string{"siteId": site, "sessionId": sessionID})
	keys := append([]platform.SigningKey{runtime.BudgetKey}, runtime.PreviousBudgetKeys...)
	for _, key := range keys {
		subject := try.Value(serviceauth.PrivateOperationDigest(key, "guard.subject.v1", payload))
		if expectedSubject != "" && subject != expectedSubject {
			continue
		}
		session := try.Value(serviceauth.PrivateOperationDigest(key, "guard.session.v1", payload))
		return subject, session, nil
	}
	return "", "", platform.NewError(platform.CodeVersionMismatch, false, "旧会话预算key过渡材料未保留")
}
