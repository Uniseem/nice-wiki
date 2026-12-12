package platform

import (
	"context"
	"database/sql"
	"fmt"
	"iter"
	"net/url"
	"path/filepath"
)

// SQLiteOptions 控制 OpenSQLite 的打开参数。
type SQLiteOptions struct {
	ReadOnly    bool
	BusyTimeout int // 毫秒，默认 3000
	Synchronous string
}

// SQLiteDSN 安全编码本地文件路径并拼接统一 PRAGMA，避免路径包含 #、?、% 时解析异常。
func SQLiteDSN(path string, opts SQLiteOptions) string {
	timeout := opts.BusyTimeout
	if timeout <= 0 {
		timeout = 3000
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	q := url.Values{}
	if opts.ReadOnly {
		q.Add("mode", "ro")
		q.Add("_pragma", "query_only(ON)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		syncMode := opts.Synchronous
		if syncMode == "" {
			syncMode = "FULL"
		}
		q.Add("_pragma", fmt.Sprintf("synchronous(%s)", syncMode))
	}
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", timeout))
	u.RawQuery = q.Encode()
	return u.String()
}

// OpenSQLite 使用安全 URI 编码和统一 PRAGMA 打开 SQLite 数据库。
func OpenSQLite(path string, opts SQLiteOptions) (*sql.DB, error) {
	return sql.Open("sqlite", SQLiteDSN(path, opts))
}

// Exec 用于只关心执行错误的语句。需要核对影响行数时直接使用 ExecContext。
func Exec(ctx context.Context, tx Tx, query string, args ...any) error {
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

// Rows 将 QueryContext 的查询和迭代错误交给同一处处理。调用方先检查错误，再扫描当前行。
// 循环提前退出或扫描失败时也会释放连接。
func Rows(rows *sql.Rows, err error) iter.Seq2[*sql.Rows, error] {
	return func(yield func(*sql.Rows, error) bool) {
		if err != nil {
			yield(nil, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			if !yield(rows, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(nil, err)
		}
	}
}
