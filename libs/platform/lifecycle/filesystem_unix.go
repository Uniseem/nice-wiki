//go:build !windows

package lifecycle

import (
	"os"
	"syscall"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// OpenFileNoFollow 只读打开最终路径，拒绝符号链接；调用方继续校验打开前后的文件身份。
func OpenFileNoFollow(path string) (_ *os.File, caught error) {
	defer try.Return(&caught)
	fd := try.Value(syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0))
	return os.NewFile(uintptr(fd), path), nil
}

// ReadFilesystemSpace 返回调用进程实际可用空间与文件系统总空间，单位为字节。
func ReadFilesystemSpace(root string) (_ uint64, _ uint64, caught error) {
	defer try.Return(&caught)
	var stat syscall.Statfs_t
	try.Check(syscall.Statfs(root, &stat))
	try.RejectIf(stat.Bsize <= 0, platform.CodeIntegrityError, false, "文件系统空间单位未知")
	return stat.Bavail * uint64(stat.Bsize), stat.Blocks * uint64(stat.Bsize), nil
}

func checkSingleFileLink(_ string, info os.FileInfo) error {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
		return platform.NewError(platform.CodeIntegrityError, false, "私有权威文件存在硬链接")
	}
	return nil
}
