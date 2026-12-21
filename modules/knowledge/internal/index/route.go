package index

import (
	"context"
	"encoding/json"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// ProfileDeclaration 是网关路由里解析出的档位。
type ProfileDeclaration struct {
	Version     int64    `json:"version"`
	ProfileID   string   `json:"profileId"`
	CostClass   string   `json:"costClass"`
	Tier        string   `json:"tier"`
	Models      []string `json:"orderedModelIds"`
	Concurrency int      `json:"concurrency"`
}

// TaskRoute 是网关给出的一次任务路由：档位和不透明的路由版本。
type TaskRoute struct {
	TaskID       string             `json:"taskId"`
	Profile      ProfileDeclaration `json:"profile"`
	RouteVersion string             `json:"routeVersion"`
}

// ReadTaskRoute 读网关当前的任务路由；没配知识库模型时网关返回 NOT_FOUND。
func ReadTaskRoute(ctx context.Context, op platform.OperationContext, runtime Runtime, taskID string) (_ TaskRoute, caught error) {
	defer try.Return(&caught)
	validate := runtime.Validators["GatewayResolveTaskRouteResult"]
	try.RejectIf(runtime.Gateway == nil || validate == nil, platform.CodeDependencyUnavailable, false, "任务路由权威未装配")
	raw := try.Value(runtime.Gateway.ResolveTaskRoute(ServiceOperation(ctx, op), struct {
		TaskID    string `json:"taskId"`
		CostClass string `json:"costClass"`
	}{taskID, op.CostClass}))
	try.Check(validate(raw))
	var authority struct {
		Resolved struct {
			Profile    ProfileDeclaration `json:"profile"`
			Assignment struct {
				TaskID string `json:"taskId"`
			} `json:"assignment"`
		} `json:"resolved"`
		RouteVersion string `json:"routeVersion"`
	}
	try.RejectIf(json.Unmarshal(raw, &authority) != nil || authority.Resolved.Assignment.TaskID != taskID || authority.Resolved.Profile.CostClass != op.CostClass, platform.CodeIntegrityError, false, "任务路由范围或费用类别不一致")
	return TaskRoute{TaskID: taskID, Profile: authority.Resolved.Profile, RouteVersion: authority.RouteVersion}, nil
}
