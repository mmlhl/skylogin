package win

import (
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	comdlg32dll      = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFile  = comdlg32dll.NewProc("GetOpenFileNameW")
	procGetSaveFile  = comdlg32dll.NewProc("GetSaveFileNameW")
	procCommDlgErr   = comdlg32dll.NewProc("CommDlgExtendedError")
	ole32dll         = syscall.NewLazyDLL("ole32.dll")
	procCoInitialize = ole32dll.NewProc("CoInitializeEx")
)

const (
	ofnExplorer        = 0x00080000
	ofnFileMustExist   = 0x00001000
	ofnPathMustExist   = 0x00000800
	ofnNoChangeDir     = 0x00000008
	ofnOverwritePrompt = 0x00000002
)

type openFileName struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

// utf16z 把若干字符串拼成以 0 分隔、双 0 结尾的过滤器串。
func utf16z(parts ...string) []uint16 {
	var out []uint16
	for _, p := range parts {
		u, _ := syscall.UTF16FromString(p)
		out = append(out, u[:len(u)-1]...)
		out = append(out, 0)
	}
	out = append(out, 0)
	return out
}

// PickExeFile 弹出系统文件选择框，返回选中的路径；用户取消时返回空串。
func PickExeFile(title string) (string, error) {
	// 通用对话框需要 COM 初始化；失败也不影响使用
	procCoInitialize.Call(0, 2) // COINIT_APARTMENTTHREADED

	buf := make([]uint16, 1024)
	filter := utf16z("光遇主程序 (sky.exe)", "sky.exe", "程序 (*.exe)", "*.exe")
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	defExt, _ := syscall.UTF16PtrFromString("exe")

	ofn := openFileName{
		lpstrFilter:  &filter[0],
		nFilterIndex: 1,
		lpstrFile:    &buf[0],
		nMaxFile:     uint32(len(buf)),
		lpstrTitle:   titlePtr,
		lpstrDefExt:  defExt,
		flags:        ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir,
	}
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))

	r, _, _ := procGetOpenFile.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", nil // 取消
	}
	return syscall.UTF16ToString(buf), nil
}

// PickBackupFile 弹出系统文件选择框，让用户选择 .zip 或 .json 备份文件；取消时返回空串。
func PickBackupFile(title, filter string) (string, error) {
	// 通用对话框需要 COM 初始化；失败也不影响使用
	procCoInitialize.Call(0, 2) // COINIT_APARTMENTTHREADED

	buf := make([]uint16, 1024)
	var filterPtr *uint16
	filterU16 := encodeFilter(filter)
	if len(filterU16) > 0 {
		filterPtr = &filterU16[0]
	}

	titlePtr, _ := syscall.UTF16PtrFromString(title)

	ofn := openFileName{
		lpstrFilter:  filterPtr,
		nFilterIndex: 1,
		lpstrFile:    &buf[0],
		nMaxFile:     uint32(len(buf)),
		lpstrTitle:   titlePtr,
		flags:        ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir,
	}
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))

	r, _, _ := procGetOpenFile.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		extErr, _, _ := procCommDlgErr.Call()
		if extErr == 0 {
			return "", nil // 用户取消
		}
		return "", fmt.Errorf("打开文件对话框失败 (0x%x)", extErr)
	}
	return syscall.UTF16ToString(buf), nil
}

// encodeFilter 把传入的过滤器串编码为 UTF-16，并确保末尾以双 0 结尾。
func encodeFilter(filter string) []uint16 {
	if filter == "" {
		return nil
	}
	u := utf16.Encode([]rune(filter))
	for len(u) < 2 || u[len(u)-1] != 0 || u[len(u)-2] != 0 {
		u = append(u, 0)
	}
	return u
}

// PickSaveFile 弹出系统保存文件对话框，返回用户选择的保存路径；取消时返回空串。
func PickSaveFile(title, defaultName, filter string) (string, error) {
	// 通用对话框需要 COM 初始化；失败也不影响使用
	procCoInitialize.Call(0, 2) // COINIT_APARTMENTTHREADED

	buf := make([]uint16, 1024)
	if defaultName != "" {
		if defU16, err := syscall.UTF16FromString(defaultName); err == nil {
			copy(buf[:len(buf)-1], defU16)
		}
	}

	var filterPtr *uint16
	filterU16 := encodeFilter(filter)
	if len(filterU16) > 0 {
		filterPtr = &filterU16[0]
	}

	titlePtr, _ := syscall.UTF16PtrFromString(title)
	var defExtPtr *uint16
	if ext := strings.TrimPrefix(filepath.Ext(defaultName), "."); ext != "" {
		defExtPtr, _ = syscall.UTF16PtrFromString(ext)
	}

	ofn := openFileName{
		lpstrFilter:  filterPtr,
		nFilterIndex: 1,
		lpstrFile:    &buf[0],
		nMaxFile:     uint32(len(buf)),
		lpstrTitle:   titlePtr,
		lpstrDefExt:  defExtPtr,
		flags:        ofnExplorer | ofnOverwritePrompt | ofnPathMustExist | ofnNoChangeDir,
	}
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))

	r, _, _ := procGetSaveFile.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		extErr, _, _ := procCommDlgErr.Call()
		if extErr == 0 {
			return "", nil // 用户取消
		}
		return "", fmt.Errorf("打开保存对话框失败 (0x%x)", extErr)
	}
	return syscall.UTF16ToString(buf), nil
}
