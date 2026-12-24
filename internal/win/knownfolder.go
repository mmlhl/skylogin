//go:build windows

package win

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	// FOLDERID_Pictures: {33E28130-4E1E-4676-835A-98395C3BC3BB}
	folderIDPictures = windows.GUID{
		Data1: 0x33E28130,
		Data2: 0x4E1E,
		Data3: 0x4676,
		Data4: [8]byte{0x83, 0x5A, 0x98, 0x39, 0x5C, 0x3B, 0xC3, 0xBB},
	}
)

const (
	fsctlSetReparsePoint   = 0x000900A4
	ioReparseTagMountPoint = 0xA0000003
)

// PicturesDir 返回当前用户的「图片」库目录（支持用户在 Windows 中重定向后的真实路径）。
func PicturesDir() (string, error) {
	var ptr uintptr
	hr, _, _ := procSHGetKnownFolderPath.Call(
		uintptr(unsafe.Pointer(&folderIDPictures)),
		0,
		0,
		uintptr(unsafe.Pointer(&ptr)),
	)
	if int32(hr) >= 0 && ptr != 0 {
		defer procCoTaskMemFree.Call(ptr)
		dir := windows.UTF16PtrToString((*uint16)(unsafe.Pointer(ptr)))
		if strings.TrimSpace(dir) != "" {
			return filepath.Clean(dir), nil
		}
	}
	if home := strings.TrimSpace(os.Getenv("USERPROFILE")); home != "" {
		return filepath.Join(home, "Pictures"), nil
	}
	return "", fmt.Errorf("无法定位用户图片目录 (hr=0x%08x)", uint32(hr))
}

// IsReparseDir 判断路径是否为目录重解析点（NTFS Junction 或目录符号链接）。
func IsReparseDir(path string) bool {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return false
	}
	const want = windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT
	return attrs&want == want
}

// RemoveDirLink 仅当 path 是目录重解析点（Junction/Symlink）时安全删除链接本身，
// 绝不穿透删除目标目录内的任何文件。若路径不存在返回 nil。
func RemoveDirLink(path string) error {
	if !IsReparseDir(path) {
		return nil
	}
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// CreateDirLink 在 linkPath 创建指向 targetDir 的目录链接。
//
// 优先使用 NTFS 目录联接点（Junction，支持跨盘且无需特殊特权），
// 若目标不是本地 NTFS 路径（如网络共享 UNC）再回退到目录符号链接（os.Symlink）。
// 调用前若 linkPath 已是空目录或旧链接，会先替换；若内含真实文件则拒绝覆盖以防误删。
func CreateDirLink(linkPath, targetDir string) error {
	targetAbs, err := filepath.Abs(targetDir)
	if err != nil {
		return fmt.Errorf("解析目标目录失败: %w", err)
	}
	if err := os.MkdirAll(targetAbs, 0o755); err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return fmt.Errorf("创建链接父目录失败: %w", err)
	}

	// 若 linkPath 已存在：是链接或空目录则先移除；含文件时拒绝覆盖。
	if IsReparseDir(linkPath) {
		if err := os.Remove(linkPath); err != nil {
			return fmt.Errorf("清理旧目录链接失败: %w", err)
		}
	} else if st, err := os.Lstat(linkPath); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("路径已存在且不是目录: %s", linkPath)
		}
		entries, err := os.ReadDir(linkPath)
		if err != nil {
			return fmt.Errorf("检查原目录失败: %w", err)
		}
		if len(entries) > 0 {
			return fmt.Errorf("原目录非空，跳过建立链接以防覆盖已有文件: %s", linkPath)
		}
		if err := os.Remove(linkPath); err != nil {
			return fmt.Errorf("移除空目录失败: %w", err)
		}
	}

	// 优先建 NTFS Junction（本地盘符路径），普通权限和管理员权限均可直接成功。
	if !strings.HasPrefix(targetAbs, `\\`) {
		if err := createJunction(linkPath, targetAbs); err == nil {
			return nil
		}
	}

	// 回退到目录符号链接（支持 UNC 网络路径等场景）。
	if err := os.Symlink(targetAbs, linkPath); err != nil {
		return fmt.Errorf("创建目录链接失败: %w", err)
	}
	return nil
}

// createJunction 通过 DeviceIoControl(FSCTL_SET_REPARSE_POINT) 创建 NTFS 目录联接点。
func createJunction(linkPath, targetAbs string) error {
	if err := os.Mkdir(linkPath, 0o755); err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(linkPath)
		}
	}()

	linkPtr, err := syscall.UTF16PtrFromString(linkPath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		linkPtr,
		windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	subName := `\??\` + targetAbs
	subUTF16, err := syscall.UTF16FromString(subName)
	if err != nil {
		return err
	}
	printUTF16, err := syscall.UTF16FromString(targetAbs)
	if err != nil {
		return err
	}

	// UTF16FromString 末尾已带 NUL，规范中 Length 不含末尾 NUL，PathBuffer 中仍保留 NUL。
	subBytes := (len(subUTF16) - 1) * 2
	printBytes := (len(printUTF16) - 1) * 2
	pathBufBytes := (len(subUTF16) + len(printUTF16)) * 2
	// MountPointReparseBuffer 头部 8 字节 + PathBuffer
	reparseDataLen := 8 + pathBufBytes
	totalLen := 8 + reparseDataLen

	buf := make([]byte, totalLen)
	putU32 := func(off int, v uint32) {
		buf[off] = byte(v)
		buf[off+1] = byte(v >> 8)
		buf[off+2] = byte(v >> 16)
		buf[off+3] = byte(v >> 24)
	}
	putU16 := func(off int, v uint16) {
		buf[off] = byte(v)
		buf[off+1] = byte(v >> 8)
	}

	// REPARSE_DATA_BUFFER 公共头
	putU32(0, ioReparseTagMountPoint)
	putU16(4, uint16(reparseDataLen))
	putU16(6, 0)
	// MountPointReparseBuffer 字段
	putU16(8, 0)                      // SubstituteNameOffset
	putU16(10, uint16(subBytes))      // SubstituteNameLength
	putU16(12, uint16(subBytes+2))    // PrintNameOffset
	putU16(14, uint16(printBytes))    // PrintNameLength

	off := 16
	for _, u := range subUTF16 {
		putU16(off, u)
		off += 2
	}
	for _, u := range printUTF16 {
		putU16(off, u)
		off += 2
	}

	var returned uint32
	if err := windows.DeviceIoControl(
		h,
		fsctlSetReparsePoint,
		&buf[0],
		uint32(len(buf)),
		nil,
		0,
		&returned,
		nil,
	); err != nil {
		return err
	}
	cleanup = false
	return nil
}
