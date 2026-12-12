package analytics

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"time"
)

// ValidateDateRange 返回左闭右开 UTC 区间；空区间使用最近七天。
func ValidateDateRange(ctx context.Context, op OperationContext, in ValidateDateRangeInput) (_ ValidateDateRangeResult, caught error) {
	defer try.Return(&caught)
	end := time.Now().UTC()
	var err error
	if in.To != "" {
		end, err = time.Parse(time.RFC3339Nano, in.To)
		try.RejectIf(err != nil, platform.CodeValidation, false, "查询结束时间不合法")
	}
	begin := end.AddDate(0, 0, -7)
	if in.From != "" {
		begin, err = time.Parse(time.RFC3339Nano, in.From)
		try.RejectIf(err != nil, platform.CodeValidation, false, "查询开始时间不合法")
	}
	days := in.MaxDays
	if days == 0 {
		days = 366
	}
	try.RejectIf(days < 1 || days > 366, platform.CodeValidation, false, "查询最大天数必须在1至366之间")
	try.RejectIf(!begin.Before(end) || end.Sub(begin) > time.Duration(days)*24*time.Hour, platform.CodeValidation, false, "查询范围超过允许区间")
	return ValidateDateRangeResult{FromUTC: begin.UTC().Format(time.RFC3339Nano), ToUTC: end.UTC().Format(time.RFC3339Nano)}, nil
}

// pageInterval只选择完整小时或唯一部署报表时区的日历桶，避免把部分桶计数冒充任意精确区间。
func pageInterval(ctx context.Context, op OperationContext, rt *Runtime, in QueryPageStatisticsInput) (_ time.Time, _ time.Time, _ string, caught error) {
	defer try.Return(&caught)
	kind := in.Granularity
	if kind == "" {
		kind = "hour"
	}
	try.RejectIf(kind != "hour" && kind != "day", platform.CodeValidation, false, "报表粒度不支持")
	location := time.UTC
	if kind == "day" {
		try.RejectIf(rt.CountingLocation == nil, platform.CodeDependencyUnavailable, true, "可信报表时区尚未配置")
		location = rt.CountingLocation
	}
	now := time.Now().In(location)
	end := now.Truncate(time.Hour)
	if kind == "day" {
		end = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	}
	var err error
	if in.To != "" {
		end, err = time.Parse(time.RFC3339Nano, in.To)
		try.RejectIf(err != nil, platform.CodeValidation, false, "报表结束时间不合法")
	}
	if kind == "day" {
		end = end.In(location)
	}
	begin := end.AddDate(0, 0, -7)
	if in.From != "" {
		begin, err = time.Parse(time.RFC3339Nano, in.From)
		try.RejectIf(err != nil, platform.CodeValidation, false, "报表开始时间不合法")
	}
	if kind == "hour" {
		try.RejectIf(!begin.Equal(begin.UTC().Truncate(time.Hour)) || !end.Equal(end.UTC().Truncate(time.Hour)), platform.CodeValidation, false, "小时报表范围必须对齐UTC整点")
		_, err = ValidateDateRange(ctx, op, ValidateDateRangeInput{From: begin.Format(time.RFC3339Nano), To: end.Format(time.RFC3339Nano), MaxDays: 366})
		try.Check(err)
	} else {
		begin = begin.In(location)
		end = end.In(location)
		try.RejectIf(begin.Hour() != 0 || begin.Minute() != 0 || begin.Second() != 0 || begin.Nanosecond() != 0 || end.Hour() != 0 || end.Minute() != 0 || end.Second() != 0 || end.Nanosecond() != 0 || !begin.Before(end) || end.After(begin.AddDate(0, 0, 366)), platform.CodeValidation, false, "日报范围必须对齐报表时区日界且不超过366个日历日")
	}
	return begin.UTC(), end.UTC(), kind, nil
}
