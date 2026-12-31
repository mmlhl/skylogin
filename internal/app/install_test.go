//go:build windows

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"skylogin/internal/release"
	"skylogin/internal/win"
)

func setupInstallTestEnv(t *testing.T) (rootDir, desktopDir string) {
	t.Helper()
	rootDir = t.TempDir()
	desktopDir = t.TempDir()

	oldDataDir := dataDirFn
	oldDesktopFn := shortcutDesktopDirFn
	oldExeFn := osExecutableFn
	oldShortcutExeFn := shortcutExeFn
	oldLaunchFn := installLaunchDetachedFn
	oldLockFn := installReleaseLockFn
	oldExitFn := installExitFn
	oldAfterFn := installAfterFuncFn
	oldBuild := Build

	dataDirFn = func() string { return rootDir }
	shortcutDesktopDirFn = func() (string, error) { return desktopDir, nil }
	shortcutExeFn = shortcutTargetExe
	t.Setenv("SKYLOGIN_FORCE_INSTALL", "1")

	t.Cleanup(func() {
		dataDirFn = oldDataDir
		shortcutDesktopDirFn = oldDesktopFn
		osExecutableFn = oldExeFn
		shortcutExeFn = oldShortcutExeFn
		installLaunchDetachedFn = oldLaunchFn
		installReleaseLockFn = oldLockFn
		installExitFn = oldExitFn
		installAfterFuncFn = oldAfterFn
		Build = oldBuild
		provMu.Lock()
		cachedProv = nil
		cachedProvChecked = false
		provMu.Unlock()
	})
	return rootDir, desktopDir
}

func TestIsVolatileLaunchDir(t *testing.T) {
	home := filepath.Join("D:", "MockHome")
	cases := []struct {
		path string
		want bool
	}{
		{os.TempDir(), true},
		{filepath.Join(os.TempDir(), "skylogin.exe"), true},
		{filepath.Join(home, "AppData", "Local", "Temp", "extract"), true},
		{`C:\Windows\Temp\sky`, true},
		{filepath.Join(home, "Downloads"), true},
		{`D:\Downloads\SkyLogin\skylogin.exe`, true},
		{filepath.Join(home, "AppData", "Local", "Temp", "Rar$EXa1234.5678"), true},
		{filepath.Join(home, "AppData", "Local", "Temp", "7zO98AB.tmp"), true},
		{filepath.Join(home, "AppData", "Local", "Temp", "bz_temp_01"), true},
		{filepath.Join(home, "AppData", "Local", "Microsoft", "Windows", "INetCache", "IE", "sky"), true},
		{`D:\Games\SkyLogin`, false},
		{`D:\Games\SkyLogin\skylogin.exe`, false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsVolatileLaunchDir(tc.path); got != tc.want {
			t.Errorf("IsVolatileLaunchDir(%q) = %v，期望 %v", tc.path, got, tc.want)
		}
	}
}

func TestBuildProvenanceInfoMapShortcutStaleAndVolatile(t *testing.T) {
	_, desktopDir := setupInstallTestEnv(t)

	extDir := filepath.Join(t.TempDir(), "Downloads")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	curExe := filepath.Join(extDir, "skylogin.exe")
	oldExe := filepath.Join(t.TempDir(), "old_skylogin.exe")
	if err := os.WriteFile(curExe, []byte("current-exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldExe, []byte("old-exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	osExecutableFn = func() (string, error) { return curExe, nil }
	_ = writeInstallPrefs(InstallPrefs{Mode: InstallModePortable})

	lnkPath := launcherShortcutLinkPath(desktopDir)
	if err := win.CreateShortcut(win.ShortcutOptions{
		LinkPath:   lnkPath,
		TargetPath: oldExe,
		WorkingDir: filepath.Dir(oldExe),
	}); err != nil {
		t.Fatalf("CreateShortcut 失败: %v", err)
	}

	info := buildProvenanceInfoMap(release.ProvenanceResult{Status: release.ProvenanceDev}, managedExePath(), curExe, false)
	if info["inVolatileDir"] != true {
		t.Fatalf("Downloads 目录应标记 inVolatileDir=true，实际 %v", info["inVolatileDir"])
	}
	if info["launcherShortcutExists"] != true {
		t.Fatalf("期望 launcherShortcutExists=true，实际 %v", info["launcherShortcutExists"])
	}
	if info["launcherShortcutStale"] != true {
		t.Fatalf("快捷方式指向旧 exe，期望 launcherShortcutStale=true，实际 %v", info["launcherShortcutStale"])
	}
	if !sameFilePath(info["expectedShortcutTarget"].(string), curExe) {
		t.Fatalf("expectedShortcutTarget=%q 与期望 %q 不一致", info["expectedShortcutTarget"], curExe)
	}

	// 修复快捷方式指向当前程序后，应不再 stale
	if _, err := createLauncherDesktopShortcut(); err != nil {
		t.Fatalf("createLauncherDesktopShortcut 失败: %v", err)
	}
	info2 := buildProvenanceInfoMap(release.ProvenanceResult{Status: release.ProvenanceDev}, managedExePath(), curExe, false)
	if info2["launcherShortcutStale"] != false {
		t.Fatalf("修复快捷方式后期望 launcherShortcutStale=false，实际 %v (target=%v, expected=%v)",
			info2["launcherShortcutStale"], info2["launcherShortcutTarget"], info2["expectedShortcutTarget"])
	}
}

func TestUpdateInstallModePortableClearsConflictAndCleanManagedGuard(t *testing.T) {
	setupInstallTestEnv(t)

	managed := managedExePath()
	if err := os.MkdirAll(filepath.Dir(managed), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{managed, managed + ".old", managedBundlePath(), managedMetaPath()} {
		if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 先写入冲突记忆，切到 portable 时应自动清空 OlderAction / NewerAction
	if err := writeInstallPrefs(InstallPrefs{
		Mode:        InstallModeManaged,
		OlderAction: ConflictActionLaunchManaged,
		NewerAction: ConflictActionAutoReplace,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 当前从固定目录运行时，CleanManaged 必须拒绝自删并返回中文错误
	osExecutableFn = func() (string, error) { return managed, nil }
	if _, err := UpdateInstallMode(InstallModeUpdate{CleanManaged: true}); err == nil || !strings.Contains(err.Error(), "固定位置") {
		t.Fatalf("固定目录运行中执行 CleanManaged 应被拦截，实际 err=%v", err)
	}

	// 3. 切回外部目录运行：切为 portable 应清空冲突记忆并保留 managedCopyExists=true
	extExe := filepath.Join(t.TempDir(), "skylogin.exe")
	if err := os.WriteFile(extExe, []byte("ext-exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	osExecutableFn = func() (string, error) { return extExe, nil }
	portableMode := InstallModePortable
	info, err := UpdateInstallMode(InstallModeUpdate{Mode: &portableMode})
	if err != nil {
		t.Fatalf("切换 portable 模式失败: %v", err)
	}
	if info["olderAction"] != "" || info["newerAction"] != "" {
		t.Fatalf("切回 portable 后应清空冲突记忆，实际 older=%q newer=%q", info["olderAction"], info["newerAction"])
	}
	if info["managedCopyExists"] != true {
		t.Fatalf("清理前 managedCopyExists 应为 true，实际 %v", info["managedCopyExists"])
	}

	// 4. 在外部目录执行 CleanManaged 应清理所有固定副本文件并返回 managedCopyExists=false
	infoAfterClean, err := UpdateInstallMode(InstallModeUpdate{CleanManaged: true})
	if err != nil {
		t.Fatalf("外部目录执行 CleanManaged 失败: %v", err)
	}
	if infoAfterClean["managedCopyExists"] != false {
		t.Fatalf("清理后 managedCopyExists 应为 false，实际 %v", infoAfterClean["managedCopyExists"])
	}
	for _, p := range []string{managed, managed + ".old", managedBundlePath(), managedMetaPath()} {
		if fileExists(p) {
			t.Fatalf("文件 %s 应在清理后被删除", p)
		}
	}
}

func TestUpdateInstallModeMigrateLaunchAndUpdateShortcut(t *testing.T) {
	_, desktopDir := setupInstallTestEnv(t)

	extExe := filepath.Join(t.TempDir(), "Downloads", "skylogin.exe")
	if err := os.MkdirAll(filepath.Dir(extExe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extExe, []byte("migrated-binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	osExecutableFn = func() (string, error) { return extExe, nil }

	var (
		delayedWait time.Duration
		lockFreed   bool
		launchedExe string
		exited      bool
	)
	installAfterFuncFn = func(d time.Duration, f func()) *time.Timer {
		delayedWait = d
		f()
		return nil
	}
	installReleaseLockFn = func() { lockFreed = true }
	installLaunchDetachedFn = func(exePath string, args []string, workDir string) error {
		launchedExe = exePath
		return nil
	}
	installExitFn = func(code int) { exited = true }

	managedMode := InstallModeManaged
	info, err := UpdateInstallMode(InstallModeUpdate{
		Mode:           &managedMode,
		MigrateNow:     true,
		LaunchMigrated: true,
		UpdateShortcut: true,
	})
	if err != nil {
		t.Fatalf("MigrateNow 失败: %v", err)
	}
	managed := managedExePath()
	if !fileExists(managed) {
		t.Fatalf("固定目录副本未生成: %s", managed)
	}
	if info["managedCopyExists"] != true || info["installMode"] != InstallModeManaged {
		t.Fatalf("迁移后状态异常: %v", info)
	}
	if delayedWait <= 0 || !lockFreed || !exited || !sameFilePath(launchedExe, managed) {
		t.Fatalf("迁移后延迟切换进程流程不完整: wait=%v lockFreed=%v exited=%v launched=%q",
			delayedWait, lockFreed, exited, launchedExe)
	}
	lnkPath := launcherShortcutLinkPath(desktopDir)
	gotTarget, err := win.ReadShortcutTarget(lnkPath)
	if err != nil {
		t.Fatalf("读回更新后的快捷方式失败: %v", err)
	}
	if !sameFilePath(gotTarget, managed) {
		t.Fatalf("快捷方式未同步指向固定目录: got=%q want=%q", gotTarget, managed)
	}
}
