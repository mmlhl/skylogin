//go:build windows

package win

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

// DockWebViewOptions 启动单页 WebView2 游戏容器窗口的参数。
type DockWebViewOptions struct {
	DockID   string
	URL      string
	Title    string
	X, Y     int
	W, H     int
	DataRoot string
}

// DockHoleCSS 前端上报的单个槽位视口（相对容器窗口左上角，CSS 像素）。
type DockHoleCSS struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type dockSyncSlotPayload struct {
	PID     uint32  `json:"pid"`
	HWND    uint64  `json:"hwnd"`
	Primary bool    `json:"primary"`
	Visible bool    `json:"visible"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	W       float64 `json:"w"`
	H       float64 `json:"h"`
}

type dockSyncPayload struct {
	CssW  float64               `json:"cssW"`
	CssH  float64               `json:"cssH"`
	Slots []dockSyncSlotPayload `json:"slots"`
}

const (
	dockSubclassID uintptr = 0x444F434B // "DOCK"
	wmDestroyMsg   uintptr = 0x0002
	sizeMinimized  uintptr = 1

	dockSwShow              uintptr = 5
	dockSwShowNoActivate    uintptr = 4
	wmDockWindowPosChanging uintptr = 0x0046
	wmDockWindowPosChanged  uintptr = 0x0047
	gwHwndNext              uintptr = 2
	dockGwOwner             uintptr = 4
	dockRdwInvalidate       uintptr = 0x0001
	dockRdwAllChildren      uintptr = 0x0080
	dockRdwFrame            uintptr = 0x0400

	dockSwpAsyncMoveOnly uintptr = swpNoSize | swpNoZOrder | swpNoActivate | swpNoSendChanging | swpAsyncWindowPos
	dockSwpAsyncResize   uintptr = swpNoZOrder | swpNoActivate | swpNoSendChanging | swpAsyncWindowPos
	dockSwpAsyncZOnly    uintptr = swpNoMove | swpNoSize | swpNoActivate | swpNoSendChanging | swpAsyncWindowPos
)

var dockProcRedrawWindow = user32dll.NewProc("RedrawWindow")

// dockClientRect 读取容器客户区在屏幕物理像素坐标系下的矩形。
func dockClientRect(hwnd uintptr) (windowRect, bool) {
	var cr windowRect
	var origin point
	if r1, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr))); r1 != 0 && cr.right > cr.left && cr.bottom > cr.top {
		if r2, _, _ := procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&origin))); r2 != 0 {
			return windowRect{
				left:   origin.X,
				top:    origin.Y,
				right:  origin.X + cr.right,
				bottom: origin.Y + cr.bottom,
			}, true
		}
	}
	return getWindowRect(hwnd)
}

func dockSizeDriftExceeds(actual, target windowRect, tol int32) bool {
	return abs32((actual.right-actual.left)-(target.right-target.left)) > tol ||
		abs32((actual.bottom-actual.top)-(target.bottom-target.top)) > tol
}

// dockApplyWindowRect 按目标尺寸智能决定是否携带 SWP_NOSENDCHANGING：
// 仅小窗口（低于引擎 1024x720 下限）使用 SWP_NOSENDCHANGING 绕过引擎限制；
// 大主区走标准 SetWindowPos，确保游戏收到完整 WM_WINDOWPOSCHANGING / WM_SIZE 并正确重建高分交换链。
func dockApplyWindowRect(hwnd uintptr, target windowRect, skipSize bool) {
	gw := target.right - target.left
	gh := target.bottom - target.top
	if hwnd == 0 || gw <= 20 || gh <= 20 {
		return
	}
	flags := uintptr(swpNoZOrder | swpNoActivate | swpAsyncWindowPos)
	if skipSize {
		flags |= swpNoSize
	} else if int(gw) < EngineMinW || int(gh) < EngineMinH {
		flags |= swpNoSendChanging
	}
	_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(target.left), uintptr(target.top), uintptr(gw), uintptr(gh), flags)
}

// dockWakeWindowSurface 唤醒因启动期小窗缩放而暂停提交的 Vulkan/DWM 交换链表面：
// 通过 1px 微调回弹触发真实 WM_SIZE 投递，并辅以 RedrawWindow 刷新客户区。
func dockWakeWindowSurface(hwnd uintptr, target windowRect) {
	gw := target.right - target.left
	gh := target.bottom - target.top
	if hwnd == 0 || gw <= 24 || gh <= 24 || !frameAlive(hwnd) {
		return
	}
	if isIconic(hwnd) {
		return
	}
	nudge := target
	nudge.right = target.right - 1
	dockApplyWindowRect(hwnd, nudge, false)
	time.Sleep(16 * time.Millisecond)
	if !frameAlive(hwnd) {
		return
	}
	dockApplyWindowRect(hwnd, target, false)
	dockProcRedrawWindow.Call(hwnd, 0, 0, dockRdwInvalidate|dockRdwAllChildren|dockRdwFrame)
}

var (
	dockFindSmallMu       sync.Mutex
	dockFindSmallTarget   uint32
	dockFindSmallBestHWND uintptr
	dockFindSmallBestArea int64
	dockFindSmallEnumCb   = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var wpid uint32
		_, _, _ = procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&wpid)))
		if wpid != dockFindSmallTarget {
			return 1
		}
		if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
			return 1
		}
		ex, _, _ := procGetWindowLongW.Call(hwnd, uintptr(gwlExStyle))
		if ex&wsExToolWindow != 0 {
			return 1
		}
		r, ok := getWindowRect(hwnd)
		if !ok {
			return 1
		}
		w := int64(r.right - r.left)
		h := int64(r.bottom - r.top)
		if w < 60 || h < 40 {
			return 1
		}
		if area := w * h; area > dockFindSmallBestArea {
			dockFindSmallBestArea = area
			dockFindSmallBestHWND = hwnd
		}
		return 1
	})
)

// dockFindGameWindow 优先使用 MainWindowOfPID，若窗口被缩成极小副窗（高 <= 150px）则放宽至 60x40 回退查找。
func dockFindGameWindow(pid uint32) uintptr {
	if pid == 0 {
		return 0
	}
	if h := MainWindowOfPID(pid); h != 0 {
		return h
	}
	dockFindSmallMu.Lock()
	defer dockFindSmallMu.Unlock()
	dockFindSmallTarget = pid
	dockFindSmallBestHWND = 0
	dockFindSmallBestArea = 0
	_, _, _ = procEnumWindows.Call(dockFindSmallEnumCb, 0)
	return dockFindSmallBestHWND
}

// dockStopSkyProcess 在确认目标 PID 镜像基名为 sky.exe 后终止该进程，防止 PID 复用误杀。
func dockStopSkyProcess(pid uint32) {
	if pid == 0 {
		return
	}
	qh, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return
	}
	var buf [32768]uint16
	n := uint32(len(buf))
	err = windows.QueryFullProcessImageName(qh, 0, &buf[0], &n)
	_ = windows.CloseHandle(qh)
	if err != nil || n == 0 {
		return
	}
	img := windows.UTF16ToString(buf[:n])
	if !strings.EqualFold(filepath.Base(img), "sky.exe") {
		return
	}
	th, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return
	}
	defer windows.CloseHandle(th)
	_ = windows.TerminateProcess(th, 0)
}

// WindowAlive 判断指定窗口句柄当前是否仍然存活（O(1) IsWindow 检查）。
func WindowAlive(hwnd uintptr) bool {
	return frameAlive(hwnd)
}

// dockWindowRectUsable 判断窗口当前尺寸或最小化状态是否可视为有效游戏主窗。
// 最小化窗口或窄条小窗（如 57px 高侧边栏槽位）均应放行，仅过滤 0×0 或极小辅助窗。
func dockWindowRectUsable(w, h int32, iconic bool) bool {
	if iconic {
		return true
	}
	return w >= 16 && h >= 16
}

// WindowUsableForDock 判断窗口句柄是否是该 PID 当前存活且非工具类的游戏主窗口。
func WindowUsableForDock(hwnd uintptr, pid uint32) bool {
	if hwnd == 0 || !frameAlive(hwnd) {
		return false
	}
	if pid != 0 && wallWindowPID(hwnd) != pid {
		return false
	}
	ex, _, _ := procGetWindowLongW.Call(hwnd, uintptr(gwlExStyle))
	if ex&wsExToolWindow != 0 {
		return false
	}
	if isIconic(hwnd) {
		return true
	}
	if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
		return false
	}
	r, ok := getWindowRect(hwnd)
	if !ok {
		return false
	}
	return dockWindowRectUsable(r.right-r.left, r.bottom-r.top, false)
}

// computeDockHolesPhysical 把前端上报的 CSS 矩形精确换算为物理像素矩形，并钳制在容器窗口范围内。
// 返回的切片与入参一一对应，不能跳过：调用方按下标把物理矩形配回各个槽位，中间少一个，
// 后面的窗口就全配到别人的格子里（叠在一起 + 空一格）。退化成 20px 以内的矩形留空
// （宽高为 0），由调用方按不可见处理。
func computeDockHolesPhysical(winW, winH int32, cssW, cssH float64, holes []DockHoleCSS) []windowRect {
	if winW <= 0 || winH <= 0 || cssW <= 0 || cssH <= 0 || len(holes) == 0 {
		return nil
	}
	scaleX := float64(winW) / cssW
	scaleY := float64(winH) / cssH
	out := make([]windowRect, len(holes))
	for i, h := range holes {
		if h.W <= 0 || h.H <= 0 {
			continue
		}
		l := int32(math.Round(h.X * scaleX))
		t := int32(math.Round(h.Y * scaleY))
		r := int32(math.Round((h.X + h.W) * scaleX))
		b := int32(math.Round((h.Y + h.H) * scaleY))
		if l < 0 {
			l = 0
		}
		if t < 0 {
			t = 0
		}
		if r > winW {
			r = winW
		}
		if b > winH {
			b = winH
		}
		if r-l > 20 && b-t > 20 {
			out[i] = windowRect{left: l, top: t, right: r, bottom: b}
		}
	}
	return out
}

// computeDockSlotMoveAction 比对槽位前后屏幕矩形，决定是否需要挪窗及是否涉及尺寸变化。
// 仅位置变化时走 SWP_NOSIZE 异步平移，避免触发游戏引擎 Vulkan 交换链重建。
func computeDockSlotMoveAction(prev, next windowRect, hasPrev bool) (needMove bool, sizeChanged bool) {
	if hasPrev && prev == next {
		return false, false
	}
	if hasPrev && (prev.right-prev.left) == (next.right-next.left) && (prev.bottom-prev.top) == (next.bottom-next.top) {
		return true, false
	}
	return true, true
}

// buildDockZOrder 生成期望的容器组前序 Z 序：[leadGame(若可见), 其余可见游戏..., 容器底窗]。
func buildDockZOrder(containerHwnd uintptr, visibleGames []uintptr, leadGame uintptr) []uintptr {
	if containerHwnd == 0 {
		return nil
	}
	out := make([]uintptr, 0, len(visibleGames)+1)
	seen := make(map[uintptr]bool, len(visibleGames))
	if leadGame != 0 {
		for _, gh := range visibleGames {
			if gh == leadGame && !seen[gh] {
				out = append(out, gh)
				seen[gh] = true
				break
			}
		}
	}
	for _, gh := range visibleGames {
		if gh != 0 && !seen[gh] {
			out = append(out, gh)
			seen[gh] = true
		}
	}
	out = append(out, containerHwnd)
	return out
}

// collapsedSlotRect 将折叠侧边栏中的游戏窗口矩形安全钳制在实心容器底窗内部，
// 保持屏内渲染而不使用 -32000 离屏停放，由实心容器完全遮盖。
func collapsedSlotRect(winRect, curGameRect windowRect) windowRect {
	winW := winRect.right - winRect.left
	winH := winRect.bottom - winRect.top
	if winW <= 0 || winH <= 0 {
		return winRect
	}

	gw := curGameRect.right - curGameRect.left
	gh := curGameRect.bottom - curGameRect.top
	if gw <= 20 || gh <= 20 {
		gw = winW - 16
		gh = winH - 16
		if gw < 120 {
			gw = winW
		}
		if gh < 68 {
			gh = winH
		}
	}
	maxW := winW - 16
	maxH := winH - 16
	if maxW < 120 {
		maxW = winW
	}
	if maxH < 68 {
		maxH = winH
	}
	if gw > maxW {
		gw = maxW
	}
	if gh > maxH {
		gh = maxH
	}

	x, y := curGameRect.left, curGameRect.top
	if curGameRect.right <= curGameRect.left || curGameRect.bottom <= curGameRect.top ||
		x < winRect.left || y < winRect.top || x+gw > winRect.right || y+gh > winRect.bottom {
		x = winRect.left + (winW-gw)/2
		y = winRect.top + (winH-gh)/2
	}
	return windowRect{left: x, top: y, right: x + gw, bottom: y + gh}
}

// dockZOrderMatches 判断实际 GW_HWNDNEXT 采样链是否已与期望顺序一致。
func dockZOrderMatches(actualChain, expected []uintptr) bool {
	if len(expected) <= 1 || len(actualChain) < len(expected) {
		return false
	}
	for i := range expected {
		if actualChain[i] != expected[i] {
			return false
		}
	}
	return true
}

func safeDockDirName(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

type dockAttachedSlot struct {
	pid           uint32
	hwnd          uintptr
	localRc       windowRect // 相对容器左上角的物理像素矩形
	screenRc      windowRect // 上次下发的屏幕物理矩形（用于脏比对与防漂移回夹）
	visible       bool       // true=吸附在容器上方；false=折叠态藏在容器正下方
	stripped      bool       // 已检查并剥离非客户区标题栏
	taskbarHidden bool       // 已通过 ITaskbarList 隐藏任务栏按钮
}

// 容器窗口的最小尺寸（物理像素）
const (
	dockMinWinW = 480
	dockMinWinH = 320
)

// dockCloseAPITimeout 系统关闭容器时等登录器应答的上限。登录器活着时这一下几十毫秒
// （处理请求时会直接结束本进程）；等不到就按「登录器已经不在」处理。
const dockCloseAPITimeout = 3 * time.Second

type dockHostRuntime struct {
	mu                 sync.Mutex
	hwnd               uintptr
	wv                 webview2.WebView
	coverMode          bool
	swapAnimating      bool
	swapAnimSeq        uint64
	swapTracks         []dockSwapTrack
	minimized          bool
	minimizedAt        time.Time
	dragBusy           bool
	inInternalZSync    atomic.Bool
	bringFrontSeq      atomic.Uint64
	autoFocusSeq       atomic.Uint64
	slots              []dockAttachedSlot
	byHwnd             map[uintptr]int
	activeGame         uintptr
	lastFocusedPID     uint32
	lastFocusNotifyPID uint32
	lastFocusNotifyAt  time.Time
	rectVerifySeq      atomic.Uint64
	lastWinX           int32
	lastWinY           int32
	lastWinW           int32
	lastWinH           int32
	lastPayload        string
	previewCache       *dockPreviewCache
	thumbRenderBusy    atomic.Bool
	livePrevBusy       atomic.Bool
	lastLivePrevAt     atomic.Int64

	// dockID / closeAPI 建窗前写死、之后只读：系统关闭（WM_CLOSE）时要请登录器按
	// 「关容器连带关游戏」收尾，见 requestBackendClose。
	dockID   string
	closeAPI string
	// closeRequested 已经为关闭容器通知过登录器：此后再来的 WM_CLOSE 直接走默认处理。
	closeRequested atomic.Bool
}

var (
	activeDockHostMu sync.Mutex
	activeDockHost   *dockHostRuntime
)

// dockCloseEndpoint 从容器页地址推出登录器的「关闭容器」接口。
// 页面地址形如 http://127.0.0.1:63009/?mode=dock&dockId=…；推不出来返回空串。
func dockCloseEndpoint(pageURL string) string {
	u, err := url.Parse(pageURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/api/dock/close-container"}).String()
}

// dockCloseBody 「关闭容器并连带关游戏」的请求体。
func dockCloseBody(dockID string) string {
	return `{"dockId":` + strconv.Quote(dockID) + `,"stopGames":true}`
}

// requestBackendClose 系统关闭容器（任务栏「关闭窗口」/ 缩略图 ✕ / Alt+F4）时，请登录器
// 按「关容器连带关游戏」收尾——和页面 ✕ 同一条路。不能直接销毁窗口：游戏窗是独立的
// 顶层窗口，容器没了它们只会留在原地。
//
// 登录器处理这个请求时会直接结束本进程。走到后面说明本进程还活着：请求没送到（登录器
// 已经没了）或者登记已不在，补一条 WM_CLOSE 完成关闭（closeRequested 已置位，这次直接
// 走默认处理），不留一个关不掉的窗口。
func (rt *dockHostRuntime) requestBackendClose() {
	rt.mu.Lock()
	hwnd := rt.hwnd
	rt.mu.Unlock()
	if rt.closeAPI != "" {
		client := &http.Client{Timeout: dockCloseAPITimeout}
		if resp, err := client.Post(rt.closeAPI, "application/json", strings.NewReader(dockCloseBody(rt.dockID))); err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
			resp.Body.Close()
		}
	}
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

func rectDriftExceeds(actual, target windowRect, tol int32) bool {
	return abs32(actual.left-target.left) > tol ||
		abs32(actual.top-target.top) > tol ||
		abs32((actual.right-actual.left)-(target.right-target.left)) > tol ||
		abs32((actual.bottom-actual.top)-(target.bottom-target.top)) > tol
}

func isTopmostWindow(h uintptr) bool {
	if h == 0 {
		return false
	}
	ex, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	return ex&wsExTopmost != 0
}

func nonTopmostInsertAnchor(containerHwnd uintptr) uintptr {
	cur := prevWindowOf(containerHwnd)
	for steps := 0; cur != 0 && steps < 64; steps++ {
		if !isTopmostWindow(cur) {
			return cur
		}
		cur = prevWindowOf(cur)
	}
	return 0 // HWND_TOP
}

// coverAnchor 算盖住模式下容器底窗该插到哪个窗口后面，返回 0 = HWND_TOP。
//
// above 是从容器往上（紧挨着的那个打头）的窗口句柄序列，inGroup 是本组可见
// 游戏窗。容器平时垫在游戏窗下面（WM_WINDOWPOSCHANGING 会把它按回最后一个
// 游戏窗后面），所以要把容器提到「最高的那个本组游戏窗」上面；再往上是置顶
// 窗就跳过——非置顶窗插到置顶窗后面会被系统提成置顶。容器上面没有本组游戏窗
// （已经盖在上面）时 need=false。
func coverAnchor(above []uintptr, inGroup map[uintptr]bool, topmost func(uintptr) bool) (anchor uintptr, need bool) {
	last := -1
	for i, h := range above {
		if inGroup[h] {
			last = i
		}
	}
	if last < 0 {
		return 0, false
	}
	for i := last + 1; i < len(above); i++ {
		if !topmost(above[i]) {
			return above[i], true
		}
	}
	return 0, true
}

// coverInsertAnchor 现场从容器往上数窗口，见 coverAnchor。
func (rt *dockHostRuntime) coverInsertAnchor() (uintptr, bool) {
	rt.mu.Lock()
	hwnd := rt.hwnd
	vis, _ := rt.visibleAndCollapsedListsLocked()
	rt.mu.Unlock()
	if hwnd == 0 || len(vis) == 0 {
		return 0, false
	}
	inGroup := make(map[uintptr]bool, len(vis))
	for _, gh := range vis {
		inGroup[gh] = true
	}
	above := make([]uintptr, 0, 64)
	for cur := prevWindowOf(hwnd); cur != 0 && len(above) < 64; cur = prevWindowOf(cur) {
		above = append(above, cur)
	}
	return coverAnchor(above, inGroup, isTopmostWindow)
}

func visibleNextWindow(h uintptr) uintptr {
	cur := h
	for steps := 0; steps < 64; steps++ {
		nxt, _, _ := procGetWindow.Call(cur, gwHwndNext)
		if nxt == 0 {
			return 0
		}
		if vis, _, _ := procIsWindowVisible.Call(nxt); vis != 0 {
			return nxt
		}
		cur = nxt
	}
	return 0
}

func (rt *dockHostRuntime) visibleAndCollapsedListsLocked() (visible, collapsed []uintptr) {
	visible = make([]uintptr, 0, len(rt.slots))
	collapsed = make([]uintptr, 0, len(rt.slots))
	for _, sl := range rt.slots {
		if sl.hwnd == 0 || !frameAlive(sl.hwnd) {
			continue
		}
		if sl.visible {
			visible = append(visible, sl.hwnd)
		} else {
			collapsed = append(collapsed, sl.hwnd)
		}
	}
	return visible, collapsed
}

func isGroupFrontmost(containerHwnd uintptr, visibleGames []uintptr) bool {
	if len(visibleGames) == 0 {
		return false
	}
	inVis := make(map[uintptr]bool, len(visibleGames)+1)
	for _, gh := range visibleGames {
		inVis[gh] = true
	}
	inVis[containerHwnd] = true

	// 从最上层可见游戏窗往上追溯，若其上方没有其它非置顶可见窗口，则整组已在最前。
	top := visibleGames[0]
	for _, gh := range visibleGames {
		// 找整组最靠前的窗口作为参考点
		cur := prevWindowOf(gh)
		foundAbove := false
		for steps := 0; cur != 0 && steps < 32; steps++ {
			if inVis[cur] {
				foundAbove = true
				break
			}
			cur = prevWindowOf(cur)
		}
		if !foundAbove {
			top = gh
			break
		}
	}
	cur := prevWindowOf(top)
	for steps := 0; cur != 0 && steps < 32; steps++ {
		if !inVis[cur] {
			if vis, _, _ := procIsWindowVisible.Call(cur); vis != 0 && !isTopmostWindow(cur) {
				if r, ok := getWindowRect(cur); ok && (r.right-r.left) > 1 && (r.bottom-r.top) > 1 {
					return false
				}
			}
		}
		cur = prevWindowOf(cur)
	}
	return true
}

func checkZOrderChainAligned(expected []uintptr) bool {
	if len(expected) <= 1 {
		return true
	}
	chain := make([]uintptr, 0, len(expected))
	cur := expected[0]
	chain = append(chain, cur)
	for i := 1; i < len(expected); i++ {
		nxt := visibleNextWindow(cur)
		if nxt == 0 {
			return false
		}
		chain = append(chain, nxt)
		cur = nxt
	}
	return dockZOrderMatches(chain, expected)
}

func dockIsCloaked(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	var cloaked uint32
	hr, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked))
	return hr == 0 && cloaked != 0
}

func dockWindowClassName(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [96]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// dockIsIgnoredTransientClass 识别系统输入法、弹出菜单、任务栏与预览浮层等不应视为“外部遮挡应用”的系统瞬态窗。
func dockIsIgnoredTransientClass(cls string) bool {
	switch cls {
	case "IME", "MSCTFIME UI", "CiceroUIWndFrame", "CiceroUIWndFrame-IME",
		"#32768", "tooltips_class32",
		"Shell_TrayWnd", "Shell_SecondaryTrayWnd", "TaskListThumbnailWnd",
		"NotifyIconOverflowWindow", "Progman", "WorkerW":
		return true
	}
	return false
}

// dockIsIgnoredTransientProcess 判断窗口所属进程是否为系统或第三方输入法/文本输入宿主，
// 防止冥想任务/聊天打字弹出输入法候选窗时被误判为外部遮挡应用触发容器 Z 序重排闪烁。
func dockIsIgnoredTransientProcess(pid uint32) bool {
	if pid == 0 {
		return false
	}
	qh, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	var buf [1024]uint16
	n := uint32(len(buf))
	err = windows.QueryFullProcessImageName(qh, 0, &buf[0], &n)
	_ = windows.CloseHandle(qh)
	if err != nil || n == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:n])))
	switch base {
	case "textinputhost.exe", "inputapp.exe", "chsime.exe", "ctfmon.exe", "tabtip.exe", "searchhost.exe":
		return true
	}
	for _, kw := range []string{"sogou", "wetype", "qqpy", "baiduime", "ifly", "weasel", "rime", "palmim"} {
		if strings.Contains(base, kw) {
			return true
		}
	}
	return false
}

// dockIsIgnoredTransientWindow 判断窗口是否为输入法/菜单/系统瞬态浮层（不视为外部切走或遮挡）。
func dockIsIgnoredTransientWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	cls := dockWindowClassName(hwnd)
	if dockIsIgnoredTransientClass(cls) {
		return true
	}
	if dockIsIgnoredTransientProcess(wallWindowPID(hwnd)) {
		return true
	}
	return false
}

// dockBuildOwnSets 构建容器与全部纳管游戏窗口的句柄集、可见列表与己方 PID 集（供 Z 序健康检查复用）。
func dockBuildOwnSets(containerHwnd uintptr, slots []dockAttachedSlot) (vis []uintptr, allOwn map[uintptr]bool, ownPIDs map[uint32]bool) {
	allOwn = make(map[uintptr]bool, len(slots)+1)
	ownPIDs = make(map[uint32]bool, len(slots)+1)
	if containerHwnd != 0 {
		allOwn[containerHwnd] = true
	}
	if selfPID := uint32(os.Getpid()); selfPID != 0 {
		ownPIDs[selfPID] = true
	}
	vis = make([]uintptr, 0, len(slots))
	for _, sl := range slots {
		if sl.pid != 0 {
			ownPIDs[sl.pid] = true
		}
		if sl.hwnd != 0 && frameAlive(sl.hwnd) {
			allOwn[sl.hwnd] = true
			if p := wallWindowPID(sl.hwnd); p != 0 {
				ownPIDs[p] = true
			}
			if sl.visible {
				vis = append(vis, sl.hwnd)
			}
		}
	}
	return vis, allOwn, ownPIDs
}

// dockIsForeignVisibleWindow 判断句柄是否为会真正遮挡画面的外部非置顶可见窗口。
// 排除己方游戏/容器同进程子窗（如冥想输入框）、归属己方窗口的 Owned 浮层、
// WS_EX_NOACTIVATE、Cloaked 窗口及输入法/菜单/任务栏缩略图等瞬态系统窗。
func dockIsForeignVisibleWindow(hwnd uintptr, ownSet map[uintptr]bool, ownPIDs map[uint32]bool) bool {
	if hwnd == 0 || ownSet[hwnd] || !frameAlive(hwnd) || isTopmostWindow(hwnd) {
		return false
	}
	if len(ownPIDs) > 0 {
		if p := wallWindowPID(hwnd); p != 0 && ownPIDs[p] {
			return false
		}
	}
	if owner, _, _ := procGetWindow.Call(hwnd, dockGwOwner); owner != 0 {
		if ownSet[owner] {
			return false
		}
		if len(ownPIDs) > 0 {
			if op := wallWindowPID(owner); op != 0 && ownPIDs[op] {
				return false
			}
		}
	}
	if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
		return false
	}
	if isIconic(hwnd) || dockIsCloaked(hwnd) {
		return false
	}
	ex, _, _ := procGetWindowLongW.Call(hwnd, uintptr(gwlExStyle))
	if ex&(wsExToolWindow|wsExNoActivate) != 0 {
		return false
	}
	if dockIsIgnoredTransientWindow(hwnd) {
		return false
	}
	r, ok := getWindowRect(hwnd)
	if !ok {
		return false
	}
	return r.right-r.left > 16 && r.bottom-r.top > 16
}

// dockInsertAfterAboveVisible 纯逻辑判定：若容器按 insertAfter 重排 Z 序，是否会越过任意一个可见游戏窗口。
// 覆盖 HWND_TOP(0)、HWND_TOPMOST(-1)、HWND_NOTOPMOST(-2)、任意 WS_EX_TOPMOST 窗口（Windows 激活
// 非置顶窗时常把最低置顶窗如 Shell_TrayWnd 作为 insertAfter），以及位于任意可见游戏上方的窗口。
func dockInsertAfterAboveVisible(
	insertAfter uintptr,
	nextOf func(uintptr) uintptr,
	isTopmost func(uintptr) bool,
	containerHwnd uintptr,
	visSet map[uintptr]bool,
) bool {
	if len(visSet) == 0 {
		return false
	}
	const (
		hwndTop       uintptr = 0
		hwndBottom    uintptr = 1
		hwndTopmost           = ^uintptr(0) // -1
		hwndNoTopmost         = ^uintptr(1) // -2
	)
	switch insertAfter {
	case hwndTop, hwndTopmost, hwndNoTopmost:
		return true
	case hwndBottom:
		return false
	}
	if isTopmost != nil && isTopmost(insertAfter) {
		return true
	}
	if nextOf == nil {
		return false
	}
	cur := nextOf(insertAfter)
	for steps := 0; cur != 0 && steps < 160; steps++ {
		if visSet[cur] {
			return true
		}
		if cur == containerHwnd {
			return false
		}
		cur = nextOf(cur)
	}
	return false
}

func dockNextWindow(h uintptr) uintptr {
	nxt, _, _ := procGetWindow.Call(h, gwHwndNext)
	return nxt
}

// dockWouldRaiseAboveVisible 判断容器收到 WM_WINDOWPOSCHANGING 时的 hwndInsertAfter 是否会盖到可见游戏上方。
func dockWouldRaiseAboveVisible(containerHwnd, insertAfter uintptr, vis []uintptr) bool {
	if len(vis) == 0 {
		return false
	}
	visSet := make(map[uintptr]bool, len(vis))
	for _, h := range vis {
		visSet[h] = true
	}
	return dockInsertAfterAboveVisible(insertAfter, dockNextWindow, isTopmostWindow, containerHwnd, visSet)
}

// dockFindBottomVisible 查找当前真实 Z 序中最靠后（最贴近容器）的可见游戏窗口，
// 保证容器底窗永远插在全部可见游戏之后，绝不插到 vis[0] 后盖住其余副窗。
func dockFindBottomVisible(vis []uintptr) uintptr {
	if len(vis) == 0 {
		return 0
	}
	if len(vis) == 1 {
		return vis[0]
	}
	visSet := make(map[uintptr]bool, len(vis))
	for _, h := range vis {
		visSet[h] = true
	}
	top := vis[0]
	for cur, steps := prevWindowOf(vis[0]), 0; cur != 0 && steps < 200; cur, steps = prevWindowOf(cur), steps+1 {
		if visSet[cur] {
			top = cur
		}
	}
	bottom := top
	seen := 1
	for cur, steps := dockNextWindow(top), 0; cur != 0 && steps < 256; cur, steps = dockNextWindow(cur), steps+1 {
		if visSet[cur] {
			bottom = cur
			seen++
			if seen >= len(vis) {
				break
			}
		}
	}
	return bottom
}

// dockCollapsedAboveContainer 检查是否存在已折叠的游戏窗口意外浮到容器上方。
func dockCollapsedAboveContainer(containerHwnd uintptr, col []uintptr) bool {
	if containerHwnd == 0 || len(col) == 0 {
		return false
	}
	colSet := make(map[uintptr]bool, len(col))
	for _, h := range col {
		colSet[h] = true
	}
	for cur, steps := prevWindowOf(containerHwnd), 0; cur != 0 && steps < 160; cur, steps = prevWindowOf(cur), steps+1 {
		if colSet[cur] {
			return true
		}
	}
	return false
}

// dockAllVisJoinedAboveForeign 检查全部可见游戏是否已紧密聚拢在一起且中间无外部窗口夹层，
// 当 requireTop 为 true 时还要求最顶层可见游戏上方也没有外部可见窗口。
func dockAllVisJoinedAboveForeign(vis []uintptr, allOwn map[uintptr]bool, ownPIDs map[uint32]bool, requireTop bool) bool {
	if len(vis) == 0 {
		return true
	}
	visSet := make(map[uintptr]bool, len(vis))
	for _, h := range vis {
		visSet[h] = true
	}
	top := vis[0]
	for cur, steps := prevWindowOf(vis[0]), 0; cur != 0 && steps < 200; cur, steps = prevWindowOf(cur), steps+1 {
		if visSet[cur] {
			top = cur
		}
	}
	if requireTop {
		for cur, steps := prevWindowOf(top), 0; cur != 0 && steps < 128; cur, steps = prevWindowOf(cur), steps+1 {
			if dockIsForeignVisibleWindow(cur, allOwn, ownPIDs) {
				return false
			}
		}
	}
	seen := 1
	for cur, steps := dockNextWindow(top), 0; cur != 0 && steps < 200 && seen < len(vis); cur, steps = dockNextWindow(cur), steps+1 {
		if visSet[cur] {
			seen++
		} else if dockIsForeignVisibleWindow(cur, allOwn, ownPIDs) {
			return false
		}
	}
	return seen >= len(vis)
}

type dockSyncMode int

const (
	// dockSyncRepairInPlace 原地修复受损层叠（如游戏掉到容器后面），不强行越过外部应用抢顶层。
	dockSyncRepairInPlace dockSyncMode = iota
	// dockSyncFromGameForeground 容器内某游戏成为前台：仅在整组层叠受损（如跨应用切回）时把其余游戏和容器整体拉齐，组内切换零操作。
	dockSyncFromGameForeground
	// dockSyncBringGroupFront 跨应用/任务栏回到容器：先将全部可见游戏整体提到最前，待到位后再将容器跟到最底游戏之后，全程 0 帧盖底。
	dockSyncBringGroupFront
)

// dockInsertAnchorAbove 找到容器上方紧邻的第一个非置顶、且不属于本组可见游戏的窗口句柄。
func dockInsertAnchorAbove(containerHwnd uintptr, visSet map[uintptr]bool) uintptr {
	cur := prevWindowOf(containerHwnd)
	for steps := 0; cur != 0 && steps < 128; steps++ {
		if !isTopmostWindow(cur) && !visSet[cur] {
			return cur
		}
		cur = prevWindowOf(cur)
	}
	return 0
}

// dockZOrderHealth 检测容器与可见游戏的 Z 序是否完整紧贴：
// - broken=true 表示存在“容器盖住游戏”或“外部进程窗口夹在游戏与容器之间”；
// - foreignAboveTop 表示最顶层可见游戏上方仍存在外部可见窗口。
func dockZOrderHealth(containerHwnd uintptr, vis []uintptr, allOwn map[uintptr]bool, ownPIDs map[uint32]bool) (broken bool, topVis uintptr, foreignAboveTop bool) {
	if containerHwnd == 0 || len(vis) == 0 {
		return false, 0, false
	}
	visSet := make(map[uintptr]bool, len(vis))
	for _, h := range vis {
		visSet[h] = true
	}

	cur, _, _ := procGetWindow.Call(containerHwnd, gwHwndNext)
	for steps := 0; cur != 0 && steps < 128; steps++ {
		if visSet[cur] {
			broken = true
			break
		}
		cur, _, _ = procGetWindow.Call(cur, gwHwndNext)
	}

	seenForeign := false
	foundVis := 0
	cur = prevWindowOf(containerHwnd)
	for steps := 0; cur != 0 && steps < 160; steps++ {
		if visSet[cur] {
			foundVis++
			topVis = cur
			if seenForeign {
				broken = true
			}
		} else if dockIsForeignVisibleWindow(cur, allOwn, ownPIDs) {
			seenForeign = true
			if foundVis >= len(vis) {
				foreignAboveTop = true
				break
			}
		}
		cur = prevWindowOf(cur)
	}
	if foundVis < len(vis) {
		broken = true
	}
	if !foreignAboveTop && topVis != 0 {
		cur = prevWindowOf(topVis)
		for steps := 0; cur != 0 && steps < 128; steps++ {
			if dockIsForeignVisibleWindow(cur, allOwn, ownPIDs) {
				foreignAboveTop = true
				break
			}
			cur = prevWindowOf(cur)
		}
	}
	return broken, topVis, foreignAboveTop
}

func (rt *dockHostRuntime) syncAttachedZOrder(leadGame uintptr, mode dockSyncMode) {
	rt.mu.Lock()
	hwnd := rt.hwnd
	cover := rt.coverMode
	minimized := rt.minimized
	if hwnd == 0 || cover || minimized {
		rt.mu.Unlock()
		return
	}
	slotsCopy := append([]dockAttachedSlot(nil), rt.slots...)
	if leadGame == 0 {
		leadGame = rt.activeGame
	}
	rt.mu.Unlock()

	if len(slotsCopy) == 0 {
		return
	}
	seen := make(map[uintptr]bool, len(slotsCopy))
	allOwn := make(map[uintptr]bool, len(slotsCopy)+1)
	ownPIDs := make(map[uint32]bool, len(slotsCopy)+1)
	allOwn[hwnd] = true
	if selfPID := uint32(os.Getpid()); selfPID != 0 {
		ownPIDs[selfPID] = true
	}
	vis := make([]uintptr, 0, len(slotsCopy))
	col := make([]uintptr, 0, len(slotsCopy))
	addVis := func(h uintptr, pid uint32) {
		if pid != 0 {
			ownPIDs[pid] = true
		}
		if h != 0 && !seen[h] && frameAlive(h) {
			seen[h] = true
			allOwn[h] = true
			if p := wallWindowPID(h); p != 0 {
				ownPIDs[p] = true
			}
			vis = append(vis, h)
		}
	}
	if leadGame != 0 {
		for _, sl := range slotsCopy {
			if sl.hwnd == leadGame && sl.visible {
				addVis(sl.hwnd, sl.pid)
				break
			}
		}
	}
	for _, sl := range slotsCopy {
		if sl.pid != 0 {
			ownPIDs[sl.pid] = true
		}
		if sl.hwnd == 0 || !frameAlive(sl.hwnd) {
			continue
		}
		allOwn[sl.hwnd] = true
		if p := wallWindowPID(sl.hwnd); p != 0 {
			ownPIDs[p] = true
		}
		if sl.visible {
			addVis(sl.hwnd, sl.pid)
		} else if !seen[sl.hwnd] {
			seen[sl.hwnd] = true
			col = append(col, sl.hwnd)
		}
	}

	syncCollapsedIfNeeded := func() {
		if dockCollapsedAboveContainer(hwnd, col) {
			for i := len(col) - 1; i >= 0; i-- {
				_, _, _ = procSetWindowPos.Call(col[i], hwnd, 0, 0, 0, 0, dockSwpAsyncZOnly)
			}
		}
	}

	if len(vis) == 0 {
		syncCollapsedIfNeeded()
		return
	}

	broken, _, foreignAbove := dockZOrderHealth(hwnd, vis, allOwn, ownPIDs)
	switch mode {
	case dockSyncFromGameForeground:
		// 整组统一层级铁律：同容器内游戏互不遮挡，只要全部可见游戏已在容器正上方且无外部窗口夹层，
		// 切换焦点 / 冥想多窗请求输入时完全不触发任何 Z 序重排。
		if !broken {
			syncCollapsedIfNeeded()
			return
		}
		rt.inInternalZSync.Store(true)
		defer rt.inInternalZSync.Store(false)
		for i := len(vis) - 1; i >= 1; i-- {
			_, _, _ = procSetWindowPos.Call(vis[i], vis[0], 0, 0, 0, 0, dockSwpAsyncZOnly)
		}
		// 等各游戏进程异步落位到 vis[0] 之后，再把容器底窗插到真实最底游戏之后（绝不插到 vis[0] 后盖住副窗）。
		for attempt := 0; attempt < 8; attempt++ {
			if dockAllVisJoinedAboveForeign(vis, allOwn, ownPIDs, false) {
				break
			}
			time.Sleep(4 * time.Millisecond)
		}
		bottomVis := dockFindBottomVisible(vis)
		if bottomVis != 0 {
			syncFlags := uintptr(swpNoMove | swpNoSize | swpNoActivate | swpNoSendChanging)
			_, _, _ = procSetWindowPos.Call(hwnd, bottomVis, 0, 0, 0, 0, syncFlags)
		}

	case dockSyncBringGroupFront:
		if !broken && !foreignAbove {
			syncCollapsedIfNeeded()
			return
		}
		rt.inInternalZSync.Store(true)
		defer rt.inInternalZSync.Store(false)
		// 跨应用返回容器：先把全部可见游戏整体抬到非置顶最前（HWND_TOP），绝不让容器先盖过游戏。
		for i := len(vis) - 1; i >= 0; i-- {
			_, _, _ = procSetWindowPos.Call(vis[i], 0, 0, 0, 0, 0, dockSwpAsyncZOnly)
		}
		for attempt := 0; attempt < 10; attempt++ {
			if dockAllVisJoinedAboveForeign(vis, allOwn, ownPIDs, true) {
				break
			}
			time.Sleep(4 * time.Millisecond)
		}
		bottomVis := dockFindBottomVisible(vis)
		if bottomVis != 0 {
			syncFlags := uintptr(swpNoMove | swpNoSize | swpNoActivate | swpNoSendChanging)
			_, _, _ = procSetWindowPos.Call(hwnd, bottomVis, 0, 0, 0, 0, syncFlags)
		}

	default: // dockSyncRepairInPlace
		// 原地修复：若仅外部应用压在整组上方（!broken），尊重系统调度不抢顶层。
		if !broken {
			syncCollapsedIfNeeded()
			return
		}
		rt.inInternalZSync.Store(true)
		defer rt.inInternalZSync.Store(false)
		visSet := make(map[uintptr]bool, len(vis))
		for _, vh := range vis {
			visSet[vh] = true
		}
		anchor := dockInsertAnchorAbove(hwnd, visSet)
		for i := len(vis) - 1; i >= 0; i-- {
			if vis[i] != anchor {
				_, _, _ = procSetWindowPos.Call(vis[i], anchor, 0, 0, 0, 0, dockSwpAsyncZOnly)
			}
		}
		for attempt := 0; attempt < 8; attempt++ {
			if dockAllVisJoinedAboveForeign(vis, allOwn, ownPIDs, anchor == 0) {
				break
			}
			time.Sleep(4 * time.Millisecond)
		}
		bottomVis := dockFindBottomVisible(vis)
		if bottomVis != 0 {
			syncFlags := uintptr(swpNoMove | swpNoSize | swpNoActivate | swpNoSendChanging)
			_, _, _ = procSetWindowPos.Call(hwnd, bottomVis, 0, 0, 0, 0, syncFlags)
		}
	}

	syncCollapsedIfNeeded()
}

// scheduleBringGroupToFront 防抖触发整组整体上浮（用于跨应用点回容器时，先提游戏再跟容器，避免单帧盖底闪烁）。
func (rt *dockHostRuntime) scheduleBringGroupToFront() {
	seq := rt.bringFrontSeq.Add(1)
	go func() {
		if rt.bringFrontSeq.Load() != seq {
			return
		}
		rt.syncAttachedZOrder(0, dockSyncBringGroupFront)
	}()
}

// dockActivateGameWindow 可靠地将目标游戏窗设为系统前台并授予键盘焦点：
// 先尝试直接 SetForegroundWindow；若被 Windows 前台锁拒绝，则在确认目标窗有响应后
// 临时挂接输入队列（AttachThreadInput）+ SetForegroundWindow + SetFocus 再解挂。
func dockActivateGameWindow(target uintptr) bool {
	if target == 0 || !frameAlive(target) {
		return false
	}
	if isIconic(target) {
		procShowWindow.Call(target, swRestore)
	}
	fg, _, _ := procGetForegroundW.Call()
	if fg == target {
		return true
	}
	var targetPID uint32
	targetTid, _, _ := procGetWindowThreadProcessID.Call(target, uintptr(unsafe.Pointer(&targetPID)))
	if targetPID != 0 {
		AllowSetForegroundWindow(targetPID)
	}
	if r, _, _ := dockProcSetForeground.Call(target); r != 0 {
		if cur, _, _ := procGetForegroundW.Call(); cur == target {
			return true
		}
	}
	if !isWindowResponsive(target) {
		return false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	ourTid, _, _ := procGetCurrentThreadId.Call()
	var fgTid uintptr
	if fg != 0 {
		fgTid, _, _ = procGetWindowThreadProcessID.Call(fg, 0)
	}
	attachedFg := false
	if fgTid != 0 && fgTid != ourTid && isWindowResponsive(fg) {
		if r, _, _ := procAttachThreadInput.Call(ourTid, fgTid, 1); r != 0 {
			attachedFg = true
		}
	}
	attachedTarget := false
	if targetTid != 0 && targetTid != ourTid && targetTid != fgTid {
		if r, _, _ := procAttachThreadInput.Call(ourTid, targetTid, 1); r != 0 {
			attachedTarget = true
		}
	}
	dockProcSetForeground.Call(target)
	procSetFocus.Call(target)
	if attachedTarget {
		procAttachThreadInput.Call(ourTid, targetTid, 0)
	}
	if attachedFg {
		procAttachThreadInput.Call(ourTid, fgTid, 0)
	}
	cur, _, _ := procGetForegroundW.Call()
	return cur == target
}

// preferredGameHwndLocked 返回当前最适合接管键盘焦点的可见游戏窗口（优先上次活动游戏，其次首个可见槽位）。
func (rt *dockHostRuntime) preferredGameHwndLocked() (uintptr, uint32) {
	if rt.activeGame != 0 && frameAlive(rt.activeGame) {
		if idx, ok := rt.byHwnd[rt.activeGame]; ok && idx >= 0 && idx < len(rt.slots) && rt.slots[idx].visible {
			return rt.activeGame, rt.slots[idx].pid
		}
	}
	for _, sl := range rt.slots {
		if sl.visible && sl.hwnd != 0 && frameAlive(sl.hwnd) {
			return sl.hwnd, sl.pid
		}
	}
	return 0, 0
}

// scheduleHandoffFocusToGame 在任务栏点击 / Alt+Tab / 从最小化还原激活容器本身时，
// 自动把前台与键盘焦点交还给活动游戏窗口，避免容器底窗默默吃掉键鼠输入而前端却仍高亮游戏。
func (rt *dockHostRuntime) scheduleHandoffFocusToGame(delay time.Duration) {
	seq := rt.autoFocusSeq.Add(1)
	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		if rt.autoFocusSeq.Load() != seq {
			return
		}
		rt.mu.Lock()
		hwnd := rt.hwnd
		busy := rt.coverMode || rt.swapAnimating || rt.minimized || rt.dragBusy
		target, pid := rt.preferredGameHwndLocked()
		wv := rt.wv
		rt.mu.Unlock()
		if busy || hwnd == 0 || target == 0 {
			return
		}
		if fg, _, _ := procGetForegroundW.Call(); fg != hwnd {
			return
		}
		if dockActivateGameWindow(target) {
			rt.mu.Lock()
			rt.activeGame = target
			if pid != 0 {
				rt.lastFocusedPID = pid
				rt.lastFocusNotifyPID = pid
				rt.lastFocusNotifyAt = time.Now()
			}
			rt.mu.Unlock()
			if wv != nil && pid != 0 {
				pidStr := formatUint32(pid)
				wv.Dispatch(func() {
					wv.Eval("window.__dockOnGameFocused && window.__dockOnGameFocused(" + pidStr + ",false)")
				})
			}
		}
	}()
}

// pushVisibleSlotSnapshots 抓取当前所有可见槽位画面并推送给前端占位，避免盖住瞬间黑屏。
func (rt *dockHostRuntime) pushVisibleSlotSnapshots() {
	snapJSON := rt.captureVisibleSlotSnapshots()
	rt.mu.Lock()
	wv := rt.wv
	rt.mu.Unlock()
	if wv != nil && snapJSON != "" && snapJSON != "{}" {
		wv.Dispatch(func() {
			wv.Eval("window.__dockSetSnapshots && window.__dockSetSnapshots(" + snapJSON + ")")
		})
	}
}

// setCoverMode 盖住模式开关。标志为真期间 syncAttachedZOrder 不干活（不跟正在进行的
// 调整抢层叠关系）。
//
// raise = true（页面的下拉菜单/弹窗打开）：先截帧占位再把容器底窗提到本组游戏窗上面，菜单才露得出来且不黑屏。
// raise = false（拖分隔条 / 窗口缩放 / 程序化改矩形）：只立标志、不动层叠关系。
func (rt *dockHostRuntime) setCoverMode(active bool, notifyJS bool, raise bool) {
	if active {
		rt.cancelSwapAnim()
	}
	rt.mu.Lock()
	changed := rt.coverMode != active
	dragging := rt.dragBusy
	rt.coverMode = active
	if !active {
		rt.swapAnimating = false
	}
	hwnd := rt.hwnd
	wv := rt.wv
	activeGame := rt.activeGame
	rt.mu.Unlock()

	if hwnd == 0 {
		return
	}
	if active {
		if changed && raise {
			if !dragging && !notifyJS {
				rt.pushVisibleSlotSnapshots()
			}
			// Cover Mode：仅本进程 1 次本地 SetWindowPos 将实心容器盖到最前，0 跨进程调用。
			if anchor, need := rt.coverInsertAnchor(); need {
				rt.inInternalZSync.Store(true)
				_, _, _ = procSetWindowPos.Call(hwnd, anchor, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
				rt.inInternalZSync.Store(false)
			}
		}
	} else {
		rt.cancelSwapAnim()
		rt.syncAttachedZOrder(activeGame, dockSyncRepairInPlace)
		if !dragging && !notifyJS && wv != nil {
			wv.Dispatch(func() {
				wv.Eval("window.__dockSetSnapshots && window.__dockSetSnapshots({})")
			})
		}
	}
	if notifyJS && wv != nil {
		flag := "false"
		if active {
			flag = "true"
		}
		wv.Dispatch(func() {
			wv.Eval("window.__dockSetNativeMotion && window.__dockSetNativeMotion(" + flag + ")")
		})
	}
}

// beginLiveResize 在容器边缘缩放或分隔条拖拽按下时：
// 1) 对每个可见槽位单次抓一张 480px 轻量冻结缩略图并下发给容器页，由 GPU 144Hz 实时跟随拉伸；
// 2) 抬起实心容器底窗盖住游戏（Cover Mode），严禁将游戏停放到 -32000 屏外以免误判最小化弹设置框。
func (rt *dockHostRuntime) beginLiveResize() {
	rt.cancelSwapAnim()
	rt.pushVisibleSlotSnapshots()
	rt.setCoverMode(true, true, true)
}

// endLiveResize 结束缩放/分隔条调整，通知页面同步新槽位并将真窗贴回新矩形。
func (rt *dockHostRuntime) endLiveResize() {
	rt.setCoverMode(false, true, false)
	rt.invalidateTaskbarPreview()
}

// releaseAllTracked 容器关闭或宿主退出时，确保恢复最小化/停放的游戏窗及任务栏入口。
func (rt *dockHostRuntime) releaseAllTracked() {
	rt.cancelSwapAnim()
	rt.mu.Lock()
	minimized := rt.minimized
	slots := append([]dockAttachedSlot(nil), rt.slots...)
	rt.mu.Unlock()

	for _, sl := range slots {
		if sl.hwnd == 0 || !frameAlive(sl.hwnd) {
			continue
		}
		restoreParkedGameIfAny(sl.hwnd)
		if minimized && isIconic(sl.hwnd) {
			wallShowWindowAsync.Call(sl.hwnd, swRestore)
		}
		if sl.taskbarHidden {
			ShowWindowInTaskbar(sl.hwnd)
		}
	}
}

// closeDockHostWithGames 后端不可达时的本地兜底：校验 sky.exe 后终止全部纳管游戏并关窗。
func (rt *dockHostRuntime) closeDockHostWithGames() {
	if !rt.closeRequested.CompareAndSwap(false, true) {
		return
	}
	rt.mu.Lock()
	seen := make(map[uint32]bool, len(rt.slots))
	var pids []uint32
	for _, sl := range rt.slots {
		if sl.pid != 0 && !seen[sl.pid] {
			seen[sl.pid] = true
			pids = append(pids, sl.pid)
		}
	}
	hwnd := rt.hwnd
	rt.mu.Unlock()

	rt.releaseAllTracked()
	if len(pids) > 0 {
		var wg sync.WaitGroup
		for _, pid := range pids {
			wg.Add(1)
			go func(p uint32) {
				defer wg.Done()
				dockStopSkyProcess(p)
			}(pid)
		}
		wg.Wait()
	}
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

// focusGame 将指定 PID 对应的游戏窗置为前台并授予键盘输入焦点，同容器内已在顶层时零 Z 序重排零闪烁。
func (rt *dockHostRuntime) focusGame(pid uint32) {
	rt.mu.Lock()
	var target uintptr
	for _, sl := range rt.slots {
		if sl.pid == pid {
			target = sl.hwnd
			break
		}
	}
	hwnd := rt.hwnd
	wv := rt.wv
	slotsCopy := append([]dockAttachedSlot(nil), rt.slots...)
	rt.mu.Unlock()
	if target == 0 || !frameAlive(target) {
		target = dockFindGameWindow(pid)
	}
	if target == 0 || !frameAlive(target) {
		return
	}
	rt.mu.Lock()
	rt.coverMode = false
	rt.activeGame = target
	if pid != 0 {
		rt.lastFocusedPID = pid
		rt.lastFocusNotifyPID = pid
		rt.lastFocusNotifyAt = time.Now()
	}
	rt.mu.Unlock()

	// 仅当整组层叠受损或被外部应用压住时才整体上浮；同容器已在顶层时绝不重排 Z 序。
	if hwnd != 0 && len(slotsCopy) > 0 {
		vis, allOwn, ownPIDs := dockBuildOwnSets(hwnd, slotsCopy)
		if len(vis) > 0 {
			if broken, _, foreignAbove := dockZOrderHealth(hwnd, vis, allOwn, ownPIDs); broken || foreignAbove {
				rt.syncAttachedZOrder(target, dockSyncBringGroupFront)
			}
		}
	}

	activated := dockActivateGameWindow(target)
	// 若 WebView2 在 mouseup 瞬间把焦点拉回容器底窗，短延迟后仅补交前台焦点（不动 Z 序）。
	go func(h uintptr, dockH uintptr, targetPid uint32) {
		time.Sleep(45 * time.Millisecond)
		rt.mu.Lock()
		busy := rt.coverMode || rt.swapAnimating || rt.minimized || rt.activeGame != h
		rt.mu.Unlock()
		if busy || !frameAlive(h) {
			return
		}
		if fg, _, _ := procGetForegroundW.Call(); fg == dockH || fg == 0 {
			dockActivateGameWindow(h)
		}
	}(target, hwnd, pid)
	if activated && wv != nil && pid != 0 {
		wv.Dispatch(func() {
			wv.Eval("window.__dockOnGameFocused && window.__dockOnGameFocused(" + formatUint32(pid) + ",true)")
		})
	}
}

// scheduleRectVerify 在跨进程异步缩放后补检两次（90ms / 240ms），防止游戏在激活瞬间吞掉尺寸变更或弹回旧小窗尺寸。
func (rt *dockHostRuntime) scheduleRectVerify() {
	seq := rt.rectVerifySeq.Add(1)
	go func() {
		for _, wait := range []time.Duration{90 * time.Millisecond, 150 * time.Millisecond} {
			time.Sleep(wait)
			if rt.rectVerifySeq.Load() != seq {
				return
			}
			rt.enforceVisibleSlotRects(2)
		}
	}()
}

// enforceVisibleSlotRects 校验所有可见槽位真实窗口矩形，偏离超过 tol 像素时立即补发贴合缩放。
func (rt *dockHostRuntime) enforceVisibleSlotRects(tol int32) {
	rt.mu.Lock()
	if rt.hwnd == 0 || rt.minimized || rt.dragBusy || rt.coverMode || rt.swapAnimating || len(rt.slots) == 0 {
		rt.mu.Unlock()
		return
	}
	slots := append([]dockAttachedSlot(nil), rt.slots...)
	rt.mu.Unlock()

	for _, sl := range slots {
		if !sl.visible || sl.hwnd == 0 || !frameAlive(sl.hwnd) {
			continue
		}
		if cur, ok := getWindowRect(sl.hwnd); ok && rectDriftExceeds(cur, sl.screenRc, tol) {
			dockApplyWindowRect(sl.hwnd, sl.screenRc, !dockSizeDriftExceeds(cur, sl.screenRc, tol))
		}
	}
}

func (rt *dockHostRuntime) syncSlots(payloadJSON string) {
	var p dockSyncPayload
	if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
		return
	}

	rt.mu.Lock()
	if rt.swapAnimating {
		rt.mu.Unlock()
		return
	}
	hwnd := rt.hwnd
	minimized := rt.minimized
	cover := rt.coverMode
	activeGame := rt.activeGame
	oldSlots := make(map[uintptr]dockAttachedSlot, len(rt.slots))
	for _, sl := range rt.slots {
		oldSlots[sl.hwnd] = sl
	}
	rt.mu.Unlock()

	if hwnd == 0 || p.CssW < 100 || p.CssH < 100 {
		return
	}
	wr, ok := dockClientRect(hwnd)
	if !ok {
		return
	}
	winW, winH := wr.right-wr.left, wr.bottom-wr.top
	if winW <= 0 || winH <= 0 {
		return
	}

	type resolvedSlot struct {
		hwnd uintptr
		pid  uint32
		hole DockHoleCSS
		vis  bool
		prev dockAttachedSlot
		hasP bool
	}
	resolved := make([]resolvedSlot, 0, len(p.Slots))
	visHolesCSS := make([]DockHoleCSS, 0, len(p.Slots))
	visIdx := make([]int, 0, len(p.Slots))

	for _, sl := range p.Slots {
		gh := uintptr(sl.HWND)
		if gh == 0 || !WindowUsableForDock(gh, sl.PID) {
			gh = dockFindGameWindow(sl.PID)
		}
		if gh == 0 || !frameAlive(gh) {
			continue
		}
		prev, hasP := oldSlots[gh]
		if !hasP {
			// 首次纳管时复核一次最大主窗口，避免把 MPAY_LOGIN_NOTICE 模态框误当成游戏主窗。
			if mainH := dockFindGameWindow(sl.PID); mainH != 0 && mainH != gh && WindowUsableForDock(mainH, sl.PID) {
				gh = mainH
				prev, hasP = oldSlots[gh]
			}
		}
		rs := resolvedSlot{
			hwnd: gh,
			pid:  sl.PID,
			hole: DockHoleCSS{X: sl.X, Y: sl.Y, W: sl.W, H: sl.H},
			vis:  sl.Visible && sl.W > 20 && sl.H > 20,
			prev: prev,
			hasP: hasP,
		}
		idx := len(resolved)
		resolved = append(resolved, rs)
		if rs.vis {
			visHolesCSS = append(visHolesCSS, rs.hole)
			visIdx = append(visIdx, idx)
		}
	}

	// 物理矩形与 visHolesCSS（即 visIdx）按下标一一对应，退化的是空矩形，下面按不可见处理
	physHoles := computeDockHolesPhysical(winW, winH, p.CssW, p.CssH, visHolesCSS)
	visHoleByIdx := make(map[int]windowRect, len(physHoles))
	for i, hole := range physHoles {
		if i < len(visIdx) {
			visHoleByIdx[visIdx[i]] = hole
		}
	}

	newSlots := make([]dockAttachedSlot, 0, len(resolved))
	newByHwnd := make(map[uintptr]int, len(resolved))
	resizedAny := false
	type wakeTarget struct {
		hwnd uintptr
		rc   windowRect
	}
	var newlyAttached []wakeTarget

	for i, rs := range resolved {
		stripped := rs.hasP && rs.prev.stripped
		if !stripped {
			if hasNonClientFrame(rs.hwnd) {
				forceFullscreenStyle(rs.hwnd)
			}
			stripped = true
		}
		taskbarHidden := rs.hasP && rs.prev.taskbarHidden
		if !taskbarHidden {
			HideWindowFromTaskbar(rs.hwnd)
			taskbarHidden = true
		}

		hole, hasHole := visHoleByIdx[i]
		if rs.vis && hasHole && (hole.right-hole.left) > 20 && (hole.bottom-hole.top) > 20 {
			targetScreen := windowRect{
				left:   wr.left + hole.left,
				top:    wr.top + hole.top,
				right:  wr.left + hole.right,
				bottom: wr.top + hole.bottom,
			}
			if !minimized {
				if isIconic(rs.hwnd) {
					wallShowWindowAsync.Call(rs.hwnd, swRestore)
				}
				gw := targetScreen.right - targetScreen.left
				gh := targetScreen.bottom - targetScreen.top
				if isGameParkedForDrag(rs.hwnd) {
					unparkGameToRect(rs.hwnd, targetScreen.left, targetScreen.top, gw, gh)
					resizedAny = true
				} else {
					needMove, sizeChanged := computeDockSlotMoveAction(rs.prev.screenRc, targetScreen, rs.hasP && rs.prev.visible)
					cur, okG := getWindowRect(rs.hwnd)
					actualDrift := okG && rectDriftExceeds(cur, targetScreen, 2)
					actualSizeDrift := !okG || dockSizeDriftExceeds(cur, targetScreen, 2)
					if needMove || actualDrift {
						skipSize := !sizeChanged && !actualSizeDrift
						if !skipSize {
							resizedAny = true
						}
						dockApplyWindowRect(rs.hwnd, targetScreen, skipSize)
					}
				}
			}
			newByHwnd[rs.hwnd] = len(newSlots)
			newSlots = append(newSlots, dockAttachedSlot{
				pid:           rs.pid,
				hwnd:          rs.hwnd,
				localRc:       hole,
				screenRc:      targetScreen,
				visible:       true,
				stripped:      stripped,
				taskbarHidden: taskbarHidden,
			})
			if !rs.hasP {
				newlyAttached = append(newlyAttached, wakeTarget{hwnd: rs.hwnd, rc: targetScreen})
			}
			continue
		}

		// 折叠或隐藏槽位：不踢去 -32000，钳制在实心容器背后保持渲染
		curRect := rs.prev.screenRc
		if gRect, okG := getWindowRect(rs.hwnd); okG {
			curRect = gRect
		}
		targetCol := collapsedSlotRect(wr, curRect)
		if !minimized {
			needMove, sizeChanged := computeDockSlotMoveAction(rs.prev.screenRc, targetCol, rs.hasP && !rs.prev.visible)
			if needMove || !rs.hasP || rs.prev.visible {
				dockApplyWindowRect(rs.hwnd, targetCol, !(sizeChanged || !rs.hasP))
			}
		}
		newByHwnd[rs.hwnd] = len(newSlots)
		newSlots = append(newSlots, dockAttachedSlot{
			pid:           rs.pid,
			hwnd:          rs.hwnd,
			localRc:       windowRect{left: targetCol.left - wr.left, top: targetCol.top - wr.top, right: targetCol.right - wr.left, bottom: targetCol.bottom - wr.top},
			screenRc:      targetCol,
			visible:       false,
			stripped:      stripped,
			taskbarHidden: taskbarHidden,
		})
	}

	// 不再属于本容器的旧窗口：恢复其任务栏入口（若被移到其他容器，新容器会紧接着再隐藏）。
	for oldH, prev := range oldSlots {
		if _, kept := newByHwnd[oldH]; !kept && prev.taskbarHidden && frameAlive(oldH) {
			ShowWindowInTaskbar(oldH)
		}
	}

	rt.mu.Lock()
	rt.slots = newSlots
	rt.byHwnd = newByHwnd
	rt.lastWinX = wr.left
	rt.lastWinY = wr.top
	rt.lastWinW = winW
	rt.lastWinH = winH
	rt.lastPayload = payloadJSON
	rt.mu.Unlock()

	if !cover && !minimized {
		rt.syncAttachedZOrder(activeGame, dockSyncRepairInPlace)
	}
	if resizedAny && !minimized {
		rt.scheduleRectVerify()
	}
	if len(newlyAttached) > 0 && !minimized {
		// 首次纳管的小副窗在 1.5s 后补一次轻量表面唤醒，避免登录期 Vulkan/DWM 停留在旧帧。
		go func(targets []wakeTarget) {
			time.Sleep(1500 * time.Millisecond)
			rt.mu.Lock()
			if rt.hwnd == 0 || rt.minimized || rt.dragBusy || rt.coverMode || rt.swapAnimating {
				rt.mu.Unlock()
				return
			}
			curByHwnd := make(map[uintptr]dockAttachedSlot, len(rt.slots))
			for _, sl := range rt.slots {
				curByHwnd[sl.hwnd] = sl
			}
			rt.mu.Unlock()
			for _, wt := range targets {
				if sl, ok := curByHwnd[wt.hwnd]; ok && sl.visible && frameAlive(wt.hwnd) {
					w := int(sl.screenRc.right - sl.screenRc.left)
					h := int(sl.screenRc.bottom - sl.screenRc.top)
					if w < EngineMinW || h < EngineMinH {
						dockWakeWindowSurface(wt.hwnd, sl.screenRc)
					} else {
						dockProcRedrawWindow.Call(wt.hwnd, 0, 0, dockRdwInvalidate|dockRdwAllChildren|dockRdwFrame)
					}
				}
			}
			rt.invalidateTaskbarPreview()
		}(newlyAttached)
	}
	rt.invalidateTaskbarPreview()

	// 首次纳管或重建槽位后同步一次当前真实前台游戏，保证活动槽位标题栏立刻高亮。
	if fg, _, _ := procGetForegroundW.Call(); fg != 0 {
		rt.mu.Lock()
		wvNow := rt.wv
		var fgPID uint32
		if idx, ok := rt.byHwnd[fg]; ok && idx >= 0 && idx < len(rt.slots) {
			fgPID = rt.slots[idx].pid
			if fgPID == 0 {
				fgPID = wallWindowPID(fg)
			}
		}
		needSyncFg := fgPID != 0 && fgPID != rt.lastFocusNotifyPID && wvNow != nil
		if needSyncFg {
			rt.lastFocusNotifyPID = fgPID
			rt.lastFocusNotifyAt = time.Now()
		}
		rt.mu.Unlock()
		if needSyncFg {
			pidStr := formatUint32(fgPID)
			wvNow.Dispatch(func() {
				wvNow.Eval("window.__dockOnGameFocused && window.__dockOnGameFocused(" + pidStr + ",false)")
			})
		}
	}
}

// panAttachedGames 仅平移所有已吸附和折叠的游戏窗口（SWP_NOSIZE | SWP_ASYNCWINDOWPOS），不触发缩放重绘。
func (rt *dockHostRuntime) panAttachedGames(newWinX, newWinY int32) {
	rt.mu.Lock()
	if len(rt.slots) == 0 || rt.minimized {
		rt.lastWinX = newWinX
		rt.lastWinY = newWinY
		rt.mu.Unlock()
		return
	}
	dx := newWinX - rt.lastWinX
	dy := newWinY - rt.lastWinY
	if dx == 0 && dy == 0 {
		rt.mu.Unlock()
		return
	}
	type panItem struct {
		hwnd uintptr
		x    int32
		y    int32
	}
	items := make([]panItem, 0, len(rt.slots))
	winW, winH := rt.lastWinW, rt.lastWinH
	for i := range rt.slots {
		sl := &rt.slots[i]
		if sl.hwnd == 0 {
			continue
		}
		var tx, ty int32
		if sl.visible {
			tx = newWinX + sl.localRc.left
			ty = newWinY + sl.localRc.top
		} else {
			colRc := collapsedSlotRect(
				windowRect{left: newWinX, top: newWinY, right: newWinX + winW, bottom: newWinY + winH},
				windowRect{left: sl.screenRc.left + dx, top: sl.screenRc.top + dy, right: sl.screenRc.right + dx, bottom: sl.screenRc.bottom + dy},
			)
			tx, ty = colRc.left, colRc.top
			sl.localRc = windowRect{
				left: tx - newWinX, top: ty - newWinY,
				right: tx - newWinX + (colRc.right - colRc.left), bottom: ty - newWinY + (colRc.bottom - colRc.top),
			}
		}
		w := sl.screenRc.right - sl.screenRc.left
		h := sl.screenRc.bottom - sl.screenRc.top
		sl.screenRc = windowRect{left: tx, top: ty, right: tx + w, bottom: ty + h}
		items = append(items, panItem{hwnd: sl.hwnd, x: tx, y: ty})
	}
	rt.lastWinX = newWinX
	rt.lastWinY = newWinY
	rt.mu.Unlock()

	for _, it := range items {
		if frameAlive(it.hwnd) {
			_, _, _ = procSetWindowPos.Call(it.hwnd, 0, uintptr(it.x), uintptr(it.y), 0, 0, dockSwpAsyncMoveOnly)
		}
	}
}

func (rt *dockHostRuntime) startDrag() {
	rt.cancelSwapAnim()
	rt.mu.Lock()
	if rt.dragBusy || rt.hwnd == 0 {
		rt.mu.Unlock()
		return
	}
	rt.dragBusy = true
	h := rt.hwnd
	wv := rt.wv
	rt.mu.Unlock()

	go func() {
		restoredFromZoom := false
		defer func() {
			rt.mu.Lock()
			rt.dragBusy = false
			activeGame := rt.activeGame
			rt.mu.Unlock()

			rt.syncAttachedZOrder(activeGame, dockSyncRepairInPlace)
			rt.invalidateTaskbarPreview()
			if restoredFromZoom && wv != nil {
				wv.Dispatch(func() {
					wv.Eval("window.__dockOnDragEnd && window.__dockOnDragEnd()")
				})
			}
		}()

		if z, _, _ := procIsZoomed.Call(h); z != 0 {
			restoredFromZoom = true
			procShowWindow.Call(h, swRestore)
			time.Sleep(40 * time.Millisecond)
		}
		var pt point
		if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
			return
		}
		var wr windowRect
		if r, _, _ := procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&wr))); r == 0 {
			return
		}
		dx, dy := pt.X-wr.left, pt.Y-wr.top
		lastX, lastY := wr.left, wr.top

		for {
			time.Sleep(7 * time.Millisecond)
			if k, _, _ := procGetAsyncKeyState.Call(vkLButton); k&0x8000 == 0 {
				return
			}
			if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
				return
			}
			nx, ny := pt.X-dx, pt.Y-dy
			if nx == lastX && ny == lastY {
				continue
			}
			procSetWindowPos.Call(h, 0, uintptr(nx), uintptr(ny), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
			rt.panAttachedGames(nx, ny)
			lastX, lastY = nx, ny
		}
	}()
}

// startResize 页面边缘缩放条按下时调（edge 是 n / s / e / w 的组合，比如 "ne"）。理由同
// startDrag：原生缩放循环收不到被 Chromium 捕获的鼠标，所以自己跟光标——每 7ms 读一次
// 光标位置改窗口矩形，直到左键松开。过程中立「调整中」标志，结束时通知页面重新
// 同步槽位；最小 480×320；最大化着先还原。
func (rt *dockHostRuntime) startResize(edge string) {
	rt.cancelSwapAnim()
	var top, bottom, left, right bool
	for _, c := range edge {
		switch c {
		case 'n':
			top = true
		case 's':
			bottom = true
		case 'e':
			right = true
		case 'w':
			left = true
		}
	}
	rt.mu.Lock()
	if rt.dragBusy || rt.hwnd == 0 || rt.minimized || (!top && !bottom && !left && !right) {
		rt.mu.Unlock()
		return
	}
	rt.dragBusy = true
	h := rt.hwnd
	rt.mu.Unlock()

	go func() {
		defer func() {
			rt.mu.Lock()
			rt.dragBusy = false
			rt.mu.Unlock()
		}()
		if z, _, _ := procIsZoomed.Call(h); z != 0 {
			procShowWindow.Call(h, swRestore)
			time.Sleep(60 * time.Millisecond)
		}
		var pt point
		if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
			return
		}
		var wr windowRect
		if r, _, _ := procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&wr))); r == 0 {
			return
		}
		startX, startY := pt.X, pt.Y
		startW, startH := wr.right-wr.left, wr.bottom-wr.top
		// 仅做截帧盖住，严禁将游戏停放到 -32000 屏外（避免游戏误判最小化弹出设置框）。
		rt.beginLiveResize()
		defer rt.endLiveResize()
		lastX, lastY, lastW, lastH := wr.left, wr.top, startW, startH
		for {
			time.Sleep(7 * time.Millisecond)
			if k, _, _ := procGetAsyncKeyState.Call(vkLButton); k&0x8000 == 0 {
				return
			}
			if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
				return
			}
			nx, ny, nw, nh := wr.left, wr.top, startW, startH
			if right {
				nw = max(dockMinWinW, startW+pt.X-startX)
			}
			if bottom {
				nh = max(dockMinWinH, startH+pt.Y-startY)
			}
			if left {
				nw = max(dockMinWinW, startW-(pt.X-startX))
				nx = wr.left + (startW - nw)
			}
			if top {
				nh = max(dockMinWinH, startH-(pt.Y-startY))
				ny = wr.top + (startH - nh)
			}
			if nx == lastX && ny == lastY && nw == lastW && nh == lastH {
				continue
			}
			procSetWindowPos.Call(h, 0,
				uintptr(uint32(int32(nx))), uintptr(uint32(int32(ny))),
				uintptr(uint32(int32(nw))), uintptr(uint32(int32(nh))),
				swpNoZOrder|swpNoActivate)
			rt.mu.Lock()
			rt.lastWinX, rt.lastWinY, rt.lastWinW, rt.lastWinH = nx, ny, nw, nh
			rt.mu.Unlock()
			lastX, lastY, lastW, lastH = nx, ny, nw, nh
		}
	}()
}

// zOrderWatch 每 200ms 巡检一次层叠关系与可见槽位矩形，同时驱动任务栏预览刷新心跳。
// 发现容器盖住可见游戏或外部进程窗口夹层时，按当前前台归属自动无缝归位；正常时零操作。
func (rt *dockHostRuntime) zOrderWatch(stop <-chan struct{}) {
	rt.startPreviewRefreshTicker(stop)
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		rt.mu.Lock()
		hwnd := rt.hwnd
		if hwnd == 0 || rt.coverMode || rt.minimized || rt.dragBusy || rt.swapAnimating || rt.inInternalZSync.Load() {
			rt.mu.Unlock()
			continue
		}
		slotsCopy := append([]dockAttachedSlot(nil), rt.slots...)
		rt.mu.Unlock()
		if len(slotsCopy) == 0 {
			continue
		}
		vis, allOwn, ownPIDs := dockBuildOwnSets(hwnd, slotsCopy)
		if len(vis) == 0 {
			continue
		}
		rt.enforceVisibleSlotRects(3)
		broken, _, _ := dockZOrderHealth(hwnd, vis, allOwn, ownPIDs)
		if !broken {
			continue
		}
		fg, _, _ := procGetForegroundW.Call()
		fgIsVis := false
		for _, vh := range vis {
			if vh == fg {
				fgIsVis = true
				break
			}
		}
		if fgIsVis {
			rt.syncAttachedZOrder(fg, dockSyncFromGameForeground)
		} else {
			rt.syncAttachedZOrder(0, dockSyncRepairInPlace)
		}
	}
}

// containerAboveAnyGame 从容器往上数（上限 128 个窗口），碰到本组可见游戏窗就说明容器在它上面。
func containerAboveAnyGame(containerHwnd uintptr, games []uintptr) bool {
	if containerHwnd == 0 || len(games) == 0 {
		return false
	}
	above := make([]uintptr, 0, 32)
	for cur := prevWindowOf(containerHwnd); cur != 0 && len(above) < 128; cur = prevWindowOf(cur) {
		above = append(above, cur)
	}
	return groupAbove(above, games)
}

// groupAbove above 是从容器往上数的窗口序列；里面出现本组游戏窗 = 容器压在它上面。
func groupAbove(above []uintptr, games []uintptr) bool {
	inGroup := make(map[uintptr]bool, len(games))
	for _, gh := range games {
		inGroup[gh] = true
	}
	for _, h := range above {
		if inGroup[h] {
			return true
		}
	}
	return false
}

var dockHostSubclassCb = syscall.NewCallback(func(hwnd, msg, wparam, lparam, idSubclass, refData uintptr) uintptr {
	activeDockHostMu.Lock()
	rt := activeDockHost
	activeDockHostMu.Unlock()

	if rt != nil && rt.hwnd == hwnd {
		switch msg {
		case dockWmDwmSendIconicThumbnail:
			maxW := int((lparam >> 16) & 0xFFFF)
			maxH := int(lparam & 0xFFFF)
			rt.handleSendIconicThumbnail(maxW, maxH)
			return 0
		case dockWmDwmSendIconicLivePreview:
			rt.handleSendIconicLivePreview()
			return 0
		case wmDockWindowPosChanging:
			if lparam != 0 {
				wp := (*frameWindowPos)(unsafe.Pointer(lparam))
				if wp.flags&swpNoZOrder == 0 {
					rt.mu.Lock()
					cover := rt.coverMode
					minimized := rt.minimized
					inSync := rt.inInternalZSync.Load()
					var slotsCopy []dockAttachedSlot
					if !inSync && !cover && !minimized && len(rt.slots) > 0 {
						slotsCopy = append([]dockAttachedSlot(nil), rt.slots...)
					}
					rt.mu.Unlock()
					if len(slotsCopy) > 0 {
						vis, allOwn, ownPIDs := dockBuildOwnSets(hwnd, slotsCopy)
						if len(vis) > 0 && dockWouldRaiseAboveVisible(hwnd, wp.hwndInsertAfter, vis) {
							// 严禁实心容器底窗单方面跳到可见游戏上方（无论 insertAfter 是 HWND_TOP 还是置顶窗）：
							// - 整组已在最前且完整：直接置 SWP_NOZORDER，点标题栏/容器边框 0 重排 0 闪烁；
							// - 整组被外部应用压住（跨应用点回容器）：先阻断容器单跳，再异步先提全部游戏、容器跟在最后。
							wp.flags |= swpNoZOrder
							if broken, _, foreignAboveTop := dockZOrderHealth(hwnd, vis, allOwn, ownPIDs); broken || foreignAboveTop {
								rt.scheduleBringGroupToFront()
							}
						}
					}
				}
			}
		case wmDockWindowPosChanged:
			if lparam != 0 && !rt.inInternalZSync.Load() {
				wp := (*frameWindowPos)(unsafe.Pointer(lparam))
				rt.mu.Lock()
				dragBusy := rt.dragBusy
				cover := rt.coverMode
				minimized := rt.minimized
				prevX, prevY := rt.lastWinX, rt.lastWinY
				prevW, prevH := rt.lastWinW, rt.lastWinH
				activeGame := rt.activeGame
				var slotsCopy []dockAttachedSlot
				if !dragBusy && !cover && !minimized && len(rt.slots) > 0 {
					slotsCopy = append([]dockAttachedSlot(nil), rt.slots...)
				}
				rt.mu.Unlock()

				if !dragBusy && !cover && !minimized {
					moved := wp.flags&swpNoMove == 0 && (wp.x != prevX || wp.y != prevY)
					sameSize := wp.flags&swpNoSize != 0 || (wp.cx == prevW && wp.cy == prevH)
					if moved && sameSize {
						rt.panAttachedGames(wp.x, wp.y)
					}
					if wp.flags&swpNoZOrder == 0 && len(slotsCopy) > 0 {
						vis, allOwn, ownPIDs := dockBuildOwnSets(hwnd, slotsCopy)
						if broken, _, _ := dockZOrderHealth(hwnd, vis, allOwn, ownPIDs); broken {
							rt.syncAttachedZOrder(activeGame, dockSyncRepairInPlace)
						}
					}
				}
			}
		case wmFrameEnterSizeMove:
			rt.beginLiveResize()
		case wmFrameExitSizeMove:
			rt.endLiveResize()
		case wmActivateWin:
			actCode := wparam & 0xFFFF
			active := actCode != 0
			rt.mu.Lock()
			cover := rt.coverMode
			swapping := rt.swapAnimating
			minimized := rt.minimized
			dragBusy := rt.dragBusy
			menuWv := rt.wv
			var slotsCopy []dockAttachedSlot
			if active && !cover && !minimized && !dragBusy && !swapping && len(rt.slots) > 0 {
				slotsCopy = append([]dockAttachedSlot(nil), rt.slots...)
			}
			rt.mu.Unlock()
			if !active {
				// 容器失去激活（用户去点别的窗口了）：下拉菜单不能留着。
				if cover && !swapping {
					rt.setCoverMode(false, false, false)
					if menuWv != nil {
						menuWv.Dispatch(func() {
							menuWv.Eval("window.__dockCloseMenus && window.__dockCloseMenus()")
						})
					}
				}
			} else if len(slotsCopy) > 0 {
				// 仅当整组确实被外部窗口遮挡或 Z 序受损时整体上浮；已在最顶层零操作零闪烁。
				vis, allOwn, ownPIDs := dockBuildOwnSets(hwnd, slotsCopy)
				if broken, _, foreignAbove := dockZOrderHealth(hwnd, vis, allOwn, ownPIDs); broken || foreignAbove {
					rt.scheduleBringGroupToFront()
				}
				// WA_ACTIVE(1) = 任务栏点击 / Alt+Tab / 还原激活（非 WA_CLICKACTIVE=2 点击容器按钮/输入框）：
				// 自动把键盘与悬停焦点交还给活动游戏，避免容器底窗默默吃掉输入。
				if actCode == 1 {
					rt.scheduleHandoffFocusToGame(35 * time.Millisecond)
				}
			}
		case wmSizeWin:
			if wparam == sizeMinimized {
				rt.cancelSwapAnim()
				rt.cacheTaskbarPreviewBeforeMinimize()
				rt.mu.Lock()
				was := rt.minimized
				rt.minimized = true
				rt.minimizedAt = time.Now()
				hwnds := make([]uintptr, 0, len(rt.slots))
				for _, sl := range rt.slots {
					if sl.hwnd != 0 {
						hwnds = append(hwnds, sl.hwnd)
					}
				}
				rt.mu.Unlock()
				if !was {
					for _, gh := range hwnds {
						if frameAlive(gh) {
							wallShowWindowAsync.Call(gh, wallSwShowMinNoActive)
						}
					}
				}
			} else {
				rt.mu.Lock()
				wasMin := rt.minimized
				rt.minimized = false
				hwnds := make([]uintptr, 0, len(rt.slots))
				for _, sl := range rt.slots {
					if sl.hwnd != 0 {
						hwnds = append(hwnds, sl.hwnd)
					}
				}
				wv := rt.wv
				rt.mu.Unlock()
				if wasMin {
					for _, gh := range hwnds {
						if frameAlive(gh) && isIconic(gh) {
							wallShowWindowAsync.Call(gh, swRestore)
						}
					}
					if wv != nil {
						wv.Dispatch(func() {
							wv.Eval("window.__dockOnNativeRestore && window.__dockOnNativeRestore()")
						})
					}
					go func() {
						time.Sleep(80 * time.Millisecond)
						rt.syncAttachedZOrder(0, dockSyncBringGroupFront)
						rt.invalidateTaskbarPreview()
						rt.scheduleHandoffFocusToGame(20 * time.Millisecond)
					}()
				}
			}
		case wmDestroyMsg:
			rt.releaseAllTracked()
		case wmClose:
			// 页面 ✕ 已经通知过登录器（closeRequested 已置位），这里直接放行。其余来源
			// ——任务栏「关闭窗口」/ 缩略图 ✕ / Alt+F4——先请登录器连带关游戏再关：
			// 默认处理只是销毁容器窗口，里面的游戏会原样留下。
			if !rt.closeRequested.CompareAndSwap(false, true) {
				break
			}
			go rt.requestBackendClose()
			return 0
		}
	}
	r, _, _ := procDefSubclassProc.Call(hwnd, msg, wparam, lparam)
	return r
})

var dockHostFgHookCb = syscall.NewCallback(func(_hook, event, fgHwnd, idObject, _idChild, _thread, _time uintptr) uintptr {
	if event != EvSystemForeground || idObject != objidWindow || fgHwnd == 0 {
		return 0
	}
	activeDockHostMu.Lock()
	rt := activeDockHost
	activeDockHostMu.Unlock()
	if rt == nil {
		return 0
	}

	rt.mu.Lock()
	idx, ok := rt.byHwnd[fgHwnd]
	isMainSlotHwnd := ok
	if !ok {
		// 游戏内部子窗 / 冥想输入框 / Owned 弹窗归属到对应游戏槽位，不误判为外部应用切走。
		fgPID := wallWindowPID(fgHwnd)
		owner, _, _ := procGetWindow.Call(fgHwnd, dockGwOwner)
		ownerPID := uint32(0)
		if owner != 0 {
			ownerPID = wallWindowPID(owner)
		}
		if owner != 0 {
			if oIdx, oOk := rt.byHwnd[owner]; oOk && oIdx >= 0 && oIdx < len(rt.slots) {
				idx, ok = oIdx, true
			}
		}
		if !ok && (fgPID != 0 || ownerPID != 0) {
			for i, sl := range rt.slots {
				if sl.pid != 0 && (sl.pid == fgPID || sl.pid == ownerPID) {
					idx, ok = i, true
					break
				}
			}
		}
	}
	if !ok || idx < 0 || idx >= len(rt.slots) {
		// 前台切到容器自身、或输入法/菜单等瞬态窗时保持当前状态；切到其它容器或外部应用时清除高亮并尊重系统调度。
		isSelfOrTransient := fgHwnd == rt.hwnd || dockIsIgnoredTransientWindow(fgHwnd)
		if !isSelfOrTransient {
			if owner, _, _ := procGetWindow.Call(fgHwnd, dockGwOwner); owner == rt.hwnd {
				isSelfOrTransient = true
			}
		}
		shouldClear := !isSelfOrTransient && rt.lastFocusNotifyPID != 0 && rt.wv != nil
		wvClear := rt.wv
		if shouldClear {
			rt.lastFocusNotifyPID = 0
			rt.activeGame = 0
		}
		rt.mu.Unlock()
		if shouldClear && wvClear != nil {
			wvClear.Dispatch(func() {
				wvClear.Eval("window.__dockOnGameFocused && window.__dockOnGameFocused(0,false)")
			})
		}
		return 0
	}
	sl := rt.slots[idx]
	slotHwnd := sl.hwnd
	cover := rt.coverMode
	swapping := rt.swapAnimating
	minimized := rt.minimized
	minAt := rt.minimizedAt
	hwnd := rt.hwnd
	wv := rt.wv
	pid := sl.pid
	if pid == 0 {
		pid = wallWindowPID(fgHwnd)
	}
	slotsCopy := append([]dockAttachedSlot(nil), rt.slots...)
	now := time.Now()
	shouldNotifyFocus := false
	if wv != nil && pid != 0 && (pid != rt.lastFocusNotifyPID || now.Sub(rt.lastFocusNotifyAt) >= 150*time.Millisecond) {
		shouldNotifyFocus = true
		rt.lastFocusNotifyPID = pid
		rt.lastFocusNotifyAt = now
	}
	if !minimized {
		rt.activeGame = slotHwnd
		if pid != 0 {
			rt.lastFocusedPID = pid
		}
		if !swapping {
			rt.coverMode = false
		}
	}
	rt.mu.Unlock()

	if hwnd == 0 {
		return 0
	}
	if minimized || isIconic(hwnd) {
		// 最小化后的 800ms 保护期内，忽略系统把焦点顺延给尚未缩下的游戏窗口，直接压回最小化不反弹。
		if !minAt.IsZero() && time.Since(minAt) < 800*time.Millisecond {
			if frameAlive(fgHwnd) {
				wallShowWindowAsync.Call(fgHwnd, wallSwShowMinNoActive)
			}
			return 0
		}
		// 超过保护期后用户确实通过 Alt+Tab 主动切回了某游戏：无焦点恢复容器以免只见游戏不见边框。
		if isIconic(fgHwnd) {
			return 0
		}
		procShowWindow.Call(hwnd, dockSwShowNoActivate)
		rt.mu.Lock()
		rt.minimized = false
		rt.activeGame = slotHwnd
		if pid != 0 {
			rt.lastFocusedPID = pid
		}
		rt.coverMode = false
		rt.mu.Unlock()
	}
	if cover && !swapping && wv != nil {
		wv.Dispatch(func() {
			wv.Eval("window.__dockCloseMenus && window.__dockCloseMenus()")
		})
	}
	if swapping {
		return 0
	}
	byUserClick := isMainSlotHwnd && ActivatedByUserClick(fgHwnd)
	// 若为用户点击触发潜在自动切主位，避让旧小矩形的异步 SetWindowPos，防止与新大主区尺寸竞态。
	if isMainSlotHwnd && sl.visible && !byUserClick {
		if cur, okG := getWindowRect(fgHwnd); okG && rectDriftExceeds(cur, sl.screenRc, 4) {
			dockApplyWindowRect(fgHwnd, sl.screenRc, !dockSizeDriftExceeds(cur, sl.screenRc, 2))
		}
	}
	// 容器内游戏共享统一层级：只要整组完整紧贴（!broken），切焦点/冥想多窗请求输入完全不重排 Z 序。
	// 仅在跨应用返回导致外部窗口夹在中间（broken==true）时才整体拉齐整组。
	if len(slotsCopy) > 0 {
		vis, allOwn, ownPIDs := dockBuildOwnSets(hwnd, slotsCopy)
		if broken, _, _ := dockZOrderHealth(hwnd, vis, allOwn, ownPIDs); broken {
			rt.syncAttachedZOrder(slotHwnd, dockSyncFromGameForeground)
		}
	}
	if shouldNotifyFocus {
		byUser := "false"
		if byUserClick {
			byUser = "true"
		}
		pidStr := formatUint32(pid)
		wv.Dispatch(func() {
			wv.Eval("window.__dockOnGameFocused && window.__dockOnGameFocused(" + pidStr + "," + byUser + ")")
		})
	}
	return 0
})

func formatUint32(v uint32) string {
	if v == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// OpenDockWebView 以独立进程运行单个 IDEA 式 WebView2 完整实心容器窗口。
func OpenDockWebView(opts DockWebViewOptions) error {
	if opts.URL == "" {
		return errors.New("OpenDockWebView 缺少 URL")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_, _ = enterPhysicalPixels()

	w, h := opts.W, opts.H
	if w < 480 {
		w = 1280
	}
	if h < 320 {
		h = 760
	}
	title := opts.Title
	if title == "" {
		title = "游戏容器"
	}

	rt := &dockHostRuntime{
		byHwnd:   map[uintptr]int{},
		dockID:   opts.DockID,
		closeAPI: dockCloseEndpoint(opts.URL),
	}
	activeDockHostMu.Lock()
	activeDockHost = rt
	activeDockHostMu.Unlock()
	defer func() {
		rt.releaseAllTracked()
		activeDockHostMu.Lock()
		if activeDockHost == rt {
			activeDockHost = nil
		}
		activeDockHostMu.Unlock()
	}()

	// 父进程退出看护：主界面关闭或崩溃时恢复最小化游戏并退出，绝不残留孤儿进程。
	if ppid := os.Getppid(); ppid > 0 {
		go func(parentPID int) {
			if ph, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(parentPID)); err == nil {
				defer windows.CloseHandle(ph)
				_, _ = windows.WaitForSingleObject(ph, windows.INFINITE)
				rt.releaseAllTracked()
				os.Exit(0)
			}
		}(ppid)
	}

	dataPath := filepath.Join(filepath.Clean(opts.DataRoot), "webview-dock", safeDockDirName(opts.DockID))
	wv := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		DataPath:  dataPath,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  uint(w),
			Height: uint(h),
			Center: false,
		},
	})
	if wv == nil {
		return errors.New("创建 WebView2 容器窗口失败")
	}
	defer wv.Destroy()

	hwnd := uintptr(wv.Window())
	rt.mu.Lock()
	rt.hwnd = hwnd
	rt.wv = wv
	rt.lastWinX = int32(opts.X)
	rt.lastWinY = int32(opts.Y)
	rt.lastWinW = int32(w)
	rt.lastWinH = int32(h)
	rt.mu.Unlock()

	applyDarkFrame(hwnd)
	MakeBorderless(hwnd)
	// 强制显式显示并精准落位，避免 STARTUPINFO 或初始样式导致窗口隐身或 WebView2 视口未对齐无边框客户区。
	procShowWindow.Call(hwnd, dockSwShow)
	procSetWindowPos.Call(hwnd, 0, uintptr(int32(opts.X)), uintptr(int32(opts.Y)), uintptr(int32(w)), uintptr(int32(h)), swpShowWindow)
	var cr windowRect
	if ret, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr))); ret != 0 && cr.right > 0 && cr.bottom > 0 {
		lp := uintptr(uint32(cr.right)&0xFFFF | uint32(cr.bottom)<<16)
		procPostMessageW.Call(hwnd, wmSizeWin, 0 /*SIZE_RESTORED*/, lp)
	}
	// 严禁给 WebView2 设 WM_SETICON（会导致 2~3 秒后静默崩溃），图标由内嵌 rsrc.syso 提供。
	procSetWindowSubclass.Call(hwnd, dockHostSubclassCb, dockSubclassID, 0)
	rt.enableTaskbarPreview()

	fgHook, _, _ := procSetWinEventHook.Call(EvSystemForeground, EvSystemForeground, 0, dockHostFgHookCb, 0, 0, 0)
	if fgHook != 0 {
		defer procUnhookWinEvent.Call(fgHook)
	}
	// 层叠关系与槽位矩形看门狗（200ms）+ 任务栏预览刷新心跳
	watchStop := make(chan struct{})
	defer close(watchStop)
	go rt.zOrderWatch(watchStop)

	_ = wv.Bind("__dockStartDrag", func() {
		rt.startDrag()
	})
	// 下拉菜单/弹窗开 / 关：先截帧占位再盖住并提到游戏窗上面
	_ = wv.Bind("__dockSetCover", func(active bool) {
		rt.setCoverMode(active, false, true)
	})
	// 拖分隔条 / 调整中：抓取单帧冻结缩略图并覆盖在真窗上方，144Hz 实时跟随拉伸
	_ = wv.Bind("__dockSetMotion", func(active bool) {
		if active {
			rt.beginLiveResize()
		} else {
			rt.endLiveResize()
		}
	})
	// 页面边缘缩放条按下：自己跟光标改窗口矩形（见 startResize）
	_ = wv.Bind("__dockStartResize", func(edge string) {
		rt.startResize(edge)
	})
	_ = wv.Bind("__dockSyncSlots", func(payloadJSON string) {
		rt.syncSlots(payloadJSON)
	})
	_ = wv.Bind("__dockSyncSlotsAnimated", func(payloadJSON string, focusPid uint32) {
		rt.syncSlotsAnimated(payloadJSON, focusPid)
	})
	_ = wv.Bind("__dockCloseWithGames", func() {
		rt.closeDockHostWithGames()
	})
	_ = wv.Bind("__dockSetTitle", func(newTitle string) {
		if p, err := syscall.UTF16PtrFromString(newTitle); err == nil {
			_, _, _ = procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(p)))
		}
	})
	_ = wv.Bind("__dockFocusGame", func(pid uint32) {
		rt.focusGame(pid)
	})
	_ = wv.Bind("__dockControl", func(action string) {
		switch action {
		case "min":
			rt.cancelSwapAnim()
			rt.cacheTaskbarPreviewBeforeMinimize()
			rt.mu.Lock()
			rt.minimized = true
			rt.minimizedAt = time.Now()
			hwnds := make([]uintptr, 0, len(rt.slots))
			for _, sl := range rt.slots {
				if sl.hwnd != 0 {
					hwnds = append(hwnds, sl.hwnd)
				}
			}
			rt.mu.Unlock()
			for _, gh := range hwnds {
				if frameAlive(gh) {
					wallShowWindowAsync.Call(gh, wallSwShowMinNoActive)
				}
			}
			procShowWindow.Call(hwnd, swMinimize)
		case "max":
			if z, _, _ := procIsZoomed.Call(hwnd); z != 0 {
				procShowWindow.Call(hwnd, swRestore)
			} else {
				procShowWindow.Call(hwnd, swMaximize)
			}
		case "close":
			// 页面点 ✕：它已经先调过 /api/dock/close-container（连带关游戏），
			// 这条 WM_CLOSE 只负责把窗口关掉，不要再绕一次登录器。
			rt.closeRequested.Store(true)
			rt.releaseAllTracked()
			procPostMessageW.Call(hwnd, wmClose, 0, 0)
		}
	})
	// __dockSetWindowRect 程序化改容器窗口矩形（外部 --ctl dock-rect → 主进程 HTTP →
	// 容器页转发到这里）。物理像素；小于最小尺寸的钳到最小尺寸。
	_ = wv.Bind("__dockSetWindowRect", func(x, y, w, h int) {
		w = max(dockMinWinW, w)
		h = max(dockMinWinH, h)
		// 最大化着就先还原，否则 SetWindowPos 改不动尺寸
		if z, _, _ := procIsZoomed.Call(hwnd); z != 0 {
			procShowWindow.Call(hwnd, swRestore)
		}
		// 先立「调整中」再动；结束时通知页面重新同步槽位
		rt.setCoverMode(true, true, false)
		procSetWindowPos.Call(hwnd, 0, uintptr(int32(x)), uintptr(int32(y)), uintptr(int32(w)), uintptr(int32(h)), swpNoZOrder|swpNoActivate)
		rt.mu.Lock()
		rt.lastWinX = int32(x)
		rt.lastWinY = int32(y)
		rt.lastWinW = int32(w)
		rt.lastWinH = int32(h)
		rt.mu.Unlock()
		rt.setCoverMode(false, true, false)
	})

	wv.Navigate(opts.URL)
	wv.Run()
	return nil
}
