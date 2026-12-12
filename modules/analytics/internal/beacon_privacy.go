package analytics

import (
	"context"
	"time"

	"nice-wiki/libs/platform"
)

// BindReportingTimeZone在当前代次固定计数日界线；未知旧hash不能猜测来源时区。
func BindReportingTimeZone(ctx context.Context, rt *Runtime, name string, view platform.RuntimeView) error {
	if name == "" {
		return nil
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return platform.NewError(platform.CodeValidation, false, "可信报表时区不合法")
	}
	var stored string
	if err = rt.DB.QueryRowContext(ctx, `SELECT reporting_timezone FROM analytics_meta WHERE singleton=1`).Scan(&stored); err != nil {
		return storageError(err)
	}
	if stored != "" && stored != name {
		return platform.NewError(platform.CodeVersionMismatch, false, "当前代次已有不同报表时区")
	}
	if stored == "" {
		if view.Maintenance || view.Phase != platform.PhaseRunning {
			return platform.NewError(platform.CodeLocked, true, "维护阶段不能首次绑定报表时区")
		}
		tx, e := rt.DB.BeginTx(ctx, nil)
		if e != nil {
			return storageError(e)
		}
		defer tx.Rollback()
		var count int64
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM beacon_inbox`).Scan(&count); err != nil {
			return storageError(err)
		}
		if count != 0 {
			return platform.NewError(platform.CodeIntegrityError, false, "旧匿名明细缺少可证明的计数时区")
		}
		if _, err = tx.ExecContext(ctx, `UPDATE analytics_meta SET reporting_timezone=? WHERE singleton=1 AND reporting_timezone=''`, name); err != nil {
			return storageError(err)
		}
		if _, err = advanceWatermark(ctx, tx, "reporting-config"); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return storageError(err)
		}
	}
	rt.CountingLocation = location
	return nil
}
