package runtime

import (
	"encoding/json"
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/problem"
)

// CatalogHandler 统一模型目录和凭据接口的操作身份与响应头。权限仍由各操作校验。
func CatalogHandler(status int, run apivalidate.Operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		op, ok := platform.OperationContextFrom(r.Context())
		if !ok {
			_ = problem.WriteProblem(w, problem.FromError(platform.NewError(platform.CodeUnauthenticated, false, "缺少可信服务操作上下文"), platform.NewIdentifier()))
			return
		}
		result, err := run(r, op)
		if err != nil {
			_ = problem.WriteProblem(w, problem.FromError(err, op.RequestID))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(result)
	})
}

// MatchIdempotencyKey 核对可选幂等头与正文中的同一标识。
func MatchIdempotencyKey(r *http.Request, expected string) error {
	if key := r.Header.Get("Idempotency-Key"); key != "" && key != expected {
		return platform.NewError(platform.CodeValidation, false, "请求幂等头与正文不一致")
	}
	return nil
}

// CatalogWrite 将路径资源和可选幂等头与正文核对后再写入。
func CatalogWrite[I, O any](status int, run apivalidate.Business[I, O], path, label, invalid string, keys func(*I) (id, idempotencyKey string)) http.Handler {
	return CatalogHandler(status, apivalidate.Body(run, invalid, func(r *http.Request, input *I) error {
		id, expected := keys(input)
		if key := r.Header.Get("Idempotency-Key"); r.PathValue(path) != id || key != "" && key != expected {
			return platform.NewError(platform.CodeValidation, false, "%s路径或幂等头与正文不一致", label)
		}
		return nil
	}))
}
