//go:build windows

package win

// dock.go 及相关容器宿主的单测：
//   · 纯几何与区域挖孔：不依赖真实显示器布局之外的任何窗口状态；
//   · 宿主的系统关闭协议、盖住模式 Z 序、缩略图 JPEG 编码、WebView 挖孔与槽位状态。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// rectsOverlap 两矩形是否有面积不为零的交集。
func rectsOverlap(a, b windowRect) bool {
	ix0, iy0 := maxInt32(a.left, b.left), maxInt32(a.top, b.top)
	ix1, iy1 := minInt32(a.right, b.right), minInt32(a.bottom, b.bottom)
	return ix1 > ix0 && iy1 > iy0
}

func maxInt32(a, b int32) int32 {
	if a > b {
		return a
	}
	return b
}

func minInt32(a, b int32) int32 {
	if a < b {
		return a
	}
	return b
}

// TestMonitorWorkAreas 多显示器枚举：非空且主屏（下标 0）宽高 > 0。
func TestMonitorWorkAreas(t *testing.T) {
	areas := MonitorWorkAreas()
	if len(areas) == 0 {
		t.Fatalf("MonitorWorkAreas() 返回空切片")
	}
	p := areas[0]
	if p.W <= 0 || p.H <= 0 {
		t.Fatalf("主屏工作区尺寸非法: %+v", p)
	}
	for i, a := range areas {
		if a.W <= 0 || a.H <= 0 {
			t.Fatalf("第 %d 个显示器工作区尺寸非法: %+v", i, a)
		}
	}
	// 副屏（下标 ≥ 1）按 Left 升序
	for i := 2; i < len(areas); i++ {
		if areas[i].X < areas[i-1].X {
			t.Fatalf("副屏未按 Left 升序: areas[%d].X=%d < areas[%d].X=%d", i, areas[i].X, i-1, areas[i-1].X)
		}
	}
}

// TestComputeDockHoleRegionNoOverlap 可见外壳条带与任何子窗客户区零重叠。
func TestComputeDockHoleRegionNoOverlap(t *testing.T) {
	cases := []struct {
		name  string
		w, hh int32
		holes []windowRect
	}{
		{"单孔居中", 800, 600, []windowRect{{left: 8, top: 58, right: 792, bottom: 598}}},
		{"双孔并排", 1200, 700, []windowRect{
			{left: 6, top: 60, right: 600, bottom: 300},
			{left: 600, top: 60, right: 1194, bottom: 696},
		}},
		{"孔贴满整窗", 400, 300, []windowRect{{left: 0, top: 0, right: 400, bottom: 300}}},
		{"孔越界裁剪", 400, 300, []windowRect{{left: -50, top: -50, right: 450, bottom: 350}}},
		{"多行网格", 1000, 800, []windowRect{
			{left: 2, top: 26, right: 500, bottom: 400},
			{left: 500, top: 26, right: 998, bottom: 400},
			{left: 2, top: 406, right: 998, bottom: 796},
		}},
		{"孔为零", 500, 400, nil},
		{"零尺寸容器", 0, 0, []windowRect{{left: 0, top: 0, right: 0, bottom: 0}}},
	}
	for _, tc := range cases {
		strips := computeDockHoleRegion(tc.w, tc.hh, tc.holes)
		for si, s := range strips {
			if s.right <= s.left || s.bottom <= s.top {
				t.Fatalf("%s: 第 %d 条条带是空的: %+v", tc.name, si, s)
			}
			if s.left < 0 || s.top < 0 || s.right > tc.w || s.bottom > tc.hh {
				t.Fatalf("%s: 第 %d 条条带越出容器: %+v", tc.name, si, s)
			}
			for hi, h := range tc.holes {
				if rectsOverlap(s, h) {
					t.Fatalf("%s: 条带 %d (%+v) 与孔 %d (%+v) 重叠", tc.name, si, s, hi, h)
				}
			}
		}
	}
}

// TestComputeDockHoleRegionCoversShell 挖孔之外的外壳区域应被条带完整覆盖：
// 任取外壳上的采样点，必须落在某个条带内。
func TestComputeDockHoleRegionCoversShell(t *testing.T) {
	w, hh := int32(640), int32(480)
	holes := []windowRect{{left: 10, top: 40, right: 630, bottom: 470}}
	strips := computeDockHoleRegion(w, hh, holes)
	// 外壳采样点：四角、边框中点、顶栏中点
	samples := [][2]int32{
		{1, 1}, {w - 2, 1}, {1, hh - 2}, {w - 2, hh - 2},
		{w / 2, 10}, {3, hh / 2}, {w - 3, hh / 2}, {w / 2, hh - 2},
	}
	for _, p := range samples {
		x, y := p[0], p[1]
		hit := false
		for _, s := range strips {
			if x >= s.left && x < s.right && y >= s.top && y < s.bottom {
				hit = true
				break
			}
		}
		if !hit {
			t.Fatalf("外壳采样点 (%d,%d) 没有被任何条带覆盖", x, y)
		}
	}
}

// TestDockPanDelta 容器平移增量计算与边界处理。
func TestDockPanDelta(t *testing.T) {
	old := windowRect{left: 100, top: 200, right: 500, bottom: 600}
	// 同尺寸纯移动
	if dx, dy := dockPanDelta(old, windowRect{left: 150, top: 260, right: 550, bottom: 660}); dx != 50 || dy != 60 {
		t.Fatalf("平移增量应为 (50,60)，得到 (%d,%d)", dx, dy)
	}
	// 负方向（拖去左上 / 跨屏）
	if dx, dy := dockPanDelta(old, windowRect{left: -1920, top: 100, right: -1520, bottom: 500}); dx != -2020 || dy != -100 {
		t.Fatalf("负方向增量应为 (-2020,-100)，得到 (%d,%d)", dx, dy)
	}
	// 尺寸变了（缩放）：增量必须为 0，缩放走重排路径
	if dx, dy := dockPanDelta(old, windowRect{left: 100, top: 200, right: 600, bottom: 700}); dx != 0 || dy != 0 {
		t.Fatalf("缩放时增量应为人 (0,0)，得到 (%d,%d)", dx, dy)
	}
	// 没动
	if dx, dy := dockPanDelta(old, old); dx != 0 || dy != 0 {
		t.Fatalf("未移动时增量应为 (0,0)，得到 (%d,%d)", dx, dy)
	}
}

// TestDockClampRect 容器位置钳制：夹回工作区，尺寸不变。
func TestDockClampRect(t *testing.T) {
	wa := windowRect{left: 0, top: 0, right: 1920, bottom: 1040}
	// 越出右下：夹回右下角
	r := dockClampRect(windowRect{left: 2000, top: 1200, right: 2600, bottom: 1600}, wa)
	if r.left != 1920-600 || r.top != 1040-400 {
		t.Fatalf("越出右下未夹回: %+v", r)
	}
	if r.right-r.left != 600 || r.bottom-r.top != 400 {
		t.Fatalf("钳制改变了尺寸: %+v", r)
	}
	// 越出左上：夹回原点
	r = dockClampRect(windowRect{left: -500, top: -300, right: 100, bottom: 100}, wa)
	if r.left != 0 || r.top != 0 {
		t.Fatalf("越出左上未夹回: %+v", r)
	}
	// 容器比工作区还大：左上角对齐工作区（宁可裁边不掉出屏）
	r = dockClampRect(windowRect{left: 100, top: 100, right: 2100, bottom: 1200}, wa)
	if r.left != 0 || r.top != 0 {
		t.Fatalf("超大容器未对齐工作区: %+v", r)
	}
	// 正常在界内：不动
	r = dockClampRect(windowRect{left: 10, top: 20, right: 610, bottom: 420}, wa)
	if r.left != 10 || r.top != 20 {
		t.Fatalf("界内容器被误动: %+v", r)
	}
}

// TestDockTitleHit 容器标题栏按钮命中（最小化 / 最大化 / 关闭 / 拖动区）。
func TestDockTitleHit(t *testing.T) {
	w := int32(800) // rightEdge = 800-6 = 794
	if z := dockTitleHit(w, 788, 10); z != dockZoneCls {
		t.Fatalf("最右侧应为关闭按钮，得到 %d", z)
	}
	if z := dockTitleHit(w, 760, 10); z != dockZoneMax {
		t.Fatalf("关闭左侧应为最大化按钮，得到 %d", z)
	}
	if z := dockTitleHit(w, 730, 10); z != dockZoneMin {
		t.Fatalf("再往左应为最小化按钮，得到 %d", z)
	}
	if z := dockTitleHit(w, 100, 10); z != dockZoneNone {
		t.Fatalf("按钮之外应为拖动区，得到 %d", z)
	}
	if z := dockTitleHit(w, 100, 40); z != dockZoneNone {
		t.Fatalf("顶栏之外应不命中，得到 %d", z)
	}
}

// TestDockCellHit 子窗格细标题条的 ★ / × 命中与序号定位，以及细标题条与挖孔区零重叠。
func TestDockCellHit(t *testing.T) {
	g1, b1 := dockCellLocalRects(8, 58+dockCellTitle, 392, 240)
	g2, b2 := dockCellLocalRects(400, 58+dockCellTitle, 392, 240)
	if b1.bottom != g1.top || b1.top != g1.top-dockCellTitle {
		t.Fatalf("细标题条应紧贴在游戏挖孔区正上方：bar=%+v game=%+v", b1, g1)
	}
	// 细标题条必须与游戏挖孔区零重叠，否则标题条会被 SetWindowRgn 裁掉
	strips := computeDockHoleRegion(800, 400, []windowRect{g1, g2})
	barVisible := false
	for _, s := range strips {
		if s.left <= b1.left && s.right >= b1.right && s.top <= b1.top && s.bottom >= b1.bottom {
			barVisible = true
			break
		}
	}
	if !barVisible {
		t.Fatalf("细标题条区域 %+v 不应被挖孔裁掉，可见条带=%+v", b1, strips)
	}

	cells := []*dockCell{
		{label: "甲", gameLocalRc: g1, barLocalRc: b1},
		{label: "乙", gameLocalRc: g2, barLocalRc: b2},
	}
	// 第一格细标题条的 ★ 区（右端 2 个按钮宽）
	if i, z := dockCellHit(cells, 400-2*dockCellBtn, 58+dockCellTitle/2); i != 0 || z != 1 {
		t.Fatalf("应命中第 0 格 ★，得到 (%d,%d)", i, z)
	}
	// 第一格 × 区
	if i, z := dockCellHit(cells, 400-dockCellBtn/2, 58+dockCellTitle/2); i != 0 || z != 2 {
		t.Fatalf("应命中第 0 格 ×，得到 (%d,%d)", i, z)
	}
	// 第二格标题条空白区：命中格但非按钮
	if i, z := dockCellHit(cells, 500, 70); i != 1 || z != 0 {
		t.Fatalf("应命中第 1 格非按钮区，得到 (%d,%d)", i, z)
	}
	// 游戏画面区（细标题条以下）：不命中
	if i, _ := dockCellHit(cells, 200, 200); i != -1 {
		t.Fatalf("画面区不应命中，得到 %d", i)
	}
}

// --- 关闭容器协议与宿主子类化 ---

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

// --- 盖住模式 Z 序锚点 ---

// coverAnchor：盖住模式要把容器提到「最高的本组游戏窗」上面；上面只有置顶窗就
// 用 HWND_TOP（0），别拿置顶窗当插入点（会被系统提成置顶）；容器上面没有本组
// 游戏窗就不用动。
func TestCoverAnchor(t *testing.T) {
	const g1, g2, g3 = uintptr(101), uintptr(102), uintptr(103)
	const other, top1, top2 = uintptr(300), uintptr(200), uintptr(201)
	inGroup := map[uintptr]bool{g1: true, g2: true, g3: true}
	topmost := func(h uintptr) bool { return h == top1 || h == top2 }

	cases := []struct {
		name  string
		above []uintptr // 从容器往上（紧挨容器的打头）
		want  uintptr
		need  bool
	}{
		{"垫在游戏窗下面，上面只有置顶窗", []uintptr{g3, g2, g1, top1, top2}, 0, true},
		{"上面还有别的程序的窗口：插到它后面", []uintptr{g3, g2, g1, other}, other, true},
		{"游戏窗之间夹着别的窗口：仍提到最高那个上面", []uintptr{g3, other, g2, g1}, 0, true},
		{"置顶窗夹在中间：跳过它取非置顶窗", []uintptr{g3, g2, top1, other}, other, true},
		{"紧挨容器的是折叠窗：照样提到可见游戏窗上面", []uintptr{uintptr(104), g3, g2}, 0, true},
		{"容器已经在游戏窗上面", []uintptr{other}, 0, false},
		{"上面什么都没有", nil, 0, false},
	}
	for _, c := range cases {
		got, need := coverAnchor(c.above, inGroup, topmost)
		if got != c.want || need != c.need {
			t.Fatalf("%s: got (anchor=%d need=%v)，期望 (anchor=%d need=%v)", c.name, got, need, c.want, c.need)
		}
	}
}

// groupAbove：看门狗用的判断——容器上面（往上数的序列里）出现本组游戏窗就是容器压住了它。
func TestGroupAbove(t *testing.T) {
	games := []uintptr{101, 102, 103}
	if groupAbove(nil, games) || groupAbove([]uintptr{300, 200}, games) || groupAbove([]uintptr{101}, nil) {
		t.Fatal("容器上面没有本组游戏窗时不应报压住")
	}
	if !groupAbove([]uintptr{300, 102, 200}, games) {
		t.Fatal("容器上面夹着本组游戏窗时应报压住")
	}
	if !groupAbove([]uintptr{101}, games) {
		t.Fatal("紧挨着的就是本组游戏窗时应报压住")
	}
}

// --- 缩略图编码 ---

func TestEncodeBGRADownscaleToJPEGDataURL(t *testing.T) {
	w, h := 960, 540
	bgra := make([]byte, w*h*4)
	for i := 0; i < w*h; i++ {
		p := i * 4
		bgra[p] = 40    // B
		bgra[p+1] = 140 // G
		bgra[p+2] = 220 // R
		bgra[p+3] = 255 // A
	}
	url := encodeBGRADownscaleToJPEGDataURL(bgra, w, h, 480)
	if !strings.HasPrefix(url, "data:image/jpeg;base64,") {
		t.Fatalf("应生成 JPEG Data URL，实际前缀: %.32s", url)
	}
	if len(url) < 100 {
		t.Fatalf("JPEG Data URL 过短: %d", len(url))
	}
	if empty := encodeBGRADownscaleToJPEGDataURL(nil, 0, 0, 480); empty != "" {
		t.Fatalf("空输入应返回空串，实际: %q", empty)
	}
}

// --- WebView 容器挖孔与槽位 ---

func TestComputeDockHolesPhysical(t *testing.T) {
	// 125% DPI 缩放示例：物理 2000x1200，CSS 1600x960（比例 1.25）
	holes := computeDockHolesPhysical(2000, 1200, 1600, 960, []DockHoleCSS{
		{X: 100, Y: 40, W: 800, H: 600},
		{X: -10, Y: 10, W: 50, H: 50},  // 左边界裁剪
		{X: 1590, Y: 10, W: 10, H: 10}, // 太小（<=20px）
		{X: 1590, Y: 10, W: 0, H: 10},  // 宽度为 0
		{X: 1500, Y: 500, W: 80, H: 60},
	})
	// 和入参一一对应：退化的是空矩形，不能被跳过（调用方按下标配回各个槽位）
	if len(holes) != 5 {
		t.Fatalf("expected 5 physical holes (one per input), got %d (%+v)", len(holes), holes)
	}
	if holes[0] != (windowRect{left: 125, top: 50, right: 1125, bottom: 800}) {
		t.Fatalf("unexpected hole[0]: %+v", holes[0])
	}
	if holes[1].left != 0 || holes[1].right != 50 {
		t.Fatalf("unexpected clipped hole[1]: %+v", holes[1])
	}
	if holes[2] != (windowRect{}) || holes[3] != (windowRect{}) {
		t.Fatalf("expected empty holes for degenerate inputs, got %+v / %+v", holes[2], holes[3])
	}
	if holes[4] != (windowRect{left: 1875, top: 625, right: 1975, bottom: 700}) {
		t.Fatalf("unexpected hole[4]: %+v", holes[4])
	}
}

func TestComputeDockSlotMoveAction(t *testing.T) {
	prev := windowRect{left: 100, top: 100, right: 500, bottom: 400}

	// 1. 完全一致：跳过 SetWindowPos
	need, resized := computeDockSlotMoveAction(prev, prev, true)
	if need || resized {
		t.Fatalf("expected (false, false) for identical rect, got (%v, %v)", need, resized)
	}

	// 2. 仅平移：不触发交换链重建（sizeChanged=false）
	moved := windowRect{left: 140, top: 120, right: 540, bottom: 420}
	need, resized = computeDockSlotMoveAction(prev, moved, true)
	if !need || resized {
		t.Fatalf("expected (true, false) for pure pan, got (%v, %v)", need, resized)
	}

	// 3. 尺寸变化或无历史缓存：走带尺寸更新
	bigger := windowRect{left: 100, top: 100, right: 600, bottom: 450}
	need, resized = computeDockSlotMoveAction(prev, bigger, true)
	if !need || !resized {
		t.Fatalf("expected (true, true) for resize, got (%v, %v)", need, resized)
	}
	need, resized = computeDockSlotMoveAction(prev, prev, false)
	if !need || !resized {
		t.Fatalf("expected (true, true) when hasPrev=false, got (%v, %v)", need, resized)
	}
}

func TestBuildDockZOrderAndMatches(t *testing.T) {
	const container = uintptr(0x1000)
	vis := []uintptr{0x2001, 0x2002, 0x2003}

	// leadGame 置首，容器永远排在可见游戏之后
	order := buildDockZOrder(container, vis, 0x2002)
	want := []uintptr{0x2002, 0x2001, 0x2003, container}
	if len(order) != len(want) {
		t.Fatalf("unexpected order len: %+v", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order[%d] = %#x, want %#x", i, order[i], want[i])
		}
	}

	if !dockZOrderMatches([]uintptr{0x2002, 0x2001, 0x2003, container, 0x9999}, order) {
		t.Fatalf("expected chain prefix to match")
	}
	if dockZOrderMatches([]uintptr{container, 0x2002, 0x2001, 0x2003}, order) {
		t.Fatalf("expected container-above-games chain not to match")
	}
}

func TestCollapsedSlotRectClampsInsideContainer(t *testing.T) {
	winRc := windowRect{left: 200, top: 100, right: 1200, bottom: 800}

	// 游戏原本在容器外且比容器大：应缩进容器内部居中，绝不出现 -32000
	cur := windowRect{left: -32000, top: -32000, right: -30400, bottom: -31000}
	col := collapsedSlotRect(winRc, cur)
	if col.left < winRc.left || col.top < winRc.top || col.right > winRc.right || col.bottom > winRc.bottom {
		t.Fatalf("collapsed rect %+v escaped container %+v", col, winRc)
	}

	// 已在容器内部且尺寸合适的游戏窗：保持原地不动
	inside := windowRect{left: 300, top: 200, right: 700, bottom: 500}
	col2 := collapsedSlotRect(winRc, inside)
	if col2 != inside {
		t.Fatalf("expected inside rect unchanged, got %+v", col2)
	}
}

func TestDockWindowRectUsable(t *testing.T) {
	// 窄条小窗（如侧边栏压扁后的 549x57）及最小化态均应放行
	if !dockWindowRectUsable(549, 57, false) {
		t.Fatalf("expected 549x57 narrow game window to be usable")
	}
	if !dockWindowRectUsable(549, 58, false) {
		t.Fatalf("expected 549x58 narrow game window to be usable")
	}
	if !dockWindowRectUsable(120, 40, false) {
		t.Fatalf("expected 120x40 small window to be usable")
	}
	if !dockWindowRectUsable(0, 0, true) || !dockWindowRectUsable(160, 28, true) {
		t.Fatalf("expected iconic window to be usable")
	}
	// 非最小化的 0x0 / 1x1 / 10x10 辅助窗应过滤
	if dockWindowRectUsable(0, 0, false) || dockWindowRectUsable(1, 1, false) || dockWindowRectUsable(10, 10, false) {
		t.Fatalf("expected tiny non-iconic helper window not to be usable")
	}
}
