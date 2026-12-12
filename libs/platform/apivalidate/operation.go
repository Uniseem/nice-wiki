package apivalidate

import (
	"context"
	"encoding/json"
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/problem"
)

// Operation 只接收通过服务身份、用户权限和 OpenAPI 校验的请求。
type Operation func(*http.Request, platform.OperationContext) (any, error)

type Business[I, O any] func(context.Context, platform.OperationContext, I) (O, error)

func Read[I, O any](run Business[I, O], input func(*http.Request) I) Operation {
	return func(r *http.Request, op platform.OperationContext) (any, error) {
		var value I
		if input != nil {
			value = input(r)
		}
		return run(r.Context(), op, value)
	}
}

// Body 只做类型转换和资源路径绑定。不同接口对路径和正文冲突的处理由 bind 指定。
func Body[I, O any](run Business[I, O], invalid string, bind func(*http.Request, *I) error) Operation {
	return func(r *http.Request, op platform.OperationContext) (any, error) {
		var value I
		if json.NewDecoder(r.Body).Decode(&value) != nil {
			return nil, platform.NewError(platform.CodeValidation, false, "%s", invalid)
		}
		if bind != nil {
			if err := bind(r, &value); err != nil {
				return nil, err
			}
		}
		return run(r.Context(), op, value)
	}
}

func MatchPath[I any](param, message string, id func(*I) string) func(*http.Request, *I) error {
	return func(r *http.Request, input *I) error {
		if id(input) != r.PathValue(param) {
			return platform.NewError(platform.CodeValidation, false, "%s", message)
		}
		return nil
	}
}

// BoundAPI 为需要运行时依赖的操作注入领域上下文。
type BoundAPI struct {
	Bind    func(context.Context) context.Context
	Missing string
}

func (api BoundAPI) Context(r *http.Request) (context.Context, platform.OperationContext, error) {
	op, ok := platform.OperationContextFrom(r.Context())
	if !ok || api.Bind == nil {
		return nil, op, platform.NewError(platform.CodeUnauthenticated, false, "%s", api.Missing)
	}
	return api.Bind(r.Context()), op, nil
}

func (api BoundAPI) Handle(status int, run Operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, op, err := api.Context(r)
		var result any
		if err == nil {
			result, err = run(r.WithContext(ctx), op)
		}
		WriteResult(w, op, status, result, err)
	})
}

func WriteResult(w http.ResponseWriter, op platform.OperationContext, status int, result any, err error) {
	if err != nil {
		_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
		return
	}
	raw, err := json.Marshal(result)
	if err != nil {
		_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeInternal, false, "结果编码失败"), op.RequestID))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
