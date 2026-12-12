// identity 独立进程与单文件版共用模块装配入口。
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/modules/identity"
	accounts "nice-wiki/modules/identity/internal"
	"nice-wiki/modules/identity/internal/app"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "accounts" {
		os.Exit(runAccounts(os.Args[2:]))
	}
	os.Exit(lifecycle.RunService(identity.Service()))
}

// runAccounts 执行本机账号查询，不启动HTTP服务；配置、运行代次和
// 服务签名依赖仍按正常服务边界读取，避免在未知运行状态下放行查询。
func runAccounts(args []string) int {
	config, err := lifecycle.LoadServiceConfig(args, os.Environ())
	if err != nil {
		return reportAccountsError(err)
	}
	client, err := app.NewRuntimeClient(config)
	if err != nil {
		return reportAccountsError(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	view, err := lifecycle.ReadRuntime(ctx, client)
	if err != nil {
		return reportAccountsError(err)
	}
	ctx = accounts.WithServerAccountIndexContext(ctx, config.DataRoot, view.DataEpoch, view.Phase, view.Maintenance)
	deadline := time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339Nano)
	result, err := accounts.ReadServerAccountIndex(ctx, platform.OperationContext{
		CallerService: "identity",
		Deadline:      deadline,
		DataEpoch:     view.DataEpoch,
	}, accounts.ReadServerAccountIndexInput{})
	if err != nil {
		return reportAccountsError(err)
	}
	for _, account := range result.Index.Accounts {
		fmt.Printf("%s\t%s\n", account.AccountName, account.Status)
	}
	return 0
}

func reportAccountsError(err error) int {
	code := platform.CodeInternal
	var platformErr *platform.Error
	if errors.As(err, &platformErr) {
		code = platformErr.Code
	}
	fmt.Fprintf(os.Stderr, "accounts失败，errorCode=%s\n", code)
	return 1
}
