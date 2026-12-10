// Package jobs 暴露模块装配入口。
package jobs

import (
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/jobs/internal/app"
)

// Service 返回模块的应用工厂。
func Service() platform.ServiceSpec {
	return lifecycle.Service(app.ModuleSlug, app.BuildApplication, app.NewRuntimeClient)
}
