package main

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"

	"nice-wiki/libs/platform/maintenance"
)

// openMaintenance 打开站点故障信箱，各模块执行失败时写入，供排查使用。
func openMaintenance(root string) (*sql.DB, *maintenance.Store, error) {
	path := filepath.Join(root, "data", "maintenance")
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, nil, err
	}
	dbFile := filepath.Join(path, "mailbox.db")
	if file, err := os.OpenFile(dbFile, os.O_CREATE|os.O_RDONLY, 0600); err != nil {
		return nil, nil, err
	} else if err := file.Close(); err != nil {
		return nil, nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: dbFile}).String() + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	store, err := maintenance.NewStore(db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return db, store, nil
}
