package siteconfig

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/site-config/internal/gen"
)

// 自定义首页：站长上传自己做的整页 HTML 当首页，按钮跳到哪里由站长自己写。
// 公开站把它放进隔离框（sandbox，不在本站源下执行），并提供 /docs 与 /ask 两个固定入口给按钮链接。

const maxCustomHomeBytes = 2 << 20

type ReadCustomHomeInput struct{}
type CustomHomeResult = gen.CustomHomeResult
type UpdateCustomHomeInput = gen.UpdateCustomHomeInput
type ReadPublicCustomHomeInput struct{}
type ReadPublicCustomHomeResult = gen.ReadPublicCustomHomeResult

var (
	docsLink = regexp.MustCompile(`(?i)href\s*=\s*["']?(?:https?://[^"'\s>]*)?/docs(?:[/"'?#\s>]|$)`)
	askLink  = regexp.MustCompile(`(?i)href\s*=\s*["']?(?:https?://[^"'\s>]*)?/ask(?:[/"'?#\s>]|$)`)
)

// ReadCustomHome 后台读取自定义首页的文件信息和入口链接检查。
func ReadCustomHome(ctx context.Context, op platform.OperationContext, _ ReadCustomHomeInput) (_ CustomHomeResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := try.Value(appearanceStore())
	return CustomHomeResult{CustomHome: try.Value(readCustomHome(ctx, store.db))}, nil
}

// UpdateCustomHome 保存、替换或删除自定义首页；html 为空即删除，回到默认首页。
func UpdateCustomHome(ctx context.Context, op platform.OperationContext, input UpdateCustomHomeInput) (_ CustomHomeResult, caught error) {
	defer try.Return(&caught)
	try.Check(authorizeConfigWrite(op))
	store := try.Value(appearanceStore())
	try.Value(CheckWriteEpoch(ctx, op, CheckWriteEpochInput{DataEpoch: op.DataEpoch}))
	if input.Html == nil {
		try.Map(platform.Exec(ctx, store.db, `UPDATE custom_home SET fallback = ? WHERE id = 1`, input.Fallback), appearanceStorageError)
		return CustomHomeResult{CustomHome: try.Value(readCustomHome(ctx, store.db))}, nil
	}
	html := *input.Html
	if strings.TrimSpace(html) == "" {
		try.Map(platform.Exec(ctx, store.db, `DELETE FROM custom_home WHERE id = 1`), appearanceStorageError)
		return CustomHomeResult{CustomHome: try.Value(readCustomHome(ctx, store.db))}, nil
	}
	try.RejectIf(len(html) > maxCustomHomeBytes, platform.CodeValidation, false, "首页文件不能超过 2 MB")
	try.RejectIf(!strings.Contains(strings.ToLower(html), "<"), platform.CodeValidation, false, "这不像一个 HTML 文件")
	sum := sha256.Sum256([]byte(html))
	name := strings.TrimSpace(input.FileName)
	if name == "" {
		name = "index.html"
	}
	try.Map(platform.Exec(ctx, store.db, `INSERT INTO custom_home(id, file_name, html, sha256, fallback, uploaded_at) VALUES(1, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET file_name = excluded.file_name, html = excluded.html, sha256 = excluded.sha256, fallback = excluded.fallback, uploaded_at = excluded.uploaded_at`,
		name, html, hex.EncodeToString(sum[:]), input.Fallback, time.Now().UTC().Format(time.RFC3339)), appearanceStorageError)
	return CustomHomeResult{CustomHome: try.Value(readCustomHome(ctx, store.db))}, nil
}

// ReadPublicCustomHome 给公开站：当前自定义首页 HTML；没有上传时为空。
func ReadPublicCustomHome(ctx context.Context, op platform.OperationContext, _ ReadPublicCustomHomeInput) (_ ReadPublicCustomHomeResult, caught error) {
	defer try.Return(&caught)
	store := try.Value(appearanceStore())
	var page gen.PublicCustomHome
	err := store.db.QueryRowContext(ctx, `SELECT html, sha256, fallback FROM custom_home WHERE id = 1`).Scan(&page.Html, &page.Sha256, &page.Fallback)
	if errors.Is(err, sql.ErrNoRows) {
		return ReadPublicCustomHomeResult{}, nil
	}
	try.Map(err, appearanceStorageError)
	return ReadPublicCustomHomeResult{CustomHome: &page}, nil
}

func readCustomHome(ctx context.Context, db *sql.DB) (gen.CustomHome, error) {
	home := gen.CustomHome{Fallback: true}
	var html, uploaded string
	err := db.QueryRowContext(ctx, `SELECT file_name, html, sha256, fallback, uploaded_at FROM custom_home WHERE id = 1`).Scan(&home.FileName, &html, &home.Sha256, &home.Fallback, &uploaded)
	if errors.Is(err, sql.ErrNoRows) {
		return home, nil
	}
	if err != nil {
		return home, appearanceStorageError(err)
	}
	home.Uploaded, home.ByteSize, home.UploadedAt = true, len(html), &uploaded
	home.LinksDocs, home.LinksAsk = docsLink.MatchString(html), askLink.MatchString(html)
	return home, nil
}
