package device

// 统一设备仓库单元测试：覆盖旧文件无损迁移（明文与 DPAPI 加密）、
// 备份归档防覆盖、幂等性、各渠道 LoadOrCreate 与设备摘要展示。

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"skylogin/internal/phone"
	"skylogin/internal/secretfile"
)

// makeTestPhone 构造一条合法的测试真机档案。
func makeTestPhone(model, vendor, androidID string) phone.Device {
	return phone.Device{
		Model:       model,
		Vendor:      vendor,
		OSRelease:   "14",
		APILevel:    34,
		ScreenLong:  2800,
		ScreenShort: 1260,
		AndroidID:   androidID,
		InstallUUID: "11111111-2222-4333-8444-555555555555",
		OAID:        strings.Repeat("A", 64),
		InstalledAt: 1700000000000,
	}
}

func writeTestPlainJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeTestEncryptedJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := secretfile.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateLegacyAllFivePlainAndEncrypted(t *testing.T) {
	for _, tc := range []struct {
		name      string
		encrypted bool
	}{
		{name: "plaintext", encrypted: false},
		{name: "dpapi", encrypted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()

			wantClient := ClientProfile{
				DeviceModel: "M2102K1AC",
				OSName:      "android",
				OSVer:       "12",
				Udid:        "deadbeef12345678",
				AppVer:      "157",
				Imei:        "123456789012345",
				CountryCode: "CN",
			}
			wantHuawei := AndroidProfile{
				DeviceID:       strings.Repeat("a", 32),
				DeviceUUID:     "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
				Brand:          "HUAWEI",
				RomVersion:     "V417IR release-keys",
				AndroidVersion: "14",
				Manufacturer:   "HUAWEI",
				PhoneType:      "ALN-AL00",
				DeviceIDType:   4,
			}
			wantAndroid := AndroidProfile{
				DeviceID:       strings.Repeat("b", 32),
				DeviceUUID:     "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff",
				Brand:          "HONOR",
				RomVersion:     "V417IR release-keys",
				AndroidVersion: "13",
				Manufacturer:   "HONOR",
				PhoneType:      "BVL-N49",
				DeviceIDType:   4,
			}
			wantM4399 := NewM4399Profile()
			validUCPhone := makeTestPhone("PJZ110", "OnePlus", "0123456789abcdef")
			validVivoPhone := makeTestPhone("V2324A", "vivo", "fedcba9876543210")
			invalidPhone := phone.Device{Model: "OLD", Vendor: "Test", AndroidID: "short"}

			phonesMap := map[string]phone.Device{
				"uc/user-alpha":   validUCPhone,
				"vivo/user-beta":  validVivoPhone,
				"uc/invalid-item": invalidPhone,
			}

			writeFn := writeTestPlainJSON
			if tc.encrypted {
				writeFn = writeTestEncryptedJSON
			}
			writeFn(t, filepath.Join(dir, legacyClientFile), wantClient)
			writeFn(t, filepath.Join(dir, legacyHuaweiFile), wantHuawei)
			writeFn(t, filepath.Join(dir, legacyAndroidFile), wantAndroid)
			writeFn(t, filepath.Join(dir, legacyM4399File), wantM4399)
			writeFn(t, filepath.Join(dir, legacyPhoneFile), phonesMap)

			b, err := MigrateLegacy(dir)
			if err != nil {
				t.Fatalf("MigrateLegacy 失败: %v", err)
			}
			if b.Version != 1 {
				t.Fatalf("期望 Version=1, 实际=%d", b.Version)
			}
			if b.Client == nil || b.Client.Udid != wantClient.Udid {
				t.Fatalf("Client 迁移异常: %+v", b.Client)
			}
			if b.Huawei == nil || b.Huawei.DeviceUUID != wantHuawei.DeviceUUID {
				t.Fatalf("Huawei 迁移异常: %+v", b.Huawei)
			}
			if b.Android == nil || b.Android.DeviceUUID != wantAndroid.DeviceUUID {
				t.Fatalf("Android 迁移异常: %+v", b.Android)
			}
			if b.M4399 == nil || b.M4399.Udid != wantM4399.Udid {
				t.Fatalf("M4399 迁移异常: %+v", b.M4399)
			}
			if len(b.Phones) != 2 {
				t.Fatalf("期望仅迁移 2 条合法真机档案，实际 %d: %+v", len(b.Phones), b.Phones)
			}
			if b.Phones["uc/user-alpha"].AndroidID != validUCPhone.AndroidID {
				t.Fatalf("uc 真机迁移不匹配: %+v", b.Phones["uc/user-alpha"])
			}
			if b.Phones["vivo/user-beta"].AndroidID != validVivoPhone.AndroidID {
				t.Fatalf("vivo 真机迁移不匹配: %+v", b.Phones["vivo/user-beta"])
			}

			// devices.json 必须以 DPAPI 加密格式存在
			bundlePath := filepath.Join(dir, BundleFileName)
			if !secretfile.IsEncrypted(bundlePath) {
				t.Fatalf("devices.json 应为 DPAPI 加密格式")
			}

			// 原目录的 5 个旧文件应已清理并归档至 legacy_devices_backup/
			for _, name := range []string{legacyClientFile, legacyHuaweiFile, legacyAndroidFile, legacyM4399File, legacyPhoneFile} {
				if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Fatalf("旧文件 %s 迁移后应从数据目录移走", name)
				}
				if _, err := os.Stat(filepath.Join(dir, LegacyBackupDir, name)); err != nil {
					t.Fatalf("归档目录缺少 %s: %v", name, err)
				}
			}

			// 第二次调用必须幂等
			b2, err := MigrateLegacy(dir)
			if err != nil {
				t.Fatalf("第二次 MigrateLegacy 失败: %v", err)
			}
			if b2.Client.Udid != wantClient.Udid || b2.M4399.Udid != wantM4399.Udid || len(b2.Phones) != 2 {
				t.Fatalf("幂等校验失败: %+v", b2)
			}
		})
	}
}

func TestMigrateLegacyPreservesExistingAndBackup(t *testing.T) {
	dir := t.TempDir()

	// 先在 devices.json 写入较新的 Client 和一条 uc/u1 手机记录
	existing := Bundle{
		Version: 1,
		Client: &ClientProfile{
			DeviceModel: "NEW_MODEL",
			OSName:      "android",
			OSVer:       "14",
			Udid:        "new-udid-001",
		},
		Phones: map[string]phone.Device{
			"uc/u1": makeTestPhone("NEW_UC", "OnePlus", "1111111111111111"),
		},
	}
	writeTestEncryptedJSON(t, filepath.Join(dir, BundleFileName), existing)

	// 预先制造同名备份文件，验证不会覆盖既有备份
	backupDir := filepath.Join(dir, LegacyBackupDir)
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, legacyPhoneFile), []byte("prior-backup"), 0o600); err != nil {
		t.Fatal(err)
	}

	// phone_devices.json 同时包含已有 key（不能覆盖）和新 key（应补全合并）
	legacyPhones := map[string]phone.Device{
		"uc/u1": makeTestPhone("OLD_UC", "Xiaomi", "2222222222222222"),
		"uc/u2": makeTestPhone("ADD_UC", "OPPO", "3333333333333333"),
	}
	writeTestPlainJSON(t, filepath.Join(dir, legacyPhoneFile), legacyPhones)
	// 损坏的 s4399_device.json 不应阻断其它合法文件的迁移
	if err := os.WriteFile(filepath.Join(dir, legacyM4399File), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	b, err := MigrateLegacy(dir)
	if err != nil {
		t.Fatalf("MigrateLegacy 失败: %v", err)
	}
	if b.Client.Udid != "new-udid-001" {
		t.Fatalf("已有 Client 被覆盖: %+v", b.Client)
	}
	if b.Phones["uc/u1"].Model != "NEW_UC" {
		t.Fatalf("已有 Phones[uc/u1] 被覆盖: %+v", b.Phones["uc/u1"])
	}
	if b.Phones["uc/u2"].Model != "ADD_UC" {
		t.Fatalf("新条目 Phones[uc/u2] 未合并: %+v", b.Phones["uc/u2"])
	}

	// 原有备份保留，新归档落到 .bak
	origBackup, err := os.ReadFile(filepath.Join(backupDir, legacyPhoneFile))
	if err != nil || string(origBackup) != "prior-backup" {
		t.Fatalf("既有备份被破坏: err=%v content=%q", err, string(origBackup))
	}
	if _, err := os.Stat(filepath.Join(backupDir, legacyPhoneFile+".bak")); err != nil {
		t.Fatalf("新归档应自动追加 .bak 后缀: %v", err)
	}
}

func TestLoadOrCreateM4399AndPhonesInDir(t *testing.T) {
	dir := t.TempDir()

	// 验证 4399 UDID 62 位格式与校验尾
	m1, err := LoadOrCreateM4399InDir(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateM4399InDir 失败: %v", err)
	}
	if m1.DeviceIdentifier != "pc-skylogin" {
		t.Fatalf("DeviceIdentifier 异常: %q", m1.DeviceIdentifier)
	}
	if len(m1.Udid) != 62 || m1.Udid[46:48] != "00" {
		t.Fatalf("UDID 格式异常 (len=%d): %q", len(m1.Udid), m1.Udid)
	}
	sum := md5.Sum([]byte("cn.m4399.uuid" + m1.Udid[:48]))
	wantTail := hex.EncodeToString(sum[:])[:14]
	if m1.Udid[48:] != wantTail {
		t.Fatalf("UDID 校验尾不匹配: got %q want %q", m1.Udid[48:], wantTail)
	}

	m2, err := LoadOrCreateM4399InDir(dir)
	if err != nil || m2 != m1 {
		t.Fatalf("再次读取 M4399 不稳定: m1=%+v m2=%+v err=%v", m1, m2, err)
	}

	// 验证 uc / vivo 真机按账号绑定与透明路径路由
	SetDataDir(dir)
	t.Cleanup(func() { SetDataDir("") })

	uc1, err := LoadOrCreateUC("user-uc-1")
	if err != nil || !uc1.Valid() {
		t.Fatalf("LoadOrCreateUC 失败: %v %+v", err, uc1)
	}
	uc2, err := LoadOrCreatePhoneInDir(dir, "uc", "user-uc-1")
	if err != nil || uc2.AndroidID != uc1.AndroidID {
		t.Fatalf("LoadOrCreateUC 与 LoadOrCreatePhoneInDir 未共享 devices.json: %+v vs %+v", uc1, uc2)
	}

	v1, err := LoadOrCreateVivo("user-vivo-1")
	if err != nil || !v1.Valid() {
		t.Fatalf("LoadOrCreateVivo 失败: %v %+v", err, v1)
	}
	if v1.AndroidID == uc1.AndroidID {
		t.Fatalf("uc 与 vivo 不应共用同一设备")
	}

	// 验证 profile.go 透明路由到 devices.json
	c1, err := LoadOrCreateClient(filepath.Join(dir, legacyClientFile))
	if err != nil || c1.Udid == "" {
		t.Fatalf("LoadOrCreateClient 路由失败: %v", err)
	}
	h1, err := LoadOrCreateAndroid(filepath.Join(dir, legacyHuaweiFile))
	if err != nil || h1.DeviceUUID == "" {
		t.Fatalf("LoadOrCreateAndroid(huawei_device.json) 路由失败: %v", err)
	}
	a1, err := LoadOrCreateAndroid(filepath.Join(dir, legacyAndroidFile))
	if err != nil || a1.DeviceUUID == "" || a1.DeviceUUID == h1.DeviceUUID {
		t.Fatalf("LoadOrCreateAndroid(android.json) 应独立于 huawei: h=%+v a=%+v err=%v", h1, a1, err)
	}

	// 验证这些写入全部落在了 devices.json，而没有生成旧文件名
	for _, legacyName := range []string{legacyClientFile, legacyHuaweiFile, legacyAndroidFile, legacyM4399File, legacyPhoneFile} {
		if _, err := os.Stat(filepath.Join(dir, legacyName)); !os.IsNotExist(err) {
			t.Fatalf("统一仓库模式下不应生成旧文件 %s", legacyName)
		}
	}
}

func TestSummarizeChannelDevice(t *testing.T) {
	dir := t.TempDir()

	if _, err := LoadOrCreateClientInDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateHuaweiInDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateM4399InDir(dir); err != nil {
		t.Fatal(err)
	}
	ucDev, err := LoadOrCreatePhoneInDir(dir, "uc", "uc-acct")
	if err != nil {
		t.Fatal(err)
	}
	vivoDev, err := LoadOrCreatePhoneInDir(dir, "vivo", "vivo-acct")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		ch        string
		loginUser string
		accDevID  string
		mpayDevID string
		wantKind  string
		wantSub   string
	}{
		{ch: "netease", mpayDevID: "mpay-device-123456", wantKind: "netease", wantSub: "M2102K1AC"},
		{ch: "", wantKind: "huawei", wantSub: "Android"},
		{ch: "huawei", wantKind: "huawei", wantSub: "Android"},
		{ch: "m4399", wantKind: "m4399", wantSub: "pc-skylogin"},
		{ch: "uc_platform", loginUser: "uc-acct", wantKind: "uc_platform", wantSub: ucDev.Model},
		{ch: "vivo", loginUser: "vivo-acct", wantKind: "vivo", wantSub: vivoDev.Model},
		{ch: "bilibili", accDevID: "bili-dev-0123456789", wantKind: "bilibili", wantSub: "M2102K1AC"},
		{ch: "myapp", wantKind: "myapp", wantSub: "M2102K1AC"},
	}

	for _, tc := range cases {
		s := SummarizeChannelDevice(dir, tc.ch, "channel", tc.loginUser, tc.accDevID, tc.mpayDevID)
		if s.Kind != tc.wantKind {
			t.Fatalf("ch=%q Kind=%q want=%q", tc.ch, s.Kind, tc.wantKind)
		}
		if s.SourceFile != BundleFileName {
			t.Fatalf("ch=%q SourceFile=%q want=%q", tc.ch, s.SourceFile, BundleFileName)
		}
		if s.ID == "" {
			t.Fatalf("ch=%q 摘要 ID 不应为空: %+v", tc.ch, s)
		}
		if !strings.Contains(s.Model+" "+s.OS, tc.wantSub) {
			t.Fatalf("ch=%q 摘要 %+v 未包含预期内容 %q", tc.ch, s, tc.wantSub)
		}
	}
}
