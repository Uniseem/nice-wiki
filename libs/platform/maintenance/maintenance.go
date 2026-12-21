// Package maintenance 提供站点级故障信箱和提示词版本。
package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
		DROP TABLE IF EXISTS hermes_console_events;
		DROP TABLE IF EXISTS hermes_console_messages;

	`)
	if err != nil {
		return nil, err
	}
	store := &Store{db: db, visitor: make(map[visitorKey]visitorCount)}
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
	try.Value(s.db.ExecContext(ctx, `INSERT INTO incidents(incident_key,site_id,data_epoch,category,fault)
		VALUES(?,?,?,?,?) ON CONFLICT(incident_key) DO NOTHING`, eventKey, op.Actor.SiteID, op.DataEpoch, category, raw))
	return nil
}

// Scope 是一个站点的一个数据代次。
type Scope struct {
	SiteID, DataEpoch string
}

type visitorKey struct {
	Scope
	category string
}

type visitorCount struct {
	count, first, last int64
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
