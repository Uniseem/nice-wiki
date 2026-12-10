package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

func hermesCommand(ctx context.Context, assets, home, address string) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	_, port, err := net.SplitHostPort(strings.TrimPrefix(address, "http://"))
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, self, "--internal-hermes-sandbox", assets, home, port), nil
}

const (
	fsExec  uint64 = 1 << 0
	fsWrite uint64 = 1 << 1
	fsRead  uint64 = 1 << 2
	fsList  uint64 = 1 << 3
)

func hermesSandboxChild(args []string) (bool, error) {
	if len(args) == 0 || args[0] != "--internal-hermes-sandbox" {
		return false, nil
	}
	if len(args) != 4 || !filepath.IsAbs(args[1]) || !filepath.IsAbs(args[2]) {
		return true, errors.New("Hermes 隔离参数不完整")
	}
	port, err := strconv.ParseUint(args[3], 10, 16)
	if err != nil || port == 0 {
		return true, errors.New("Hermes 内部端口不合法")
	}
	assets, home := args[1], args[2]
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, 1)
	if errno != 0 || abi < 1 {
		return true, errors.New("Hermes 需要 Linux Landlock 文件隔离")
	}
	fsRights := uint64((1 << 13) - 1)
	if abi >= 2 {
		fsRights |= 1 << 13
	}
	if abi >= 3 {
		fsRights |= 1 << 14
	}
	netRights := uint64(0)
	if abi >= 4 {
		netRights = 3
	}
	attr := struct{ FS, Net uint64 }{fsRights, netRights}
	length := uintptr(8)
	if netRights != 0 {
		length = 16
	}
	ruleFD, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), length, 0)
	if errno != 0 {
		return true, errno
	}
	defer unix.Close(int(ruleFD))
	for _, rule := range []struct {
		path     string
		rights   uint64
		required bool
	}{
		{assets, fsExec | fsRead | fsList, true}, {home, fsRights &^ fsExec, true},
		{"/lib", fsRead | fsList, false}, {"/lib64", fsRead | fsList, false}, {"/usr/lib", fsRead | fsList, false},
		{"/dev/null", fsRead | fsWrite, false}, {"/dev/random", fsRead, false}, {"/dev/urandom", fsRead, false}, {"/etc/ld.so.cache", fsRead, false}, {"/etc/localtime", fsRead, false},
	} {
		fd, err := unix.Open(rule.path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			if rule.required {
				return true, err
			}
			continue
		}
		// 内核结构只有 12 字节，末尾的 Go 对齐字节不参与规则。
		pathAttr := struct {
			Access uint64
			Parent int32
		}{rule.rights, int32(fd)}
		_, _, errno = unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, ruleFD, 1, uintptr(unsafe.Pointer(&pathAttr)), 0, 0, 0)
		_ = unix.Close(fd)
		if errno != 0 {
			return true, errno
		}
	}
	if netRights != 0 {
		netAttr := struct{ Access, Port uint64 }{2, port}
		if _, _, errno = unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, ruleFD, 2, uintptr(unsafe.Pointer(&netAttr)), 0, 0, 0); errno != 0 {
			return true, errno
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return true, err
	}
	if _, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, ruleFD, 0, 0); errno != 0 {
		return true, errno
	}
	python := filepath.Join(assets, "python", "bin", "python3.12")
	return true, unix.Exec(python, []string{python, filepath.Join(assets, "wiki_worker.py")}, os.Environ())
}
