package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"skylogin/internal/channel"
	"skylogin/internal/device"
	"skylogin/internal/m4399sdk"
	"skylogin/internal/netsec"
	"skylogin/internal/vivosdk"
)

// TestUCMultiSubAccountsNoCollision 验证同一手机号下两个九游小号并存时不撞 UserID="0"，
// 且 buildSauth 依然给网易发 sdkuid="0"，密码失效时同时清理同手机号下全部小号密码。
func TestUCMultiSubAccountsNoCollision(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	accA := Account{
		Name:         "九游大号",
		Username:     "138****8000",
		Channel:      channel.KeyUC,
		UserID:       "uc-sub-A",
		PlayerID:     "uc-sub-A",
		GameAuthSign: "sid-A",
		RefreshToken: "rt-A",
		CredState:    "ok",
	}
	accB := Account{
		Name:         "九游小号",
		Username:     "138****8000",
		Channel:      channel.KeyUC,
		UserID:       "uc-sub-B",
		PlayerID:     "uc-sub-B",
		GameAuthSign: "sid-B",
		RefreshToken: "rt-B",
		CredState:    "ok",
	}
	if err := saveAccount(accA); err != nil {
		t.Fatalf("save A: %v", err)
	}
	if err := saveAccount(accB); err != nil {
		t.Fatalf("save B: %v", err)
	}
	if err := saveAccountPassword("uc-sub-A", "13800138000", "pass123"); err != nil {
		t.Fatalf("save pw A: %v", err)
	}
	if err := saveAccountPassword("uc-sub-B", "13800138000", "pass123"); err != nil {
		t.Fatalf("save pw B: %v", err)
	}

	// 1. 标记 A 过期不能影响 B
	setAccountCredState("uc-sub-A", "expired", "test")
	list, _ := loadAccounts()
	aAfter, _ := findAccount(list, "uc-sub-A")
	bAfter, _ := findAccount(list, "uc-sub-B")
	if aAfter.CredState != "expired" || bAfter.CredState != "ok" {
		t.Fatalf("expected A=expired B=ok, got A=%q B=%q", aAfter.CredState, bAfter.CredState)
	}

	// 2. buildSauth 必须仍向网易传 sdkuid="0"
	dev := &device.ClientProfile{Udid: "u1"}
	parts, err := buildSauth(bAfter, dev)
	if err != nil {
		t.Fatalf("buildSauth: %v", err)
	}
	if parts.UID != "0" {
		t.Fatalf("expected UC SAUTH UID=\"0\", got %q", parts.UID)
	}

	// 3. clearPasswordIfMatches 必须一次清理同手机号下的全部小号密码
	clearPasswordIfMatches("13800138000", "pass123")
	list, _ = loadAccounts()
	aAfter, _ = findAccount(list, "uc-sub-A")
	bAfter, _ = findAccount(list, "uc-sub-B")
	if hasSavedPassword(aAfter) || hasSavedPassword(bAfter) {
		t.Fatalf("expected both sub-accounts' passwords cleared, got A=%v B=%v", hasSavedPassword(aAfter), hasSavedPassword(bAfter))
	}
}

// TestVivoMasterDeduplicatedCredCheckAndSubAccountRefresh 验证同 MasterOpenID 的两个 vivo 小号：
// 1) 一轮后台体检只调用 1 次 exchange.do，并把新 vivotoken 同步到全部小号；
// 2) 启动前换票各自独立调用 useSubAccount，且复用主会话缓存不再重复调 exchange.do。
func TestVivoMasterDeduplicatedCredCheckAndSubAccountRefresh(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()
	resetVivoMasterCache("")
	defer resetVivoMasterCache("")

	origEx := vivoExchangeFn
	origUse := vivoUseSubAccountFn
	defer func() {
		vivoExchangeFn = origEx
		vivoUseSubAccountFn = origUse
	}()

	exCalls := 0
	vivoExchangeFn = func(_ context.Context, _, masterOpenID, _ string) (*vivosdk.Session, error) {
		exCalls++
		return &vivosdk.Session{
			OpenID:    masterOpenID,
			VivoToken: "fresh-vivo-master-token",
		}, nil
	}
	useCalls := map[string]int{}
	vivoUseSubAccountFn = func(_ context.Context, _, _, vivoToken, subOpenID string) (string, error) {
		if vivoToken != "fresh-vivo-master-token" {
			t.Fatalf("expected synced master token, got %q", vivoToken)
		}
		useCalls[subOpenID]++
		return "openToken-" + subOpenID, nil
	}

	oldTime := time.Now().Add(-24 * time.Hour).Unix()
	for _, subID := range []string{"sub-vivo-1", "sub-vivo-2"} {
		acc := Account{
			Name:         "vivo " + subID,
			Channel:      channel.KeyVivo,
			UserID:       subID,
			PlayerID:     subID,
			MasterOpenID: "master-open-1",
			GameAuthSign: "stale-open-token",
			CredState:    "ok",
			LastCheck:    oldTime,
		}
		if err := saveAccount(acc); err != nil {
			t.Fatalf("save %s: %v", subID, err)
		}
		if err := saveVivoMasterToken(subID, "master-open-1", "old-master-token"); err != nil {
			t.Fatalf("saveVivoMasterToken %s: %v", subID, err)
		}
	}

	checkAllCredentials()

	if exCalls != 1 {
		t.Fatalf("expected exchange.do called ONCE for 2 sibling vivo sub-accounts, got %d", exCalls)
	}

	// 验证两个小号均同步到了新的 vivotoken
	list, _ := loadAccounts()
	for _, subID := range []string{"sub-vivo-1", "sub-vivo-2"} {
		a, ok := findAccount(list, subID)
		if !ok {
			t.Fatalf("missing %s", subID)
		}
		vt, err := vivoMasterToken(a)
		if err != nil || vt != "fresh-vivo-master-token" {
			t.Fatalf("%s expected synced master token, got %q err=%v", subID, vt, err)
		}
		// 启动前强制换子账号 openToken：各自独立调用 useSubAccount，且不再重复调 exchange.do
		if err := ensureVivoProtocolCredential(&a, true); err != nil {
			t.Fatalf("ensureVivoProtocolCredential %s: %v", subID, err)
		}
		if a.GameAuthSign != "openToken-"+subID {
			t.Fatalf("expected new openToken for %s, got %q", subID, a.GameAuthSign)
		}
	}
	if exCalls != 1 {
		t.Fatalf("expected exchange.do still 1 under dedupe window, got %d", exCalls)
	}
	if useCalls["sub-vivo-1"] != 1 || useCalls["sub-vivo-2"] != 1 {
		t.Fatalf("expected each sub-account refreshed once, got %v", useCalls)
	}
}

// TestVivoSilentReloginNeverAutoSendsSMS 验证主会话 441 过期且服务端要求短信验证时，
// 静默重登直接返回需手动验证错误，绝不会自动发送验证码。
func TestVivoSilentReloginNeverAutoSendsSMS(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()
	resetVivoMasterCache("")
	defer resetVivoMasterCache("")

	origEx := vivoExchangeFn
	origRelogin := vivoSilentReloginFn
	defer func() {
		vivoExchangeFn = origEx
		vivoSilentReloginFn = origRelogin
	}()

	vivoExchangeFn = func(_ context.Context, _, _, _ string) (*vivosdk.Session, error) {
		return nil, vivosdk.ErrTokenExpired
	}
	vivoSilentReloginFn = func(_ context.Context, _, _ string) (*vivosdk.Session, error) {
		return nil, vivosdk.ErrNeedVerify
	}

	acc := Account{
		Name:         "vivo_need_sms",
		Channel:      channel.KeyVivo,
		UserID:       "sub-sms-1",
		PlayerID:     "sub-sms-1",
		MasterOpenID: "master-sms-1",
		CredState:    "ok",
		LastCheck:    time.Now().Add(-24 * time.Hour).Unix(),
	}
	_ = saveAccount(acc)
	_ = saveAccountPassword("sub-sms-1", "13800138000", "pwd123")
	_ = saveVivoMasterToken("sub-sms-1", "master-sms-1", "expired-vt")

	list, _ := loadAccounts()
	loaded, _ := findAccount(list, "sub-sms-1")
	resetReloginThrottle("vivo-master:master-sms-1")
	defer resetReloginThrottle("vivo-master:master-sms-1")

	_, err := ensureVivoMasterToken(&loaded, true)
	if err == nil {
		t.Fatal("expected error when vivo requires manual SMS verification")
	}
	if errors.Is(err, vivosdk.ErrTokenExpired) {
		t.Fatalf("expected friendly manual-SMS prompt error, got raw %v", err)
	}
}

// TestM4399AutoReloginAndSubAccountFlow 验证 4399 纯协议自动重登与 vivo 小号列表/切换。
func TestM4399AutoReloginAndSubAccountFlow(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	orig4399 := m4399ReloginFn
	defer func() { m4399ReloginFn = orig4399 }()

	m4399ReloginFn = func(_ context.Context, _ channel.M4399Device, user, pass string) (*m4399sdk.Session, error) {
		if user != "u4399" || pass != "p4399" {
			t.Fatalf("unexpected creds: %q %q", user, pass)
		}
		return &m4399sdk.Session{
			UID:          "90001",
			State:        "new-state-4399",
			AccessToken:  "new-atk-4399",
			RefreshToken: "new-rt-4399",
			Nick:         "玩家4399",
		}, nil
	}

	acc := Account{
		Name:         "4399号",
		Channel:      channel.KeyM4399,
		UserID:       "90001",
		PlayerID:     "90001",
		GameAuthSign: "old-state",
		AccessToken:  "old-atk",
	}
	if err := saveAccount(acc); err != nil {
		t.Fatalf("save 4399: %v", err)
	}
	if err := saveAccountPassword("90001", "u4399", "p4399"); err != nil {
		t.Fatalf("save pw 4399: %v", err)
	}
	resetReloginThrottle("90001")
	defer resetReloginThrottle("90001")

	if _, err := ReloginAccount("90001"); err != nil {
		t.Fatalf("ReloginAccount 4399: %v", err)
	}
	list, _ := loadAccounts()
	after, _ := findAccount(list, "90001")
	if after.GameAuthSign != "new-state-4399" || after.AccessToken != "new-atk-4399" || after.RefreshToken != "new-rt-4399" {
		t.Fatalf("4399 relogin did not persist new tokens: %+v", after)
	}
}

type staticTicketSource string

func (s staticTicketSource) Login(map[string]string) (string, map[string]any, error) {
	return string(s), nil, nil
}

// TestVivoMintTicketDoesNotTriggerNetEaseAutoRelogin 验证带保存密码的 vivo 协议号在签票失败时：
// 1. 绝不会误触发官服 autoRelogin（也不能误消掉冷却次数）；
// 2. mintNonNetEaseTicket 在 buildPayload 报非网络错时走协议续期而不是旧版 Cookie 窗。
func TestVivoMintTicketDoesNotTriggerNetEaseAutoRelogin(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()
	resetVivoMasterCache("")
	defer resetVivoMasterCache("")

	oldBuild := buildPayloadFn
	oldTicket := newTicketSource
	oldEx := vivoExchangeFn
	oldUse := vivoUseSubAccountFn
	defer func() {
		buildPayloadFn = oldBuild
		newTicketSource = oldTicket
		vivoExchangeFn = oldEx
		vivoUseSubAccountFn = oldUse
	}()

	acc := Account{
		Name:         "测试vivo/默认账号",
		Username:     "138****8000",
		Channel:      channel.KeyVivo,
		UserID:       "vivo-sub-9",
		PlayerID:     "vivo-sub-9",
		MasterOpenID: "master-vivo-9",
		GameAuthSign: "old-open-token",
		CredState:    "ok",
	}
	if err := saveAccount(acc); err != nil {
		t.Fatalf("saveAccount: %v", err)
	}
	if err := saveAccountPassword("vivo-sub-9", "13800138000", "pwd123"); err != nil {
		t.Fatalf("saveAccountPassword: %v", err)
	}
	if err := saveVivoMasterToken("vivo-sub-9", "master-vivo-9", "vt-valid-9"); err != nil {
		t.Fatalf("saveVivoMasterToken: %v", err)
	}
	list, _ := loadAccounts()
	loaded, _ := findAccount(list, "vivo-sub-9")
	resetReloginThrottle(accountKey(loaded))
	defer resetReloginThrottle(accountKey(loaded))

	buildCalls := 0
	buildPayloadFn = func(a Account, dev *device.ClientProfile) (*netsec.LoginPayload, map[string]any, error) {
		buildCalls++
		return nil, nil, errors.New("模拟非网络鉴权失败")
	}

	if _, _, err := mintTicket(loaded, &device.ClientProfile{}); err == nil {
		t.Fatal("预期 mintTicket 返回错误")
	}
	if buildCalls != 1 {
		t.Fatalf("vivo 账号签票失败不应触发官服 autoRelogin 导致二次重试，buildCalls=%d", buildCalls)
	}
	// 如果之前误进了 autoRelogin 分支，allowRelogin 会消耗冷却窗口导致这里返回 false
	if !allowRelogin(accountKey(loaded)) {
		t.Fatal("vivo 账号签票失败误消耗了官服 autoRelogin 冷却窗口")
	}

	// 验证 mintNonNetEaseTicket 会走协议续期（vivoExchangeFn + vivoUseSubAccountFn）拿到新 openToken 后重试成功
	subRefreshed := false
	vivoExchangeFn = func(_ context.Context, _, masterOpenID, _ string) (*vivosdk.Session, error) {
		return &vivosdk.Session{OpenID: masterOpenID, VivoToken: "vt-fresh-9"}, nil
	}
	vivoUseSubAccountFn = func(_ context.Context, _, _, _, subOpenID string) (string, error) {
		subRefreshed = true
		return "fresh-open-token", nil
	}
	buildPayloadFn = func(a Account, dev *device.ClientProfile) (*netsec.LoginPayload, map[string]any, error) {
		if a.GameAuthSign != "fresh-open-token" {
			return nil, nil, errors.New("openToken 已过期")
		}
		return &netsec.LoginPayload{Body: map[string]string{"ok": "1"}}, nil, nil
	}
	newTicketSource = func() ticketSource { return staticTicketSource("AAAA-VIVO-OK") }

	tkt, _, err := mintNonNetEaseTicket(loaded, &device.ClientProfile{})
	if err != nil || tkt != "AAAA-VIVO-OK" {
		t.Fatalf("预期 mintNonNetEaseTicket 通过 vivo 协议续期后签票成功，实际 tkt=%q err=%v", tkt, err)
	}
	if !subRefreshed {
		t.Fatal("预期调用纯协议 vivoUseSubAccountFn 续期，而非旧版 WebView2 Cookie 窗")
	}
}
