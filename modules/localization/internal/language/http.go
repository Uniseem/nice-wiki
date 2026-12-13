package language

import (
	"net/http"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
)

// NewLanguageHandlers 绑定已实现的三个语言配置操作，公共边界负责身份和结构校验。
func NewLanguageHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"putLanguage": apivalidate.JSONHandler(PutLanguage, "语言配置输入不可读", func(r *http.Request, input *PutLanguageInput) error {
			if r.PathValue("tag") != input.Language.Tag {
				return platform.NewError(platform.CodeValidation, false, "语言路径与正文不一致")
			}
			if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
				return platform.NewError(platform.CodeValidation, false, "幂等头与正文不一致")
			}
			return nil
		}),
		"setLanguageEnabled": apivalidate.JSONHandler(SetLanguageEnabled, "语言启停输入不可读", func(r *http.Request, input *SetLanguageEnabledInput) error {
			if r.PathValue("tag") != input.Tag {
				return platform.NewError(platform.CodeValidation, false, "语言路径与正文不一致")
			}
			if key := r.Header.Get("Idempotency-Key"); key != "" && key != input.IdempotencyKey {
				return platform.NewError(platform.CodeValidation, false, "幂等头与正文不一致")
			}
			return nil
		}),
		"listLanguages": apivalidate.QueryHandler(ListLanguages),
	}
}
