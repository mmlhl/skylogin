package win

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestSkyTitleHelpers(t *testing.T) {
	if !needsSkyTitleRename("") || !needsSkyTitleRename(SkyDefaultTitle) {
		t.Fatalf("默认标题和空标题应触发改名")
	}
	if needsSkyTitleRename("1 · 账号A") || needsSkyTitleRename("Sky · 123") {
		t.Fatalf("已改名标题不应重复触发改名")
	}
	if got := FormatClientWindowTitle("测试号", 2); got != "2 · 测试号" {
		t.Fatalf("FormatClientWindowTitle = %q, want %q", got, "2 · 测试号")
	}
	if got := FormatClientWindowTitle(SkyDefaultTitle, 1); got != "1 · 光遇" {
		t.Fatalf("默认游戏名应被规范化避免撞单实例，got=%q", got)
	}
	if got := resolveGuardedTitle(42, SkyDefaultTitle, func(uint32) string { return "1 · 小号" }); got != "1 · 小号" {
		t.Fatalf("resolveGuardedTitle 应跳过默认标题并回退 fallback，got=%q", got)
	}
	if got := resolveGuardedTitle(42, "", nil); got != "Sky · 42" {
		t.Fatalf("resolveGuardedTitle 兜底错误，got=%q", got)
	}
}

func createTestSkyWindow(t *testing.T) (hwnd uintptr, closeFn func()) {
	t.Helper()
	ready := make(chan uintptr, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)

		type wndClassExW struct {
			cbSize        uint32
			style         uint32
			lpfnWndProc   uintptr
			cbClsExtra    int32
			cbWndExtra    int32
			hInstance     uintptr
			hIcon         uintptr
			hCursor       uintptr
			hbrBackground uintptr
			lpszMenuName  *uint16
			lpszClassName *uint16
			hIconSm       uintptr
		}
		hInst, _, _ := kernel32dll.NewProc("GetModuleHandleW").Call(0)
		clsU, _ := syscall.UTF16PtrFromString(SkyWindowClass)
		titleU, _ := syscall.UTF16PtrFromString(SkyDefaultTitle)
		defProc := user32dll.NewProc("DefWindowProcW")
		destroyWnd := user32dll.NewProc("DestroyWindow")
		postQuit := user32dll.NewProc("PostQuitMessage")
		getMsg := user32dll.NewProc("GetMessageW")
		dispatchMsg := user32dll.NewProc("DispatchMessageW")
		wp := syscall.NewCallback(func(h, m, w, l uintptr) uintptr {
			if m == 0x0010 {
				destroyWnd.Call(h)
				postQuit.Call(0)
				return 0
			}
			r, _, _ := defProc.Call(h, m, w, l)
			return r
		})
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   wp,
			hInstance:     hInst,
			lpszClassName: clsU,
		}
		user32dll.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
		h, _, _ := user32dll.NewProc("CreateWindowExW").Call(
			0, uintptr(unsafe.Pointer(clsU)), uintptr(unsafe.Pointer(titleU)),
			0, 0, 0, 100, 100, 0, 0, hInst, 0,
		)
		ready <- h
		if h == 0 {
			return
		}
		var msg [6]uintptr
		for {
			r, _, _ := getMsg.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
			if r == 0 || int32(r) == -1 {
				break
			}
			dispatchMsg.Call(uintptr(unsafe.Pointer(&msg[0])))
		}
		user32dll.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(clsU)), hInst)
	}()

	hwnd = <-ready
	if hwnd == 0 {
		t.Skip("测试环境无法创建 Win32 窗口")
	}
	return hwnd, func() {
		user32dll.NewProc("PostMessageW").Call(hwnd, 0x0010, 0, 0)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func TestEnsureAllSkyTitlesRenamed(t *testing.T) {
	hwnd, closeFn := createTestSkyWindow(t)
	defer closeFn()

	if cur := getWindowTitleRaw(hwnd); cur != SkyDefaultTitle {
		t.Fatalf("初始标题应为 %q，实际=%q", SkyDefaultTitle, cur)
	}
	n := EnsureAllSkyTitlesRenamed(func(pid uint32) string {
		return "1 · 单元测试号"
	})
	if n < 1 {
		t.Fatalf("EnsureAllSkyTitlesRenamed 应至少改名 1 个窗口，实际=%d", n)
	}
	if cur := getWindowTitleRaw(hwnd); cur != "1 · 单元测试号" {
		t.Fatalf("改名后标题应为 %q，实际=%q", "1 · 单元测试号", cur)
	}
}

func TestWatchSkyWindowTitleOnceExitsAfterRename(t *testing.T) {
	hwnd, closeFn := createTestSkyWindow(t)
	defer closeFn()

	myPID := uint32(os.Getpid())
	WatchSkyWindowTitleOnce(myPID, "2 · 启动期自动改名")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		titleWatch.mu.Lock()
		running := titleWatch.running
		pending := len(titleWatch.pending)
		titleWatch.mu.Unlock()
		if getWindowTitleRaw(hwnd) == "2 · 启动期自动改名" && !running && pending == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	titleWatch.mu.Lock()
	running := titleWatch.running
	pending := len(titleWatch.pending)
	titleWatch.mu.Unlock()
	t.Fatalf("启动期改名完成后协程应立即退出：title=%q running=%v pending=%d", getWindowTitleRaw(hwnd), running, pending)
}
