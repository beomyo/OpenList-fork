//go:build !windows

package videothumb

import "os"

// setSparse 在非 Windows 平台上无需特殊处理（Truncate 即创建稀疏文件）。
func setSparse(*os.File) error { return nil }
