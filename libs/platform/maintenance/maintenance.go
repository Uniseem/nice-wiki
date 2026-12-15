// Package maintenance 提供站点级故障信箱和提示词版本。
package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

type Fault struct {
	Sequence       int64            `json:"sequence,omitempty"`
	Module         string           `json:"module"`
	Operation      string           `json:"operation"`
	Code           string           `json:"code"`
	Subject        string           `json:"subject,omitempty"`
	OperationID    string           `json:"operationId,omitempty"`
	PromptVersions map[string][]int `json:"promptVersions,omitempty"`
	RequestID      string           `json:"requestId,omitempty"`
	Summary        string           `json:"summary"`
	Details        json.RawMessage  `json:"details,omitempty"`
	OccurredAt     string           `json:"occurredAt,omitempty"`
}

type Store struct {
	db        *sql.DB
	wake      chan struct{}
	visitorMu sync.Mutex
	visitor   map[visitorKey]visitorCount
}

var installed atomic.Pointer[Store]

func Install(store *Store) func() {
	installed.Store(store)
	return func() { installed.CompareAndSwap(store, nil) }
}

func NewStore(db *sql.DB) (*Store, error) {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS incidents (
			sequence INTEGER PRIMARY KEY AUTOINCREMENT, incident_key TEXT UNIQUE NOT NULL,
			site_id TEXT NOT NULL, data_epoch TEXT NOT NULL, category TEXT NOT NULL, fault TEXT NOT NULL,
			due_at INTEGER NOT NULL DEFAULT 0, resolution TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS incident_dispatch ON incidents(site_id,data_epoch,resolution,due_at,sequence);
		CREATE INDEX IF NOT EXISTS incident_group ON incidents(site_id,data_epoch,category,sequence);
		CREATE TABLE IF NOT EXISTS prompt_versions (
			name TEXT NOT NULL, version INTEGER NOT NULL, body TEXT NOT NULL, created_at TEXT NOT NULL,
			PRIMARY KEY(name,version)
		);
		CREATE TABLE IF NOT EXISTS active_prompts (
			name TEXT PRIMARY KEY, version INTEGER NOT NULL, FOREIGN KEY(name,version) REFERENCES prompt_versions(name,version)
		);
		CREATE TABLE IF NOT EXISTS visitor_faults (
			site_id TEXT NOT NULL, data_epoch TEXT NOT NULL, category TEXT NOT NULL,
			total INTEGER NOT NULL, reviewed INTEGER NOT NULL DEFAULT 0,
			first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
			PRIMARY KEY(site_id,data_epoch,category)
		);
		CREATE TABLE IF NOT EXISTS visitor_review_window (
			site_id TEXT PRIMARY KEY, next_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS hermes_console_events (
			sequence INTEGER PRIMARY KEY AUTOINCREMENT, site_id TEXT NOT NULL, data_epoch TEXT NOT NULL,
			event_key TEXT NOT NULL, run_id TEXT NOT NULL, kind TEXT NOT NULL, source TEXT NOT NULL,
			text TEXT NOT NULL, tool TEXT NOT NULL, target TEXT NOT NULL, state TEXT NOT NULL,
			status_code INTEGER NOT NULL, created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS hermes_console_timeline ON hermes_console_events(site_id,data_epoch,sequence);
		CREATE INDEX IF NOT EXISTS hermes_console_tool_history ON hermes_console_events(site_id,data_epoch,kind,sequence);
		CREATE UNIQUE INDEX IF NOT EXISTS hermes_console_event_key ON hermes_console_events(site_id,data_epoch,event_key) WHERE event_key<>'';
		CREATE TABLE IF NOT EXISTS hermes_console_messages (
			site_id TEXT NOT NULL, data_epoch TEXT NOT NULL, message_id TEXT NOT NULL,
			text TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL,
			PRIMARY KEY(site_id,data_epoch,message_id)
		);
		CREATE INDEX IF NOT EXISTS hermes_console_pending ON hermes_console_messages(site_id,data_epoch,state);

	`)
	if err != nil {
		return nil, err
	}
	store := &Store{db: db, wake: make(chan struct{}, 1), visitor: make(map[visitorKey]visitorCount)}
	return store, store.upgradeIncidents()
}

func (s *Store) upgradeIncidents() (caught error) {
	defer try.Return(&caught)
	tx := try.Value(s.db.Begin())
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version >= 1 {
		return err
	}
	const oldVisitor = `resolution='' AND (category GLOB 'qa/answer-turn/*' OR category GLOB 'qa/startTurn/*'
		OR category GLOB 'qa/*Conversation/*' OR category GLOB 'qa/cancelTurn/*' OR category GLOB 'qa/searchDocuments/*')`
	try.Value(tx.Exec(`INSERT INTO visitor_faults(site_id,data_epoch,category,total,first_seen,last_seen)
		SELECT site_id,data_epoch,'qa-execution',COUNT(*),unixepoch(),unixepoch() FROM incidents WHERE ` + oldVisitor + `
		GROUP BY site_id,data_epoch ON CONFLICT(site_id,data_epoch,category) DO UPDATE SET total=total+excluded.total,last_seen=excluded.last_seen`))
	try.Value(tx.Exec(`DELETE FROM incidents WHERE ` + oldVisitor))
	try.Value(tx.Exec(`UPDATE incidents SET category=category||'/'||json_extract(fault,'$.details.document.documentId')
		||'/'||json_extract(fault,'$.details.document.publishedRevisionId') WHERE resolution=''
		AND (category GLOB 'localization/translate-document/*' OR category GLOB 'localization/schedule-translation/*')
		AND category NOT GLOB 'localization/*/*/*/*'
		AND json_extract(fault,'$.details.document.documentId')<>'' AND json_extract(fault,'$.details.document.publishedRevisionId')<>''`))
	try.Value(tx.Exec("PRAGMA user_version=1"))
	return tx.Commit()
}

// Report 投递已执行的业务操作产生的故障。摘要使用平台已登记的安全文本。
func Report(op platform.OperationContext, fault Fault) {
	store := installed.Load()
	if store == nil || op.DataEpoch == "" {
		return
	}
	if IsVisitorWork(op) {
		store.countVisitor(op, fault)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := store.Record(ctx, op, fault); err != nil {
		fmt.Fprintln(os.Stderr, "站点故障写入信箱失败")
	}
}

// HasFault 避免首次调度失败后再次由常规扫描发起同一次业务操作。
func HasFault(ctx context.Context, op platform.OperationContext, module, operation, subject string) (bool, error) {
	store := installed.Load()
	if store == nil {
		return false, nil
	}
	var found bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM incidents WHERE site_id=? AND data_epoch=?
		AND category GLOB ? AND json_extract(fault,'$.subject')=?)`, op.Actor.SiteID, op.DataEpoch,
		module+"/"+operation+"/*", subject).Scan(&found)
	return found, err
}

func FromError(module, operation, subject string, err error) Fault {
	fault := Fault{Module: module, Operation: operation, Subject: subject, Code: platform.CodeInternal, Summary: "执行失败"}
	var failure *platform.Error
	switch {
	case errors.As(err, &failure):
		fault.Code, fault.Summary = failure.Code, failure.Message
	case errors.Is(err, context.DeadlineExceeded):
		fault.Code, fault.Summary = platform.CodeDeadlineExceeded, "执行超时"
	case errors.Is(err, context.Canceled):
		fault.Code, fault.Summary = platform.CodeCancelled, "执行已取消"
	}
	return fault
}

func (s *Store) Wake() <-chan struct{} { return s.wake }

func (s *Store) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Store) Record(ctx context.Context, op platform.OperationContext, fault Fault) (caught error) {
	defer try.Return(&caught)
	fault.RequestID = op.RequestID
	fault.OperationID = op.OperationID
	fault.OccurredAt = platform.Now()
	category := fault.Module + "/" + fault.Operation + "/" + fault.Code
	if fault.Module == "localization" && (fault.Operation == "translate-document" || fault.Operation == "schedule-translation") {
		var detail struct {
			Document struct {
				ID       string `json:"documentId"`
				Revision string `json:"publishedRevisionId"`
			}
		}
		if json.Unmarshal(fault.Details, &detail) == nil &&
			platform.ValidIdentifier(detail.Document.ID) && platform.ValidIdentifier(detail.Document.Revision) {
			category += "/" + detail.Document.ID + "/" + detail.Document.Revision
		}
	}
	identity := op.OperationID
	if identity == "" {
		identity = op.RequestID
	}
	if identity == "" {
		identity = platform.NewIdentifier()
	}
	eventKey := platform.HashBytes([]byte(strings.Join([]string{op.Actor.SiteID, op.DataEpoch, category, fault.Subject, identity}, "\x00")))
	raw := try.Value(json.Marshal(fault))
	result := try.Value(s.db.ExecContext(ctx, `INSERT INTO incidents(incident_key,site_id,data_epoch,category,fault)
		VALUES(?,?,?,?,?) ON CONFLICT(incident_key) DO NOTHING`, eventKey, op.Actor.SiteID, op.DataEpoch, category, raw))
	if rows, _ := result.RowsAffected(); rows == 1 {
		s.notify()
	}
	return nil
}

type Scope struct {
	SiteID, DataEpoch string
}

type Group struct {
	Category            string `json:"category"`
	Title               string `json:"title"`
	Summary             string `json:"summary"`
	Count               int    `json:"count"`
	First               int64  `json:"first"`
	Through             int64  `json:"through"`
	LastSeen            string `json:"lastSeen"`
	DocumentID          string `json:"documentId,omitempty"`
	PublishedRevisionID string `json:"publishedRevisionId,omitempty"`
	TargetLanguages     int    `json:"targetLanguages,omitempty"`
}

func (s *Store) Pending(ctx context.Context, scope Scope) (int64, error) {
	var value int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM incidents
		WHERE site_id IN(?, 'system') AND data_epoch=? AND resolution='' AND due_at<=?`, scope.SiteID, scope.DataEpoch, time.Now().Unix()).Scan(&value)
	return value, err
}

func (s *Store) HasNewGroup(ctx context.Context, scope Scope, after int64) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM incidents
		WHERE site_id IN(?, 'system') AND data_epoch=? AND resolution='' AND due_at<=?
		GROUP BY category HAVING MIN(sequence)>?)`, scope.SiteID, scope.DataEpoch, time.Now().Unix(), after).Scan(&found)
	return found, err
}

// Groups 每类给一条标题与摘要，游标按分类名字稳定分页。
func (s *Store) Groups(ctx context.Context, scope Scope, after string, limit int) (_ []Group, caught error) {
	defer try.Return(&caught)
	result := []Group{}
	rows := try.Value(s.db.QueryContext(ctx, `SELECT category, MIN(json_extract(fault,'$.summary')), COUNT(*), MIN(sequence), MAX(sequence),
		COALESCE(MAX(json_extract(fault,'$.occurredAt')),''), COALESCE(MIN(json_extract(fault,'$.details.document.documentId')),''),
		COALESCE(MIN(json_extract(fault,'$.details.document.publishedRevisionId')),''), COUNT(DISTINCT json_extract(fault,'$.details.targetLanguage'))
		FROM incidents WHERE site_id IN(?, 'system') AND data_epoch=? AND resolution='' AND due_at<=? AND category>?
		GROUP BY category ORDER BY category LIMIT ?`, scope.SiteID, scope.DataEpoch, time.Now().Unix(), after, pageSize(limit)))
	defer rows.Close()
	for rows.Next() {
		var group Group
		try.Check(rows.Scan(&group.Category, &group.Summary, &group.Count, &group.First, &group.Through,
			&group.LastSeen, &group.DocumentID, &group.PublishedRevisionID, &group.TargetLanguages))
		group.Title = group.Category
		if group.DocumentID != "" {
			group.Title = "文档翻译故障 · " + group.DocumentID
		}
		result = append(result, group)
	}
	return result, rows.Err()
}

type FaultHeader struct {
	Sequence       int64  `json:"sequence"`
	Summary        string `json:"summary"`
	OccurredAt     string `json:"occurredAt"`
	TargetLanguage string `json:"targetLanguage,omitempty"`
}

// Headers 分页读取一个故障组的邮件摘要。
func (s *Store) Headers(ctx context.Context, scope Scope, category string, after, through int64, limit int) (_ []FaultHeader, caught error) {
	defer try.Return(&caught)
	result := []FaultHeader{}
	rows := try.Value(s.db.QueryContext(ctx, `SELECT sequence,json_extract(fault,'$.summary'),
		COALESCE(json_extract(fault,'$.occurredAt'),''),COALESCE(json_extract(fault,'$.details.targetLanguage'),'')
		FROM incidents WHERE site_id IN(?, 'system') AND data_epoch=? AND category=? AND sequence>? AND sequence<=?
		AND resolution='' AND due_at<=? ORDER BY sequence LIMIT ?`, scope.SiteID, scope.DataEpoch, category, after, through, time.Now().Unix(), pageSize(limit)))
	defer rows.Close()
	for rows.Next() {
		var header FaultHeader
		try.Check(rows.Scan(&header.Sequence, &header.Summary, &header.OccurredAt, &header.TargetLanguage))
		result = append(result, header)
	}
	return result, rows.Err()
}

func (s *Store) Read(ctx context.Context, scope Scope, category string, after, through, sequence int64, limit int) (_ []Fault, caught error) {
	defer try.Return(&caught)
	result := []Fault{}
	if sequence > 0 {
		if sequence > through {
			return result, nil
		}
		after, through = sequence-1, sequence
	}
	if limit <= 0 {
		limit = 3
	}
	rows := try.Value(s.db.QueryContext(ctx, `SELECT sequence,fault FROM incidents WHERE site_id IN(?, 'system') AND data_epoch=? AND category=?
		AND sequence>? AND sequence<=? AND resolution='' AND due_at<=? ORDER BY sequence LIMIT ?`,
		scope.SiteID, scope.DataEpoch, category, after, through, time.Now().Unix(), min(limit, 8)))
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var raw []byte
		try.Check(rows.Scan(&seq, &raw))
		var fault Fault
		try.Check(json.Unmarshal(raw, &fault))
		fault.Sequence = seq
		result = append(result, fault)
	}
	return result, rows.Err()
}

func pageSize(limit int) int {
	if limit <= 0 {
		return 20
	}
	return min(limit, 100)
}

// Resolve 以列表的水位为界处理邮件，后来到达的邮件独立保留。
func (s *Store) Resolve(ctx context.Context, scope Scope, category string, through int64, resolution string, deferUntil int64) (_ int64, caught error) {
	defer try.Return(&caught)
	try.RejectIf(category == "" || through < 1 || len(resolution) > 4000 || (strings.TrimSpace(resolution) == "" && deferUntil <= time.Now().Unix()), platform.CodeValidation, false, "邮件处理范围和结果不完整")
	result := try.Value(s.db.ExecContext(ctx, `UPDATE incidents SET resolution=?,due_at=? WHERE site_id IN(?, 'system') AND data_epoch=?
		AND category=? AND sequence<=? AND resolution='' AND due_at<=?`, resolution, deferUntil, scope.SiteID, scope.DataEpoch, category, through, time.Now().Unix()))
	return result.RowsAffected()
}

// Yield 归还本轮尚未处理的邮件，给其他分类和新邮件留出调度机会。
func (s *Store) Yield(ctx context.Context, scope Scope, through int64, duration time.Duration) error {
	err := platform.Exec(ctx, s.db, `UPDATE incidents SET due_at=? WHERE site_id IN(?, 'system') AND data_epoch=? AND resolution=''
		AND sequence<=? AND due_at<=?`,
		time.Now().Add(duration).Unix(), scope.SiteID, scope.DataEpoch, through, time.Now().Unix())
	return err
}

func Decode(r io.Reader, out any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("JSON 请求只包含一个对象")
	}
	return nil
}

const VisitorReviewInterval = 15 * time.Minute

type visitorKey struct {
	Scope
	category string
}

type visitorCount struct {
	count, first, last int64
}

type VisitorSummary struct {
	Category string `json:"category"`
	Title    string `json:"title"`
	New      int64  `json:"new"`
	Total    int64  `json:"total"`
	LastSeen int64  `json:"lastSeen"`
}

type VisitorStatus struct {
	Counts []VisitorSummary `json:"counts"`
	Review string           `json:"review,omitempty"`
}

// VisitorStatus 返回当前站点的访客故障累计与最近一次巡检意见（先刷入内存缓冲计数）。
func (s *Store) VisitorStatus(ctx context.Context, scope Scope, reviewPath string) (_ VisitorStatus, caught error) {
	defer try.Return(&caught)
	_ = s.flushVisitors(ctx)
	status := VisitorStatus{Counts: []VisitorSummary{}}
	for rows, queryErr := range platform.Rows(s.db.QueryContext(ctx, `SELECT category,SUM(total-reviewed),SUM(total),MAX(last_seen)
		FROM visitor_faults WHERE site_id IN(?, 'system') AND data_epoch=? GROUP BY category ORDER BY category`,
		scope.SiteID, scope.DataEpoch)) {
		try.Check(queryErr)
		var item VisitorSummary
		try.Check(rows.Scan(&item.Category, &item.New, &item.Total, &item.LastSeen))
		item.Title = visitorTitles[item.Category]
		status.Counts = append(status.Counts, item)
	}
	if reviewPath != "" {
		if raw, err := os.ReadFile(reviewPath); err == nil && len(raw) <= 64<<10 {
			var saved struct {
				Review string `json:"review"`
			}
			if json.Unmarshal(raw, &saved) == nil {
				status.Review = strings.TrimSpace(saved.Review)
			}
		}
	}
	return status, nil
}

func visitorCategory(module, code string) string {
	if module == "qa" {
		switch code {
		case platform.CodeDeadlineExceeded:
			return "qa-timeout"
		case platform.CodeDependencyUnavailable, "Service Unavailable", "Bad Gateway":
			return "qa-dependency"
		case platform.CodeValidation, platform.CodeIntegrityError:
			return "qa-result"
		default:
			return "qa-execution"
		}
	}
	return "public-service"
}

var visitorTitles = map[string]string{
	"qa-timeout":     "问答执行超时",
	"qa-dependency":  "问答依赖故障",
	"qa-result":      "问答结果校验故障",
	"qa-execution":   "问答执行故障",
	"public-service": "公开请求依赖或服务故障",
}

func IsVisitorWork(op platform.OperationContext) bool {
	return op.Actor.Kind == "visitor" || op.Actor.Kind == "anonymous" || op.CostClass == platform.CostClassQA
}

// ReportVisitor 只汇总服务端分类和时间，不保留访客输入、访问标识或错误原文。
func ReportVisitor(op platform.OperationContext, fault Fault) {
	if store := installed.Load(); store != nil && op.DataEpoch != "" {
		store.countVisitor(op, fault)
	}
}

func (s *Store) countVisitor(op platform.OperationContext, fault Fault) {
	key := visitorKey{Scope{op.Actor.SiteID, op.DataEpoch}, visitorCategory(fault.Module, fault.Code)}
	now := time.Now().Unix()
	s.visitorMu.Lock()
	defer s.visitorMu.Unlock()
	tally := s.visitor[key]
	if tally.count == 0 {
		tally.first = now
	}
	tally.count++
	tally.last = now
	s.visitor[key] = tally
}

// FlushVisitorLoop 把访客侧计数批量落库。它和业务待办使用独立的调度入口。
func (s *Store) FlushVisitorLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := s.flushVisitors(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "访客故障摘要写入失败")
			}
		case <-ctx.Done():
			work, stop := context.WithTimeout(context.Background(), 3*time.Second)
			if err := s.flushVisitors(work); err != nil {
				fmt.Fprintln(os.Stderr, "访客故障摘要写入失败")
			}
			stop()
			return
		}
	}
}

func (s *Store) flushVisitors(ctx context.Context) error {
	s.visitorMu.Lock()
	if len(s.visitor) == 0 {
		s.visitorMu.Unlock()
		return nil
	}
	counts := s.visitor
	s.visitor = make(map[visitorKey]visitorCount)
	s.visitorMu.Unlock()
	if err := s.saveVisitorCounts(ctx, counts); err != nil {
		s.visitorMu.Lock()
		for key, delta := range counts {
			current := s.visitor[key]
			if current.count == 0 || delta.first < current.first {
				current.first = delta.first
			}
			current.last = max(current.last, delta.last)
			current.count += delta.count
			s.visitor[key] = current
		}
		s.visitorMu.Unlock()
		return err
	}
	return nil
}

func (s *Store) saveVisitorCounts(ctx context.Context, counts map[visitorKey]visitorCount) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(s.db.BeginTx(ctx, nil))
	defer tx.Rollback()
	for key, delta := range counts {
		try.Value(tx.ExecContext(ctx, `INSERT INTO visitor_faults(site_id,data_epoch,category,total,first_seen,last_seen)
			VALUES(?,?,?,?,?,?) ON CONFLICT(site_id,data_epoch,category) DO UPDATE SET
			total=total+excluded.total,first_seen=MIN(first_seen,excluded.first_seen),last_seen=MAX(last_seen,excluded.last_seen)`,
			key.SiteID, key.DataEpoch, key.category, delta.count, delta.first, delta.last))
	}
	return tx.Commit()
}

// ClaimVisitorReview 领取当前汇总。额度随信箱落库，在进程重启后继续生效。
func (s *Store) ClaimVisitorReview(ctx context.Context, scope Scope) (_ []VisitorSummary, caught error) {
	defer try.Return(&caught)
	tx := try.Value(s.db.BeginTx(ctx, nil))
	defer tx.Rollback()
	now := time.Now()
	var next int64
	err := tx.QueryRowContext(ctx, `SELECT next_at FROM visitor_review_window WHERE site_id=?`, scope.SiteID).Scan(&next)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if next > now.Unix() {
		return nil, nil
	}
	var results []VisitorSummary
	for rows, queryErr := range platform.Rows(tx.QueryContext(ctx, `SELECT category,SUM(total-reviewed),SUM(total),MAX(last_seen)
		FROM visitor_faults WHERE site_id IN(?, 'system') AND data_epoch=? AND total>reviewed GROUP BY category ORDER BY category`,
		scope.SiteID, scope.DataEpoch)) {
		try.Check(queryErr)
		var item VisitorSummary
		try.Check(rows.Scan(&item.Category, &item.New, &item.Total, &item.LastSeen))
		item.Title = visitorTitles[item.Category]
		results = append(results, item)
	}
	if len(results) == 0 {
		return nil, nil
	}
	try.Value(tx.ExecContext(ctx, `INSERT INTO visitor_review_window(site_id,next_at) VALUES(?,?)
		ON CONFLICT(site_id) DO UPDATE SET next_at=excluded.next_at`, scope.SiteID, now.Add(VisitorReviewInterval).Unix()))
	try.Value(tx.ExecContext(ctx, `UPDATE visitor_faults SET reviewed=total WHERE site_id IN(?, 'system') AND data_epoch=? AND total>reviewed`,
		scope.SiteID, scope.DataEpoch))
	return results, tx.Commit()
}
