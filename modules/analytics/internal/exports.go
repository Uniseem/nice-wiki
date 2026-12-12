package analytics

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
)

const exportByteLimit int64 = 32 << 20

type exportWriter struct {
	File  *os.File
	Hash  hash.Hash
	Bytes int64
	Rows  int64
}

// CreateExport生成当前权限已核验的固定快照CSV；明确持久状态不假装文件与SQLite同一事务。
func CreateExport(ctx context.Context, op OperationContext, in CreateExportInput) (_ CreateExportResult, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	rt.exportMu.Lock()
	defer rt.exportMu.Unlock()
	try.RejectIf(in.Kind != "pages" && in.Kind != "audits" && in.Kind != "usage", platform.CodeValidation, false, "导出类型未登记")
	interval, err := ValidateDateRange(ctx, op, ValidateDateRangeInput{From: in.From, To: in.To, MaxDays: 366})
	try.Check(err)
	begin, _ := time.Parse(time.RFC3339Nano, interval.FromUTC)
	end, _ := time.Parse(time.RFC3339Nano, interval.ToUTC)
	if in.Kind == "pages" {
		begin, end, _, err = pageInterval(ctx, op, rt, QueryPageStatisticsInput{From: in.From, To: in.To, Granularity: "hour"})
		try.Check(err)
	}
	input, _ := platform.CanonicalJSON([]string{in.Kind, in.From, in.To})
	digest := platform.HashBytes(input)
	binding, _ := platform.CanonicalJSON([]string{rt.SiteID, rt.Epoch, op.Actor.SubjectID, op.OperationID})
	id := "export." + platform.HashBytes(binding)
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	var old, state, resultJSON, expiry string
	err = tx.QueryRowContext(work, `SELECT filter_hash,state,result_json,expires_at FROM export_runs WHERE export_id=? AND actor_id=? AND data_epoch=?`, id, op.Actor.SubjectID, rt.Epoch).Scan(&old, &state, &resultJSON, &expiry)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		_ = tx.Rollback()
		cancel()
		return CreateExportResult{}, storageError(err)
	}
	if exists {
		_ = tx.Rollback()
		cancel()
		try.RejectIf(state != "preparing" && state != "prepared" && state != "ready" && state != "expired", platform.CodeUnsupportedSchema, false, "未知导出journal状态")
		try.RejectIf(old != digest, platform.CodeConflict, false, "导出操作已绑定不同条件")
		expires, e := time.Parse(analyticsTimeLayout, expiry)
		try.RejectIf(e != nil, platform.CodeIntegrityError, false, "导出到期记录损坏")
		try.RejectIf(!expires.After(time.Now()), platform.CodeGone, false, "导出已过期，请创建新操作")
		if state == "ready" || state == "prepared" {
			if state == "prepared" {
				err = installPreparedExport(ctx, op, rt, id)
				try.Check(err)
			}
			var result CreateExportResult
			try.RejectIf(json.Unmarshal([]byte(resultJSON), &result) != nil, platform.CodeIntegrityError, false, "导出原回执损坏")
			return result, nil
		}
	} else {
		expiry = time.Now().UTC().Add(24 * time.Hour).Format(analyticsTimeLayout)
		_, err = tx.ExecContext(work, `INSERT INTO export_runs(export_id,filter_hash,actor_id,object_ref,expires_at,state,kind,operation_id,data_epoch) VALUES(?,?,?,'',?,'preparing',?,?,?)`, id, digest, op.Actor.SubjectID, expiry, in.Kind, op.OperationID, rt.Epoch)
		if err == nil {
			_, err = advanceWatermark(work, tx, "export-journal")
		}
		if err == nil {
			err = tx.Commit()
		}
		_ = tx.Rollback()
		cancel()
		try.Map(err, storageError)
	}
	// preparing尚无已封存字节，可继续同原请求；prepared以后只核完整原对象，不重新查询。
	path := filepath.Join(rt.Root, "active", "exports", id+".csv.part")
	err = lifecycle.ValidatePrivatePath(path, "regular-file", true)
	try.Check(err)
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return CreateExportResult{}, storageError(err)
	}
	work, _, done, err := lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), rt.Window)
	try.Check(err)
	defer done()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	try.Map(err, storageError)
	defer file.Close()
	writer := &exportWriter{File: file, Hash: sha256.New()}
	snapshot, err := rt.DB.BeginTx(work, &sql.TxOptions{ReadOnly: true})
	try.Map(err, storageError)
	watermark, err := streamExportRows(work, snapshot, op, in.Kind, begin, end, writer)
	_ = snapshot.Rollback()
	try.Check(err)
	err = file.Sync()
	try.Map(err, storageError)
	err = file.Close()
	try.Map(err, storageError)
	err = syncDirectory(filepath.Dir(path), rt.Root)
	try.Check(err)
	ref := platform.ObjectRef{Owner: "analytics", ObjectID: id, Version: 1, SHA256: hex.EncodeToString(writer.Hash.Sum(nil)), MediaType: "text/csv", ByteSize: writer.Bytes}
	result := CreateExportResult{ExportID: id, ObjectRef: ref, ExpiresAt: expiry, Kind: in.Kind, Watermark: watermark}
	refRaw, _ := platform.CanonicalJSON(ref)
	resultRaw, _ := platform.CanonicalJSON(result)
	work, _, tx, cancel, err = beginWrite(ctx, op)
	try.Check(err)
	_, err = tx.ExecContext(work, `UPDATE export_runs SET state='prepared',object_ref=?,result_json=?,source_watermark=? WHERE export_id=? AND state='preparing' AND data_epoch=?`, string(refRaw), string(resultRaw), watermark, id, rt.Epoch)
	if err == nil {
		_, err = advanceWatermark(work, tx, "export-journal")
	}
	if err == nil {
		err = tx.Commit()
	}
	_ = tx.Rollback()
	cancel()
	try.Map(err, storageError)
	err = installPreparedExport(ctx, op, rt, id)
	try.Check(err)
	return result, nil
}

func writeCSVRecord(ctx context.Context, op OperationContext, writer *exportWriter, cells []string) (caught error) {
	defer try.Return(&caught)
	try.Map(ctx.Err(), storageError)
	line := ""
	for i, value := range cells {
		cell := try.Value(ValidateCSVCell(ctx, op, ValidateCSVCellInput{Value: value}))
		if i != 0 {
			line += ","
		}
		line += cell.Escaped
	}
	line += "\r\n"
	try.RejectIf(writer.Bytes+int64(len(line)) > exportByteLimit, platform.CodeBudgetExceeded, false, "CSV超过32MiB私有导出预算")
	n, err := io.WriteString(writer.File, line)
	try.Map(err, storageError)
	if n != len(line) {
		return storageError(io.ErrShortWrite)
	}
	_, _ = writer.Hash.Write([]byte(line))
	writer.Bytes += int64(n)
	return nil
}

func streamExportRows(ctx context.Context, tx *sql.Tx, op OperationContext, kind string, begin, end time.Time, writer *exportWriter) (_ int64, caught error) {
	defer try.Return(&caught)
	query, source := "", ""
	columns := []string{}
	switch kind {
	case "pages":
		source = "pages"
		columns = []string{"periodStart", "documentId", "locale", "views", "visits"}
		query = `SELECT hour,document_id,locale,views,visits FROM hourly_page_counts WHERE hour>=? AND hour<? AND data_epoch=? ORDER BY hour,document_id,locale LIMIT 100001`
	case "audits":
		source = "audits"
		columns = []string{"auditId", "actorId", "action", "resourceId", "resultCode", "occurredAt", "hash", "previousHash"}
		query = `SELECT audit_id,actor_id,action,resource_ref,result_code,occurred_at,hash,previous_hash FROM audit_records WHERE occurred_at>=? AND occurred_at<? AND data_epoch=? ORDER BY seq LIMIT 100001`
	case "usage":
		source = "usage"
		columns = []string{"ledgerEntryId", "ledgerRevision", "operationId", "costClass", "amountMicros", "currency", "state", "occurredAt"}
		query = `SELECT ledger_entry_id,ledger_revision,operation_id,cost_class,amount_micros,currency,state,occurred_at FROM usage_projection_v2 WHERE occurred_at>=? AND occurred_at<? AND data_epoch=? ORDER BY occurred_at,ledger_entry_id LIMIT 100001`
	}
	var revision int64
	try.Map(tx.QueryRowContext(ctx, `SELECT coalesce((SELECT revision FROM aggregation_watermarks WHERE source=?),0)`, source).Scan(&revision), storageError)
	try.Check(writeCSVRecord(ctx, op, writer, columns))
	rows, err := tx.QueryContext(ctx, query, begin.UTC().Format(analyticsTimeLayout), end.UTC().Format(analyticsTimeLayout), op.DataEpoch)
	try.Map(err, storageError)
	defer rows.Close()
	for rows.Next() {
		writer.Rows++
		try.RejectIf(writer.Rows > 100000, platform.CodeBudgetExceeded, false, "导出超过100000行，未截断为成功")
		values := make([]string, len(columns))
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		err = rows.Scan(dest...)
		try.Map(err, storageError)
		if kind == "usage" {
			amount, e := strconv.ParseInt(values[4], 10, 64)
			try.RejectIf(e != nil || amount < 0 || values[5] != "USD" || values[6] == "price_unknown" || values[6] == "charge_unknown", platform.CodeDependencyUnavailable, true, "未知费用不可导出为0")
		}
		err = writeCSVRecord(ctx, op, writer, values)
		try.Check(err)
	}
	return revision, storageError(rows.Err())
}

func installPreparedExport(ctx context.Context, op OperationContext, rt *Runtime, id string) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(!exportObjectNameValid(id), platform.CodeIntegrityError, false, "导出journal对象ID不合法")
	var raw, state string
	try.Map(rt.DB.QueryRowContext(ctx, `SELECT object_ref,state FROM export_runs WHERE export_id=? AND data_epoch=?`, id, rt.Epoch).Scan(&raw, &state), storageError)
	if state == "ready" {
		return nil
	}
	try.RejectIf(state != "prepared", platform.CodeConflict, false, "导出对象未完整准备")
	var ref platform.ObjectRef
	try.RejectIf(json.Unmarshal([]byte(raw), &ref) != nil, platform.CodeIntegrityError, false, "导出对象引用损坏")
	final := filepath.Join(rt.Root, "active", "exports", id+".csv")
	part := final + ".part"
	try.Check(lifecycle.ValidatePrivatePath(final, "regular-file", true))
	if _, err := os.Lstat(final); errors.Is(err, os.ErrNotExist) {
		file, e := verifyExportFile(part, ref)
		try.Check(e)
		_ = file.Close()
		work, _, cancel, e := lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), rt.Window)
		try.Check(e)
		defer cancel()
		e = work.Err()
		try.Map(e, storageError)
		e = os.Rename(part, final)
		try.Map(e, storageError)
		e = syncDirectory(filepath.Dir(final), rt.Root)
		try.Check(e)
	} else if err != nil {
		return storageError(err)
	}
	file := try.Value(verifyExportFile(final, ref))
	_ = file.Close()
	work, _, tx, cancel, err := beginWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	_, err = tx.ExecContext(work, `UPDATE export_runs SET state='ready' WHERE export_id=? AND state='prepared' AND data_epoch=?`, id, rt.Epoch)
	try.Map(err, storageError)
	_, err = advanceWatermark(work, tx, "exports")
	try.Check(err)
	return storageError(tx.Commit())
}

func verifyExportFile(path string, ref platform.ObjectRef) (_ *os.File, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ref.Owner != "analytics" || ref.Version != 1 || ref.MediaType != "text/csv" || ref.ByteSize < 0 || ref.ByteSize > exportByteLimit, platform.CodeIntegrityError, false, "导出对象引用不合法")
	try.Check(lifecycle.ValidatePrivatePath(path, "regular-file", false))
	file, err := os.Open(path)
	try.Map(err, storageError)
	success := false
	defer func() {
		if !success {
			_ = file.Close()
		}
	}()
	info, err := file.Stat()
	try.Map(err, storageError)
	try.RejectIf(info.Size() != ref.ByteSize, platform.CodeIntegrityError, false, "导出长度不符")
	digest := sha256.New()
	_, err = io.Copy(digest, io.LimitReader(file, exportByteLimit+1))
	try.Map(err, storageError)
	try.RejectIf(hex.EncodeToString(digest.Sum(nil)) != ref.SHA256, platform.CodeIntegrityError, false, "导出完整哈希不符")
	_, err = file.Seek(0, io.SeekStart)
	try.Map(err, storageError)
	success = true
	return file, nil
}

// OpenExport只读受控同actor/站点/代次/类型且未过期的不可变CSV，返回前核完整长度hash。
func OpenExport(ctx context.Context, op OperationContext, id, kind string) (_ *os.File, _ platform.ObjectRef, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	try.RejectIf(!exportObjectNameValid(id), platform.CodeNotFound, false, "导出不存在")
	rt.exportMu.Lock()
	defer rt.exportMu.Unlock()
	var actor, storedKind, epoch, expiry, state, raw string
	err = rt.DB.QueryRowContext(ctx, `SELECT actor_id,kind,data_epoch,expires_at,state,object_ref FROM export_runs WHERE export_id=?`, id).Scan(&actor, &storedKind, &epoch, &expiry, &state, &raw)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "导出不存在")
	try.Map(err, storageError)
	try.RejectIf(actor != op.Actor.SubjectID || epoch != op.DataEpoch || storedKind != kind, platform.CodeForbidden, false, "导出主体代次或类型与授权路由不同")
	expires, err := time.Parse(analyticsTimeLayout, expiry)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "导出期限损坏")
	try.RejectIf(!expires.After(time.Now()), platform.CodeGone, false, "导出已过期，请重新创建")
	try.RejectIf(state != "ready", platform.CodeDependencyUnavailable, true, "导出尚未完整安装")
	var ref platform.ObjectRef
	try.RejectIf(json.Unmarshal([]byte(raw), &ref) != nil || ref.ObjectID != id, platform.CodeIntegrityError, false, "导出引用不符")
	file, err := verifyExportFile(filepath.Join(rt.Root, "active", "exports", id+".csv"), ref)
	return file, ref, err
}

// ValidateCSVCell 对危险首字符添加单引号，再按 CSV 规则转义。
func ValidateCSVCell(ctx context.Context, op OperationContext, in ValidateCSVCellInput) (ValidateCSVCellResult, error) {
	value := in.Value
	if len(value) > 0 && strings.ContainsRune("=+@-\t\r\n", rune(value[0])) {
		value = "'" + value
	}
	if strings.ContainsAny(value, ",\r\n\"") {
		value = "\"" + strings.ReplaceAll(value, "\"", "\"\"") + "\""
	}
	return ValidateCSVCellResult{Escaped: value}, nil
}

// RecoverExports只续接真实prepared对象；未完成字节不作为ready，未知旧记录拒绝。
func RecoverExports(ctx context.Context, op OperationContext) (caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	rt.exportMu.Lock()
	defer rt.exportMu.Unlock()
	rows, err := rt.DB.QueryContext(ctx, `SELECT export_id,state,object_ref FROM export_runs WHERE data_epoch=? AND state<>'expired'`, rt.Epoch)
	try.Map(err, storageError)
	type saved struct{ ID, State, Ref string }
	records := []saved{}
	known := map[string]bool{}
	for rows.Next() {
		var rec saved
		if err = rows.Scan(&rec.ID, &rec.State, &rec.Ref); err != nil {
			break
		}
		if !exportObjectNameValid(rec.ID) {
			err = platform.NewError(platform.CodeIntegrityError, false, "导出journal对象ID不合法")
			break
		}
		records = append(records, rec)
		known[rec.ID+".csv"] = true
		known[rec.ID+".csv.part"] = true
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	try.Map(err, storageError)
	entries, err := os.ReadDir(filepath.Join(rt.Root, "active", "exports"))
	try.Map(err, storageError)
	for _, entry := range entries {
		try.RejectIf(!known[entry.Name()] || entry.IsDir(), platform.CodeIntegrityError, false, "发现未登记导出对象，拒绝猜测删除或就绪")
	}
	for _, rec := range records {
		switch rec.State {
		case "prepared":
			err = installPreparedExport(ctx, op, rt, rec.ID)
			try.Check(err)
		case "preparing":
			path := filepath.Join(rt.Root, "active", "exports", rec.ID+".csv.part")
			err = lifecycle.ValidatePrivatePath(path, "regular-file", true)
			try.Check(err)
			if _, e := os.Lstat(path); e == nil {
				work, _, cancel, e := lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), rt.Window)
				try.Check(e)
				e = work.Err()
				if e == nil {
					e = os.Remove(path)
				}
				cancel()
				try.Map(e, storageError)
				e = syncDirectory(filepath.Dir(path), rt.Root)
				try.Check(e)
			} else if !errors.Is(e, os.ErrNotExist) {
				return storageError(e)
			}
		case "ready":
			var ref platform.ObjectRef
			try.RejectIf(json.Unmarshal([]byte(rec.Ref), &ref) != nil, platform.CodeIntegrityError, false, "已封存导出引用损坏")
			file := try.Value(verifyExportFile(filepath.Join(rt.Root, "active", "exports", rec.ID+".csv"), ref))
			_ = file.Close()
		case "expired":
		default:
			return platform.NewError(platform.CodeUnsupportedSchema, false, "未知导出journal状态")
		}
	}
	return nil
}

// PurgeExports保留过期幂等墓碑，旧操作不会因清文件又获得新的24小时授权。
func PurgeExports(ctx context.Context, op OperationContext, in PurgeExportsInput) (_ PurgeExportsResult, caught error) {
	defer try.Return(&caught)
	rt := try.Value(runtimeFrom(ctx, op))
	now, err := time.Parse(time.RFC3339Nano, in.Now)
	try.RejectIf(err != nil, platform.CodeValidation, false, "清理时间不合法")
	rt.exportMu.Lock()
	defer rt.exportMu.Unlock()
	rows, err := rt.DB.QueryContext(ctx, `SELECT export_id FROM export_runs WHERE expires_at<=? AND state<>'expired' AND data_epoch=? ORDER BY expires_at,export_id LIMIT 500`, now.UTC().Format(analyticsTimeLayout), rt.Epoch)
	try.Map(err, storageError)
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	try.Map(err, storageError)
	result := PurgeExportsResult{}
	for _, id := range ids {
		if !exportObjectNameValid(id) {
			return result, platform.NewError(platform.CodeIntegrityError, false, "导出journal对象ID不合法")
		}
		work, _, cancel, e := lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), rt.Window)
		if e != nil {
			return result, e
		}
		for _, suffix := range []string{".csv.part", ".csv"} {
			path := filepath.Join(rt.Root, "active", "exports", id+suffix)
			if e = lifecycle.ValidatePrivatePath(path, "regular-file", true); e != nil {
				break
			}
			if e = work.Err(); e != nil {
				break
			}
			e = os.Remove(path)
			if errors.Is(e, os.ErrNotExist) {
				e = nil
			}
			if e != nil {
				break
			}
		}
		if e == nil {
			e = syncDirectory(filepath.Join(rt.Root, "active", "exports"), rt.Root)
		}
		cancel()
		if e != nil {
			return result, storageError(e)
		}
		work, _, tx, done, e := beginWrite(ctx, op)
		if e != nil {
			return result, e
		}
		_, e = tx.ExecContext(work, `UPDATE export_runs SET state='expired',object_ref='',result_json='' WHERE export_id=? AND data_epoch=?`, id, rt.Epoch)
		if e == nil {
			_, e = advanceWatermark(work, tx, "export-retention")
		}
		if e == nil {
			e = tx.Commit()
		}
		_ = tx.Rollback()
		done()
		if e != nil {
			return result, storageError(e)
		}
		result.Deleted++
	}
	return result, nil
}

// ExportKind只读原记录，不把缺失类型默认为统计或审计。
func ExportKind(ctx context.Context, rt *Runtime, id string) (_ string, caught error) {
	defer try.Return(&caught)
	var kind string
	err := rt.DB.QueryRowContext(ctx, `SELECT kind FROM export_runs WHERE export_id=?`, id).Scan(&kind)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "导出不存在")
	try.Map(err, storageError)
	try.RejectIf(kind != "pages" && kind != "usage" && kind != "audits", platform.CodeIntegrityError, false, "导出类型未登记")
	return kind, nil
}

// 保证固定名字只来自数据库绑定的服务生成ID，不拼接调用方文件路径。
func exportObjectNameValid(id string) bool {
	return strings.HasPrefix(id, "export.") && len(id) == 71 && platform.ValidHash(id[7:])
}
