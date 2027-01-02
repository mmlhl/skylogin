package app

// 鼠标守护（原鼠标仲裁升级）：在有受管光遇客户端运行期间全程低开销守护，解决两类多开锁鼠问题：
//
//  1. Alt 释鼠守护：多开依次进大厅时，各窗口都会自认持有鼠标并把光标拉回各自窗口中心；
//     用户按住 Alt 释鼠时，系统只把 Alt 发给当前前台窗口，其余后台窗口仍持续拉拽光标。
//     当用户在光遇窗口或游戏锁鼠状态下按住 Alt（且非 Alt+Tab / Alt+F4 组合键）时，
//     立刻向全部非前台受管光遇补发失焦/取消捕获消息并解除 ClipCursor 禁锢；若前台光遇自身
//     卡死锁鼠态超过 180ms 仍不响应，则仅向该前台光遇补发一条 Alt 系统键唤醒，绝不影响其他应用。
//  2. 全周期后台防抢鼠：多开运行期间（不再受 3 分钟到期限制）持续检测后台客户端是否把光标
//     反复钉在自己中心，并在前台稳定切换后通知后台光遇归位，避免误杀当前活动窗口或容器切窗瞬态。

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"skylogin/internal/win"
)

// mouseGuardOn 鼠标守护总开关；mouseGuardAlways=true 表示用户选了「全程守护」；
// arbiterUntil 在非全程模式下记录守护截止时刻（UnixNano，0 = 未武装/已停止）。
var (
	mouseGuardOn      atomic.Bool
	mouseGuardAlways  atomic.Bool
	arbiterUntil      atomic.Int64
	arbiterShortened  atomic.Bool
	arbiterExpireLogd atomic.Bool
)

// arbiterFgSeq 用于合并高频前台切换事件，避免瞬态切过容器标题栏时误向游戏补发失焦消息。
var arbiterFgSeq atomic.Uint64

const (
	arbiterDefaultMin    = 3
	arbiterPostEnterTail = 10 * time.Second       // 全部登录/点击进入游戏后再留 10 秒自动结束
	notifyCooldown       = 3 * time.Second        // 后台巡检/切换时同一窗口的最小通知间隔
	altReleaseCooldown   = 350 * time.Millisecond // 按住 Alt 触发后台释鼠的防抖间隔
	fgGrace              = 2 * time.Second        // 窗口刚当前台过，视为在用，不打扰
	fgSwitchSettle       = 180 * time.Millisecond // 前台切换后确认稳定再补发失焦，避开容器标题栏瞬态点击
	fgRecentSkip         = 350 * time.Millisecond // 刚离开前台极短时间内不补发失焦，防止反向误杀正在切回的游戏
	altHoldNudgeDelay    = 180 * time.Millisecond // 按住 Alt 后前景游戏仍卡锁鼠态超过此时长才补发 Alt 唤醒
)

// isOwnUIProcess 判断 pid 是否为登录器主进程或其托管的 WebView2 容器子进程。
// 点击容器标题栏或工具栏时前台会短暂落在容器进程上并立即交还给游戏，绝不能此时给游戏补发 WA_INACTIVE。
func isOwnUIProcess(pid uint32) bool {
	if pid == 0 {
		return false
	}
	return pid == uint32(os.Getpid()) || win.IsWebDockProcessPID(pid)
}

var (
	notifyMu     sync.Mutex
	notifyLastAt = map[uintptr]time.Time{}
	lastFgAt     = map[uint32]time.Time{}
)

// SyncMouseGuardConfig 运行时同步鼠标守护开关与模式（min < 0 表示全程守护；设置保存时热生效）。
func SyncMouseGuardConfig(enabled bool, min int) {
	mouseGuardOn.Store(enabled)
	always := enabled && min < 0
	mouseGuardAlways.Store(always)
	if !enabled {
		arbiterUntil.Store(0)
	}
}

// ArmMouseArbiter 多开启动时调用：按最新配置武装鼠标守护。
// - 全程模式（MouseArbiterMin < 0）：有游戏运行时持续守护；
// - 默认限时模式（默认 3 分钟上限）：启动后最多守护 min 分钟，并在全部登录/进入游戏后 10 秒提前失效。
func ArmMouseArbiter() {
	notifyMu.Lock()
	notifyLastAt = map[uintptr]time.Time{}
	lastFgAt = map[uint32]time.Time{}
	notifyMu.Unlock()

	cfg := loadConfig()
	SyncMouseGuardConfig(cfg.MouseArbiterEnabled, cfg.MouseArbiterMin)
	arbiterShortened.Store(false)
	arbiterExpireLogd.Store(false)
	if !cfg.MouseArbiterEnabled {
		return
	}
	if cfg.MouseArbiterMin < 0 {
		arbiterUntil.Store(0)
		logf("鼠标守护已启用（全程守护：防后台抢鼠 + 游戏内按住 Alt 释鼠）")
		return
	}
	min := cfg.MouseArbiterMin
	if min <= 0 {
		min = arbiterDefaultMin
	}
	arbiterUntil.Store(time.Now().Add(time.Duration(min) * time.Minute).UnixNano())
	logf("鼠标守护已启用（上限 %d 分钟，全部登录/进入游戏后 10 秒自动停止）", min)
}

// ShortenMouseGuardAfterEnter 全部客户端完成登录/点击进入游戏后调用：
// 非全程模式下把剩余截止时间收紧至 now+tail（默认 10 秒，只缩不延），给足进大厅过渡后自动退出守护。
func ShortenMouseGuardAfterEnter(tail time.Duration) {
	if !mouseGuardOn.Load() || mouseGuardAlways.Load() {
		return
	}
	if tail <= 0 {
		tail = arbiterPostEnterTail
	}
	cur := arbiterUntil.Load()
	if cur == 0 {
		return
	}
	if !arbiterShortened.CompareAndSwap(false, true) {
		return
	}
	target := time.Now().Add(tail).UnixNano()
	if target < cur {
		arbiterUntil.Store(target)
		logf("鼠标守护：全部客户端已完成登录/进入游戏，将在 %.0f 秒后自动停止", tail.Seconds())
	}
}

// mouseGuardActiveAt 纯函数判定：给定开关、全程标志、截止时刻与当前时刻，守护是否应处于激活态。
func mouseGuardActiveAt(enabled, always bool, untilNano, nowNano int64) bool {
	if !enabled {
		return false
	}
	if always {
		return true
	}
	return untilNano != 0 && nowNano <= untilNano
}

func arbiterActive() bool {
	on := mouseGuardOn.Load()
	always := mouseGuardAlways.Load()
	until := arbiterUntil.Load()
	now := time.Now().UnixNano()
	active := mouseGuardActiveAt(on, always, until, now)
	if !active && on && !always && until != 0 && now > until {
		if arbiterExpireLogd.CompareAndSwap(false, true) {
			logf("鼠标守护：登录期守护已到期，自动停止")
		}
	}
	return active
}

// StartMouseArbiter 常驻守护协程（无运行中游戏或守护到期后休眠空转，零额外开销），同时挂上系统焦点监听。
func StartMouseArbiter() {
	cfg := loadConfig()
	SyncMouseGuardConfig(cfg.MouseArbiterEnabled, cfg.MouseArbiterMin)
	win.StartFocusWatch(onFocusEvent)
	go func() {
		for {
			win.SleepMs(1000)
			arbiterCycle()
		}
	}()
	go altGuardLoop()
}

func markForeground(pid uint32) {
	notifyMu.Lock()
	lastFgAt[pid] = time.Now()
	notifyMu.Unlock()
}

func lastForegroundAt(pid uint32) time.Time {
	notifyMu.Lock()
	defer notifyMu.Unlock()
	return lastFgAt[pid]
}

// isManagedSkyPID 判断 pid 是否属于当前受管运行中的光遇客户端。
func isManagedSkyPID(pid uint32, pids []uint32) bool {
	if pid == 0 {
		return false
	}
	for _, x := range pids {
		if x == pid {
			return true
		}
	}
	return false
}

// shouldTriggerAltGuard 纯判定函数：当前按住 Alt 时是否应触发游戏释鼠守护。
// 严格要求：没有按下 Alt+Tab/F4/Enter/Esc 组合键，且满足以下任一游戏相关条件——
//   - 前台窗口是受管光遇或本程序容器；或
//   - 光标处于隐藏锁鼠态（!cursorVisible）；或
//   - 光标正被钉在某个受管光遇窗口中心。
// 用户在其他正常应用（光标可见、前台非光遇）按 Alt 时恒返回 false，确保零干扰。
func shouldTriggerAltGuard(
	altDown bool,
	comboOtherDown bool,
	fgIsSky bool,
	fgIsOwnUI bool,
	cursorVisible bool,
	cursorPinnedToSky bool,
) bool {
	if !altDown || comboOtherDown {
		return false
	}
	return fgIsSky || fgIsOwnUI || !cursorVisible || cursorPinnedToSky
}

// notifyInactiveOnce 给一个"确定不在前台"的受管客户端补发失焦通知。
func notifyInactiveOnce(pid uint32, h uintptr, why string) bool {
	return notifyInactiveWithCooldown(pid, h, why, notifyCooldown, false)
}

// notifyInactiveWithCooldown 可配置冷却与是否跳过刚切离前台保护（按住 Alt 主动释鼠时使用）。
func notifyInactiveWithCooldown(pid uint32, h uintptr, why string, cooldown time.Duration, forceAlt bool) bool {
	if h == 0 {
		return false
	}
	fgHwnd, fgPid := win.ForegroundWindow()
	if fgHwnd == 0 || fgPid == pid {
		return false
	}
	if !forceAlt {
		if isOwnUIProcess(fgPid) {
			return false
		}
		if time.Since(lastForegroundAt(pid)) < fgRecentSkip {
			return false
		}
	}
	notifyMu.Lock()
	cooling := cooldown > 0 && time.Since(notifyLastAt[h]) < cooldown
	if !cooling {
		notifyLastAt[h] = time.Now()
	}
	notifyMu.Unlock()
	if cooling {
		return false
	}
	win.NotifyInactive(h)
	logf("鼠标守护：%s %s，已释放后台鼠标锁定", displayNameOfPid(pid), why)
	return true
}

// altGuardLoop 实时 Alt 释鼠守护：只读查询 Alt 状态（不挂全局键盘钩子、不拦截任何按键），
// 无运行中光遇时 500ms 休眠；有光遇运行时按 35ms 周期守护，保证按住 Alt 必定能释放游戏锁定的鼠标。
func altGuardLoop() {
	wasAltDown := false
	altPressedAt := time.Time{}
	var nudgedFgHwnd uintptr
	lastSweepAt := time.Time{}

	releaseNudged := func() {
		if nudgedFgHwnd != 0 {
			win.PostAltKey(nudgedFgHwnd, false)
			nudgedFgHwnd = 0
		}
	}

	for {
		if !arbiterActive() {
			releaseNudged()
			wasAltDown = false
			win.SleepMs(500)
			continue
		}
		pids := runningPids()
		if len(pids) == 0 {
			releaseNudged()
			wasAltDown = false
			win.SleepMs(500)
			continue
		}

		altDown := win.AltKeyDown()
		if !altDown {
			releaseNudged()
			wasAltDown = false
			win.SleepMs(35)
			continue
		}

		comboOther := win.AltComboOtherKeyDown()
		if comboOther {
			releaseNudged()
			win.SleepMs(35)
			continue
		}

		fgHwnd, fgPid := win.ForegroundWindow()
		fgIsSky := isManagedSkyPID(fgPid, pids)
		fgIsUI := isOwnUIProcess(fgPid)
		cursorVis := win.CursorVisible()
		cxCur, cyCur, hasCur := win.CursorPos()

		var pinnedBgPID uint32
		var pinnedBgHwnd uintptr
		pinnedToFg := false
		if hasCur && (!cursorVis || fgIsSky || fgIsUI) {
			for _, pid := range pids {
				h := win.MainWindowOfPID(pid)
				if h == 0 {
					continue
				}
				wcx, wcy, ok := win.WindowInputCenter(h)
				if ok && near2(cxCur, cyCur, wcx, wcy, 10) {
					if pid == fgPid {
						pinnedToFg = true
					} else if pinnedBgHwnd == 0 {
						pinnedBgPID = pid
						pinnedBgHwnd = h
					}
				}
			}
		}

		if !shouldTriggerAltGuard(altDown, comboOther, fgIsSky, fgIsUI, cursorVis, pinnedToFg || pinnedBgHwnd != 0) {
			wasAltDown = true
			win.SleepMs(35)
			continue
		}

		now := time.Now()
		if !wasAltDown {
			wasAltDown = true
			altPressedAt = now
			// 刚按下 Alt：立刻释放所有非前台光遇的后台鼠标锁定，并解除全局 ClipCursor 禁锢。
			win.ReleaseCursorClipIfRestricted()
			for _, pid := range pids {
				if pid == fgPid {
					continue
				}
				if h := win.MainWindowOfPID(pid); h != 0 {
					notifyInactiveWithCooldown(pid, h, "按住 Alt 释鼠", altReleaseCooldown, true)
				}
			}
			lastSweepAt = now
		} else {
			// 按住 Alt 期间持续守护：
			// 1) 若光标仍受限或仍被后台某光遇拽回中心，立即强制解锁该后台光遇；
			win.ReleaseCursorClipIfRestricted()
			if pinnedBgHwnd != 0 {
				notifyInactiveWithCooldown(pinnedBgPID, pinnedBgHwnd, "按住 Alt 期间仍在后台拉拽光标", altReleaseCooldown, true)
			} else if !cursorVis && now.Sub(lastSweepAt) >= altReleaseCooldown {
				for _, pid := range pids {
					if pid == fgPid {
						continue
					}
					if h := win.MainWindowOfPID(pid); h != 0 {
						notifyInactiveWithCooldown(pid, h, "按住 Alt 持续释鼠", altReleaseCooldown, true)
					}
				}
				lastSweepAt = now
			}
			// 2) 若按住 Alt 超过 180ms 后，当前前台光遇自己仍处于隐藏光标 + 钉死中心的卡锁态，
			//    仅向该前台光遇补发一条 Alt 按下消息唤醒其释鼠状态机（松开 Alt 时自动补发抬起）。
			if fgIsSky && fgHwnd != 0 && nudgedFgHwnd == 0 && !cursorVis && pinnedToFg && now.Sub(altPressedAt) >= altHoldNudgeDelay {
				win.PostAltKey(fgHwnd, true)
				nudgedFgHwnd = fgHwnd
				logf("鼠标守护：%s 按住 Alt 后仍卡锁鼠态，已补发 Alt 释鼠唤醒", displayNameOfPid(fgPid))
			}
		}

		win.SleepMs(35)
	}
}

// arbiterCycle 后台防抢鼠巡检：采样光标，被反复钉在某个后台客户端窗口中心
// = 它在把光标拉回中心（自认持有鼠标），立即给它补发一次失活通知。
func arbiterCycle() {
	if !arbiterActive() {
		return
	}
	pids := runningPids()
	if len(pids) < 2 {
		return
	}
	fgHwnd, fgPid := win.ForegroundWindow()
	if fgHwnd == 0 || isOwnUIProcess(fgPid) {
		return // 前台读不清或正在点容器标题栏，本轮不误判
	}

	type cl struct {
		pid    uint32
		hwnd   uintptr
		cx, cy int32
	}
	cls := make([]cl, 0, len(pids))
	for _, pid := range pids {
		h := win.MainWindowOfPID(pid)
		if h == 0 {
			continue
		}
		if cx, cy, ok := win.WindowInputCenter(h); ok {
			cls = append(cls, cl{pid: pid, hwnd: h, cx: cx, cy: cy})
		}
	}
	if len(cls) < 2 {
		return
	}

	hits := map[uintptr]int{}
	total := 0
	for i := 0; i < 6; i++ {
		if x, y, ok := win.CursorPos(); ok {
			total++
			for _, c := range cls {
				if near2(x, y, c.cx, c.cy, 8) {
					hits[c.hwnd]++
				}
			}
		}
		win.SleepMs(90)
	}
	if total < 4 {
		return
	}
	for _, c := range cls {
		if c.pid == fgPid || hits[c.hwnd]*2 < total {
			continue // 前台那只 / 命中不过半：不算占用
		}
		if time.Since(lastForegroundAt(c.pid)) < fgGrace {
			continue // 刚当前台过，多半是切换中的瞬态
		}
		notifyInactiveOnce(c.pid, c.hwnd, "在后台自认持有鼠标")
	}
}

// onFocusEvent WinEventHook 回调（系统焦点/捕获事件，实时）。
// 只做轻量判断，重活异步做；绝不碰前台窗口、绝不切换焦点。
func onFocusEvent(event uint32, root, pid uintptr) {
	if !arbiterActive() {
		return
	}
	p := uint32(pid)

	switch event {
	case win.EvSystemForeground:
		if p == 0 {
			return
		}
		// 前台切到容器或登录器主窗属于中转瞬态（如点击容器内游戏标题栏），绝不借此给游戏补发 WA_INACTIVE，
		// 否则异步 PostMessage 晚于 SetForegroundWindow 到达会把正在操作的游戏打成失焦（悬停/键鼠失效）。
		if isOwnUIProcess(p) {
			return
		}
		markForeground(p)
		seq := arbiterFgSeq.Add(1)
		// 延迟 180ms 复核稳定前台后再补发失焦通知，避开快速切窗/焦点弹跳瞬态。
		go func(targetPid uint32, mySeq uint64) {
			win.SleepMs(int(fgSwitchSettle / time.Millisecond))
			if !arbiterActive() || arbiterFgSeq.Load() != mySeq {
				return
			}
			_, cur := win.ForegroundWindow()
			if cur == 0 || cur != targetPid || isOwnUIProcess(cur) {
				return
			}
			for _, x := range runningPids() {
				if x == targetPid {
					continue
				}
				if h := win.MainWindowOfPID(x); h != 0 {
					notifyInactiveOnce(x, h, "前台已切换到别的窗口")
				}
			}
		}(p, seq)

	case win.EvObjectFocus, win.EvSystemCaptureStart:
		pids := runningPids()
		if !isManagedSkyPID(p, pids) {
			return
		}
		// 请求焦点的那一刻前台还没切换完，立刻判断会误伤正在玩的游戏。
		// 延迟复核：仍然不在前台、且光标被钉在它窗口中心，才认定是
		// 后台客户端在自认持有鼠标。
		go func(pid uint32) {
			win.SleepMs(400)
			if !arbiterActive() {
				return
			}
			if fgHwnd, fgPid := win.ForegroundWindow(); fgHwnd == 0 || fgPid == pid || isOwnUIProcess(fgPid) {
				return
			}
			if time.Since(lastForegroundAt(pid)) < fgGrace {
				return
			}
			h := win.MainWindowOfPID(pid)
			if h == 0 {
				return
			}
			cx, cy, ok := win.WindowInputCenter(h)
			if !ok {
				return
			}
			x, y, ok := win.CursorPos()
			if !ok || !near2(x, y, cx, cy, 8) {
				return // 光标不在它中心，没人被锁在里面
			}
			notifyInactiveOnce(pid, h, "在后台请求输入焦点")
		}(p)
	}
}

// displayNameOfPid pid → 账号显示名（日志用，拿不到就退回 pid）。
func displayNameOfPid(pid uint32) string {
	clientsMu.Lock()
	defer clientsMu.Unlock()
	if s := clients[pid]; s != nil && s.acc != nil {
		return displayName(*s.acc)
	}
	return fmt.Sprintf("pid=%d", pid)
}

// near2 两点距离是否都在容差内。
func near2(ax, ay, bx, by int32, tol int32) bool {
	dx, dy := ax-bx, ay-by
	if dx < 0 {
		dx = -dx
	}
	if dy < 0 {
		dy = -dy
	}
	return dx <= tol && dy <= tol
}
