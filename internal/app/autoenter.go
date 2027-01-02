package app

// 自动进入：替用户点掉登录界面上的播放按钮。
//
// 两个时间概念要分清：
//
//	签票时刻   —— 每个客户端各自拿到票的时间（handleTicket 里）
//	起跑时刻   —— 签票后各自静候 1500ms（让游戏消化票据），随即独立入队开始找按钮
//
// 单开：签票后等半秒就开始找，窗口 10 秒。
//
// 多开：**全批共用一个统一点击协调队列（clickCoordinator）**：
// 桌面只有一把鼠标，多个窗口并发抢点会导致焦点打架或漏点。因此每个窗口在
// 各自签票并等待 1500ms 后直接按启动顺序（order）加入统一协调队列（不等待
// 窗口排列），由单个协调协程按顺序轮询；与此同时窗口渐进排列与早期监控墙
// 在后台并行推进（一边摆一边点击），监控墙在队列有待点窗口期间保持鼠标穿透：
//
//  1. 未找到按钮（!found）：记录 300ms 冷却后立刻让给队列里的其它就绪窗口；
//  2. 找到按钮但未切进游戏（found && (!clicked || !gone)）：不锁死该窗口，
//     若点下去了就标记 bounceFocus=true，冷却 450ms 后在下一轮弹跳焦点重试；
//  3. 点中且按钮消失（clicked && gone）：调用 claimClick 永久锁账并移出队列。
//
// 为什么是"点"不是"按空格"：实测这台机器上游戏会丢弃合成键盘事件
//（低级键盘钩子按 LLKHF_INJECTED 过滤），但鼠标点击是收的。
// 相关验证记录见 internal/playbtn 的包注释。

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"skylogin/internal/fever"
	"skylogin/internal/playbtn"
	"skylogin/internal/win"
)

const (
	// autoEnterWindow 单开时的尝试窗口。
	autoEnterWindow = 10 * time.Second
	// autoEnterDelay 单开时等游戏把登录界面画出来再开始找，省掉几次空转。
	autoEnterDelay = 500 * time.Millisecond
	// autoEnterGateTimeout 等多开自动进入与排列收尾的上限。
	autoEnterGateTimeout = 90 * time.Second
	// autoEnterSettledTimeout 排列与监控墙等待本批客户端完成自动进入的上限。
	autoEnterSettledTimeout = 95 * time.Second
	// autoEnterGone 点完等按钮消失的时间（用户要求：2 秒内消失才算进去）。
	autoEnterGone = 2 * time.Second
	// autoEnterSlotDefault 每个账号的默认槽位。
	autoEnterSlotDefault = 10 * time.Second
	// multiAutoEnterMinBudget 多开单窗口寻找登录按钮的保底预算：
	// 部分窗口在签票后 10~18 秒才画出播放按钮，不能在 10 秒提前过期。
	multiAutoEnterMinBudget = 25 * time.Second
	// clickRetryNotFoundDelay 尚未画出按钮时的单窗口轮询冷却（期间先服务其它窗口）。
	clickRetryNotFoundDelay = 300 * time.Millisecond
	// clickRetryFoundDelay 找到按钮但未切走时的重试冷却，让出窗口给其它就绪客户端后再弹跳焦点重试。
	clickRetryFoundDelay = 450 * time.Millisecond
	// clickIdlePollInterval 队列里所有窗口都在冷却中时的短暂休眠。
	clickIdlePollInterval = 100 * time.Millisecond
)

// ── 多开的"窗口稳定"闸门 ─────────────────────────────────────────

var (
	autoEnterGateMu sync.Mutex
	// autoEnterGate 非 nil = 这一批多开还没稳定；关掉（close）= 可以开始点了。
	autoEnterGate chan struct{}
	// aeBatchGen 每次开启新批次递增，防止上一批残留协程越界操作监控墙或点击。
	aeBatchGen atomic.Uint64
	// aeNoAutoWall 本批多开是否禁止自动打开监控墙。
	aeNoAutoWall atomic.Bool
	// aeWaitGate 容器模式下入队前是否等待容器首次同步完成。
	aeWaitGate atomic.Bool
	// aeActiveCount 当前正在执行的自动进入任务数（单开或协调队列）。
	aeActiveCount atomic.Int32
	// aeCooldownUntil 自动进入结束后的冷却截止时间（UnixNano），吸收尾随的焦点回调。
	aeCooldownUntil atomic.Int64
	// 测试可注入的进程存活、签票稳定等待、监控墙状态与点击函数。
	// autoEnterTryClickFn 为 nil 时默认走带焦点弹跳参数的 autoEnterFocusClickFn（playbtn.TryClickFocus）。
	autoEnterAliveFn               = fever.ProcessAlive
	autoEnterSettleDelay           = 1500 * time.Millisecond
	autoEnterWallWait              = 3 * time.Second
	autoEnterDockGateTimeout       = 15 * time.Second
	autoEnterWallOpenFn            = win.WallOpen
	autoEnterCountWindowsFn        = win.CountClientWindows
	autoEnterEnsureWallFn          = ensureWallForAutoEnter
	autoEnterTryClickFn            func(pid uint32, goneWindow time.Duration, logf playbtn.Logf) (found, clicked, gone bool, waited time.Duration)
	autoEnterFocusClickFn          = playbtn.TryClickFocus
	autoEnterUserMouseBusyFn       = win.UserMouseButtonsDown
	autoEnterWallContainsPointFn   = win.WallContainsPoint
	autoEnterSetWallClickThroughFn = win.SetWallClickThrough
)

func init() {
	playbtn.SetClickGuard(autoEnterClickGuard)
}

func beginAutoEnterActive() {
	if aeActiveCount.Add(1) > 0 {
		win.SetAutoEnterSuppress(true)
	}
}

func endAutoEnterActive() {
	aeCooldownUntil.Store(time.Now().Add(1500 * time.Millisecond).UnixNano())
	if aeActiveCount.Add(-1) <= 0 {
		aeActiveCount.Store(0)
		win.SetAutoEnterSuppress(false)
	}
}

func isAutoEnterActive() bool {
	return aeActiveCount.Load() > 0 || aeWaitGate.Load() || time.Now().UnixNano() < aeCooldownUntil.Load()
}

// autoEnterClickGuard 在每次物理点击（~85ms）前检查用户鼠标状态与监控墙遮挡：
// 若用户正按着鼠标则礼让跳过；若监控墙盖住点击点，仅在本次点击期间短暂穿透并立即还原。
func autoEnterClickGuard(sx, sy int) (bool, func()) {
	if autoEnterUserMouseBusyFn() {
		return false, nil
	}
	if !autoEnterWallContainsPointFn(sx, sy) {
		return true, nil
	}
	holdWallPassthrough(true)
	return true, func() { holdWallPassthrough(false) }
}

// armAutoEnterBatch 在多开启动前调用：给这一批挂上闸门和放行信号。
// want = 这一批要拉起的客户端数。
func armAutoEnterBatch(want int) {
	armAutoEnterBatchEx(want, true, false)
}

// armAutoEnterBatchWithWall 在多开启动前调用，同时记录本批是否允许自动打开监控墙。
func armAutoEnterBatchWithWall(want int, allowWall bool) {
	armAutoEnterBatchEx(want, allowWall, false)
}

// armAutoEnterBatchEx 在多开启动前调用，可分别控制是否允许自动开墙以及是否等待容器首帧同步后再点击。
func armAutoEnterBatchEx(want int, allowWall bool, waitDockReady bool) {
	gen := aeBatchGen.Add(1)
	aeNoAutoWall.Store(!allowWall)
	aeWaitGate.Store(waitDockReady)
	resetClickClaims()
	resetAutoEnterSettled()
	armAutoEnterStart()
	aeMu.Lock()
	aeWant = want
	aeWallGen = gen
	aeOn = false
	aeMu.Unlock()
	aeCoordinator.resetForBatch(gen)
	autoEnterGateMu.Lock()
	if autoEnterGate != nil {
		close(autoEnterGate)
	}
	autoEnterGate = make(chan struct{})
	autoEnterGateMu.Unlock()
}

// releaseAutoEnterBatch 在排列完成 / 监控墙拉起之后调用：放行。
func releaseAutoEnterBatch() {
	aeWaitGate.Store(false)
	autoEnterGateMu.Lock()
	if autoEnterGate != nil {
		close(autoEnterGate)
		autoEnterGate = nil
	}
	autoEnterGateMu.Unlock()
	aeCoordinator.purgeStale(aeBatchGen.Load())
}

// waitAutoEnterGate 拿到闸门并等它放行；没有闸门（单开）立即返回。
func waitAutoEnterGate() {
	autoEnterGateMu.Lock()
	gate := autoEnterGate
	autoEnterGateMu.Unlock()
	if gate == nil {
		return
	}
	select {
	case <-gate:
	case <-time.After(autoEnterGateTimeout):
		logf("自动进入：等了 %.0f 秒窗口仍未稳定，按已稳定处理", autoEnterGateTimeout.Seconds())
	}
}

// ── 开关与调度 ──────────────────────────────────────────────────

// autoEnterAllowed 判断这一行账号这次启动要不要自动进入。
//
// 优先级：账号单独设置 >（多开 / 单开）全局设置。
func autoEnterAllowed(acc Account, multi bool) bool {
	return autoEnterDecision(acc, multi, loadConfig())
}

// autoEnterDecision 是纯函数版本，便于测试（不读文件、不碰全局状态）。
func autoEnterDecision(acc Account, multi bool, c Config) bool {
	if acc.AutoEnter != nil {
		return *acc.AutoEnter
	}
	if multi {
		return c.MultiAutoEnterEnabled()
	}
	return c.AutoEnterPlayEnabled()
}

// autoEnterReq 是一个"这次启动要点进去"的客户端。
type autoEnterReq struct {
	pid      uint32
	acc      Account
	name     string
	order    int64
	batchGen uint64
}

var (
	aeMu      sync.Mutex
	aeWallGen uint64
	aeOn      bool
	// aeWant 这一批要拉起的客户端数。
	aeWant int
)

var (
	aeSettledMu sync.Mutex
	aeSettled   = map[uint32]bool{}
	aeSettledCh = make(chan struct{})
)

// resetAutoEnterSettled 换批时清空每台客户端的“自动进入已结束”记账并唤醒旧等待方。
func resetAutoEnterSettled() {
	aeSettledMu.Lock()
	aeSettled = map[uint32]bool{}
	close(aeSettledCh)
	aeSettledCh = make(chan struct{})
	aeSettledMu.Unlock()
}

// markAutoEnterSettled 标记某个客户端本轮自动进入已收尾（点进游戏、超时放弃或进程退出）。
func markAutoEnterSettled(pid uint32) {
	if pid == 0 {
		return
	}
	changed := false
	aeSettledMu.Lock()
	if !aeSettled[pid] {
		aeSettled[pid] = true
		changed = true
		close(aeSettledCh)
		aeSettledCh = make(chan struct{})
	}
	aeSettledMu.Unlock()
	if changed {
		maybeShortenMouseGuardAfterAllSettled()
	}
}

// maybeShortenMouseGuardAfterAllSettled 若当前所有存活且未停止的受管客户端均已发票并完成登录/进入收尾，
// 则通知鼠标守护在 10 秒后自动停止（全程守护模式不受影响）。
func maybeShortenMouseGuardAfterAllSettled() {
	if !mouseGuardOn.Load() || mouseGuardAlways.Load() || arbiterUntil.Load() == 0 {
		return
	}
	clientsMu.Lock()
	var alivePids []uint32
	allTicketed := true
	for pid, s := range clients {
		if s == nil || s.stopped || pid == 0 {
			continue
		}
		if !autoEnterAliveFn(pid) {
			continue
		}
		alivePids = append(alivePids, pid)
		if s.ticketSent.IsZero() {
			allTicketed = false
		}
	}
	clientsMu.Unlock()
	if len(alivePids) == 0 || !allTicketed {
		return
	}
	aeSettledMu.Lock()
	allSettled := true
	for _, pid := range alivePids {
		if !aeSettled[pid] {
			allSettled = false
			break
		}
	}
	aeSettledMu.Unlock()
	if allSettled {
		ShortenMouseGuardAfterEnter(arbiterPostEnterTail)
	}
}

// markAutoEnterSettledForBatch 仅在仍处于同一批次时记录收尾，防止旧协程污染新批次的复用 PID。
func markAutoEnterSettledForBatch(batchGen uint64, pid uint32) {
	if batchGen != 0 && aeBatchGen.Load() != batchGen {
		return
	}
	markAutoEnterSettled(pid)
}

// waitAllAutoEnterSettled 等待本批所有存活且未停止的客户端完成自动进入，最长等待 timeout。
// 所有存活客户端均已收尾、或批次已切换到新一轮时立即提前返回。
func waitAllAutoEnterSettled(pids []uint32, timeout time.Duration) bool {
	if len(pids) == 0 {
		return true
	}
	startGen := aeBatchGen.Load()
	allDone := func() bool {
		if startGen != 0 && aeBatchGen.Load() != startGen {
			return true
		}
		for _, pid := range pids {
			if pid == 0 || !autoEnterAliveFn(pid) {
				continue
			}
			clientsMu.Lock()
			s := clients[pid]
			stopped := s != nil && s.stopped
			clientsMu.Unlock()
			if stopped {
				continue
			}
			aeSettledMu.Lock()
			settled := aeSettled[pid]
			aeSettledMu.Unlock()
			if !settled {
				return false
			}
		}
		return true
	}

	if allDone() {
		return startGen == 0 || aeBatchGen.Load() == startGen
	}
	if timeout <= 0 {
		return false
	}

	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		aeSettledMu.Lock()
		ch := aeSettledCh
		aeSettledMu.Unlock()

		if allDone() {
			return startGen == 0 || aeBatchGen.Load() == startGen
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return false
		}
		timer := time.NewTimer(rem)
		select {
		case <-ch:
			timer.Stop()
		case <-ticker.C:
			timer.Stop()
		case <-timer.C:
			return allDone() && (startGen == 0 || aeBatchGen.Load() == startGen)
		}
	}
}

// scheduleAutoEnter 在发票成功后登记一次"进入游戏"。
//
// 调用方只在**首张票发出**时调用（重试发票时窗口早就开过了）。
func scheduleAutoEnter(pid uint32, acc Account, multi bool, why string) {
	if pid == 0 {
		return
	}
	if !autoEnterAllowed(acc, multi) {
		logf("自动进入：%s 已关闭，跳过（%s）", displayName(acc), why)
		if multi {
			markAutoEnterSettledForBatch(aeBatchGen.Load(), pid)
		}
		return
	}
	if !multi {
		// 单开每次启动都是一个新窗口（pid 可能被系统复用，先清掉旧账）
		aeClicked.Delete(pid)
		go singleAutoEnter(pid, acc)
		return
	}

	order := int64(0)
	clientsMu.Lock()
	if s := clients[pid]; s != nil {
		order = s.seq
	}
	clientsMu.Unlock()

	batchGen := aeBatchGen.Load()
	aeMu.Lock()
	req := autoEnterReq{pid: pid, acc: acc, name: displayName(acc), order: order, batchGen: batchGen}
	start := aeWallGen != batchGen || !aeOn
	aeWallGen = batchGen
	aeOn = true
	aeMu.Unlock()

	// 每个窗口签票后独立等待 1500ms 即入统一点击队列，不再等待窗口排列或其他慢窗口。
	go runAutoEnterWindow(req)
	if start {
		go runAutoEnterBatch(batchGen)
	}
}

// 一个窗口只许点一次：点完游戏可能已经进去了，再点就是在大厅/商城界面上
// 乱点（同一个屏幕位置），可能点到购买、丢弃之类，给用户造成实际损失。
// 这里按 pid 记账，任何路径都不能对同一个窗口点第二次。
var aeClicked sync.Map // pid -> struct{}

// claimClick 登记"这个窗口已经点进游戏"；已经登记过返回 false。
func claimClick(pid uint32) bool {
	_, loaded := aeClicked.LoadOrStore(pid, struct{}{})
	return !loaded
}

// isClickClaimed 判断该窗口是否已登记过点击成功。
func isClickClaimed(pid uint32) bool {
	_, ok := aeClicked.Load(pid)
	return ok
}

// resetClickClaims 换批时清账（pid 会被系统复用，不能留到下一批）。
func resetClickClaims() { aeClicked.Range(func(k, _ any) bool { aeClicked.Delete(k); return true }) }

// multiAutoEnterBudget 返回多开单窗口搜索登录按钮的预算：
// 取配置槽位与"按当前客户端数放宽的兜底时长（25s + 3s*数量，上限 90s）"的较大值，
// 防止 13~15 开高负载下慢加载窗口在签票后 30~50 秒才画出按钮时提前过期。
func multiAutoEnterBudget() time.Duration {
	return multiAutoEnterBudgetFor(len(runningPids()))
}

func multiAutoEnterBudgetFor(clients int) time.Duration {
	if clients < 0 {
		clients = 0
	}
	scaled := multiAutoEnterMinBudget + time.Duration(clients)*3*time.Second
	const maxScaled = 90 * time.Second
	if scaled > maxScaled {
		scaled = maxScaled
	}
	return max(loadConfig().AutoEnterSlot(), scaled)
}

// singleAutoEnter 单开的路径：签票后半秒开始，10 秒窗口内反复试。
func singleAutoEnter(pid uint32, acc Account) {
	name := displayName(acc)
	if !claimClick(pid) {
		return
	}
	beginAutoEnterActive()
	defer endAutoEnterActive()

	time.Sleep(autoEnterDelay)
	start := time.Now()
	clicked, gone := playbtn.EnterOnce(pid, autoEnterWindow, autoEnterGone, logf)
	if clicked && gone {
		logf("自动进入：%s 已进入游戏（用时 %v）", name, time.Since(start).Round(100*time.Millisecond))
		return
	}
	if clicked {
		logf("自动进入：%s 点了但按钮没消失，放弃（不影响游戏）", name)
		return
	}
	logf("自动进入：%s 在 %.0f 秒窗口内没找到可点的播放按钮，放弃（不影响游戏）",
		name, autoEnterWindow.Seconds())
}

// runAutoEnterBatch 多开的监控墙协同协程：不再在 90 秒闸门上干等。
//
// 窗口出现或早期渐进排列打开监控墙后即刻确认墙体与穿透状态同步；
// 若已设置禁止自动开墙或批次已切换则直接退出。
func runAutoEnterBatch(gen uint64) {
	defer func() {
		aeMu.Lock()
		if aeWallGen == gen {
			aeOn = false
		}
		aeMu.Unlock()
	}()

	if skipAutoWall.Load() || aeNoAutoWall.Load() {
		return
	}

	autoEnterGateMu.Lock()
	gate := autoEnterGate
	autoEnterGateMu.Unlock()

	deadline := time.Now().Add(autoEnterWallWait)
	for time.Now().Before(deadline) {
		if gen != 0 && aeBatchGen.Load() != gen {
			return
		}
		if autoEnterWallOpenFn() {
			autoEnterEnsureWallFn()
			return
		}
		if gate == nil {
			autoEnterEnsureWallFn()
			return
		}
		select {
		case <-gate:
			autoEnterEnsureWallFn()
			return
		default:
		}
		if autoEnterCountWindowsFn(runningPids()) > 0 {
			// 已有游戏窗口出现：给渐进排列一个极短窗口先开墙，随后立即兜底确认。
			timer := time.NewTimer(300 * time.Millisecond)
			select {
			case <-gate:
				timer.Stop()
			case <-timer.C:
			}
			if gen != 0 && aeBatchGen.Load() != gen {
				return
			}
			autoEnterEnsureWallFn()
			return
		}
		time.Sleep(150 * time.Millisecond)
	}

	if gen != 0 && aeBatchGen.Load() != gen {
		return
	}
	autoEnterEnsureWallFn()
}

// runAutoEnterWindow 签票后先短暂等待游戏消化票据（1500ms），再独立加入统一点击协调队列。
// 容器模式下额外等待容器首次同步槽位完成，避免与 WebView2 抢焦点或窗口挪动冲突。
func runAutoEnterWindow(r autoEnterReq) {
	if autoEnterSettleDelay > 0 {
		time.Sleep(autoEnterSettleDelay)
	}
	if r.batchGen != 0 && aeBatchGen.Load() != r.batchGen {
		return
	}
	if aeWaitGate.Load() {
		autoEnterGateMu.Lock()
		gate := autoEnterGate
		autoEnterGateMu.Unlock()
		if gate != nil {
			timer := time.NewTimer(autoEnterDockGateTimeout)
			select {
			case <-gate:
				timer.Stop()
			case <-timer.C:
			}
		}
		if r.batchGen != 0 && aeBatchGen.Load() != r.batchGen {
			return
		}
	}
	if !autoEnterAliveFn(r.pid) {
		logf("自动进入：%s 已退出，跳过", r.name)
		markAutoEnterSettledForBatch(r.batchGen, r.pid)
		return
	}
	if isClickClaimed(r.pid) {
		markAutoEnterSettledForBatch(r.batchGen, r.pid)
		return
	}
	aeCoordinator.enqueue(r, multiAutoEnterBudget())
}

// ── 统一点击协调队列 ─────────────────────────────────────────────

type clickQueueItem struct {
	pid         uint32
	name        string
	order       int64
	seq         uint64 // 同 order 时按入队先后稳定排序
	batchGen    uint64
	budget      time.Duration
	deadline    time.Time
	nextTryAt   time.Time
	bounceFocus bool
}

// clickCoordinator 负责把所有多开窗口的自动点击串行化到一个单协程队列里，
// 避免多窗口同时抢鼠标/焦点导致漏点，并支持失败后轮转弹跳焦点重试。
type clickCoordinator struct {
	mu      sync.Mutex
	items   []*clickQueueItem
	running bool
	nextSeq uint64
	wakeCh  chan struct{}
	doneCh  chan struct{}
}

var aeCoordinator = &clickCoordinator{
	wakeCh: make(chan struct{}, 1),
}

// enqueue 将已就位窗口按 order 加入协调队列，并在必要时拉起唯一的协调协程。
func (c *clickCoordinator) enqueue(r autoEnterReq, budget time.Duration) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()

	if r.batchGen != 0 && aeBatchGen.Load() != r.batchGen {
		return
	}
	for _, it := range c.items {
		if it.pid == r.pid && it.batchGen == r.batchGen {
			return
		}
	}

	c.nextSeq++
	item := &clickQueueItem{
		pid:       r.pid,
		name:      r.name,
		order:     r.order,
		seq:       c.nextSeq,
		batchGen:  r.batchGen,
		budget:    budget,
		deadline:  now.Add(budget),
		nextTryAt: now,
	}
	c.items = append(c.items, item)
	sort.SliceStable(c.items, func(i, j int) bool {
		if c.items[i].order != c.items[j].order {
			return c.items[i].order < c.items[j].order
		}
		return c.items[i].seq < c.items[j].seq
	})
	if !c.running {
		c.running = true
		ch := make(chan struct{})
		c.doneCh = ch
		go c.run(ch)
	} else {
		c.wakeLocked()
	}
}

// resetForBatch 开启新批次时清空旧批次残留条目，避免旧窗口继续抢点。
func (c *clickCoordinator) resetForBatch(gen uint64) {
	c.mu.Lock()
	kept := c.items[:0]
	for _, it := range c.items {
		if it.batchGen == gen {
			kept = append(kept, it)
		}
	}
	c.items = kept
	c.wakeLocked()
	c.mu.Unlock()
}

// purgeStale 清理过期批次的残留条目（保留当前批次仍在等待的窗口）。
func (c *clickCoordinator) purgeStale(curGen uint64) {
	c.mu.Lock()
	kept := c.items[:0]
	for _, it := range c.items {
		if it.batchGen == 0 || it.batchGen == curGen {
			kept = append(kept, it)
		}
	}
	if len(kept) != len(c.items) {
		c.items = kept
		c.wakeLocked()
	}
	c.mu.Unlock()
}

// waitIdle 等待协调器排空队列并释放监控墙穿透状态（供测试收尾同步使用）。
func (c *clickCoordinator) waitIdle(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		c.mu.Lock()
		running := c.running
		doneCh := c.doneCh
		c.mu.Unlock()
		if doneCh == nil {
			return !running
		}
		select {
		case <-doneCh:
			if !running {
				return true
			}
		default:
			rem := time.Until(deadline)
			if rem <= 0 {
				return false
			}
			timer := time.NewTimer(rem)
			select {
			case <-doneCh:
				timer.Stop()
			case <-timer.C:
				return false
			}
		}
	}
}

func (c *clickCoordinator) wakeLocked() {
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

func (c *clickCoordinator) containsLocked(target *clickQueueItem) bool {
	for _, it := range c.items {
		if it == target {
			return true
		}
	}
	return false
}

func (c *clickCoordinator) removeLocked(target *clickQueueItem) {
	for i, it := range c.items {
		if it == target {
			c.items = append(c.items[:i], c.items[i+1:]...)
			return
		}
	}
}

func (c *clickCoordinator) remove(target *clickQueueItem) {
	c.mu.Lock()
	c.removeLocked(target)
	c.mu.Unlock()
}

func (c *clickCoordinator) pruneLocked(now time.Time) {
	curGen := aeBatchGen.Load()
	kept := c.items[:0]
	for _, it := range c.items {
		if it.batchGen != 0 && it.batchGen != curGen {
			continue
		}
		if isClickClaimed(it.pid) {
			markAutoEnterSettledForBatch(it.batchGen, it.pid)
			continue
		}
		if !autoEnterAliveFn(it.pid) {
			logf("自动进入：%s 已退出，跳过", it.name)
			markAutoEnterSettledForBatch(it.batchGen, it.pid)
			continue
		}
		if now.After(it.deadline) {
			logf("自动进入：%s 在 %.0f 秒内未能进入游戏，跳过（不影响游戏）", it.name, it.budget.Seconds())
			markAutoEnterSettledForBatch(it.batchGen, it.pid)
			continue
		}
		kept = append(kept, it)
	}
	c.items = kept
}

func (c *clickCoordinator) pickNext(visited map[*clickQueueItem]bool) (*clickQueueItem, bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()

	c.pruneLocked(now)
	if len(c.items) == 0 {
		c.running = false
		return nil, true
	}

	for _, it := range c.items {
		if !visited[it] && !now.Before(it.nextTryAt) {
			visited[it] = true
			return it, false
		}
	}

	// 本轮已把所有就绪窗口各试过一次，重置本轮标记开始下一轮。
	clear(visited)
	for _, it := range c.items {
		if !now.Before(it.nextTryAt) {
			visited[it] = true
			return it, false
		}
	}
	return nil, false
}

func (c *clickCoordinator) run(doneCh chan struct{}) {
	defer close(doneCh)
	beginAutoEnterActive()
	defer endAutoEnterActive()

	visited := make(map[*clickQueueItem]bool)
	for {
		item, empty := c.pickNext(visited)
		if empty {
			return
		}
		if item == nil {
			timer := time.NewTimer(clickIdlePollInterval)
			select {
			case <-timer.C:
			case <-c.wakeCh:
			}
			timer.Stop()
			continue
		}
		c.processItem(item)
	}
}

func (c *clickCoordinator) processItem(item *clickQueueItem) {
	c.mu.Lock()
	if !c.containsLocked(item) || (item.batchGen != 0 && aeBatchGen.Load() != item.batchGen) {
		c.removeLocked(item)
		c.mu.Unlock()
		return
	}
	pid := item.pid
	name := item.name
	batchGen := item.batchGen
	bounceFocus := item.bounceFocus
	c.mu.Unlock()

	if isClickClaimed(pid) {
		markAutoEnterSettledForBatch(batchGen, pid)
		c.remove(item)
		return
	}
	if !autoEnterAliveFn(pid) {
		logf("自动进入：%s 已退出，跳过", name)
		markAutoEnterSettledForBatch(batchGen, pid)
		c.remove(item)
		return
	}

	// 点击当前窗口前，先释放其它已进大厅客户端可能残留的后台鼠标锁定，
	// 防止前一个刚进游戏的窗口在 40ms 点击间隙把光标拽回它的中心。
	for _, otherPid := range runningPids() {
		if otherPid == 0 || otherPid == pid || !isClickClaimed(otherPid) {
			continue
		}
		if oh := win.MainWindowOfPID(otherPid); oh != 0 {
			win.NotifyInactive(oh)
		}
	}

	clickStart := time.Now()
	var found, clicked, gone bool
	if tryClick := autoEnterTryClickFn; tryClick != nil {
		found, clicked, gone, _ = tryClick(pid, autoEnterGone, logf)
	} else {
		found, clicked, gone, _ = autoEnterFocusClickFn(pid, autoEnterGone, bounceFocus, logf)
	}
	spent := time.Since(clickStart)

	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()

	// 在统一队列里替其它已就位窗口补回本轮排队等待消耗的点击耗时，避免多开靠后的窗口预算被前面吃光。
	if spent > 0 {
		for _, it := range c.items {
			if it != item {
				it.deadline = it.deadline.Add(spent)
			}
		}
	}

	// 点击期间若已切到新批次，绝不污染新批次的 aeClicked 记账。
	if batchGen != 0 && aeBatchGen.Load() != batchGen {
		c.removeLocked(item)
		return
	}
	if !c.containsLocked(item) {
		return
	}

	if clicked && gone {
		claimClick(pid)
		markAutoEnterSettledForBatch(batchGen, pid)
		logf("自动进入：%s 已进入游戏（按钮已消失）", name)
		c.removeLocked(item)
		return
	}
	if found {
		if clicked {
			item.bounceFocus = true
			logf("自动进入：%s 点了但按钮还在，下轮弹跳焦点重试", name)
		}
		item.nextTryAt = now.Add(clickRetryFoundDelay)
		return
	}
	item.nextTryAt = now.Add(clickRetryNotFoundDelay)
}

// ── 批次放行信号 ────────────────────────────────────────────────

var (
	aeStartMu sync.Mutex
	aeStartCh chan struct{}
)

// armAutoEnterStart 建这一批的放行信号（在 armAutoEnterBatch 里调）。
func armAutoEnterStart() {
	aeStartMu.Lock()
	if aeStartCh != nil {
		close(aeStartCh) // 上一批没等到放行就作废，别让它的窗口一直等
	}
	aeStartCh = make(chan struct{})
	aeStartMu.Unlock()
}

// autoEnterStartChan 取当前批次的放行信号（没有就返回 nil，表示立刻开始）。
func autoEnterStartChan() <-chan struct{} {
	aeStartMu.Lock()
	defer aeStartMu.Unlock()
	return aeStartCh
}

// closeAutoEnterStart 放行（重复调用安全）。
func closeAutoEnterStart() {
	aeStartMu.Lock()
	if aeStartCh != nil {
		close(aeStartCh)
		aeStartCh = nil
	}
	aeStartMu.Unlock()
}
// ensureWallForAutoEnter 确保监控墙开着；打不开不阻塞后续点击。
func ensureWallForAutoEnter() {
	if skipAutoWall.Load() || aeNoAutoWall.Load() {
		logf("自动进入：这套组关了自动开墙，跳过")
		return
	}
	if win.WallOpen() {
		syncWallPassthrough()
		return
	}
	if len(runningPids()) < 2 {
		return
	}
	if _, err := ToggleWall(); err != nil {
		logf("自动进入：打开监控墙失败: %v", err)
	}
	for i := 0; i < 50 && !win.WallOpen(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if win.WallOpen() {
		syncWallPassthrough()
		logf("自动进入：监控墙已确认打开")
	} else {
		logf("自动进入：监控墙没打开（不影响点击，会切成鼠标穿透）")
	}
}

// ── 监控墙鼠标穿透的引用计数 ────────────────────────────────────

var (
	wallPassMu sync.Mutex
	wallPassN  int
)

func holdWallPassthrough(on bool) {
	wallPassMu.Lock()
	defer wallPassMu.Unlock()
	if on {
		wallPassN++
		if wallPassN == 1 || autoEnterWallOpenFn() {
			autoEnterSetWallClickThroughFn(true)
		}
		return
	}
	if wallPassN == 0 {
		return
	}
	wallPassN--
	if wallPassN == 0 {
		autoEnterSetWallClickThroughFn(false)
	}
}

// syncWallPassthrough 在监控墙刚打开后补齐鼠标穿透状态，避免先启动的窗口被新开墙挡住。
func syncWallPassthrough() {
	wallPassMu.Lock()
	defer wallPassMu.Unlock()
	if wallPassN > 0 {
		autoEnterSetWallClickThroughFn(true)
	}
}
