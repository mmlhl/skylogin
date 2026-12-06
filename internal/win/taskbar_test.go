//go:build windows

package win

import (
	"syscall"
	"testing"
	"unsafe"
)

func TestITaskbarListDeleteAndAddTab(t *testing.T) {
	trayCls, _ := syscall.UTF16PtrFromString("Shell_TrayWnd")
	if tray, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(trayCls)), 0); tray == 0 {
		t.Skip("无 Explorer 任务栏会话（如 CI 无头环境），跳过 ITaskbarList 测试")
	}
	// 验证 COM STA 线程能成功初始化 ITaskbarList 且对真实 HWND 执行 DeleteTab/AddTab 返回 S_OK
	cls, _ := syscall.UTF16PtrFromString("STATIC")
	title, _ := syscall.UTF16PtrFromString("SkyLoginTaskbarTest")
	hInst, _, _ := procGetModule.Call(0)
	hwnd, _, _ := procCreateWinEx.Call(
		0,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(title)),
		wsPopup,
		0, 0, 120, 80,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		t.Fatal("创建测试窗口失败")
	}
	defer procDestroyWin.Call(hwnd)

	if err := setWindowTaskbarSync(hwnd, true); err != nil {
		t.Fatalf("DeleteTab 失败: %v", err)
	}
	if err := setWindowTaskbarSync(hwnd, false); err != nil {
		t.Fatalf("AddTab 失败: %v", err)
	}
}
