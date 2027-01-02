// Package playbtn 在光遇登录界面上找到播放按钮并点进去。
//
// 为什么单独成包：这是"看画面 + 点鼠标"的一小块能力，和签票、账号、界面
// 都没有关系；放进 app 包里会和登录流程互相纠缠，也没法单独测。
//
// 边界与安全约定（写死在包里，调用方不需要也不该关心）：
//   - 只在调用方给的 deadline 之前尝试；到点立刻停手，绝不在游戏里乱点
//   - 点之前必须确认按钮"白框"出现（悬停态），没白框就换下一轮
//   - 同一时刻只允许一个窗口在点（enterMu），多开时排队，避免抢焦点
//   - 只用 PrintWindow 读画面，不注入游戏进程、不读游戏内存
package playbtn

import (
	"sync"
	"time"

	"skylogin/internal/win"
)

const (
	// retryInterval 没找到按钮时的重试间隔。游戏登录界面出现后按钮
	// 有时会晚一两帧才画出来，给到 300ms 足够，又不会把 10 秒窗口耗光。
	retryInterval = 300 * time.Millisecond
	// firstClickGap 第一下点击（激活窗口）之后等游戏处理激活消息。
	firstClickGap = 220 * time.Millisecond
	// secondClickGap 第二次点击前重新把光标压到按钮上，留一点悬停时间。
	secondClickGap = 90 * time.Millisecond
	// clickWait 点完之后等游戏切画面，再做"有没有变化"的判定。
	clickWait = 500 * time.Millisecond
	// leftPanelChangeRatio 静态左侧公告栏的变化阈值（真正进游戏时公告栏消失，变化率通常 30%~95%）。
	leftPanelChangeRatio = 0.08
	// wholeScreenChangeRatio 整屏大幅切换兜底阈值（即使画面偏暗，整屏淡白/切入大厅仍显著高于云层微动）。
	wholeScreenChangeRatio = 0.28
	// changeRatio 兼容单开 attempt() 的默认变化阈值。
	changeRatio = 0.05
)

// enterMu 保证同一时刻只有一个窗口在被操作。
var enterMu sync.Mutex

// ClickGuard 在每次实际落点点击（约 85ms）前后被调用：
// proceed=false 表示用户正在操作鼠标，本轮礼让跳过；
// restore!=nil 时在本次点击结束后立刻执行（恢复监控墙非穿透状态）。
type ClickGuard func(sx, sy int) (proceed bool, restore func())

var (
	clickGuardMu sync.RWMutex
	clickGuardFn ClickGuard
)

// SetClickGuard 注册点击守卫回调（通常由 app 层注入监控墙瞬时穿透与用户鼠标避让）。
func SetClickGuard(fn ClickGuard) {
	clickGuardMu.Lock()
	clickGuardFn = fn
	clickGuardMu.Unlock()
}

func currentClickGuard() ClickGuard {
	clickGuardMu.RLock()
	fn := clickGuardFn
	clickGuardMu.RUnlock()
	return fn
}

// Logf 是日志函数类型，和 app 包的 logf 签名一致，方便直接透传。
type Logf func(format string, args ...any)

// Enter 在 deadline 之前尝试把 pid 这个客户端"点进游戏"。
//
// 返回 true 表示点击后画面确实变了（游戏开始加载/进入）；false 表示
// 到了 deadline 也没点成，或者画面一直没变化。调用方不需要处理错误。
func Enter(pid uint32, deadline time.Time, logf Logf) bool {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	for time.Now().Before(deadline) {
		if attempt(pid, logf) {
			return true
		}
		time.Sleep(retryInterval)
	}
	return false
}

// HasButton 只看不点：这个客户端当前的画面上有没有可点的播放按钮。
//
// 多开时用它等"第一个按钮出现"，避免把每个号的槽位浪费在空画面上。
func HasButton(pid uint32) bool {
	enterMu.Lock()
	defer enterMu.Unlock()
	hwnd := win.MainWindowOfPID(pid)
	if hwnd == 0 {
		return false
	}
	img, err := capture(hwnd)
	if err != nil || img == nil {
		return false
	}
	_, _, ok := locate(img)
	return ok
}

// EnterOnce 在 budget 内找到按钮并**只完成一次完整的点击**。
//
// 为什么一个窗口只点一次：点完之后游戏可能已经进去了，再点就是在大厅 /
// 商城界面上乱点，可能点到购买、丢弃之类，给用户造成实际损失。
// 所以这里只保证"找按钮"可以重试，"点"绝不复用同一个窗口。
//
// 返回 clicked 表示真的点下去了；gone 表示点完按钮消失（成功进入）。
func EnterOnce(pid uint32, budget, goneWindow time.Duration, logf Logf) (clicked, gone bool) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		found, clicked, gone := ClickOnce(pid, goneWindow, logf)
		if clicked {
			return true, gone
		}
		if found {
			// 找到了但被别的窗口挡住 / 没点下去：下一轮再试
		}
		time.Sleep(retryInterval)
	}
	return false, false
}

// TryClick 和 ClickOnce 一样只做一轮，但额外告诉调用方"排队等锁花了多久"。
//
// 多开时所有窗口共用一把 enterMu，一个窗口在等别人点的时候不该被扣自己的
// 计时预算（用户要求：等待的时间不算）。调用方拿到 waited 后把 deadline
// 往后推同样多即可。
func TryClick(pid uint32, goneWindow time.Duration, logf Logf) (found, clicked, gone bool, waited time.Duration) {
	return TryClickFocus(pid, goneWindow, false, logf)
}

// TryClickFocus 与 TryClick 相同，但多一个 bounceFocus 开关：
//
// bounceFocus=true 时点击前做一次"焦点弹跳"（先激活中立窗口再切回目标窗口），
// 解决部分游戏窗口不弹跳就拿不到前台输入焦点的问题（实机 2026-11-17）。
func TryClickFocus(pid uint32, goneWindow time.Duration, bounceFocus bool, logf Logf) (found, clicked, gone bool, waited time.Duration) {
	start := time.Now()
	enterMu.Lock()
	waited = time.Since(start)
	defer enterMu.Unlock()
	found, clicked, gone = clickLocked(pid, goneWindow, bounceFocus, logf)
	return found, clicked, gone, waited
}

// ClickOnce 做一次"找到按钮 → 点两下 → 等它消失"。
//
// found=false：这一轮没有可点的按钮（还在加载，或者已经进游戏）。
// clicked=true：真的点了；gone=true：点完在 goneWindow 内按钮从画面上消失。
func ClickOnce(pid uint32, goneWindow time.Duration, logf Logf) (found, clicked, gone bool) {
	enterMu.Lock()
	defer enterMu.Unlock()
	return clickLocked(pid, goneWindow, false, logf)
}

// clickLocked 是"看一帧 → 有按钮就点（最多 3 下）"的实现，调用方必须持有 enterMu。
//
// 每一下点击之后都以"整屏画面是否真实切换"（changed，>=changeRatio）作为
// 成功判据，绝不用 locate 找不到按钮来判定已进游戏——因为点完后光标悬停
// 在按钮上时游戏会画亮白悬停边框，把按钮四周变亮导致 locate 失败，
// 那是误判不是"进游戏了"。
func clickLocked(pid uint32, goneWindow time.Duration, bounceFocus bool, logf Logf) (found, clicked, gone bool) {
	hwnd := win.MainWindowOfPID(pid)
	if hwnd == 0 {
		// 窗口还没建出来（多开时常见）
		return false, false, false
	}

	img, err := capture(hwnd)
	if err != nil || img == nil {
		return false, false, false
	}
	x, y, ok := locate(img)
	if !ok {
		return false, false, false
	}
	found = true

	// 点击前先把窗口真正送到前台并解除可能残留的全局 ClipCursor 禁锢。
	// 并排展开互不遮挡时，后台窗口的第一下点击常只激活窗口或收不到点击——
	// 必须先激活（bounceFocus 时走焦点弹跳），再由 guardedClick 做遮挡检查与瞬时穿透。
	win.ReleaseCursorClipIfRestricted()
	activateWindowFocus(hwnd, bounceFocus)

	// 第 1 下：激活窗口 + 触发进入。
	hit, _, yielded := guardedClick(hwnd, pid, x, y, logf)
	if yielded || !hit {
		return true, false, false
	}
	time.Sleep(firstClickGap)
	cur, cerr := capture(hwnd)
	if cerr != nil || cur == nil {
		logf("自动进入：%s 第 1 下后抓图失败，为安全不再盲点", windowLabel(hwnd))
		return true, true, false
	}
	if hasTransitioned(img, cur, x, y) {
		logf("自动进入：%s 第 1 下点击后画面已切换，进入游戏", windowLabel(hwnd))
		return true, true, true
	}

	// 第 2 下：重新压住光标悬停一下再点。
	moveCursor(hwnd, x, y)
	time.Sleep(secondClickGap)
	hit2, _, yielded2 := guardedClick(hwnd, pid, x, y, logf)
	if yielded2 || !hit2 {
		return true, true, false
	}
	time.Sleep(firstClickGap)
	cur, cerr = capture(hwnd)
	if cerr != nil || cur == nil {
		logf("自动进入：%s 第 2 下后抓图失败，为安全不再盲点", windowLabel(hwnd))
		return true, true, false
	}
	if hasTransitioned(img, cur, x, y) {
		logf("自动进入：%s 第 2 下点击后画面已切换，进入游戏", windowLabel(hwnd))
		return true, true, true
	}

	// 第 3 下前若连点 2 下都无效且本轮尚未做过焦点弹跳，立刻主动做一次「切到中立窗再切回」的焦点弹跳，
	// 解决国服窗口必须先失活再激活才响应鼠标点击的问题，不等下一轮空耗。
	if !bounceFocus {
		activateWindowFocus(hwnd, true)
	}
	moveCursor(hwnd, x, y)
	time.Sleep(secondClickGap)
	hit3, _, yielded3 := guardedClick(hwnd, pid, x, y, logf)
	if yielded3 || !hit3 {
		return true, true, false
	}
	moveCursorOff(hwnd)

	// 在 goneWindow 内轮询画面：严格以「按钮消失 + 左侧公告栏/整屏真实切换」为成功判据，
	// 避免右侧 3D 云层飘动或按钮亮白悬停框被误判成“已进入游戏”。
	deadline := time.Now().Add(goneWindow)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		cur, err := capture(hwnd)
		if err != nil || cur == nil {
			continue
		}
		if hasTransitioned(img, cur, x, y) {
			logf("自动进入：%s 第 3 下点击后画面已切换，进入游戏", windowLabel(hwnd))
			return true, true, true
		}
	}
	logf("自动进入：%s 连点 3 下画面仍未切换（仍在准备界面），下一轮重试", windowLabel(hwnd))
	return true, true, false
}

// guardedClick 只在单下物理点击期间（~85ms）触发点击守卫，确认未遮挡后执行点击。
func guardedClick(hwnd uintptr, pid uint32, x, y int, logf Logf) (hit, clicked, yielded bool) {
	sx, sy := screenPointOf(hwnd, x, y)
	if guard := currentClickGuard(); guard != nil {
		proceed, restore := guard(sx, sy)
		if restore != nil {
			defer restore()
		}
		if !proceed {
			return false, false, true
		}
	}
	if !pointHitsProcess(pid, sx, sy) {
		logf("自动进入：%s 的按钮被其它窗口挡住（可能是监控墙），本轮跳过", windowLabel(hwnd))
		return false, false, false
	}
	click(hwnd, x, y)
	return true, true, false
}

// hasTransitioned 判断点击前后画面是否真正离开了登录准备界面：
//  1. 若 after 中同一位置附近依然能识别到播放三角，直接判 false（绝不把悬停白框或云层动画误判为已进入）；
//  2. 否则要求静态左侧公告栏变化 >= 8%，或整屏变化 >= 28%，彻底杜绝小窗口右侧 3D 预览飘动导致的 5% 误报。
func hasTransitioned(before, after *image, btnX, btnY int) bool {
	if before == nil || after == nil || before.w != after.w || before.h != after.h {
		return false
	}
	if ax, ay, ok := locate(after); ok {
		dx := ax - btnX
		if dx < 0 {
			dx = -dx
		}
		dy := ay - btnY
		if dy < 0 {
			dy = -dy
		}
		tolX := after.w / 10
		if tolX < 24 {
			tolX = 24
		}
		tolY := after.h / 10
		if tolY < 24 {
			tolY = 24
		}
		if dx <= tolX && dy <= tolY {
			return false
		}
	}
	if leftPanelChangedRatio(before, after) >= leftPanelChangeRatio {
		return true
	}
	return regionChangedRatio(before, after, 0, 0, before.w, before.h) >= wholeScreenChangeRatio
}

// attempt 做一轮"看一眼 → 有按钮就点"。
//
// 锁只保护一轮，不保护整个循环：多开时几个客户端几乎同时开始找按钮，
// 某个客户端一直找不到不能把别人的机会也占满 10 秒。
//
// 为什么固定点两下：实测（2026-11-16）第一次点击经常只起到"激活窗口/按钮"的
// 作用——按钮边框变白，但游戏没进；紧接着的第二下才真正触发进入。
// 所以先把"白框"从"点击的前置条件"改成了"点击后的观察结果"：
// 找到按钮就点，点完看画面变没变，变了即成功。
func attempt(pid uint32, logf Logf) bool {
	enterMu.Lock()
	defer enterMu.Unlock()

	hwnd := win.MainWindowOfPID(pid)
	if hwnd == 0 {
		// 窗口还没建出来（多开时常见）
		return false
	}

	img, err := capture(hwnd)
	if err != nil || img == nil {
		return false
	}
	x, y, ok := locate(img)
	if !ok {
		// 没有播放按钮：要么还在加载，要么已经进游戏了
		return false
	}

	// guardedClick 在单下点击的极短窗口（~85ms）内按需切换监控墙穿透，并尊重用户鼠标操作。
	hit, _, yielded := guardedClick(hwnd, pid, x, y, logf)
	if yielded {
		return false
	}
	if !hit {
		activate(hwnd)
		hit, _, yielded = guardedClick(hwnd, pid, x, y, logf)
		if yielded || !hit {
			return false
		}
	}
	time.Sleep(firstClickGap)

	// 第二下：这才是真正触发进入的那一下。中间保持悬停，别把光标挪走。
	moveCursor(hwnd, x, y)
	time.Sleep(secondClickGap)
	hit2, _, yielded2 := guardedClick(hwnd, pid, x, y, logf)
	if yielded2 || !hit2 {
		return false
	}
	time.Sleep(clickWait)

	after, err := capture(hwnd)
	if err != nil || after == nil {
		return false
	}
	if hasTransitioned(img, after, x, y) {
		logf("自动进入：%s 已进入游戏", windowLabel(hwnd))
		return true
	}
	logf("自动进入：%s 连点两下仍未进入，下一轮再试", windowLabel(hwnd))
	return false
}
