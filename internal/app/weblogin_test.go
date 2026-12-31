package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebLoginScriptHasDomainGuard(t *testing.T) {
	s := WebLoginScript()
	guard := `163\.com|netease\.com`
	guardIdx := strings.Index(s, guard)
	hookIdx := strings.Index(s, `window.__skyloginStarted`)
	if guardIdx < 0 {
		t.Fatalf("WebLoginScript 缺少 163/netease 域名守卫")
	}
	if hookIdx < 0 || guardIdx > hookIdx {
		t.Fatalf("WebLoginScript 域名守卫必须位于脚本初始化之前")
	}
}

func TestWebLoginProfileIsolationAndCleanup(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	// 1. 新建账号使用 weblogin/add，且每次打开前清理上次失败残留的脏 Cookie
	addDir := webLoginProfileDir("")
	wantAdd := filepath.Join(root, "weblogin", "add")
	if addDir != wantAdd {
		t.Fatalf("新建账号目录应为 %q，got %q", wantAdd, addDir)
	}
	dirtyFile := filepath.Join(addDir, "Network", "Cookies")
	if err := os.MkdirAll(filepath.Dir(dirtyFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dirtyFile, []byte("dirty-cookie"), 0o600); err != nil {
		t.Fatal(err)
	}

	gotAdd, err := prepareWebLoginProfile("")
	if err != nil {
		t.Fatalf("prepareWebLoginProfile(\"\") 失败: %v", err)
	}
	if gotAdd != wantAdd {
		t.Fatalf("gotAdd=%q, want=%q", gotAdd, wantAdd)
	}
	if _, err := os.Stat(dirtyFile); !os.IsNotExist(err) {
		t.Fatalf("新建登录前应清理 weblogin/add 残留文件，err=%v", err)
	}

	// 2. 登录成功后从 weblogin/add 归档到账号专属目录 weblogin/<userID>
	newCookie := filepath.Join(gotAdd, "Network", "Cookies")
	if err := os.MkdirAll(filepath.Dir(newCookie), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newCookie, []byte("user-10086-cookie"), 0o600); err != nil {
		t.Fatal(err)
	}
	adoptWebLoginProfile(gotAdd, "10086")

	userDir := webLoginProfileDir("10086")
	wantUserDir := filepath.Join(root, "weblogin", "10086")
	if userDir != wantUserDir {
		t.Fatalf("账号目录应为 %q，got %q", wantUserDir, userDir)
	}
	migrated, err := os.ReadFile(filepath.Join(userDir, "Network", "Cookies"))
	if err != nil || string(migrated) != "user-10086-cookie" {
		t.Fatalf("归档后 Cookie 内容不符: got=%q err=%v", string(migrated), err)
	}

	// 3. 指定 userID 续期/重登时保留该账号专属 Cookie（供 silenceLogin 使用），不与其它账号或根目录混用
	gotUser, err := prepareWebLoginProfile("10086")
	if err != nil {
		t.Fatalf("prepareWebLoginProfile(\"10086\") 失败: %v", err)
	}
	if gotUser != wantUserDir {
		t.Fatalf("gotUser=%q, want=%q", gotUser, wantUserDir)
	}
	preserved, err := os.ReadFile(filepath.Join(gotUser, "Network", "Cookies"))
	if err != nil || string(preserved) != "user-10086-cookie" {
		t.Fatalf("指定账号续期不应清空已有有效会话: got=%q err=%v", string(preserved), err)
	}

	// 4. 另一账号（尚未授权过）拿到自己的独立空目录，不混用 10086 的会话
	otherUser, err := prepareWebLoginProfile("20002")
	if err != nil {
		t.Fatalf("prepareWebLoginProfile(\"20002\") 失败: %v", err)
	}
	if otherUser == wantUserDir || otherUser == filepath.Join(root, "weblogin") {
		t.Fatalf("新账号不应复用其他账号或根 weblogin 目录: %q", otherUser)
	}
	if _, err := os.Stat(filepath.Join(otherUser, "Network", "Cookies")); !os.IsNotExist(err) {
		t.Fatalf("未授权过的账号目录应当为空，不应包含其他账号 Cookie")
	}
}
