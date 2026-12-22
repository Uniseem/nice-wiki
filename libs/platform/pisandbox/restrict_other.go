//go:build !linux

package pisandbox

// restrict 在非 Linux 系统上没有 Landlock，只用于本机开发：子进程仍只开只读工具、环境已清空、工作目录是文档目录，
// 但内核不拦目录外的读取。正式部署都是 Linux。
func restrict(string) error { return nil }
