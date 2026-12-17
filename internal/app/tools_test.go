package app

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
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

// SKYLOGIN_DATA_DIR 非空时数据目录应指到指定路径（TrimSpace、Abs、并建目录）。
func TestDefaultDataDirFollowsSKYLOGINDataDirEnv(t *testing.T) {
	want := filepath.Join(t.TempDir(), "调试数据", "nested")
	// 前后带空格也要被 TrimSpace 处理掉
	t.Setenv("SKYLOGIN_DATA_DIR", "  "+want+"  ")
	got := defaultDataDir()
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("数据目录应已 filepath.Abs：%q", got)
	}
	fi, err := os.Stat(want)
	if err != nil || !fi.IsDir() {
		t.Fatalf("目录应被 MkdirAll 创建：%v", err)
	}
}

// 未设置 / 空白值时保持原逻辑：UserConfigDir 下的 SkyLogin。
func TestDefaultDataDirKeepsDefaultWhenEnvBlank(t *testing.T) {
	// defaultDataDir 会 MkdirAll：把 APPDATA 指到临时目录，别碰真实的 %APPDATA%\SkyLogin
	t.Setenv("APPDATA", t.TempDir())
	for _, v := range []string{"", "   "} {
		t.Setenv("SKYLOGIN_DATA_DIR", v)
		got := defaultDataDir()
		base, err := os.UserConfigDir()
		if err != nil {
			base = "."
		}
		if want := filepath.Join(base, "SkyLogin"); got != want {
			t.Fatalf("SKYLOGIN_DATA_DIR=%q: got %q, want %q", v, got, want)
		}
		if !strings.HasSuffix(got, "SkyLogin") {
			t.Fatalf("应保持原逻辑指向 SkyLogin 目录：%q", got)
		}
	}
}

// 解析规则：BOM、注释、空行、引号、坏行跳过、同一键后者覆盖前者。
func TestParseEnvFile(t *testing.T) {
	content := "\uFEFF# 调试配置\r\nSKYLOGIN_DATA_DIR=\"E:\\tmp\\测试数据\"  \r\n" +
		"  SKYLOGIN_HTTP_PORT = 48123 # 行尾注释不处理，原样进值\r\n" +
		"\nSKYLOGIN_EMPTY=\n'single quoted'\n" +
		"1BAD=x\nbad-key=x\nnoequals\n\"unbalanced\n" +
		"SKYLOGIN_HTTP_PORT=50000\n"
	got := parseEnvFile(content)
	want := [][2]string{
		{"SKYLOGIN_DATA_DIR", "E:\\tmp\\测试数据"},
		{"SKYLOGIN_HTTP_PORT", "48123 # 行尾注释不处理，原样进值"},
		{"SKYLOGIN_EMPTY", ""},
		{"SKYLOGIN_HTTP_PORT", "50000"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("解析结果不对：\n得到 %+v\n期望 %+v", got, want)
	}
	if parseEnvFile("") != nil {
		t.Fatalf("空文件应返回 nil，实际 %+v", parseEnvFile(""))
	}
}

// 文件不存在是常态（返回 nil）；存在时按顺序写进 setEnv；setEnv 报错原样返回。
func TestLoadEnvFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, EnvFileName)
	if err := loadEnvFile(missing, func(string, string) error { return nil }); err != nil {
		t.Fatalf("文件不存在应返回 nil，实际 %v", err)
	}

	path := filepath.Join(dir, "a.env")
	if err := os.WriteFile(path, []byte("A=1\nB=two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var seen [][2]string
	if err := loadEnvFile(path, func(k, v string) error { seen = append(seen, [2]string{k, v}); return nil }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, [][2]string{{"A", "1"}, {"B", "two"}}) {
		t.Fatalf("应按顺序写入：%+v", seen)
	}

	boom := errors.New("boom")
	if err := loadEnvFile(path, func(string, string) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("setEnv 的错误应原样返回，实际 %v", err)
	}

	// 目录而不是文件：读失败要报出来，不能当成“不存在”
	if err := loadEnvFile(dir, func(string, string) error { return nil }); err == nil {
		t.Fatal("读到目录应返回错误")
	}
}

// 测试二进制旁边没有 skylogin.env：LoadEnvFileNextToExe 应当静默返回 nil。
func TestLoadEnvFileNextToExeWithoutFile(t *testing.T) {
	if err := LoadEnvFileNextToExe(); err != nil {
		t.Fatalf("exe 旁边没有 skylogin.env 时应返回 nil，实际 %v", err)
	}
}

// 版本号与构建号的解析规则。
//
// 这里出过一次线上问题：CI 注入的构建号被 vcs 信息覆盖成 "dev-xxxx"，
// 更新检查把它当成开发版（build=0）直接跳过，用户装了新版也收不到提示。

// buildInfoWithVCS 造一份带 vcs 信息的构建描述，模拟"在 git 仓库里构建"。
func buildInfoWithVCS() *debug.BuildInfo {
	return &debug.BuildInfo{
		Main: debug.Module{Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "3ae2e51f134db3ad14ee480372c84f3f86973fa3"},
			{Key: "vcs.time", Value: "2026-11-07T20:33:13Z"},
		},
	}
}

// TestInjectedBuildSurvivesVCS 发布构建的构建号不能被 vcs 覆盖。
func TestInjectedBuildSurvivesVCS(t *testing.T) {
	_, build, _ := applyBuildInfo("1.4.0", "21", "", buildInfoWithVCS())
	if build != "21" {
		t.Fatalf("注入的构建号被改成了 %q，更新检查会因此失效", build)
	}
	// 注入的构建时间同样优先
	_, _, bt := applyBuildInfo("1.4.0", "21", "2026-11-08T00:00Z", buildInfoWithVCS())
	if bt != "2026-11-08T00:00Z" {
		t.Fatalf("注入的构建时间被改成了 %q", bt)
	}
}

// TestLocalBuildFallsBackToVCS 本地构建没有注入，才用提交哈希兜底。
func TestLocalBuildFallsBackToVCS(t *testing.T) {
	version, build, bt := applyBuildInfo("1.0.0", "0", "", buildInfoWithVCS())
	if build != "dev-3ae2e51" {
		t.Fatalf("本地构建的兜底值不对: %q", build)
	}
	if bt != "2026-11-07T20:33:13Z" {
		t.Fatalf("构建时间没取到: %q", bt)
	}
	// 没有模块版本时不改版本号
	if version != "1.0.0" {
		t.Fatalf("版本号不该变: %q", version)
	}
}

// TestBuildNumber 构建号只有纯数字才算有效（更新检查靠它比较）。
func TestBuildNumber(t *testing.T) {
	old := Build
	defer func() { Build = old }()

	Build = "21"
	if n := buildNumber(); n != 21 {
		t.Fatalf("buildNumber() = %d，期望 21", n)
	}
	Build = "dev-3ae2e51"
	if n := buildNumber(); n != 0 {
		t.Fatalf("开发版构建号应为 0，实际 %d", n)
	}
}

// TestNormalizeVersion 本地构建的版本号要能给人看。
//
// Go 在 tag 之后构建时给的是伪版本 v1.6.2-0.<时间>-<哈希>，
// 直接显示又长又难读，而且 commit 在 Build 里已经有了。
func TestNormalizeVersion(t *testing.T) {
	cases := []struct{ in, want string }{
		{"v1.6.1", "1.6.1"},
		{"1.6.1", "1.6.1"},
		{"v1.6.2-0.20261110110731-f342dcfbcae5", "1.6.2+dev"},
		{"v0.0.0-20261110110731-f342dcfbcae5", "dev"},
		{"v1.6.2-0.20261110110731-f342dcfbcae5+dirty", "1.6.2+dev.dirty"},
		{"v0.0.0-20261110110731-f342dcfbcae5+dirty", "dev.dirty"},
		{"v1.6.1+dirty", "1.6.1+dirty"},
	}
	for _, c := range cases {
		if got := normalizeVersion(c.in); got != c.want {
			t.Errorf("normalizeVersion(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}
