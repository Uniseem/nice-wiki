package platform

import "unicode/utf8"

// Clip 按 Unicode 字符截断文本，保留完整 UTF8 编码。
func Clip(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit])
}
