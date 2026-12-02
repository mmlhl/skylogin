package app

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"skylogin/internal/secretfile"
)

// readZipEntriesForTest 把压缩包里的全部条目读成 "相对路径 → 字节" 映射，便于断言内容。
func readZipEntriesForTest(t *testing.T, zipData []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		t.Fatalf("打开导出压缩包失败: %v", err)
	}
	entries := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		b, err := readZipEntryBytes(f)
		if err != nil {
			t.Fatalf("读取压缩条目 %s 失败: %v", f.Name, err)
		}
		entries[f.Name] = b
	}
	return entries
}

// TestPortableBackupZipRoundtrip 验证跨设备 .zip 导出与导入完整往返：
//   - SavedPass 导出时解成 saved_pass_plain 并清空 saved_pass，导入时用目标机器 DPAPI 重加密；
//   - 5 份设备指纹、config.json、groups.json、hostslots.json 导出为明文 JSON，导入后加密落盘；
//   - profiles/ 与 weblogin/vivo/123/Network/Cookies 保留，Cache 等浏览器缓存目录被跳过；
//   - 未带 .zip 后缀时自动补齐并原子写入。
func TestPortableBackupZipRoundtrip(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	oldOverride := backupDataDirOverride
	t.Cleanup(func() { backupDataDirOverride = oldOverride })

	// 1. 构造源数据目录（含 DPAPI 加密的密码、5 份设备指纹、配置、启动组、槽位、profile 与 weblogin）
	encPass, err := secretfile.Protect([]byte("s3cr3t-密码!"))
	if err != nil {
		t.Fatalf("DPAPI 加密测试密码失败: %v", err)
	}
	srcAccounts := []Account{
		{
			PlayerID:  "1001",
			Name:      "大号",
			Channel:   "netease",
			SavedUser: "player@example.com",
			SavedPass: base64.StdEncoding.EncodeToString(encPass),
		},
		{
			PlayerID: "2002",
			Name:     "华为号",
			Channel:  "huawei",
		},
	}
	accBytes, _ := json.MarshalIndent(srcAccounts, "", "  ")
	if err := secretfile.WriteFile(filepath.Join(srcDir, "accounts.json"), accBytes, 0o600); err != nil {
		t.Fatalf("写入源 accounts.json 失败: %v", err)
	}

	srcCfg := Config{SkyExe: `D:\Games\Sky\sky.exe`, RailWidth: 320, MpayDeviceID: "dev-123"}
	cfgBytes, _ := json.MarshalIndent(srcCfg, "", "  ")
	if err := secretfile.WriteFile(filepath.Join(srcDir, "config.json"), cfgBytes, 0o600); err != nil {
		t.Fatalf("写入源 config.json 失败: %v", err)
	}

	srcGroups := []LaunchGroup{{
		ID:     "g1",
		Name:   "双开组",
		Layout: "tile",
		Cols:   2,
		Rows:   1,
		Slots:  []GroupSlot{{AccountKey: "1001"}, {AccountKey: "2002"}},
	}}
	grpBytes, _ := json.MarshalIndent(srcGroups, "", "  ")
	if err := secretfile.WriteFile(filepath.Join(srcDir, "groups.json"), grpBytes, 0o600); err != nil {
		t.Fatalf("写入源 groups.json 失败: %v", err)
	}

	srcSlots := slotLedger{Bindings: []SlotBinding{{HostUserID: "h1", HostedUserID: "1001", At: 1700000000}}}
	slotBytes, _ := json.MarshalIndent(srcSlots, "", "  ")
	if err := secretfile.WriteFile(filepath.Join(srcDir, "hostslots.json"), slotBytes, 0o600); err != nil {
		t.Fatalf("写入源 hostslots.json 失败: %v", err)
	}

	if err := os.WriteFile(filepath.Join(srcDir, "current.txt"), []byte("1001"), 0o600); err != nil {
		t.Fatalf("写入源 current.txt 失败: %v", err)
	}
	srcProto := []byte(`{"log_key":"k1","updated_at":"2026-12-01"}`)
	if err := os.WriteFile(filepath.Join(srcDir, "protocol.json"), srcProto, 0o600); err != nil {
		t.Fatalf("写入源 protocol.json 失败: %v", err)
	}

	deviceFixtures := map[string]string{
		"sdk_device.json":    `{"udid":"sdk-udid-01","device_model":"M2102K1AC"}`,
		"huawei_device.json": `{"deviceId":"hw-01","device_uuid":"uuid-hw-01"}`,
		"android.json":       `{"deviceId":"and-01","device_uuid":"uuid-and-01"}`,
		"s4399_device.json":  `{"imei":"123456789012345"}`,
		"phone_devices.json": `{"uc/test":{"model":"MI 14"}}`,
	}
	for name, content := range deviceFixtures {
		if err := secretfile.WriteFile(filepath.Join(srcDir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("写入设备文件 %s 失败: %v", name, err)
		}
	}

	profFile := filepath.Join(srcDir, "profiles", "1001", "preferences.sav.orig")
	if err := os.MkdirAll(filepath.Dir(profFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profFile, []byte("sav-orig-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	cookieFile := filepath.Join(srcDir, "weblogin", "vivo", "123", "Network", "Cookies")
	if err := os.MkdirAll(filepath.Dir(cookieFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cookieFile, []byte("sqlite-cookie-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 应被跳过的浏览器缓存目录
	for _, skipDir := range []string{"Cache", "Code Cache", "GPUCache", "Service Worker"} {
		skipFile := filepath.Join(srcDir, "weblogin", "vivo", "123", skipDir, "data_0")
		if err := os.MkdirAll(filepath.Dir(skipFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(skipFile, []byte("junk-cache"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 2. 导出为 .zip（故意省略 .zip 后缀校验自动补齐与原子写入）
	backupDataDirOverride = srcDir
	zipPath, expStats, err := writePortableBackupZipFile(filepath.Join(t.TempDir(), "my-portable-backup"))
	if err != nil {
		t.Fatalf("导出压缩包失败: %v", err)
	}
	if filepath.Ext(zipPath) != ".zip" {
		t.Fatalf("导出文件应补齐 .zip 后缀，实际 %s", zipPath)
	}
	if expStats.Accounts != 2 || expStats.Groups != 1 || expStats.Devices != 5 || expStats.Profiles != 1 || expStats.WebLoginFiles != 1 {
		t.Fatalf("导出统计不符: %+v", expStats)
	}

	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatalf("读取导出压缩包失败: %v", err)
	}
	entries := readZipEntriesForTest(t, zipBytes)

	// 3. 校验 zip 内部结构为可跨机迁移的明文格式
	var mf backupManifest
	if err := json.Unmarshal(entries["manifest.json"], &mf); err != nil {
		t.Fatalf("解析 manifest.json 失败: %v", err)
	}
	if mf.Version != 2 || mf.ExportedAt == "" {
		t.Fatalf("manifest 元信息异常: %+v", mf)
	}

	var exportedAccs []exportAccount
	if err := json.Unmarshal(entries["accounts.json"], &exportedAccs); err != nil {
		t.Fatalf("解析包内 accounts.json 失败: %v", err)
	}
	if len(exportedAccs) != 2 {
		t.Fatalf("包内账号数量期望 2，实际 %d", len(exportedAccs))
	}
	if exportedAccs[0].SavedPass != "" || exportedAccs[0].SavedPassPlain != "s3cr3t-密码!" {
		t.Fatalf("导出账号应清掉 saved_pass 并写入 saved_pass_plain，实际 saved_pass=%q plain=%q",
			exportedAccs[0].SavedPass, exportedAccs[0].SavedPassPlain)
	}

	for name, wantContent := range deviceFixtures {
		got, ok := entries["devices/"+name]
		if !ok {
			t.Fatalf("压缩包缺少设备文件 devices/%s", name)
		}
		if strings.HasPrefix(string(got), "SKYLOGIN-DPAPIv1") {
			t.Fatalf("设备文件 devices/%s 导出后不应仍带 DPAPI 头", name)
		}
		if string(got) != wantContent {
			t.Fatalf("设备文件 devices/%s 内容不符: got=%s want=%s", name, got, wantContent)
		}
	}

	if string(entries["weblogin/vivo/123/Network/Cookies"]) != "sqlite-cookie-data" {
		t.Fatalf("压缩包缺少或损坏 weblogin Cookie: %q", entries["weblogin/vivo/123/Network/Cookies"])
	}
	for k := range entries {
		if strings.Contains(k, "/Cache/") || strings.Contains(k, "/Code Cache/") ||
			strings.Contains(k, "/GPUCache/") || strings.Contains(k, "/Service Worker/") {
			t.Fatalf("压缩包不应包含缓存目录条目: %s", k)
		}
	}

	// 4. 导入到全新的目标目录，验证 DPAPI 重新加密与全量文件恢复
	backupDataDirOverride = dstDir
	impStats, err := importBackupFile(zipPath)
	if err != nil {
		t.Fatalf("导入备份压缩包失败: %v", err)
	}
	if impStats.Accounts != 2 || impStats.Groups != 1 || impStats.Devices != 5 || impStats.Profiles != 1 || impStats.WebLoginFiles != 1 {
		t.Fatalf("导入统计不符: %+v", impStats)
	}

	// 验证目标磁盘上的敏感文件已用 DPAPI 重新加密并可解密
	for _, encFile := range []string{
		"accounts.json", "config.json", "groups.json", "hostslots.json",
		"sdk_device.json", "huawei_device.json", "android.json", "s4399_device.json", "phone_devices.json",
	} {
		p := filepath.Join(dstDir, encFile)
		if !secretfile.IsEncrypted(p) {
			t.Fatalf("导入后 %s 应当使用 DPAPI 加密落盘", encFile)
		}
	}

	restoredAccRaw, err := secretfile.ReadFile(filepath.Join(dstDir, "accounts.json"))
	if err != nil {
		t.Fatalf("解密读取目标 accounts.json 失败: %v", err)
	}
	var restoredAccs []Account
	if err := json.Unmarshal(restoredAccRaw, &restoredAccs); err != nil {
		t.Fatalf("解析目标 accounts.json 失败: %v", err)
	}
	if restoredAccs[0].SavedPass == "" {
		t.Fatal("导入后 SavedPass 不应为空")
	}
	u, p, err := accountPassword(restoredAccs[0])
	if err != nil || u != "player@example.com" || p != "s3cr3t-密码!" {
		t.Fatalf("导入后重新加密的密码无法解密还原: user=%q pass=%q err=%v", u, p, err)
	}

	restoredCfgRaw, err := secretfile.ReadFile(filepath.Join(dstDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var restoredCfg Config
	if err := json.Unmarshal(restoredCfgRaw, &restoredCfg); err != nil {
		t.Fatal(err)
	}
	if restoredCfg.SkyExe != srcCfg.SkyExe || restoredCfg.RailWidth != 320 || restoredCfg.MpayDeviceID != "dev-123" {
		t.Fatalf("导入后 config.json 不符: %+v", restoredCfg)
	}

	restoredGrpRaw, err := secretfile.ReadFile(filepath.Join(dstDir, "groups.json"))
	if err != nil {
		t.Fatal(err)
	}
	var restoredGroups []LaunchGroup
	if err := json.Unmarshal(restoredGrpRaw, &restoredGroups); err != nil {
		t.Fatal(err)
	}
	if len(restoredGroups) != 1 || restoredGroups[0].ID != "g1" || restoredGroups[0].Name != "双开组" {
		t.Fatalf("导入后 groups.json 不符: %+v", restoredGroups)
	}

	for name, wantContent := range deviceFixtures {
		got, err := secretfile.ReadFile(filepath.Join(dstDir, name))
		if err != nil || string(got) != wantContent {
			t.Fatalf("导入后设备文件 %s 不一致: got=%q err=%v", name, got, err)
		}
	}

	gotCur, err := os.ReadFile(filepath.Join(dstDir, "current.txt"))
	if err != nil || string(gotCur) != "1001" {
		t.Fatalf("导入后 current.txt 不一致: got=%q err=%v", gotCur, err)
	}
	gotProto, err := os.ReadFile(filepath.Join(dstDir, "protocol.json"))
	if err != nil || string(gotProto) != string(srcProto) {
		t.Fatalf("导入后 protocol.json 不一致: got=%q err=%v", gotProto, err)
	}
	gotProf, err := os.ReadFile(filepath.Join(dstDir, "profiles", "1001", "preferences.sav.orig"))
	if err != nil || string(gotProf) != "sav-orig-bytes" {
		t.Fatalf("导入后 profiles 文件不一致: got=%q err=%v", gotProf, err)
	}
	gotCookie, err := os.ReadFile(filepath.Join(dstDir, "weblogin", "vivo", "123", "Network", "Cookies"))
	if err != nil || string(gotCookie) != "sqlite-cookie-data" {
		t.Fatalf("导入后 weblogin Cookie 不一致: got=%q err=%v", gotCookie, err)
	}
}

// TestImportBackupZipRejectsZipSlip 验证恶意 zip-slip 路径（..）会被拒绝且不会在目标目录外写文件。
func TestImportBackupZipRejectsZipSlip(t *testing.T) {
	parent := t.TempDir()
	dstDir := filepath.Join(parent, "data")
	oldOverride := backupDataDirOverride
	backupDataDirOverride = dstDir
	t.Cleanup(func() { backupDataDirOverride = oldOverride })

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_ = writeZipJSON(zw, "manifest.json", backupManifest{Version: 2, ExportedAt: "2026-12-01T00:00:00Z"})
	_ = writeZipBytes(zw, "../pwned.txt", []byte("evil"))
	_ = zw.Close()

	_, err := importBackupZip(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err == nil {
		t.Fatal("包含 .. 穿越路径的压缩包必须被拒绝")
	}
	if _, statErr := os.Stat(filepath.Join(parent, "pwned.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("绝不能把文件写到数据目录外部: statErr=%v", statErr)
	}
}

// TestImportLegacyJSONBackup 验证旧版 v1 单文件 .json 备份仍可正常导入并加密落盘。
func TestImportLegacyJSONBackup(t *testing.T) {
	dstDir := t.TempDir()
	oldOverride := backupDataDirOverride
	backupDataDirOverride = dstDir
	t.Cleanup(func() { backupDataDirOverride = oldOverride })

	snap := legacyExportSnapshot{
		Version:    1,
		ExportedAt: "2026-11-30T10:00:00Z",
		CurrentKey: "1001",
		Config:     Config{SkyExe: `C:\Sky\sky.exe`, RailWidth: 280},
		Accounts:   []Account{{PlayerID: "1001", Name: "老号", Channel: "huawei"}},
		Groups:     []LaunchGroup{{ID: "g1", Name: "老组", Layout: "tile"}},
	}
	raw, _ := json.MarshalIndent(snap, "", "  ")
	jsonPath := filepath.Join(t.TempDir(), "legacy-v1.json")
	if err := os.WriteFile(jsonPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	stats, err := importBackupFile(jsonPath)
	if err != nil {
		t.Fatalf("导入旧版 JSON 备份失败: %v", err)
	}
	if stats.Accounts != 1 || stats.Groups != 1 {
		t.Fatalf("旧版 JSON 导入统计不符: %+v", stats)
	}
	if !secretfile.IsEncrypted(filepath.Join(dstDir, "accounts.json")) {
		t.Fatal("旧版 JSON 导入后 accounts.json 也应加密落盘")
	}
	cur, err := os.ReadFile(filepath.Join(dstDir, "current.txt"))
	if err != nil || string(cur) != "1001" {
		t.Fatalf("旧版 JSON current.txt 不一致: got=%q err=%v", cur, err)
	}
}
