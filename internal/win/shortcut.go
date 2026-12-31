//go:build windows

package win

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows ShellLink COM 接口封装（纯 Go syscall，零 CGO）。
// 用于创建桌面快捷方式（.lnk）并写入 SLDF_RUNAS_USER（以管理员身份运行）标记。

var (
	procSHGetKnownFolderPath = shell32dll.NewProc("SHGetKnownFolderPath")
)

var (
	clsidShellLink = windows.GUID{
		Data1: 0x00021401,
		Data2: 0x0000,
		Data3: 0x0000,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIShellLinkW = windows.GUID{
		Data1: 0x000214F9,
		Data2: 0x0000,
		Data3: 0x0000,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIPersistFile = windows.GUID{
		Data1: 0x0000010B,
		Data2: 0x0000,
		Data3: 0x0000,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIShellLinkDataList = windows.GUID{
		Data1: 0x45E2B4AE,
		Data2: 0xB1C3,
		Data3: 0x11D0,
		Data4: [8]byte{0xB9, 0x2F, 0x00, 0xA0, 0xC9, 0x03, 0x12, 0xE1},
	}
	folderIDDesktop = windows.GUID{
		Data1: 0xB4BFCC3A,
		Data2: 0xDB2C,
		Data3: 0x424C,
		Data4: [8]byte{0xB0, 0x29, 0x7F, 0xE9, 0x9A, 0x87, 0xC6, 0x41},
	}
)

const (
	sldfRunAsUser       = 0x00002000
	shortcutStgmRead    = 0x0
	shortcutSlgpRawPath = 0x4
)

type iUnknownVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
}

type iShellLinkWVtbl struct {
	QueryInterface      uintptr
	AddRef              uintptr
	Release             uintptr
	GetPath             uintptr
	GetIDList           uintptr
	SetIDList           uintptr
	GetDescription      uintptr
	SetDescription      uintptr
	GetWorkingDirectory uintptr
	SetWorkingDirectory uintptr
	GetArguments        uintptr
	SetArguments        uintptr
	GetHotkey           uintptr
	SetHotkey           uintptr
	GetShowCmd          uintptr
	SetShowCmd          uintptr
	GetIconLocation     uintptr
	SetIconLocation     uintptr
	SetRelativePath     uintptr
	Resolve             uintptr
	SetPath             uintptr
}

type iPersistFileVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetClassID     uintptr
	IsDirty        uintptr
	Load           uintptr
	Save           uintptr
}

type iShellLinkDataListVtbl struct {
	QueryInterface  uintptr
	AddRef          uintptr
	Release         uintptr
	AddDataBlock    uintptr
	CopyDataBlock   uintptr
	RemoveDataBlock uintptr
	GetFlags        uintptr
	SetFlags        uintptr
}

type comObj struct {
	vtbl uintptr
}

// ShortcutOptions 描述一个要创建的 Windows 快捷方式（.lnk）。
type ShortcutOptions struct {
	LinkPath    string
	TargetPath  string
	Arguments   string
	WorkingDir  string
	Description string
	IconPath    string
	IconIndex   int32
	RunAsAdmin  bool
}

// DesktopDir 返回当前用户的桌面目录（支持重定向后的真实桌面路径）。
func DesktopDir() (string, error) {
	var ptr uintptr
	hr, _, _ := procSHGetKnownFolderPath.Call(
		uintptr(unsafe.Pointer(&folderIDDesktop)),
		0,
		0,
		uintptr(unsafe.Pointer(&ptr)),
	)
	if int32(hr) >= 0 && ptr != 0 {
		defer procCoTaskMemFree.Call(ptr)
		dir := windows.UTF16PtrToString((*uint16)(unsafe.Pointer(ptr)))
		if strings.TrimSpace(dir) != "" {
			return dir, nil
		}
	}
	if home := strings.TrimSpace(os.Getenv("USERPROFILE")); home != "" {
		return filepath.Join(home, "Desktop"), nil
	}
	return "", fmt.Errorf("无法定位桌面目录 (hr=0x%08x)", uint32(hr))
}

// SanitizeShortcutName 清理快捷方式文件名中的非法字符并限制长度。
func SanitizeShortcutName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r < 0x20:
			continue
		case strings.ContainsRune(`\/:*?"<>|`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	cleaned := strings.Trim(strings.TrimSpace(b.String()), ".")
	if cleaned == "" {
		return "未命名"
	}
	runes := []rune(cleaned)
	if len(runes) > 48 {
		cleaned = strings.TrimSpace(string(runes[:48]))
	}
	if cleaned == "" {
		return "未命名"
	}
	return cleaned
}

func comRelease(obj *comObj) {
	if obj == nil {
		return
	}
	vt := (*iUnknownVtbl)(unsafe.Pointer(obj.vtbl))
	_, _, _ = syscall.SyscallN(vt.Release, uintptr(unsafe.Pointer(obj)))
}

func comQueryInterface(obj *comObj, iid *windows.GUID) (*comObj, int32) {
	var out *comObj
	vt := (*iUnknownVtbl)(unsafe.Pointer(obj.vtbl))
	hr, _, _ := syscall.SyscallN(
		vt.QueryInterface,
		uintptr(unsafe.Pointer(obj)),
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&out)),
	)
	return out, int32(hr)
}

// CreateShortcut 创建 Windows 快捷方式（.lnk），并在 RunAsAdmin=true 时写入管理员运行标记。
func CreateShortcut(opts ShortcutOptions) error {
	if strings.TrimSpace(opts.LinkPath) == "" {
		return fmt.Errorf("快捷方式路径不能为空")
	}
	if strings.TrimSpace(opts.TargetPath) == "" {
		return fmt.Errorf("快捷方式目标程序不能为空")
	}
	if err := os.MkdirAll(filepath.Dir(opts.LinkPath), 0o755); err != nil {
		return fmt.Errorf("创建快捷方式目录失败: %w", err)
	}

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := procTaskbarCoInitializeEx.Call(0, coinitApartmentThreaded)
		// S_OK (0) 或 S_FALSE (1) 表示当前 STA 已就绪，需配对 CoUninitialize
		needUninit := int32(hr) == 0 || int32(hr) == 1
		if int32(hr) < 0 && uint32(hr) != 0x80010106 {
			errCh <- fmt.Errorf("CoInitializeEx 失败: 0x%08x", uint32(hr))
			return
		}
		if needUninit {
			defer procTaskbarCoUninitialize.Call()
		}

		var linkObj *comObj
		hr, _, _ = procTaskbarCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidShellLink)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIShellLinkW)),
			uintptr(unsafe.Pointer(&linkObj)),
		)
		if int32(hr) < 0 || linkObj == nil {
			errCh <- fmt.Errorf("CoCreateInstance(ShellLink) 失败: 0x%08x", uint32(hr))
			return
		}
		defer comRelease(linkObj)

		vt := (*iShellLinkWVtbl)(unsafe.Pointer(linkObj.vtbl))
		targetPtr, err := windows.UTF16PtrFromString(opts.TargetPath)
		if err != nil {
			errCh <- err
			return
		}
		if hr, _, _ := syscall.SyscallN(vt.SetPath, uintptr(unsafe.Pointer(linkObj)), uintptr(unsafe.Pointer(targetPtr))); int32(hr) < 0 {
			errCh <- fmt.Errorf("SetPath 失败: 0x%08x", uint32(hr))
			return
		}

		if opts.Arguments != "" {
			argsPtr, err := windows.UTF16PtrFromString(opts.Arguments)
			if err != nil {
				errCh <- err
				return
			}
			if hr, _, _ := syscall.SyscallN(vt.SetArguments, uintptr(unsafe.Pointer(linkObj)), uintptr(unsafe.Pointer(argsPtr))); int32(hr) < 0 {
				errCh <- fmt.Errorf("SetArguments 失败: 0x%08x", uint32(hr))
				return
			}
		}

		if opts.WorkingDir != "" {
			dirPtr, err := windows.UTF16PtrFromString(opts.WorkingDir)
			if err != nil {
				errCh <- err
				return
			}
			if hr, _, _ := syscall.SyscallN(vt.SetWorkingDirectory, uintptr(unsafe.Pointer(linkObj)), uintptr(unsafe.Pointer(dirPtr))); int32(hr) < 0 {
				errCh <- fmt.Errorf("SetWorkingDirectory 失败: 0x%08x", uint32(hr))
				return
			}
		}

		if opts.Description != "" {
			descPtr, err := windows.UTF16PtrFromString(opts.Description)
			if err != nil {
				errCh <- err
				return
			}
			if hr, _, _ := syscall.SyscallN(vt.SetDescription, uintptr(unsafe.Pointer(linkObj)), uintptr(unsafe.Pointer(descPtr))); int32(hr) < 0 {
				errCh <- fmt.Errorf("SetDescription 失败: 0x%08x", uint32(hr))
				return
			}
		}

		iconPath := opts.IconPath
		if iconPath == "" {
			iconPath = opts.TargetPath
		}
		iconPtr, err := windows.UTF16PtrFromString(iconPath)
		if err != nil {
			errCh <- err
			return
		}
		if hr, _, _ := syscall.SyscallN(vt.SetIconLocation, uintptr(unsafe.Pointer(linkObj)), uintptr(unsafe.Pointer(iconPtr)), uintptr(opts.IconIndex)); int32(hr) < 0 {
			errCh <- fmt.Errorf("SetIconLocation 失败: 0x%08x", uint32(hr))
			return
		}

		if opts.RunAsAdmin {
			dlObj, hr := comQueryInterface(linkObj, &iidIShellLinkDataList)
			if hr < 0 || dlObj == nil {
				errCh <- fmt.Errorf("QueryInterface(IShellLinkDataList) 失败: 0x%08x", uint32(hr))
				return
			}
			dlVt := (*iShellLinkDataListVtbl)(unsafe.Pointer(dlObj.vtbl))
			var flags uint32
			hrGet, _, _ := syscall.SyscallN(dlVt.GetFlags, uintptr(unsafe.Pointer(dlObj)), uintptr(unsafe.Pointer(&flags)))
			if int32(hrGet) < 0 {
				comRelease(dlObj)
				errCh <- fmt.Errorf("GetFlags 失败: 0x%08x", uint32(hrGet))
				return
			}
			hrSet, _, _ := syscall.SyscallN(dlVt.SetFlags, uintptr(unsafe.Pointer(dlObj)), uintptr(flags|sldfRunAsUser))
			comRelease(dlObj)
			if int32(hrSet) < 0 {
				errCh <- fmt.Errorf("SetFlags 失败: 0x%08x", uint32(hrSet))
				return
			}
		}

		pfObj, hrPF := comQueryInterface(linkObj, &iidIPersistFile)
		if hrPF < 0 || pfObj == nil {
			errCh <- fmt.Errorf("QueryInterface(IPersistFile) 失败: 0x%08x", uint32(hrPF))
			return
		}
		defer comRelease(pfObj)

		pfVt := (*iPersistFileVtbl)(unsafe.Pointer(pfObj.vtbl))
		linkPtr, err := windows.UTF16PtrFromString(opts.LinkPath)
		if err != nil {
			errCh <- err
			return
		}
		if hrSave, _, _ := syscall.SyscallN(pfVt.Save, uintptr(unsafe.Pointer(pfObj)), uintptr(unsafe.Pointer(linkPtr)), 1); int32(hrSave) < 0 {
			errCh <- fmt.Errorf("保存快捷方式失败: 0x%08x", uint32(hrSave))
			return
		}

		errCh <- nil
	}()

	return <-errCh
}

func queryShortcutPath(vt *iShellLinkWVtbl, linkObj *comObj, flags uintptr) (string, int32) {
	buf := make([]uint16, 1024)
	hr, _, _ := syscall.SyscallN(
		vt.GetPath,
		uintptr(unsafe.Pointer(linkObj)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		0,
		flags,
	)
	if int32(hr) < 0 {
		return "", int32(hr)
	}
	return strings.TrimSpace(windows.UTF16ToString(buf)), int32(hr)
}

// ReadShortcutTarget 通过纯 Go COM（IPersistFile::Load + IShellLinkW::GetPath）读取 .lnk 快捷方式的目标路径。
func ReadShortcutTarget(lnkPath string) (string, error) {
	if strings.TrimSpace(lnkPath) == "" {
		return "", fmt.Errorf("快捷方式路径不能为空")
	}

	type readResult struct {
		target string
		err    error
	}
	resCh := make(chan readResult, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := procTaskbarCoInitializeEx.Call(0, coinitApartmentThreaded)
		// S_OK (0) 或 S_FALSE (1) 表示当前 STA 已就绪，需配对 CoUninitialize
		needUninit := int32(hr) == 0 || int32(hr) == 1
		if int32(hr) < 0 && uint32(hr) != 0x80010106 {
			resCh <- readResult{err: fmt.Errorf("CoInitializeEx 失败: 0x%08x", uint32(hr))}
			return
		}
		if needUninit {
			defer procTaskbarCoUninitialize.Call()
		}

		var linkObj *comObj
		hr, _, _ = procTaskbarCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidShellLink)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIShellLinkW)),
			uintptr(unsafe.Pointer(&linkObj)),
		)
		if int32(hr) < 0 || linkObj == nil {
			resCh <- readResult{err: fmt.Errorf("CoCreateInstance(ShellLink) 失败: 0x%08x", uint32(hr))}
			return
		}
		defer comRelease(linkObj)

		pfObj, hrPF := comQueryInterface(linkObj, &iidIPersistFile)
		if hrPF < 0 || pfObj == nil {
			resCh <- readResult{err: fmt.Errorf("QueryInterface(IPersistFile) 失败: 0x%08x", uint32(hrPF))}
			return
		}
		defer comRelease(pfObj)

		pfVt := (*iPersistFileVtbl)(unsafe.Pointer(pfObj.vtbl))
		linkPtr, err := windows.UTF16PtrFromString(lnkPath)
		if err != nil {
			resCh <- readResult{err: err}
			return
		}
		if hrLoad, _, _ := syscall.SyscallN(
			pfVt.Load,
			uintptr(unsafe.Pointer(pfObj)),
			uintptr(unsafe.Pointer(linkPtr)),
			shortcutStgmRead,
		); int32(hrLoad) < 0 {
			resCh <- readResult{err: fmt.Errorf("加载快捷方式失败: 0x%08x", uint32(hrLoad))}
			return
		}

		vt := (*iShellLinkWVtbl)(unsafe.Pointer(linkObj.vtbl))
		target, hrGet := queryShortcutPath(vt, linkObj, shortcutSlgpRawPath)
		if hrGet < 0 || target == "" {
			target, hrGet = queryShortcutPath(vt, linkObj, 0)
			if hrGet < 0 {
				resCh <- readResult{err: fmt.Errorf("读取快捷方式目标失败: 0x%08x", uint32(hrGet))}
				return
			}
		}

		resCh <- readResult{target: target}
	}()

	res := <-resCh
	return res.target, res.err
}
