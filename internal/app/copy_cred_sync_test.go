package app

import (
	"encoding/json"
	"os"
	"testing"
)

// TestSaveAccountSyncsDeviceAndCredsToCopies 验证刷新原件凭证时：
//   - MpayToken、DeviceID、A50Token、A50DeviceID、SavedUser/SavedPass、CredState、TokenSa 一并同步给所有副本；
//   - 副本的 CopyKey、Region（安卓/iOS）、Name、Tags 保持独立不被覆盖。
func TestSaveAccountSyncsDeviceAndCredsToCopies(t *testing.T) {
	oldTok := "1-" + b64(t, `{"si":"s1","s":"yd_old","g_i":"aecfs5n2y4aaaakd","t":7,"sa":-99}`)
	newTok := "1-" + b64(t, `{"si":"s2","s":"hexnew","g_i":"aecfs5n2y4aaaakd","t":1,"sa":-9}`)
	newA50 := "1-" + b64(t, `{"si":"s3","s":"a50new","g_i":"aecglf6ee4aaaarz","t":1,"sa":-9}`)

	setupStore(t, []Account{
		{
			Channel: "netease", PlayerID: "p100", UserID: "p100", Name: "主号安卓", Region: "android",
			MpayToken: oldTok, DeviceID: "dev-old", CredState: "expired", LastError: "1306",
			Source: "sms", LoginMethod: "sms", Tags: []string{"主力"},
		},
		{
			Channel: "netease", PlayerID: "p100", UserID: "p100", CopyKey: "p100-2", Name: "副本iOS", Region: "ios",
			MpayToken: oldTok, DeviceID: "dev-old", CredState: "expired", LastError: "1306",
			Source: "sms", LoginMethod: "sms", Tags: []string{"分身"},
		},
	})

	// 模拟原件重新登录拿到新 token + 新 DeviceID + A50Token + SavedPass
	updated := Account{
		Channel: "netease", PlayerID: "p100", UserID: "p100", Name: "主号安卓",
		MpayToken: newTok, DeviceID: "dev-new-dll",
		A50Token: newA50, A50DeviceID: "dev-a50-new",
		SavedUser: "demo@example.com", SavedPass: "enc-pass-1",
		Source: "headless", LoginMethod: "password",
		CredState: "ok", LastError: "", LastCheck: 1700000000,
	}
	if err := saveAccount(updated); err != nil {
		t.Fatalf("saveAccount 失败: %v", err)
	}

	got, err := loadAccounts()
	if err != nil {
		t.Fatalf("loadAccounts 失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应保留原件与副本共 2 行，实际 %d", len(got))
	}
	cp, ok := findAccount(got, "p100-2")
	if !ok {
		t.Fatal("副本 p100-2 丢失")
	}
	if cp.MpayToken != newTok || cp.DeviceID != "dev-new-dll" {
		t.Fatalf("副本未同步新 token/DeviceID: token=%q dev=%q", cp.MpayToken, cp.DeviceID)
	}
	if cp.A50Token != newA50 || cp.A50DeviceID != "dev-a50-new" {
		t.Fatalf("副本未同步 A50 凭证: a50=%q a50dev=%q", cp.A50Token, cp.A50DeviceID)
	}
	if cp.SavedUser != "demo@example.com" || cp.SavedPass != "enc-pass-1" {
		t.Fatalf("副本未同步保存的密码: user=%q pass=%q", cp.SavedUser, cp.SavedPass)
	}
	if cp.CredState != "ok" || cp.LastError != "" || cp.TokenSa != -9 {
		t.Fatalf("副本凭证状态/等级未同步: state=%q err=%q sa=%d", cp.CredState, cp.LastError, cp.TokenSa)
	}
	if cp.Region != "ios" || cp.Name != "副本iOS" || len(cp.Tags) != 1 || cp.Tags[0] != "分身" {
		t.Fatalf("副本独立属性被破坏: region=%q name=%q tags=%v", cp.Region, cp.Name, cp.Tags)
	}
}

// TestLoadAccountsRepairsLegacyMismatchedCopyDeviceID 验证老版本升级后读档自愈：
// 原件与副本持同一 MpayToken 但副本仍残留旧 DeviceID（并因此标 expired），loadAccounts 必须自动修好并回写。
func TestLoadAccountsRepairsLegacyMismatchedCopyDeviceID(t *testing.T) {
	tok := "1-" + b64(t, `{"si":"s","s":"yd_1","g_i":"aecfs5n2y4aaaakd","t":7,"sa":-99}`)
	root := t.TempDir()
	dataDirFn = func() string { return root }
	t.Cleanup(func() { dataDirFn = defaultDataDir })

	broken := []Account{
		{
			Channel: "netease", PlayerID: "p200", UserID: "p200", Name: "主号", Region: "android",
			MpayToken: tok, DeviceID: "dev-ma75-new", A50Token: "a50-t", A50DeviceID: "dev-a50",
			SavedUser: "u", SavedPass: "p", CredState: "ok", LastCheck: 1700000001,
		},
		{
			Channel: "netease", PlayerID: "p200", UserID: "p200", CopyKey: "p200-2", Name: "iOS 副本", Region: "ios",
			MpayToken: tok, DeviceID: "dev-a50-stale", CredState: "expired", LastError: "1306",
		},
	}
	b, _ := json.Marshal(broken)
	if err := os.WriteFile(accountsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := loadAccounts()
	if err != nil {
		t.Fatalf("loadAccounts 失败: %v", err)
	}
	cp, ok := findAccount(got, "p200-2")
	if !ok {
		t.Fatal("副本丢失")
	}
	if cp.DeviceID != "dev-ma75-new" {
		t.Fatalf("副本 DeviceID 未自愈: got=%q", cp.DeviceID)
	}
	if cp.CredState != "ok" || cp.LastError != "" {
		t.Fatalf("副本过期状态未自愈: state=%q err=%q", cp.CredState, cp.LastError)
	}
	if cp.A50Token != "a50-t" || cp.SavedPass != "p" {
		t.Fatalf("副本 A50/密码未自愈: a50=%q pass=%q", cp.A50Token, cp.SavedPass)
	}
	if cp.Region != "ios" {
		t.Fatalf("副本区服被改坏: %q", cp.Region)
	}
}

// TestMatchRefreshTargetAcceptsCopyKey 验证从副本行点「刷新凭证」传入 CopyKey 不会被防串号逻辑误拒。
func TestMatchRefreshTargetAcceptsCopyKey(t *testing.T) {
	setupStore(t, []Account{
		{Channel: "netease", PlayerID: "p300", UserID: "p300", Name: "原件", Region: "android"},
		{Channel: "netease", PlayerID: "p300", UserID: "p300", CopyKey: "p300-2", Name: "副本", Region: "ios"},
	})
	if !matchRefreshTarget("", "p300") {
		t.Fatal("空目标应放行")
	}
	if !matchRefreshTarget("p300", "p300") {
		t.Fatal("原件 ID 应匹配")
	}
	if !matchRefreshTarget("p300-2", "p300") {
		t.Fatal("副本 CopyKey 应匹配同一 PlayerID")
	}
	if matchRefreshTarget("p300-2", "other-user") {
		t.Fatal("不同账号必须拦截")
	}
}

// TestReloadSameAccountPreservesCopyRegionAndRefreshTicketTimeNoOverwrite 验证：
//   - reloadSameAccount 精确回读副本行（保留 CopyKey 与 Region），不会串回原件；
//   - refreshNetEaseTicketTime 只写 LastTicket，绝不用旧内存快照覆写新 token/DeviceID。
func TestReloadSameAccountPreservesCopyRegionAndRefreshTicketTimeNoOverwrite(t *testing.T) {
	setupStore(t, []Account{
		{Channel: "netease", PlayerID: "p400", UserID: "p400", Region: "android", MpayToken: "tok-new", DeviceID: "dev-new"},
		{Channel: "netease", PlayerID: "p400", UserID: "p400", CopyKey: "p400-2", Region: "ios", MpayToken: "tok-new", DeviceID: "dev-new"},
	})

	staleCopy := Account{
		Channel: "netease", PlayerID: "p400", UserID: "p400", CopyKey: "p400-2", Region: "ios",
		MpayToken: "tok-old-expired", DeviceID: "dev-old",
	}
	fresh, ok := reloadSameAccount(staleCopy)
	if !ok {
		t.Fatal("reloadSameAccount 未找到副本")
	}
	if fresh.CopyKey != "p400-2" || fresh.Region != "ios" || fresh.MpayToken != "tok-new" || fresh.DeviceID != "dev-new" {
		t.Fatalf("reloadSameAccount 结果不对: %+v", fresh)
	}

	// 即使传入旧快照，refreshNetEaseTicketTime 也只能改 LastTicket，不能把 tok-old 写回去
	refreshNetEaseTicketTime(staleCopy)
	got, _ := loadAccounts()
	cp, _ := findAccount(got, "p400-2")
	orig, _ := findAccount(got, "p400")
	if cp.MpayToken != "tok-new" || orig.MpayToken != "tok-new" {
		t.Fatalf("refreshNetEaseTicketTime 误把旧 token 覆盖回磁盘: orig=%q copy=%q", orig.MpayToken, cp.MpayToken)
	}
	if cp.LastTicket <= 0 {
		t.Fatal("LastTicket 未更新")
	}
}

// TestReloginKeyAndClearSavedPasswordForCopies 验证原件与副本共享重登节流锁，且清密码同时清理副本。
func TestReloginKeyAndClearSavedPasswordForCopies(t *testing.T) {
	orig := Account{Channel: "netease", PlayerID: "p500", UserID: "p500", SavedUser: "u", SavedPass: "enc"}
	cp := Account{Channel: "netease", PlayerID: "p500", UserID: "p500", CopyKey: "p500-2", SavedUser: "u", SavedPass: "enc"}

	if reloginKey(orig) != reloginKey(cp) {
		t.Fatalf("原件与副本应共用同一个重登节流键: %q != %q", reloginKey(orig), reloginKey(cp))
	}
	key := reloginKey(orig)
	resetReloginThrottle(key)
	t.Cleanup(func() { resetReloginThrottle(key) })
	if !allowRelogin(reloginKey(orig)) {
		t.Fatal("首次重登应放行")
	}
	if allowRelogin(reloginKey(cp)) {
		t.Fatal("同账号副本在冷却期内应被节流拦下，避免并发顶号")
	}

	setupStore(t, []Account{orig, cp})
	if err := clearSavedPassword("p500"); err != nil {
		t.Fatalf("clearSavedPassword 失败: %v", err)
	}
	got, _ := loadAccounts()
	for _, a := range got {
		if hasSavedPassword(a) {
			t.Fatalf("账号 %s 的失效密码未一并清理", accountKey(a))
		}
	}
}
