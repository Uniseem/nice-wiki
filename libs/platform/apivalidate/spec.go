package apivalidate

import "github.com/getkin/kin-openapi/openapi3"

// T 保留服务生成代码共用的规格类型名。
type T = openapi3.T

// LoadSpec 为各服务内嵌规格提供同一加载入口。
func LoadSpec(data []byte) (*openapi3.T, error) {
	return openapi3.NewLoader().LoadFromData(data)
}
