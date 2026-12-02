package app

// 挂起批量放行的回归：只有"凑齐这一批"（或兜底超时）才能放行，
// 否则等于又退回普通连发。

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"skylogin/internal/device"
)

func TestSuspendBatchReleasesWhenFull(t *testing.T) {
	beginSuspendBatch(3)
	defer endSuspendBatch()

	b := currentSuspendBatch()
	if b == nil {
		t.Fatal("beginSuspendBatch(3) 之后应当有批次")
	}
	b.add()
	b.add()
	select {
	case <-b.open:
		t.Fatal("只建了 2/3 就放行了")
	default:
	}
	b.add()
	select {
	case <-b.open:
	default:
		t.Fatal("3/3 建好后应当放行")
	}
}

func TestEndSuspendBatchReleases(t *testing.T) {
	beginSuspendBatch(2)
	b := currentSuspendBatch()
	b.add() // 只建了一个
	endSuspendBatch()
	select {
	case <-b.open:
	default:
		t.Fatal("收尾时必须放行，否则挂起的进程会一直卡着")
	}
	if currentSuspendBatch() != nil {
		t.Fatal("收尾后批次应当清空")
	}
}

// 单开不启用挂起批次：n<=1 时 currentSuspendBatch 必须是 nil，
// launchAt 才会走原来的启动路径。
func TestSuspendBatchSkippedForSingle(t *testing.T) {
	beginSuspendBatch(1)
	if currentSuspendBatch() != nil {
		t.Fatal("单开不该启用挂起批次")
	}
	endSuspendBatch()
}

func TestSuspendBatchWaitTimeout(t *testing.T) {
	beginSuspendBatch(5)
	b := currentSuspendBatch()
	b.add()
	start := time.Now()
	b.wait(50 * time.Millisecond) // 模拟兜底：等不到齐就自己放行
	if d := time.Since(start); d < 40*time.Millisecond {
		t.Fatalf("wait 应该等到超时，实际 %v", d)
	}
	endSuspendBatch()
}

// TestStaggerDelayEvenSpread 验证 7 开与翻倍到 14 开时错峰间隔都能均匀摊在 150ms 内，避免尾部被单实例拦截。
func TestStaggerDelayEvenSpread(t *testing.T) {
	if got := staggerDelay(0, 7); got != 0 {
		t.Fatalf("order=0 应不延迟，实际 %v", got)
	}
	if got := staggerDelay(6, 7); got != 120*time.Millisecond {
		t.Fatalf("7 开末位期望 120ms，实际 %v", got)
	}
	prev := time.Duration(-1)
	for i := int64(0); i < 14; i++ {
		d := staggerDelay(i, 14)
		if d <= prev {
			t.Fatalf("14 开第 %d 位应严格递增以防尾部扎堆: prev=%v cur=%v", i, prev, d)
		}
		if d > 150*time.Millisecond {
			t.Fatalf("14 开第 %d 位不应超过 150ms 安全窗口: %v", i, d)
		}
		prev = d
	}
}

// TestPlainStaggerDelay 验证无挂起直接启动已改为 0ms 同时拉起（不再额外错峰）。
func TestPlainStaggerDelay(t *testing.T) {
	for _, order := range []int64{-1, 0, 1, 14, 20, 30} {
		if got := plainStaggerDelay(order); got != 0 {
			t.Fatalf("plainStaggerDelay(%d) = %v，期望 0", order, got)
		}
	}
}

// TestWavePriorityDelay 验证 4 开以内不降优先级，5 开及以上按每 4 个一波递增 8s 并在 24s 封顶。
func TestWavePriorityDelay(t *testing.T) {
	cases := []struct {
		order int64
		total int
		want  time.Duration
	}{
		{0, 4, 0},
		{3, 4, 0},
		{4, 4, 0},
		{0, 14, 0},
		{3, 14, 0},
		{4, 14, 8 * time.Second},
		{7, 14, 8 * time.Second},
		{8, 14, 16 * time.Second},
		{11, 14, 16 * time.Second},
		{12, 14, 24 * time.Second},
		{15, 16, 24 * time.Second},
		{16, 20, 24 * time.Second},
	}
	for _, tc := range cases {
		if got := wavePriorityDelay(tc.order, tc.total); got != tc.want {
			t.Fatalf("wavePriorityDelay(%d, %d) = %v，期望 %v", tc.order, tc.total, got, tc.want)
		}
	}
}

// TestPrecheckLaunchablePreservesOrderAndCountsUnverified 验证多开并发预检在各账号耗时
// 不均、乱序完成时仍严格保留 picked 原顺序，并准确统计未确认（网络类）数量与状态。
func TestPrecheckLaunchablePreservesOrderAndCountsUnverified(t *testing.T) {
	dir := t.TempDir()
	oldDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDir }()

	picked := []Account{
		{Channel: "netease", PlayerID: "u1", UserID: "u1", Username: "u1@x", MpayToken: "tok1", CredState: "expired"},
		{Channel: "netease", PlayerID: "u2", UserID: "u2", Username: "u2@x", MpayToken: "tok2", CredState: "ok"},
		{Channel: "netease", PlayerID: "u3", UserID: "u3", Username: "u3@x", MpayToken: "tok3"},
		{Channel: "netease", PlayerID: "u4", UserID: "u4", Username: "u4@x", MpayToken: "tok4"},
		{Channel: "netease", PlayerID: "u5", UserID: "u5", Username: "u5@x", MpayToken: "tok5"},
		{Channel: "netease", PlayerID: "u6", UserID: "u6", Username: "u6@x", MpayToken: "tok6", CredState: "ok"},
	}
	if err := saveList(picked); err != nil {
		t.Fatal(err)
	}

	oldMint := mintOnceFn
	defer func() { mintOnceFn = oldMint }()
	mintOnceFn = func(a Account, dev *device.ClientProfile) (string, string, error) {
		switch a.UserID {
		case "u1":
			// 故意让第一个账号最慢完成，迫使后续工人先完成并验证按原序组装
			time.Sleep(240 * time.Millisecond)
			return "tk-1", "netease", nil
		case "u2":
			time.Sleep(20 * time.Millisecond)
			return "", "", fmt.Errorf("%w（DNS 超时）", errCredUnverified)
		case "u3":
			time.Sleep(10 * time.Millisecond)
			return "tk-3", "netease", nil
		case "u4":
			time.Sleep(30 * time.Millisecond)
			return "", "", fmt.Errorf("%w（1306）", errCredExpired)
		case "u5":
			time.Sleep(120 * time.Millisecond)
			return "tk-5", "netease", nil
		case "u6":
			time.Sleep(5 * time.Millisecond)
			return "", "", fmt.Errorf("%w（连接重置）", errCredUnverified)
		default:
			return "", "", fmt.Errorf("未知测试账号: %s", a.UserID)
		}
	}

	alive, tickets, channels, unverified := precheckLaunchable(picked, nil)
	if unverified != 2 {
		t.Fatalf("unverified 期望 2，实际 %d", unverified)
	}
	if len(alive) != 3 {
		t.Fatalf("alive 期望 3 个，实际 %d: %+v", len(alive), alive)
	}
	wantIDs := []string{"u1", "u3", "u5"}
	wantTickets := []string{"tk-1", "tk-3", "tk-5"}
	for i := range wantIDs {
		if alive[i].UserID != wantIDs[i] || tickets[i] != wantTickets[i] || channels[i] != "netease" {
			t.Fatalf("索引 %d 顺序或内容不符: got=(%s,%s,%s) want=(%s,%s,netease)",
				i, alive[i].UserID, tickets[i], channels[i], wantIDs[i], wantTickets[i])
		}
	}

	list, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	gotState := map[string]string{}
	for _, a := range list {
		gotState[a.UserID] = a.CredState
	}
	if gotState["u1"] != "ok" || gotState["u3"] != "ok" || gotState["u5"] != "ok" {
		t.Fatalf("出票成功账号应置为 ok: %v", gotState)
	}
	if gotState["u4"] != "expired" {
		t.Fatalf("真失效账号 u4 应标 expired，实际 %q", gotState["u4"])
	}
	if gotState["u2"] != "ok" || gotState["u6"] != "ok" {
		t.Fatalf("未确认账号不应改写原状态: %v", gotState)
	}
}

// TestPreMintGateSpacesCalls 验证 preMintGate 能把并发到达的预签请求按配置的最小间隔摊开。
func TestPreMintGateSpacesCalls(t *testing.T) {
	const (
		n        = 5
		interval = 50 * time.Millisecond
	)
	gate := &preMintGate{interval: interval}

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		passed = make([]time.Time, 0, n)
	)
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gate.wait()
			now := time.Now()
			mu.Lock()
			passed = append(passed, now)
			mu.Unlock()
		}()
	}
	wg.Wait()

	if total := time.Since(start); total < time.Duration(n-1)*interval {
		t.Fatalf("总耗时 %v 小于 %d 次间隔之和 %v", total, n-1, time.Duration(n-1)*interval)
	}
	sort.Slice(passed, func(i, j int) bool { return passed[i].Before(passed[j]) })
	for i := 1; i < len(passed); i++ {
		gap := passed[i].Sub(passed[i-1])
		// 允许极小的线程调度抖动，但不允许扎堆同时放行
		if gap < interval-5*time.Millisecond {
			t.Fatalf("第 %d 与第 %d 次放行间隔过短: %v（期望 >= %v）", i-1, i, gap, interval)
		}
	}
}

// clearPrecheckCacheForTest 清空全局预检缓存，保证单测之间互不干扰。
func clearPrecheckCacheForTest() {
	precheckCache.mu.Lock()
	defer precheckCache.mu.Unlock()
	precheckCache.entries = map[string]precheckCacheEntry{}
}

// TestConfigReplyDefaults 验证批量发票节流默认参数已更新为每 150ms 放行 3 个。
func TestConfigReplyDefaults(t *testing.T) {
	var cfg Config
	if got := cfg.ReplyBurst(); got != 3 {
		t.Fatalf("Config{}.ReplyBurst() 期望 3，实际 %d", got)
	}
	if got := cfg.ReplyWindow(); got != 150*time.Millisecond {
		t.Fatalf("Config{}.ReplyWindow() 期望 150ms，实际 %v", got)
	}
	if defaultReplyBurst != 3 || defaultReplyWindow != 150*time.Millisecond {
		t.Fatalf("defaultReplyBurst/Window 期望 3/150ms，实际 %d/%v", defaultReplyBurst, defaultReplyWindow)
	}
}

// TestPrecheckLaunchableUsesFreshCacheOnce 验证预检缓存命中时跳过重复签票、
// 一次性消费（第二次重签），以及过期或 token 变更后自动重新校验。
func TestPrecheckLaunchableUsesFreshCacheOnce(t *testing.T) {
	dir := t.TempDir()
	oldDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDir }()

	clearPrecheckCacheForTest()
	defer clearPrecheckCacheForTest()

	u1 := Account{Channel: "netease", PlayerID: "u1", UserID: "u1", Username: "u1@x", MpayToken: "tok1"}
	u2 := Account{Channel: "netease", PlayerID: "u2", UserID: "u2", Username: "u2@x", MpayToken: "tok2"}
	if err := saveList([]Account{u1, u2}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	mintCalls := map[string]int{}
	oldMint := mintOnceFn
	defer func() { mintOnceFn = oldMint }()
	mintOnceFn = func(a Account, dev *device.ClientProfile) (string, string, error) {
		mu.Lock()
		mintCalls[a.UserID]++
		n := mintCalls[a.UserID]
		mu.Unlock()
		return fmt.Sprintf("minted-%s-%d", a.UserID, n), "netease", nil
	}

	// 1. keep=false 的结果不得写入缓存；keep=true 写入缓存后，第一次 precheckLaunchable 应跳过 u1 的签票。
	storeFreshPrecheck(u1, precheckOutcome{acc: u1, ticket: "should-not-cache", keep: false}, time.Now())
	storeFreshPrecheck(u1, precheckOutcome{acc: u1, ticket: "cached-tk-1", channel: "netease", keep: true, credState: "ok"}, time.Now())

	alive, tickets, channels, unverified := precheckLaunchable([]Account{u1, u2}, nil)
	if unverified != 0 || len(alive) != 2 {
		t.Fatalf("第一次期望 2 个可用且 unverified=0，实际 alive=%d unverified=%d", len(alive), unverified)
	}
	if tickets[0] != "cached-tk-1" || channels[0] != "netease" {
		t.Fatalf("u1 应直接复用缓存票据，实际 ticket=%q channel=%q", tickets[0], channels[0])
	}
	if tickets[1] != "minted-u2-1" {
		t.Fatalf("u2 未命中缓存应现签，实际 ticket=%q", tickets[1])
	}
	if mintCalls["u1"] != 0 || mintCalls["u2"] != 1 {
		t.Fatalf("第一次签票次数不符: %v", mintCalls)
	}

	// 2. 缓存消费一次即删除，第二次同一账号必须重新调用 mintOnceFn，绝不复用同一张一次性票据。
	_, tickets, _, _ = precheckLaunchable([]Account{u1}, nil)
	if tickets[0] != "minted-u1-1" || mintCalls["u1"] != 1 {
		t.Fatalf("第二次 u1 应重新签票，实际 ticket=%q calls=%d", tickets[0], mintCalls["u1"])
	}

	// 3. 过期缓存必须失效并重新签票。
	storeFreshPrecheck(u1, precheckOutcome{acc: u1, ticket: "expired-tk", channel: "netease", keep: true, credState: "ok"}, time.Now().Add(-precheckCacheTTL-time.Second))
	_, tickets, _, _ = precheckLaunchable([]Account{u1}, nil)
	if tickets[0] != "minted-u1-2" || mintCalls["u1"] != 2 {
		t.Fatalf("过期缓存应触发重签，实际 ticket=%q calls=%d", tickets[0], mintCalls["u1"])
	}

	// 4. token 变更后即使未过期也必须失效并重新签票。
	storeFreshPrecheck(u1, precheckOutcome{acc: u1, ticket: "old-tok-tk", channel: "netease", keep: true, credState: "ok"}, time.Now())
	u1Changed := u1
	u1Changed.MpayToken = "tok1-new"
	_, tickets, _, _ = precheckLaunchable([]Account{u1Changed}, nil)
	if tickets[0] != "minted-u1-3" || mintCalls["u1"] != 3 {
		t.Fatalf("token 变更后应触发重签，实际 ticket=%q calls=%d", tickets[0], mintCalls["u1"])
	}
}

func TestMultiAutoEnterBudgetScalesWithClients(t *testing.T) {
	if got := multiAutoEnterBudgetFor(0); got < 25*time.Second {
		t.Fatalf("0 客户端兜底期望 >=25s，实际 %v", got)
	}
	if got := multiAutoEnterBudgetFor(13); got < 64*time.Second {
		t.Fatalf("13 客户端兜底期望 >=64s，实际 %v", got)
	}
	if got := multiAutoEnterBudgetFor(30); got > 90*time.Second && loadConfig().AutoEnterSlot() <= 90*time.Second {
		t.Fatalf("超多开兜底不应超过 90s，实际 %v", got)
	}
}
