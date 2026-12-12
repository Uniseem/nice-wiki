// media 独立进程与单文件版共用模块装配入口。
package main

import (
	"os"

	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/media"
)

func main() {
	os.Exit(lifecycle.RunService(media.Service()))
}
