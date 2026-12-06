package win

import (
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

var autoEnterSuppress atomic.Bool

// SetAutoEnterSuppress 在自动进入点击期间抑制独立小窗的激活自动切主位。
func SetAutoEnterSuppress(on bool) {
	autoEnterSuppress.Store(on)
}

// —— 激活自动切主位（决策层） ——
//
// 场景：多开时用户常在两三个窗口之间来回操作。主位（暖琥珀金 + 实心 ★，
// 见 frame.go）是"常驻主看板"，辅位是轮换位。手动点 ★ 能换位，但每换一次
// 都得停下手里的操作去点标题栏，很打断。这里把"换位决策"自动化：
//
//   · 辅位被切到前台 → 防抖到期后把它提拔成主位；
//   · 被顶掉的是"最久没被看过的主位"（LRU）——刚看过的主位不动，
//     这样两个常用窗口不会互相挤来挤去。
//
// 为什么要防抖：Alt+Tab 一路划过去，中间每个窗口都会短暂成为前台。立刻
// 换位会让主位连跳好几次。防抖只保留最后一次激活（pendingPID），并在到期
// 时用 IsForeground 复核它是否仍在前台——"路过"的窗口不会被误判。
//
// 为什么把决策单独拎出来：真实运行时换位要跨进程移动窗口、改标题栏高亮、
// 调 Z 序（这些都在 app 层），单测里做不了。控制器只做"该换谁"的判断，
// 动作通过 ApplySwap 注入；测试注入 mock 就能把 LRU、防抖、复核全验清楚。

// defaultSwapDebounce 默认防抖时长：比 Alt+Tab 的按键间隔长，比"用户真的
// 停在这个窗口上"短。
const defaultSwapDebounce = 250 * time.Millisecond

// SwapSlot 一个参与主位轮换的窗口槽位。
type SwapSlot struct {
	PID        uint32     // 目标游戏进程
	AccountKey string     // 账号标识（业务层用它把槽位对回账号）
	Rect       TargetRect // 该槽位当前的目标矩形（含 ZOrder）
	IsPrimary  bool       // 是否主位
	LastActive time.Time  // 最近一次成为前台（或被置主）的时刻，LRU 依据
}

// FocusSwapController 主位轮换控制器。零值不可用，请用 NewFocusSwapController。
type FocusSwapController struct {
	// AutoSwap 辅位激活后是否自动换成主位（关掉后只有点 ★ 才换）。
	AutoSwap bool
	// Debounce 激活后等多久再换；<=0 时按 defaultSwapDebounce 处理。
	Debounce time.Duration
	// ApplySwap 真正执行换位的回调：入参 (新主位, 新辅位)，两者都已经带着
	// 换好的 Rect/IsPrimary。真实运行时在这里移窗口、改高亮、调 Z 序；
	// 测试时注入 mock 记录调用。
	ApplySwap func(a, b SwapSlot)
	// IsForeground 防抖到期时的复核：该 pid 是否仍在前台。nil 视为仍在前台。
	IsForeground func(pid uint32) bool

	mu      sync.Mutex
	slots   []SwapSlot
	pending uint32      // 挂起的待提拔 pid（0 = 没有）
	timer   *time.Timer // 防抖定时器
	stopped bool
}

// NewFocusSwapController 建控制器。slots 会被复制一份，外部后续改动不影响内部状态。
func NewFocusSwapController(slots []SwapSlot, autoSwap bool, apply func(a, b SwapSlot)) *FocusSwapController {
	return &FocusSwapController{
		AutoSwap:  autoSwap,
		Debounce:  defaultSwapDebounce,
		ApplySwap: apply,
		slots:     append([]SwapSlot(nil), slots...),
	}
}

// Slots 返回槽位快照（业务层读"谁是主位/在哪"用，改不到内部状态）。
func (c *FocusSwapController) Slots() []SwapSlot {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]SwapSlot(nil), c.slots...)
}

// SetAutoSwap 运行期开关自动换位（用户改设置时调）。
func (c *FocusSwapController) SetAutoSwap(on bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.AutoSwap = on
	if !on {
		c.cancelPendingLocked() // 关掉就把挂起的那次丢掉，别等它到期再换
	}
	c.mu.Unlock()
}

// OnActivated 某个窗口成了前台（app 层从 frame 钩子 OnActivated 转进来）。
//
// 主位 → 只刷新活跃时间，把"该被换掉"的顺序往后推；
// 辅位且开着自动换位 → 起/重置防抖定时器，到期后复核并交换。
func (c *FocusSwapController) OnActivated(pid uint32) {
	if c == nil || pid == 0 || autoEnterSuppress.Load() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	i, ok := c.indexLocked(pid)
	if !ok {
		return // 不在名单里的进程（登录器自己、mpay 弹窗等）直接忽略
	}
	if c.slots[i].IsPrimary {
		c.slots[i].LastActive = time.Now()
		return
	}
	if !c.AutoSwap {
		return
	}
	c.scheduleLocked(pid)
}

// PinPrimary 手动置主（点了标题栏 ★）。无视 AutoSwap，立刻取消挂起防抖并交换；
// 若它已经是主位，只刷新活跃时间。
func (c *FocusSwapController) PinPrimary(pid uint32) {
	if c == nil || pid == 0 {
		return
	}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.cancelPendingLocked()
	apply := c.ApplySwap
	// 手动点 ★ 是明确意图，不看前台状态（用户可能刚点了按钮，焦点在框窗上）
	a, b, ok := c.swapLocked(pid, false)
	c.mu.Unlock()
	if ok && apply != nil {
		apply(a, b)
	}
}

// Stop 停止挂起的防抖并清理状态（控制器换掉/退出前调，避免定时器回调打到已废弃的状态）。
func (c *FocusSwapController) Stop() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	c.cancelPendingLocked()
}

// indexLocked 按 pid 找槽位下标（需持锁）。
func (c *FocusSwapController) indexLocked(pid uint32) (int, bool) {
	for i := range c.slots {
		if c.slots[i].PID == pid {
			return i, true
		}
	}
	return -1, false
}

// scheduleLocked 起/重置防抖定时器，只保留最后一次激活的 pid（需持锁）。
func (c *FocusSwapController) scheduleLocked(pid uint32) {
	if c.timer != nil {
		c.timer.Stop()
	}
	c.pending = pid
	d := c.Debounce
	if d <= 0 {
		d = defaultSwapDebounce
	}
	// 到期只处理自己那一次：pending 变了（后续激活/手动置主/Stop）就作废
	c.timer = time.AfterFunc(d, func() { c.fireDebounced(pid) })
}

// fireDebounced 防抖到期：复核前台状态后交换（定时器 goroutine）。
func (c *FocusSwapController) fireDebounced(pid uint32) {
	c.mu.Lock()
	if c.stopped || c.pending != pid {
		c.mu.Unlock()
		return
	}
	c.pending = 0
	c.timer = nil
	apply := c.ApplySwap
	a, b, ok := c.swapLocked(pid, true)
	c.mu.Unlock()
	if ok && apply != nil {
		apply(a, b)
	}
}

// swapLocked 内部交换逻辑：把 pid 这个辅位换成主位，顶掉 LRU 主位。
// 返回 (新主位, 新辅位)；pid 已是主位 / 不在名单 / 复核不过 / 没有主位时返回 ok=false。
// 需持锁；ApplySwap 由调用方在释放锁之后调（回调里可能要等跨进程窗口操作，不能占着锁）。
func (c *FocusSwapController) swapLocked(pid uint32, checkForeground bool) (SwapSlot, SwapSlot, bool) {
	i, ok := c.indexLocked(pid)
	if !ok {
		return SwapSlot{}, SwapSlot{}, false
	}
	if c.slots[i].IsPrimary {
		// 主位自己再次激活：只刷新活跃时间，绝不能自己换自己
		c.slots[i].LastActive = time.Now()
		return SwapSlot{}, SwapSlot{}, false
	}
	if checkForeground && c.IsForeground != nil && !c.IsForeground(pid) {
		return SwapSlot{}, SwapSlot{}, false // 只是路过（防抖到期时已经不是前台了）
	}
	pi := c.lruPrimaryLocked()
	if pi < 0 {
		return SwapSlot{}, SwapSlot{}, false // 没有主位可顶
	}
	// 交换矩形与主位标记：两个窗口换到对方的位置，主位身份跟着换
	aux, prim := c.slots[i], c.slots[pi]
	aux.Rect, prim.Rect = prim.Rect, aux.Rect
	aux.IsPrimary, prim.IsPrimary = true, false
	aux.LastActive = time.Now() // 新主位：从现在开始算活跃
	// 新辅位保留自己原来的 LastActive：它不再参与 LRU 排序，等下次被激活时刷新
	c.slots[i], c.slots[pi] = aux, prim
	return aux, prim, true
}

// lruPrimaryLocked 在所有主位里挑 LastActive 最早的那个（需持锁）。
// 时间相同（多为零值）时按槽位下标取第一个，保证行为可预期。
func (c *FocusSwapController) lruPrimaryLocked() int {
	best := -1
	for i := range c.slots {
		if !c.slots[i].IsPrimary {
			continue
		}
		if best < 0 || c.slots[i].LastActive.Before(c.slots[best].LastActive) {
			best = i
		}
	}
	return best
}

// cancelPendingLocked 取消挂起的防抖（需持锁）。
func (c *FocusSwapController) cancelPendingLocked() {
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.pending = 0
}

// —— 全局控制器（app 层建好塞进来，frame 钩子只认这两个入口）——

var (
	activeFocusSwapMu sync.RWMutex
	activeFocusSwap   *FocusSwapController
)

// SetActiveFocusSwap 设为当前生效的控制器（先 Stop 旧的再替换，避免旧的定时器
// 到期后对着已经废弃的槽位换位）。
func SetActiveFocusSwap(ctrl *FocusSwapController) {
	activeFocusSwapMu.Lock()
	old := activeFocusSwap
	activeFocusSwap = ctrl
	activeFocusSwapMu.Unlock()
	if old != nil && old != ctrl {
		old.Stop()
	}
}

// ClearActiveFocusSwap 摘掉当前控制器并停止它（退出/关掉自动换位时调）。
func ClearActiveFocusSwap() {
	activeFocusSwapMu.Lock()
	old := activeFocusSwap
	activeFocusSwap = nil
	activeFocusSwapMu.Unlock()
	if old != nil {
		old.Stop()
	}
}

// currentFocusSwap 取当前控制器（可能为 nil）。
func currentFocusSwap() *FocusSwapController {
	activeFocusSwapMu.RLock()
	defer activeFocusSwapMu.RUnlock()
	return activeFocusSwap
}

// TriggerPinPrimary 手动置主入口：frame 钩子 OnPinPrimary 直接转给它。
func TriggerPinPrimary(pid uint32) {
	if c := currentFocusSwap(); c != nil {
		c.PinPrimary(pid)
	}
}

// NotifyWindowActivated 窗口激活入口：frame 钩子 OnActivated 直接转给它。
func NotifyWindowActivated(pid uint32) {
	if c := currentFocusSwap(); c != nil {
		c.OnActivated(pid)
	}
}

// —— 前台切换的来源判定 ——

// userClickActivation 判定「窗口刚被切到前台」是不是用户拿鼠标左键点了它：
// 此刻左键按着，且光标落在这个窗口的矩形里。入参由调用方取好，方便单测。
//
// 为什么要判：多开启动的过程里前台会不停地换——登录器的自动进入要把每个
// 游戏窗提前台再点登录（ClickClientPoint：先 SetForegroundWindow，210ms 后
// 才按键），客户端加载完也会自己冒出来。这些都不是用户在操作，却同样触发
// EVENT_SYSTEM_FOREGROUND；照着它们切主位，启动一轮下来主位就落到最后
// 冒出来的那个号上。真人点窗口时按键按住几十到一百多毫秒，前台切换发生在
// 按下后几毫秒内，钩子回调跑的时候左键还按着；合成点击的「提前台」与
// 「按键」隔着 210ms，回调跑到时左键是松开的。
func userClickActivation(lbDown bool, cursor point, hasCursor bool, r windowRect) bool {
	if !lbDown || !hasCursor {
		return false
	}
	return cursor.X >= r.left && cursor.X < r.right && cursor.Y >= r.top && cursor.Y < r.bottom
}

// ActivatedByUserClick 现场取左键状态、光标位置与窗口矩形，判定见 userClickActivation。
func ActivatedByUserClick(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	k, _, _ := procGetAsyncKeyState.Call(vkLButton)
	lbDown := k&0x8000 != 0
	var pt point
	if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
		return lbDown
	}
	rc, ok := getWindowRect(hwnd)
	if !ok {
		return lbDown // 窗口矩形读不到（刚销毁 / 无权限）：只看左键
	}
	return userClickActivation(lbDown, pt, true, rc)
}
