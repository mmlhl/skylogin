package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"skylogin/internal/fever"
)

// withIsolatedScreenshotEnv 隔离测试专用的数据目录与系统「图片」目录，结束后自动还原。
func withIsolatedScreenshotEnv(t *testing.T) (picDir string) {
	t.Helper()
	tmp := t.TempDir()
	data := filepath.Join(tmp, "appdata")
	picDir = filepath.Join(tmp, "Pictures")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(picDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SKYLOGIN_DATA_DIR", data)

	origPicFn := picturesDirFn
	origCreateLink := createDirLinkFn
	origRemoveLink := removeDirLinkFn
	origIsReparse := isReparseDirFn
	picturesDirFn = func() (string, error) { return picDir, nil }
	t.Cleanup(func() {
		picturesDirFn = origPicFn
		createDirLinkFn = origCreateLink
		removeDirLinkFn = origRemoveLink
		isReparseDirFn = origIsReparse
	})
	return picDir
}

func TestConfigAutoSaveScreenshotsDefaultsTrue(t *testing.T) {
	picDir := withIsolatedScreenshotEnv(t)

	cfg := loadConfig()
	if !cfg.AutoSaveScreenshotsEnabled() {
		t.Fatal("默认应开启自动保存游戏截图与录屏")
	}
	wantDefault := filepath.Join(picDir, "sky")
	if got := effectiveScreenshotDir(cfg.ScreenshotDir); got != wantDefault {
		t.Fatalf("默认截图目录不符: got %q, want %q", got, wantDefault)
	}

	// 关闭开关并设定自定义目录
	off := false
	custom := filepath.Join(t.TempDir(), "custom_album")
	if err := applySettings(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &off, &custom); err != nil {
		t.Fatalf("保存截图设置失败: %v", err)
	}
	cfg = loadConfig()
	if cfg.AutoSaveScreenshotsEnabled() {
		t.Fatal("关闭后应返回 false")
	}
	if got := effectiveScreenshotDir(cfg.ScreenshotDir); got != filepath.Clean(custom) {
		t.Fatalf("自定义目录未生效: got %q, want %q", got, custom)
	}

	// 传空字符串恢复默认目录
	empty := ""
	if err := applySettings(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &empty); err != nil {
		t.Fatalf("恢复默认截图目录失败: %v", err)
	}
	if got := effectiveScreenshotDir(loadConfig().ScreenshotDir); got != wantDefault {
		t.Fatalf("恢复默认失败: got %q, want %q", got, wantDefault)
	}
}

func TestValidateScreenshotDirRejectsGameAndMirrorDir(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "FeverApps", "sky")
	skyExe := filepath.Join(gameDir, "sky.exe")
	mirrorRoot := filepath.Join(root, "SkyLoginMirror")

	if err := validateScreenshotDir(gameDir, skyExe, mirrorRoot); err == nil {
		t.Fatal("应拒绝游戏安装目录本身")
	}
	if err := validateScreenshotDir(filepath.Join(gameDir, "data", "pics"), skyExe, mirrorRoot); err == nil {
		t.Fatal("应拒绝游戏安装目录子目录")
	}
	if err := validateScreenshotDir(mirrorRoot, skyExe, mirrorRoot); err == nil {
		t.Fatal("应拒绝镜像根目录本身")
	}
	if err := validateScreenshotDir(filepath.Join(mirrorRoot, "sub"), skyExe, mirrorRoot); err == nil {
		t.Fatal("应拒绝镜像根目录子目录")
	}
	okDir := filepath.Join(root, "MyPhotos")
	if err := validateScreenshotDir(okDir, skyExe, mirrorRoot); err != nil {
		t.Fatalf("合法目录不应被拒: %v", err)
	}
}

func TestSanitizeFolderSegment(t *testing.T) {
	cases := map[string]string{
		"用户1":          "用户1",
		`a/b:c*?"<>|`:  "a_b_c______",
		"  CON  ":      "CON_",
		"trailing... ": "trailing",
		"   ":          "未命名账号",
	}
	for in, want := range cases {
		if got := sanitizeFolderSegment(in); got != want {
			t.Errorf("sanitizeFolderSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMirrorMediaDirectLinkAndCleanup 验证多开镜像直连全流程：
// 1. MirrorInstall 跳过本体历史旧图/旧录屏；
// 2. attachMirrorMediaLinks 将 images 和 Record\Record 实时链接至 用户图片\sky\<账号名>；
// 3. 拍照/录屏实时落盘到用户目录；
// 4. 清理镜像时安全断开联接点并删掉镜像，目标目录照片与录屏完整保留；
// 5. 全程未拍照的镜像清理后自动回收新建的空壳账号目录。
func TestMirrorMediaDirectLinkAndCleanup(t *testing.T) {
	picDir := withIsolatedScreenshotEnv(t)
	tmp := t.TempDir()

	// 构造假的游戏安装目录（带本体旧图和旧录屏）
	gameDir := filepath.Join(tmp, "sky")
	skyExe := filepath.Join(gameDir, "sky.exe")
	if err := os.MkdirAll(filepath.Join(gameDir, skyImagesRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gameDir, skyRecordRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skyExe, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gameDir, skyImagesRel, "old_photo.jpg"), []byte("old-pic"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gameDir, skyRecordRel, "old_rec.mp4"), []byte("old-vid"), 0o644); err != nil {
		t.Fatal(err)
	}

	mirrorRoot := filepath.Join(tmp, "SkyLoginMirror")
	acc1 := Account{PlayerID: "p1", Name: "用户1"}
	acc2 := Account{PlayerID: "p2", Name: "挂机小号"}

	// 创建两套镜像
	m1, err := fever.MirrorInstall(skyExe, "sky-1000-1", mirrorRoot)
	if err != nil {
		t.Fatalf("建镜像 1 失败: %v", err)
	}
	m2, err := fever.MirrorInstall(skyExe, "sky-1000-2", mirrorRoot)
	if err != nil {
		t.Fatalf("建镜像 2 失败: %v", err)
	}

	// 验证 MirrorInstall 没把本体老照片硬链接进镜像
	if _, err := os.Stat(filepath.Join(m1, skyImagesRel, "old_photo.jpg")); !os.IsNotExist(err) {
		t.Fatalf("镜像不应包含本体旧照片，实际 err=%v", err)
	}

	attachMirrorMediaLinks(m1, acc1)
	attachMirrorMediaLinks(m2, acc2)

	// 用户1 拍照并录屏（直接写入镜像路径）
	if err := os.WriteFile(filepath.Join(m1, skyImagesRel, "Screenshot_20261224_211000.jpg"), []byte("photo-1"), 0o644); err != nil {
		t.Fatalf("模拟拍照失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m1, skyRecordRel, "Sky_20261224_211005.mp4"), []byte("video-1"), 0o644); err != nil {
		t.Fatalf("模拟录屏失败: %v", err)
	}

	// 实时落盘校验：未清理镜像前就应出现在 用户图片\sky\用户1
	acc1Dir := filepath.Join(picDir, "sky", "用户1")
	acc2Dir := filepath.Join(picDir, "sky", "挂机小号")
	if b, err := os.ReadFile(filepath.Join(acc1Dir, "Screenshot_20261224_211000.jpg")); err != nil || string(b) != "photo-1" {
		t.Fatalf("实时截图未落到目标目录: data=%q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(acc1Dir, "Sky_20261224_211005.mp4")); err != nil || string(b) != "video-1" {
		t.Fatalf("实时录屏未落到目标目录: data=%q err=%v", b, err)
	}

	// 模拟退出清理镜像
	prepareMirrorsForCleanup(skyExe, mirrorRoot, []string{"sky-1000-1", "sky-1000-2"})
	fever.RemoveMirrorDirs(mirrorRoot, []string{"sky-1000-1", "sky-1000-2"})

	// 镜像目录应已删光，但用户1的照片和录屏完好无损
	if _, err := os.Stat(m1); !os.IsNotExist(err) {
		t.Fatalf("镜像 1 应已删除")
	}
	if b, err := os.ReadFile(filepath.Join(acc1Dir, "Screenshot_20261224_211000.jpg")); err != nil || string(b) != "photo-1" {
		t.Fatalf("清理镜像后照片受损: data=%q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(acc1Dir, "Sky_20261224_211005.mp4")); err != nil || string(b) != "video-1" {
		t.Fatalf("清理镜像后录屏受损: data=%q err=%v", b, err)
	}
	// 全程未拍照的挂机小号新建的空目录应已自动回收
	if _, err := os.Stat(acc2Dir); !os.IsNotExist(err) {
		t.Fatalf("未拍照账号的空目录应被回收，实际 err=%v", err)
	}
}

// TestMirrorFallbackCopySkipsOrigHardlinks 验证直连失败（如 FAT32/网络盘）时：
// 清理镜像前自动降级为按账号复制归档，同时跳过旧硬链接的历史照片、并做幂等去重与冲突编号。
func TestMirrorFallbackCopySkipsOrigHardlinks(t *testing.T) {
	picDir := withIsolatedScreenshotEnv(t)
	tmp := t.TempDir()

	// 强制模拟建链失败以测试复制降级链路
	createDirLinkFn = func(_, _ string) error {
		return errors.New("filesystem does not support reparse points")
	}

	gameDir := filepath.Join(tmp, "sky")
	skyExe := filepath.Join(gameDir, "sky.exe")
	origOldPic := filepath.Join(gameDir, skyImagesRel, "old_history.jpg")
	if err := os.MkdirAll(filepath.Dir(origOldPic), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skyExe, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(origOldPic, []byte("old-history-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	mirrorRoot := filepath.Join(tmp, "SkyLoginMirror")
	mirrorDir := filepath.Join(mirrorRoot, "sky-2000-1")
	if err := os.MkdirAll(filepath.Join(mirrorDir, skyImagesRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mirrorDir, skyRecordRel), 0o755); err != nil {
		t.Fatal(err)
	}
	// 故意模拟升级前旧镜像硬链接了本体旧图
	if err := os.Link(origOldPic, filepath.Join(mirrorDir, skyImagesRel, "old_history.jpg")); err != nil {
		t.Fatal(err)
	}

	acc := Account{PlayerID: "p9", Name: "降级账号"}
	attachMirrorMediaLinks(mirrorDir, acc)

	// 镜像内新拍的照片与录屏，以及杂项 txt（应被过滤）
	if err := os.WriteFile(filepath.Join(mirrorDir, skyImagesRel, "Screenshot_new.jpg"), []byte("new-shot"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mirrorDir, skyRecordRel, "Sky_rec.mp4"), []byte("new-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mirrorDir, skyRecordRel, "recordApp.txt"), []byte("log"), 0o644); err != nil {
		t.Fatal(err)
	}

	prepareMirrorsForCleanup(skyExe, mirrorRoot, []string{"sky-2000-1"})
	// 二次调用应完全幂等，不产生 "(2)" 冗余副本
	prepareMirrorsForCleanup(skyExe, mirrorRoot, []string{"sky-2000-1"})

	destDir := filepath.Join(picDir, "sky", "降级账号")
	if b, err := os.ReadFile(filepath.Join(destDir, "Screenshot_new.jpg")); err != nil || string(b) != "new-shot" {
		t.Fatalf("新图未归档: %q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(destDir, "Sky_rec.mp4")); err != nil || string(b) != "new-mp4" {
		t.Fatalf("新录屏未归档: %q err=%v", b, err)
	}
	if _, err := os.Stat(filepath.Join(destDir, "old_history.jpg")); !os.IsNotExist(err) {
		t.Fatalf("本体硬链接旧图不应被误复制给小号")
	}
	if _, err := os.Stat(filepath.Join(destDir, "recordApp.txt")); !os.IsNotExist(err) {
		t.Fatalf("录屏日志 txt 不应被复制")
	}
	if _, err := os.Stat(filepath.Join(destDir, "Screenshot_new (2).jpg")); !os.IsNotExist(err) {
		t.Fatalf("内容完全相同的文件幂等归档不应产生 (2) 副本")
	}

	// 同名但内容不同的文件应自动编号为 (2)，不覆盖旧图
	if err := os.WriteFile(filepath.Join(mirrorDir, skyImagesRel, "Screenshot_new.jpg"), []byte("different-shot"), 0o644); err != nil {
		t.Fatal(err)
	}
	prepareMirrorsForCleanup(skyExe, mirrorRoot, []string{"sky-2000-1"})
	if b, err := os.ReadFile(filepath.Join(destDir, "Screenshot_new (2).jpg")); err != nil || string(b) != "different-shot" {
		t.Fatalf("同名冲突文件未自动编号保存: %q err=%v", b, err)
	}
}

// TestSingleInstanceBaseDirDeltaArchive 验证单开使用本体目录时：
// 仅把本次运行期间新拍的照片与录屏增量复制到对应账号目录，绝不复制历史旧图、也绝不删改本体文件。
func TestSingleInstanceBaseDirDeltaArchive(t *testing.T) {
	picDir := withIsolatedScreenshotEnv(t)
	tmp := t.TempDir()

	gameDir := filepath.Join(tmp, "sky")
	if err := os.MkdirAll(filepath.Join(gameDir, skyImagesRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gameDir, skyRecordRel), 0o755); err != nil {
		t.Fatal(err)
	}
	// 启动前已存在的历史文件
	if err := os.WriteFile(filepath.Join(gameDir, skyImagesRel, "before_launch.jpg"), []byte("history"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := captureBaseMediaSnapshot(gameDir)
	acc := Account{PlayerID: "single1", Name: "单开主号"}
	slot := &multiSlot{
		acc:          &acc,
		createdAt:    time.Now(),
		installDir:   gameDir,
		isMirror:     false,
		baseSnapshot: snap,
	}

	// 模拟单开运行期间拍照 + 录屏
	if err := os.WriteFile(filepath.Join(gameDir, skyImagesRel, "Screenshot_single.jpg"), []byte("single-pic"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gameDir, skyRecordRel, "Sky_single.mp4"), []byte("single-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 同步触发退出归档
	onClientExited(slot, false)

	destDir := filepath.Join(picDir, "sky", "单开主号")
	if b, err := os.ReadFile(filepath.Join(destDir, "Screenshot_single.jpg")); err != nil || string(b) != "single-pic" {
		t.Fatalf("单开新照片未归档: %q err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(destDir, "Sky_single.mp4")); err != nil || string(b) != "single-mp4" {
		t.Fatalf("单开新录屏未归档: %q err=%v", b, err)
	}
	if _, err := os.Stat(filepath.Join(destDir, "before_launch.jpg")); !os.IsNotExist(err) {
		t.Fatalf("单开不应误复制启动前已存在的历史照片")
	}
	// 本体文件必须原样保留
	if _, err := os.Stat(filepath.Join(gameDir, skyImagesRel, "Screenshot_single.jpg")); err != nil {
		t.Fatalf("单开不应删除本体目录原图: %v", err)
	}
}
