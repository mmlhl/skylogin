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
	frameBtnPx    = 30 // 标题栏控制按钮宽度（置主 / 最小化 / 最大化 / 关闭）

	wmFramePaint        = 0x000F
	wmFrameEraseBkgnd   = 0x0014
	wmFrameDestroy      = 0x0002
	wmFrameMouseMove    = 0x0200
	wmFrameLButtonDown  = 0x0201
	wmFrameMouseLeave   = 0x02A3
	wmFrameNCLButtonDbl = 0x00A3
	evObjectDestroy     = 0x8001
	evObjectLocation    = 0x800B
	evObjectShow        = 0x8002
	evObjectHide        = 0x8003
	evObjectCloaked     = 0x8017
	evObjectUncloaked   = 0x8018
	rgnDiff             = 4 // CombineRgn：从第一个区域里挖掉第二个
	pmRemove            = 1
	objidWindow         = 0
	csHRedraw           = 0x0002
	csVRedraw           = 0x0001
	swShowNA            = 8
	tmeLeave            = 2
	srcCopy             = 0x00CC0020
	monitorDefaultNear  = 2
	swpShowWindow       = 0x0040
	swpHideWindow       = 0x0080
	gwHwndPrev          = 3
	dwmwaCloaked        = 14
	htFrameTransparent  = ^uintptr(0) // HTTRANSPARENT：命中完全穿透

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
	procFindWindowExW          = user32dll.NewProc("FindWindowExW")
	procGetWindow              = user32dll.NewProc("GetWindow")
	procDwmGetWindowAttribute  = dwm32.NewProc("DwmGetWindowAttribute")
)

// frameWindowPos 与 WM_WINDOWPOSCHANGED 的 LPARAM 对应（WINDOWPOS 结构）。
type frameWindowPos struct {
	hwnd, hwndInsertAfter uintptr
	x, y, cx, cy          int32
	flags                 uint32
}

// clientFrame 一个容器：框窗 + 它包住的游戏窗。
type clientFrame struct {
	frameHwnd   uintptr
	gameHwnd    uintptr
	pid         uint32
	label       string // 打码后的显示名
	slot        int    // 序号（预留：后续要显示「1 · 账号名」时用）
	lastW       int32
	lastH       int32
	isPrimary   bool // 是否主位：决定标题栏配色（暖琥珀金 / 冷灰）与 ★ 实心与否
	maximized   bool
	hoverZone   frameZone
	leaveArmed  bool
	restoreRect windowRect
	destroyHK   uintptr // 游戏窗的事件钩子（DESTROY）
	locationHK  uintptr // 游戏窗的事件钩子（LOCATIONCHANGE）
	cloakHK     uintptr // 游戏窗的事件钩子（CLOAK/UNCLOAK）

	// Snapshot-and-Seal 拖拽预览状态（只在框窗线程读写）
	lastLeft, lastTop int32
	dragMoved         bool
	dragResized       bool
	frozenBmp         uintptr
	frozenW, frozenH  int32
	gameSnapBmp       uintptr
	gameSnapW         int32
	gameSnapH         int32
}

var (
	framesMu      sync.RWMutex
	framesByFrame = map[uintptr]*clientFrame{} // 框窗 hwnd → 容器
	framesByGame  = map[uintptr]*clientFrame{} // 游戏窗 hwnd → 容器
	framesEnabled atomic.Bool
	frameThreadUp atomic.Bool
	frameTasks    = make(chan func(), 64)
)

// FrameHooks 容器边框的业务回调（由 app 层注入）。
type FrameHooks struct {
	// OnClose 用户点击容器标题条关闭按钮（×）时回调，入参为游戏进程 PID。
	OnClose func(pid uint32)
	// OnPinPrimary 用户点击标题条 ★ 置主按钮时回调，入参为游戏进程 PID。
	OnPinPrimary func(pid uint32) // 点击标题栏 ★ 置主按钮
	// OnActivated 该客户端窗口成为前台时回调（供自动切主位），入参为游戏进程 PID。
	OnActivated func(pid uint32) // 窗口成为前台时通知（供自动切主位）
}

// frameHooksMu 保护 frameHooks 的并发读写（UI 线程写、框线程读）。
var (
	frameHooksMu sync.RWMutex
	frameHooks   FrameHooks
)

// SetFrameHooks 注入业务回调（app 层启动时调用一次）。
func SetFrameHooks(h FrameHooks) {
	frameHooksMu.Lock()
	frameHooks = h
	frameHooksMu.Unlock()
}

// getFrameHooks 读取业务回调快照。
func getFrameHooks() FrameHooks {
	frameHooksMu.RLock()
	defer frameHooksMu.RUnlock()
	return frameHooks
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
		Style:         0, // 禁止 CS_HREDRAW|CS_VREDRAW，纯平移拖动不触发 WM_PAINT
		LpfnWndProc:   frameWndProcCallback,
		HInstance:     hInst,
		HCursor:       cursor,
		LpszClassName: cls,
	}
	// 类注册失败不算错：重复注册时 CreateWindowEx 直接用现成的类
	_, _, _ = procRegisterCls.Call(uintptr(unsafe.Pointer(&wc)))
	// 全局事件：前台切换 / 最小化起止时同步一次框的可见性
	procSetWinEventHook.Call(EvSystemForeground, EvSystemForeground, 0, frameThreadEventCallback, 0, 0, 0)
	procSetWinEventHook.Call(wallMinimizeStart, wallMinimizeEnd, 0, frameThreadEventCallback, 0, 0, 0)
	lastSync := time.Now()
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
		// 每 200ms 兜底同步一次：拖动期间不动，其余收敛到"游戏可见 ⇔ 框可见"
		if now := time.Now(); now.Sub(lastSync) >= 200*time.Millisecond {
			lastSync = now
			if !frameDragging {
				framesMu.RLock()
				any := len(framesByFrame) > 0
				framesMu.RUnlock()
				if any {
					syncAllFramesVisibility()
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// frameThreadEventCallback 全局 WinEvent 回调：前台切换、最小化起止时投递同步。
var frameThreadEventCallback = syscall.NewCallback(func(_hook, event, hwnd, idObject, _idChild, _thread, _time uintptr) uintptr {
	if idObject != objidWindow || hwnd == 0 {
		return 0
	}
	framesMu.RLock()
	f := framesByGame[hwnd]
	if f == nil {
		// 前台窗口也可能是框窗自己（用户刚点了标题条或按钮），两个表都要查
		f = framesByFrame[hwnd]
	}
	framesMu.RUnlock()
	switch event {
	case EvSystemForeground:
		postFrameTask(func() { syncAllFramesVisibility() })
		// 该客户端刚被切到前台：通知业务层做「激活自动切主位」（兼容独立框窗与聚合容器）。
		var actPID uint32
		if f != nil {
			actPID = f.pid
		} else if dpid, ok := NotifyDockActivated(hwnd); ok {
			actPID = dpid
			// 容器内游戏被点到前台后，把容器壳和同箱游戏整体对齐到它的 Z 序，防止标题条被遮住
			postFrameTask(func() { BringDockWithGame(hwnd) })
		}
		// 「激活自动切主位」只认用户拿鼠标点了这个窗口：启动期登录器自动进入的
		// 提前台、客户端自己冒出来也会走到这里，不能让它们把主位换掉。
		if actPID != 0 {
			if hook := getFrameHooks().OnActivated; hook != nil && ActivatedByUserClick(hwnd) {
				go hook(actPID)
			}
		}
	case wallMinimizeStart, wallMinimizeEnd:
		if f != nil {
			postFrameTask(func() { syncFrameWindow(f, true) })
		}
	}
	return 0
})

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
			syncFrameWindow(f, true)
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
		// 游戏窗事件：销毁/显示/隐藏/位置变化/遮挡（cloak）都影响框的显隐与位置
		f.destroyHK = installFrameEventHookRange(evObjectDestroy, evObjectHide, f.pid)
		f.locationHK = installFrameEventHook(evObjectLocation, f.pid)
		f.cloakHK = installFrameEventHookRange(evObjectCloaked, evObjectUncloaked, f.pid)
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

// SetFramePrimary 设置某个客户端的容器框是不是「主位」。
//
// 主位在绘制上表现为暖琥珀金边框 + 实心 ★，辅位是冷灰边框 + 空心 ☆
// （见 paintFrame）；业务层（账号/主位分配）只负责告诉我们谁该是主位。
// 必须投递到框窗线程改字段：clientFrame.isPrimary 会被同一线程的
// paintFrame / WM_MOUSEMOVE 读，跨线程写就是数据竞争。
func SetFramePrimary(pid uint32, primary bool) {
	if pid == 0 {
		return
	}
	postFrameTask(func() {
		framesMu.RLock()
		var targets []*clientFrame
		for _, f := range framesByFrame {
			if f.pid == pid {
				targets = append(targets, f)
			}
		}
		framesMu.RUnlock()
		for _, f := range targets {
			if f.isPrimary == primary {
				continue // 状态没变就别重绘，避免无谓闪一下
			}
			f.isPrimary = primary
			if f.frameHwnd != 0 {
				procInvalidateRectFrame.Call(f.frameHwnd, 0, 0)
			}
		}
	})
}

// DropFrameByPID 按 PID 摘掉该客户端的所有容器框（不改游戏窗口样式、不发关闭消息）。
func DropFrameByPID(pid uint32) {
	framesMu.RLock()
	var targets []*clientFrame
	for _, f := range framesByFrame {
		if f.pid == pid {
			targets = append(targets, f)
		}
	}
	framesMu.RUnlock()
	for _, f := range targets {
		postFrameTask(func() { destroyFrameWindow(f) })
	}
}

// runFrameTaskSync 在框窗线程上同步执行 fn（最多等 timeout，超时放弃等待，
// 任务本身仍会被线程最终执行）。框线程没起来时直接就地执行。
func runFrameTaskSync(timeout time.Duration, fn func()) {
	if !frameThreadUp.Load() {
		fn()
		return
	}
	done := make(chan struct{})
	postFrameTask(func() {
		fn()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// DropAllFrames 同步销毁全部框窗（不还原游戏系统标题栏，游戏保持无边框小窗）。
// 在框窗线程上按 FIFO 顺序读取与销毁，防止与先前异步投递的 WrapCell 产生竞态。
func DropAllFrames() {
	runFrameTaskSync(2*time.Second, func() {
		framesMu.RLock()
		all := make([]*clientFrame, 0, len(framesByFrame))
		for _, f := range framesByFrame {
			all = append(all, f)
		}
		framesMu.RUnlock()
		for _, f := range all {
			destroyFrameWindow(f)
		}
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
		runFrameTaskSync(500*time.Millisecond, func() {
			destroyFrameWindow(f)
			if frameAlive(gh) {
				forceWindowedStyle(gh) // 还原系统标题栏（尺寸不动）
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

// installFrameEventHookRange 按进程装一段事件范围的 WinEvent 钩子。
func installFrameEventHookRange(eventMin, eventMax uint32, pid uint32) uintptr {
	h, _, _ := procSetWinEventHook.Call(uintptr(eventMin), uintptr(eventMax), 0, frameEventCallback, uintptr(pid), 0, 0)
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
	case evObjectShow, evObjectHide, evObjectCloaked, evObjectUncloaked:
		postFrameTask(func() { syncFrameWindow(f, true) })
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
// 挖孔后中间正好露出游戏客户区。先隐藏创建，再由 syncFrameWindow 精确显示，
// 避免建窗瞬间在错误位置闪一帧。
func createFrameWindow(f *clientFrame) {
	g, ok := getWindowRect(f.gameHwnd)
	if !ok {
		return
	}
	// 游戏矩形（比如残留的全屏 2560×1440）超出所在显示器工作区时，
	// 先把游戏缩放贴合到工作区内，再套框，否则框会被裁掉一部分。
	if wa := frameMonitorWorkArea(f.gameHwnd); frameOuterFromGame(g).overflows(wa) {
		g = fitGameRectForFrame(g, wa)
		_, _, _ = procSetWindowPos.Call(f.gameHwnd, 0,
			uintptr(g.left), uintptr(g.top),
			uintptr(g.right-g.left), uintptr(g.bottom-g.top),
			swpNoZOrder|swpNoActivate|swpNoSendChanging)
	}
	outer := frameOuterFromGame(g)
	x, y, w, hh := outer.left, outer.top, outer.right-outer.left, outer.bottom-outer.top
	cls, _ := syscall.UTF16PtrFromString("SkyLoginFrameWnd")
	hInst, _, _ := procGetModule.Call(0)
	hwnd, _, _ := procCreateWinEx.Call(
		wsExToolWindow, // 不进 Alt+Tab / 任务栏
		uintptr(unsafe.Pointer(cls)), 0,
		wsPopup, // 不带 WS_VISIBLE 创建，避免在锚定 z 序前闪现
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
	syncFrameWindow(f, true)
}

// syncFrameWindow 按"游戏此刻该不该被看见"精准显示/隐藏框窗，并把框
// 摆到游戏正上方（Z 序紧跟游戏前一窗）。稳态（已可见、尺寸没变）直接
// 返回，做到零闪烁；forceReposition 用于包裹/事件后的强制重摆。
// 只能在框线程上调用。
func syncFrameWindow(f *clientFrame, forceReposition bool) {
	if f == nil || f.frameHwnd == 0 {
		return
	}
	if !frameAlive(f.gameHwnd) {
		destroyFrameWindow(f)
		return
	}
	if !gameShouldShowFrame(f.gameHwnd) {
		if vis, _, _ := procIsWindowVisible.Call(f.frameHwnd); vis != 0 {
			procShowWindow.Call(f.frameHwnd, swHide)
		}
		return
	}
	wasVisible := false
	if vis, _, _ := procIsWindowVisible.Call(f.frameHwnd); vis != 0 {
		wasVisible = true
	}
	if wasVisible && !forceReposition {
		return // 稳态：什么都不动，杜绝周期轮询造成的闪烁
	}
	g, ok := getWindowRect(f.gameHwnd)
	if !ok {
		return
	}
	outer := frameOuterFromGame(g)
	w, hh := outer.right-outer.left, outer.bottom-outer.top
	// 相对游戏窗正上方的插入锚点：紧跟游戏的前一窗，框恰好压在游戏之上
	prev := prevWindowOf(f.gameHwnd)
	var insertAfter uintptr
	flags := uintptr(swpNoActivate)
	if prev == f.frameHwnd {
		flags |= swpNoZOrder
	} else {
		insertAfter = prev // prev==0 即 HWND_TOP
	}
	if !wasVisible {
		flags |= swpShowWindow
	}
	_, _, _ = procSetWindowPos.Call(f.frameHwnd, insertAfter,
		uintptr(outer.left), uintptr(outer.top), uintptr(w), uintptr(hh), flags)
	if !wasVisible || w != f.lastW || hh != f.lastH {
		f.lastW, f.lastH = w, hh
		applyFrameRegion(f.frameHwnd, w, hh)
		procInvalidateRectFrame.Call(f.frameHwnd, 0, 1)
	}
}

// syncAllFramesVisibility 遍历当前所有框窗做一次显隐同步（快照，免长锁）。
func syncAllFramesVisibility() {
	framesMu.RLock()
	all := make([]*clientFrame, 0, len(framesByFrame))
	for _, f := range framesByFrame {
		all = append(all, f)
	}
	framesMu.RUnlock()
	for _, f := range all {
		syncFrameWindow(f, false)
	}
}

// hideFrameForGame 供监控墙路径调用：把包住该游戏窗的框隐藏（非阻塞投递）。
func hideFrameForGame(gameHwnd uintptr) {
	framesMu.RLock()
	f := framesByGame[gameHwnd]
	framesMu.RUnlock()
	if f == nil {
		return
	}
	postFrameTask(func() {
		if vis, _, _ := procIsWindowVisible.Call(f.frameHwnd); vis != 0 {
			procShowWindow.Call(f.frameHwnd, swHide)
		}
	})
}

// syncFrameForGame 供监控墙路径调用：按游戏当前可见性同步框（非阻塞投递）。
func syncFrameForGame(gameHwnd uintptr) {
	framesMu.RLock()
	f := framesByGame[gameHwnd]
	framesMu.RUnlock()
	if f == nil {
		return
	}
	postFrameTask(func() { syncFrameWindow(f, true) })
}

// overflows 判断 r 是否超出 wa 的工作区边界。
func (r windowRect) overflows(wa windowRect) bool {
	return r.left < wa.left || r.top < wa.top || r.right > wa.right || r.bottom > wa.bottom
}

// destroyFrameWindow 销毁框窗并解绑事件钩子（WM_DESTROY 里清表）。
// 只能在框线程上调（DestroyWindow 不允许跨线程销毁别人的窗口）。
func freeFrameSnapshots(f *clientFrame) {
	if f == nil {
		return
	}
	if f.frozenBmp != 0 {
		deleteBitmap(f.frozenBmp)
		f.frozenBmp, f.frozenW, f.frozenH = 0, 0, 0
	}
	if f.gameSnapBmp != 0 {
		deleteBitmap(f.gameSnapBmp)
		f.gameSnapBmp, f.gameSnapW, f.gameSnapH = 0, 0, 0
	}
}

func destroyFrameWindow(f *clientFrame) {
	restoreParkedGameIfAny(f.gameHwnd)
	freeFrameSnapshots(f)
	for _, hk := range []*uintptr{&f.destroyHK, &f.locationHK, &f.cloakHK} {
		if *hk != 0 {
			procUnhookWinEvent.Call(*hk)
			*hk = 0
		}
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
		// 显隐与摆位统一交给 syncFrameWindow：稳态不动、不闪
		syncFrameWindow(f, true)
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

// gameRectFromFrame 由外框矩形反算游戏客户区矩形。
func gameRectFromFrame(r windowRect) windowRect {
	return windowRect{
		left:   r.left + frameBorderPx,
		top:    r.top + frameTitlePx,
		right:  r.right - frameBorderPx,
		bottom: r.bottom - frameBorderPx,
	}
}

// shouldShowFrameState 框该不该显示的纯逻辑判定：游戏活着、可见、
// 未最小化、不在后台墙里、未被 alpha 透明、未被 cloak、也不被压在
// 桌面之下——全部满足才显示框。
func shouldShowFrameState(alive, visible, iconic, backgrounded, alphaZero, cloaked, behindDesktop bool) bool {
	return alive && visible && !iconic && !backgrounded && !alphaZero && !cloaked && !behindDesktop
}

// isTargetBehindDesktopInZOrder 纯逻辑：从 target 的前一窗沿 Z 序向上走，
// 最多 512 步，途中撞到桌面宿主窗说明目标整个被压在桌面之下。
func isTargetBehindDesktopInZOrder(target, desktop uintptr, prevOf func(uintptr) uintptr) bool {
	if target == 0 || desktop == 0 || prevOf == nil {
		return false
	}
	cur := prevOf(target)
	for i := 0; i < 512; i++ {
		if cur == 0 {
			return false
		}
		if cur == desktop {
			return true
		}
		cur = prevOf(cur)
	}
	return false
}

// fitGameRectForFrame 游戏矩形（含外框）超出工作区时，把游戏等比或夹紧
// 缩放进工作区的"内框"范围；已在工作区内则原样返回。
func fitGameRectForFrame(g, wa windowRect) windowRect {
	inner := windowRect{
		left:   wa.left + frameBorderPx,
		top:    wa.top + frameTitlePx,
		right:  wa.right - frameBorderPx,
		bottom: wa.bottom - frameBorderPx,
	}
	if !frameOuterFromGame(g).overflows(wa) {
		return g
	}
	gw, gh := g.right-g.left, g.bottom-g.top
	iw, ih := inner.right-inner.left, inner.bottom-inner.top
	if gw <= 0 || gh <= 0 || iw <= 0 || ih <= 0 {
		return g
	}
	// 等比缩放到正好装进内框（取较小的缩放系数）
	scale := float64(iw) / float64(gw)
	if s := float64(ih) / float64(gh); s < scale {
		scale = s
	}
	nw, nh := int32(float64(gw)*scale), int32(float64(gh)*scale)
	// 不小于小窗口硬下限
	if nw < HardSmallFloorW {
		nw = HardSmallFloorW
	}
	if nh < HardSmallFloorH {
		nh = HardSmallFloorH
	}
	// 仍超出内框（硬下限撑大）时夹紧到内框宽度
	if nw > iw {
		nw = iw
	}
	if nh > ih {
		nh = ih
	}
	// 左上角夹进工作区
	nx, ny := g.left, g.top
	if nx < inner.left {
		nx = inner.left
	}
	if ny < inner.top {
		ny = inner.top
	}
	if nx+nw > inner.right {
		nx = inner.right - nw
	}
	if ny+nh > inner.bottom {
		ny = inner.bottom - nh
	}
	return windowRect{left: nx, top: ny, right: nx + nw, bottom: ny + nh}
}

// —— Win32 探测辅助（框显隐的判定信号）——

// prevWindowOf 取 Z 序里 hwnd 的前一（更靠上）窗口。
func prevWindowOf(hwnd uintptr) uintptr {
	r, _, _ := procGetWindow.Call(hwnd, gwHwndPrev)
	return r
}

// isGameAlphaZero 游戏窗是否被置为全透明（监控墙收起后的状态）：
// 有 WS_EX_LAYERED 且 flags 里带 LWA_ALPHA(2) 且 alpha==0。
func isGameAlphaZero(hwnd uintptr) bool {
	style, _, _ := procGetWindowLongW.Call(hwnd, gwlExStyle)
	if style&wallExLayered == 0 {
		return false
	}
	var color uintptr
	var alpha byte
	var flags uint32
	if r, _, _ := wallGetLayered.Call(hwnd, uintptr(unsafe.Pointer(&color)), uintptr(unsafe.Pointer(&alpha)), uintptr(unsafe.Pointer(&flags))); r == 0 {
		return false
	}
	return flags&2 != 0 && alpha == 0
}

// isWindowCloaked DWM cloak 状态（UWP 宿主/最小化虚拟桌面等会 cloak 窗口，
// IsWindowVisible 仍返回 true 但屏幕上看不见）。
func isWindowCloaked(hwnd uintptr) bool {
	var cloaked uint32
	r, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4)
	return r == 0 && cloaked != 0
}

// desktopHostWindow 找桌面图标宿主窗：优先 Progman 下的 SHELLDLL_DefView，
// 失败则遍历顶层 WorkerW 找带 SHELLDLL_DefView 子窗的那个（Win11 有时会拆出去）。
func desktopHostWindow() uintptr {
	name, _ := syscall.UTF16PtrFromString("Progman")
	progman, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(name)), 0)
	if progman != 0 {
		child, _ := syscall.UTF16PtrFromString("SHELLDLL_DefView")
		if h, _, _ := procFindWindowExW.Call(progman, 0, uintptr(unsafe.Pointer(child)), 0); h != 0 {
			return progman
		}
	}
	child, _ := syscall.UTF16PtrFromString("SHELLDLL_DefView")
	worker, _ := syscall.UTF16PtrFromString("WorkerW")
	var prev uintptr
	for i := 0; i < 32; i++ {
		h, _, _ := procFindWindowExW.Call(0, prev, uintptr(unsafe.Pointer(worker)), 0)
		if h == 0 {
			break
		}
		if c, _, _ := procFindWindowExW.Call(h, 0, uintptr(unsafe.Pointer(child)), 0); c != 0 {
			return h
		}
		prev = h
	}
	return 0
}

// isBehindDesktop 游戏窗是否被压到桌面宿主之下（Z 序撞到桌面即看不见了）。
func isBehindDesktop(hwnd uintptr) bool {
	desktop := desktopHostWindow()
	if desktop == 0 {
		return false
	}
	if vis, _, _ := procIsWindowVisible.Call(desktop); vis == 0 {
		return false
	}
	return isTargetBehindDesktopInZOrder(hwnd, desktop, prevWindowOf)
}

// gameShouldShowFrame 汇总全部信号，判定游戏此刻是否应该带着框出现在屏幕上。
// 注意：backgroundWindowState 只取 wallBackgroundMu 短锁，绝不碰
// wallBackgroundOpMu（那把锁可能被墙线程的跨进程调用长期占住）。
func gameShouldShowFrame(gameHwnd uintptr) bool {
	if isGameParkedForDrag(gameHwnd) {
		return true
	}
	visible := false
	if vis, _, _ := procIsWindowVisible.Call(gameHwnd); vis != 0 {
		visible = true
	}
	_, backgrounded := backgroundWindowState(gameHwnd)
	return shouldShowFrameState(
		frameAlive(gameHwnd),
		visible,
		isIconic(gameHwnd),
		backgrounded,
		isGameAlphaZero(gameHwnd),
		isWindowCloaked(gameHwnd),
		isBehindDesktop(gameHwnd),
	)
}

// frameZone 命中区域（框本地坐标）。
type frameZone int

const (
	zoneNone frameZone = iota
	zoneMin
	zoneMax
	zoneClose
	zonePin   // 置主按钮 ★（在最小化左边，仅主位显示实心星）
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
	// 标题条横贯顶部（右侧 置主 / 最小化 / 最大化 / 关闭 按钮除外）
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
		if x >= rightEdge-4*frameBtnPx && x < rightEdge-3*frameBtnPx {
			return zonePin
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
	// 框自己都不可见（被 syncFrameWindow 隐藏）时绝不能反向把游戏摆过来。
	if vis, _, _ := procIsWindowVisible.Call(f.frameHwnd); vis == 0 {
		return
	}
	if isIconic(f.gameHwnd) {
		return
	}
	// 游戏不该被看见（后台墙/透明/cloak）时顺势藏框，不摆游戏。
	if !frameDragging && !gameShouldShowFrame(f.gameHwnd) {
		procShowWindow.Call(f.frameHwnd, swHide)
		return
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
		// 游戏不该被看见时不绘制任何东西（避免留下"幽灵框"）
		if f != nil && !frameDragging && !gameShouldShowFrame(f.gameHwnd) {
			procShowWindow.Call(hwnd, swHide)
			var ps0 paintStruct
			hdc0, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps0)))
			if hdc0 != 0 {
				procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps0)))
			}
			return 0
		}
		if f != nil {
			paintFrame(hwnd, f)
		}
		return 0
	case wmFrameNCHitTest:
		// 标题条/边框报成 HTCAPTION / HT*，系统原生移动/缩放循环接管——
		// 跟手且无视游戏抢光标（模态循环自己捕获鼠标）。控制按钮落 HTCLIENT，
		// 走下面的 WM_LBUTTONDOWN。
		framesMu.RLock()
		f0 := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f0 == nil {
			break
		}
		// 游戏不该被看见时框穿透：命中直接落到下层（通常是桌面）
		if !frameDragging && !gameShouldShowFrame(f0.gameHwnd) {
			procShowWindow.Call(hwnd, swHide)
			return htFrameTransparent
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
		if lparam != 0 {
			// 带 SWP_HIDEWINDOW 的提议由 syncFrameWindow 发起，这里别再折腾
			if wp := (*frameWindowPos)(unsafe.Pointer(lparam)); wp != nil && wp.flags&swpHideWindow != 0 {
				return 0
			}
		}
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f != nil {
			// 框不可见或游戏不该被看见：直接隐掉，不摆游戏
			if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
				return 0
			}
			if frameDragging {
				if r, ok := getWindowRect(hwnd); ok {
					w, hh := r.right-r.left, r.bottom-r.top
					if w != f.lastW || hh != f.lastH {
						f.dragResized = true
						f.lastW, f.lastH = w, hh
						f.lastLeft, f.lastTop = r.left, r.top
						procInvalidateRectFrame.Call(hwnd, 0, 0)
					} else if r.left != f.lastLeft || r.top != f.lastTop {
						f.dragMoved = true
						f.lastLeft, f.lastTop = r.left, r.top
					}
				}
				return 0
			}
			if !gameShouldShowFrame(f.gameHwnd) {
				procShowWindow.Call(hwnd, swHide)
				return 0
			}
			if r, ok := getWindowRect(hwnd); ok {
				w, hh := r.right-r.left, r.bottom-r.top
				f.lastLeft, f.lastTop = r.left, r.top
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
		if f != nil {
			f.maximized = false
			f.dragMoved = false
			f.dragResized = false
			freeFrameSnapshots(f)
			if r, ok := getWindowRect(hwnd); ok {
				fw, fh := r.right-r.left, r.bottom-r.top
				f.lastLeft, f.lastTop, f.lastW, f.lastH = r.left, r.top, fw, fh
				f.frozenBmp, f.frozenW, f.frozenH = captureScreenRegionBitmap(r.left, r.top, fw, fh, 0)
				gr := gameRectFromFrame(r)
				if orig, okG := getWindowRect(f.gameHwnd); okG {
					gr = orig
				}
				gw, gh := gr.right-gr.left, gr.bottom-gr.top
				f.gameSnapBmp, f.gameSnapW, f.gameSnapH = captureScreenRegionBitmap(gr.left, gr.top, gw, gh, 480)
				_, _, _ = procSetWindowRgn.Call(hwnd, 0, 1)
				procInvalidateRectFrame.Call(hwnd, 0, 0)
				dockProcUpdateWindow.Call(hwnd)
				if frameAlive(f.gameHwnd) && !isIconic(f.gameHwnd) {
					if _, bg := backgroundWindowState(f.gameHwnd); !bg {
						parkGameOffscreen(f.gameHwnd, gr)
					}
				}
			}
		}
	case wmFrameExitSizeMove:
		frameDragging = false
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f != nil {
			if r, ok := getWindowRect(hwnd); ok {
				w, hh := r.right-r.left, r.bottom-r.top
				f.lastLeft, f.lastTop, f.lastW, f.lastH = r.left, r.top, w, hh
				gr := gameRectFromFrame(r)
				gw, gh := gr.right-gr.left, gr.bottom-gr.top
				if frameAlive(f.gameHwnd) && gw > 0 && gh > 0 {
					unparkGameToRect(f.gameHwnd, gr.left, gr.top, gw, gh)
					procSetWindowPos.Call(f.gameHwnd, hwnd, 0, 0, 0, 0,
						swpNoMove|swpNoSize|swpNoActivate|swpNoSendChanging|swpAsyncWindowPos)
				} else {
					restoreParkedGameIfAny(f.gameHwnd)
				}
				if f.dragResized {
					time.Sleep(30 * time.Millisecond)
				} else if f.dragMoved {
					time.Sleep(15 * time.Millisecond)
				}
				applyFrameRegion(hwnd, w, hh)
			} else {
				restoreParkedGameIfAny(f.gameHwnd)
			}
			f.dragMoved = false
			f.dragResized = false
			freeFrameSnapshots(f)
			procInvalidateRectFrame.Call(hwnd, 0, 1)
		}
	case wmFrameMouseMove:
		framesMu.RLock()
		f := framesByFrame[hwnd]
		framesMu.RUnlock()
		if f == nil {
			break
		}
		if !frameDragging && !gameShouldShowFrame(f.gameHwnd) {
			procShowWindow.Call(hwnd, swHide)
			return 0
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
			if z == zoneMin || z == zoneMax || z == zoneClose || z == zonePin {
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
		case zonePin:
			// ★：把这一格请求为主位。真正的换位（移窗口、改高亮、调 Z 序）
			// 由业务层的控制器做，这里只把意图送出去；没有回调就当没这一下。
			if hook := getFrameHooks().OnPinPrimary; hook != nil {
				go hook(f.pid)
			}
		case zoneMin:
			procShowWindow.Call(f.frameHwnd, swHide)
			procShowWindow.Call(f.gameHwnd, swMinimize)
		case zoneMax:
			toggleFrameMaximize(f)
		case zoneClose:
			// ✕：先在框窗线程内立即销毁框窗（绝不走 forceWindowedStyle /
			// UnwrapCell），再通知业务层；无回调时兜底给游戏发 WM_CLOSE。
			pid, game := f.pid, f.gameHwnd
			hook := getFrameHooks().OnClose
			destroyFrameWindow(f)
			if hook != nil {
				go hook(pid)
			} else {
				go func() { procPostMessageW.Call(game, wmClose, 0, 0) }()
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
	if frameDragging && !f.dragResized && f.frozenBmp != 0 && f.frozenW == w && f.frozenH == hh {
		blitBitmapFast(paintDC, full, f.frozenBmp, f.frozenW, f.frozenH)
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
		return
	}
	// 配色分两套：主位是暖琥珀金（标题条偏暖、边框与分隔线是金色），辅位沿用
	// 冷灰。用户一眼就能看出"哪一格是被钉住的主看板"，不用去看 ★ 的实心与否。
	barBrush, borderBrush, accentBrush := frameBarBrush, frameBorderBrush, frameAccentBrush
	textColor := uintptr(frameTextColor)
	if f.isPrimary {
		barBrush, borderBrush, accentBrush = framePrimaryBarBrush, framePrimaryBorderBrush, framePrimaryAccentBrush
		textColor = uintptr(framePrimaryTextColor)
	}
	procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&full)), barBrush)
	// 标题条下沿一条细线（与应用主题一致）
	line := windowRect{left: 1, top: frameTitlePx - 2, right: w - 1, bottom: frameTitlePx}
	procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&line)), accentBrush)

	procSetBkMode.Call(paintDC, bkTransparent)
	procSetTextColor.Call(paintDC, textColor) // COLORREF 是 BGR
	procSelectObject.Call(paintDC, frameFont)
	rightEdge := w - frameBorderPx
	text, _ := syscall.UTF16PtrFromString(frameTitleText(f.label))
	rc := windowRect{left: frameBorderPx + 4, top: 0, right: rightEdge - 4*frameBtnPx - 4, bottom: frameTitlePx - 2}
	if rc.right > rc.left {
		procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(text)), ^uintptr(0), uintptr(unsafe.Pointer(&rc)), dtLabel)
	}

	// 置主按钮（最左一个）：主位实心金星 ★，辅位空心灰星 ☆。
	// ★/☆ 只在正文衬线字体里有，MDL2 图标字体没有这个字形，所以这一个
	// 按钮单独换字体画，其余三个照旧用图标字体。
	pinRc := windowRect{left: rightEdge - 4*frameBtnPx, top: 1, right: rightEdge - 3*frameBtnPx, bottom: frameTitlePx - 2}
	if f.hoverZone == zonePin {
		procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&pinRc)), frameBtnHoverBrush)
	}
	procSelectObject.Call(paintDC, frameStarFont)
	starColor := uintptr(frameStarAuxColor)
	if f.isPrimary {
		starColor = uintptr(frameStarPrimaryColor)
	}
	procSetTextColor.Call(paintDC, starColor)
	star, _ := syscall.UTF16PtrFromString(frameStarGlyph(f.isPrimary))
	procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(star)), ^uintptr(0), uintptr(unsafe.Pointer(&pinRc)), dtCross)

	// 控制按钮（Segoe MDL2 Assets：最小化 / 最大化或还原 / 关闭）
	procSelectObject.Call(paintDC, frameIconFont)
	procSetTextColor.Call(paintDC, textColor)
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
	// 拖拽缩放期间，将轻量游戏预览图贴入客户区
	if frameDragging && f.dragResized && f.gameSnapBmp != 0 {
		gameRc := windowRect{left: frameBorderPx, top: frameTitlePx, right: w - frameBorderPx, bottom: hh - frameBorderPx}
		blitBitmapFast(paintDC, gameRc, f.gameSnapBmp, f.gameSnapW, f.gameSnapH)
	}
	// 外框 1px 利落描边（主位金色、辅位冷灰）
	procFrameRect.Call(paintDC, uintptr(unsafe.Pointer(&full)), borderBrush)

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

// frameStarGlyph 置主按钮的星形：主位实心 ★，辅位空心 ☆。
// 用纯函数是为了能单测，也免得绘制与命中两处各写一遍。
func frameStarGlyph(primary bool) string {
	if primary {
		return "★"
	}
	return "☆"
}

// 框窗配色（COLORREF：0x00BBGGRR，注意与 RGB 的字节序相反）。
const (
	frameTextColor        = 0x00F2F4EF // RGB(242,244,239) 辅位标题文字：冷白
	framePrimaryTextColor = 0x00A0D6F0 // RGB(240,214,160) 主位标题文字：暖金
	frameStarPrimaryColor = 0x005AC8FF // RGB(255,200, 90) 主位实心星：亮金
	frameStarAuxColor     = 0x0098A0A8 // RGB(168,160,152) 辅位空心星：灰
)

var (
	frameBarBrush           uintptr
	frameAccentBrush        uintptr
	frameBorderBrush        uintptr
	frameBtnHoverBrush      uintptr
	frameCloseHoverBrush    uintptr
	framePrimaryBarBrush    uintptr // 主位标题条底色（暖深褐）
	framePrimaryBorderBrush uintptr // 主位边框（琥珀金）
	framePrimaryAccentBrush uintptr // 主位标题条下沿分隔线（亮金）
	frameFont               uintptr
	frameIconFont           uintptr
	frameStarFont           uintptr // 只给 ★/☆ 用的正文字体
	frameDPI                int32
	frameResMu              sync.Mutex
)

// ensureFramePaintRes 框线程上懒初始化绘制资源（按框窗 DPI 建字体）。
func ensureFramePaintRes(dpi int32) {
	frameResMu.Lock()
	defer frameResMu.Unlock()
	if frameFont != 0 && frameIconFont != 0 && frameStarFont != 0 && frameDPI == dpi {
		return
	}
	brushes := []*uintptr{
		&frameBarBrush, &frameAccentBrush, &frameBorderBrush,
		&frameBtnHoverBrush, &frameCloseHoverBrush,
		&framePrimaryBarBrush, &framePrimaryBorderBrush, &framePrimaryAccentBrush,
	}
	for _, br := range brushes {
		if *br != 0 {
			procDeleteObject.Call(*br)
		}
	}
	for _, fnt := range []*uintptr{&frameFont, &frameIconFont, &frameStarFont} {
		if *fnt != 0 {
			procDeleteObject.Call(*fnt)
		}
	}
	frameBarBrush, _, _ = procCreateSolidBr.Call(0x001F1B1B)        // RGB(27,27,31)
	frameAccentBrush, _, _ = procCreateSolidBr.Call(0x007CB4D8)     // RGB(216,180,124)
	frameBorderBrush, _, _ = procCreateSolidBr.Call(0x00483E3E)     // #3E3E48
	frameBtnHoverBrush, _, _ = procCreateSolidBr.Call(0x003C3232)   // #32323C
	frameCloseHoverBrush, _, _ = procCreateSolidBr.Call(0x001C2BC4) // RGB(196,43,28)
	// 主位：暖深褐标题条 + 琥珀金边框/分隔线，和辅位的冷灰拉开距离
	framePrimaryBarBrush, _, _ = procCreateSolidBr.Call(0x00142026)    // RGB(38,32,20)
	framePrimaryBorderBrush, _, _ = procCreateSolidBr.Call(0x004A86AA) // RGB(170,134,74)
	framePrimaryAccentBrush, _, _ = procCreateSolidBr.Call(0x0064D4FF) // RGB(255,212,100)
	frameFont = makeGlyphFont("Microsoft YaHei UI", 14, int(dpi))
	frameIconFont = makeGlyphFont("Segoe MDL2 Assets", 11, int(dpi))
	frameStarFont = makeGlyphFont("Microsoft YaHei UI", 13, int(dpi))
	frameDPI = dpi
}
