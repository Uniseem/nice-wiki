package apivalidate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/problem"
)

// Operation 只接收通过服务身份、用户权限和 OpenAPI 校验的请求。
type Operation func(*http.Request, platform.OperationContext) (any, error)

type Business[I, O any] func(context.Context, platform.OperationContext, I) (O, error)

// JSONHandler 统一平台边界后的正文解码与 JSON 响应。
func JSONHandler[I, O any](run Business[I, O], invalid string, binds ...func(*http.Request, *I) error) http.Handler {
	return Handler(http.StatusOK, true, JSONOperation(run, invalid, binds...))
}

func Read[I, O any](run Business[I, O], inputs ...func(*http.Request) I) Operation {
	return func(r *http.Request, op platform.OperationContext) (any, error) {
		var value I
		if len(inputs) > 0 && inputs[0] != nil {
			value = inputs[0](r)
		}
		return run(r.Context(), op, value)
	}
}

// Body 只做类型转换和资源路径绑定。不同接口对路径和正文冲突的处理由 bind 指定。
func Body[I, O any](run Business[I, O], invalid string, binds ...func(*http.Request, *I) error) Operation {
	return jsonOperation(run, invalid, true, binds...)
}

// JSONOperation 允许无正文的 JSON 操作。
func JSONOperation[I, O any](run Business[I, O], invalid string, binds ...func(*http.Request, *I) error) Operation {
	return jsonOperation(run, invalid, false, binds...)
}

func jsonOperation[I, O any](run Business[I, O], invalid string, required bool, binds ...func(*http.Request, *I) error) Operation {
	return func(r *http.Request, op platform.OperationContext) (any, error) {
		var value I
		if required || r.Body != nil && r.ContentLength != 0 {
			if json.NewDecoder(r.Body).Decode(&value) != nil {
				return nil, platform.NewError(platform.CodeValidation, false, "%s", invalid)
			}
		}
		for _, bind := range binds {
			if bind != nil {
				if err := bind(r, &value); err != nil {
					return nil, err
				}
			}
		}
		return run(r.Context(), op, value)
	}
}

// Paths 将OpenAPI路径参数写入同名JSON字段，供只含正文的绑定入口复用。
func Paths[I any](message string, fields ...string) func(*http.Request, *I) error {
	return func(r *http.Request, input *I) error {
		value := reflect.ValueOf(input).Elem()
		typ := value.Type()
		for _, name := range fields {
			path := r.PathValue(name)
			if path == "" {
				continue
			}
			index := -1
			for i := 0; i < typ.NumField(); i++ {
				jsonName := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
				if jsonName == name || strings.EqualFold(typ.Field(i).Name, name) {
					index = i
					break
				}
			}
			if index < 0 || !value.Field(index).CanSet() || value.Field(index).Kind() != reflect.String {
				return platform.NewError(platform.CodeValidation, false, "%s", message)
			}
			value.Field(index).SetString(path)
		}
		return nil
	}
}

// Post 绑定已经由 OpenAPI 校验的 JSON 正文。
func Post[I, O any](run Business[I, O]) Operation {
	return Body(run, "请求正文不可读")
}

// Idempotent 将路径参数和可选幂等头绑定到无需正文的 GET、HEAD 或 DELETE 操作。
func Idempotent[I, O any](run Business[I, O]) Operation {
	return Query(run)
}

// Input 按输入结构体的 path/query 标签绑定 GET 或 HEAD 参数。
func Input[I, O any](run Business[I, O]) Operation {
	return Query(run)
}

// Query 按 path/query 标签绑定参数，未标标签时使用 JSON 字段名匹配路径或查询参数。
// 默认值只用于缺省查询字段。
func Query[I, O any](run Business[I, O], defaults ...I) Operation {
	var initial I
	if len(defaults) > 0 {
		initial = defaults[0]
	}
	return func(r *http.Request, op platform.OperationContext) (any, error) {
		value := initial
		if err := bindTags(reflect.ValueOf(&value).Elem(), r, r.URL.Query()); err != nil {
			return nil, err
		}
		return run(r.Context(), op, value)
	}
}

// QueryHandler 统一平台边界后的查询绑定与 JSON 响应。
func QueryHandler[I, O any](run Business[I, O], defaults ...I) http.Handler {
	return Handler(http.StatusOK, true, Query(run, defaults...))
}

// BindQuery 按结构体标签绑定已校验的查询和路径参数。
func BindQuery[I any](target *I, r *http.Request) error {
	return bindTags(reflect.ValueOf(target).Elem(), r, r.URL.Query())
}

func bindTags(value reflect.Value, r *http.Request, query url.Values) error {
	typ := value.Type()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		target := value.Field(i)
		path, name := field.Tag.Get("path"), field.Tag.Get("query")
		if path == "-" || name == "-" {
			continue
		}
		jsonName := strings.Split(field.Tag.Get("json"), ",")[0]
		if jsonName == "" && field.Name != "" {
			jsonName = strings.ToLower(field.Name[:1]) + field.Name[1:]
		}
		if path == "" && name == "" {
			if r.PathValue(jsonName) != "" {
				path = jsonName
			} else if _, present := query[jsonName]; present {
				name = jsonName
			}
		}
		if path == "" && name == "" {
			switch jsonName {
			case "idempotencyKey":
				if key := r.Header.Get("Idempotency-Key"); key != "" {
					target.SetString(key)
				}
				continue
			case "expectedRevision":
				if raw := r.URL.Query().Get(jsonName); raw != "" {
					if err := assignQuery(target, []string{raw}); err != nil {
						return err
					}
				}
				continue
			}
			if target.Kind() == reflect.Struct && target.Type() != reflect.TypeFor[platform.OperationContext]() && target.Type() != reflect.TypeFor[platform.AuthContext]() {
				if err := bindTags(target, r, query); err != nil {
					return err
				}
			}
			continue
		}
		var raw []string
		if path != "" {
			raw = []string{r.PathValue(path)}
		} else {
			values, present := query[name]
			if !present || len(values) == 0 {
				continue
			}
			raw = values
		}
		if err := assignQuery(target, raw); err != nil {
			return platform.NewError(platform.CodeValidation, false, "请求参数无法转换")
		}
	}
	return nil
}

func assignQuery(target reflect.Value, raw []string) error {
	if target.Kind() == reflect.Pointer {
		target.Set(reflect.New(target.Type().Elem()))
		return assignQuery(target.Elem(), raw[:1])
	}
	if target.Kind() == reflect.Slice && target.Type().Elem().Kind() == reflect.String {
		target.Set(reflect.ValueOf(raw).Convert(target.Type()))
		return nil
	}
	switch target.Kind() {
	case reflect.String:
		target.SetString(raw[0])
	case reflect.Bool:
		value, err := strconv.ParseBool(raw[0])
		if err != nil {
			return err
		}
		target.SetBool(value)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		value, err := strconv.ParseInt(raw[0], 0, target.Type().Bits())
		if err != nil {
			return err
		}
		target.SetInt(value)
	default:
		return platform.NewError(platform.CodeValidation, false, "请求参数类型不支持")
	}
	return nil
}

// Handler 处理已完成公共入口校验的操作，并统一 JSON 响应。
func Handler(status int, noStore bool, run Operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, ok := platform.OperationContextFrom(r.Context())
		if !ok {
			WriteResult(w, op, status, nil, platform.NewError(platform.CodeUnauthenticated, false, "缺少可信服务操作上下文"))
			return
		}
		if noStore {
			w.Header().Set("Cache-Control", "no-store")
		}
		result, err := run(r, op)
		WriteResult(w, op, status, result, err)
	})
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

func (api BoundAPI) Handle(status int, noStore bool, run Operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if noStore {
			w.Header().Set("Cache-Control", "no-store")
		}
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
		_ = problem.WriteError(w, err, op.RequestID)
		return
	}
	raw, err := json.Marshal(result)
	if err != nil {
		_ = problem.WriteError(w, platform.NewError(platform.CodeInternal, false, "结果编码失败"), op.RequestID)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// WriteRequestProblem 使用公共入口建立的可信操作请求号输出错误。
func WriteRequestProblem(w http.ResponseWriter, r *http.Request, err error) {
	op, _ := platform.OperationContextFrom(r.Context())
	_ = problem.WriteError(w, err, op.RequestID)
}
