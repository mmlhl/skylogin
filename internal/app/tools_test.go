package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenLogFileCommandDoesNotHideWindowAndQuotesSelect(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Sky Login Data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	origDataDir := dataDirFn
	origStart := explorerStartFn
	t.Cleanup(func() {
		dataDirFn = origDataDir
		explorerStartFn = origStart
	})
	dataDirFn = func() string { return dir }

	var captured []*exec.Cmd
	explorerStartFn = func(cmd *exec.Cmd) error {
		captured = append(captured, cmd)
		return nil
	}

	// 1. 无 log.txt 时应直接打开数据目录，且不能设置 HideWindow=true
	if err := openLogFile(); err != nil {
		t.Fatalf("无日志打开目录失败: %v", err)
	}
	if len(captured) != 1 {
		t.Fatalf("期望执行 1 次 explorer，实际 %d 次", len(captured))
	}
	c0 := captured[0]
	if c0.SysProcAttr != nil && c0.SysProcAttr.HideWindow {
		t.Fatal("打开目录时不能设置 HideWindow: true")
	}
	if len(c0.Args) != 2 || c0.Args[1] != filepath.Clean(dir) {
		t.Fatalf("打开目录参数不符: %v", c0.Args)
	}

	// 2. 有 log.txt 时应使用 CmdLine = explorer.exe /select,"<path>"，且不能设置 HideWindow=true
	logPath := filepath.Join(dir, "log.txt")
	if err := os.WriteFile(logPath, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := openLogFile(); err != nil {
		t.Fatalf("有日志定位文件失败: %v", err)
	}
	if len(captured) != 2 {
		t.Fatalf("期望执行 2 次 explorer，实际 %d 次", len(captured))
	}
	c1 := captured[1]
	if c1.SysProcAttr == nil || c1.SysProcAttr.HideWindow {
		t.Fatalf("定位文件时不能设置 HideWindow: true, attr=%+v", c1.SysProcAttr)
	}
	wantCmdLine := `explorer.exe /select,"` + filepath.Clean(logPath) + `"`
	if c1.SysProcAttr.CmdLine != wantCmdLine {
		t.Fatalf("CmdLine = %q，期望 %q", c1.SysProcAttr.CmdLine, wantCmdLine)
	}
}

func TestCleanupDataCacheOnlyPreservesAccountsAndHandlesLocks(t *testing.T) {
	dir := t.TempDir()
	origDataDir := dataDirFn
	origSky := cleanupSkyExeFn
	origLive := cleanupLiveFn
	t.Cleanup(func() {
		dataDirFn = origDataDir
		cleanupSkyExeFn = origSky
		cleanupLiveFn = origLive
	})
	dataDirFn = func() string { return dir }
	cleanupSkyExeFn = func() string { return "" }
	cleanupLiveFn = func() int { return 0 }

	// 账号/配置数据（清缓存时必须保留）
	for _, f := range []string{"accounts.json", "groups.json", "config.json"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	profilesDir := filepath.Join(dir, "profiles", "acc1")
	if err := os.MkdirAll(profilesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "preferences.sav"), []byte("pref"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 缓存与日志
	for _, sub := range []string{"weblogin", "webview-dock", "qr", "webview"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, "cache.bin"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, lf := range []string{"log.txt", "log.old.txt", "log.sanitized", "headless.log", "vivo-net.log"} {
		if err := os.WriteFile(filepath.Join(dir, lf), []byte("log"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 模拟 Windows 上正在运行的 WebView2 锁住 webview/locked.lock
	lockedPath := filepath.Join(dir, "webview", "locked.lock")
	lockedFile, err := os.OpenFile(lockedPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if lockedFile != nil {
			_ = lockedFile.Close()
		}
	}()

	done, err := cleanupData(cleanupOptions{Accounts: false, Cache: true, Logs: true})
	if err != nil {
		t.Fatalf("清缓存遇到占用锁时不应失败中断: %v", err)
	}
	joined := strings.Join(done, " | ")
	if !strings.Contains(joined, "网页登录缓存") || !strings.Contains(joined, "容器缓存") || !strings.Contains(joined, "日志文件") {
		t.Fatalf("清理结果缺少预期项: %v", done)
	}

	// 账号与配置应完好无损
	for _, f := range []string{"accounts.json", "groups.json", "config.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("清缓存不应删除 %s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(profilesDir, "preferences.sav")); err != nil {
		t.Fatalf("清缓存不应删除 profiles: %v", err)
	}

	// 日志与可删缓存应已删
	for _, sub := range []string{"weblogin", "webview-dock", "qr"} {
		if _, err := os.Stat(filepath.Join(dir, sub)); !os.IsNotExist(err) {
			t.Fatalf("缓存目录 %s 应已删除", sub)
		}
	}
	for _, lf := range []string{"log.txt", "log.old.txt", "log.sanitized", "headless.log", "vivo-net.log"} {
		if _, err := os.Stat(filepath.Join(dir, lf)); !os.IsNotExist(err) {
			t.Fatalf("日志文件 %s 应已删除", lf)
		}
	}

	// 未锁定的 cache.bin 应被清掉，且留下延迟清理标记
	if _, err := os.Stat(filepath.Join(dir, "webview", "cache.bin")); !os.IsNotExist(err) {
		t.Fatal("webview 中未锁定的缓存文件应被顺手删掉")
	}
	if _, err := os.Stat(filepath.Join(dir, pendingWebViewCleanupFile)); err != nil {
		t.Fatalf("有文件被锁定时应写入延迟清理标记: %v", err)
	}

	// 模拟主窗退出释放锁后，flushPendingWebViewCleanup 应彻底清空目录和标记
	_ = lockedFile.Close()
	lockedFile = nil
	flushPendingWebViewCleanup()
	if _, err := os.Stat(filepath.Join(dir, "webview")); !os.IsNotExist(err) {
		t.Fatal("释放锁后 flushPendingWebViewCleanup 应清空 webview 目录")
	}
	if _, err := os.Stat(filepath.Join(dir, pendingWebViewCleanupFile)); !os.IsNotExist(err) {
		t.Fatal("清空后应删除延迟清理标记")
	}
}

func TestCleanupDataAllDeletesAccountsAndProfiles(t *testing.T) {
	dir := t.TempDir()
	origDataDir := dataDirFn
	origSky := cleanupSkyExeFn
	origLive := cleanupLiveFn
	t.Cleanup(func() {
		dataDirFn = origDataDir
		cleanupSkyExeFn = origSky
		cleanupLiveFn = origLive
	})
	dataDirFn = func() string { return dir }
	cleanupSkyExeFn = func() string { return "" }
	cleanupLiveFn = func() int { return 0 }

	for _, f := range []string{"accounts.json", "groups.json", "config.json", "sdk_device.json", "android.json"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "profiles", "a"), 0o755); err != nil {
		t.Fatal(err)
	}

	done, err := cleanupData(cleanupOptions{Accounts: true, Cache: true, Logs: true})
	if err != nil {
		t.Fatalf("全量清理失败: %v", err)
	}
	if len(done) == 0 {
		t.Fatal("全量清理应返回已删除条目")
	}
	for _, f := range []string{"accounts.json", "groups.json", "config.json", "sdk_device.json", "android.json", "profiles"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Fatalf("全量清理后 %s 仍存在", f)
		}
	}
}
