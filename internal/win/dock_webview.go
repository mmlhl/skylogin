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
	wmDockWindowPosChanging uintptr = 0x0046
	wmDockWindowPosChanged  uintptr = 0x0047
	gwHwndNext              uintptr = 2

	dockSwpAsyncMoveOnly uintptr = swpNoSize | swpNoZOrder | swpNoActivate | swpNoSendChanging | swpAsyncWindowPos
	dockSwpAsyncResize   uintptr = swpNoZOrder | swpNoActivate | swpNoSendChanging | swpAsyncWindowPos
	dockSwpAsyncZOnly    uintptr = swpNoMove | swpNoSize | swpNoActivate | swpNoSendChanging | swpAsyncWindowPos
)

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
	mu              sync.Mutex
	hwnd            uintptr
	wv              webview2.WebView
	coverMode       bool
	minimized       bool
	dragBusy        bool
	inInternalZSync atomic.Bool
	slots           []dockAttachedSlot
	byHwnd          map[uintptr]int
	activeGame      uintptr
	lastFocusedPID  uint32
	lastWinX        int32
	lastWinY        int32
	lastWinW        int32
	lastWinH        int32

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

func (rt *dockHostRuntime) syncAttachedZOrder(leadGame uintptr, fromForeground bool) {
	rt.mu.Lock()
	hwnd := rt.hwnd
	cover := rt.coverMode
	minimized := rt.minimized
	if hwnd == 0 || cover || minimized {
		rt.mu.Unlock()
		return
	}
	vis, col := rt.visibleAndCollapsedListsLocked()
	if leadGame == 0 {
		leadGame = rt.activeGame
	}
	rt.mu.Unlock()

	expectedFront := buildDockZOrder(hwnd, vis, leadGame)
	if len(expectedFront) == 0 {
		return
	}
	fullExpected := make([]uintptr, 0, len(expectedFront)+len(col))
	fullExpected = append(fullExpected, expectedFront...)
	fullExpected = append(fullExpected, col...)

	if checkZOrderChainAligned(fullExpected) {
		return
	}

	visOrdered := expectedFront[:len(expectedFront)-1]
	rt.inInternalZSync.Store(true)
	defer rt.inInternalZSync.Store(false)

	if fromForeground && leadGame != 0 {
		// 路径 A：leadGame 刚成为前台且已位于 Z 序最前；把容器同步放到 leadGame 正下方，
		// 其余可见游戏按逆序以 leadGame 为固定锚点异步插入（落在 leadGame 与容器之间）。
		_, _, _ = procSetWindowPos.Call(hwnd, leadGame, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
		for i := len(visOrdered) - 1; i >= 0; i-- {
			gh := visOrdered[i]
			if gh != leadGame {
				_, _, _ = procSetWindowPos.Call(gh, leadGame, 0, 0, 0, 0, dockSwpAsyncZOnly)
			}
		}
	} else {
		// 路径 B：以容器 hwnd 为基准，绝不把 hwnd 插到异步游戏窗后面；
		// 从容器上方的稳定锚点起，按逆序把所有可见游戏全部插在 anchor 与 hwnd 之间。
		anchor := nonTopmostInsertAnchor(hwnd)
		for i := len(visOrdered) - 1; i >= 0; i-- {
			_, _, _ = procSetWindowPos.Call(visOrdered[i], anchor, 0, 0, 0, 0, dockSwpAsyncZOnly)
		}
	}

	for i := len(col) - 1; i >= 0; i-- {
		_, _, _ = procSetWindowPos.Call(col[i], hwnd, 0, 0, 0, 0, dockSwpAsyncZOnly)
	}
}

// setCoverMode 盖住模式开关。标志为真期间 syncAttachedZOrder 不干活（不跟正在进行的
// 调整抢层叠关系）。
//
// raise = true（页面的下拉菜单打开）：把容器底窗提到本组游戏窗上面，菜单才露得出来。
// raise = false（拖分隔条 / 窗口缩放 / 程序化改矩形）：只立标志、不动层叠关系——
// 游戏窗留在页面上面，用户边拖边看得到游戏画面，松手后页面重新同步槽位。
func (rt *dockHostRuntime) setCoverMode(active bool, notifyJS bool, raise bool) {
	rt.mu.Lock()
	changed := rt.coverMode != active
	rt.coverMode = active
	hwnd := rt.hwnd
	wv := rt.wv
	activeGame := rt.activeGame
	rt.mu.Unlock()

	if hwnd == 0 {
		return
	}
	if active {
		if changed && raise {
			// Cover Mode：仅本进程 1 次本地 SetWindowPos 将实心容器盖到最前，0 跨进程调用。
			// 插入点取「最高的本组游戏窗上面」；原来取「容器上方最近的非置顶窗」，
			// 而那正是垫在最下面的游戏窗，容器原地不动，顶栏的下拉菜单被游戏画面盖住。
			if anchor, need := rt.coverInsertAnchor(); need {
				rt.inInternalZSync.Store(true)
				_, _, _ = procSetWindowPos.Call(hwnd, anchor, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
				rt.inInternalZSync.Store(false)
			}
		}
	} else {
		rt.syncAttachedZOrder(activeGame, false)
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
// 2) 抬起实心容器底窗盖住游戏（Cover Mode）；
// 3) 若 parkGames=true（容器自身缩小时防真窗露边），异步将真窗停放到屏幕外，松手后 syncSlots 自动贴回。
func (rt *dockHostRuntime) beginLiveResize(parkGames bool) {
	snapJSON := rt.captureVisibleSlotSnapshots()
	rt.mu.Lock()
	wv := rt.wv
	var parkTargets []dockAttachedSlot
	if parkGames {
		for _, sl := range rt.slots {
			if sl.visible && sl.hwnd != 0 && frameAlive(sl.hwnd) {
				parkTargets = append(parkTargets, sl)
			}
		}
	}
	rt.mu.Unlock()

	if wv != nil && snapJSON != "" && snapJSON != "{}" {
		wv.Dispatch(func() {
			wv.Eval("window.__dockSetSnapshots && window.__dockSetSnapshots(" + snapJSON + ")")
		})
	}
	rt.setCoverMode(true, true, true)
	for _, sl := range parkTargets {
		parkGameOffscreen(sl.hwnd, sl.screenRc)
	}
}

// endLiveResize 结束缩放/分隔条调整，通知页面同步新槽位并将真窗贴回新矩形。
func (rt *dockHostRuntime) endLiveResize() {
	rt.setCoverMode(false, true, false)
}

// releaseAllTracked 容器关闭或宿主退出时，确保恢复最小化/停放的游戏窗及任务栏入口。
func (rt *dockHostRuntime) releaseAllTracked() {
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

func (rt *dockHostRuntime) syncSlots(payloadJSON string) {
	var p dockSyncPayload
	if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
		return
	}

	rt.mu.Lock()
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
	// 优先以客户区物理坐标 (ClientToScreen + GetClientRect) 对齐 WebView2 的 innerWidth/innerHeight，
	// 避免无边框/DWM 阴影或异步切换导致 GetWindowRect 与实际 WebView2 客户区产生像素偏差。
	var wr windowRect
	var cr windowRect
	var origin point
	if r1, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr))); r1 != 0 && cr.right > cr.left && cr.bottom > cr.top {
		if r2, _, _ := procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&origin))); r2 != 0 {
			wr = windowRect{
				left:   origin.X,
				top:    origin.Y,
				right:  origin.X + cr.right,
				bottom: origin.Y + cr.bottom,
			}
		}
	}
	if wr.right <= wr.left || wr.bottom <= wr.top {
		var ok bool
		wr, ok = getWindowRect(hwnd)
		if !ok {
			return
		}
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
			gh = MainWindowOfPID(sl.PID)
		}
		if gh == 0 || !frameAlive(gh) {
			continue
		}
		prev, hasP := oldSlots[gh]
		if !hasP {
			// 首次纳管时复核一次最大主窗口，避免把 MPAY_LOGIN_NOTICE 模态框误当成游戏主窗。
			if mainH := MainWindowOfPID(sl.PID); mainH != 0 && mainH != gh && WindowUsableForDock(mainH, sl.PID) {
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
				} else {
					needMove, sizeChanged := computeDockSlotMoveAction(rs.prev.screenRc, targetScreen, rs.hasP && rs.prev.visible)
					if needMove {
						if sizeChanged {
							_, _, _ = procSetWindowPos.Call(rs.hwnd, 0, uintptr(targetScreen.left), uintptr(targetScreen.top), uintptr(gw), uintptr(gh), dockSwpAsyncResize)
						} else {
							_, _, _ = procSetWindowPos.Call(rs.hwnd, 0, uintptr(targetScreen.left), uintptr(targetScreen.top), 0, 0, dockSwpAsyncMoveOnly)
						}
					} else if cur, okG := getWindowRect(rs.hwnd); okG && rectDriftExceeds(cur, targetScreen, 4) {
						// 若游戏引擎自弹回默认尺寸，异步吸回目标吸附矩形
						_, _, _ = procSetWindowPos.Call(rs.hwnd, 0, uintptr(targetScreen.left), uintptr(targetScreen.top), uintptr(gw), uintptr(gh), dockSwpAsyncResize)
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
				gw := targetCol.right - targetCol.left
				gh := targetCol.bottom - targetCol.top
				if sizeChanged || !rs.hasP {
					_, _, _ = procSetWindowPos.Call(rs.hwnd, 0, uintptr(targetCol.left), uintptr(targetCol.top), uintptr(gw), uintptr(gh), dockSwpAsyncResize)
				} else {
					_, _, _ = procSetWindowPos.Call(rs.hwnd, 0, uintptr(targetCol.left), uintptr(targetCol.top), 0, 0, dockSwpAsyncMoveOnly)
				}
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
	rt.mu.Unlock()

	if !cover && !minimized {
		rt.syncAttachedZOrder(activeGame, false)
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

			rt.syncAttachedZOrder(activeGame, false)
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
		rt.beginLiveResize(true)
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

// zOrderWatch 每秒对一遍层叠关系。没在盖住 / 拖动 / 最小化时，容器底窗不该压在任何
// 可见游戏窗上面：压住了 = 游戏画面被页面挡住、点游戏被页面吃掉（用户看到的就像
// "有东西挡着鼠标"）。发现就按正常顺序归位；正常时这一步什么都不做。
func (rt *dockHostRuntime) zOrderWatch(stop <-chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		rt.mu.Lock()
		hwnd := rt.hwnd
		if hwnd == 0 || rt.coverMode || rt.minimized || rt.dragBusy {
			rt.mu.Unlock()
			continue
		}
		vis, _ := rt.visibleAndCollapsedListsLocked()
		rt.mu.Unlock()
		if containerAboveAnyGame(hwnd, vis) {
			rt.syncAttachedZOrder(0, false)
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
		case wmDockWindowPosChanging:
			if lparam != 0 {
				wp := (*frameWindowPos)(unsafe.Pointer(lparam))
				if wp.flags&swpNoZOrder == 0 && wp.hwndInsertAfter == 0 {
					rt.mu.Lock()
					cover := rt.coverMode
					minimized := rt.minimized
					vis, _ := rt.visibleAndCollapsedListsLocked()
					rt.mu.Unlock()
					if !cover && !minimized && len(vis) > 0 && isGroupFrontmost(hwnd, vis) {
						wp.hwndInsertAfter = vis[len(vis)-1]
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
				rt.mu.Unlock()

				if !dragBusy && !cover && !minimized {
					moved := wp.flags&swpNoMove == 0 && (wp.x != prevX || wp.y != prevY)
					sameSize := wp.flags&swpNoSize != 0 || (wp.cx == prevW && wp.cy == prevH)
					if moved && sameSize {
						rt.panAttachedGames(wp.x, wp.y)
					}
					if wp.flags&swpNoZOrder == 0 {
						rt.syncAttachedZOrder(activeGame, false)
					}
				}
			}
		case wmFrameEnterSizeMove:
			rt.beginLiveResize(true)
		case wmFrameExitSizeMove:
			rt.endLiveResize()
		case wmActivateWin:
			// 容器失去激活（用户去点别的窗口了）：下拉菜单不能留着。盖住模式下页面压在
			// 游戏窗上面，菜单开着时点游戏区域会被页面吃掉，看起来像有东西挡着鼠标。
			if wparam&0xFFFF == 0 {
				rt.mu.Lock()
				cover := rt.coverMode
				menuWv := rt.wv
				rt.mu.Unlock()
				if cover {
					rt.setCoverMode(false, false, false)
					if menuWv != nil {
						menuWv.Dispatch(func() {
							menuWv.Eval("window.__dockCloseMenus && window.__dockCloseMenus()")
						})
					}
				}
			}
		case wmSizeWin:
			if wparam == sizeMinimized {
				rt.mu.Lock()
				rt.minimized = true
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
	if !ok || idx < 0 || idx >= len(rt.slots) {
		rt.mu.Unlock()
		return 0
	}
	sl := rt.slots[idx]
	cover := rt.coverMode
	minimized := rt.minimized
	hwnd := rt.hwnd
	wv := rt.wv
	lastFocused := rt.lastFocusedPID
	rt.activeGame = fgHwnd
	if sl.pid != 0 {
		rt.lastFocusedPID = sl.pid
	}
	rt.coverMode = false
	rt.mu.Unlock()

	if minimized || hwnd == 0 {
		return 0
	}
	if cover && wv != nil {
		wv.Dispatch(func() {
			wv.Eval("window.__dockCloseMenus && window.__dockCloseMenus()")
		})
	}
	if sl.visible {
		if cur, okG := getWindowRect(fgHwnd); okG && rectDriftExceeds(cur, sl.screenRc, 4) {
			gw := sl.screenRc.right - sl.screenRc.left
			gh := sl.screenRc.bottom - sl.screenRc.top
			if gw > 20 && gh > 20 {
				_, _, _ = procSetWindowPos.Call(fgHwnd, 0, uintptr(sl.screenRc.left), uintptr(sl.screenRc.top), uintptr(gw), uintptr(gh), dockSwpAsyncResize)
			}
		}
	}
	rt.syncAttachedZOrder(fgHwnd, true)
	if wv != nil && sl.pid != 0 && sl.pid != lastFocused {
		// 第二个参数 = 是不是用户拿鼠标点了这个游戏窗口（见 ActivatedByUserClick）。
		// 启动期登录器自动进入的「提前台再点登录」、客户端自己冒出来也会走到这里，
		// 页面只对用户点击做自动切主位。
		byUser := "false"
		if ActivatedByUserClick(fgHwnd) {
			byUser = "true"
		}
		pid := sl.pid
		wv.Dispatch(func() {
			wv.Eval("window.__dockOnGameFocused && window.__dockOnGameFocused(" + formatUint32(pid) + "," + byUser + ")")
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

	fgHook, _, _ := procSetWinEventHook.Call(EvSystemForeground, EvSystemForeground, 0, dockHostFgHookCb, 0, 0, 0)
	if fgHook != 0 {
		defer procUnhookWinEvent.Call(fgHook)
	}
	// 层叠关系看门狗：容器窗口意外压到游戏窗上面时自己归位
	watchStop := make(chan struct{})
	defer close(watchStop)
	go rt.zOrderWatch(watchStop)

	_ = wv.Bind("__dockStartDrag", func() {
		rt.startDrag()
	})
	// 下拉菜单开 / 关：盖住并提到游戏窗上面（见 setCoverMode 的 raise）
	_ = wv.Bind("__dockSetCover", func(active bool) {
		rt.setCoverMode(active, false, true)
	})
	// 拖分隔条 / 调整中：抓取单帧冻结缩略图并覆盖在真窗上方，144Hz 实时跟随拉伸
	_ = wv.Bind("__dockSetMotion", func(active bool) {
		if active {
			rt.beginLiveResize(false)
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
	_ = wv.Bind("__dockSetTitle", func(newTitle string) {
		if p, err := syscall.UTF16PtrFromString(newTitle); err == nil {
			_, _, _ = procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(p)))
		}
	})
	_ = wv.Bind("__dockFocusGame", func(pid uint32) {
		rt.mu.Lock()
		var target uintptr
		for _, sl := range rt.slots {
			if sl.pid == pid {
				target = sl.hwnd
				break
			}
		}
		rt.mu.Unlock()
		if target == 0 || !frameAlive(target) {
			target = MainWindowOfPID(pid)
		}
		if target == 0 || !frameAlive(target) {
			return
		}
		dockProcSetForeground.Call(target)
		// 用户点的是容器页里的标题条：光标不在游戏窗口里，前台钩子不会把它认成
		// 「点了游戏窗口」。这是明确意图，直接告诉页面是用户点的（页面只在开着
		// 自动切主位时才会换位）。
		wv.Dispatch(func() {
			wv.Eval("window.__dockOnGameFocused && window.__dockOnGameFocused(" + formatUint32(pid) + ",true)")
		})
	})
	_ = wv.Bind("__dockControl", func(action string) {
		switch action {
		case "min":
			rt.mu.Lock()
			rt.minimized = true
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
