// qa 独立进程与单文件版共用模块装配入口。
package main

import (
	"os"

	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/pisandbox"
	"nice-wiki/modules/qa"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == pisandbox.ChildCommand {
		os.Exit(pisandbox.Main(os.Args[2]))
	}
	os.Exit(lifecycle.RunService(qa.Service()))
}
