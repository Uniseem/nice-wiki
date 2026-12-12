package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

const VisitorReviewInterval = 15 * time.Minute

type visitorKey struct {
	Scope
	category string
}

type visitorCount struct {
	count       int64
	first, last int64
}

type VisitorSummary struct {
	Category string `json:"category"`
	Title    string `json:"title"`
	New      int64  `json:"new"`
	Total    int64  `json:"total"`
	LastSeen int64  `json:"lastSeen"`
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

func (s *Store) saveVisitorCounts(ctx context.Context, counts map[visitorKey]visitorCount) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, delta := range counts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO visitor_faults(site_id,data_epoch,category,total,first_seen,last_seen)
			VALUES(?,?,?,?,?,?) ON CONFLICT(site_id,data_epoch,category) DO UPDATE SET
			total=total+excluded.total,first_seen=MIN(first_seen,excluded.first_seen),last_seen=MAX(last_seen,excluded.last_seen)`,
			key.SiteID, key.DataEpoch, key.category, delta.count, delta.first, delta.last); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClaimVisitorReview 领取当前汇总。额度随信箱落库，在进程重启后继续生效。
func (s *Store) ClaimVisitorReview(ctx context.Context, scope Scope) (_ []VisitorSummary, caught error) {
	defer try.Return(&caught)
	tx, err := s.db.BeginTx(ctx, nil)
	try.Check(err)
	defer tx.Rollback()
	now := time.Now()
	var next int64
	err = tx.QueryRowContext(ctx, `SELECT next_at FROM visitor_review_window WHERE site_id=?`, scope.SiteID).Scan(&next)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if next > now.Unix() {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT category,SUM(total-reviewed),SUM(total),MAX(last_seen)
		FROM visitor_faults WHERE site_id IN(?, 'system') AND data_epoch=? AND total>reviewed GROUP BY category ORDER BY category`,
		scope.SiteID, scope.DataEpoch)
	try.Check(err)
	var results []VisitorSummary
	for rows.Next() {
		var item VisitorSummary
		if err := rows.Scan(&item.Category, &item.New, &item.Total, &item.LastSeen); err != nil {
			_ = rows.Close()
			return nil, err
		}
		item.Title = visitorTitles[item.Category]
		results = append(results, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(results) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO visitor_review_window(site_id,next_at) VALUES(?,?)
		ON CONFLICT(site_id) DO UPDATE SET next_at=excluded.next_at`, scope.SiteID, now.Add(VisitorReviewInterval).Unix()); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE visitor_faults SET reviewed=total WHERE site_id IN(?, 'system') AND data_epoch=? AND total>reviewed`,
		scope.SiteID, scope.DataEpoch); err != nil {
		return nil, err
	}
	return results, tx.Commit()
}
