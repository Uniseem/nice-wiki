package modelagent

// ToolResult 是原生工具回调返回的只读材料。
type ToolResult struct {
	Content, Title string
	IsError        bool
}
