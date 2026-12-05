package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
