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

func (s *Store) upgradeIncidents() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version >= 1 {
		return err
	}
	const oldVisitor = `resolution='' AND (category GLOB 'qa/answer-turn/*' OR category GLOB 'qa/startTurn/*'
		OR category GLOB 'qa/*Conversation/*' OR category GLOB 'qa/cancelTurn/*' OR category GLOB 'qa/searchDocuments/*')`
	if _, err := tx.Exec(`INSERT INTO visitor_faults(site_id,data_epoch,category,total,first_seen,last_seen)
		SELECT site_id,data_epoch,'qa-execution',COUNT(*),unixepoch(),unixepoch() FROM incidents WHERE ` + oldVisitor + `
		GROUP BY site_id,data_epoch ON CONFLICT(site_id,data_epoch,category) DO UPDATE SET total=total+excluded.total,last_seen=excluded.last_seen`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM incidents WHERE ` + oldVisitor); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE incidents SET category=category||'/'||json_extract(fault,'$.details.document.documentId')
		||'/'||json_extract(fault,'$.details.document.publishedRevisionId') WHERE resolution=''
		AND (category GLOB 'localization/translate-document/*' OR category GLOB 'localization/schedule-translation/*')
		AND category NOT GLOB 'localization/*/*/*/*'
		AND json_extract(fault,'$.details.document.documentId')<>'' AND json_extract(fault,'$.details.document.publishedRevisionId')<>''`); err != nil {
		return err
	}
	if _, err := tx.Exec("PRAGMA user_version=1"); err != nil {
		return err
	}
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

func (s *Store) Record(ctx context.Context, op platform.OperationContext, fault Fault) error {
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
	raw, err := json.Marshal(fault)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO incidents(incident_key,site_id,data_epoch,category,fault)
		VALUES(?,?,?,?,?) ON CONFLICT(incident_key) DO NOTHING`, eventKey, op.Actor.SiteID, op.DataEpoch, category, raw)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 1 {
		s.notify()
	}
	return nil
}

type Scope struct {
	SiteID    string
	DataEpoch string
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
func (s *Store) Groups(ctx context.Context, scope Scope, after string, limit int) ([]Group, error) {
	result := []Group{}
	rows, err := s.db.QueryContext(ctx, `SELECT category, MIN(json_extract(fault,'$.summary')), COUNT(*), MIN(sequence), MAX(sequence),
		COALESCE(MAX(json_extract(fault,'$.occurredAt')),''), COALESCE(MIN(json_extract(fault,'$.details.document.documentId')),''),
		COALESCE(MIN(json_extract(fault,'$.details.document.publishedRevisionId')),''), COUNT(DISTINCT json_extract(fault,'$.details.targetLanguage'))
		FROM incidents WHERE site_id IN(?, 'system') AND data_epoch=? AND resolution='' AND due_at<=? AND category>?
		GROUP BY category ORDER BY category LIMIT ?`, scope.SiteID, scope.DataEpoch, time.Now().Unix(), after, pageSize(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var group Group
		if err := rows.Scan(&group.Category, &group.Summary, &group.Count, &group.First, &group.Through,
			&group.LastSeen, &group.DocumentID, &group.PublishedRevisionID, &group.TargetLanguages); err != nil {
			return nil, err
		}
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
func (s *Store) Headers(ctx context.Context, scope Scope, category string, after, through int64, limit int) ([]FaultHeader, error) {
	result := []FaultHeader{}
	rows, err := s.db.QueryContext(ctx, `SELECT sequence,json_extract(fault,'$.summary'),
		COALESCE(json_extract(fault,'$.occurredAt'),''),COALESCE(json_extract(fault,'$.details.targetLanguage'),'')
		FROM incidents WHERE site_id IN(?, 'system') AND data_epoch=? AND category=? AND sequence>? AND sequence<=?
		AND resolution='' AND due_at<=? ORDER BY sequence LIMIT ?`, scope.SiteID, scope.DataEpoch, category, after, through, time.Now().Unix(), pageSize(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var header FaultHeader
		if err := rows.Scan(&header.Sequence, &header.Summary, &header.OccurredAt, &header.TargetLanguage); err != nil {
			return nil, err
		}
		result = append(result, header)
	}
	return result, rows.Err()
}

func (s *Store) Read(ctx context.Context, scope Scope, category string, after, through, sequence int64, limit int) ([]Fault, error) {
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
	rows, err := s.db.QueryContext(ctx, `SELECT sequence,fault FROM incidents WHERE site_id IN(?, 'system') AND data_epoch=? AND category=?
		AND sequence>? AND sequence<=? AND resolution='' AND due_at<=? ORDER BY sequence LIMIT ?`,
		scope.SiteID, scope.DataEpoch, category, after, through, time.Now().Unix(), min(limit, 8))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var raw []byte
		if err := rows.Scan(&seq, &raw); err != nil {
			return nil, err
		}
		var fault Fault
		if err := json.Unmarshal(raw, &fault); err != nil {
			return nil, err
		}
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
func (s *Store) Resolve(ctx context.Context, scope Scope, category string, through int64, resolution string, deferUntil int64) (int64, error) {
	if category == "" || through < 1 || len(resolution) > 4000 || (strings.TrimSpace(resolution) == "" && deferUntil <= time.Now().Unix()) {
		return 0, platform.NewError(platform.CodeValidation, false, "邮件处理范围和结果不完整")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE incidents SET resolution=?,due_at=? WHERE site_id IN(?, 'system') AND data_epoch=?
		AND category=? AND sequence<=? AND resolution='' AND due_at<=?`, resolution, deferUntil, scope.SiteID, scope.DataEpoch, category, through, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// Yield 归还本轮尚未处理的邮件，给其他分类和新邮件留出调度机会。
func (s *Store) Yield(ctx context.Context, scope Scope, through int64, duration time.Duration) error {
	_, err := s.db.ExecContext(ctx, `UPDATE incidents SET due_at=? WHERE site_id IN(?, 'system') AND data_epoch=? AND resolution=''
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
