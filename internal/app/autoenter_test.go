package app

// 自动进入的开关优先级：账号单独设置 > 多开默认 / 单开默认。
//
// 这三层是用户明确要求的（账号设置、多开设置、启动配置各一份），
// 所以优先级必须钉死，不能"看情况"。

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"skylogin/internal/playbtn"
)

func boolPtr(v bool) *bool { return &v }

func TestAutoEnterDefaultOn(t *testing.T) {
	var c Config // 两个字段都是 nil
	if !autoEnterDecision(Account{}, false, c) {
		t.Fatal("单开默认应该是开启")
	}
	if !autoEnterDecision(Account{}, true, c) {
		t.Fatal("多开默认应该是开启")
	}
}

func TestAutoEnterAccountOverridesGlobal(t *testing.T) {
	c := Config{AutoEnterPlay: boolPtr(false), MultiAutoEnter: boolPtr(false)}
	acc := Account{AutoEnter: boolPtr(true)}
	if !autoEnterDecision(acc, false, c) {
		t.Fatal("账号自己开了就该进，哪怕单开默认是关的")
	}
	if !autoEnterDecision(acc, true, c) {
		t.Fatal("账号自己开了就该进，哪怕多开默认是关的")
	}

	acc2 := Account{AutoEnter: boolPtr(false)}
	on := Config{AutoEnterPlay: boolPtr(true), MultiAutoEnter: boolPtr(true)}
	if autoEnterDecision(acc2, false, on) {
		t.Fatal("账号自己关了就不该进，哪怕默认是开的")
	}
	if autoEnterDecision(acc2, true, on) {
		t.Fatal("账号自己关了就不该进，哪怕多开默认是开的")
	}
}

func TestAutoEnterSingleAndMultiAreSeparate(t *testing.T) {
	c := Config{AutoEnterPlay: boolPtr(true), MultiAutoEnter: boolPtr(false)}
	if !autoEnterDecision(Account{}, false, c) {
		t.Fatal("单开开关是开的，单开应该进")
	}
	if autoEnterDecision(Account{}, true, c) {
		t.Fatal("多开开关是关的，多开不该进")
	}

	c2 := Config{AutoEnterPlay: boolPtr(false), MultiAutoEnter: boolPtr(true)}
	if autoEnterDecision(Account{}, false, c2) {
		t.Fatal("单开开关是关的，单开不该进")
	}
	if !autoEnterDecision(Account{}, true, c2) {
		t.Fatal("多开开关是开的，多开应该进")
	}
}

// TestAutoEnterWindowIsTenSeconds 时间窗是产品约束（"只在签票后 10 秒内"），
// 改这个常量必须同时改文档和界面提示，所以钉在测试里。
func TestAutoEnterWindowIsTenSeconds(t *testing.T) {
	if autoEnterWindow != 10*time.Second {
		t.Fatalf("自动进入的时间窗应该是 10 秒，现在是 %v", autoEnterWindow)
	}
}

// TestAutoEnterGate：多开的"窗口稳定"闸门——没放行之前不许开始计时。
func TestAutoEnterGate(t *testing.T) {
	releaseAutoEnterBatch() // 先清掉别的用例可能留下的闸门

	// 没有闸门（单开）时立刻通过
	done := make(chan struct{})
	go func() { waitAutoEnterGate(); close(done) }()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("没有闸门时不该阻塞")
	}

	// 挂上闸门：等待方必须被挡住
	armAutoEnterBatch(0)
	blocked := make(chan struct{})
	go func() { waitAutoEnterGate(); close(blocked) }()
	select {
	case <-blocked:
		t.Fatal("闸门还没放行就通过了")
	case <-time.After(150 * time.Millisecond):
	}

	// 放行后立刻通过
	releaseAutoEnterBatch()
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("放行之后应该立刻返回")
	}

	// 放行后闸门清空：再等也不会卡住
	again := make(chan struct{})
	go func() { waitAutoEnterGate(); close(again) }()
	select {
	case <-again:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("闸门已放行，后续等待不该阻塞")
	}
}

// TestAutoEnterSettledModes 验证按 PID 追踪自动进入收尾状态的就绪、死亡跳过、超时与换批重置行为。
func TestAutoEnterSettledModes(t *testing.T) {
	oldAlive := autoEnterAliveFn
	oldDir := dataDirFn
	dir := t.TempDir()
	dataDirFn = func() string { return dir }
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		autoEnterAliveFn = oldAlive
		dataDirFn = oldDir
		resetAutoEnterSettled()
	})

	alive := map[uint32]bool{9001: true, 9002: true}
	autoEnterAliveFn = func(pid uint32) bool { return alive[pid] }

	// 空列表立即返回 true
	if !waitAllAutoEnterSettled(nil, 50*time.Millisecond) {
		t.Fatal("空 PID 列表不应阻塞")
	}

	// 开启批次后，未收尾 PID 会阻塞到超时
	armAutoEnterBatch(2)
	if waitAllAutoEnterSettled([]uint32{9001, 9002}, 60*time.Millisecond) {
		t.Fatal("仍有未收尾 PID 时不应提前返回 true")
	}

	// 只标记 9001 收尾时，9002 仍未完成
	markAutoEnterSettled(9001)
	if !waitAllAutoEnterSettled([]uint32{9001}, 50*time.Millisecond) {
		t.Fatal("9001 已收尾，单独等待 9001 应立即返回 true")
	}
	if waitAllAutoEnterSettled([]uint32{9001, 9002}, 50*time.Millisecond) {
		t.Fatal("9002 尚未收尾，不应提前放行")
	}

	// 9002 进程退出后应视为不再阻塞
	alive[9002] = false
	if !waitAllAutoEnterSettled([]uint32{9001, 9002}, 500*time.Millisecond) {
		t.Fatal("9002 已退出，剩余存活客户端均已收尾，应放行")
	}

	// 关闭自动进入的账号在多开 scheduleAutoEnter 后应直接标记收尾，不拖住等待
	armAutoEnterBatch(1)
	if err := saveConfig(Config{MultiAutoEnter: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	alive[9003] = true
	scheduleAutoEnter(9003, Account{PlayerID: "p3"}, true, "测试关闭")
	if !waitAllAutoEnterSettled([]uint32{9003}, 50*time.Millisecond) {
		t.Fatal("关闭自动进入的多开账号应在 scheduleAutoEnter 后直接标记收尾")
	}

	// 新批次重置后，旧已收尾 PID 必须重新等待；旧等待方也会被换批提前唤醒返回 false
	waitDone := make(chan bool, 1)
	alive[9004] = true
	go func() {
		waitDone <- waitAllAutoEnterSettled([]uint32{9004}, 2*time.Second)
	}()
	time.Sleep(40 * time.Millisecond)
	armAutoEnterBatch(1)
	select {
	case ok := <-waitDone:
		if ok {
			t.Fatal("换批中断旧等待方时应返回 false")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("换批后旧 waitAllAutoEnterSettled 未被及时唤醒")
	}
	if waitAllAutoEnterSettled([]uint32{9001}, 50*time.Millisecond) {
		t.Fatal("armAutoEnterBatch 后应清空上一批的 settled 记录")
	}
}

// TestRunAutoEnterBatchOpensWallPromptlyWithout90sGateWait 验证多开监控墙协同协程
// 在窗口出现后立即确认开墙，不再在 90 秒闸门上阻塞等待。
func TestRunAutoEnterBatchOpensWallPromptlyWithout90sGateWait(t *testing.T) {
	oldWallOpen, oldCountWins, oldEnsureWall, oldWallWait, oldAlive := autoEnterWallOpenFn, autoEnterCountWindowsFn, autoEnterEnsureWallFn, autoEnterWallWait, autoEnterAliveFn
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		autoEnterWallOpenFn, autoEnterCountWindowsFn, autoEnterEnsureWallFn, autoEnterWallWait, autoEnterAliveFn = oldWallOpen, oldCountWins, oldEnsureWall, oldWallWait, oldAlive
		skipAutoWall.Store(false)
		aeNoAutoWall.Store(false)
	})

	skipAutoWall.Store(false)
	autoEnterWallWait = 5 * time.Second
	autoEnterWallOpenFn = func() bool { return false }
	autoEnterAliveFn = func(uint32) bool { return true }
	autoEnterCountWindowsFn = func([]uint32) int { return 1 }

	ensured := make(chan struct{}, 1)
	autoEnterEnsureWallFn = func() {
		select {
		case ensured <- struct{}{}:
		default:
		}
	}

	// 即使批次闸门尚未放行，runAutoEnterBatch 也不该死等 90 秒
	armAutoEnterBatch(2)
	gen := aeBatchGen.Load()
	done := make(chan struct{})
	go func() {
		runAutoEnterBatch(gen)
		close(done)
	}()

	select {
	case <-ensured:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("窗口已出现但 runAutoEnterBatch 未及时确认开墙（疑似仍被 90s 闸门阻塞）")
	}
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("runAutoEnterBatch 确认开墙后应及时退出")
	}
}

func TestAutoEnterClickGuardScopedPassthrough(t *testing.T) {
	oldBusy, oldContains, oldSet := autoEnterUserMouseBusyFn, autoEnterWallContainsPointFn, autoEnterSetWallClickThroughFn
	t.Cleanup(func() {
		autoEnterUserMouseBusyFn = oldBusy
		autoEnterWallContainsPointFn = oldContains
		autoEnterSetWallClickThroughFn = oldSet
		wallPassMu.Lock()
		wallPassN = 0
		wallPassMu.Unlock()
	})

	var calls []bool
	autoEnterSetWallClickThroughFn = func(on bool) {
		calls = append(calls, on)
	}

	// 1. 监控墙未覆盖点击点：完全不切穿透
	autoEnterUserMouseBusyFn = func() bool { return false }
	autoEnterWallContainsPointFn = func(int, int) bool { return false }
	proceed, restore := autoEnterClickGuard(100, 100)
	if !proceed || restore != nil {
		t.Fatalf("未遮挡时应直接放行且无需 restore，实际 proceed=%v restore=%v", proceed, restore != nil)
	}
	if len(calls) != 0 {
		t.Fatalf("未遮挡时不应触碰监控墙穿透，calls=%v", calls)
	}

	// 2. 用户正按着鼠标：礼让跳过且不切穿透
	autoEnterUserMouseBusyFn = func() bool { return true }
	autoEnterWallContainsPointFn = func(int, int) bool { return true }
	proceed, restore = autoEnterClickGuard(100, 100)
	if proceed || restore != nil {
		t.Fatalf("用户按着鼠标时应礼让跳过，实际 proceed=%v restore=%v", proceed, restore != nil)
	}
	if len(calls) != 0 {
		t.Fatalf("礼让时不该切穿透，calls=%v", calls)
	}

	// 3. 监控墙覆盖点击点：仅在点击周期内开启穿透，restore 后立即还原
	autoEnterUserMouseBusyFn = func() bool { return false }
	autoEnterWallContainsPointFn = func(int, int) bool { return true }
	proceed, restore = autoEnterClickGuard(200, 300)
	if !proceed || restore == nil {
		t.Fatalf("遮挡时应放行并提供 restore，实际 proceed=%v restore=%v", proceed, restore != nil)
	}
	if len(calls) != 1 || !calls[0] {
		t.Fatalf("遮挡时点击前应开启穿透，calls=%v", calls)
	}
	restore()
	if len(calls) != 2 || calls[1] {
		t.Fatalf("点击结束后 restore 应立即关闭穿透，calls=%v", calls)
	}
}

func TestAutoEnterDockWaitGateAndActiveFlag(t *testing.T) {
	oldAlive, oldTry, oldSettle, oldGateTimeout := autoEnterAliveFn, autoEnterTryClickFn, autoEnterSettleDelay, autoEnterDockGateTimeout
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		aeCoordinator.waitIdle(2 * time.Second)
		autoEnterAliveFn, autoEnterTryClickFn, autoEnterSettleDelay, autoEnterDockGateTimeout = oldAlive, oldTry, oldSettle, oldGateTimeout
		aeActiveCount.Store(0)
		aeCooldownUntil.Store(0)
		resetClickClaims()
		resetAutoEnterSettled()
	})

	const pid uint32 = 14001
	autoEnterSettleDelay = 0
	autoEnterDockGateTimeout = 2 * time.Second
	autoEnterAliveFn = func(p uint32) bool { return p == pid }
	clickedCh := make(chan uint32, 1)
	autoEnterTryClickFn = func(p uint32, _ time.Duration, _ playbtn.Logf) (bool, bool, bool, time.Duration) {
		clickedCh <- p
		return true, true, true, 0
	}

	armAutoEnterBatchEx(1, false, true)
	if !isAutoEnterActive() {
		t.Fatal("容器等待闸门挂起期间 isAutoEnterActive 必须为 true")
	}
	gen := aeBatchGen.Load()
	go runAutoEnterWindow(autoEnterReq{pid: pid, name: "容器窗", batchGen: gen})

	select {
	case <-clickedCh:
		t.Fatal("容器尚未完成首帧同步（闸门未放行），不应提前点击")
	case <-time.After(120 * time.Millisecond):
	}

	releaseAutoEnterBatch()
	select {
	case got := <-clickedCh:
		if got != pid {
			t.Fatalf("点击了错误 PID: %d", got)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("闸门放行后应立即触发自动进入点击")
	}
	if !aeCoordinator.waitIdle(2 * time.Second) {
		t.Fatal("协调器未在预期时间内排空")
	}
	if !isAutoEnterActive() {
		t.Fatal("刚结束后的冷却期内 isAutoEnterActive 仍应保持 true")
	}
}

// 自动进入的顺序与槽位规则：这两条直接决定"8 开只点了 3 个"会不会复现。

// 一个窗口只能点一次：点完游戏可能已经进去了，再点就是在大厅/商城里乱点。
func TestClaimClickOnlyOnce(t *testing.T) {
	resetClickClaims()
	if !claimClick(1001) {
		t.Fatal("第一次应当允许点")
	}
	if claimClick(1001) {
		t.Fatal("同一个 pid 不该允许第二次")
	}
	if !claimClick(1002) {
		t.Fatal("不同 pid 互不影响")
	}
	// 换批清账后可以重新点（pid 会被系统复用）
	resetClickClaims()
	if !claimClick(1001) {
		t.Fatal("清账后应当可以再点")
	}
	resetClickClaims()
}

// 槽位：默认 4 秒，可配，限制在 1~15 秒。
func TestAutoEnterSlot(t *testing.T) {
	cases := []struct {
		ms   int
		want time.Duration
	}{
		{0, 10 * time.Second},
		{2000, 2 * time.Second},
		{6000, 6 * time.Second},
		{100, time.Second},         // 下限
		{999999, 30 * time.Second}, // 上限
	}
	for _, c := range cases {
		cfg := Config{AutoEnterSlotMs: c.ms}
		if got := cfg.AutoEnterSlot(); got != c.want {
			t.Errorf("AutoEnterSlotMs=%d => %v want %v", c.ms, got, c.want)
		}
	}
}

// TestAutoEnterPerWindowUnblocksWithoutWaitingArrangement 验证单个窗口签票后只需等待短暂的
// settle 间隔即独立开始自动进入，不等待窗口排列也不被同批未签票的慢窗口拖住。
func TestAutoEnterPerWindowUnblocksWithoutWaitingArrangement(t *testing.T) {
	oldAlive, oldTry, oldFocus, oldSettle := autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		aeCoordinator.waitIdle(2 * time.Second)
		autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay = oldAlive, oldTry, oldFocus, oldSettle
		resetClickClaims()
		resetAutoEnterSettled()
	})

	const fastPID uint32 = 11001
	const slowPID uint32 = 11002

	autoEnterSettleDelay = 80 * time.Millisecond
	autoEnterAliveFn = func(pid uint32) bool {
		return pid == fastPID || pid == slowPID
	}

	clickedCh := make(chan uint32, 4)
	var mu sync.Mutex
	autoEnterTryClickFn = func(pid uint32, _ time.Duration, _ playbtn.Logf) (bool, bool, bool, time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		clickedCh <- pid
		return true, true, true, 0
	}

	armAutoEnterBatch(2)
	gen := aeBatchGen.Load()

	// 快窗口签票后启动协程；慢窗口既没签票也没收尾，批次闸门也尚未放行
	done := make(chan struct{})
	go func() {
		runAutoEnterWindow(autoEnterReq{pid: fastPID, name: "快窗", batchGen: gen})
		close(done)
	}()

	// settle 间隔结束前不许提前点击
	select {
	case pid := <-clickedCh:
		t.Fatalf("窗口 %d 尚未过 settle 等待期，不应提前点击", pid)
	case <-time.After(30 * time.Millisecond):
	}

	// 不释放批次闸门、也不碰慢窗口，快窗口应在 settle 到期后立即独立入队并点击
	select {
	case pid := <-clickedCh:
		if pid != fastPID {
			t.Fatalf("点击了错误 PID: %d", pid)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("快窗口签票并等待 settle 后应独立开始自动进入，不该等待排列或慢窗口")
	}

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("快窗口入队后应立即结束 runAutoEnterWindow")
	}

	if !waitAllAutoEnterSettled([]uint32{fastPID}, 1*time.Second) {
		t.Fatal("快窗口点击成功后应标记为 settled")
	}
	if waitAllAutoEnterSettled([]uint32{fastPID, slowPID}, 60*time.Millisecond) {
		t.Fatal("慢窗口尚未收尾时，全批等待不应提前返回 true")
	}
}

// TestUnifiedClickQueueRetriesWithBounceUntilTransition 验证点中但画面没切走时，
// 统一队列不会提前锁死该窗口，而是开启 bounceFocus 在下一轮重试直到按钮消失后再记账，绝不点第三次。
func TestUnifiedClickQueueRetriesWithBounceUntilTransition(t *testing.T) {
	oldAlive, oldTry, oldFocus, oldSettle := autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		aeCoordinator.waitIdle(2 * time.Second)
		autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay = oldAlive, oldTry, oldFocus, oldSettle
		resetClickClaims()
		resetAutoEnterSettled()
	})

	const targetPID uint32 = 12001
	autoEnterSettleDelay = 0
	autoEnterAliveFn = func(pid uint32) bool { return pid == targetPID }
	autoEnterTryClickFn = nil

	type attemptRec struct {
		bounce bool
	}
	var (
		mu       sync.Mutex
		attempts []attemptRec
	)
	doneCh := make(chan struct{})
	autoEnterFocusClickFn = func(pid uint32, _ time.Duration, bounceFocus bool, _ playbtn.Logf) (bool, bool, bool, time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		attempts = append(attempts, attemptRec{bounce: bounceFocus})
		n := len(attempts)
		if n == 1 {
			// 第 1 次点击：点下去了但停在准备界面（gone=false），不能锁死
			if isClickClaimed(pid) {
				t.Errorf("第 1 次尝试时不应提前登记 claimClick")
			}
			return true, true, false, 0
		}
		if n == 2 {
			close(doneCh)
			return true, true, true, 0
		}
		return true, true, true, 0
	}

	armAutoEnterBatch(1)
	gen := aeBatchGen.Load()
	runAutoEnterWindow(autoEnterReq{pid: targetPID, name: "弹跳重试窗", order: 1, batchGen: gen})

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("超时：统一协调队列未在预期时间内完成第 2 次弹跳重试")
	}

	if !aeCoordinator.waitIdle(2 * time.Second) {
		t.Fatal("协调队列在按钮消失后未排空退出")
	}
	if !waitAllAutoEnterSettled([]uint32{targetPID}, 1*time.Second) {
		t.Fatal("按钮消失后必须同时标记为 settled")
	}

	mu.Lock()
	gotAttempts := append([]attemptRec(nil), attempts...)
	mu.Unlock()

	if len(gotAttempts) != 2 {
		t.Fatalf("期望点击 2 次，实际点击 %d 次: %+v", len(gotAttempts), gotAttempts)
	}
	if gotAttempts[0].bounce {
		t.Fatal("第 1 次尝试不应启用 bounceFocus")
	}
	if !gotAttempts[1].bounce {
		t.Fatal("第 1 次 clicked&&!gone 后，第 2 次尝试必须启用 bounceFocus=true")
	}
	if !isClickClaimed(targetPID) {
		t.Fatal("按钮消失后必须登记 claimClick")
	}

	// 再次提交同 PID 同批次，必须被 claimClick 拦截，绝不再点第 3 次
	runAutoEnterWindow(autoEnterReq{pid: targetPID, name: "弹跳重试窗", order: 1, batchGen: gen})
	if !aeCoordinator.waitIdle(1 * time.Second) {
		t.Fatal("重复提交同 PID 后队列应保持空闲")
	}
	mu.Lock()
	finalCount := len(attempts)
	mu.Unlock()
	if finalCount != 2 {
		t.Fatalf("已进入游戏的窗口不应再被点第 3 次，当前次数=%d", finalCount)
	}
}

// TestUnifiedClickQueueSerializesByOrder 验证多个已就绪窗口进入统一队列后，
// 由唯一协调协程严格按 order 从小到大串行处理，绝不并发抢鼠标。
func TestUnifiedClickQueueSerializesByOrder(t *testing.T) {
	oldAlive, oldTry, oldFocus, oldSettle := autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		aeCoordinator.waitIdle(2 * time.Second)
		autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay = oldAlive, oldTry, oldFocus, oldSettle
		resetClickClaims()
		resetAutoEnterSettled()
	})

	const (
		gatePID uint32 = 13000
		pid1    uint32 = 13001
		pid2    uint32 = 13002
	)
	autoEnterSettleDelay = 0
	autoEnterAliveFn = func(pid uint32) bool {
		return pid == gatePID || pid == pid1 || pid == pid2
	}
	autoEnterTryClickFn = nil

	inGate := make(chan struct{})
	releaseGate := make(chan struct{})
	var (
		active    atomic.Int32
		maxActive atomic.Int32
		mu        sync.Mutex
		orderGot  []uint32
	)

	autoEnterFocusClickFn = func(pid uint32, _ time.Duration, _ bool, _ playbtn.Logf) (bool, bool, bool, time.Duration) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		if pid == gatePID {
			close(inGate)
			<-releaseGate
		} else {
			time.Sleep(25 * time.Millisecond)
		}

		mu.Lock()
		orderGot = append(orderGot, pid)
		mu.Unlock()
		return true, true, true, 0
	}

	armAutoEnterBatch(3)
	gen := aeBatchGen.Load()

	// 先让占位窗口进入协调器并卡在钩子里，确保后续两个窗口同时在队列里排队排序。
	runAutoEnterWindow(autoEnterReq{pid: gatePID, name: "闸门窗", order: 0, batchGen: gen})
	select {
	case <-inGate:
	case <-time.After(1 * time.Second):
		t.Fatal("占位窗口未能进入协调器")
	}

	// 故意先提交 order=2，再提交 order=1，验证队列按 order 排序而非按到达顺序乱点。
	runAutoEnterWindow(autoEnterReq{pid: pid2, name: "二号窗", order: 2, batchGen: gen})
	runAutoEnterWindow(autoEnterReq{pid: pid1, name: "一号窗", order: 1, batchGen: gen})
	close(releaseGate)

	if !aeCoordinator.waitIdle(3 * time.Second) {
		t.Fatal("协调队列未在预期时间内完成全部窗口点击")
	}
	if !waitAllAutoEnterSettled([]uint32{gatePID, pid1, pid2}, 1*time.Second) {
		t.Fatal("全部窗口点击完成后均应标记 settled")
	}

	if gotMax := maxActive.Load(); gotMax != 1 {
		t.Fatalf("统一队列必须严格串行点击，但并发峰值达到 %d", gotMax)
	}

	mu.Lock()
	got := append([]uint32(nil), orderGot...)
	mu.Unlock()

	want := []uint32{gatePID, pid1, pid2}
	if len(got) != len(want) {
		t.Fatalf("点击数量不对: got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("点击顺序未按 order 串行: got=%v want=%v", got, want)
		}
	}
}

// TestAutoEnterSettledOnExpireAndEarlyAbort 验证预算到期淘汰与 runAutoEnterWindow 提前退出时
// 都会把对应 PID 标记为 settled，避免收尾等待方阻塞。
func TestAutoEnterSettledOnExpireAndEarlyAbort(t *testing.T) {
	oldAlive, oldTry, oldFocus, oldSettle := autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		aeCoordinator.waitIdle(2 * time.Second)
		autoEnterAliveFn, autoEnterTryClickFn, autoEnterFocusClickFn, autoEnterSettleDelay = oldAlive, oldTry, oldFocus, oldSettle
		resetClickClaims()
		resetAutoEnterSettled()
	})

	const (
		deadPID   uint32 = 14001
		expirePID uint32 = 14002
	)
	autoEnterSettleDelay = 0
	autoEnterAliveFn = func(pid uint32) bool { return pid == expirePID }
	autoEnterTryClickFn = func(pid uint32, _ time.Duration, _ playbtn.Logf) (bool, bool, bool, time.Duration) {
		return false, false, false, 0
	}

	armAutoEnterBatch(2)
	gen := aeBatchGen.Load()

	// 1. 进程在入队前已退出：runAutoEnterWindow 提前返回且标记 settled
	runAutoEnterWindow(autoEnterReq{pid: deadPID, name: "已退窗", batchGen: gen})
	if !waitAllAutoEnterSettled([]uint32{deadPID}, 200*time.Millisecond) {
		t.Fatal("已退出窗口在 runAutoEnterWindow 提前放弃后应标记 settled")
	}

	// 2. 预算极短导致 pruneLocked 过期淘汰：必须标记 settled
	aeCoordinator.enqueue(autoEnterReq{pid: expirePID, name: "超时窗", order: 1, batchGen: gen}, 40*time.Millisecond)
	if !waitAllAutoEnterSettled([]uint32{expirePID}, 2*time.Second) {
		t.Fatal("协调队列预算超时丢弃条目后应标记 settled")
	}
}
