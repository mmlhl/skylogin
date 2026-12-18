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

	curExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable() 失败: %v", err)
	}

	// 1. 数据目录尚未安装托管程序时，回退到当前可执行文件。
	got, err := shortcutTargetExe()
	if err != nil {
		t.Fatalf("shortcutTargetExe() 失败: %v", err)
	}
	if !sameFilePath(got, curExe) {
		t.Fatalf("未安装托管版本时应返回 os.Executable()=%q，实际 %q", curExe, got)
	}

	// 2. 若 managedExePath 是目录而非文件，仍应回退到当前可执行文件。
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
	_ = os.RemoveAll(managedExePath())

	// 3. 当托管程序文件存在时，优先返回 managedExePath()。
	if err := os.MkdirAll(managedBinDir(), 0o755); err != nil {
		t.Fatalf("创建 bin 目录失败: %v", err)
	}
	if err := os.WriteFile(managedExePath(), []byte("managed-exe"), 0o755); err != nil {
		t.Fatalf("写入托管可执行文件失败: %v", err)
	}
	got, err = shortcutTargetExe()
	if err != nil {
		t.Fatalf("shortcutTargetExe() 失败: %v", err)
	}
	if !sameFilePath(got, managedExePath()) {
		t.Fatalf("存在托管版本时应返回 %q，实际 %q", managedExePath(), got)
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
