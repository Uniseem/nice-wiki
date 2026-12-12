// portal 独立进程与单文件版共用模块装配入口。
package main

import (
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/portal"
)

func main() {
	lifecycle.RunService(portal.Service())
}
