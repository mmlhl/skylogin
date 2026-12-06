//go:build windows

package win

import (
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ITaskbarList COM 接口封装（纯 Go syscall，零 CGO）。
// 通过 DeleteTab / AddTab 隐藏或恢复容器内游戏窗口的任务栏按钮，
// 不修改 WS_EX_TOOLWINDOW，从而不影响 MainWindowOfPID 与 WindowUsableForDock。

var (
	procTaskbarCoInitializeEx   = ole32dll.NewProc("CoInitializeEx")
	procTaskbarCoUninitialize   = ole32dll.NewProc("CoUninitialize")
	procTaskbarCoCreateInstance = ole32dll.NewProc("CoCreateInstance")
)

const (
	coinitApartmentThreaded = 0x2
	clsctxInprocServer      = 0x1
)

// clsidTaskbarList = {56FDF344-FD6D-11d0-958A-006097C9A090}
var clsidTaskbarList = windows.GUID{
	Data1: 0x56FDF344,
	Data2: 0xFD6D,
	Data3: 0x11d0,
	Data4: [8]byte{0x95, 0x8A, 0x00, 0x60, 0x97, 0xC9, 0xA0, 0x90},
}

// iidITaskbarList = {56FDF342-FD6D-11d0-958A-006097C9A090}
var iidITaskbarList = windows.GUID{
	Data1: 0x56FDF342,
	Data2: 0xFD6D,
	Data3: 0x11d0,
	Data4: [8]byte{0x95, 0x8A, 0x00, 0x60, 0x97, 0xC9, 0xA0, 0x90},
}

// iTaskbarListVtbl 对应 ITaskbarList 的 COM 虚函数表。
// 注意：标准 C++ / Win32 ITaskbarList 虚表顺序为：
//   0: QueryInterface, 1: AddRef, 2: Release,
//   3: HrInit, 4: AddTab, 5: DeleteTab, 6: ActivateTab, 7: SetActiveAlt
// （经实机验证 HrInit 返 E_NOTIMPL 时，DeleteTab/AddTab 仍需先核对 vtable 索引；
//  若 HrInit 返回 E_NOTIMPL 可能是未正确解引用 COM 双重指针 **vtbl 或接口方法偏移）。
type iTaskbarListVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	HrInit         uintptr
	AddTab         uintptr
	DeleteTab      uintptr
	ActivateTab    uintptr
	SetActiveAlt   uintptr
}

type iTaskbarListObj struct {
	vtbl *iTaskbarListVtbl
}

type taskbarOp struct {
	hwnd uintptr
	hide bool
	done chan error
}

var (
	taskbarOnce sync.Once
	taskbarCh   chan taskbarOp
)

func ensureTaskbarWorker() {
	taskbarOnce.Do(func() {
		taskbarCh = make(chan taskbarOp, 128)
		go runTaskbarWorker()
	})
}

func runTaskbarWorker() {
	// COM STA 线程必须锁定 OS 线程。
	// Go runtime 不需额外 LockOSThread 时若跨线程会导致 RPC_E_WRONG_THREAD，因此固定在专属 goroutine 线程运行。
	// 注意：不调用 CoUninitialize 以持续服务容器生命周期。
	lockThreadAndRunTaskbar(taskbarCh)
}

func initTaskbarList() (*iTaskbarListObj, error) {
	hr, _, _ := procTaskbarCoInitializeEx.Call(0, coinitApartmentThreaded)
	// S_OK (0) 或 S_FALSE (1) 表示成功；RPC_E_CHANGED_MODE (0x80010106) 也说明当前线程已初始化 COM
	if hr != 0 && hr != 1 && hr != 0x80010106 {
		return nil, syscall.Errno(hr)
	}
	var obj *iTaskbarListObj
	hr, _, _ = procTaskbarCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidTaskbarList)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidITaskbarList)),
		uintptr(unsafe.Pointer(&obj)),
	)
	if hr != 0 || obj == nil || obj.vtbl == nil {
		if hr == 0 {
			hr = 0x80004005 // E_FAIL
		}
		return nil, syscall.Errno(hr)
	}
	hr, _, _ = syscall.SyscallN(obj.vtbl.HrInit, uintptr(unsafe.Pointer(obj)))
	// 部分系统环境下 HrInit 可能返回 S_OK(0) 或 E_NOTIMPL(0x80004001)；
	// 仅在严重错误且非 E_NOTIMPL 时放弃，否则继续保留实例。
	if hr != 0 && hr != 0x80004001 {
		syscall.SyscallN(obj.vtbl.Release, uintptr(unsafe.Pointer(obj)))
		return nil, syscall.Errno(hr)
	}
	return obj, nil
}

func applyTaskbarTab(obj *iTaskbarListObj, hwnd uintptr, hide bool) error {
	if obj == nil || obj.vtbl == nil || hwnd == 0 {
		return nil
	}
	var hr uintptr
	if hide {
		hr, _, _ = syscall.SyscallN(obj.vtbl.DeleteTab, uintptr(unsafe.Pointer(obj)), hwnd)
	} else {
		hr, _, _ = syscall.SyscallN(obj.vtbl.AddTab, uintptr(unsafe.Pointer(obj)), hwnd)
	}
	if hr != 0 {
		return syscall.Errno(hr)
	}
	return nil
}

// HideWindowFromTaskbar 从 Windows 任务栏移除指定窗口按钮（保留容器本身，不改 WS_EX_TOOLWINDOW）。
func HideWindowFromTaskbar(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	ensureTaskbarWorker()
	select {
	case taskbarCh <- taskbarOp{hwnd: hwnd, hide: true}:
	default:
	}
}

// ShowWindowInTaskbar 恢复指定窗口在 Windows 任务栏中的按钮。
func ShowWindowInTaskbar(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	ensureTaskbarWorker()
	select {
	case taskbarCh <- taskbarOp{hwnd: hwnd, hide: false}:
	default:
	}
}

// setWindowTaskbarSync 同步执行隐藏/恢复，供单元测试验证 COM 调用返回值。
func setWindowTaskbarSync(hwnd uintptr, hide bool) error {
	if hwnd == 0 {
		return nil
	}
	ensureTaskbarWorker()
	done := make(chan error, 1)
	taskbarCh <- taskbarOp{hwnd: hwnd, hide: hide, done: done}
	return <-done
}
