// Package knowledge 暴露模块装配入口。
package knowledge

import (
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/knowledge/internal/app"
	"nice-wiki/modules/knowledge/internal/extract"
)

// Service 返回模块的应用工厂。
func Service() platform.ServiceSpec {
	return lifecycle.Service(app.ModuleSlug, app.BuildApplication, app.NewRuntimeClient)
}

// RunParserChild 执行本模块的隔离解析子入口。
func RunParserChild() (bool, error) { return extract.RunPDFParserChild() }
