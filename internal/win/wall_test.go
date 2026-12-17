package win

import (
	"os"
	"reflect"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// --- 后台收起与 WinEvent ---

// 所有原生窗口均由测试线程创建并销毁，不读取或修改游戏和其他用户窗口。
func setupWallBackgroundNativeTest(t *testing.T) func(uintptr, bool) uintptr {
	t.Helper()
	runtime.LockOSThread()
	oldWatching := wallBackgroundWatching.Load()
	wallBackgroundMu.Lock()
	oldStates := wallBackground
	wallBackground = make(map[uintptr]wallBackgroundWindow)
	wallBackgroundMu.Unlock()
	wallBackgroundWatching.Store(true)
	var handles []uintptr
	t.Cleanup(func() {
		cleanupWallBackground()
		for _, h := range handles {
			procDestroyWin.Call(h)
		}
		wallBackgroundMu.Lock()
		wallBackground = oldStates
		wallBackgroundMu.Unlock()
		wallBackgroundWatching.Store(oldWatching)
		runtime.UnlockOSThread()
	})
	return func(ex uintptr, maximized bool) uintptr {
		t.Helper()
		class, _ := syscall.UTF16PtrFromString("STATIC")
		style := uintptr(wsPopup)
		if maximized {
			style |= 0x01000000
		}
		h, _, err := procCreateWinEx.Call(ex, uintptr(unsafe.Pointer(class)), 0, style, 320, 210, 640, 480, 0, 0, 0, 0)
		if h == 0 {
			t.Fatalf("创建自有隐藏测试窗失败：%v", err)
		}
		handles = append(handles, h)
		// 从隐藏正常或最大化状态直接进入最小化，测试准备阶段不铺开可见窗口。
		procShowWindow.Call(h, 7)
		if iconic, _, _ := procIsIconic.Call(h); iconic == 0 {
			t.Fatal("测试源未进入真正最小化")
		}
		return h
	}
}

func nativeBackgroundPlacement(t *testing.T, h uintptr) windowPlacement {
	t.Helper()
	p := windowPlacement{length: uint32(unsafe.Sizeof(windowPlacement{}))}
	if ok, _, _ := procGetWindowPlacement.Call(h, uintptr(unsafe.Pointer(&p))); ok == 0 {
		t.Fatal("读取原始位置失败")
	}
	return p
}

func nativeBackgroundLayer(t *testing.T, h uintptr) (uint32, byte, uint32) {
	t.Helper()
	var color, flags uint32
	var alpha byte
	if ok, _, _ := wallGetLayered.Call(h, uintptr(unsafe.Pointer(&color)), uintptr(unsafe.Pointer(&alpha)), uintptr(unsafe.Pointer(&flags))); ok == 0 {
		t.Fatal("读取透明属性失败")
	}
	return color, alpha, flags
}

func TestWallBackgroundNativeConvertsAndReveals(t *testing.T) {
	create := setupWallBackgroundNativeTest(t)
	h := create(wsExToolWindow, false)
	originalStyle, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	original := nativeBackgroundPlacement(t, h)
	foreground, _ := ForegroundWindow()
	if !backgroundWallWindow(h, wallWindowPID(h)) {
		t.Fatal("后台收起失败")
	}
	if iconic, _, _ := procIsIconic.Call(h); iconic != 0 {
		t.Fatal("后台收起仍处于系统最小化")
	}
	style, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	if style&wallBackgroundStyle != wallBackgroundStyle {
		t.Fatalf("未设置透明、穿透和无激活属性：%x", style)
	}
	_, alpha, flags := nativeBackgroundLayer(t, h)
	if alpha != 0 || flags != 2 {
		t.Fatalf("后台收起并非全透明：alpha=%d flags=%d", alpha, flags)
	}
	var r windowRect
	procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
	if r != original.rcNormal {
		t.Fatalf("后台收起不应移动原位置：原=%v 实际=%v", original.rcNormal, r)
	}
	if now, _ := ForegroundWindow(); now != foreground {
		t.Fatal("后台收起改变前台窗口")
	}
	revealBackgroundWindow(h)
	restored, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	if restored != originalStyle {
		t.Fatalf("显式展开未恢复原扩展样式：原=%x 实际=%x", originalStyle, restored)
	}
	if _, ok := backgroundWindowState(h); ok {
		t.Fatal("显式展开后仍残留后台状态")
	}
	if now, _ := ForegroundWindow(); now != foreground {
		t.Fatal("只恢复样式不应激活窗口")
	}
}

func TestWallBackgroundNativeCleanupRestoresMinimizedPlacement(t *testing.T) {
	for _, maximized := range []bool{false, true} {
		name := "正常来源"
		if maximized {
			name = "最大化来源"
		}
		t.Run(name, func(t *testing.T) {
			create := setupWallBackgroundNativeTest(t)
			h := create(wsExToolWindow, maximized)
			original := nativeBackgroundPlacement(t, h)
			if maximized && original.flags&2 == 0 {
				t.Fatal("最大化来源未保留恢复到最大化标记")
			}
			originalStyle, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
			if !backgroundWallWindow(h, wallWindowPID(h)) {
				t.Fatal("后台收起失败")
			}
			cleanupWallBackground()
			if iconic, _, _ := procIsIconic.Call(h); iconic == 0 {
				t.Fatal("清理未恢复真正最小化")
			}
			restoredStyle, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
			if restoredStyle != originalStyle {
				t.Fatalf("清理遗留透明样式：原=%x 实际=%x", originalStyle, restoredStyle)
			}
			restored := nativeBackgroundPlacement(t, h)
			if restored.rcNormal != original.rcNormal || restored.flags&2 != original.flags&2 {
				t.Fatalf("清理丢失原位置或最大化标记：原=%+v 实际=%+v", original, restored)
			}
			if _, ok := backgroundWindowState(h); ok {
				t.Fatal("清理后仍残留记录")
			}
		})
	}
}

func TestWallBackgroundNativePreservesExistingLayerAttributes(t *testing.T) {
	create := setupWallBackgroundNativeTest(t)
	h := create(wsExToolWindow|wallExLayered, false)
	const originalColor uint32 = 0x00112233
	const originalAlpha byte = 137
	const originalFlags uint32 = 3
	if ok, _, _ := wallSetLayered.Call(h, uintptr(originalColor), uintptr(originalAlpha), uintptr(originalFlags)); ok == 0 {
		t.Fatal("设置测试透明属性失败")
	}
	originalStyle, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	if !backgroundWallWindow(h, wallWindowPID(h)) {
		t.Fatal("已有分层窗口收起失败")
	}
	revealBackgroundWindow(h)
	color, alpha, flags := nativeBackgroundLayer(t, h)
	if color != originalColor || alpha != originalAlpha || flags != originalFlags {
		t.Fatalf("展开丢失原分层属性：color=%x alpha=%d flags=%d", color, alpha, flags)
	}
	style, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	if style != originalStyle {
		t.Fatalf("原分层样式未完整恢复：原=%x 实际=%x", originalStyle, style)
	}
}

func TestWallBackgroundNativeIgnoresDisabledAndWrongIdentity(t *testing.T) {
	create := setupWallBackgroundNativeTest(t)
	h := create(wsExToolWindow, false)
	originalStyle, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	pid := wallWindowPID(h)
	wallBackgroundWatching.Store(false)
	if backgroundWallWindow(h, pid) {
		t.Fatal("未监听时不应转换窗口")
	}
	wallBackgroundWatching.Store(true)
	if backgroundWallWindow(h, pid+1) {
		t.Fatal("进程身份不符不应转换窗口")
	}
	wallBackgroundMu.Lock()
	wallBackground[h] = wallBackgroundWindow{pid: pid + 1, exStyle: wallBackgroundStyle}
	wallBackgroundMu.Unlock()
	revealBackgroundWindow(h)
	if _, ok := backgroundWindowState(h); ok {
		t.Fatal("失效身份应从记录移除")
	}
	wallBackgroundMu.Lock()
	wallBackground[h] = wallBackgroundWindow{pid: pid + 1, exStyle: wallBackgroundStyle}
	wallBackgroundMu.Unlock()
	cleanupWallBackground()
	style, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	if style != originalStyle {
		t.Fatalf("错误身份恢复修改了其他窗口样式：原=%x 实际=%x", originalStyle, style)
	}
	if iconic, _, _ := procIsIconic.Call(h); iconic == 0 {
		t.Fatal("错误身份恢复改变了最小化状态")
	}
}

// 使用真实 WinEvent 及墙消息路由验证一次性最小化事件，不靠周期观测驱动还原。
func TestWallBackgroundNativeMinimizeEvent(t *testing.T) {
	create := setupWallBackgroundNativeTest(t)
	source := create(wsExNoActivate, false)
	wall := create(wsExNoActivate, false)
	oldHwnd, oldTiles, oldTasks := wallHwnd, wallTiles, wallTasks
	defer func() { wallHwnd, wallTiles, wallTasks = oldHwnd, oldTiles, oldTasks }()
	wallHwnd, wallTiles, wallTasks = wall, []wallTile{{hwnd: source, pid: wallWindowPID(source)}}, make(chan func(), 8)
	stop := startWallBackgroundWatch()
	defer stop()
	// 测试窗先透明，准备阶段也不把自有空白窗口铺到桌面。
	procSetWindowLongPtrW.Call(source, gwlExStyle, wsExNoActivate|wallExLayered|wallExTransparent)
	wallSetLayered.Call(source, 0, 0, 2)
	procShowWindow.Call(source, 4)
	procShowWindow.Call(source, 7)
	peek := user32dll.NewProc("PeekMessageW")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		var msg trayMsg
		for {
			ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1)
			if ok == 0 {
				break
			}
			if msg.Message == uint32(wmWallBackgroundEvent) {
				handleWallBackgroundEvent(uintptr(msg.WParam), uintptr(msg.LParam))
			} else if msg.Message == uint32(wmWallTask) {
				for len(wallTasks) > 0 {
					(<-wallTasks)()
				}
			} else {
				procTranslateMsg.Call(uintptr(unsafe.Pointer(&msg)))
				procDispatchMsg.Call(uintptr(unsafe.Pointer(&msg)))
			}
		}
		if _, ok := backgroundWindowState(source); ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("最小化事件未转换为后台收起")
}

func TestWallBackgroundNativeIgnoresStaleForegroundEvent(t *testing.T) {
	create := setupWallBackgroundNativeTest(t)
	source := create(wsExNoActivate, false)
	stale := create(wsExNoActivate, false)
	wallBackgroundMu.Lock()
	wallBackground[source] = wallBackgroundWindow{pid: wallWindowPID(source), restoring: true}
	wallBackgroundMu.Unlock()
	handleWallBackgroundEvent(EvSystemForeground, stale)
	s, ok := backgroundWindowState(source)
	if !ok || !s.restoring {
		t.Fatal("排队过期的前台事件不能清除自恢复阶段")
	}
	// 这是手工构造的阶段记录，不交给清理恢复其空placement。
	wallBackgroundMu.Lock()
	delete(wallBackground, source)
	wallBackgroundMu.Unlock()
}

// --- 鼠标穿透自检 ---

// 真机自检：监控墙的鼠标穿透开关。
//
// 普通的 go test 会跳过（不依赖桌面上的墙）；手动验证：
//
//	$env:WALL_PROBE="1"; go test -count=1 ./internal/win/ -run TestProbeWallClickThrough -v
//
// 需要先打开监控墙（2 个以上客户端运行时自动开，或界面里手动开）。
// 注意：墙属于正在运行的主程序，不是测试进程自己的窗口，所以这里按类名
// 找到桌面上那个墙再操作。
func TestProbeWallClickThrough(t *testing.T) {
	if os.Getenv("WALL_PROBE") == "" {
		t.Skip("设置 WALL_PROBE=1 才跑监控墙自检")
	}
	name, _ := syscall.UTF16PtrFromString("SkyLoginWallWnd")
	h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(name)), 0)
	if h == 0 {
		t.Skip("监控墙没开")
	}

	ex := func() uintptr { v, _, _ := procGetWindowLongW.Call(h, gwlExStyle); return v }

	before := ex()
	if before&wsExTransparent != 0 {
		t.Fatalf("初始状态不该是穿透的：0x%X", before)
	}
	wasLayered := before&wsExLayered != 0

	setWindowClickThrough(h, true)
	after := ex()
	if after&wsExTransparent == 0 {
		t.Fatalf("开启后应该有 WS_EX_TRANSPARENT：0x%X", after)
	}
	// 只加 TRANSPARENT 不够：必须同时是分层窗口，命中测试才会跳过它
	if after&wsExLayered == 0 {
		t.Fatalf("开启后应该同时带 WS_EX_LAYERED：0x%X", after)
	}

	setWindowClickThrough(h, false)
	back := ex()
	if back&wsExTransparent != 0 {
		t.Fatalf("还原后不该还带穿透：0x%X", back)
	}
	if !wasLayered && back&wsExLayered != 0 {
		t.Fatalf("LAYERED 是我们临时加的，还原时要摘掉：0x%X", back)
	}
	t.Logf("穿透开关正常：0x%X -> 0x%X -> 0x%X", before, after, back)
}

// --- 刷新分类与无感观测 ---

func TestWallUpdatesSeparateControlsAndSources(t *testing.T) {
	base := wallTile{hwnd: 10, pid: 20, label: "账号", thumb: 30, aspect: 1.5, style: wsCaption}
	cases := []struct {
		name              string
		change            func(*wallTile)
		controls, sources bool
	}{
		{"相同观测", func(*wallTile) {}, false, false},
		{"比例测量微差", func(n *wallTile) { n.aspect += 0.0001 }, false, false},
		{"修改标签", func(n *wallTile) { n.label = "新名字" }, true, false},
		{"手动最小化", func(n *wallTile) { n.iconic = true }, false, true},
		{"切换窗口模式", func(n *wallTile) { n.style = wsPopup }, false, true},
		{"缺少缩略图需重连", func(n *wallTile) { n.thumb = 0 }, false, true},
		{"窗口替换", func(n *wallTile) { n.hwnd = 11 }, true, true},
		{"窗口句柄被新进程复用", func(n *wallTile) { n.pid = 21 }, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			next := base
			c.change(&next)
			controls, sources := wallUpdateChanges([]wallTile{base}, []wallTile{next})
			if controls != c.controls || sources != c.sources {
				t.Fatalf("变化分类错误：%v %v", controls, sources)
			}
		})
	}
	minimized := base
	minimized.iconic = true
	minimized.thumb = 0
	if a, b := wallUpdateChanges([]wallTile{minimized}, []wallTile{minimized}); a || b {
		t.Fatal("最小化期间不能重复刷新")
	}
}

// 隐藏原生源窗口保持最小化；反复观测不产生文字重绘，标签改变才产生重绘。
func TestWallObservationDoesNotRestoreOrRepaintUnchangedNative(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := syscall.UTF16PtrFromString("STATIC")
	create := func(style uintptr) uintptr {
		h, _, err := procCreateWinEx.Call(wsExNoActivate, uintptr(unsafe.Pointer(class)), 0, style, 0, 0, 640, 480, 0, 0, 0, 0)
		if h == 0 {
			t.Fatalf("创建隐藏测试窗失败：%v", err)
		}
		return h
	}
	wall := create(wsPopup)
	defer procDestroyWin.Call(wall)
	source := create(wsPopup | 0x20000000)
	defer procDestroyWin.Call(source)
	oldHwnd, oldTiles, oldRatio := wallHwnd, wallTiles, wallRatio
	oldRects := wallRects
	defer func() { wallHwnd, wallTiles, wallRatio, wallRects = oldHwnd, oldTiles, oldRatio, oldRects }()
	wallHwnd, wallTiles = wall, nil
	clients := []WallClient{{Hwnd: source, Pid: 123, Label: "账号", Ratio: 1.5}}
	applyWallUpdate(clients)
	if iconic, _, _ := procIsIconic.Call(source); iconic == 0 {
		t.Fatal("后台布局还原了最小化源窗口")
	}
	oldInvalidate := wallInvalidateControls
	defer func() { wallInvalidateControls = oldInvalidate }()
	paints := 0
	wallInvalidateControls = func(h uintptr) { paints++; oldInvalidate(h) }
	for i := 0; i < 5; i++ {
		applyWallUpdate(clients)
	}
	if paints != 0 {
		t.Fatal("相同观测不应触发控件重画")
	}
	clients[0].Label = "修改标签"
	applyWallUpdate(clients)
	if paints != 1 {
		t.Fatal("标签变化应更新控件")
	}
	if iconic, _, _ := procIsIconic.Call(source); iconic == 0 {
		t.Fatal("标签刷新还原了源窗口")
	}
}

// --- 置顶层级维护 ---

// 只创建隐藏测试窗，验证游戏同样置顶时墙仍在最前，不碰正在运行的游戏。
func TestWallPinAboveTopmostClientsNative(t *testing.T) {
	runtime.LockOSThread()
	var handles []uintptr
	defer func() {
		for _, h := range handles {
			procDestroyWin.Call(h)
		}
		runtime.UnlockOSThread()
	}()
	class, _ := syscall.UTF16PtrFromString("STATIC")
	create := func() uintptr {
		h, _, err := procCreateWinEx.Call(wsExTopmost|wsExNoActivate, uintptr(unsafe.Pointer(class)), 0, wsPopup,
			20, 30, 80, 60, 0, 0, 0, 0)
		if h == 0 {
			t.Fatalf("创建隐藏测试窗失败：%v", err)
		}
		handles = append(handles, h)
		return h
	}
	wall, a, b := create(), create(), create()
	foreground, _, _ := user32dll.NewProc("GetForegroundWindow").Call()
	var before windowRect
	procGetWindowRect.Call(wall, uintptr(unsafe.Pointer(&before)))
	wanted := map[uintptr]uint32{wall: 9, a: 1, b: 2}
	read := func() map[uint32]int {
		clientZEnum.Lock()
		defer clientZEnum.Unlock()
		clientZEnum.wanted, clientZEnum.top = wanted, nil
		procEnumWindows.Call(clientZCallback, 0)
		ranks := clientZRanks(clientZEnum.top, wanted)
		clientZEnum.wanted, clientZEnum.top = nil, nil
		return ranks
	}
	defer wallTrackingMenu.Store(0)
	for _, cells := range [][]ClientCell{{{PID: 1}, {PID: 2}}, {{PID: 2}, {PID: 1}}} {
		restoreClientZOrderWith(cells, func(pid uint32) uintptr {
			if pid == 1 {
				return a
			}
			return b
		}, func(h, after, flags uintptr) bool {
			ok, _, _ := procSetWindowPos.Call(h, after, 0, 0, 0, 0, flags)
			return ok != 0
		})
		// 模拟菜单的模态循环收到后台刷新：不能重新提墙，遮住或取消弹出菜单。
		menuRanks := read()
		if menuRanks[9] == 3 {
			t.Fatal("测试前提错误：游戏应已被提到墙前方")
		}
		wallTrackingMenu.Store(wall)
		pinWallAboveClients(wall)
		if got := read(); !reflect.DeepEqual(got, menuRanks) {
			t.Fatalf("菜单展开时不得改变拥有者层级：before=%v after=%v", menuRanks, got)
		}
		wallTrackingMenu.Store(0)
		pinWallAboveClients(wall)
		ranks := read()
		if ranks[9] != 3 || ranks[cells[0].PID] >= ranks[cells[1].PID] {
			t.Fatalf("监控墙必须在游戏之上，并保留游戏内部顺序：%v", ranks)
		}
		style, _, _ := procGetWindowLongW.Call(wall, gwlExStyle)
		var after windowRect
		procGetWindowRect.Call(wall, uintptr(unsafe.Pointer(&after)))
		now, _, _ := user32dll.NewProc("GetForegroundWindow").Call()
		if style&wsExTopmost == 0 || before != after || now != foreground {
			t.Fatalf("置顶不得改变几何或前台：style=%x before=%v after=%v", style, before, after)
		}
	}
	pinWallAboveClients(0)
}

// --- 顶栏与保存菜单布局 ---

// 新增保存图标后，最小尺寸与常见 DPI 下的工具按钮不能压住窗口控制。
func TestWallSaveMenuFitsMinimumWidth(t *testing.T) {
	oldRects, oldSlot, oldDivs, oldH := wallMenuRects, wallSlotRect, wallMenuDivs, wallBarH
	t.Cleanup(func() { wallMenuRects, wallSlotRect, wallMenuDivs, wallBarH = oldRects, oldSlot, oldDivs, oldH })
	for _, dpi := range []int32{96, 120, 144, 192} {
		width := 480 * dpi / 96
		layoutWallMenu(dpi, width)
		saveFound := false
		for i, b := range wallMenu {
			if b.id == "save" {
				saveFound = true
			}
			r := wallMenuRects[i]
			if r.left < 0 || r.right > width || r.right <= r.left {
				t.Fatalf("DPI=%d 按钮%s越界：%+v", dpi, b.id, r)
			}
			for j := 0; j < i; j++ {
				other := wallMenuRects[j]
				if r.left < other.right && r.right > other.left && r.top < other.bottom && r.bottom > other.top {
					t.Fatalf("DPI=%d 按钮%s与%s重叠", dpi, b.id, wallMenu[j].id)
				}
			}
		}
		if !saveFound {
			t.Fatal("顶栏必须存在保存入口")
		}
	}
}

// 顶栏布局的硬约束：任何宽度下两组都不能重叠、不能越界。
// 480 是监控墙的最小宽度（saneWallRect），也是最挤的情况。
func TestWallMenuLayout(t *testing.T) {
	for _, cw := range []int32{480, 560, 800, 1120, 1600} {
		barH := layoutWallMenu(96, cw)
		if barH <= 0 {
			t.Fatalf("栏高应为正，got %d", barH)
		}
		var prevRight int32 = -1
		for i, b := range wallMenu {
			r := wallMenuRects[i]
			if r.right <= r.left || r.bottom <= r.top {
				t.Fatalf("客户区宽 %d：第 %d 项没有尺寸 %+v", cw, i, r)
			}
			if r.left < 0 || r.right > cw {
				t.Fatalf("客户区宽 %d：第 %d 项越界 %+v", cw, i, r)
			}
			if b.group != menuGroupArrange {
				continue
			}
			if prevRight >= 0 && r.left < prevRight {
				t.Fatalf("客户区宽 %d：排列项重叠（第 %d 项 left=%d < %d）", cw, i, r.left, prevRight)
			}
			prevRight = r.right
		}
		if wallSlotRect.right != prevRight {
			t.Fatalf("客户区宽 %d：排列组右边 %d 与最后一项 %d 不一致", cw, wallSlotRect.right, prevRight)
		}
		// 工具按钮必须在排列组右侧，不能压上去
		for i, b := range wallMenu {
			if b.group != menuGroupTool {
				continue
			}
			if wallMenuRects[i].left < wallSlotRect.right+4 {
				t.Fatalf("客户区宽 %d：工具按钮 %s 压到排列组（%d < %d）",
					cw, b.id, wallMenuRects[i].left, wallSlotRect.right)
			}
		}
	}
}
