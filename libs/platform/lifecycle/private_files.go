package lifecycle

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// OpenPrivateDirectory 从文件系统根逐段打开私有目录，拒绝符号链接并在打开前后核对身份。
func OpenPrivateDirectory(path string, create bool) (_ *os.Root, caught error) {
	defer try.Return(&caught)
	absolute, err := filepath.Abs(path)
	try.RejectIf(err != nil, platform.CodeValidation, false, "私有目录路径不合法")
	volume := filepath.VolumeName(absolute)
	base := volume + string(filepath.Separator)
	root := try.Value(os.OpenRoot(base))
	relative := strings.TrimPrefix(absolute, base)
	if relative == "" {
		return root, nil
	}
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		info, err := root.Lstat(part)
		if errors.Is(err, os.ErrNotExist) && create {
			if err := root.Mkdir(part, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				root.Close()
				return nil, normalizePrivateIO(err, "建立私有目录失败")
			}
			if err := syncRoot(root); err != nil {
				root.Close()
				return nil, err
			}
			info, err = root.Lstat(part)
		}
		try.Detail(err, normalizePrivateIO, "私有目录不可读取")
		try.RejectIf(!info.IsDir() || info.Mode()&os.ModeSymlink != 0, platform.CodeIntegrityError, false, "私有目录包含链接或非目录")
		next, err := root.OpenRoot(part)
		try.Detail(err, normalizePrivateIO, "打开私有目录失败")
		opened, statErr := next.Stat(".")
		after, lstatErr := root.Lstat(part)
		if statErr != nil || lstatErr != nil || !os.SameFile(info, opened) || !os.SameFile(info, after) {
			next.Close()
			root.Close()
			return nil, platform.NewError(platform.CodeIntegrityError, false, "私有目录在打开时改变")
		}
		root.Close()
		root = next
	}
	return root, nil
}

// SyncDirectory 持久化目录项，调用方负责先核对目录身份。
func SyncDirectory(path string) (caught error) {
	defer try.Return(&caught)
	directory := try.Value(os.Open(path))
	defer directory.Close()
	try.RejectIf(directory.Sync() != nil, platform.CodeDependencyUnavailable, true, "目录fsync失败")
	return nil
}

func syncRoot(root *os.Root) (caught error) {
	defer try.Return(&caught)
	directory := try.Value(root.Open("."))
	defer directory.Close()
	try.RejectIf(directory.Sync() != nil, platform.CodeDependencyUnavailable, true, "目录fsync失败")
	return nil
}

// ReadPrivateFile 通过已核对的目录句柄读取有界普通文件，打开前后都核对路径身份。
func ReadPrivateFile(root *os.Root, name string, maxBytes int64) (_ []byte, caught error) {
	defer try.Return(&caught)
	before, err := root.Lstat(name)
	try.Detail(err, normalizePrivateIO, "私有文件不可读取")
	try.RejectIf(!before.Mode().IsRegular() || before.Size() < 0 || before.Size() > maxBytes, platform.CodeIntegrityError, false, "私有文件类型或大小不合法")
	file, err := root.OpenFile(name, os.O_RDONLY|noFollow|nonBlocking, 0)
	try.Detail(err, normalizePrivateIO, "私有文件不可打开")
	defer file.Close()
	opened, err := file.Stat()
	try.RejectIf(err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened), platform.CodeIntegrityError, false, "私有文件在打开时改变")
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	try.Detail(err, normalizePrivateIO, "读取私有文件失败")
	after, err := root.Lstat(name)
	try.RejectIf(err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) || int64(len(raw)) > maxBytes, platform.CodeIntegrityError, false, "私有文件读取边界发生变化")
	return raw, nil
}

// WritePrivateFile 先写入临时文件并 fsync，再以 Link 排他发布不可变对象或用 Rename 替换 head。
func WritePrivateFile(root *os.Root, name string, raw []byte, immutable bool, maxBytes int64) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(int64(len(raw)) > maxBytes, platform.CodeIntegrityError, false, "私有文件超过大小上限")
	if info, err := root.Lstat(name); err == nil {
		try.RejectIf(!info.Mode().IsRegular(), platform.CodeIntegrityError, false, "私有目标不是普通文件")
	} else if !errors.Is(err, os.ErrNotExist) {
		return normalizePrivateIO(err, "私有目标状态不可读")
	}
	temporary := ".private-" + platform.NewIdentifier()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollow, 0o600)
	try.Detail(err, normalizePrivateIO, "私有临时文件不可写")
	defer root.Remove(temporary)
	if _, err := file.Write(raw); err != nil {
		file.Close()
		return normalizePrivateIO(err, "写入私有文件失败")
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return normalizePrivateIO(err, "私有文件fsync失败")
	}
	try.Detail(file.Close(), normalizePrivateIO, "关闭私有文件失败")
	if immutable {
		err = root.Link(temporary, name)
		if errors.Is(err, os.ErrExist) {
			existing := try.Value(ReadPrivateFile(root, name, maxBytes))
			try.RejectIf(string(existing) != string(raw), platform.CodeIntegrityError, false, "不可变私有文件被异内容复用")
		} else {
			try.Detail(err, normalizePrivateIO, "发布不可变私有文件失败")
		}
	} else {
		try.Detail(root.Rename(temporary, name), normalizePrivateIO, "原子替换私有文件失败")
	}
	return syncRoot(root)
}

func normalizePrivateIO(err error, message string) error {
	if err == nil {
		return nil
	}
	var public *platform.Error
	if errors.As(err, &public) {
		return public
	}
	return platform.NewError(platform.CodeDependencyUnavailable, true, "%s", message)
}
