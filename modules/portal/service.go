// Package portal 暴露模块装配入口。
package portal

import (
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/portal/internal/app"
)

// Service 返回模块的应用工厂。
func Service() platform.ServiceSpec {
	return lifecycle.Service(app.ModuleSlug, app.BuildApplication, app.NewRuntimeClient)
}
