package app

import (
	"path/filepath"
	"strings"
	"testing"

	"skylogin/internal/win"
)

func TestCreateAccountAndGroupShortcutsPassAdminAndArgs(t *testing.T) {
	setupStore(t, []Account{{PlayerID: "1001", Name: "大号:测试"}})
	if err := saveGroupFromPayloadWithID("g-1", "日常/8开", "1001"); err != nil {
		t.Fatalf("保存固定ID启动组失败: %v", err)
	}

	oldDesktop, oldExe, oldCreate := shortcutDesktopDirFn, shortcutExeFn, shortcutCreateFn
	t.Cleanup(func() {
		shortcutDesktopDirFn = oldDesktop
		shortcutExeFn = oldExe
		shortcutCreateFn = oldCreate
	})

	desktop := t.TempDir()
	shortcutDesktopDirFn = func() (string, error) { return desktop, nil }
	shortcutExeFn = func() (string, error) { return `C:\Apps\skylogin.exe`, nil }

	var got []win.ShortcutOptions
	shortcutCreateFn = func(opts win.ShortcutOptions) error {
		got = append(got, opts)
		return nil
	}

	accPath, err := createAccountDesktopShortcut("1001")
	if err != nil {
		t.Fatalf("createAccountDesktopShortcut 失败: %v", err)
	}
	grpPath, err := createGroupDesktopShortcut("g-1")
	if err != nil {
		t.Fatalf("createGroupDesktopShortcut 失败: %v", err)
	}

	if len(got) != 2 {
		t.Fatalf("应创建 2 个快捷方式，实际 %d", len(got))
	}
	if got[0].RunAsAdmin || got[1].RunAsAdmin {
		t.Fatal("桌面快捷方式不应硬写 RunAsAdmin=true（冷启动由程序自提权，热启动免 UAC 唤醒）")
	}
	if got[0].Arguments != `--launch-account "1001"` {
		t.Fatalf("账号快捷方式参数不符: %q", got[0].Arguments)
	}
	if got[1].Arguments != `--launch-group "g-1"` {
		t.Fatalf("启动组快捷方式参数不符: %q", got[1].Arguments)
	}
	if filepath.Dir(accPath) != desktop || !strings.HasSuffix(accPath, ".lnk") {
		t.Fatalf("账号快捷方式路径异常: %q", accPath)
	}
	if filepath.Dir(grpPath) != desktop || !strings.HasSuffix(grpPath, ".lnk") {
		t.Fatalf("启动组快捷方式路径异常: %q", grpPath)
	}
}

func TestUserAgreementConfigPersistence(t *testing.T) {
	dir := t.TempDir()
	oldDataDir := dataDirFn
	dataDirFn = func() string { return dir }
	t.Cleanup(func() { dataDirFn = oldDataDir })

	if isUserAgreementAccepted() {
		t.Fatal("新配置默认应未同意用户协议")
	}
	if err := acceptUserAgreement(); err != nil {
		t.Fatalf("acceptUserAgreement 失败: %v", err)
	}
	if !isUserAgreementAccepted() {
		t.Fatal("同意用户协议后必须持久化生效")
	}
	if _, err := launchAccountByKey("missing"); err == nil || strings.Contains(err.Error(), "用户协议") {
		t.Fatalf("同意后应放行校验，实际错误: %v", err)
	}
}

func groupPayloadForTest(id, name, key string) LaunchGroup {
	return LaunchGroup{
		ID:   id,
		Name: name,
		Slots: []GroupSlot{
			{AccountKey: key},
		},
	}
}

func saveGroupFromPayloadWithID(id, name, key string) error {
	list, _ := loadGroups()
	list = append(list, LaunchGroup{
		ID:    id,
		Name:  name,
		Slots: []GroupSlot{{AccountKey: key}},
	})
	return saveGroups(list)
}
