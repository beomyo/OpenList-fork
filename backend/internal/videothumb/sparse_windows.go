//go:build windows

package videothumb

import (
	"os"
	"syscall"
)

// setSparse 在 Windows 上把文件标记为稀疏文件（FSCTL_SET_SPARSE）。
func setSparse(f *os.File) error {
	const fsctlSetSparse = 0x000900C4
	var returned uint32
	return syscall.DeviceIoControl(
		syscall.Handle(f.Fd()),
		fsctlSetSparse,
		nil, 0,
		nil, 0,
		&returned,
		nil,
	)
}
