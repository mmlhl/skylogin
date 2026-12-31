//go:build windows

package win

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 测试 Windows 快捷方式创建与目标路径读回（含 8.3 短路径规范化处理）。
func TestShortcutCreateAndReadTarget(t *testing.T) {
	dir := t.TempDir()
	targetPath := filepath.Join(dir, "skylogin.exe")
	if err := os.WriteFile(targetPath, []byte("dummy-exe"), 0o644); err != nil {
		t.Fatalf("创建临时目标文件失败: %v", err)
	}

	linkPath := filepath.Join(dir, "光遇账号登录器.lnk")
	err := CreateShortcut(ShortcutOptions{
		LinkPath:    linkPath,
		TargetPath:  targetPath,
		WorkingDir:  dir,
		Description: "测试快捷方式",
	})
	if err != nil {
		t.Fatalf("CreateShortcut 失败: %v", err)
	}

	got, err := ReadShortcutTarget(linkPath)
	if err != nil {
		t.Fatalf("ReadShortcutTarget 失败: %v", err)
	}

	// 使用 filepath.EvalSymlinks 统一展开 Windows 8.3 短路径（如 RUNNER~1）后再比较。
	normGot := filepath.Clean(got)
	if resolved, rErr := filepath.EvalSymlinks(normGot); rErr == nil {
		normGot = filepath.Clean(resolved)
	}
	normWant := filepath.Clean(targetPath)
	if resolved, rErr := filepath.EvalSymlinks(normWant); rErr == nil {
		normWant = filepath.Clean(resolved)
	}
	if !strings.EqualFold(normGot, normWant) {
		t.Fatalf("读回的目标路径不一致: got=%q (norm=%q) want=%q (norm=%q)", got, normGot, targetPath, normWant)
	}

	missingLink := filepath.Join(dir, "not-exists.lnk")
	if _, err := ReadShortcutTarget(missingLink); err == nil {
		t.Fatal("读取不存在的 .lnk 应返回 error")
	}

	if _, err := ReadShortcutTarget("   "); err == nil {
		t.Fatal("读取空路径 .lnk 应返回 error")
	}
}
