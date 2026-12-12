package analytics

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/audit"
	"nice-wiki/libs/platform/try"
)

// FlushBeacons只报告真实新增行；漏数无后续访问时也独立持久化。
func FlushBeacons(ctx context.Context, op OperationContext, in FlushBeaconsInput) (FlushBeaconsResult, error) {
	rt, err := runtimeFrom(ctx, op)
	if err != nil {
		return FlushBeaconsResult{}, err
	}
	rt.flushMu.Lock()
	defer rt.flushMu.Unlock()
	rt.mu.Lock()
	n := int(in.BatchSize)
	if n <= 0 || n > 500 {
		n = 500
	}
	if n > len(rt.queue) {
		n = len(rt.queue)
	}
	batch := append([]beaconRow(nil), rt.queue[:n]...)
	lost := rt.dropped
	rt.mu.Unlock()
	if n == 0 && lost == 0 {
		return FlushBeaconsResult{}, nil
	}
	work, _, tx, cancel, err := beginWrite(ctx, op)
	var persisted int64
	if err == nil {
		defer cancel()
		defer tx.Rollback()
		periods := map[string]string{}
		for _, b := range batch {
			var resultErr error
			result, resultErr := tx.ExecContext(work, `INSERT OR IGNORE INTO beacon_inbox VALUES(?,?,?,?,?,?,?,?,?,?,?)`, b.ID, b.DocumentID, b.Locale, b.EventType, b.Status/100, b.Bucket, b.DayHash, b.Source, b.Country, b.At, b.Epoch)
			if resultErr != nil {
				err = resultErr
				break
			}
			added, e := result.RowsAffected()
			if e != nil {
				err = e
				break
			}
			if added != 0 {
				_, e = tx.ExecContext(work, `INSERT INTO visitor_activities VALUES(?,?,?,?,?,?,?,?,?,?,?)`, b.ID, b.VisitorID, b.DocumentID, b.Locale, b.EventType, b.IP, b.UserAgent, b.Country, b.Source, b.At, b.Epoch)
				if e != nil {
					err = e
					break
				}
			}
			persisted += added
			if added != 0 {
				at, _ := time.Parse(analyticsTimeLayout, b.At)
				periods["hourly/"+at.Truncate(time.Hour).Format(analyticsTimeLayout)] = "hourly"
				if rt.CountingLocation != nil {
					periods["daily/"+at.In(rt.CountingLocation).Format("2006-01-02")+"/"+rt.CountingLocation.String()] = "daily"
				}
			}
		}
		var revision int64
		if err == nil && (persisted != 0 || lost != 0) {
			source := "beacons"
			if persisted == 0 {
				source = "beacon-loss"
			}
			revision, err = advanceWatermark(work, tx, source)
		}
		if err == nil {
			for compound, kind := range periods {
				key := compound[len(kind)+1:]
				_, err = tx.ExecContext(work, `INSERT INTO beacon_period_watermarks(kind,period_key,revision) VALUES(?,?,?) ON CONFLICT(kind,period_key) DO UPDATE SET revision=excluded.revision`, kind, key, revision)
				if err != nil {
					break
				}
			}
		}
		if err == nil && lost != 0 {
			result, e := tx.ExecContext(work, `UPDATE analytics_meta SET dropped=dropped+? WHERE singleton=1 AND dropped<=9223372036854775807-?`, lost, lost)
			err = e
			if err == nil {
				affected, e := result.RowsAffected()
				err = e
				if err == nil && affected != 1 {
					err = platform.NewError(platform.CodeBudgetExceeded, false, "漏数计数超过精确整数预算")
				}
			}
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		rt.mu.Lock()
		keep := 0
		now := time.Now()
		for _, b := range rt.queue {
			if now.Sub(b.QueuedAt) < 5*time.Second {
				rt.queue[keep] = b
				keep++
			} else {
				rt.dropped++
			}
		}
		rt.queue = rt.queue[:keep]
		rt.mu.Unlock()
		return FlushBeaconsResult{}, platform.NormalizeIOError(err, platform.CodeDependencyUnavailable, true, "匿名访问持久化失败")
	}
	rt.mu.Lock()
	copy(rt.queue, rt.queue[n:])
	rt.queue = rt.queue[:len(rt.queue)-n]
	rt.dropped -= lost
	rt.mu.Unlock()
	return FlushBeaconsResult{Persisted: persisted, Dropped: lost}, nil
}

// BindReportingTimeZone在当前代次固定计数日界线；未知旧hash不能猜测来源时区。
func BindReportingTimeZone(ctx context.Context, rt *Runtime, name string, view platform.RuntimeView) (caught error) {
	defer try.Return(&caught)
	if name == "" {
		return nil
	}
	location, err := time.LoadLocation(name)
	try.RejectIf(err != nil, platform.CodeValidation, false, "可信报表时区不合法")
	var stored string
	err = rt.DB.QueryRowContext(ctx, `SELECT reporting_timezone FROM analytics_meta WHERE singleton=1`).Scan(&stored)
	try.Map(err, storageError)
	try.RejectIf(stored != "" && stored != name, platform.CodeVersionMismatch, false, "当前代次已有不同报表时区")
	if stored == "" {
		try.RejectIf(view.Maintenance || view.Phase != platform.PhaseRunning, platform.CodeLocked, true, "维护阶段不能首次绑定报表时区")
		tx, e := rt.DB.BeginTx(ctx, nil)
		try.Map(e, storageError)
		defer tx.Rollback()
		var count int64
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM beacon_inbox`).Scan(&count)
		try.Map(err, storageError)
		try.RejectIf(count != 0, platform.CodeIntegrityError, false, "旧匿名明细缺少可证明的计数时区")
		_, err = tx.ExecContext(ctx, `UPDATE analytics_meta SET reporting_timezone=? WHERE singleton=1 AND reporting_timezone=''`, name)
		try.Map(err, storageError)
		_, err = advanceWatermark(ctx, tx, "reporting-config")
		try.Check(err)
		err = tx.Commit()
		try.Map(err, storageError)
	}
	rt.CountingLocation = location
	return nil
}

// ValidateBeacon 只接受已登记访问类型和不含路径、端口或查询的来源域。
// 原始 HTTP 正文的 2048 字节上限由入口控制，不以重编码代替原始大小。
func ValidateBeacon(ctx context.Context, op OperationContext, in ValidateBeaconInput) (_ ValidateBeaconResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(in.EventType != "page-view" && in.EventType != "navigation-click" && in.EventType != "qa-ask" && in.EventType != "search", platform.CodeValidation, false, "访问类型未登记")
	domain := in.ReferrerDomain
	if domain != "" {
		try.RejectIf(len(domain) > 253 || strings.ContainsAny(domain, "/:?#@\\\r\n\t ") || net.ParseIP(domain) != nil, platform.CodeValidation, false, "来源必须为域名")
		for _, label := range strings.Split(domain, ".") {
			try.RejectIf(len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-', platform.CodeValidation, false, "来源域名不合法")
			for _, c := range label {
				try.RejectIf(!((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-'), platform.CodeValidation, false, "来源域名不合法")
			}
		}
	}
	return ValidateBeaconResult{Valid: true}, nil
}

// IngestBeacon 只接收可信入口的随机访客标识、地址与设备信息，排入有界内存队列。
func IngestBeacon(ctx context.Context, op OperationContext, in IngestBeaconInput) (_ IngestBeaconResult, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	try.RejectIf(in.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "匿名访问正文代次不符")
	_, err = ValidateBeacon(ctx, op, ValidateBeaconInput{BeaconID: in.BeaconID, DocumentID: in.DocumentID, Locale: in.Locale, EventType: in.EventType, Status: in.Status, ElapsedMs: in.ElapsedMs, ReferrerDomain: in.ReferrerDomain})
	try.Check(err)
	rt.mu.Lock()
	minute := time.Now().Unix() / 60
	if rt.rateMinute != minute {
		rt.rateMinute = minute
		rt.rateCount = 0
	}
	if rt.rateCount >= 3000 {
		rt.dropped++
		rt.mu.Unlock()
		return IngestBeaconResult{}, nil
	}
	rt.rateCount++
	rt.mu.Unlock()
	crawler, err := ClassifyCrawler(ctx, op, ClassifyCrawlerInput{UserAgent: in.UserAgent})
	try.Check(err)
	if crawler.KnownCrawler {
		return IngestBeaconResult{}, nil
	}
	try.RejectIf(rt.CountingLocation == nil, platform.CodeDependencyUnavailable, false, "可信报表时区未配置")
	now := time.Now().UTC()
	try.RejectIf(!platform.ValidIdentifier(in.VisitorID), platform.CodeValidation, false, "访客标识不合法")
	peer, err := trustedPeer(in.PeerAddress)
	try.Check(err)
	country, err := LookupCountry(ctx, op, LookupCountryInput{PeerAddress: in.PeerAddress})
	try.Check(err)
	bucket, err := BucketLatency(ctx, op, BucketLatencyInput{ElapsedMs: in.ElapsedMs})
	try.Check(err)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.queue) >= 4096 {
		rt.dropped++
		return IngestBeaconResult{}, nil
	}
	rt.queue = append(rt.queue, beaconRow{ID: in.BeaconID, DocumentID: in.DocumentID, Locale: in.Locale, EventType: in.EventType, Status: in.Status, Bucket: bucket.Bucket, DayHash: in.VisitorID, VisitorID: in.VisitorID, IP: peer.String(), UserAgent: in.UserAgent, Source: strings.ToLower(in.ReferrerDomain), Country: country.CountryCode, At: now.Format(analyticsTimeLayout), Epoch: rt.Epoch, QueuedAt: now})
	return IngestBeaconResult{Accepted: true}, nil
}

// RecordCrawlerAccess不接收访客元数据，成功Markdown读取按固定family独立计数。
func RecordCrawlerAccess(ctx context.Context, op OperationContext, in RecordCrawlerAccessInput) (_ RecordCrawlerAccessResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "public-site" || op.Actor.Kind != "service" || op.Actor.SubjectID != "public-site", platform.CodeForbidden, false, "爬虫访问只接受公开交付服务")
	known := false
	for _, family := range []string{"GPTBot", "ChatGPT-User", "ClaudeBot", "PerplexityBot", "Googlebot", "Bingbot"} {
		known = known || family == in.CrawlerFamily
	}
	try.RejectIf(!known, platform.CodeValidation, false, "爬虫类别未登记")
	work, rt, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	try.RejectIf(rt.CountingLocation == nil, platform.CodeDependencyUnavailable, false, "可信报表时区未配置")
	raw, err := platform.CanonicalJSON(in)
	try.Check(err)
	digest := platform.HashBytes(raw)
	var result RecordCrawlerAccessResult
	found, err := readReceipt(work, tx, op, "analytics.RecordCrawlerAccess", digest, &result)
	if err != nil {
		return result, err
	}
	if found {
		return result, nil
	}
	if in.Status >= 200 && in.Status < 300 {
		_, err = tx.ExecContext(work, `INSERT INTO crawler_counts VALUES(?,?,?,?,1,?) ON CONFLICT(day,document_id,locale,crawler_family) DO UPDATE SET count=count+1`, time.Now().In(rt.CountingLocation).Format("2006-01-02"), in.DocumentID, in.Locale, in.CrawlerFamily, op.DataEpoch)
		try.Map(err, storageError)
		_, err = advanceWatermark(work, tx, "crawlers")
		try.Check(err)
		result.Accepted = true
	}
	if err = saveReceipt(work, tx, op, "analytics.RecordCrawlerAccess", digest, result); err == nil {
		err = tx.Commit()
	}
	try.Map(err, storageError)
	return result, nil
}

// readReceipt按主体/函数/操作绑定，不能把不同命令的相同操作ID误当重放。
func readReceipt(ctx context.Context, tx *sql.Tx, op OperationContext, function, digest string, out any) (_ bool, caught error) {
	defer try.Return(&caught)
	var old, epoch, raw string
	err := tx.QueryRowContext(ctx, `SELECT request_hash,data_epoch,result_json FROM operation_receipts WHERE subject_id=? AND function_id=? AND operation_id=?`, op.Actor.SubjectID, function, op.OperationID).Scan(&old, &epoch, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	try.Map(err, storageError)
	try.RejectIf(old != digest || epoch != op.DataEpoch, platform.CodeConflict, false, "统计命令操作标识已绑定不同输入")
	try.RejectIf(json.Unmarshal([]byte(raw), out) != nil, platform.CodeIntegrityError, false, "统计命令回执损坏")
	return true, nil
}
func saveReceipt(ctx context.Context, tx *sql.Tx, op OperationContext, function, digest string, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "统计回执编码失败")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO operation_receipts VALUES(?,?,?,?,?,?,?)`, op.Actor.SubjectID, function, op.OperationID, digest, string(raw), op.DataEpoch, time.Now().UTC().AddDate(0, 0, 7).Format(analyticsTimeLayout))
	return storageError(err)
}

// ClassifyCrawler 在内存识别固定名单，不持久化或记录 User-Agent。
func ClassifyCrawler(ctx context.Context, op OperationContext, in ClassifyCrawlerInput) (ClassifyCrawlerResult, error) {
	if len(in.UserAgent) > 1024 {
		return ClassifyCrawlerResult{}, platform.NewError(platform.CodeValidation, false, "客户端标识超过长度限制")
	}
	ua := strings.ToLower(in.UserAgent)
	for _, family := range []string{"GPTBot", "ChatGPT-User", "ClaudeBot", "PerplexityBot", "Googlebot", "Bingbot"} {
		if strings.Contains(ua, strings.ToLower(family)) {
			return ClassifyCrawlerResult{KnownCrawler: true, CrawlerFamily: family}, nil
		}
	}
	return ClassifyCrawlerResult{}, nil
}

// LookupCountry 仅查询启动装配的离线数据库；无库或无命中返回ZZ。
func LookupCountry(ctx context.Context, op OperationContext, in LookupCountryInput) (_ LookupCountryResult, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	if rt.GeoIP == nil {
		return LookupCountryResult{CountryCode: "ZZ"}, nil
	}
	addr, err := trustedPeer(in.PeerAddress)
	try.Check(err)
	var record struct {
		Country struct {
			ISOCode string `maxminddb:"iso_code"`
		} `maxminddb:"country"`
	}
	err = rt.GeoIP.Lookup(net.IP(addr.AsSlice()), &record)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "离线国家数据库不可读")
	code := record.Country.ISOCode
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		code = "ZZ"
	}
	return LookupCountryResult{CountryCode: code}, nil
}

func trustedPeer(peer string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(peer)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, platform.NewError(platform.CodeValidation, false, "可信连接地址必须为规范IP")
	}
	return addr.Unmap(), nil
}

// RedactAuditMetadataInput 是严格安全JSON元数据输入。
type RedactAuditMetadataInput struct {
	Action   string
	Metadata string
}

// RedactAuditMetadataResult 是允许输出的元数据。失败时 SafeMetadata 保持空串。
type RedactAuditMetadataResult struct {
	SafeMetadata string
}

// RedactAuditMetadata只输出固定动作的安全结构化元数据。
// metadata采用严格白名单JSON对象；未知字段拒绝，原文不进入输出。
func RedactAuditMetadata(ctx context.Context, op OperationContext, in RedactAuditMetadataInput) (_ RedactAuditMetadataResult, caught error) {
	defer try.Return(&caught)
	if _, ok := audit.Producer(in.Action); !ok {
		return RedactAuditMetadataResult{}, platform.NewError(platform.CodeForbidden, false, "审计动作未登记")
	}
	try.RejectIf(len(in.Metadata) > 2048, platform.CodeValidation, false, "审计元数据超过限制")
	decoder := json.NewDecoder(bytes.NewBufferString(in.Metadata))
	token, err := decoder.Token()
	try.RejectIf(err != nil || token != json.Delim('{'), platform.CodeValidation, false, "审计元数据必须为对象")
	values := map[string]any{}
	for decoder.More() {
		token, err = decoder.Token()
		try.RejectIf(err != nil, platform.CodeValidation, false, "审计元数据不合法")
		key := token.(string)
		if _, exists := values[key]; exists {
			return RedactAuditMetadataResult{}, platform.NewError(platform.CodeValidation, false, "审计元数据字段重复")
		}
		var raw json.RawMessage
		err = decoder.Decode(&raw)
		try.RejectIf(err != nil, platform.CodeValidation, false, "审计元数据不合法")
		switch key {
		case "revision", "count":
			var n int64
			try.RejectIf(bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &n) != nil || n < 0, platform.CodeValidation, false, "审计数值不合法")
			values[key] = n
		case "fromState", "toState":
			var state string
			try.RejectIf(json.Unmarshal(raw, &state) != nil || !auditStateAllowed(state), platform.CodeValidation, false, "审计状态未登记")
			values[key] = state
		default:
			return RedactAuditMetadataResult{}, platform.NewError(platform.CodeForbidden, false, "审计元数据字段未登记")
		}
	}
	_, err = decoder.Token()
	try.RejectIf(err != nil, platform.CodeValidation, false, "审计元数据不完整")
	_, err = decoder.Token()
	try.RejectIf(err != io.EOF, platform.CodeValidation, false, "审计元数据包含尾随内容")
	safe, err := platform.CanonicalJSON(values)
	try.Check(err)
	return RedactAuditMetadataResult{SafeMetadata: string(safe)}, nil
}

func auditStateAllowed(state string) bool {
	switch state {
	case "requested", "staging", "switching", "blocked", "rolling-back", "rolled-back", "archived", "retired", "backup_barrier", "restore_staging", "restore_switching", "restore_rolling_back", "restore_blocked", "planned", "queued", "leased", "running", "succeeded", "failed", "cancelled", "completed", "active", "disabled", "draft", "published", "withdrawn", "deleted", "restored", "ready", "expired", "settled", "reversed", "held", "charge_unknown", "enabled", "pending", "approved", "rejected", "draining", "safe", "released", "staged", "switched", "rolled_back":
		return true
	}
	return false
}
