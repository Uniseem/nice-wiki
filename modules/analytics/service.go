// Package analytics 暴露模块装配入口。
package analytics

import (
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/analytics/internal/app"
)

// Service 返回模块的应用工厂。
func Service() platform.ServiceSpec {
	return lifecycle.Service(app.ModuleSlug, app.BuildApplication, app.NewRuntimeClient)
}
