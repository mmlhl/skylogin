package app

import (
	"os"
	"path/filepath"
	"testing"

	"skylogin/internal/prefs"
)

func TestApplySingleLaunchPrefsCreatesMissingFile(t *testing.T) {
	gameDir := t.TempDir()
	dataDirFn = func() string { return filepath.Join(gameDir, "_appdata") }
	defer func() { dataDirFn = defaultDataDir }()

	acc := Account{
		Channel:     "netease",
		PlayerID:    "p-first-1",
		UserID:      "u-first-1",
		QualityMode: "low",
		QualityFps:  60,
		DisplayMode: "windowed",
	}

	applySingleLaunchPrefs(acc, gameDir)

	p := prefsPathOf(gameDir)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("首开缺少 preferences.sav 时应自动预写生成文件: %v", err)
	}
	if err := prefs.Validate(b); err != nil {
		t.Fatalf("生成的 preferences.sav 结构校验失败: %v", err)
	}
	if v, err := prefs.ReadValue(b, prefs.KeyFullscreen); err != nil || v != 0 {
		t.Fatalf("Fullscreen 应为 0（窗口），got=%d err=%v", v, err)
	}
	if v, err := prefs.ReadValue(b, prefs.KeyQualityFps); err != nil || v != 60 {
		t.Fatalf("QualityFps 应为 60，got=%d err=%v", v, err)
	}
	if s, err := prefs.ReadString(b, prefs.KeyQualityMode); err != nil || s != "LowPower" {
		t.Fatalf("QualityMode 应归一化为 LowPower，got=%q err=%v", s, err)
	}
}

func TestMakeIndependentPrefsCreatesMissingFile(t *testing.T) {
	mirrorRoot := t.TempDir()
	oldFullscreen := nextFullscreen.Load()
	oldInMulti := inMultiBatch.Load()
	nextFullscreen.Store(false)
	inMultiBatch.Store(true)
	defer func() {
		nextFullscreen.Store(oldFullscreen)
		inMultiBatch.Store(oldInMulti)
	}()

	acc := Account{
		Channel:     "netease",
		PlayerID:    "p-multi-1",
		QualityMode: "balanced",
		QualityFps:  30,
	}

	makeIndependentPrefs("", mirrorRoot, acc, "ultra", 120)

	p := prefsPathOf(mirrorRoot)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("镜像首开缺少 preferences.sav 时应自动预写生成文件: %v", err)
	}
	if err := prefs.Validate(b); err != nil {
		t.Fatalf("镜像生成的 preferences.sav 结构校验失败: %v", err)
	}
	if v, err := prefs.ReadValue(b, prefs.KeyFullscreen); err != nil || v != 0 {
		t.Fatalf("Fullscreen 应为 0（窗口），got=%d err=%v", v, err)
	}
	if v, err := prefs.ReadValue(b, prefs.KeyQualityFps); err != nil || v != 120 {
		t.Fatalf("QualityFps 应为 120，got=%d err=%v", v, err)
	}
	if s, err := prefs.ReadString(b, prefs.KeyQualityMode); err != nil || s != "Presentation" {
		t.Fatalf("QualityMode 应归一化为 Presentation，got=%q err=%v", s, err)
	}
}
