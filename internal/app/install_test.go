package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"skylogin/internal/release"
)

func setupInstallTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDataDir := dataDirFn
	dataDirFn = func() string { return dir }
	t.Cleanup(func() { dataDirFn = oldDataDir })
	return dir
}

func TestManagedPaths(t *testing.T) {
	dir := setupInstallTempDir(t)

	if got, want := managedBinDir(), filepath.Join(dir, "bin"); got != want {
		t.Fatalf("managedBinDir() = %q, want %q", got, want)
	}
	if got, want := managedExePath(), filepath.Join(dir, "bin", "skylogin.exe"); got != want {
		t.Fatalf("managedExePath() = %q, want %q", got, want)
	}
	if got, want := managedMetaPath(), filepath.Join(dir, "bin", "install.json"); got != want {
		t.Fatalf("managedMetaPath() = %q, want %q", got, want)
	}
	if got, want := managedBundlePath(), filepath.Join(dir, "bin", "skylogin.exe.sigstore.json"); got != want {
		t.Fatalf("managedBundlePath() = %q, want %q", got, want)
	}
}

func TestSameFilePath(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "Bin", "Sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("创建测试目录失败: %v", err)
	}
	target := filepath.Join(sub, "skylogin.exe")
	if err := os.WriteFile(target, []byte("exe"), 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}

	upper := strings.ToUpper(target)
	lower := strings.ToLower(target)
	if !sameFilePath(upper, lower) {
		t.Fatalf("Windows 路径比较应忽略大小写: %q vs %q", upper, lower)
	}

	dirty := filepath.Join(dir, "Bin", "Other", "..", "Sub", ".", "skylogin.exe")
	if !sameFilePath(target, dirty) {
		t.Fatalf("包含相对段的同一路径应判定相等: %q vs %q", target, dirty)
	}

	other := filepath.Join(sub, "other.exe")
	if sameFilePath(target, other) {
		t.Fatalf("不同文件名不应判定相等: %q vs %q", target, other)
	}

	if sameFilePath("", target) || sameFilePath(target, "") {
		t.Fatal("空路径不应判定相等")
	}
}

func TestShortcutTargetExe(t *testing.T) {
	setupInstallTempDir(t)
	oldBuild := Build
	defer func() { Build = oldBuild }()

	curExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable() 失败: %v", err)
	}

	// 准备数据目录中的托管文件。
	if err := os.MkdirAll(managedBinDir(), 0o755); err != nil {
		t.Fatalf("创建 bin 目录失败: %v", err)
	}
	if err := os.WriteFile(managedExePath(), []byte("managed-exe"), 0o755); err != nil {
		t.Fatalf("写入托管可执行文件失败: %v", err)
	}

	// 1. 本地自编译开发版（build=0）：即使 managedExePath() 已存在，也必须指向当前程序自身。
	Build = "0"
	got, err := shortcutTargetExe()
	if err != nil {
		t.Fatalf("shortcutTargetExe() 失败: %v", err)
	}
	if !sameFilePath(got, curExe) {
		t.Fatalf("build=0 时即使存在托管版本也应返回 curExe=%q，实际 %q", curExe, got)
	}

	// 2. 正式发布版 + 绿色运行模式（InstallModePortable）：即使存在托管文件也必须指向当前程序自身。
	Build = "42"
	if err := writeInstallPrefs(InstallPrefs{Mode: InstallModePortable}); err != nil {
		t.Fatalf("写入 portable 偏好失败: %v", err)
	}
	got, err = shortcutTargetExe()
	if err != nil {
		t.Fatalf("shortcutTargetExe() 失败: %v", err)
	}
	if !sameFilePath(got, curExe) {
		t.Fatalf("InstallModePortable 下应返回 curExe=%q，实际 %q", curExe, got)
	}

	// 3. 正式发布版 + 托管运行模式（InstallModeManaged）：存在托管文件时应返回 managedExePath()。
	if err := writeInstallPrefs(InstallPrefs{Mode: InstallModeManaged}); err != nil {
		t.Fatalf("写入 managed 偏好失败: %v", err)
	}
	got, err = shortcutTargetExe()
	if err != nil {
		t.Fatalf("shortcutTargetExe() 失败: %v", err)
	}
	if !sameFilePath(got, managedExePath()) {
		t.Fatalf("InstallModeManaged 下存在托管版本时应返回 %q，实际 %q", managedExePath(), got)
	}

	// 4. 若 managedExePath 为目录或不存在，应回退到当前可执行文件。
	_ = os.RemoveAll(managedExePath())
	if err := os.MkdirAll(managedExePath(), 0o755); err != nil {
		t.Fatalf("创建同名目录失败: %v", err)
	}
	got, err = shortcutTargetExe()
	if err != nil {
		t.Fatalf("shortcutTargetExe() 失败: %v", err)
	}
	if !sameFilePath(got, curExe) {
		t.Fatalf("managedExePath 为目录时不应选用它，期望 %q，实际 %q", curExe, got)
	}
}

func TestInstallPrefsRoundTrip(t *testing.T) {
	setupInstallTempDir(t)

	// 文件不存在时返回空结构体默认值。
	empty := readInstallPrefs()
	if empty != (InstallPrefs{}) {
		t.Fatalf("无 prefs 文件时应返回空偏好，实际 %+v", empty)
	}

	want := InstallPrefs{
		Mode:        InstallModeManaged,
		OlderAction: ConflictActionLaunchManaged,
		NewerAction: ConflictActionAutoReplace,
	}
	if err := writeInstallPrefs(want); err != nil {
		t.Fatalf("writeInstallPrefs 失败: %v", err)
	}
	got := readInstallPrefs()
	if got != want {
		t.Fatalf("install_prefs.json 往返读写不一致:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestHasDifferentManagedVersion_PortableMode(t *testing.T) {
	setupInstallTempDir(t)
	oldBuild := Build
	defer func() { Build = oldBuild }()
	Build = "42"

	if err := os.MkdirAll(managedBinDir(), 0o755); err != nil {
		t.Fatalf("创建 bin 目录失败: %v", err)
	}
	if err := os.WriteFile(managedExePath(), []byte("different-managed-binary"), 0o755); err != nil {
		t.Fatalf("写入测试托管 exe 失败: %v", err)
	}

	// 托管模式下：外部测试二进制与假托管二进制哈希不同，应返回 true。
	if err := writeInstallPrefs(InstallPrefs{Mode: InstallModeManaged}); err != nil {
		t.Fatalf("写入 managed 偏好失败: %v", err)
	}
	if !HasDifferentManagedVersion(nil) {
		t.Fatal("InstallModeManaged 下外部 exe 与托管文件不同应返回 true")
	}

	// 绿色模式下：绝不拦截正常激活，必须返回 false。
	if err := writeInstallPrefs(InstallPrefs{Mode: InstallModePortable}); err != nil {
		t.Fatalf("写入 portable 偏好失败: %v", err)
	}
	if HasDifferentManagedVersion(nil) {
		t.Fatal("InstallModePortable 下 HasDifferentManagedVersion 必须返回 false")
	}
}

func strPtr(s string) *string {
	return &s
}

func TestUpdateInstallMode(t *testing.T) {
	setupInstallTempDir(t)
	// 预设缓存避免测试过程中触发真实网络溯源验证。
	provMu.Lock()
	oldCached, oldChecked := cachedProv, cachedProvChecked
	cachedProv = &release.ProvenanceResult{Status: release.ProvenanceDev, Summary: "测试构建"}
	cachedProvChecked = true
	provMu.Unlock()
	defer func() {
		provMu.Lock()
		cachedProv, cachedProvChecked = oldCached, oldChecked
		provMu.Unlock()
	}()

	if _, err := UpdateInstallMode(InstallModeUpdate{Mode: strPtr("invalid")}); err == nil {
		t.Fatal("传入非法 mode 时应返回错误")
	}
	if _, err := UpdateInstallMode(InstallModeUpdate{OlderAction: strPtr("invalid")}); err == nil {
		t.Fatal("传入非法 olderAction 时应返回错误")
	}
	if _, err := UpdateInstallMode(InstallModeUpdate{NewerAction: strPtr("invalid")}); err == nil {
		t.Fatal("传入非法 newerAction 时应返回错误")
	}

	if err := writeInstallPrefs(InstallPrefs{
		Mode:        InstallModeManaged,
		OlderAction: ConflictActionLaunchManaged,
		NewerAction: ConflictActionAutoReplace,
	}); err != nil {
		t.Fatalf("写入初始偏好失败: %v", err)
	}

	// 仅重置记住的选择时应保留当前 Mode。
	info, err := UpdateInstallMode(InstallModeUpdate{ResetRemembered: true})
	if err != nil {
		t.Fatalf("UpdateInstallMode(resetRemembered) 失败: %v", err)
	}
	if info["installMode"] != InstallModeManaged {
		t.Fatalf("resetRemembered 不应改变已有 installMode，got %v", info["installMode"])
	}
	if info["olderAction"] != "" || info["newerAction"] != "" {
		t.Fatalf("resetRemembered 后动作应为空，got older=%v newer=%v", info["olderAction"], info["newerAction"])
	}

	// 直接设置 olderAction 与 newerAction。
	info, err = UpdateInstallMode(InstallModeUpdate{
		OlderAction: strPtr(ConflictActionLaunchManaged),
		NewerAction: strPtr(ConflictActionAutoReplace),
	})
	if err != nil {
		t.Fatalf("直接设置 olderAction/newerAction 失败: %v", err)
	}
	if info["installMode"] != InstallModeManaged {
		t.Fatalf("仅设置冲突动作不应改变 installMode，got %v", info["installMode"])
	}
	if info["olderAction"] != ConflictActionLaunchManaged || info["newerAction"] != ConflictActionAutoReplace {
		t.Fatalf("设置冲突动作后不匹配: got older=%v newer=%v", info["olderAction"], info["newerAction"])
	}

	// 单独重置回每次询问（""）。
	info, err = UpdateInstallMode(InstallModeUpdate{
		OlderAction: strPtr(ConflictActionAsk),
		NewerAction: strPtr(ConflictActionAsk),
	})
	if err != nil {
		t.Fatalf("清空 olderAction/newerAction 失败: %v", err)
	}
	if info["olderAction"] != "" || info["newerAction"] != "" {
		t.Fatalf("清空后动作应为空，got older=%v newer=%v", info["olderAction"], info["newerAction"])
	}

	// 切换到 portable 模式。
	info, err = UpdateInstallMode(InstallModeUpdate{Mode: strPtr(InstallModePortable)})
	if err != nil {
		t.Fatalf("切换到 portable 失败: %v", err)
	}
	if info["installMode"] != InstallModePortable {
		t.Fatalf("期望 installMode=portable，got %v", info["installMode"])
	}

	// 切回 managed 且 migrateNow=true：应把当前 exe 复制到 managedExePath 并写入 install.json。
	info, err = UpdateInstallMode(InstallModeUpdate{
		Mode:       strPtr(InstallModeManaged),
		MigrateNow: true,
	})
	if err != nil {
		t.Fatalf("migrateNow 切换到 managed 失败: %v", err)
	}
	if info["installMode"] != InstallModeManaged {
		t.Fatalf("期望 installMode=managed，got %v", info["installMode"])
	}
	if !fileExists(managedExePath()) || !fileExists(managedMetaPath()) {
		t.Fatal("migrateNow=true 后应生成托管 exe 与 install.json")
	}
}

func TestInstallMetaRoundTrip(t *testing.T) {
	setupInstallTempDir(t)

	want := InstallMeta{
		Version:           "1.8.0",
		Build:             42,
		BuildTime:         "2026-12-18T10:00:00Z",
		SHA256:            "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
		TrustedRepo:       "mmlhl/skylogin",
		ProvenanceStatus:  "verified",
		ProvenanceSummary: "已通过 GitHub 官方构建正版校验",
		CommitSHA:         "deadbeef1234",
		RunURL:            "https://github.com/mmlhl/skylogin/actions/runs/123",
		InstalledAt:       "2026-12-18T12:00:00Z",
		WasOfficialOrigin: true,
	}

	if err := writeInstallMeta(want); err != nil {
		t.Fatalf("writeInstallMeta 失败: %v", err)
	}

	got, err := readInstallMeta()
	if err != nil {
		t.Fatalf("readInstallMeta 失败: %v", err)
	}
	if *got != want {
		t.Fatalf("install.json 往返读写不一致:\ngot:  %+v\nwant: %+v", *got, want)
	}
	if !got.WasOfficialOrigin {
		t.Fatal("WasOfficialOrigin 应保持为 true")
	}

	// 验证同 SHA 同步元数据时不擦除 WasOfficialOrigin，不同 SHA 时重置为 false。
	if err := os.MkdirAll(managedBinDir(), 0o755); err != nil {
		t.Fatalf("创建 bin 目录失败: %v", err)
	}
	if err := os.WriteFile(managedExePath(), []byte("binary-v1"), 0o755); err != nil {
		t.Fatalf("写入测试 exe 失败: %v", err)
	}
	sha1, _, err := release.FileSHA256(managedExePath())
	if err != nil {
		t.Fatalf("计算 SHA256 失败: %v", err)
	}
	want.SHA256 = sha1
	want.Build = 0 // 触发版本/构建号字段同步
	if err := writeInstallMeta(want); err != nil {
		t.Fatalf("写入初始 meta 失败: %v", err)
	}

	syncManagedInstallMeta(managedExePath())
	afterSame, err := readInstallMeta()
	if err != nil {
		t.Fatalf("读取同步后的 meta 失败: %v", err)
	}
	if !afterSame.WasOfficialOrigin {
		t.Fatal("SHA 一致时同步元数据不应抹掉 WasOfficialOrigin")
	}

	// 换掉 exe 内容（SHA 改变），同步应重置 WasOfficialOrigin 为 false。
	if err := os.WriteFile(managedExePath(), []byte("binary-modified"), 0o755); err != nil {
		t.Fatalf("覆盖测试 exe 失败: %v", err)
	}
	syncManagedInstallMeta(managedExePath())
	afterDiff, err := readInstallMeta()
	if err != nil {
		t.Fatalf("读取覆盖后的 meta 失败: %v", err)
	}
	if afterDiff.WasOfficialOrigin {
		t.Fatal("SHA 改变后 WasOfficialOrigin 必须重置为 false")
	}
}

func TestCopyFileAtomic(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.bin")
	dst := filepath.Join(dir, "nested", "target.bin")

	payload1 := []byte("first-payload-123456")
	if err := os.WriteFile(src, payload1, 0o644); err != nil {
		t.Fatalf("写入源文件失败: %v", err)
	}

	if err := copyFileAtomic(src, dst); err != nil {
		t.Fatalf("copyFileAtomic 首次复制失败: %v", err)
	}
	got1, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("读取目标文件失败: %v", err)
	}
	if string(got1) != string(payload1) {
		t.Fatalf("复制内容不一致: got %q, want %q", got1, payload1)
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("不应残留临时文件 %s.tmp", dst)
	}

	// 覆盖写入新内容
	payload2 := []byte("second-payload-abcdef")
	if err := os.WriteFile(src, payload2, 0o644); err != nil {
		t.Fatalf("更新源文件失败: %v", err)
	}
	if err := copyFileAtomic(src, dst); err != nil {
		t.Fatalf("copyFileAtomic 覆盖复制失败: %v", err)
	}
	got2, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("读取覆盖后目标文件失败: %v", err)
	}
	if string(got2) != string(payload2) {
		t.Fatalf("覆盖复制内容不一致: got %q, want %q", got2, payload2)
	}
}
