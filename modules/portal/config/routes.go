// Package config 提供随入口模块发布的合同路由表。
package config

import _ "embed"

//go:embed routes.json
var Routes string
