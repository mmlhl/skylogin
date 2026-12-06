//go:build windows

package win

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestCreateShortcutSetsRunAsAdminFlag(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("取当前可执行文件失败: %v", err)
	}
	lnk := filepath.Join(dir, "测试快捷方式.lnk")
	err = CreateShortcut(ShortcutOptions{
		LinkPath:    lnk,
		TargetPath:  exe,
		Arguments:   `--launch-account "1001"`,
		WorkingDir:  filepath.Dir(exe),
		Description: "光遇快捷启动",
		RunAsAdmin:  true,
	})
	if err != nil {
		t.Fatalf("CreateShortcut 失败: %v", err)
	}

	raw, err := os.ReadFile(lnk)
	if err != nil {
		t.Fatalf("读取生成的 lnk 失败: %v", err)
	}
	if len(raw) < 0x4c {
		t.Fatalf("lnk 文件长度异常: %d", len(raw))
	}
	if headerSize := binary.LittleEndian.Uint32(raw[0:4]); headerSize != 0x4c {
		t.Fatalf("lnk 魔数头应为 0x4c，实际 0x%x", headerSize)
	}
	// ShellLinkHeader 偏移 0x14 为 LinkFlags，bit 0x00002000 为 SLDF_RUNAS_USER
	flags := binary.LittleEndian.Uint32(raw[0x14:0x18])
	if flags&sldfRunAsUser == 0 {
		t.Fatalf("快捷方式未写入管理员运行标记 (SLDF_RUNAS_USER)，flags=0x%08x", flags)
	}
}

func TestSanitizeShortcutName(t *testing.T) {
	if got := SanitizeShortcutName(`  大号:一区/测试*  `); got != "大号_一区_测试_" {
		t.Fatalf("SanitizeShortcutName 清洗结果不符: %q", got)
	}
	if got := SanitizeShortcutName(" ... "); got != "未命名" {
		t.Fatalf("全点号应回退未命名，实际: %q", got)
	}
}
