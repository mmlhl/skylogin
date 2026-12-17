package app

// 多开预检与寄宿续期的回归测试。
//
// 2026-11-11 的用户日志：同一个号单开正常（票是宿主的寄宿槽出的），多开却报
// "凭证有效的账号不足两个"。原因是预检只验账号**自己**的 token，而寄宿号的票
// 根本不是它自己的 token 出的——于是"单开能起、多开说过期"。

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"skylogin/internal/device"
)

func TestPrecheckCache20sTTLAndSingleUse(t *testing.T) {
	acc := Account{Channel: "netease", PlayerID: "9001", UserID: "9001", MpayToken: "tok", Region: "android"}
	base := time.Now()
	storeFreshPrecheck(acc, precheckOutcome{acc: acc, ticket: "TK-20S", channel: "netease", keep: true, credState: "ok"}, base)

	// 20 秒内可复用一次，取出后立即失效
	if got, ok := takeFreshPrecheck(acc, base.Add(15*time.Second)); !ok || got.ticket != "TK-20S" {
		t.Fatalf("15s 内应命中缓存票据，实际 ok=%v ticket=%q", ok, got.ticket)
	}
	if _, ok := takeFreshPrecheck(acc, base.Add(16*time.Second)); ok {
		t.Fatal("一次性票据取出后不应再被第二次命中")
	}

	// 超过 20 秒自动过期
	storeFreshPrecheck(acc, precheckOutcome{acc: acc, ticket: "TK-EXP", channel: "netease", keep: true, credState: "ok"}, base)
	if _, ok := takeFreshPrecheck(acc, base.Add(21*time.Second)); ok {
		t.Fatal("超过 20 秒的预检缓存应过期")
	}
}

func TestShouldSkipCredCheck10MinCooldown(t *testing.T) {
	now := time.Now()
	okRecent := Account{Channel: "netease", PlayerID: "1", UserID: "1", CredState: "ok", LastCheck: now.Add(-5 * time.Minute).Unix()}
	if !shouldSkipCredCheck(okRecent, now) {
		t.Fatal("10 分钟内已确认 ok 的账号应跳过重复检查")
	}
	okStale := Account{Channel: "netease", PlayerID: "1", UserID: "1", CredState: "ok", LastCheck: now.Add(-11 * time.Minute).Unix()}
	if shouldSkipCredCheck(okStale, now) {
		t.Fatal("超过 10 分钟应重新检查")
	}
	expiredRecent := Account{Channel: "netease", PlayerID: "2", UserID: "2", CredState: "expired", LastCheck: now.Add(-2 * time.Minute).Unix()}
	if shouldSkipCredCheck(expiredRecent, now) {
		t.Fatal("非 ok 状态（expired）即使在 10 分钟内也不应跳过")
	}
}

func TestRememberedTicketSkipsUnboundAccount(t *testing.T) {
	dir := t.TempDir()
	oldDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDir }()

	// 未登记 hostslots.json 的普通网易号应直接跳过宿主扫描
	acc := Account{Channel: "netease", PlayerID: "7001", UserID: "7001"}
	if _, err := rememberedTicket(acc); err == nil || !strings.Contains(err.Error(), "未登记") {
		t.Fatalf("未登记寄宿槽应立即返回，实际 err=%v", err)
	}
}

func TestGroupPartialPrecheckStores20sCacheAndReusesOnSkipFailed(t *testing.T) {
	dir := t.TempDir()
	oldDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDir }()

	a1 := Account{Channel: "netease", PlayerID: "101", UserID: "101", Name: "正常号", MpayToken: "tok-101"}
	a2 := Account{Channel: "netease", PlayerID: "102", UserID: "102", Name: "过期号", MpayToken: "tok-102"}
	byKey := map[string]Account{"101": a1, "102": a2}
	g := LaunchGroup{ID: "g1", Name: "测试组", Slots: []GroupSlot{{AccountKey: "101"}, {AccountKey: "102"}}}
	plan := planGroupLaunch(g, byKey, 1920, 1080)

	mintCalls := 0
	oldMint := mintOnceFn
	defer func() { mintOnceFn = oldMint }()
	mintOnceFn = func(a Account, dev *device.ClientProfile) (string, string, error) {
		mintCalls++
		if a.UserID == "101" {
			return "FRESH-101", "netease", nil
		}
		return "", "", fmt.Errorf("%w", errCredExpired)
	}

	// 1. 首次启动（skipFailed=false）：不停止旧客户端，返回 PartialPrecheckError，且缓存好正常号票据
	beforeCalled := false
	_, err := executeGroupBatchWithSkip(plan, groupBatchOps{
		precheck: func(a []Account) ([]Account, []string, []string, int) { return precheckGroupAccounts(a, byKey, nil) },
		before:   func() error { beforeCalled = true; return nil },
		prepare:  func(a Account) (string, error) { return "mirror", nil },
		start:    func(Account, string, string, string, int64) error { return nil },
	}, false)
	pe, ok := err.(*PartialPrecheckError)
	if !ok || beforeCalled || pe.ValidCount != 1 || pe.TotalCount != 2 || len(pe.Failed) != 1 || pe.Failed[0] != "过期号" {
		t.Fatalf("部分失效未返回预期确认错误: err=%v beforeCalled=%v", err, beforeCalled)
	}
	if mintCalls != 2 {
		t.Fatalf("首次预检应签票 2 次，实际 %d", mintCalls)
	}

	// 2. 用户确认跳过继续（skipFailed=true）：应直接复用 20 秒内已签发的 FRESH-101，不再重复调 mintOnceFn
	var gotTicket string
	started, err := executeGroupBatchWithSkip(plan, groupBatchOps{
		precheck: func(a []Account) ([]Account, []string, []string, int) { return precheckGroupAccounts(a, byKey, nil) },
		before:   func() error { beforeCalled = true; return nil },
		prepare:  func(a Account) (string, error) { return "mirror", nil },
		start: func(_ Account, _ string, tk, _ string, _ int64) error {
			gotTicket = tk
			return nil
		},
	}, true)
	if err != nil || !beforeCalled || len(started) != 1 || gotTicket != "FRESH-101" {
		t.Fatalf("确认跳过后应启动成功并复用缓存票据: started=%d tk=%q err=%v", len(started), gotTicket, err)
	}
	if mintCalls != 3 {
		// 只有失败的 102 重试了一次，101 必须复用缓存
		t.Fatalf("101 应复用 20 秒缓存，总签票次数应为 3，实际 %d", mintCalls)
	}
}

func TestTryActivateRunningInstanceSendsFocus(t *testing.T) {
	dir := t.TempDir()
	oldDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDir }()

	focused := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ctl/ping":
			fmt.Fprintf(w, `{"ok":true,"pid":%d}`, os.Getpid())
		case "/api/window":
			focused = true
			w.Write([]byte(`{"ok":true,"zoomed":false}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	ctlContent := fmt.Sprintf(`{"url":%q,"pid":%d}`, srv.URL, os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, ctlFileName), []byte(ctlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	if !TryActivateRunningInstance("", "") {
		t.Fatal("检测到存活实例时 TryActivateRunningInstance 应返回 true")
	}
	if !focused {
		t.Fatal("双击桌面图标唤醒已有实例时应调用 /api/window focus")
	}
}

// TestPrecheckKeepsHostedAccount 预检必须按"能不能出票"判断，而不是"自己 token 活不活"。
func TestPrecheckKeepsHostedAccount(t *testing.T) {
	dir := t.TempDir()
	oldDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDir }()

	now := time.Now().Unix()
	host := Account{
		Channel: "netease", PlayerID: "1001", UserID: "1001", Username: "host@x",
		MpayToken: "1-" + b64(t, `{"g_i":"aecglf6ee4aaaarz","sa":-9,"t":1}`),
		CredState: "ok", UpdatedAt: now,
	}
	// 被寄宿的号：自己的 token 已经"半死"（查资料 1306），但槽位票照样能出
	hosted := Account{
		Channel: "netease", PlayerID: "2002", UserID: "2002", Username: "hosted@x",
		MpayToken: "1-" + b64(t, `{"g_i":"aecfs5n2y4aaaakd","sa":3,"t":1,"lt":1790000000}`),
		CredState: "expired", UpdatedAt: now,
	}
	// 既没寄宿、自己的 token 也确实不能用
	broken := Account{
		Channel: "netease", PlayerID: "3003", UserID: "3003", Username: "broken@x",
		MpayToken: "1-" + b64(t, `{"g_i":"aecfs5n2y4aaaakd","sa":3,"t":1,"lt":1790000000}`),
		UpdatedAt: now,
	}
	if err := saveList([]Account{host, hosted, broken}); err != nil {
		t.Fatal(err)
	}
	recordSlotBinding("1001", "2002")

	oldMint := mintOnceFn
	defer func() { mintOnceFn = oldMint }()
	mintOnceFn = func(a Account, dev *device.ClientProfile) (string, string, error) {
		if a.UserID == "2002" {
			return "SLOT-TICKET", "netease", nil
		}
		return "", "", fmt.Errorf("%w（MPay 拒绝: 1306 用户登录失效）", errCredExpired)
	}

	alive, tickets, channels, unverified := precheckLaunchable([]Account{hosted, broken}, nil)
	if unverified != 0 {
		t.Fatalf("这不该被算成「没问到服务端」，unverified=%d", unverified)
	}
	if len(alive) != 1 || alive[0].UserID != "2002" {
		t.Fatalf("被寄宿的号被预检踢掉了：alive=%v", alive)
	}
	if tickets[0] != "SLOT-TICKET" || channels[0] != "netease" {
		t.Fatalf("预检没把票带回来：ticket=%q channel=%q", tickets[0], channels[0])
	}

	list, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		switch a.UserID {
		case "2002":
			if a.CredState != "ok" {
				t.Fatalf("出票成功的号状态应改回 ok，实际 %q", a.CredState)
			}
		case "3003":
			if a.CredState != "expired" {
				t.Fatalf("真出不了票的号应标 expired，实际 %q", a.CredState)
			}
		}
	}
}

// TestHealHostedCredRefusesLongTermToken 长期凭证不能被槽位票换成会话凭证。
//
// 槽位票换回来的是 sa=3 的会话凭证；拿 sa=-9 的长期凭证去换等于把"永久"
// 换成"会过期"（.ai/凭证研究/02 实测过）。
func TestHealHostedCredRefusesLongTermToken(t *testing.T) {
	dir := t.TempDir()
	oldDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDir }()

	recordSlotBinding("1001", "2002")
	acc := Account{
		Channel: "netease", PlayerID: "2002", UserID: "2002",
		MpayToken: "1-" + b64(t, `{"g_i":"aecfs5n2y4aaaakd","sa":-9,"t":1}`),
		CredState: "ok",
	}
	if healHostedCred(acc) {
		t.Fatal("sa=-9 的长期凭证不该拿槽位票去换（会降级成会话凭证）")
	}
}
