package app

// 自动进入的开关优先级：账号单独设置 > 多开默认 / 单开默认。
//
// 这三层是用户明确要求的（账号设置、多开设置、启动配置各一份），
// 所以优先级必须钉死，不能"看情况"。

import (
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
