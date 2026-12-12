package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
	"nice-wiki/libs/platform/try"
)

// auditCursor 审计分页从快照上界往下翻（最新的在前）：Before 是下一页的开区间上界，After 是保留锚下界。
type auditCursor struct {
	After   int64  `json:"after"`
	Before  int64  `json:"before"`
	Upper   int64  `json:"upper"`
	Binding string `json:"binding"`
	Expires int64  `json:"expires"`
	Anchor  int64  `json:"anchor"`
}

// QueryPageStatistics 只读固定数据库快照，不把派生值当实时额度。
func QueryPageStatistics(ctx context.Context, op OperationContext, in QueryPageStatisticsInput) (_ QueryPageStatisticsResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	begin, end, granularity := try.Triple(pageInterval(ctx, op, rt, in))
	in.Granularity = granularity
	tx, err := rt.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, true, "开始统计读取失败")
	defer tx.Rollback()
	return readPageSnapshot(ctx, tx, op, in, begin, end, rt.CountingLocation)

}

// QueryAudits 的签名游标绑定身份/权限修订/站点/代次/筛选/页大小与固定上界。
func QueryAudits(ctx context.Context, op OperationContext, in QueryAuditsInput) (_ QueryAuditsResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	if in.Limit == 0 {
		in.Limit = 20
	}
	try.RejectIf(in.Limit < 1 || in.Limit > 100, platform.CodeValidation, false, "审计分页大小超出范围")
	try.RejectIf((in.From == "") != (in.To == ""), platform.CodeValidation, false, "审计日期范围必须完整同现")
	from, to := "", ""
	if in.From != "" {
		interval := try.Value(ValidateDateRange(ctx, op, ValidateDateRangeInput{From: in.From, To: in.To, MaxDays: 366}))
		begin, _ := time.Parse(time.RFC3339Nano, interval.FromUTC)
		end, _ := time.Parse(time.RFC3339Nano, interval.ToUTC)
		from = begin.Format(analyticsTimeLayout)
		to = end.Format(analyticsTimeLayout)
	}
	bindingRaw := try.Value(platform.CanonicalJSON([]any{op.Actor.SubjectID, op.Actor.SessionID, op.Actor.PermissionRevision, op.Actor.SessionRevision, op.Actor.SiteID, op.DataEpoch, in.Action, in.Limit, from, to}))
	binding := platform.HashBytes(bindingRaw)
	scope := "analytics.audits.v2:" + binding
	tx, err := rt.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, true, "开始审计快照失败")
	defer tx.Rollback()
	var anchor int64
	err = tx.QueryRowContext(ctx, "SELECT coalesce(max(last_seq),0) FROM audit_anchors").Scan(&anchor)
	try.Map(err, storageError)
	cursor := auditCursor{Binding: binding, Anchor: anchor, After: anchor, Expires: time.Now().UTC().Add(15 * time.Minute).Unix()}
	if in.Cursor == "" {
		err = tx.QueryRowContext(ctx, "SELECT coalesce(max(seq),0) FROM audit_records").Scan(&cursor.Upper)
		try.Map(err, storageError)
		if cursor.Upper < anchor {
			cursor.Upper = anchor
		}
		cursor.Before = cursor.Upper + 1
	} else {
		raw, verifyErr := serviceauth.VerifyCursor(rt.Key, scope, in.Cursor)
		try.RejectIf(verifyErr != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Binding != binding || cursor.Expires <= time.Now().UTC().Unix() || cursor.Anchor != anchor || cursor.After != anchor || cursor.Before <= anchor || cursor.Before > cursor.Upper+1, platform.CodeStaleResult, false, "审计游标过期、保留锚或身份筛选已经变化")
	}
	rows, err := tx.QueryContext(ctx, "SELECT seq,audit_id FROM audit_records WHERE seq>? AND seq<? AND (?='' OR action=?) AND (?='' OR occurred_at>=?) AND (?='' OR occurred_at<?) AND data_epoch=? ORDER BY seq DESC LIMIT ?", cursor.After, cursor.Before, in.Action, in.Action, from, from, to, to, op.DataEpoch, in.Limit+1)
	try.IO(err, platform.CodeInternal, true, "读取审计分页失败")
	defer rows.Close()
	result := QueryAuditsResult{AuditIDs: []string{}}
	var last int64
	hasMore := false
	for rows.Next() {
		var seq int64
		var id string
		err = rows.Scan(&seq, &id)
		try.IO(err, platform.CodeIntegrityError, false, "审计分页损坏")
		if int64(len(result.AuditIDs)) == in.Limit {
			hasMore = true
			break
		}
		last = seq
		result.AuditIDs = append(result.AuditIDs, id)
	}
	err = rows.Err()
	try.IO(err, platform.CodeInternal, true, "读取审计分页失败")
	if hasMore {
		cursor.Before = last
		raw := try.Value(platform.CanonicalJSON(cursor))
		result.NextCursor, err = serviceauth.SignCursor(rt.Key, scope, raw)
		try.Check(err)
	}
	return result, nil
}

// ReadAudit 同一快照核对本条内容hash与前驱链接，损坏只报告false。
func ReadAudit(ctx context.Context, op OperationContext, in ReadAuditInput) (_ ReadAuditResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	tx, err := rt.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, true, "开始审计读取失败")
	defer tx.Rollback()
	var seq int64
	var record AuditRecord
	err = tx.QueryRowContext(ctx, "SELECT seq,audit_id,actor_id,action,resource_ref,result_code,occurred_at,hash,previous_hash,metadata,hash_schema_version,producer,actor_kind,source_operation_id,origin_epoch,origin_site_id FROM audit_records WHERE audit_id=? AND data_epoch=?", in.AuditID, op.DataEpoch).Scan(&seq, &record.AuditID, &record.ActorID, &record.Action, &record.ResourceID, &record.ResultCode, &record.OccurredAt, &record.Hash, &record.PreviousHash, &record.Metadata, &record.SchemaVersion, &record.Producer, &record.ActorKind, &record.SourceOperationID, &record.OriginEpoch, &record.SiteID)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "审计引用不存在")
	try.IO(err, platform.CodeIntegrityError, false, "审计记录损坏")
	try.RejectIf(!platform.ValidHash(record.Hash) || !platform.ValidHash(record.PreviousHash), platform.CodeIntegrityError, false, "审计hash编码损坏")
	previous := strings.Repeat("0", 64)
	err = tx.QueryRowContext(ctx, "SELECT hash FROM audit_records WHERE seq<? ORDER BY seq DESC LIMIT 1", seq).Scan(&previous)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, "SELECT hash FROM audit_anchors WHERE last_seq<? ORDER BY last_seq DESC LIMIT 1", seq).Scan(&previous)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	}
	try.IO(err, platform.CodeInternal, true, "读取审计链前驱失败")
	hash, err := ComputeAuditHash(ctx, op, ComputeAuditHashInput{PreviousHash: record.PreviousHash, AuditJSON: record})
	try.Check(err)
	valid := hash.Hash == record.Hash && previous == record.PreviousHash
	safe, redactErr := RedactAuditMetadata(ctx, op, RedactAuditMetadataInput{Action: record.Action, Metadata: record.Metadata})
	if redactErr != nil {
		record.Metadata = ""
		valid = false
	} else {
		record.Metadata = safe.SafeMetadata
	}
	return ReadAuditResult{AuditJSON: record, ChainValid: valid}, nil
}

func readPageSnapshot(ctx context.Context, tx *sql.Tx, op OperationContext, in QueryPageStatisticsInput, begin, end time.Time, location *time.Location) (_ QueryPageStatisticsResult, caught error) {
	defer try.Return(&caught)
	result := QueryPageStatisticsResult{Rows: []StatisticRow{}, Granularity: in.Granularity, FromUTC: begin.UTC().Format(time.RFC3339Nano), ToUTC: end.UTC().Format(time.RFC3339Nano)}
	try.IO(tx.QueryRowContext(ctx, "SELECT coalesce((SELECT revision FROM aggregation_watermarks WHERE source='pages'),0),dropped FROM analytics_meta WHERE singleton=1").Scan(&result.Watermark, &result.DropCount), platform.CodeInternal, true, "读取统计水位失败")
	query := "SELECT hour,document_id,locale,views,visits FROM hourly_page_counts WHERE hour>=? AND hour<? AND (?='' OR locale=?) AND (?='' OR document_id=?) AND data_epoch=? ORDER BY hour,document_id,locale LIMIT 10001"
	args := []any{begin.UTC().Format(analyticsTimeLayout), end.UTC().Format(analyticsTimeLayout), in.Locale, in.Locale, in.DocumentID, in.DocumentID, op.DataEpoch}
	if in.Granularity == "day" {
		query = "SELECT day,document_id,locale,views,visits FROM daily_page_counts WHERE day>=? AND day<? AND timezone=? AND (?='' OR locale=?) AND (?='' OR document_id=?) AND data_epoch=? ORDER BY day,document_id,locale LIMIT 10001"
		args = []any{begin.In(location).Format("2006-01-02"), end.In(location).Format("2006-01-02"), location.String(), in.Locale, in.Locale, in.DocumentID, in.DocumentID, op.DataEpoch}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	try.IO(err, platform.CodeInternal, true, "查询访问汇总失败")
	defer rows.Close()
	for rows.Next() {
		var row StatisticRow
		err = rows.Scan(&row.PeriodStart, &row.DocumentID, &row.Locale, &row.Views, &row.Visits)
		try.IO(err, platform.CodeIntegrityError, false, "访问汇总损坏")
		if in.Granularity == "day" {
			day, parseErr := time.ParseInLocation("2006-01-02", row.PeriodStart, location)
			try.RejectIf(parseErr != nil, platform.CodeIntegrityError, false, "报表日期损坏")
			row.PeriodStart = day.UTC().Format(time.RFC3339Nano)
		}
		result.Rows = append(result.Rows, row)
	}
	err = rows.Err()
	try.IO(err, platform.CodeInternal, true, "读取访问汇总失败")
	try.RejectIf(len(result.Rows) > 10000, platform.CodeBudgetExceeded, false, "统计范围超过响应预算")

	return result, nil
}

// ValidateDateRange 返回左闭右开 UTC 区间；空区间使用最近七天。
func ValidateDateRange(ctx context.Context, op OperationContext, in ValidateDateRangeInput) (_ ValidateDateRangeResult, caught error) {
	defer try.Return(&caught)
	end := time.Now().UTC()
	var err error
	if in.To != "" {
		end, err = time.Parse(time.RFC3339Nano, in.To)
		try.RejectIf(err != nil, platform.CodeValidation, false, "查询结束时间不合法")
	}
	begin := end.AddDate(0, 0, -7)
	if in.From != "" {
		begin, err = time.Parse(time.RFC3339Nano, in.From)
		try.RejectIf(err != nil, platform.CodeValidation, false, "查询开始时间不合法")
	}
	days := in.MaxDays
	if days == 0 {
		days = 366
	}
	try.RejectIf(days < 1 || days > 366, platform.CodeValidation, false, "查询最大天数必须在1至366之间")
	try.RejectIf(!begin.Before(end) || end.Sub(begin) > time.Duration(days)*24*time.Hour, platform.CodeValidation, false, "查询范围超过允许区间")
	return ValidateDateRangeResult{FromUTC: begin.UTC().Format(time.RFC3339Nano), ToUTC: end.UTC().Format(time.RFC3339Nano)}, nil
}

// pageInterval只选择完整小时或唯一部署报表时区的日历桶，避免把部分桶计数冒充任意精确区间。
func pageInterval(ctx context.Context, op OperationContext, rt *Runtime, in QueryPageStatisticsInput) (_ time.Time, _ time.Time, _ string, caught error) {
	defer try.Return(&caught)
	kind := in.Granularity
	if kind == "" {
		kind = "hour"
	}
	try.RejectIf(kind != "hour" && kind != "day", platform.CodeValidation, false, "报表粒度不支持")
	location := time.UTC
	if kind == "day" {
		try.RejectIf(rt.CountingLocation == nil, platform.CodeDependencyUnavailable, true, "可信报表时区尚未配置")
		location = rt.CountingLocation
	}
	now := time.Now().In(location)
	end := now.Truncate(time.Hour)
	if kind == "day" {
		end = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	}
	var err error
	if in.To != "" {
		end, err = time.Parse(time.RFC3339Nano, in.To)
		try.RejectIf(err != nil, platform.CodeValidation, false, "报表结束时间不合法")
	}
	if kind == "day" {
		end = end.In(location)
	}
	begin := end.AddDate(0, 0, -7)
	if in.From != "" {
		begin, err = time.Parse(time.RFC3339Nano, in.From)
		try.RejectIf(err != nil, platform.CodeValidation, false, "报表开始时间不合法")
	}
	if kind == "hour" {
		try.RejectIf(!begin.Equal(begin.UTC().Truncate(time.Hour)) || !end.Equal(end.UTC().Truncate(time.Hour)), platform.CodeValidation, false, "小时报表范围必须对齐UTC整点")
		_, err = ValidateDateRange(ctx, op, ValidateDateRangeInput{From: begin.Format(time.RFC3339Nano), To: end.Format(time.RFC3339Nano), MaxDays: 366})
		try.Check(err)
	} else {
		begin = begin.In(location)
		end = end.In(location)
		try.RejectIf(begin.Hour() != 0 || begin.Minute() != 0 || begin.Second() != 0 || begin.Nanosecond() != 0 || end.Hour() != 0 || end.Minute() != 0 || end.Second() != 0 || end.Nanosecond() != 0 || !begin.Before(end) || end.After(begin.AddDate(0, 0, 366)), platform.CodeValidation, false, "日报范围必须对齐报表时区日界且不超过366个日历日")
	}
	return begin.UTC(), end.UTC(), kind, nil
}

type QaTotals struct {
	Completed         int64 `json:"completed"`
	Failed            int64 `json:"failed"`
	ExactCacheHits    int64 `json:"exactCacheHits"`
	SemanticCacheHits int64 `json:"semanticCacheHits"`
	Unanswered        int64 `json:"unanswered"`
}

// QueryContentGaps使用完整可信日历日，正文仍由qa自己的当前权限页面读取。
func QueryContentGaps(ctx context.Context, op OperationContext, in QueryContentGapsInput) (_ QueryContentGapsResult, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	try.RejectIf(rt.Authorize == nil, platform.CodeDependencyUnavailable, true, "问答资源权限客户端未装配")
	err = rt.Authorize(ctx, op, "qa.manage", "")
	try.Check(err)
	pageInput := QueryPageStatisticsInput{From: in.From, To: in.To, Granularity: "day", Actor: op.Actor, DataEpoch: op.DataEpoch}
	begin, end, _, err := pageInterval(ctx, op, rt, pageInput)
	try.Check(err)
	tx, err := rt.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Map(err, storageError)
	defer tx.Rollback()
	pages, err := readPageSnapshot(ctx, tx, op, pageInput, begin, end, rt.CountingLocation)
	try.Check(err)
	totals := map[string]StatisticRow{}
	for _, row := range pages.Rows {
		key := row.DocumentID + "\x00" + row.Locale
		sum := totals[key]
		sum.DocumentID = row.DocumentID
		sum.Locale = row.Locale
		sum.PeriodStart = begin.Format(time.RFC3339Nano)
		try.RejectIf(sum.Views > 9223372036854775807-row.Views || sum.Visits > 9223372036854775807-row.Visits, platform.CodeBudgetExceeded, false, "内容缺口计数超过精确整数预算")
		sum.Views += row.Views
		sum.Visits += row.Visits
		totals[key] = sum
	}
	result := QueryContentGapsResult{HotDocuments: []StatisticRow{}, UnansweredRecordIDs: []string{}, PageWatermark: pages.Watermark, FromUTC: begin.Format(time.RFC3339Nano), ToUTC: end.Format(time.RFC3339Nano)}
	for _, row := range totals {
		result.HotDocuments = append(result.HotDocuments, row)
	}
	sort.Slice(result.HotDocuments, func(i, j int) bool {
		a, b := result.HotDocuments[i], result.HotDocuments[j]
		if a.Views != b.Views {
			return a.Views > b.Views
		}
		if a.DocumentID != b.DocumentID {
			return a.DocumentID < b.DocumentID
		}
		return a.Locale < b.Locale
	})
	rows, err := tx.QueryContext(ctx, `SELECT record_id FROM unanswered_records WHERE occurred_at>=? AND occurred_at<? AND data_epoch=? ORDER BY occurred_at,record_id LIMIT 10001`, begin.Format(analyticsTimeLayout), end.Format(analyticsTimeLayout), rt.Epoch)
	try.Map(err, storageError)
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		result.UnansweredRecordIDs = append(result.UnansweredRecordIDs, id)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	try.Map(err, storageError)
	try.RejectIf(len(result.UnansweredRecordIDs) > 10000, platform.CodeBudgetExceeded, false, "无答案引用超过响应预算")
	dayBegin, dayEnd := begin.In(rt.CountingLocation).Format("2006-01-02"), end.In(rt.CountingLocation).Format("2006-01-02")
	rows, err = tx.QueryContext(ctx, `SELECT kind,count FROM qa_turn_counts WHERE day>=? AND day<? AND data_epoch=?`, dayBegin, dayEnd, rt.Epoch)
	try.Map(err, storageError)
	for rows.Next() {
		var kind string
		var count int64
		if err = rows.Scan(&kind, &count); err != nil {
			break
		}
		target := (*int64)(nil)
		switch kind {
		case "completed":
			target = &result.QaTotals.Completed
		case "cache.exact":
			target = &result.QaTotals.ExactCacheHits
		case "cache.semantic":
			target = &result.QaTotals.SemanticCacheHits
		case "answer.no_evidence", "answer.out_of_scope":
			target = &result.QaTotals.Unanswered
		default:
			if len(kind) >= 7 && kind[:7] == "failed." {
				target = &result.QaTotals.Failed
			}
		}
		if target != nil {
			if count < 0 || *target > 9223372036854775807-count {
				err = platform.NewError(platform.CodeIntegrityError, false, "问答计数超过精确整数预算")
				break
			}
			*target += count
		}
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	try.Map(err, storageError)
	err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT revision FROM aggregation_watermarks WHERE source='qa'),0),coalesce((SELECT updated_at FROM aggregation_watermarks WHERE source='qa'),'')`).Scan(&result.QaWatermark, &result.UpdatedAt)
	try.Map(err, storageError)
	return result, nil
}

type ListVisitorsInput struct {
	From, To, Cursor, VisitorID string
	Limit                       int
}
type VisitorSummary struct {
	VisitorID  string `json:"visitorId"`
	IP         string `json:"ip"`
	UserAgent  string `json:"userAgent"`
	Device     string `json:"device"`
	Browser    string `json:"browser"`
	OS         string `json:"os"`
	Country    string `json:"country"`
	FirstSeen  string `json:"firstSeen"`
	LastSeen   string `json:"lastSeen"`
	PageViews  int64  `json:"pageViews"`
	Activities int64  `json:"activities"`
}
type VisitorActivity struct {
	ID             string `json:"id"`
	DocumentID     string `json:"documentId"`
	Locale         string `json:"locale"`
	EventType      string `json:"eventType"`
	IP             string `json:"ip"`
	UserAgent      string `json:"userAgent"`
	OccurredAt     string `json:"occurredAt"`
	ReferrerDomain string `json:"referrerDomain"`
}
type VisitorPage struct {
	HasMore    bool   `json:"hasMore"`
	NextCursor string `json:"nextCursor,omitempty"`
}
type ListVisitorsResult struct {
	Visitors      []VisitorSummary  `json:"visitors"`
	Activities    []VisitorActivity `json:"activities"`
	TotalVisitors int64             `json:"totalVisitors"`
	PageViews     int64             `json:"pageViews"`
	PageInfo      VisitorPage       `json:"pageInfo"`
}

// ListVisitors 在同一快照按随机访客ID去重，跨页面和跨天均不叠加独立访客数。
func ListVisitors(ctx context.Context, op OperationContext, in ListVisitorsInput) (ListVisitorsResult, error) {
	result := ListVisitorsResult{Visitors: []VisitorSummary{}, Activities: []VisitorActivity{}}
	rt, err := runtimeFrom(ctx, op)
	if err != nil {
		return result, err
	}
	if rt.Authorize == nil {
		return result, platform.NewError(platform.CodeDependencyUnavailable, false, "统计授权未装配")
	}
	if err := rt.Authorize(ctx, op, "stats.read", "analytics.visitors"); err != nil {
		return result, err
	}
	from, e1 := time.Parse(time.RFC3339Nano, in.From)
	to, e2 := time.Parse(time.RFC3339Nano, in.To)
	if e1 != nil || e2 != nil || !from.Before(to) || to.Sub(from) > 31*24*time.Hour || in.Limit < 1 || in.Limit > 100 {
		return result, platform.NewError(platform.CodeValidation, false, "访客查询范围不合法")
	}
	start, end := from.UTC().Format(analyticsTimeLayout), to.UTC().Format(analyticsTimeLayout)
	actor := op.Actor
	actor.ExpiresAt = ""
	binding, _ := platform.CanonicalJSON(struct {
		Actor platform.AuthContext
		Epoch string
		Input ListVisitorsInput
	}{actor, op.DataEpoch, ListVisitorsInput{From: start, To: end, VisitorID: in.VisitorID, Limit: in.Limit}})
	scope := "analytics.visitors.v1:" + platform.HashBytes(binding)
	var after struct{ At, ID string }
	if in.Cursor != "" {
		raw, err := serviceauth.VerifyCursor(rt.Key, scope, in.Cursor)
		if err != nil {
			return result, err
		}
		if json.Unmarshal(raw, &after) != nil || after.At == "" || !platform.ValidIdentifier(after.ID) {
			return result, platform.NewError(platform.CodeValidation, false, "访客游标不合法")
		}
	}
	tx, err := rt.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, storageError(err)
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT visitor_id),COALESCE(SUM(event_type='page-view'),0) FROM visitor_activities WHERE data_epoch=? AND occurred_at>=? AND occurred_at<?`, op.DataEpoch, start, end).Scan(&result.TotalVisitors, &result.PageViews); err != nil {
		return result, storageError(err)
	}
	if in.VisitorID == "" {
		rows, err := tx.QueryContext(ctx, `WITH visitors AS (SELECT visitor_id,MIN(occurred_at) first_seen,MAX(occurred_at) last_seen,SUM(event_type='page-view') views,COUNT(*) activities FROM visitor_activities WHERE data_epoch=? AND occurred_at>=? AND occurred_at<? GROUP BY visitor_id) SELECT v.visitor_id,v.first_seen,v.last_seen,v.views,v.activities,a.ip,a.user_agent,a.country FROM visitors v JOIN visitor_activities a ON a.activity_id=(SELECT activity_id FROM visitor_activities WHERE data_epoch=? AND visitor_id=v.visitor_id AND occurred_at>=? AND occurred_at<? ORDER BY occurred_at DESC,activity_id DESC LIMIT 1) WHERE (?='' OR v.last_seen<? OR (v.last_seen=? AND v.visitor_id<?)) ORDER BY v.last_seen DESC,v.visitor_id DESC LIMIT ?`, op.DataEpoch, start, end, op.DataEpoch, start, end, after.At, after.At, after.At, after.ID, in.Limit+1)
		if err != nil {
			return result, storageError(err)
		}
		for rows.Next() {
			var v VisitorSummary
			if err = rows.Scan(&v.VisitorID, &v.FirstSeen, &v.LastSeen, &v.PageViews, &v.Activities, &v.IP, &v.UserAgent, &v.Country); err != nil {
				break
			}
			v.Device, v.Browser, v.OS = visitorDevice(v.UserAgent)
			result.Visitors = append(result.Visitors, v)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return result, storageError(err)
		}
		if len(result.Visitors) > in.Limit {
			result.PageInfo.HasMore = true
			result.Visitors = result.Visitors[:in.Limit]
			last := result.Visitors[in.Limit-1]
			after.At, after.ID = last.LastSeen, last.VisitorID
		}
	} else {
		rows, err := tx.QueryContext(ctx, `SELECT activity_id,document_id,locale,event_type,ip,user_agent,occurred_at,referrer_domain FROM visitor_activities WHERE data_epoch=? AND visitor_id=? AND occurred_at>=? AND occurred_at<? AND (?='' OR occurred_at<? OR (occurred_at=? AND activity_id<?)) ORDER BY occurred_at DESC,activity_id DESC LIMIT ?`, op.DataEpoch, in.VisitorID, start, end, after.At, after.At, after.At, after.ID, in.Limit+1)
		if err != nil {
			return result, storageError(err)
		}
		for rows.Next() {
			var a VisitorActivity
			if err = rows.Scan(&a.ID, &a.DocumentID, &a.Locale, &a.EventType, &a.IP, &a.UserAgent, &a.OccurredAt, &a.ReferrerDomain); err != nil {
				break
			}
			result.Activities = append(result.Activities, a)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return result, storageError(err)
		}
		if len(result.Activities) > in.Limit {
			result.PageInfo.HasMore = true
			result.Activities = result.Activities[:in.Limit]
			last := result.Activities[in.Limit-1]
			after.At, after.ID = last.OccurredAt, last.ID
		}
	}
	if result.PageInfo.HasMore {
		raw, _ := json.Marshal(after)
		result.PageInfo.NextCursor, err = serviceauth.SignCursor(rt.Key, scope, raw)
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

// 设备信息仅是User-Agent的可读摘要，不用于身份或授权。
func visitorDevice(agent string) (device, browser, os string) {
	a := strings.ToLower(agent)
	device = "desktop"
	if strings.Contains(a, "mobile") {
		device = "mobile"
	}
	if strings.Contains(a, "ipad") || strings.Contains(a, "tablet") {
		device = "tablet"
	}
	browser = "unknown"
	for _, b := range []struct{ key, name string }{{"edg/", "Edge"}, {"opr/", "Opera"}, {"firefox/", "Firefox"}, {"chrome/", "Chrome"}, {"safari/", "Safari"}} {
		if strings.Contains(a, b.key) {
			browser = b.name
			break
		}
	}
	os = "unknown"
	for _, v := range []struct{ key, name string }{{"windows", "Windows"}, {"android", "Android"}, {"iphone", "iOS"}, {"ipad", "iPadOS"}, {"macintosh", "macOS"}, {"linux", "Linux"}} {
		if strings.Contains(a, v.key) {
			os = v.name
			break
		}
	}
	return
}
