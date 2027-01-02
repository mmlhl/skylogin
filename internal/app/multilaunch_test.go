package app

import (
	"os"
	"testing"
	"time"

	"skylogin/internal/win"
)

func TestConfigLaunchStagger(t *testing.T) {
	if got := (Config{}).LaunchStagger(); got != defaultLaunchStagger {
		t.Fatalf("默认错峰应为 %v，实际=%v", defaultLaunchStagger, got)
	}
	if got := (Config{LaunchStaggerMs: -1}).LaunchStagger(); got != 0 {
		t.Fatalf("负值应关闭错峰，实际=%v", got)
	}
	if got := (Config{LaunchStaggerMs: 30}).LaunchStagger(); got != 100*time.Millisecond {
		t.Fatalf("过小正值应钳制到 100ms，实际=%v", got)
	}
	if got := (Config{LaunchStaggerMs: 99999}).LaunchStagger(); got != 5000*time.Millisecond {
		t.Fatalf("过大值应钳制到 5000ms，实际=%v", got)
	}
	if got := (Config{LaunchStaggerMs: 600}).LaunchStagger(); got != 600*time.Millisecond {
		t.Fatalf("600ms 应原样生效，实际=%v", got)
	}
}

func TestRegisterClientClearsFallbackWhenMultiple(t *testing.T) {
	clientsMu.Lock()
	oldClients := clients
	oldRunning := runningByAccount
	oldFellback := fellback
	oldSeq := launchSeq
	clients = map[uint32]*multiSlot{}
	runningByAccount = map[string]uint32{}
	fellback = nil
	launchSeq = 0
	clientsMu.Unlock()
	defer func() {
		clientsMu.Lock()
		clients = oldClients
		runningByAccount = oldRunning
		fellback = oldFellback
		launchSeq = oldSeq
		clientsMu.Unlock()
	}()

	a1 := Account{Channel: "netease", PlayerID: "p1", UserID: "u1", NickName: "号1"}
	a2 := Account{Channel: "netease", PlayerID: "p2", UserID: "u2", NickName: "号2"}
	registerClient(1001, &multiSlot{acc: &a1, seq: -1})
	clientsMu.Lock()
	if fellback == nil || fellback.pid != 1001 {
		clientsMu.Unlock()
		t.Fatalf("单客户端时 fellback 应指向首个客户端")
	}
	clientsMu.Unlock()

	registerClient(1002, &multiSlot{acc: &a2, seq: -1})
	clientsMu.Lock()
	if fellback != nil {
		clientsMu.Unlock()
		t.Fatalf("多客户端共存时 fellback 必须清空，防止误路由")
	}
	if clients[1001].seq != 0 || clients[1002].seq != 1 {
		s1, s2 := clients[1001].seq, clients[1002].seq
		clientsMu.Unlock()
		t.Fatalf("顺序号应单调递增，got=%d,%d", s1, s2)
	}
	clientsMu.Unlock()
}

func TestAllocLaunchOrdersPreservesSequenceWhenAppending(t *testing.T) {
	clientsMu.Lock()
	oldClients := clients
	oldRunning := runningByAccount
	oldSeq := launchSeq
	clients = map[uint32]*multiSlot{}
	runningByAccount = map[string]uint32{}
	launchSeq = 5
	clientsMu.Unlock()
	defer func() {
		clientsMu.Lock()
		clients = oldClients
		runningByAccount = oldRunning
		launchSeq = oldSeq
		clientsMu.Unlock()
	}()

	// 场上无活进程：从 0 重新开始
	if base := allocLaunchOrders(3); base != 0 {
		t.Fatalf("场上无活进程时应从 0 开始，got=%d", base)
	}

	// 注册当前进程本身作为"活进程"（seq=2），验证追加启动不撞序号
	myPID := uint32(os.Getpid())
	acc := Account{Channel: "netease", PlayerID: "palive1", UserID: "alive1", NickName: "活号"}
	registerClient(myPID, &multiSlot{acc: &acc, seq: 2})
	base := allocLaunchOrders(2)
	if base < 3 {
		t.Fatalf("运行中追加启动的序号起点必须 > 已有最大 seq(2)，got=%d", base)
	}
}

func TestFilterRunningFromGroupPlan(t *testing.T) {
	a1 := Account{Channel: "netease", PlayerID: "p1", UserID: "u1", NickName: "一"}
	a2 := Account{Channel: "netease", PlayerID: "p2", UserID: "u2", NickName: "二"}
	a3 := Account{Channel: "netease", PlayerID: "p3", UserID: "u3", NickName: "三"}
	plan := groupLaunchPlan{
		picked: []Account{a1, a2, a3},
		rects: []win.TargetRect{
			{X: 0, Y: 0, W: 400, H: 300},
			{X: 400, Y: 0, W: 400, H: 300},
			{X: 800, Y: 0, W: 400, H: 300},
		},
		useRects: true,
	}
	got, skipped := filterRunningFromGroupPlan(plan, func(k string) bool {
		return k == accountKey(a2)
	})
	if len(skipped) != 1 || skipped[0] != "二" {
		t.Fatalf("应跳过运行中的账号二，skipped=%v", skipped)
	}
	if len(got.picked) != 2 || accountKey(got.picked[0]) != accountKey(a1) || accountKey(got.picked[1]) != accountKey(a3) {
		t.Fatalf("剩余账号不对: %+v", got.picked)
	}
	if len(got.rects) != 2 || got.rects[0].X != 0 || got.rects[1].X != 800 {
		t.Fatalf("剩余矩形未与账号对齐: %+v", got.rects)
	}
}

func TestExecuteGroupBatchStaggeredOrder(t *testing.T) {
	oldStagger := launchStaggerFn
	launchStaggerFn = func() time.Duration { return 20 * time.Millisecond }
	defer func() { launchStaggerFn = oldStagger }()

	a1 := Account{Channel: "netease", PlayerID: "pg1", UserID: "g1", NickName: "甲"}
	a2 := Account{Channel: "netease", PlayerID: "pg2", UserID: "g2", NickName: "乙"}
	a3 := Account{Channel: "netease", PlayerID: "pg3", UserID: "g3", NickName: "丙"}
	plan := groupLaunchPlan{picked: []Account{a1, a2, a3}}

	var orderSeen []string
	var seqs []int64
	t0 := time.Now()
	started, err := executeGroupBatch(plan, groupBatchOps{
		precheck: func(in []Account) ([]Account, []string, []string, int) {
			return in, []string{"t1", "t2", "t3"}, []string{"netease", "netease", "netease"}, 0
		},
		before:  func() error { return nil },
		prepare: func(a Account) (string, error) { return "mock-" + a.UserID, nil },
		start: func(a Account, path, tk, ch string, order int64) error {
			orderSeen = append(orderSeen, a.UserID)
			seqs = append(seqs, order)
			return nil
		},
	})
	elapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("executeGroupBatch failed: %v", err)
	}
	if len(started) != 3 {
		t.Fatalf("started=%d, want 3", len(started))
	}
	if len(orderSeen) != 3 || orderSeen[0] != "g1" || orderSeen[1] != "g2" || orderSeen[2] != "g3" {
		t.Fatalf("应严格按顺序错峰启动，got=%v", orderSeen)
	}
	if !(seqs[0] < seqs[1] && seqs[1] < seqs[2]) {
		t.Fatalf("顺序号应严格递增，got=%v", seqs)
	}
	if elapsed < 35*time.Millisecond {
		t.Fatalf("3 个实例 × 20ms 错峰至少应耗时 ~40ms，实际=%v", elapsed)
	}
}

func TestPlanGroupLaunchAutoEnterOverridesGlobalMultiOff(t *testing.T) {
	a1 := Account{Channel: "netease", PlayerID: "p1", UserID: "u1", NickName: "默认勾选号"}
	a2 := Account{Channel: "netease", PlayerID: "p2", UserID: "u2", NickName: "手动取消号"}
	a3 := Account{Channel: "netease", PlayerID: "p3", UserID: "u3", NickName: "显式开启号"}
	byKey := map[string]Account{
		accountKey(a1): a1,
		accountKey(a2): a2,
		accountKey(a3): a3,
	}
	f := false
	tr := true
	globalMultiOff := Config{MultiAutoEnter: &f}

	// 启动组总开关开启（AutoEnterOff=false），且全局多开自动进入关闭时：
	// - 成员 s.AutoEnter == nil（界面默认打勾）应明确开启自动进入；
	// - 成员 s.AutoEnter == false 仍应关闭；
	// - 成员 s.AutoEnter == true 应开启。
	gOn := LaunchGroup{
		Name:         "测试组",
		AutoEnterOff: false,
		Slots: []GroupSlot{
			{AccountKey: accountKey(a1), AutoEnter: nil},
			{AccountKey: accountKey(a2), AutoEnter: &f},
			{AccountKey: accountKey(a3), AutoEnter: &tr},
		},
	}
	planOn := planGroupLaunch(gOn, byKey, 0, 0)
	if len(planOn.picked) != 3 {
		t.Fatalf("期望选中 3 个账号，实际 %d", len(planOn.picked))
	}
	if !autoEnterDecision(planOn.picked[0], true, globalMultiOff) {
		t.Fatalf("启动组总开关开启且成员默认勾选(nil)时，不应回退全局 multiAutoEnter=false")
	}
	if autoEnterDecision(planOn.picked[1], true, globalMultiOff) {
		t.Fatalf("启动组内显式关闭(false)的成员不应开启自动进入")
	}
	if !autoEnterDecision(planOn.picked[2], true, globalMultiOff) {
		t.Fatalf("启动组内显式开启(true)的成员应开启自动进入")
	}

	// 组总开关关闭（AutoEnterOff=true）时，所有成员（含显式 true）一律关闭。
	gOff := gOn
	gOff.AutoEnterOff = true
	planOff := planGroupLaunch(gOff, byKey, 0, 0)
	for i, acc := range planOff.picked {
		if autoEnterDecision(acc, true, Config{MultiAutoEnter: &tr}) {
			t.Fatalf("组总开关关闭时，第 %d 个成员不应开启自动进入", i)
		}
	}
}
