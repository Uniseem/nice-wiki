package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/maintenance"
)

type HermesConsoleResult = maintenance.ConsoleView

type SendHermesMessageInput struct {
	Text string `json:"text"`
}

type HermesConsoleAccepted struct {
	Accepted bool `json:"accepted"`
}

func consoleScope(op OperationContext) maintenance.Scope {
	return maintenance.Scope{SiteID: op.Actor.SiteID, DataEpoch: op.DataEpoch}
}

// ReadHermesConsole 返回当前站点的 Hermes 状态和维护流水。
func ReadHermesConsole(ctx context.Context, op OperationContext, after int64, before int64) (HermesConsoleResult, error) {
	console := maintenance.CurrentConsole()
	if console == nil {
		return HermesConsoleResult{Status: "disabled", Entries: []maintenance.ConsoleEntry{}}, nil
	}
	result, err := console.View(ctx, consoleScope(op), after, before)
	return result, platform.NormalizeIOError(err, platform.CodeInternal, false, "维护流水读取失败")
}

func SendHermesMessage(ctx context.Context, op OperationContext, id Identifier, input SendHermesMessageInput) (HermesConsoleAccepted, error) {
	err := maintenance.CurrentConsole().Send(ctx, consoleScope(op), id, input.Text)
	return HermesConsoleAccepted{Accepted: err == nil}, platform.NormalizeIOError(err, platform.CodeInternal, false, "维护消息写入失败")
}

func RestartHermes(ctx context.Context, op OperationContext, id Identifier) (HermesConsoleAccepted, error) {
	err := maintenance.CurrentConsole().ForceRestart(ctx, consoleScope(op), id)
	return HermesConsoleAccepted{Accepted: err == nil}, platform.NormalizeIOError(err, platform.CodeInternal, false, "重启请求写入失败")
}

// serveHermesConsole 由入口在同源、会话、权限和 CSRF 检查完成后调用。
func serveHermesConsole(ctx context.Context, op OperationContext, runtime *ProxyRuntime, action string) (ProxyRequestResult, error) {
	status := http.StatusAccepted
	var value any
	var err error
	id := runtime.Request.Header.Get("Idempotency-Key")
	switch action {
	case "readHermesConsole":
		query, parseErr := url.ParseQuery(runtime.Query)
		if parseErr != nil {
			return ProxyRequestResult{}, platform.NewError(platform.CodeValidation, false, "维护历史分页参数不合法")
		}
		cursor := map[string]int64{}
		for key, values := range query {
			if len(values) != 1 || (key != "after" && key != "before") {
				return ProxyRequestResult{}, platform.NewError(platform.CodeValidation, false, "维护历史分页参数不合法")
			}
			n, parseErr := strconv.ParseInt(values[0], 10, 64)
			if parseErr != nil || n <= 0 {
				return ProxyRequestResult{}, platform.NewError(platform.CodeValidation, false, "维护历史分页参数不合法")
			}
			cursor[key] = n
		}
		if len(cursor) > 1 {
			return ProxyRequestResult{}, platform.NewError(platform.CodeValidation, false, "维护历史一次只能沿一个方向读取")
		}
		value, err = ReadHermesConsole(ctx, op, cursor["after"], cursor["before"])
		status = http.StatusOK
	case "sendHermesMessage":
		var input SendHermesMessageInput
		if maintenance.Decode(bytes.NewReader(runtime.Body), &input) != nil {
			return ProxyRequestResult{}, platform.NewError(platform.CodeValidation, false, "维护消息格式不合法")
		}
		value, err = SendHermesMessage(ctx, op, id, input)
	case "restartHermes":
		if len(runtime.Body) != 0 {
			return ProxyRequestResult{}, platform.NewError(platform.CodeValidation, false, "重启请求使用空正文")
		}
		value, err = RestartHermes(ctx, op, id)
	default:
		return ProxyRequestResult{}, platform.NewError(platform.CodeNotFound, false, "维护面板操作未登记")
	}
	if err != nil {
		return ProxyRequestResult{}, err
	}
	runtime.Writer.Header().Set("Cache-Control", "no-store")
	runtime.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	runtime.Writer.WriteHeader(status)
	runtime.ResponseStarted = true
	_ = json.NewEncoder(runtime.Writer).Encode(value)
	return ProxyRequestResult{Status: status, Owner: "portal"}, nil
}
