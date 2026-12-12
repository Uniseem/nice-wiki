package runtime

import (
	"context"
	"database/sql"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	indexer "nice-wiki/modules/knowledge/internal/index"
	"path/filepath"
)

type OperationContext = platform.OperationContext

type LoadRuntimeInput struct {
	DataDirectory string `json:"dataDirectory"`
	ServiceID     string `json:"serviceId"`
}
type LoadRuntimeResult struct {
	Ready            bool `json:"ready"`
	ActiveGeneration int  `json:"activeGeneration"`
}

// LoadRuntime 检查本域SQL清单与全部活动代数；损坏即关闭就绪，不重建或调用模型。
func LoadRuntime(ctx context.Context, op OperationContext, input LoadRuntimeInput) (_ LoadRuntimeResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.ServiceID != "knowledge" || op.CallerService != "knowledge" || op.Actor.Kind != "service" || !filepath.IsAbs(input.DataDirectory), platform.CodeValidation, false, "索引启动身份或私有目录不合法")
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(!filepath.IsAbs(runtime.DataRoot) || filepath.Clean(input.DataDirectory) != filepath.Clean(runtime.DataRoot), platform.CodeValidation, false, "索引启动目录不匹配可信装配")
	tx, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.IO(err, platform.CodeInternal, false, "索引启动快照失败")
	defer tx.Rollback()
	var site, epoch string
	err = tx.QueryRowContext(ctx, `SELECT site_id,data_epoch FROM index_identity WHERE singleton=1`).Scan(&site, &epoch)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "索引存储身份缺失")
	try.RejectIf(site != op.Actor.SiteID || epoch != op.DataEpoch, platform.CodeStaleResult, false, "索引启动代次或站点不一致")
	var integrity string
	err = tx.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&integrity)
	try.RejectIf(err != nil || integrity != "ok", platform.CodeIntegrityError, false, "索引私有库不可用")
	rows, err := tx.QueryContext(ctx, `SELECT build_id,generation,document_id,space_id FROM active_indexes WHERE site_id=? AND data_epoch=? ORDER BY document_id,space_id`, site, epoch)
	try.IO(err, platform.CodeInternal, false, "活动清单读取失败")
	type pointer struct {
		id, document, space string
		generation          int
	}
	pointers := []pointer{}
	for rows.Next() {
		var p pointer
		if err = rows.Scan(&p.id, &p.generation, &p.document, &p.space); err != nil {
			rows.Close()
			return LoadRuntimeResult{}, platform.NormalizeIOError(err, platform.CodeInternal, false, "活动清单读取失败")
		}
		pointers = append(pointers, p)
	}
	err = rows.Err()
	rows.Close()
	try.IO(err, platform.CodeInternal, false, "活动清单读取失败")
	result := LoadRuntimeResult{Ready: true}
	for _, p := range pointers {
		record := try.Value(indexer.ReadBuildRecord(ctx, tx, op, p.id))
		try.RejectIf(string(record.Build.State) != "active" || record.Build.Generation != p.generation || record.Build.Document.DocumentId != p.document || record.Build.Space.SpaceId != p.space, platform.CodeIntegrityError, false, "活动指针来源或空间不一致，索引不可用")
		_, hash := try.Pair(indexer.ReadGeneration(ctx, tx, record))
		try.RejectIf(hash != record.ManifestHash, platform.CodeIntegrityError, false, "活动清单摘要不一致，索引不可用")
		if p.generation > result.ActiveGeneration {
			result.ActiveGeneration = p.generation
		}
	}
	return result, nil
}
