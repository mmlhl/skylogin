package app

import (
	"sync"
	"testing"

	"skylogin/internal/mpay"
	"skylogin/internal/profile"
)

// TestEnsureHostedMintDeviceIDAvoidsCollision 验证渠道签发获取托管设备号时：
//   - 账号设备号与默认 A50DeviceID 不同时，直接复用 A50DeviceID；
//   - 账号设备号恰好等于 A50DeviceID（历史短信账号）时，自动切到独立备用设备 A50AltDeviceID，
//     绝不返回与 confirm_login 相同的设备号（否则会触发服务端 1311 临时失效）。
func TestEnsureHostedMintDeviceIDAvoidsCollision(t *testing.T) {
	dir := t.TempDir()
	oldFn := dataDirFn
	dataDirFn = func() string { return dir }
	t.Cleanup(func() { dataDirFn = oldFn })

	cfg := Config{
		MpayDeviceID:   "dev-ma75-001",
		A50DeviceID:    "dev-a50-primary",
		A50AltDeviceID: "dev-a50-alt",
	}
	if err := saveConfig(cfg); err != nil {
		t.Fatalf("保存测试配置失败: %v", err)
	}

	got, err := ensureHostedMintDeviceID("dev-ma75-001")
	if err != nil {
		t.Fatalf("无冲突场景失败: %v", err)
	}
	if got != "dev-a50-primary" {
		t.Fatalf("无冲突时应复用主 a50 设备，实际 %q", got)
	}

	gotAlt, err := ensureHostedMintDeviceID("dev-a50-primary")
	if err != nil {
		t.Fatalf("同设备冲突场景失败: %v", err)
	}
	if gotAlt != "dev-a50-alt" {
		t.Fatalf("与主 a50 设备冲突时应切到备用设备，实际 %q", gotAlt)
	}
	if gotAlt == "dev-a50-primary" {
		t.Fatal("严禁返回与账号设备相同的设备号")
	}
}

// TestSMSDeviceIDMatchesContext 验证短信登录的设备号与上下文一致：
//   - 默认游戏上下文（ma75）使用 MpayDeviceID，避免与托管签票的 A50DeviceID 撞车；
//   - 显式切到 a50 上下文时才使用 A50DeviceID。
func TestSMSDeviceIDMatchesContext(t *testing.T) {
	dir := t.TempDir()
	oldFn := dataDirFn
	oldID, oldErr := deviceID, deviceErr
	dataDirFn = func() string { return dir }
	deviceOnce = sync.Once{}
	deviceID, deviceErr = "", nil
	t.Cleanup(func() {
		dataDirFn = oldFn
		deviceOnce = sync.Once{}
		deviceID, deviceErr = oldID, oldErr
	})

	cfg := Config{
		MpayDeviceID: "dev-ma75-sms",
		A50DeviceID:  "dev-a50-host",
	}
	if err := saveConfig(cfg); err != nil {
		t.Fatalf("保存测试配置失败: %v", err)
	}

	cGame := mpay.New()
	cGame.SMSGameID = profile.LongGameID
	gotGame, err := smsDeviceID(cGame)
	if err != nil {
		t.Fatalf("ma75 短信设备号获取失败: %v", err)
	}
	if gotGame != "dev-ma75-sms" {
		t.Fatalf("ma75 短信登录应使用 MpayDeviceID，实际 %q", gotGame)
	}

	cA50 := mpay.New()
	gotA50, err := smsDeviceID(cA50)
	if err != nil {
		t.Fatalf("a50 短信设备号获取失败: %v", err)
	}
	if gotA50 != "dev-a50-host" {
		t.Fatalf("a50 短信登录应使用 A50DeviceID，实际 %q", gotA50)
	}
}
