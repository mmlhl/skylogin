package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"skylogin/internal/channel"
	"skylogin/internal/vivosdk"
)

// TestVivoSMSPreservesSavedUserAndDeviceKey 验证短信登录落库后保留 SavedUser（但不存密码），
// 使登录与后续续期/换票始终命中同一台设备。
func TestVivoSMSPreservesSavedUserAndDeviceKey(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	cred := channel.Cred{
		UID:      "sub-sms-001",
		Secret:   "_STV_OPEN_TOKEN",
		Nickname: "199****0000 · 默认账号",
		Method:   channel.KindSMS,
		Extra: map[string]string{
			"masterOpenId": "master-sms-001",
			"vivoToken":    "vt-sms-001",
			"savedUser":    "19900000000",
			"masterLabel":  "199****0000",
		},
	}

	acc := Account{
		Name:         cred.Nickname,
		NickName:     cred.Nickname,
		Username:     cred.Extra["masterLabel"],
		Channel:      channel.KeyVivo,
		UserID:       cred.UID,
		PlayerID:     cred.UID,
		MasterOpenID: cred.Extra["masterOpenId"],
		GameAuthSign: cred.Secret,
		SavedUser:    cred.Extra["savedUser"],
		Source:       "vivoprotocol",
		LoginMethod:  "sms",
		CredState:    "ok",
	}
	if err := saveChannelAccount(acc); err != nil {
		t.Fatalf("saveChannelAccount: %v", err)
	}
	if err := saveVivoMasterToken(acc.PlayerID, cred.Extra["masterOpenId"], cred.Extra["vivoToken"]); err != nil {
		t.Fatalf("saveVivoMasterToken: %v", err)
	}
	list, err := loadAccounts()
	if err != nil {
		t.Fatalf("loadAccounts: %v", err)
	}
	loaded, ok := findAccount(list, acc.PlayerID)
	if !ok {
		t.Fatalf("missing saved SMS vivo account")
	}
	if hasSavedPassword(loaded) {
		t.Fatal("短信登录账号不应被判定为已保存密码")
	}
	if got := vivoDeviceKey(loaded); got != "19900000000" {
		t.Fatalf("短信登录账号 vivoDeviceKey 应为手机号，实际 %q", got)
	}
}

// TestVivoMasterAndOpenTokenTimestampsDecoupledFromLastCheck 验证：
// 1) 4 小时后台体检更新 LastCheck 后，不会饿死 12 小时 exchange.do 续期；
// 2) LastCheck 刚被体检刷新为 now，也不会误判 45 分钟前的旧 openToken 仍在有效期内。
func TestVivoMasterAndOpenTokenTimestampsDecoupledFromLastCheck(t *testing.T) {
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
			VivoToken: "vt-renewed-12h",
		}, nil
	}
	useCalls := 0
	vivoUseSubAccountFn = func(_ context.Context, _, _, vivoToken, subOpenID string) (string, error) {
		useCalls++
		return "openToken-fresh-" + subOpenID, nil
	}

	now := time.Now()
	acc := Account{
		Name:              "测试vivo短信",
		Channel:           channel.KeyVivo,
		UserID:            "sub-ts-1",
		PlayerID:          "sub-ts-1",
		MasterOpenID:      "master-ts-1",
		SavedUser:         "19900000000",
		GameAuthSign:      "old-open-token",
		CredState:         "ok",
		LoginMethod:       "sms",
		LastCheck:         now.Add(-1 * time.Hour).Unix(),  // 1 小时前刚体检过（< 12h，但 > 10m 冷却）
		VivoMasterCheckAt: now.Add(-13 * time.Hour).Unix(), // 主会话已超过 12h
		VivoOpenTokenAt:   now.Add(-2 * time.Hour).Unix(),  // openToken 已超过 45m
	}
	if err := saveAccount(acc); err != nil {
		t.Fatalf("saveAccount: %v", err)
	}
	if err := saveVivoMasterToken("sub-ts-1", "master-ts-1", "vt-old"); err != nil {
		t.Fatalf("saveVivoMasterToken: %v", err)
	}

	// 1. 后台体检应触发 exchange.do（不被 LastCheck=-1h 饿死）
	checkAllCredentials()
	if exCalls != 1 {
		t.Fatalf("expected exchange.do called 1 time despite recent LastCheck, got %d", exCalls)
	}

	list, _ := loadAccounts()
	afterCheck, _ := findAccount(list, "sub-ts-1")
	if afterCheck.VivoMasterCheckAt < now.Unix()-5 {
		t.Fatalf("expected VivoMasterCheckAt updated after exchange.do, got %d", afterCheck.VivoMasterCheckAt)
	}

	// 2. 刚刚 checkAllCredentials() 把 LastCheck 刷成了 now，但 VivoOpenTokenAt 仍是 2 小时前：
	// ensureVivoProtocolCredential(..., false) 必须触发 useSubAccount 换新 openToken。
	if err := ensureVivoProtocolCredential(&afterCheck, false); err != nil {
		t.Fatalf("ensureVivoProtocolCredential: %v", err)
	}
	if useCalls != 1 {
		t.Fatalf("expected useSubAccount called once because VivoOpenTokenAt > 45m, got %d", useCalls)
	}
	if afterCheck.GameAuthSign != "openToken-fresh-sub-ts-1" {
		t.Fatalf("unexpected GameAuthSign: %q", afterCheck.GameAuthSign)
	}
}

// TestVivoCookieCredentialLifecycle 验证持久化 VivoCookies 的纯 HTTP 换票、后台验活、
// 自动回写更新后的 Set-Cookie 以及 ReloginAccount 一键刷新。
func TestVivoCookieCredentialLifecycle(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	origRefresh := vivoCookieRefreshFn
	origCheck := vivoCookieCheckFn
	defer func() {
		vivoCookieRefreshFn = origRefresh
		vivoCookieCheckFn = origCheck
	}()

	refreshCalls := 0
	vivoCookieRefreshFn = func(_ context.Context, store *channel.VivoCookieStore, subOpenID string) (string, *channel.VivoCookieStore, bool, error) {
		refreshCalls++
		updated := &channel.VivoCookieStore{
			Cookies: map[string]string{
				"vivo_account_cookie_iqoo_vivotoken": "rotated-cookie-vt",
			},
		}
		return "fresh-cookie-opentoken-" + subOpenID, updated, true, nil
	}
	checkCalls := 0
	vivoCookieCheckFn = func(_ context.Context, store *channel.VivoCookieStore) (*channel.VivoCookieStore, bool, error) {
		checkCalls++
		if store.Cookies["vivo_account_cookie_iqoo_vivotoken"] != "rotated-cookie-vt" {
			t.Fatalf("expected persisted rotated cookie, got %+v", store.Cookies)
		}
		return store, false, nil
	}

	initRaw, _ := channel.MarshalVivoCookieStore(&channel.VivoCookieStore{
		Cookies: map[string]string{"vivo_account_cookie_iqoo_vivotoken": "init-cookie-vt"},
	})
	encCookies, err := protectSecret(initRaw)
	if err != nil {
		t.Fatalf("protectSecret: %v", err)
	}

	acc := Account{
		Name:            "idv迁移vivo",
		Channel:         channel.KeyVivo,
		UserID:          "sub-cookie-1",
		PlayerID:        "sub-cookie-1",
		GameAuthSign:    "old-1h-token",
		VivoCookies:     encCookies,
		Source:          "idv2sky",
		LoginMethod:     "web",
		CredState:       "ok",
		LastCheck:       time.Now().Add(-2 * time.Hour).Unix(),
		VivoOpenTokenAt: time.Now().Add(-2 * time.Hour).Unix(),
	}
	if err := saveAccount(acc); err != nil {
		t.Fatalf("saveAccount: %v", err)
	}

	// 1. 启动前续期（走 refreshVivoAnyCredential / ensureVivoCookieCredential）
	list, _ := loadAccounts()
	loaded, _ := findAccount(list, "sub-cookie-1")
	if err := refreshVivoAnyCredential(&loaded); err != nil {
		t.Fatalf("refreshVivoAnyCredential: %v", err)
	}
	if refreshCalls != 1 || loaded.GameAuthSign != "fresh-cookie-opentoken-sub-cookie-1" {
		t.Fatalf("unexpected refresh result: calls=%d sign=%q", refreshCalls, loaded.GameAuthSign)
	}

	// 2. 后台体检（过期冷却后检查 checkVivoCookieAccount 是否读到更新后的 Cookie）
	loaded.LastCheck = time.Now().Add(-2 * time.Hour).Unix()
	_ = saveAccountKeepCurrent(loaded)
	checkAllCredentials()
	if checkCalls != 1 {
		t.Fatalf("expected checkVivoCookieAccount called once, got %d", checkCalls)
	}

	// 3. ReloginAccount 一键刷新
	res, err := ReloginAccount("sub-cookie-1")
	if err != nil {
		t.Fatalf("ReloginAccount: %v", err)
	}
	if res["name"] == "" || refreshCalls != 2 {
		t.Fatalf("unexpected ReloginAccount result: res=%+v refreshCalls=%d", res, refreshCalls)
	}
}

// TestAdoptVivoProfileOverwritesExistingDir 验证目标目录已存在时 adoptVivoProfile 仍能覆盖归档。
func TestAdoptVivoProfileOverwritesExistingDir(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	src := filepath.Join(webLoginRoot(), "vivo", "add")
	dst := filepath.Join(webLoginRoot(), "vivo", "sub-overwrite-1")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir dst: %v", err)
	}
	_ = os.WriteFile(filepath.Join(src, "marker.txt"), []byte("new"), 0o600)
	_ = os.WriteFile(filepath.Join(dst, "marker.txt"), []byte("old"), 0o600)

	adoptVivoProfile(src, "sub-overwrite-1")

	got, err := os.ReadFile(filepath.Join(dst, "marker.txt"))
	if err != nil || string(got) != "new" {
		t.Fatalf("expected dst overwritten with new marker, got %q err=%v", string(got), err)
	}
}

// TestVivoCookieTransientErrorDoesNotExpireAndProtocolFallback 验证：
// 1) Cookie 遇到 ErrVivoCookieTemporary 时不标 expired；
// 2) 同时存在失效的协议主会话与有效 VivoCookies 时，ensureVivoAccountCredential 自动回退到 Cookie 换票成功。
func TestVivoCookieTransientErrorDoesNotExpireAndProtocolFallback(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()
	resetVivoMasterCache("")
	defer resetVivoMasterCache("")

	origEx := vivoExchangeFn
	origRefresh := vivoCookieRefreshFn
	defer func() {
		vivoExchangeFn = origEx
		vivoCookieRefreshFn = origRefresh
	}()

	initRaw, _ := channel.MarshalVivoCookieStore(&channel.VivoCookieStore{
		Cookies: map[string]string{"vivo_account_cookie_iqoo_vivotoken": "init-vt"},
	})
	encCookies, err := protectSecret(initRaw)
	if err != nil {
		t.Fatalf("protectSecret: %v", err)
	}

	acc := Account{
		Name:              "双凭证vivo",
		Channel:           channel.KeyVivo,
		UserID:            "sub-fb-1",
		PlayerID:          "sub-fb-1",
		MasterOpenID:      "master-fb-1",
		GameAuthSign:      "old-open-token",
		VivoCookies:       encCookies,
		CredState:         "ok",
		LastCheck:         time.Now().Add(-2 * time.Hour).Unix(),
		VivoMasterCheckAt: time.Now().Add(-15 * time.Hour).Unix(),
		VivoOpenTokenAt:   time.Now().Add(-2 * time.Hour).Unix(),
	}
	if err := saveAccount(acc); err != nil {
		t.Fatalf("saveAccount: %v", err)
	}
	if err := saveVivoMasterToken("sub-fb-1", "master-fb-1", "expired-vt"); err != nil {
		t.Fatalf("saveVivoMasterToken: %v", err)
	}
	list, _ := loadAccounts()
	loaded, _ := findAccount(list, "sub-fb-1")

	// 1. 瞬时异常不应把账号标成 expired
	vivoExchangeFn = func(_ context.Context, _, _, _ string) (*vivosdk.Session, error) {
		return nil, vivosdk.ErrTokenExpired
	}
	vivoCookieRefreshFn = func(_ context.Context, _ *channel.VivoCookieStore, _ string) (string, *channel.VivoCookieStore, bool, error) {
		return "", nil, false, channel.ErrVivoCookieTemporary
	}
	if err := ensureVivoCookieCredential(&loaded, true); err != nil {
		t.Fatalf("transient error should not fail ensureVivoCookieCredential, got %v", err)
	}
	list, _ = loadAccounts()
	afterTemp, _ := findAccount(list, "sub-fb-1")
	if afterTemp.CredState == "expired" {
		t.Fatalf("transient error must not mark account expired")
	}

	// 2. 协议主会话 441 失效时，ensureVivoAccountCredential 自动回退到持久化 Cookie 换票成功
	vivoCookieRefreshFn = func(_ context.Context, _ *channel.VivoCookieStore, subOpenID string) (string, *channel.VivoCookieStore, bool, error) {
		return "fallback-cookie-token-" + subOpenID, nil, false, nil
	}
	if err := ensureVivoAccountCredential(&loaded, true); err != nil {
		t.Fatalf("expected fallback to cookie refresh succeed, got %v", err)
	}
	if loaded.GameAuthSign != "fallback-cookie-token-sub-fb-1" || loaded.CredState != "ok" {
		t.Fatalf("unexpected fallback result: sign=%q state=%q", loaded.GameAuthSign, loaded.CredState)
	}
}
