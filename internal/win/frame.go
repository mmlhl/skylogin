package win

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// —— 容器边框：给小窗口套上登录器自己的标题栏和外框 ——
//
// 背景：引擎在 WM_WINDOWPOSCHANGING 里把"带尺寸的提议"钳回 1024×720，
// 而用户原生拖标题栏/拖边缘时，系统的移动循环每次提议都带尺寸——
// 小窗口一拖就被弹回。之前实测的结论（见 smallwin.go）：
//   · SWP_NOSIZE 的操作（纯移动、层序）引擎不钳；
//   · SWP_NOSENDCHANGING 可以让引擎完全失去拦截机会。
//
// 容器边框把这个事实变成结构：用户能抓到的"抓手"全部换成我们的窗口。
//
//   游戏窗口：去掉标题栏与可缩放边框（WS_POPUP，无可抓之物），
//             保持小尺寸正常渲染，客户区照常接收鼠标输入——可玩。
//   框窗：    标题条在上、薄边框环在外，正对游戏客户区的地方用
//             SetWindowRgn 挖空（区域同时裁掉绘制与命中测试），
//             中间的点击直接落进游戏；框和游戏零像素重叠，无需管 z 序遮挡。
//   拖标题条：游戏窗只动位置（SWP_NOSIZE），框跟随；mpay 弹窗随主窗平移。
//   拖边缘：  由我们算好尺寸，游戏窗走 SWP_NOSENDCHANGING（特权路径）。
//
// 引擎自始至终收不到任何"用户发起的带尺寸提议"，钳制没有触发点。
// 没有钩子、没有注入，游戏进程里没有我们任何东西。

const (
	frameBorderPx = 6  // 边框厚度（物理像素）
	frameCornerPx = 14 // 四角斜向缩放抓手宽度（物理像素）
	frameTitlePx  = 34 // 标题条高度（物理像素）
	frameBtnPx    = 30 // 标题栏控制按钮宽度（最小化 / 最大化 / 关闭）

	wmFramePaint         = 0x000F
	wmFrameEraseBkgnd    = 0x0014
	wmFrameDestroy       = 0x0002
	wmFrameMouseMove     = 0x0200
	wmFrameLButtonDown   = 0x0201
	wmFrameMouseLeave    = 0x02A3
	wmFrameNCLButtonDbl  = 0x00A3
	evObjectDestroy      = 0x8001
	evObjectLocation     = 0x800B
	rgnDiff              = 4 // CombineRgn：从第一个区域里挖掉第二个
	pmRemove             = 1
	objidWindow          = 0
	csHRedraw            = 0x0002
	csVRedraw            = 0x0001
	swShowNA             = 8
	tmeLeave             = 2
	srcCopy              = 0x00CC0020
	monitorDefaultNear   = 2

	// 绘制标记位：DT_SINGLELINE | DT_VCENTER | DT_LEFT | DT_END_ELLIPSIS
	dtLabel = 0x0020 | 0x0004 | 0x8000
	// DT_SINGLELINE | DT_VCENTER | DT_CENTER
	dtCross = 0x0020 | 0x0004 | 0x0001
)

var (
	procPeekMessageW           = user32dll.NewProc("PeekMessageW")
	procSetWindowRgn           = user32dll.NewProc("SetWindowRgn")
	procInvalidateRectFrame    = user32dll.NewProc("InvalidateRect")
	procCreateRectRgn          = gdi32.NewProc("CreateRectRgn")
	procCombineRgn             = gdi32.NewProc("CombineRgn")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procDefWindowProcW         = user32dll.NewProc("DefWindowProcW")
	procUnhookWinEvent         = user32dll.NewProc("UnhookWinEvent")
)

// clientFrame 一个容器：框窗 + 它包住的游戏窗。
type clientFrame struct {
	frameHwnd   uintptr
	gameHwnd    uintptr
	pid         uint32
	label       string // 打码后的显示名
	slot        int    // 序号（预留：后续要显示「1 · 账号名」时用）
	lastW       int32
	lastH       int32
	maximized   bool
	hoverZone   frameZone
	leaveArmed  bool
	restoreRect windowRect
	destroyHK   uintptr // 游戏窗的事件钩子（DESTROY）
	location    uintptr // 游戏窗的事件钩子（LOCATIONCHANGE）
}

var (
	framesMu      sync.RWMutex
	framesByFrame = map[uintptr]*clientFrame{} // 框窗 hwnd → 容器
	framesByGame  = map[uintptr]*clientFrame{} // 游戏窗 hwnd → 容器
	framesEnabled atomic.Bool
	frameThreadUp atomic.Bool
	frameTasks    = make(chan func(), 64)
)

// frameHooks app 层注入：✕ 点击时通知业务层（win 层不依赖日志实现）。
var frameHooks struct {
	// OnClose 用户点了容器标题条上的 ✕（业务层决定解框/停客户端）
	OnClose func(pid uint32)
}

// FramesEnabledNow 容器边框开关（排列路径与 app 层用它决定是否包裹容器）。
func FramesEnabledNow() bool { return framesEnabled.Load() }

func framesEnabledNow() bool { return framesEnabled.Load() }

// SetContainerFrames 开/关容器边框。on=false 只改开关不解框——解框由业务层
// 显式调 UnwrapAll，好恢复系统标题栏。
func SetContainerFrames(on bool) {
	framesEnabled.Store(on)
	if on {
		startFrameThread()
	}
}

// startFrameThread 启动框窗线程（进程生命周期内一次）：建窗、销毁、标签
// 更新都排到这条线程上做，消息泵常驻；WinEvent 回调也在它上面投递。
func startFrameThread() {
	if frameThreadUp.CompareAndSwap(false, true) {
		go frameThreadLoop()
	}
}

func frameThreadLoop() {
	runtime.LockOSThread()
	_, _ = enterPhysicalPixels() // 框窗按 PMv2 处理：125% 屏不糊
	hInst, _, _ := procGetModule.Call(0)
	cursor, _, _ := procLoadCursor.Call(0, idcArrow)
	cls, _ := syscall.UTF16PtrFromString("SkyLoginFrameWnd")
	wc := wndClassEx{
		CbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		Style:         csHRedraw | csVRedraw,
		LpfnWndProc:   frameWndProcCallback,
		HInstance:     hInst,
		HCursor:       cursor,
		LpszClassName: cls,
	}
	// 类注册失败不算错：重复注册时 CreateWindowEx 直接用现成的类
	_, _, _ = procRegisterCls.Call(uintptr(unsafe.Pointer(&wc)))
	for {
		select {
		case t := <-frameTasks:
			t()
		default:
		}
		var m trayMsg
		for {
			r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove)
			if r == 0 {
				break
			}
			procTranslateMsg.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMsg.Call(uintptr(unsafe.Pointer(&m)))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// postFrameTask 把操作排到框窗线程；队列满说明线程卡死，丢弃这轮。
func postFrameTask(t func()) {
	select {
	case frameTasks <- t:
	default:
	}
}

// WrapCell 给游戏窗套上容器边框；已套框的只刷新标签。游戏窗必须还活着。
func WrapCell(gameHwnd uintptr, label string, slot int) {
	if !framesEnabledNow() || gameHwnd == 0 {
		return
	}
	postFrameTask(func() {
		framesMu.Lock()
		f := framesByGame[gameHwnd]
		framesMu.Unlock()
		if f != nil {
			f.label, f.slot = label, slot
			procInvalidateRectFrame.Call(f.frameHwnd, 0, 1)
			return
		}
		f = &clientFrame{gameHwnd: gameHwnd, label: label, slot: slot}
		f.pid = pidOfWindow(gameHwnd)
		if f.pid == 0 {
			return
		}
		// 游戏窗去边框：没有标题栏就没有"抓手"，一切手势都落在框窗上
		if hasNonClientFrame(gameHwnd) {
			forceFullscreenStyle(gameHwnd)
		}
		// 游戏窗事件：自己退出了 → 容器跟着关；被外部改了位置/尺寸 → 框重新包裹
		f.destroyHK = installFrameEventHook(evObjectDestroy, f.pid)
		f.location = installFrameEventHook(evObjectLocation, f.pid)
		createFrameWindow(f)
		if f.frameHwnd == 0 {
			return
		}
		framesMu.Lock()
		framesByFrame[f.frameHwnd] = f
		framesByGame[gameHwnd] = f
		framesMu.Unlock()
	})
}

// UnwrapCell 解掉某个客户端的容器并恢复系统标题栏；游戏窗已死也能安全调用。
func UnwrapCell(gameHwnd uintptr) {
	framesMu.RLock()
	f := framesByGame[gameHwnd]
	framesMu.RUnlock()
	if f == nil {
		// 没套框：只还原样式（保持与旧路径行为一致）
		if frameAlive(gameHwnd) {
			forceWindowedStyle(gameHwnd)
		}
		return
	}
	gh := f.gameHwnd
	postFrameTask(func() {
		destroyFrameWindow(f)
		if frameAlive(gh) {
			forceWindowedStyle(gh) // 还原系统标题栏（尺寸不动）
		}
	})
}

// UnwrapAll 解掉所有容器（关闭小窗口模式 / 登录器退出时用，防孤儿无边框窗）。
func UnwrapAll() {
	framesMu.RLock()
	all := make([]*clientFrame, 0, len(framesByGame))
	for _, f := range framesByGame {
		all = append(all, f)
	}
	framesMu.RUnlock()
	for _, f := range all {
		gh := f.gameHwnd
		postFrameTask(func() {
			destroyFrameWindow(f)
			if frameAlive(gh) {
				forceWindowedStyle(gh)
			}
		})
	}
}

// IsFramed 游戏窗是否已套容器（排列路径据此跳过"恢复标题栏"的样式处理）。
func IsFramed(gameHwnd uintptr) bool {
	framesMu.RLock()
	defer framesMu.RUnlock()
	return framesByGame[gameHwnd] != nil
}

// frameAlive 游戏窗是否还活着。
func frameAlive(h uintptr) bool {
	r, _, _ := procIsWindow.Call(h)
	return r != 0
}

func isIconic(h uintptr) bool {
	r, _, _ := procIsIconic.Call(h)
	return r != 0
}

// installFrameEventHook 按进程装 WinEvent 钩子（OUTOFCONTEXT，回调经框线程消息泵投递）。
func installFrameEventHook(event uint32, pid uint32) uintptr {
	h, _, _ := procSetWinEventHook.Call(uintptr(event), uintptr(event), 0, frameEventCallback, uintptr(pid), 0, 0)
	return h
}

// frameEventCallback WinEvent 回调：必须快，只做过滤和投递。
var frameEventCallback = syscall.NewCallback(func(hook, event, hwnd, idObject, idChild, thread, time uintptr) uintptr {
	if idObject != objidWindow || hwnd == 0 {
		return 0
	}
	framesMu.RLock()
	f := framesByGame[hwnd]
	framesMu.RUnlock()
	if f == nil {
		return 0
	}
	switch event {
	case evObjectLocation:
		game := f.gameHwnd
		postFrameTask(func() { rewrapFrame(f, game) })
	case evObjectDestroy:
		postFrameTask(func() {
			if !frameAlive(f.gameHwnd) {
				destroyFrameWindow(f) // 游戏已退出：容器跟着关（不还原样式）
			}
		})
	}
	return 0
})

// createFrameWindow 在框线程上建框窗：外框=游戏矩形外扩（标题条+边框），
// 挖孔后中间正好露出游戏客户区。
func createFrameWindow(f *clientFrame) {
	g, ok := getWindowRect(f.gameHwnd)
	if !ok {
		return
	}
	outer := frameOuterFromGame(g)
	x, y, w, hh := outer.left, outer.top, outer.right-outer.left, outer.bottom-outer.top
	cls, _ := syscall.UTF16PtrFromString("SkyLoginFrameWnd")
	hInst, _, _ := procGetModule.Call(0)
	hwnd, _, _ := procCreateWinEx.Call(
		wsExToolWindow, // 不进 Alt+Tab / 任务栏
		uintptr(unsafe.Pointer(cls)), 0,
		wsPopup|wsVisible,
		uintptr(x), uintptr(y), uintptr(w), uintptr(hh),
		f.gameHwnd, 0, hInst, 0)
	if hwnd == 0 {
		return
	}
	f.frameHwnd = hwnd
	f.lastW, f.lastH = w, hh
	applyFrameRegion(hwnd, w, hh)
	// 框为游戏窗的 owned popup，天然压在游戏之上；再把游戏窗紧排在框正下方。
	_, _, _ = procSetWindowPos.Call(f.gameHwnd, hwnd, 0, 0, 0, 0,
		swpNoMove|swpNoSize|swpNoActivate|swpNoSendChanging)
	if isIconic(f.gameHwnd) {
		procShowWindow.Call(hwnd, swHide)
	}
}

// destroyFrameWindow 销毁框窗并解绑事件钩子（WM_DESTROY 里清表）。
// 只能在框线程上调（DestroyWindow 不允许跨线程销毁别人的窗口）。
func destroyFrameWindow(f *clientFrame) {
	if f.destroyHK != 0 {
		procUnhookWinEvent.Call(f.destroyHK)
		f.destroyHK = 0
	}
	if f.location != 0 {
		procUnhookWinEvent.Call(f.location)
		f.location = 0
	}
	if f.frameHwnd != 0 {
		procDestroyWin.Call(f.frameHwnd)
		f.frameHwnd = 0
	}
}

// rewrapFrame 框跟随游戏矩形（位置变了整体平移，尺寸变了重算挖孔）。
// 调用方可能在任意 goroutine（WinEvent 投递），统一排到框线程。
// 原生拖动/缩放期间跳过：那时框是主（系统在动框），游戏跟着框走。
func rewrapFrame(f *clientFrame, gameHwnd uintptr) {
	if frameDragging {
		return
	}
	postFrameTask(func() {
		if f.frameHwnd == 0 {
			return
		}
		if isIconic(gameHwnd) {
			procShowWindow.Call(f.frameHwnd, swHide)
			return
		}
		if vis, _, _ := procIsWindowVisible.Call(f.frameHwnd); vis == 0 {
			procShowWindow.Call(f.frameHwnd, swShowNA)
		}
		g, ok := getWindowRect(gameHwnd)
		if !ok {
			return
		}
		outer := frameOuterFromGame(g)
		w, hh := outer.right-outer.left, outer.bottom-outer.top
		f.lastW, f.lastH = w, hh
		_, _, _ = procSetWindowPos.Call(f.frameHwnd, 0,
			uintptr(outer.left), uintptr(outer.top), uintptr(w), uintptr(hh),
			swpNoZOrder|swpNoActivate)
		_, _, _ = procSetWindowPos.Call(gameHwnd, f.frameHwnd, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoActivate|swpNoSendChanging)
		applyFrameRegion(f.frameHwnd, w, hh)
		procInvalidateRectFrame.Call(f.frameHwnd, 0, 1)
	})
}

// applyFrameRegion 挖孔：区域=外框矩形 挖掉 游戏客户区（框本地坐标）。
// 区域同时裁掉绘制与鼠标命中——孔里点击自然落到下面的游戏窗。
func applyFrameRegion(hwnd uintptr, w, hh int32) {
	inner := windowRect{left: frameBorderPx, top: frameTitlePx, right: w - frameBorderPx, bottom: hh - frameBorderPx}
	outer := createRectRgnI(0, 0, w, hh)
	hole := createRectRgnI(inner.left, inner.top, inner.right, inner.bottom)
	_, _, _ = procCombineRgn.Call(outer, outer, hole, rgnDiff)
	_, _, _ = procDeleteObject.Call(hole)
	_, _, _ = procSetWindowRgn.Call(hwnd, outer, 1)
	// 区域句柄归系统所有（SetWindowRgn 成功后由窗口接管），不需要我们删
}

func createRectRgnI(l, t, r, b int32) uintptr {
	h, _, _ := procCreateRectRgn.Call(uintptr(l), uintptr(t), uintptr(r), uintptr(b))
	return h
}

// —— 几何纯函数（单测覆盖）——

// frameOuterFromGame 由游戏矩形算外框矩形：上边多出标题条，左右下各多一条边框。
func frameOuterFromGame(g windowRect) windowRect {
	return windowRect{
		left:   g.left - frameBorderPx,
		top:    g.top - frameTitlePx,
		right:  g.right + frameBorderPx,
		bottom: g.bottom + frameBorderPx,
	}
}

// frameZone 命中区域（框本地坐标）。
type frameZone int

const (
	zoneNone frameZone = iota
	zoneMin
	zoneMax
	zoneClose
	zoneTitle // 标题条（拖动）
	zoneTop   // 上边框（缩放）
	zoneLeft  // 左边框（缩放）
	zoneRight
	zoneBottom
	zoneTopLeft
	zoneTopRight
	zoneBottomLeft
	zoneBottomRight
)

// frameHit 判断框内某点落在哪个区域。
func frameHit(w, hh, x, y int32) frameZone {
	if x < 0 || y < 0 || x >= w || y >= hh {
		return zoneNone
	}
	// 四角优先（斜向缩放）
	if x < frameCornerPx && y >= hh-frameCornerPx {
		return zoneBottomLeft
	}
	if x >= w-frameCornerPx && y >= hh-frameCornerPx {
		return zoneBottomRight
	}
	if x < frameCornerPx && y < frameCornerPx {
		return zoneTopLeft
	}
	if (x >= w-frameBorderPx && y < frameCornerPx) || (y < frameBorderPx && x >= w-frameCornerPx) {
		return zoneTopRight
	}
	if y < frameBorderPx {
		return zoneTop
	}
	// 标题条横贯顶部（右侧 最小化 / 最大化 / 关闭 按钮除外）
	if y < frameTitlePx {
		rightEdge := w - frameBorderPx
		if x >= rightEdge-frameBtnPx && x < rightEdge {
			return zoneClose
		}
		if x >= rightEdge-2*frameBtnPx && x < rightEdge-frameBtnPx {
			return zoneMax
		}
		if x >= rightEdge-3*frameBtnPx && x < rightEdge-2*frameBtnPx {
			return zoneMin
		}
		return zoneTitle
	}
	// 边框环
	if x < frameBorderPx {
		return zoneLeft
	}
	if x >= w-frameBorderPx {
		return zoneRight
	}
	if y >= hh-frameBorderPx {
		return zoneBottom
	}
	return zoneNone
}

// —— 拖动与缩放：交给系统原生循环，游戏窗口绑定相对位置 ——
//
// 框窗是登录器自己的窗口：WM_NCHITTEST 把标题条/边框报成 HTCAPTION /
// HTLEFT 等，系统的原生移动/缩放循环就会接管——跟手、平滑，而且模态
// 循环自己捕获鼠标，游戏抢光标与否都不影响。交互模型与游戏一致：玩
// 的时候游戏捕获光标转视角，按 Alt 解放光标才能点框。
//
// 框每次被系统移动/缩放都会收到 WM_WINDOWPOSCHANGED，在那里把游戏窗
// 摆回挖孔的相对位置：移动是同尺寸重摆（引擎不钳），缩放带
// SWP_NOSENDCHANGING（特权路径）。游戏自始至终只收到结果。
// 最小尺寸用 WM_GETMINMAXINFO 原生限制，不会缩过下限。

const (
	htFrameCaption     = 2  // HTCAPTION
	htFrameClient      = 1  // HTCLIENT
	htFrameLeft        = 10 // HTLEFT
	htFrameRight       = 11 // HTRIGHT
	htFrameTop         = 12 // HTTOP
	htFrameTopLeft     = 13 // HTTOPLEFT
	htFrameTopRight    = 14 // HTTOPRIGHT
	htFrameBottom      = 15 // HTBOTTOM
	htFrameBottomLeft  = 16 // HTBOTTOMLEFT
	htFrameBottomRight = 17 // HTBOTTOMRIGHT

	wmFrameNCHitTest     = 0x0084
	wmFrameMinMaxInfo    = 0x0024
	wmFramePosChanged    = 0x0047
	wmFrameExitSizeMove  = 0x0232
	wmFrameEnterSizeMove = 0x0231
)

// followGame 把游戏窗摆回框窗的相对位置。框是"主"，游戏是"从"：
// 框被系统移动/缩放，游戏在这里跟随。已就位时直接返回（也切断
// 框→游戏→框 的跟随回路）。
func followGame(f *clientFrame) {
	if f.frameHwnd == 0 || !frameAlive(f.gameHwnd) {
		return
	}
	if isIconic(f.gameHwnd) {
		return
	}
	if vis, _, _ := procIsWindowVisible.Call(f.frameHwnd); vis == 0 {
		procShowWindow.Call(f.frameHwnd, swShowNA)
	}
	fr, ok := getWindowRect(f.frameHwnd)
	if !ok {
		return
	}
	target := windowRect{
		left:   fr.left + frameBorderPx,
		top:    fr.top + frameTitlePx,
		right:  fr.right - frameBorderPx,
		bottom: fr.bottom - frameBorderPx,
	}
	before, had := getWindowRect(f.gameHwnd)
	if had && before == target {
		_, _, _ = procSetWindowPos.Call(f.gameHwnd, f.frameHwnd, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoActivate|swpNoSendChanging)
		return
	}
	// 一次调用完成三件事：摆位/尺寸（缩放走 NOSENDCHANGING 特权路径）、
	// z 序压到框的正下方、不抢焦点
	_, _, _ = procSetWindowPos.Call(f.gameHwnd, f.frameHwnd,
		uintptr(target.left), uintptr(target.top),
		uintptr(target.right-target.left), uintptr(target.bottom-target.top),
		swpNoActivate|swpNoSendChanging)
	if had {
		if now, ok := getWindowRect(f.gameHwnd); ok {
			moveOwnedPopups(f.pid, f.gameHwnd, before, now) // mpay 弹窗随主窗平移
		}
	}
}

// —— 框窗过程：绘制 + 命中分发 ——

var frameWndProcCallback = syscall.NewCallback(frameWndProc)

// frameDragging 框正处于系统原生的移动/缩放模态循环里（框是主，
// LOCATIONCHANGE 的"跟随游戏重包裹"在拖动期间让位，避免打架）。
var frameDragging bool

func frameWndProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	switch msg {
	case wmFrameEraseBkgnd:
		return 1
	case wmFramePaint:
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f != nil {
			paintFrame(hwnd, f)
		}
		return 0
	case wmFrameNCHitTest:
		// 标题条/边框报成 HTCAPTION / HT*，系统原生移动/缩放循环接管——
		// 跟手且无视游戏抢光标（模态循环自己捕获鼠标）。控制按钮落 HTCLIENT，
		// 走下面的 WM_LBUTTONDOWN。
		framesMu.RLock()
		known := framesByFrame[hwnd] != nil
		framesMu.RUnlock()
		if !known {
			break
		}
		r, ok := getWindowRect(hwnd)
		if !ok {
			return htFrameClient
		}
		xs, ys := int32(int16(lparam&0xffff)), int32(int16((lparam>>16)&0xffff))
		zone := frameHit(r.right-r.left, r.bottom-r.top, xs-r.left, ys-r.top)
		switch zone {
		case zoneTitle:
			return htFrameCaption
		case zoneTop:
			return htFrameTop
		case zoneLeft:
			return htFrameLeft
		case zoneRight:
			return htFrameRight
		case zoneBottom:
			return htFrameBottom
		case zoneTopLeft:
			return htFrameTopLeft
		case zoneTopRight:
			return htFrameTopRight
		case zoneBottomLeft:
			return htFrameBottomLeft
		case zoneBottomRight:
			return htFrameBottomRight
		}
		return htFrameClient
	case wmFrameNCLButtonDbl:
		if wparam == htFrameCaption {
			framesMu.RLock()
			f := framesByFrame[hwnd]
			framesMu.RUnlock()
			if f != nil {
				toggleFrameMaximize(f)
			}
			return 0
		}
	case wmFrameMinMaxInfo:
		// 原生缩放的最小尺寸 = 游戏下限 + 框的边框/标题条（小窗口允许自由缩放到硬下限 320×180）
		mmi := (*minMaxInfo)(unsafe.Pointer(lparam))
		fw, fh := effectiveFloor()
		if smallWindowEnabled() {
			fw, fh = HardSmallFloorW, HardSmallFloorH
		}
		mmi.ptMinTrackSize = point{X: fw + 2*frameBorderPx, Y: fh + frameTitlePx + frameBorderPx}
		return 0
	case wmFramePosChanged:
		// 系统刚把框移动/缩放过：同步更新挖孔区域与重绘（避免缩放时残影/旧✕残留），
		// 再把游戏摆回挖孔的相对位置。
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f != nil {
			if r, ok := getWindowRect(hwnd); ok {
				w, hh := r.right-r.left, r.bottom-r.top
				if w != f.lastW || hh != f.lastH {
					f.lastW, f.lastH = w, hh
					applyFrameRegion(hwnd, w, hh)
					procInvalidateRectFrame.Call(hwnd, 0, 1)
				}
			}
			followGame(f)
		}
	case wmFrameEnterSizeMove:
		frameDragging = true
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f != nil && f.maximized {
			f.maximized = false
			procInvalidateRectFrame.Call(hwnd, 0, 1)
		}
	case wmFrameExitSizeMove:
		frameDragging = false
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f != nil {
			followGame(f) // 收尾精确对齐一次
			procInvalidateRectFrame.Call(hwnd, 0, 1)
		}
	case wmFrameMouseMove:
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f == nil {
			break
		}
		if !f.leaveArmed {
			tme := trackMouseEvent{CbSize: uint32(unsafe.Sizeof(trackMouseEvent{})), DwFlags: tmeLeave, HwndTrack: hwnd}
			if r, _, _ := procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme))); r != 0 {
				f.leaveArmed = true
			}
		}
		x, y := int32(int16(lparam&0xffff)), int32(int16((lparam>>16)&0xffff))
		var hover frameZone
		if r, ok := getWindowRect(hwnd); ok {
			z := frameHit(r.right-r.left, r.bottom-r.top, x, y)
			if z == zoneMin || z == zoneMax || z == zoneClose {
				hover = z
			}
		}
		if f.hoverZone != hover {
			f.hoverZone = hover
			procInvalidateRectFrame.Call(hwnd, 0, 1)
		}
		return 0
	case wmFrameMouseLeave:
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f != nil {
			f.leaveArmed = false
			if f.hoverZone != zoneNone {
				f.hoverZone = zoneNone
				procInvalidateRectFrame.Call(hwnd, 0, 1)
			}
		}
		return 0
	case wmFrameLButtonDown:
		// 标题条/边框已被 WM_NCHITTEST 报成非客户区，走不到这里；
		// 只剩控制按钮（HTCLIENT）。
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f == nil {
			return 0
		}
		x, y := int32(int16(lparam&0xffff)), int32(int16((lparam>>16)&0xffff))
		r, ok := getWindowRect(hwnd)
		if !ok {
			return 0
		}
		switch frameHit(r.right-r.left, r.bottom-r.top, x, y) {
		case zoneMin:
			procShowWindow.Call(f.frameHwnd, swHide)
			procShowWindow.Call(f.gameHwnd, swMinimize)
		case zoneMax:
			toggleFrameMaximize(f)
		case zoneClose:
			if hook := frameHooks.OnClose; hook != nil {
				pid := f.pid
				go hook(pid)
			} else {
				game := f.gameHwnd
				go func() { UnwrapCell(game) }()
			}
		}
		return 0
	case wmFrameDestroy:
		framesMu.Lock()
		f := framesByFrame[hwnd]
		delete(framesByFrame, hwnd)
		if f != nil {
			delete(framesByGame, f.gameHwnd)
		}
		framesMu.Unlock()
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wparam, lparam)
	return ret
}

func frameMonitorWorkArea(hwnd uintptr) windowRect {
	hmon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultNear)
	var mi monitorInfo
	mi.cbSize = uint32(unsafe.Sizeof(mi))
	if hmon != 0 {
		if ret, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); ret != 0 &&
			mi.rcWork.right > mi.rcWork.left && mi.rcWork.bottom > mi.rcWork.top {
			return mi.rcWork
		}
	}
	return primaryWorkArea()
}

func toggleFrameMaximize(f *clientFrame) {
	if f == nil || f.frameHwnd == 0 {
		return
	}
	var target windowRect
	if !f.maximized {
		if cur, ok := getWindowRect(f.frameHwnd); ok {
			f.restoreRect = cur
		}
		target = frameMonitorWorkArea(f.frameHwnd)
		f.maximized = true
	} else {
		f.maximized = false
		target = f.restoreRect
		if target.right <= target.left || target.bottom <= target.top {
			return
		}
	}
	w, hh := target.right-target.left, target.bottom-target.top
	f.lastW, f.lastH = w, hh
	_, _, _ = procSetWindowPos.Call(f.frameHwnd, f.gameHwnd,
		uintptr(target.left), uintptr(target.top), uintptr(w), uintptr(hh),
		swpNoZOrder|swpNoActivate)
	applyFrameRegion(f.frameHwnd, w, hh)
	followGame(f)
	procInvalidateRectFrame.Call(f.frameHwnd, 0, 1)
}

// paintFrame 双缓冲绘制框：底色 + 边框 + 标题条 + 标签 + 最小化/最大化/关闭。
func paintFrame(hwnd uintptr, f *clientFrame) {
	dpi, _, _ := procGetDpiForWin.Call(hwnd)
	ensureFramePaintRes(int32(dpi))
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	r, ok := getWindowRect(hwnd)
	if !ok {
		return
	}
	w, hh := r.right-r.left, r.bottom-r.top
	if w <= 0 || hh <= 0 {
		return
	}

	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	memBmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(w), uintptr(hh))
	paintDC := hdc
	var oldBmp uintptr
	if memDC != 0 && memBmp != 0 {
		oldBmp, _, _ = procSelectObject.Call(memDC, memBmp)
		paintDC = memDC
	}

	full := windowRect{left: 0, top: 0, right: w, bottom: hh}
	procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&full)), frameBarBrush)
	// 标题条下沿一条金色细线（与应用主题一致）
	line := windowRect{left: 1, top: frameTitlePx - 2, right: w - 1, bottom: frameTitlePx}
	procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&line)), frameAccentBrush)

	procSetBkMode.Call(paintDC, bkTransparent)
	procSetTextColor.Call(paintDC, 0x00F2F4EF) // RGB(239,244,242)，COLORREF 是 BGR
	procSelectObject.Call(paintDC, frameFont)
	rightEdge := w - frameBorderPx
	text, _ := syscall.UTF16PtrFromString(frameTitleText(f.label))
	rc := windowRect{left: frameBorderPx + 4, top: 0, right: rightEdge - 3*frameBtnPx - 4, bottom: frameTitlePx - 2}
	if rc.right > rc.left {
		procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(text)), ^uintptr(0), uintptr(unsafe.Pointer(&rc)), dtLabel)
	}

	// 控制按钮（Segoe MDL2 Assets：最小化 / 最大化或还原 / 关闭）
	procSelectObject.Call(paintDC, frameIconFont)
	maxGlyph := "\uE922"
	if f.maximized {
		maxGlyph = "\uE923"
	}
	btns := []struct {
		zone  frameZone
		glyph string
		left  int32
		right int32
	}{
		{zoneMin, "\uE921", rightEdge - 3*frameBtnPx, rightEdge - 2*frameBtnPx},
		{zoneMax, maxGlyph, rightEdge - 2*frameBtnPx, rightEdge - frameBtnPx},
		{zoneClose, "\uE8BB", rightEdge - frameBtnPx, rightEdge},
	}
	for _, b := range btns {
		brc := windowRect{left: b.left, top: 1, right: b.right, bottom: frameTitlePx - 2}
		if f.hoverZone == b.zone {
			hoverBrush := frameBtnHoverBrush
			if b.zone == zoneClose {
				hoverBrush = frameCloseHoverBrush
			}
			procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&brc)), hoverBrush)
		}
		g, _ := syscall.UTF16PtrFromString(b.glyph)
		procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(g)), ^uintptr(0), uintptr(unsafe.Pointer(&brc)), dtCross)
	}
	// 外框 1px 利落描边
	procFrameRect.Call(paintDC, uintptr(unsafe.Pointer(&full)), frameBorderBrush)

	if paintDC == memDC {
		procBitBlt.Call(hdc, 0, 0, uintptr(w), uintptr(hh), memDC, 0, 0, srcCopy)
		procSelectObject.Call(memDC, oldBmp)
	}
	if memBmp != 0 {
		procDeleteObject.Call(memBmp)
	}
	if memDC != 0 {
		procDeleteDC.Call(memDC)
	}
}

// frameTitleText 框标题文案（打码后的账号名；空名回退「光遇」）。
func frameTitleText(label string) string {
	if label == "" {
		return "光遇"
	}
	return label
}

var (
	frameBarBrush        uintptr
	frameAccentBrush     uintptr
	frameBorderBrush     uintptr
	frameBtnHoverBrush   uintptr
	frameCloseHoverBrush uintptr
	frameFont            uintptr
	frameIconFont        uintptr
	frameDPI             int32
	frameResMu           sync.Mutex
)

// ensureFramePaintRes 框线程上懒初始化绘制资源（按框窗 DPI 建字体）。
func ensureFramePaintRes(dpi int32) {
	frameResMu.Lock()
	defer frameResMu.Unlock()
	if frameFont != 0 && frameIconFont != 0 && frameDPI == dpi {
		return
	}
	for _, br := range []*uintptr{&frameBarBrush, &frameAccentBrush, &frameBorderBrush, &frameBtnHoverBrush, &frameCloseHoverBrush} {
		if *br != 0 {
			procDeleteObject.Call(*br)
		}
	}
	if frameFont != 0 {
		procDeleteObject.Call(frameFont)
	}
	if frameIconFont != 0 {
		procDeleteObject.Call(frameIconFont)
	}
	frameBarBrush, _, _ = procCreateSolidBr.Call(0x001F1B1B)        // RGB(27,27,31)
	frameAccentBrush, _, _ = procCreateSolidBr.Call(0x007CB4D8)     // RGB(216,180,124)
	frameBorderBrush, _, _ = procCreateSolidBr.Call(0x00483E3E)     // #3E3E48
	frameBtnHoverBrush, _, _ = procCreateSolidBr.Call(0x003C3232)   // #32323C
	frameCloseHoverBrush, _, _ = procCreateSolidBr.Call(0x001C2BC4) // RGB(196,43,28)
	frameFont = makeGlyphFont("Microsoft YaHei UI", 14, int(dpi))
	frameIconFont = makeGlyphFont("Segoe MDL2 Assets", 11, int(dpi))
	frameDPI = dpi
}
