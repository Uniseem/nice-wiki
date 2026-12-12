package analytics

import (
	"context"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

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
