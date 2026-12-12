// site-config 独立进程与单文件版共用模块装配入口。
package main

import (
	"os"

	"nice-wiki/libs/platform/lifecycle"
	siteconfig "nice-wiki/modules/site-config"
)

func main() {
	os.Exit(lifecycle.RunService(siteconfig.Service()))
}
