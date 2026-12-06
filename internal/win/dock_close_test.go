//go:build windows

package win

import (
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestDockCloseEndpointAndBody(t *testing.T) {
	cases := map[string]string{
		"http://127.0.0.1:63009/?mode=dock&dockId=dock-1": "http://127.0.0.1:63009/api/dock/close-container",
		"http://127.0.0.1:1/":                             "http://127.0.0.1:1/api/dock/close-container",
		"":                                                "",
		"?mode=dock":                                      "",
		"not a url://":                                    "",
		"/local/path":                                     "",
	}
	for in, want := range cases {
		if got := dockCloseEndpoint(in); got != want {
			t.Errorf("dockCloseEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
	// 请求体和容器页 ✕ 发的一致：dockId 原样转义，stopGames 必须为 true
	if got, want := dockCloseBody(`dock-"1"`), `{"dockId":"dock-\"1\"","stopGames":true}`; got != want {
		t.Errorf("dockCloseBody = %s, want %s", got, want)
	}
}

// dockCloseTestWindow 建一个隐藏的弹出式测试窗口并装上容器宿主的子类过程。
func dockCloseTestWindow(t *testing.T, rt *dockHostRuntime) uintptr {
	t.Helper()
	create := user32dll.NewProc("CreateWindowExW")
	class, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := create.Call(0, uintptr(unsafe.Pointer(class)), 0, 0x80000000, 0, 0, 40, 40, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatalf("创建测试窗口失败：%v", err)
	}
	rt.hwnd = hwnd

	activeDockHostMu.Lock()
	old := activeDockHost
	activeDockHost = rt
	activeDockHostMu.Unlock()
	t.Cleanup(func() {
		activeDockHostMu.Lock()
		activeDockHost = old
		activeDockHostMu.Unlock()
	})
	if ok, _, _ := procSetWindowSubclass.Call(hwnd, dockHostSubclassCb, dockSubclassID, 0); ok == 0 {
		user32dll.NewProc("DestroyWindow").Call(hwnd)
		t.Fatal("SetWindowSubclass 失败")
	}
	return hwnd
}

// pumpTestMessages 把本线程队列里的消息派发干净。
func pumpTestMessages() {
	var m trayMsg
	for {
		r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove)
		if r == 0 {
			return
		}
		procTranslateMsg.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMsg.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func windowAlive(hwnd uintptr) bool {
	ok, _, _ := procIsWindow.Call(hwnd)
	return ok != 0
}

// 任务栏「关闭窗口」/ 缩略图 ✕ / Alt+F4 都会给容器窗口发 WM_CLOSE：必须先通知登录器
// 连带关游戏，窗口不能直接销毁；登录器应答后再补一条 WM_CLOSE 完成关闭。
func TestDockHostSystemCloseNotifiesLauncherFirst(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	requests := make(chan string, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- r.Method + " " + r.URL.Path + " " + r.Header.Get("Content-Type") + " " + string(body)
		// 先扣住不应答：确认第一个 WM_CLOSE 不会直接销毁窗口
		<-release
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	defer close(release)

	hwnd := dockCloseTestWindow(t, &dockHostRuntime{
		dockID:   "dock-close-test",
		closeAPI: dockCloseEndpoint(server.URL + "/?mode=dock&dockId=dock-close-test"),
	})

	procPostMessageW.Call(hwnd, wmClose, 0, 0)
	pumpTestMessages()
	if !windowAlive(hwnd) {
		t.Fatal("系统关闭被直接放行：窗口已销毁，登录器没机会连带关游戏")
	}

	var got string
	select {
	case got = <-requests:
	case <-time.After(3 * time.Second):
		t.Fatal("登录器没收到关闭容器的请求")
	}
	if want := "POST /api/dock/close-container application/json " + dockCloseBody("dock-close-test"); got != want {
		t.Fatalf("请求不对：\n got %s\nwant %s", got, want)
	}

	// 登录器应答（且没有结束本进程）后，宿主补发的 WM_CLOSE 走默认处理，窗口才销毁
	release <- struct{}{}
	deadline := time.Now().Add(3 * time.Second)
	for windowAlive(hwnd) && time.Now().Before(deadline) {
		pumpTestMessages()
		time.Sleep(10 * time.Millisecond)
	}
	pumpTestMessages()
	if windowAlive(hwnd) {
		t.Fatal("登录器应答后窗口没有关掉")
	}
	// 只通知一次：补发的那条 WM_CLOSE 不再绕登录器
	select {
	case again := <-requests:
		t.Fatalf("关闭请求被重复发送：%s", again)
	case <-time.After(200 * time.Millisecond):
	}
}

// 页面 ✕：页面已经先调过关闭接口，宿主自己发的 WM_CLOSE 只负责关窗口。
func TestDockHostPageCloseSkipsLauncherNotify(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var hits int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer server.Close()

	rt := &dockHostRuntime{
		dockID:   "dock-page-close",
		closeAPI: dockCloseEndpoint(server.URL + "/"),
	}
	hwnd := dockCloseTestWindow(t, rt)
	rt.closeRequested.Store(true) // __dockControl("close") 发 WM_CLOSE 之前置位

	procPostMessageW.Call(hwnd, wmClose, 0, 0)
	pumpTestMessages()
	if windowAlive(hwnd) {
		t.Fatal("页面关闭路径的 WM_CLOSE 没有走默认处理")
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("页面关闭路径不该再通知登录器，实际发了 %d 次", hits)
	}
}

// 登录器联系不上（已经退出）：系统关闭不能把容器变成关不掉的窗口。
func TestDockHostSystemCloseFallsBackWhenLauncherGone(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hwnd := dockCloseTestWindow(t, &dockHostRuntime{
		dockID:   "dock-gone",
		closeAPI: dockCloseEndpoint("http://127.0.0.1:1/"), // 没人监听的端口
	})
	procPostMessageW.Call(hwnd, wmClose, 0, 0)
	pumpTestMessages()
	if !windowAlive(hwnd) {
		t.Fatal("系统关闭被直接放行")
	}
	deadline := time.Now().Add(dockCloseAPITimeout + 3*time.Second)
	for windowAlive(hwnd) && time.Now().Before(deadline) {
		pumpTestMessages()
		time.Sleep(10 * time.Millisecond)
	}
	pumpTestMessages()
	if windowAlive(hwnd) {
		t.Fatal("登录器不在时窗口没关掉")
	}
}
