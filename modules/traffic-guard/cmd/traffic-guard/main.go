// traffic-guard 独立进程与单文件版共用模块装配入口。
package main

import (
	"os"

	"nice-wiki/libs/platform/lifecycle"
	trafficguard "nice-wiki/modules/traffic-guard"
)

func main() {
	os.Exit(lifecycle.RunService(trafficguard.Service()))
}
