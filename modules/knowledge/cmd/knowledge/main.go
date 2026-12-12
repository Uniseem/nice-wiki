// knowledge 独立进程与单文件版共用模块装配入口。
package main

import (
	"os"

	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/knowledge"
)

func main() {
	handled, err := knowledge.RunParserChild()
	if handled {
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(lifecycle.RunService(knowledge.Service()))
}
