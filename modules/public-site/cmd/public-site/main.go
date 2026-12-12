// public-site 独立进程与单文件版共用模块装配入口。
package main

import (
	"os"

	"nice-wiki/libs/platform/lifecycle"
	publicsite "nice-wiki/modules/public-site"
)

func main() {
	os.Exit(lifecycle.RunService(publicsite.Service()))
}
