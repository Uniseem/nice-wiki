// nw-keys 维护模块部署使用的签名密钥与信任锚。
package main

import (
	"flag"
	"fmt"
	"os"

	"nice-wiki/libs/platform/keygen"
)

func main() {
	servicesPath := flag.String("services", "deploy/config/services.json", "服务清单路径")
	anchorsPath := flag.String("out", "deploy/config/trust-anchors.json", "公钥表输出路径")
	budgetDir := flag.String("budget-dir", "", "匿名预算密钥目录；给出时确保其中有一把预算密钥")
	rotate := flag.Bool("rotate", false, "生成新keyId并保留旧公钥一个过渡期")
	delegationKeys := flag.Int("delegation-keys", 1, "portal委托密钥对数量")
	flag.Parse()
	if err := keygen.FromFile(*servicesPath, *anchorsPath, *rotate, *delegationKeys, *budgetDir); err != nil {
		fmt.Fprintf(os.Stderr, "nw-keys: %s\n", err)
		os.Exit(1)
	}
}
