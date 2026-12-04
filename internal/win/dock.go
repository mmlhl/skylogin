package win

// 多聚合容器窗口（监控墙整箱拖动 & 跨屏移动 & Snapshot-and-Seal 无残影拖拽）。
//
// 与 frame.go 的单窗容器不同，这里的「容器」是一个 SkyLoginDockWnd 顶层窗，
// 里面装着若干个游戏窗。容器外观：
//   · 顶部 34px 容器标题栏：「容器名 · N 窗」+ 最小化 / 最大化 / 关闭按钮；
//   · 四周 6px 可拖拽 8 方向缩放外框（WM_NCHITTEST 报 HT*）；
//   · 每个子窗格上方 24px 细标题条：「#序号 · 账号名」+ ★/☆ 置主 + × 关单窗。
//
// 几何与挖孔铁律：
//   · c.gameLocalRc 是游戏客户区（被 syncDockRegion 精准挖孔，点击直达画面）；
//   · c.barLocalRc  是正上方 24px 细标题条（永远不被挖孔，始终清晰可见）。
//
// Snapshot-and-Seal（拖动 / 缩放 / 切主位零卡顿零残影）：
//   · 开始拖动或缩放（WM_ENTERSIZEMOVE）时，先抓取各游戏窗当前静态截图，
//     封实容器 Region 并立即重绘，然后把真实游戏窗临时设为 alpha=0；
//   · 拖动/缩放期间 0 次跨进程 SetWindowPos，容器 144Hz 跟手移动并实时缩放静态图；
//   · 松手（WM_EXITSIZEMOVE）时一次性移位全部游戏窗、对齐 Z 序、恢复透明度、
//     再重新挖孔交接回真实窗口。

import (
	"fmt"
	"sort"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// —— 容器几何常量（单位：物理像素）——
const (
	dockPad            = 8  // 容器内容区内边距
	dockCellTitle      = 24 // 子窗格细标题条高度
	dockCellBtn        = 22 // 子窗格按钮（★/×）宽度
	monitorPrimaryFlag = 1  // MONITORINFOF_PRIMARY
)

var (
	dockProcSetForeground   = user32dll.NewProc("SetForegroundWindow")
	procEnumDisplayMonitors = user32dll.NewProc("EnumDisplayMonitors")
)

// dockCell 容器里的一个子窗格：一个存活的游戏窗。
type dockCell struct {
	pid         uint32
	hwnd        uintptr
	key         string // 容器配置里的 accountKey（求解矩形按它对号）
	label       string
	isPrimary   bool
	gameLocalRc windowRect // 游戏客户区相对容器左上角（被挖孔）
	barLocalRc  windowRect // 24px 细标题条相对容器左上角（不被挖孔）

	// 快照态单格预览（仅在拖拽缩放时绘制，maxW=480 轻量预缩放）
	snapBmp      uintptr
	snapW, snapH int32
}

// dockContainer 一个聚合容器。
type dockContainer struct {
	id            string
	name          string
	frameHwnd     uintptr
	cells         []*dockCell
	lastW, lastH  int32
	lastLeft      int32 // 上一次已知屏幕左上角
	lastTop       int32
	dsl           string
	tpl           string
	primaryKeys   []string
	primaryAspect string
	auxAspect     string
	maximized     bool
	restoreRect   windowRect

	// Snapshot-and-Seal 拖拽会话状态（只在框窗线程读写）
	inSizeMove  bool
	dragMoved   bool
	dragResized bool
	frozenBmp   uintptr // 1:1 整箱冻结画面，纯平移拖动时 0 重绘
	frozenW     int32
	frozenH     int32
}

var (
	docksMu       sync.RWMutex
	docksByID     = map[string]*dockContainer{}  // 容器 id → 容器
	docksByFrame  = map[uintptr]*dockContainer{} // 容器 hwnd → 容器
	docksByGame   = map[uintptr]*dockCell{}      // 游戏窗 hwnd → 子窗格
	dockPinMu     sync.RWMutex
	dockPin       func(uint32) // 单格 ★ 的自定义回调（nil 时默认 TriggerPinPrimary）
	dockVisTicker sync.Once    // 显隐巡检 goroutine 只起一次
	dockClassUp   sync.Once    // 窗口类只注册一次
)

// —— 多显示器查询 ——

var (
	dockEnumCallMu  sync.Mutex // 串行化对 MonitorWorkAreas 的调用，防止多协程互窜
	dockEnumAreasMu sync.Mutex // 仅保护 dockEnumAreas 切片读写，避免与 EnumDisplayMonitors 重入死锁
	dockEnumAreas   []dockMonArea
)

type dockMonArea struct {
	rc      windowRect
	primary bool
}

// dockEnumCallback EnumDisplayMonitors 的回调：记录每个显示器的工作区。
var dockEnumCallback = syscall.NewCallback(func(hmon, _hdc, lprect, _lparam uintptr) uintptr {
	if hmon == 0 || lprect == 0 {
		return 1
	}
	var mi monitorInfo
	mi.cbSize = uint32(unsafe.Sizeof(mi))
	if ret, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); ret == 0 {
		return 1
	}
	if mi.rcWork.right <= mi.rcWork.left || mi.rcWork.bottom <= mi.rcWork.top {
		return 1
	}
	dockEnumAreasMu.Lock()
	dockEnumAreas = append(dockEnumAreas, dockMonArea{rc: mi.rcWork, primary: mi.dwFlags&monitorPrimaryFlag != 0})
	dockEnumAreasMu.Unlock()
	return 1
})

// MonitorWorkAreas 枚举全部显示器工作区（物理像素）。
// 主屏放下标 0，其余副屏按 Left 升序。枚举失败兜底返回主屏工作区。
func MonitorWorkAreas() []ComposeRect {
	g, ok := enterPhysicalPixels()
	if ok {
		defer g.restore()
	}
	dockEnumCallMu.Lock()
	defer dockEnumCallMu.Unlock()

	dockEnumAreasMu.Lock()
	dockEnumAreas = nil
	dockEnumAreasMu.Unlock()

	_, _, _ = procEnumDisplayMonitors.Call(0, 0, dockEnumCallback, 0)

	dockEnumAreasMu.Lock()
	areas := dockEnumAreas
	dockEnumAreas = nil
	dockEnumAreasMu.Unlock()

	if len(areas) == 0 {
		wa := primaryWorkArea()
		return []ComposeRect{{X: int(wa.left), Y: int(wa.top), W: int(wa.right - wa.left), H: int(wa.bottom - wa.top)}}
	}
	sort.SliceStable(areas, func(i, j int) bool {
		if areas[i].primary != areas[j].primary {
			return areas[i].primary
		}
		if areas[i].primary {
			return false
		}
		return areas[i].rc.left < areas[j].rc.left
	})
	out := make([]ComposeRect, 0, len(areas))
	for _, a := range areas {
		out = append(out, ComposeRect{
			X: int(a.rc.left), Y: int(a.rc.top),
			W: int(a.rc.right - a.rc.left), H: int(a.rc.bottom - a.rc.top),
		})
	}
	return out
}

// —— 几何纯函数（单测覆盖）——

// dockCellLocalRects 由游戏客户区（容器本地坐标）推算「游戏挖孔区」与「正上方 24px 细标题条」。
func dockCellLocalRects(gameLeft, gameTop, gameW, gameH int32) (gameRc, barRc windowRect) {
	gameRc = windowRect{left: gameLeft, top: gameTop, right: gameLeft + gameW, bottom: gameTop + gameH}
	barRc = windowRect{left: gameLeft, top: gameTop - dockCellTitle, right: gameLeft + gameW, bottom: gameTop}
	return gameRc, barRc
}

// dockPanDelta 计算容器从 old 移动到 cur 的位移增量（尺寸变了返回 0,0）。
func dockPanDelta(old, cur windowRect) (int32, int32) {
	if old.right-old.left != cur.right-cur.left || old.bottom-old.top != cur.bottom-cur.top {
		return 0, 0
	}
	return cur.left - old.left, cur.top - old.top
}

// dockClampRect 尺寸不变，把容器位置夹回工作区内。
func dockClampRect(r, wa windowRect) windowRect {
	w, hh := r.right-r.left, r.bottom-r.top
	x, y := r.left, r.top
	if max := wa.right - w; x > max {
		x = max
	}
	if max := wa.bottom - hh; y > max {
		y = max
	}
	if x < wa.left {
		x = wa.left
	}
	if y < wa.top {
		y = wa.top
	}
	return windowRect{left: x, top: y, right: x + w, bottom: y + hh}
}

// computeDockHoleRegion 计算容器窗挖孔后的可见外壳（条带矩形列表）。
func computeDockHoleRegion(w, hh int32, holes []windowRect) []windowRect {
	if w <= 0 || hh <= 0 {
		return nil
	}
	if len(holes) == 0 {
		return []windowRect{{left: 0, top: 0, right: w, bottom: hh}}
	}
	ys := []int32{0, hh}
	for _, h := range holes {
		if h.top > 0 && h.top < hh {
			ys = append(ys, h.top)
		}
		if h.bottom > 0 && h.bottom < hh {
			ys = append(ys, h.bottom)
		}
	}
	sort.Slice(ys, func(i, j int) bool { return ys[i] < ys[j] })
	uniq := ys[:1]
	for _, y := range ys[1:] {
		if y != uniq[len(uniq)-1] {
			uniq = append(uniq, y)
		}
	}
	var out []windowRect
	for bi := 0; bi+1 < len(uniq); bi++ {
		top, bottom := uniq[bi], uniq[bi+1]
		if bottom <= top {
			continue
		}
		type seg struct{ l, r int32 }
		var segs []seg
		for _, h := range holes {
			if h.top >= bottom || h.bottom <= top {
				continue
			}
			l, r := h.left, h.right
			if l < 0 {
				l = 0
			}
			if r > w {
				r = w
			}
			if r > l {
				segs = append(segs, seg{l, r})
			}
		}
		sort.Slice(segs, func(i, j int) bool { return segs[i].l < segs[j].l })
		cur := int32(0)
		for _, s := range segs {
			if s.l > cur {
				out = append(out, windowRect{left: cur, top: top, right: s.l, bottom: bottom})
			}
			if s.r > cur {
				cur = s.r
			}
		}
		if cur < w {
			out = append(out, windowRect{left: cur, top: top, right: w, bottom: bottom})
		}
	}
	return out
}

// dockCellHit 判断容器本地坐标 (x,y) 落在哪个子窗格的细标题条交互区。
// 返回 cell 下标与区域；zone：0=非按钮(可激活) 1=★置主 2=×关单窗。
func dockCellHit(cells []*dockCell, x, y int32) (int, int) {
	for i, c := range cells {
		rc := c.barLocalRc
		if y < rc.top || y >= rc.bottom || x < rc.left || x >= rc.right {
			continue
		}
		if x >= rc.right-dockCellBtn {
			return i, 2 // ×
		}
		if x >= rc.right-2*dockCellBtn {
			return i, 1 // ★
		}
		return i, 0
	}
	return -1, 0
}

// dockTitleHit 判断容器标题栏 (y < frameTitlePx) 的按钮命中：
// 0=标题(拖动) 1=最小化 2=最大化 3=关闭。
func dockTitleHit(w, x, y int32) int {
	if y < 0 || y >= frameTitlePx || x < 0 || x >= w {
		return 0
	}
	rightEdge := w - frameBorderPx
	if x >= rightEdge-frameBtnPx {
		return 3 // 关闭
	}
	if x >= rightEdge-2*frameBtnPx {
		return 2 // 最大化
	}
	if x >= rightEdge-3*frameBtnPx {
		return 1 // 最小化
	}
	return 0
}

// dockCellVisible 单个子窗格此刻是否「看得见」（复用 frame.go 的 7 项状态判断）。
func dockCellVisible(c *dockCell) bool {
	if c == nil || c.hwnd == 0 {
		return false
	}
	return gameShouldShowFrame(c.hwnd)
}

// —— 对外 API ——

// ApplyDocks 按求解结果建立 / 重建全部聚合容器。
func ApplyDocks(docks []SolvedDock, cellsByKey map[string]ClientCell, onPin func(uint32)) {
	dockPinMu.Lock()
	dockPin = onPin
	dockPinMu.Unlock()
	startFrameThread()
	dockVisTicker.Do(func() {
		go func() {
			for {
				time.Sleep(400 * time.Millisecond)
				postFrameTask(syncAllDocksVisibility)
			}
		}()
	})
	runFrameTaskSync(2*time.Second, func() { rebuildAllDocks(docks, cellsByKey) })
}

// DropAllDocks 同步销毁全部容器（游戏窗不动，保持无边框小窗）。
func DropAllDocks() {
	runFrameTaskSync(2*time.Second, func() {
		docksMu.Lock()
		all := make([]*dockContainer, 0, len(docksByID))
		for _, d := range docksByID {
			all = append(all, d)
		}
		docksByID = map[string]*dockContainer{}
		docksMu.Unlock()
		for _, d := range all {
			destroyDockWindow(d)
		}
	})
}

// DropDockByPID 把含该 pid 的容器里的子窗格摘掉；容器空了就整个销毁。
func DropDockByPID(pid uint32) {
	postFrameTask(func() {
		docksMu.Lock()
		var empties []*dockContainer
		for _, d := range docksByID {
			kept := d.cells[:0]
			for _, c := range d.cells {
				if c.pid == pid {
					delete(docksByGame, c.hwnd)
					restoreParkedGameIfAny(c.hwnd)
					freeCellSnapshot(c)
					continue
				}
				kept = append(kept, c)
			}
			d.cells = kept
			if len(d.cells) == 0 {
				empties = append(empties, d)
			}
		}
		for _, d := range empties {
			delete(docksByID, d.id)
			if d.frameHwnd != 0 {
				delete(docksByFrame, d.frameHwnd)
			}
		}
		docksMu.Unlock()
		for _, d := range empties {
			destroyDockWindow(d)
		}
		docksMu.RLock()
		rest := make([]*dockContainer, 0, len(docksByID))
		for _, d := range docksByID {
			rest = append(rest, d)
		}
		docksMu.RUnlock()
		for _, d := range rest {
			relayoutDock(d)
		}
	})
}

// SetDockSlotPrimary 高亮容器内对应子窗格的 ★（主位实心金星）。
func SetDockSlotPrimary(pid uint32, primary bool) {
	if pid == 0 {
		return
	}
	postFrameTask(func() {
		docksMu.Lock()
		var dirty []*dockContainer
		for _, d := range docksByID {
			changed := false
			for _, c := range d.cells {
				if c.pid == pid && c.isPrimary != primary {
					c.isPrimary = primary
					changed = true
				}
			}
			if changed {
				dirty = append(dirty, d)
			}
		}
		docksMu.Unlock()
		for _, d := range dirty {
			if d.frameHwnd != 0 {
				procInvalidateRectFrame.Call(d.frameHwnd, 0, 0)
			}
		}
	})
}

// NotifyDockActivated 若 hwnd 属于某个容器内的游戏窗，返回其 pid 与 true。
func NotifyDockActivated(hwnd uintptr) (uint32, bool) {
	docksMu.RLock()
	defer docksMu.RUnlock()
	if c, ok := docksByGame[hwnd]; ok && c != nil {
		return c.pid, true
	}
	return 0, false
}

// BringDockWithGame 某个容器内游戏窗成为前台时，把整个容器壳与同箱游戏对齐到它的 Z 序：
// 容器紧贴在激活游戏窗正上方（确保细标题条始终露出），同容器其他游戏窗紧跟在后，不撕裂错位。
func BringDockWithGame(gameHwnd uintptr) {
	if gameHwnd == 0 {
		return
	}
	docksMu.RLock()
	var targetDock *dockContainer
	for _, d := range docksByID {
		for _, c := range d.cells {
			if c.hwnd == gameHwnd {
				targetDock = d
				break
			}
		}
		if targetDock != nil {
			break
		}
	}
	docksMu.RUnlock()
	if targetDock == nil || targetDock.frameHwnd == 0 || targetDock.inSizeMove {
		return
	}
	// 容器放进激活游戏窗正上方（anchor = prevWindowOf(gameHwnd)）
	prev := prevWindowOf(gameHwnd)
	if prev != targetDock.frameHwnd {
		_, _, _ = procSetWindowPos.Call(targetDock.frameHwnd, prev, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoActivate)
	}
	syncDockZOrder(targetDock, gameHwnd)
}

// SwapDockCells 就地互换容器内两个账号槽位（保留用户拖动过的容器位置与尺寸），
// 全程使用 Snapshot-and-Seal 静态截图过渡，切换完毕再无缝恢复真实游戏渲染。
func SwapDockCells(newPrimaryPID, newAuxPID uint32) bool {
	if newPrimaryPID == 0 || newAuxPID == 0 || newPrimaryPID == newAuxPID {
		return false
	}
	ok := false
	runFrameTaskSync(2*time.Second, func() {
		dA, iA := findDockCellByPID(newPrimaryPID)
		dB, iB := findDockCellByPID(newAuxPID)
		if dA == nil || dB == nil {
			return
		}
		cA := dA.cells[iA]
		cB := dB.cells[iB]

		if dA == dB {
			enterDockSnapshotMode(dA)
			// 交换本地位置矩形 + 主位状态
			cA.gameLocalRc, cB.gameLocalRc = cB.gameLocalRc, cA.gameLocalRc
			cA.barLocalRc, cB.barLocalRc = cB.barLocalRc, cA.barLocalRc
			cA.isPrimary, cB.isPrimary = true, false
			// 立即把交换后的静态快照画上容器，用户零延迟看到布局切换
			dA.dragResized = true
			procInvalidateRectFrame.Call(dA.frameHwnd, 0, 0)
			dockProcUpdateWindow.Call(dA.frameHwnd)

			if fr, okR := getWindowRect(dA.frameHwnd); okR {
				for _, c := range dA.cells {
					if !frameAlive(c.hwnd) {
						continue
					}
					gw := c.gameLocalRc.right - c.gameLocalRc.left
					gh := c.gameLocalRc.bottom - c.gameLocalRc.top
					if gw > 0 && gh > 0 {
						unparkGameToRect(c.hwnd, fr.left+c.gameLocalRc.left, fr.top+c.gameLocalRc.top, gw, gh)
					} else {
						restoreParkedGameIfAny(c.hwnd)
					}
				}
			} else {
				for _, c := range dA.cells {
					restoreParkedGameIfAny(c.hwnd)
				}
			}
			syncDockZOrder(dA, 0)
			time.Sleep(45 * time.Millisecond)
			syncDockRegion(dA)
			dA.inSizeMove, dA.dragMoved, dA.dragResized = false, false, false
			freeDockSnapshots(dA)
			procInvalidateRectFrame.Call(dA.frameHwnd, 0, 1)
			ok = true
			return
		}

		// 跨容器换位：各自进入快照态，互换两格槽位和本地矩形，再分别恢复
		enterDockSnapshotMode(dA)
		enterDockSnapshotMode(dB)

		cA.gameLocalRc, cB.gameLocalRc = cB.gameLocalRc, cA.gameLocalRc
		cA.barLocalRc, cB.barLocalRc = cB.barLocalRc, cA.barLocalRc
		cA.isPrimary, cB.isPrimary = true, false
		dA.cells[iA] = cB
		dB.cells[iB] = cA
		dA.dragResized = true
		dB.dragResized = true

		procInvalidateRectFrame.Call(dA.frameHwnd, 0, 0)
		dockProcUpdateWindow.Call(dA.frameHwnd)
		procInvalidateRectFrame.Call(dB.frameHwnd, 0, 0)
		dockProcUpdateWindow.Call(dB.frameHwnd)

		if frA, okA := getWindowRect(dA.frameHwnd); okA {
			for _, c := range dA.cells {
				gw := c.gameLocalRc.right - c.gameLocalRc.left
				gh := c.gameLocalRc.bottom - c.gameLocalRc.top
				if frameAlive(c.hwnd) && gw > 0 && gh > 0 {
					unparkGameToRect(c.hwnd, frA.left+c.gameLocalRc.left, frA.top+c.gameLocalRc.top, gw, gh)
				} else {
					restoreParkedGameIfAny(c.hwnd)
				}
			}
		} else {
			for _, c := range dA.cells {
				restoreParkedGameIfAny(c.hwnd)
			}
		}
		if frB, okB := getWindowRect(dB.frameHwnd); okB {
			for _, c := range dB.cells {
				gw := c.gameLocalRc.right - c.gameLocalRc.left
				gh := c.gameLocalRc.bottom - c.gameLocalRc.top
				if frameAlive(c.hwnd) && gw > 0 && gh > 0 {
					unparkGameToRect(c.hwnd, frB.left+c.gameLocalRc.left, frB.top+c.gameLocalRc.top, gw, gh)
				} else {
					restoreParkedGameIfAny(c.hwnd)
				}
			}
		} else {
			for _, c := range dB.cells {
				restoreParkedGameIfAny(c.hwnd)
			}
		}
		syncDockZOrder(dA, 0)
		syncDockZOrder(dB, 0)
		time.Sleep(45 * time.Millisecond)
		syncDockRegion(dA)
		syncDockRegion(dB)
		dA.inSizeMove, dA.dragMoved, dA.dragResized = false, false, false
		dB.inSizeMove, dB.dragMoved, dB.dragResized = false, false, false
		freeDockSnapshots(dA)
		freeDockSnapshots(dB)
		procInvalidateRectFrame.Call(dA.frameHwnd, 0, 1)
		procInvalidateRectFrame.Call(dB.frameHwnd, 0, 1)
		ok = true
	})
	return ok
}

func findDockCellByPID(pid uint32) (*dockContainer, int) {
	docksMu.RLock()
	defer docksMu.RUnlock()
	for _, d := range docksByID {
		for i, c := range d.cells {
			if c.pid == pid {
				return d, i
			}
		}
	}
	return nil, -1
}

func moveCellToDockRect(c *dockCell, dockLeft, dockTop int32) {
	if c == nil || !frameAlive(c.hwnd) {
		return
	}
	gw := c.gameLocalRc.right - c.gameLocalRc.left
	gh := c.gameLocalRc.bottom - c.gameLocalRc.top
	if gw > 0 && gh > 0 {
		moveWindowForce(c.hwnd, dockLeft+c.gameLocalRc.left, dockTop+c.gameLocalRc.top, gw, gh)
	}
}

// —— 建窗 / 销毁 / Z序（只能在框窗线程上调用）——

var dockWndProcCallback = syscall.NewCallback(dockWndProc)

func registerDockClass() {
	dockClassUp.Do(func() {
		hInst, _, _ := procGetModule.Call(0)
		cursor, _, _ := procLoadCursor.Call(0, idcArrow)
		cls, _ := syscall.UTF16PtrFromString("SkyLoginDockWnd")
		wc := wndClassEx{
			CbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
			Style:         0, // 禁止 CS_HREDRAW|CS_VREDRAW，纯平移拖动不触发 WM_PAINT
			LpfnWndProc:   dockWndProcCallback,
			HInstance:     hInst,
			HCursor:       cursor,
			LpszClassName: cls,
		}
		_, _, _ = procRegisterCls.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func rebuildAllDocks(docks []SolvedDock, cellsByKey map[string]ClientCell) {
	docksMu.Lock()
	old := make([]*dockContainer, 0, len(docksByID))
	for _, d := range docksByID {
		old = append(old, d)
	}
	docksByID = map[string]*dockContainer{}
	docksByFrame = map[uintptr]*dockContainer{}
	docksByGame = map[uintptr]*dockCell{}
	docksMu.Unlock()
	for _, d := range old {
		destroyDockWindow(d)
	}
	for _, sd := range docks {
		if len(sd.Windows) == 0 {
			continue
		}
		d := &dockContainer{
			id:            sd.Dock.ID,
			name:          sd.Dock.Name,
			dsl:           sd.Dock.ComposeDSL,
			tpl:           sd.Dock.TemplateID,
			primaryKeys:   sd.Dock.PrimaryKeys,
			primaryAspect: sd.Dock.PrimaryAspect,
			auxAspect:     sd.Dock.AuxAspect,
		}
		if d.name == "" {
			d.name = d.id
		}
		solvedBy := map[string]SolvedWindowRect{}
		for _, w := range sd.Windows {
			solvedBy[w.AccountKey] = w
		}
		for _, key := range sd.Dock.AccountKeys {
			cell, ok := cellsByKey[key]
			if !ok {
				continue
			}
			h := MainWindowOfPID(cell.PID)
			if h == 0 {
				continue
			}
			label := cell.Label
			if label == "" {
				label = key
			}
			wRect := solvedBy[key]
			d.cells = append(d.cells, &dockCell{
				pid:       cell.PID,
				hwnd:      h,
				key:       key,
				label:     label,
				isPrimary: wRect.IsPrimary,
			})
		}
		if len(d.cells) == 0 {
			continue
		}
		createDockWindow(d, sd, solvedBy)
	}
}

func createDockWindow(d *dockContainer, sd SolvedDock, solvedBy map[string]SolvedWindowRect) {
	registerDockClass()
	w := int32(sd.OuterRect.W)
	hh := int32(sd.OuterRect.H)
	if w <= 0 || hh <= 0 {
		return
	}
	x, y := int32(sd.OuterRect.X), int32(sd.OuterRect.Y)
	cls, _ := syscall.UTF16PtrFromString("SkyLoginDockWnd")
	hInst, _, _ := procGetModule.Call(0)
	hwnd, _, _ := procCreateWinEx.Call(
		wsExToolWindow,
		uintptr(unsafe.Pointer(cls)), 0,
		wsPopup,
		uintptr(x), uintptr(y), uintptr(w), uintptr(hh),
		0, 0, hInst, 0)
	if hwnd == 0 {
		return
	}
	d.frameHwnd = hwnd
	d.lastW, d.lastH = w, hh
	d.lastLeft, d.lastTop = x, y
	d.restoreRect = windowRect{left: x, top: y, right: x + w, bottom: y + hh}

	for _, c := range d.cells {
		wr, ok := solvedBy[c.key]
		if !ok {
			continue
		}
		// 确保剥掉系统标题栏，防止在挖孔区露出原生边框
		if hasNonClientFrame(c.hwnd) {
			forceFullscreenStyle(c.hwnd)
		}
		// 严格从求解结果计算容器本地坐标：gameLocalRc 挖孔，正上方 barLocalRc 留给细标题条
		c.gameLocalRc, c.barLocalRc = dockCellLocalRects(
			int32(wr.X)-x, int32(wr.Y)-y, int32(wr.W), int32(wr.H),
		)
		moveWindowForce(c.hwnd, int32(wr.X), int32(wr.Y), int32(wr.W), int32(wr.H))
	}

	docksMu.Lock()
	docksByID[d.id] = d
	docksByFrame[hwnd] = d
	for _, c := range d.cells {
		docksByGame[c.hwnd] = c
	}
	docksMu.Unlock()

	syncDockRegion(d)
	syncDockZOrder(d, 0)
	procShowWindow.Call(hwnd, swShowNA)
	procInvalidateRectFrame.Call(hwnd, 0, 1)
}

// syncDockZOrder 把容器内所有存活游戏窗排在 d.frameHwnd 正下方；
// 若指定了 leadGameHwnd（刚被点击激活的游戏窗），它排在第一紧挨容器，其余游戏窗接在其后。
func syncDockZOrder(d *dockContainer, leadGameHwnd uintptr) {
	if d == nil || d.frameHwnd == 0 {
		return
	}
	anchor := d.frameHwnd
	if leadGameHwnd != 0 && frameAlive(leadGameHwnd) {
		_, _, _ = procSetWindowPos.Call(leadGameHwnd, anchor, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoActivate|swpNoSendChanging|swpAsyncWindowPos)
		anchor = leadGameHwnd
	}
	for _, c := range d.cells {
		if c.hwnd == 0 || c.hwnd == leadGameHwnd || !frameAlive(c.hwnd) {
			continue
		}
		_, _, _ = procSetWindowPos.Call(c.hwnd, anchor, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoActivate|swpNoSendChanging|swpAsyncWindowPos)
		anchor = c.hwnd
	}
}

func destroyDockWindow(d *dockContainer) {
	if d == nil {
		return
	}
	// 销毁前兜底恢复停放在屏幕外的游戏并释放快照，绝不把游戏丢在 (-32000,-32000)
	for _, c := range d.cells {
		restoreParkedGameIfAny(c.hwnd)
	}
	freeDockSnapshots(d)
	docksMu.Lock()
	delete(docksByID, d.id)
	if d.frameHwnd != 0 {
		delete(docksByFrame, d.frameHwnd)
	}
	for _, c := range d.cells {
		delete(docksByGame, c.hwnd)
	}
	docksMu.Unlock()
	if d.frameHwnd != 0 {
		procDestroyWin.Call(d.frameHwnd)
		d.frameHwnd = 0
	}
}

// syncDockRegion 挖孔：严格只挖掉 c.gameLocalRc（保留 c.barLocalRc 24px 细标题条）。
func syncDockRegion(d *dockContainer) {
	if d == nil || d.frameHwnd == 0 {
		return
	}
	fr, ok := getWindowRect(d.frameHwnd)
	if !ok {
		return
	}
	w, hh := fr.right-fr.left, fr.bottom-fr.top
	if w <= 0 || hh <= 0 {
		return
	}
	rgn := createRectRgnI(0, 0, w, hh)
	docksMu.RLock()
	cells := append([]*dockCell(nil), d.cells...)
	docksMu.RUnlock()
	for _, c := range cells {
		if !frameAlive(c.hwnd) {
			continue
		}
		gr := c.gameLocalRc
		if gr.right <= gr.left || gr.bottom <= gr.top {
			continue
		}
		hole := createRectRgnI(gr.left, gr.top, gr.right, gr.bottom)
		_, _, _ = procCombineRgn.Call(rgn, rgn, hole, rgnDiff)
		_, _, _ = procDeleteObject.Call(hole)
	}
	_, _, _ = procSetWindowRgn.Call(d.frameHwnd, rgn, 1)
}

// computeDockLocalRects 纯内存重算容器内所有格子的本地坐标（不碰任何游戏 HWND）。
func computeDockLocalRects(d *dockContainer, w, hh int32) {
	if d == nil || w <= 0 || hh <= 0 {
		return
	}
	content := ComposeRect{
		X: dockPad,
		Y: frameTitlePx + dockPad,
		W: int(w) - dockPad*2,
		H: int(hh) - frameTitlePx - dockPad*2,
	}
	if content.W <= 0 || content.H <= 0 {
		return
	}
	accounts := make([]ComposeAccount, 0, len(d.cells))
	prim := make([]string, 0, len(d.cells))
	for _, c := range d.cells {
		accounts = append(accounts, ComposeAccount{AccountKey: c.key})
		if c.isPrimary {
			prim = append(prim, c.key)
		}
	}
	if len(prim) == 0 {
		prim = d.primaryKeys
	}
	wins, _ := SolveComposeLayout(SolveComposeOptions{
		DSL:           d.dsl,
		TemplateID:    d.tpl,
		Accounts:      accounts,
		PrimaryKeys:   prim,
		PrimaryAspect: d.primaryAspect,
		AuxAspect:     d.auxAspect,
		WorkArea:      content,
		FrameInsets:   &FrameInsets{Left: 2, Top: dockCellTitle, Right: 2, Bottom: 2},
	})
	byKey := make(map[string]SolvedWindowRect, len(wins))
	for _, wr := range wins {
		byKey[wr.AccountKey] = wr
	}
	for _, c := range d.cells {
		if wr, ok := byKey[c.key]; ok {
			c.gameLocalRc, c.barLocalRc = dockCellLocalRects(
				int32(wr.X), int32(wr.Y), int32(wr.W), int32(wr.H),
			)
		}
	}
}

// relayoutDock 容器尺寸变化或成员减少后的重排。只能框线程调用。
func relayoutDock(d *dockContainer) {
	if d == nil || d.frameHwnd == 0 {
		return
	}
	fr, ok := getWindowRect(d.frameHwnd)
	if !ok {
		return
	}
	alive := d.cells[:0]
	for _, c := range d.cells {
		if frameAlive(c.hwnd) {
			alive = append(alive, c)
		} else {
			docksMu.Lock()
			delete(docksByGame, c.hwnd)
			docksMu.Unlock()
			freeCellSnapshot(c)
		}
	}
	d.cells = alive
	if len(d.cells) == 0 {
		destroyDockWindow(d)
		return
	}
	w, hh := fr.right-fr.left, fr.bottom-fr.top
	computeDockLocalRects(d, w, hh)
	for _, c := range d.cells {
		moveCellToDockRect(c, fr.left, fr.top)
	}
	syncDockRegion(d)
	syncDockZOrder(d, 0)
	procInvalidateRectFrame.Call(d.frameHwnd, 0, 1)
}

// panDockCells 程序触发的整箱平移（非鼠标模态拖动）：只平移游戏屏幕坐标，不动本地相对坐标。
func panDockCells(d *dockContainer, dx, dy int32) {
	if dx == 0 && dy == 0 {
		return
	}
	docksMu.RLock()
	cells := append([]*dockCell(nil), d.cells...)
	docksMu.RUnlock()
	for _, c := range cells {
		if !frameAlive(c.hwnd) {
			continue
		}
		r, ok := getWindowRect(c.hwnd)
		if !ok {
			continue
		}
		_, _, _ = procSetWindowPos.Call(c.hwnd, 0,
			uintptr(r.left+dx), uintptr(r.top+dy), 0, 0,
			swpNoSize|swpNoZOrder|swpNoActivate|swpNoSendChanging)
	}
}

// —— Snapshot-and-Seal 核心逻辑（只在框窗线程调用）——

func freeCellSnapshot(c *dockCell) {
	if c != nil && c.snapBmp != 0 {
		deleteBitmap(c.snapBmp)
		c.snapBmp = 0
		c.snapW, c.snapH = 0, 0
	}
}

func freeDockSnapshots(d *dockContainer) {
	if d == nil {
		return
	}
	if d.frozenBmp != 0 {
		deleteBitmap(d.frozenBmp)
		d.frozenBmp = 0
		d.frozenW, d.frozenH = 0, 0
	}
	for _, c := range d.cells {
		freeCellSnapshot(c)
	}
}

func captureCellSnapshot(c *dockCell, dockLeft, dockTop int32) {
	freeCellSnapshot(c)
	if c == nil || !frameAlive(c.hwnd) || isIconic(c.hwnd) {
		return
	}
	vis, _, _ := procIsWindowVisible.Call(c.hwnd)
	if vis == 0 {
		return
	}
	gw := c.gameLocalRc.right - c.gameLocalRc.left
	gh := c.gameLocalRc.bottom - c.gameLocalRc.top
	if gw <= 0 || gh <= 0 {
		return
	}
	sx := dockLeft + c.gameLocalRc.left
	sy := dockTop + c.gameLocalRc.top
	if gr, ok := getWindowRect(c.hwnd); ok {
		sx, sy = gr.left, gr.top
		if gr.right-gr.left > 0 && gr.bottom-gr.top > 0 {
			gw, gh = gr.right-gr.left, gr.bottom-gr.top
		}
	}
	c.snapBmp, c.snapW, c.snapH = captureScreenRegionBitmap(sx, sy, gw, gh, 480)
}

func enterDockSnapshotMode(d *dockContainer) {
	if d == nil || d.frameHwnd == 0 || d.inSizeMove {
		return
	}
	fr, ok := getWindowRect(d.frameHwnd)
	if !ok {
		return
	}
	d.inSizeMove = true
	d.dragMoved = false
	d.dragResized = false

	// 1) 趁真实游戏画面还亮着，抓取整箱 1:1 冻结画面（平移 0 重绘）以及各格轻量缩略图（缩放时使用）
	freeDockSnapshots(d)
	fw, fh := fr.right-fr.left, fr.bottom-fr.top
	d.frozenBmp, d.frozenW, d.frozenH = captureScreenRegionBitmap(fr.left, fr.top, fw, fh, 0)
	for _, c := range d.cells {
		captureCellSnapshot(c, fr.left, fr.top)
	}

	// 2) 封实容器 Region 并立即同步绘制冻结快照，然后把所有游戏窗异步停放到 (-32000, -32000)
	_, _, _ = procSetWindowRgn.Call(d.frameHwnd, 0, 1)
	procInvalidateRectFrame.Call(d.frameHwnd, 0, 0)
	dockProcUpdateWindow.Call(d.frameHwnd)
	for _, c := range d.cells {
		if !frameAlive(c.hwnd) || isIconic(c.hwnd) {
			continue
		}
		if _, bg := backgroundWindowState(c.hwnd); bg {
			continue
		}
		orig := windowRect{
			left:   fr.left + c.gameLocalRc.left,
			top:    fr.top + c.gameLocalRc.top,
			right:  fr.left + c.gameLocalRc.right,
			bottom: fr.top + c.gameLocalRc.bottom,
		}
		if gr, ok := getWindowRect(c.hwnd); ok {
			orig = gr
		}
		parkGameOffscreen(c.hwnd, orig)
	}
}

func exitDockSnapshotMode(d *dockContainer) {
	if d == nil || d.frameHwnd == 0 || !d.inSizeMove {
		return
	}
	fr, ok := getWindowRect(d.frameHwnd)
	if ok {
		w, hh := fr.right-fr.left, fr.bottom-fr.top
		d.lastLeft, d.lastTop = fr.left, fr.top
		d.lastW, d.lastH = w, hh
		if d.dragResized {
			computeDockLocalRects(d, w, hh)
		}
		for _, c := range d.cells {
			if !frameAlive(c.hwnd) {
				restoreParkedGameIfAny(c.hwnd)
				continue
			}
			gw := c.gameLocalRc.right - c.gameLocalRc.left
			gh := c.gameLocalRc.bottom - c.gameLocalRc.top
			if gw > 0 && gh > 0 {
				unparkGameToRect(c.hwnd, fr.left+c.gameLocalRc.left, fr.top+c.gameLocalRc.top, gw, gh)
			} else {
				restoreParkedGameIfAny(c.hwnd)
			}
		}
	} else {
		for _, c := range d.cells {
			restoreParkedGameIfAny(c.hwnd)
		}
	}
	syncDockZOrder(d, 0)
	if d.dragResized {
		// 缩放后给 DirectX 交换链留 45ms 重建新尺寸画面，封实快照垫后零闪烁
		time.Sleep(45 * time.Millisecond)
	} else if d.dragMoved {
		time.Sleep(25 * time.Millisecond)
	}
	syncDockRegion(d)
	d.inSizeMove = false
	d.dragMoved = false
	d.dragResized = false
	freeDockSnapshots(d)
	procInvalidateRectFrame.Call(d.frameHwnd, 0, 1)
}

// syncAllDocksVisibility 显隐巡检：任一子窗真实可见 ⇔ 容器可见；
// 拖拽快照期间跳过，防止 alpha=0 误触隐藏。
func syncAllDocksVisibility() {
	docksMu.RLock()
	all := make([]*dockContainer, 0, len(docksByID))
	for _, d := range docksByID {
		all = append(all, d)
	}
	docksMu.RUnlock()
	for _, d := range all {
		if d.inSizeMove || d.frameHwnd == 0 {
			continue
		}
		anyVisible := false
		dead := true
		for _, c := range d.cells {
			if frameAlive(c.hwnd) {
				dead = false
			}
			if dockCellVisible(c) {
				anyVisible = true
				break
			}
		}
		if dead {
			destroyDockWindow(d)
			continue
		}
		vis, _, _ := procIsWindowVisible.Call(d.frameHwnd)
		if anyVisible && vis == 0 {
			syncDockRegion(d)
			syncDockZOrder(d, 0)
			procShowWindow.Call(d.frameHwnd, swShowNA)
			procInvalidateRectFrame.Call(d.frameHwnd, 0, 1)
		} else if !anyVisible && vis != 0 {
			procShowWindow.Call(d.frameHwnd, swHide)
		}
	}
}

// —— 容器窗过程：绘制 + 命中 + 快照拖拽 / 缩放 ——

const (
	dockZoneNone = 0
	dockZoneMin  = 1
	dockZoneMax  = 2
	dockZoneCls  = 3
)

func dockWndProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	switch msg {
	case wmFrameEraseBkgnd:
		return 1
	case wmFramePaint:
		docksMu.RLock()
		d := docksByFrame[hwnd]
		docksMu.RUnlock()
		if d != nil {
			paintDock(hwnd, d)
		}
		return 0
	case wmFrameNCHitTest:
		docksMu.RLock()
		d := docksByFrame[hwnd]
		docksMu.RUnlock()
		if d == nil {
			break
		}
		r, ok := getWindowRect(hwnd)
		if !ok {
			return htFrameClient
		}
		xs, ys := int32(int16(lparam&0xffff)), int32(int16((lparam>>16)&0xffff))
		x, y := xs-r.left, ys-r.top
		w, hh := r.right-r.left, r.bottom-r.top
		if y < frameTitlePx {
			if dockTitleHit(w, x, y) == dockZoneNone {
				return htFrameCaption
			}
			return htFrameClient
		}
		if x < frameCornerPx && y >= hh-frameCornerPx {
			return htFrameBottomLeft
		}
		if x >= w-frameCornerPx && y >= hh-frameCornerPx {
			return htFrameBottomRight
		}
		if x < frameCornerPx && y < frameCornerPx {
			return htFrameTopLeft
		}
		if (x >= w-frameBorderPx && y < frameCornerPx) || (y < frameBorderPx && x >= w-frameCornerPx) {
			return htFrameTopRight
		}
		if y < frameBorderPx {
			return htFrameTop
		}
		if x < frameBorderPx {
			return htFrameLeft
		}
		if x >= w-frameBorderPx {
			return htFrameRight
		}
		if y >= hh-frameBorderPx {
			return htFrameBottom
		}
		return htFrameClient
	case wmFrameEnterSizeMove:
		docksMu.RLock()
		d := docksByFrame[hwnd]
		docksMu.RUnlock()
		if d != nil {
			enterDockSnapshotMode(d)
		}
		return 0
	case wmFramePosChanged:
		docksMu.RLock()
		d := docksByFrame[hwnd]
		docksMu.RUnlock()
		if d == nil {
			break
		}
		r, ok := getWindowRect(hwnd)
		if !ok {
			return 0
		}
		w, hh := r.right-r.left, r.bottom-r.top
		if d.inSizeMove {
			// 快照态下 0 跨进程 SetWindowPos：144Hz 跟手平移；缩放仅纯内存重算并重绘快照
			if w != d.lastW || hh != d.lastH {
				d.dragResized = true
				d.lastW, d.lastH = w, hh
				d.lastLeft, d.lastTop = r.left, r.top
				d.maximized = false
				computeDockLocalRects(d, w, hh)
				procInvalidateRectFrame.Call(hwnd, 0, 0)
			} else if r.left != d.lastLeft || r.top != d.lastTop {
				d.dragMoved = true
				d.lastLeft, d.lastTop = r.left, r.top
			}
			return 0
		}
		old := windowRect{left: d.lastLeft, top: d.lastTop,
			right: d.lastLeft + d.lastW, bottom: d.lastTop + d.lastH}
		if w != d.lastW || hh != d.lastH {
			d.lastW, d.lastH = w, hh
			d.lastLeft, d.lastTop = r.left, r.top
			d.maximized = false
			relayoutDock(d)
			return 0
		}
		dx, dy := dockPanDelta(old, r)
		if dx != 0 || dy != 0 {
			d.lastLeft, d.lastTop = r.left, r.top
			panDockCells(d, dx, dy)
		}
		return 0
	case wmFrameExitSizeMove:
		docksMu.RLock()
		d := docksByFrame[hwnd]
		docksMu.RUnlock()
		if d != nil {
			exitDockSnapshotMode(d)
		}
		return 0
	case wmFrameLButtonDown:
		docksMu.RLock()
		d := docksByFrame[hwnd]
		docksMu.RUnlock()
		if d == nil {
			return 0
		}
		x, y := int32(int16(lparam&0xffff)), int32(int16((lparam>>16)&0xffff))
		r, ok := getWindowRect(hwnd)
		if !ok {
			return 0
		}
		w := r.right - r.left
		switch dockTitleHit(w, x, y) {
		case dockZoneMin:
			// 最小化容器内全部游戏并隐藏容器（防止 400ms 巡检把容器弹回）
			for _, c := range d.cells {
				if frameAlive(c.hwnd) {
					procShowWindow.Call(c.hwnd, swMinimize)
				}
			}
			procShowWindow.Call(hwnd, swHide)
			return 0
		case dockZoneMax:
			toggleDockMaximize(d)
			return 0
		case dockZoneCls:
			closeDock(d)
			return 0
		}
		if ci, zone := dockCellHit(d.cells, x, y); ci >= 0 {
			c := d.cells[ci]
			if zone == 1 {
				onPinDockCell(c.pid)
			} else if zone == 2 {
				closeDockCell(d, c)
			} else if frameAlive(c.hwnd) {
				// 点击单格细标题条非按钮区：聚焦该游戏并整体带起容器 Z 序（不改坐标）
				dockProcSetForeground.Call(c.hwnd)
				syncDockZOrder(d, c.hwnd)
			}
			return 0
		}
		return 0
	case wmFrameMinMaxInfo:
		if lparam != 0 {
			mmi := (*minMaxInfo)(unsafe.Pointer(lparam))
			mmi.ptMinTrackSize = point{X: 480, Y: 300}
		}
		return 0
	case wmFrameDestroy:
		docksMu.Lock()
		d := docksByFrame[hwnd]
		delete(docksByFrame, hwnd)
		if d != nil {
			for _, c := range d.cells {
				restoreParkedGameIfAny(c.hwnd)
				delete(docksByGame, c.hwnd)
			}
			freeDockSnapshots(d)
			delete(docksByID, d.id)
		}
		docksMu.Unlock()
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wparam, lparam)
	return ret
}

func onPinDockCell(pid uint32) {
	dockPinMu.RLock()
	onPin := dockPin
	dockPinMu.RUnlock()
	if onPin != nil {
		go onPin(pid)
		return
	}
	go TriggerPinPrimary(pid)
}

func closeDockCell(d *dockContainer, c *dockCell) {
	hook := getFrameHooks().OnClose
	kept := d.cells[:0]
	for _, x := range d.cells {
		if x != c {
			kept = append(kept, x)
		}
	}
	d.cells = kept
	docksMu.Lock()
	delete(docksByGame, c.hwnd)
	docksMu.Unlock()
	restoreParkedGameIfAny(c.hwnd)
	freeCellSnapshot(c)
	if len(d.cells) == 0 {
		destroyDockWindow(d)
	} else {
		relayoutDock(d)
	}
	if hook != nil {
		go hook(c.pid)
	} else {
		go func() { procPostMessageW.Call(c.hwnd, wmClose, 0, 0) }()
	}
}

func closeDock(d *dockContainer) {
	hook := getFrameHooks().OnClose
	type job struct {
		pid  uint32
		hwnd uintptr
	}
	var jobs []job
	docksMu.RLock()
	for _, c := range d.cells {
		if frameAlive(c.hwnd) {
			jobs = append(jobs, job{c.pid, c.hwnd})
		}
	}
	docksMu.RUnlock()
	destroyDockWindow(d)
	for _, j := range jobs {
		if hook != nil {
			go hook(j.pid)
		} else {
			go func(h uintptr) { procPostMessageW.Call(h, wmClose, 0, 0) }(j.hwnd)
		}
	}
}

func toggleDockMaximize(d *dockContainer) {
	if d == nil || d.frameHwnd == 0 {
		return
	}
	var target windowRect
	if !d.maximized {
		if cur, ok := getWindowRect(d.frameHwnd); ok {
			d.restoreRect = cur
		}
		target = dockMonitorWorkArea(d.frameHwnd)
		d.maximized = true
	} else {
		d.maximized = false
		target = d.restoreRect
		if target.right <= target.left || target.bottom <= target.top {
			return
		}
	}
	w, hh := target.right-target.left, target.bottom-target.top
	d.lastW, d.lastH = w, hh
	d.lastLeft, d.lastTop = target.left, target.top
	_, _, _ = procSetWindowPos.Call(d.frameHwnd, 0,
		uintptr(target.left), uintptr(target.top), uintptr(w), uintptr(hh),
		swpNoZOrder|swpNoActivate)
	relayoutDock(d)
	procInvalidateRectFrame.Call(d.frameHwnd, 0, 1)
}

func dockMonitorWorkArea(hwnd uintptr) windowRect {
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

// paintDock 双缓冲绘制容器：底色 + 容器标题栏 + 快照替身(仅拖拽/缩放期间) + 子窗格细标题条 + 外框。
func paintDock(hwnd uintptr, d *dockContainer) {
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

	// —— 容器标题栏 ——
	line := windowRect{left: 1, top: frameTitlePx - 2, right: w - 1, bottom: frameTitlePx}
	procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&line)), frameAccentBrush)
	procSetBkMode.Call(paintDC, bkTransparent)
	procSetTextColor.Call(paintDC, uintptr(frameTextColor))
	procSelectObject.Call(paintDC, frameFont)
	alive := 0
	docksMu.RLock()
	for _, c := range d.cells {
		if frameAlive(c.hwnd) {
			alive++
		}
	}
	cells := append([]*dockCell(nil), d.cells...)
	docksMu.RUnlock()
	title, _ := syscall.UTF16PtrFromString(fmt.Sprintf("%s · %d 窗", d.name, alive))
	trc := windowRect{left: frameBorderPx + 4, top: 0, right: w - frameBorderPx - 3*frameBtnPx - 4, bottom: frameTitlePx - 2}
	if trc.right > trc.left {
		procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(title)), ^uintptr(0), uintptr(unsafe.Pointer(&trc)), dtLabel)
	}
	procSelectObject.Call(paintDC, frameIconFont)
	rightEdge := w - frameBorderPx
	btns := []struct {
		glyph string
		left  int32
		right int32
	}{
		{"\uE921", rightEdge - 3*frameBtnPx, rightEdge - 2*frameBtnPx},
		{"\uE922", rightEdge - 2*frameBtnPx, rightEdge - frameBtnPx},
		{"\uE8BB", rightEdge - frameBtnPx, rightEdge},
	}
	for _, b := range btns {
		brc := windowRect{left: b.left, top: 1, right: b.right, bottom: frameTitlePx - 2}
		g, _ := syscall.UTF16PtrFromString(b.glyph)
		procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(g)), ^uintptr(0), uintptr(unsafe.Pointer(&brc)), dtCross)
	}

	// —— 快照态：纯平移直接 1:1 贴出整箱冻结画面；缩放时按新格子拉伸轻量缩略图 ——
	if d.inSizeMove && !d.dragResized && d.frozenBmp != 0 && d.frozenW == w && d.frozenH == hh {
		blitBitmapFast(paintDC, full, d.frozenBmp, d.frozenW, d.frozenH)
		if memDC != 0 && memBmp != 0 {
			procBitBlt.Call(hdc, 0, 0, uintptr(w), uintptr(hh), paintDC, 0, 0, srcCopy)
			procSelectObject.Call(memDC, oldBmp)
			procDeleteObject.Call(memBmp)
			procDeleteDC.Call(memDC)
		} else if memDC != 0 {
			procDeleteDC.Call(memDC)
		}
		return
	}

	if d.inSizeMove {
		for _, c := range cells {
			gr := c.gameLocalRc
			gw, gh := gr.right-gr.left, gr.bottom-gr.top
			if gw <= 0 || gh <= 0 {
				continue
			}
			if c.snapBmp != 0 && c.snapW > 0 && c.snapH > 0 {
				blitBitmapFast(paintDC, gr, c.snapBmp, c.snapW, c.snapH)
			} else {
				procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&gr)), frameBarBrush)
			}
			procFrameRect.Call(paintDC, uintptr(unsafe.Pointer(&gr)), frameBorderBrush)
		}
	}

	// —— 子窗格细标题条（24px）：绘制在 c.barLocalRc（永不被挖孔） ——
	for i, c := range cells {
		bar := c.barLocalRc
		if bar.right <= bar.left || bar.bottom <= bar.top {
			continue
		}
		barBrush := frameBarBrush
		if c.isPrimary {
			barBrush = framePrimaryBarBrush
		}
		procFillRect.Call(paintDC, uintptr(unsafe.Pointer(&bar)), barBrush)
		procSelectObject.Call(paintDC, frameFont)
		procSetTextColor.Call(paintDC, uintptr(frameTextColor))
		label, _ := syscall.UTF16PtrFromString(fmt.Sprintf("#%d · %s", i+1, c.label))
		lrc := windowRect{left: bar.left + 4, top: bar.top, right: bar.right - 2*dockCellBtn - 4, bottom: bar.bottom}
		if lrc.right > lrc.left {
			procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(label)), ^uintptr(0), uintptr(unsafe.Pointer(&lrc)), dtLabel)
		}
		procSelectObject.Call(paintDC, frameStarFont)
		starColor := uintptr(frameStarAuxColor)
		if c.isPrimary {
			starColor = uintptr(frameStarPrimaryColor)
		}
		procSetTextColor.Call(paintDC, starColor)
		star, _ := syscall.UTF16PtrFromString(frameStarGlyph(c.isPrimary))
		src := windowRect{left: bar.right - 2*dockCellBtn, top: bar.top, right: bar.right - dockCellBtn, bottom: bar.bottom}
		procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(star)), ^uintptr(0), uintptr(unsafe.Pointer(&src)), dtCross)

		procSelectObject.Call(paintDC, frameIconFont)
		procSetTextColor.Call(paintDC, uintptr(frameTextColor))
		crc := windowRect{left: bar.right - dockCellBtn, top: bar.top, right: bar.right, bottom: bar.bottom}
		g, _ := syscall.UTF16PtrFromString("\uE8BB")
		procDrawTextW.Call(paintDC, uintptr(unsafe.Pointer(g)), ^uintptr(0), uintptr(unsafe.Pointer(&crc)), dtCross)
	}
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
