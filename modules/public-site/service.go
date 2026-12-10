// Package publicsite 暴露模块装配入口。
package publicsite

import (
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/public-site/internal/app"
)

// Service 返回模块的应用工厂。
func Service() platform.ServiceSpec {
	return lifecycle.Service(app.ModuleSlug, app.BuildApplication, app.NewRuntimeClient)
}
