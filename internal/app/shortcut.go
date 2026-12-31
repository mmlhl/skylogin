package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"skylogin/internal/win"
)

const launcherShortcutTitle = "光遇账号登录器"

var (
	shortcutDesktopDirFn = win.DesktopDir
	shortcutExeFn        = shortcutTargetExe
	shortcutCreateFn     = win.CreateShortcut
	shortcutVerifyFn     = verifyShortcutFileExists
	shortcutReadTargetFn = win.ReadShortcutTarget
)

// verifyShortcutFileExists 校验桌面快捷方式文件已真实生成且非空。
func verifyShortcutFileExists(linkPath string) bool {
	if strings.TrimSpace(linkPath) == "" {
		return false
	}
	st, err := os.Stat(linkPath)
	return err == nil && !st.IsDir() && st.Size() > 0
}

// shortcutTargetExe 返回创建桌面快捷方式时使用的可执行文件路径。
// 本地自编译开发版（未强制开启安装保护）或绿色原地运行模式下始终指向当前程序自身；托管模式下优先指向数据目录托管路径。
func shortcutTargetExe() (string, error) {
	curExe, err := osExecutableFn()
	if err != nil {
		return "", err
	}
	curExe = filepath.Clean(curExe)
	if buildNumber() <= 0 && os.Getenv("SKYLOGIN_FORCE_INSTALL") != "1" {
		return curExe, nil
	}
	if readInstallPrefs().Mode == InstallModePortable {
		return curExe, nil
	}
	managed := managedExePath()
	if sameFilePath(curExe, managed) {
		return managed, nil
	}
	if fileExists(managed) {
		return managed, nil
	}
	return curExe, nil
}

var (
	pendingShortcutMu      sync.Mutex
	pendingShortcutAccount string
	pendingShortcutGroup   string
)

// SetStartupShortcut 记录冷启动时通过桌面快捷方式传入的目标（单账号或启动组）。
func SetStartupShortcut(accountID, groupID string) {
	pendingShortcutMu.Lock()
	pendingShortcutAccount = strings.TrimSpace(accountID)
	pendingShortcutGroup = strings.TrimSpace(groupID)
	pendingShortcutMu.Unlock()
}

// triggerPendingStartupShortcut 在主服务就绪且用户已同意协议后，异步执行一次快捷方式启动。
func triggerPendingStartupShortcut() {
	if !isUserAgreementAccepted() {
		return
	}
	pendingShortcutMu.Lock()
	accID := pendingShortcutAccount
	grpID := pendingShortcutGroup
	pendingShortcutAccount = ""
	pendingShortcutGroup = ""
	pendingShortcutMu.Unlock()

	if accID == "" && grpID == "" {
		return
	}
	go func() {
		// 稍等前端/服务初始化完成，避免抢在首个 /api/state 前触发
		time.Sleep(350 * time.Millisecond)
		if grpID != "" {
			if msg, err := launchGroup(grpID); err != nil {
				logf("桌面快捷方式启动组失败（%s）: %v", grpID, err)
			} else {
				logf("桌面快捷方式启动组: %s", msg)
			}
			return
		}
		if accID != "" {
			if msg, err := launchAccountByKey(accID); err != nil {
				logf("桌面快捷方式启动账号失败（%s）: %v", accID, err)
			} else {
				logf("桌面快捷方式启动账号: %s", msg)
			}
		}
	}()
}

// launchAccountByKey 按账号键（accountKey）按配置启动单个账号（不改变列表当前选中项）。
func launchAccountByKey(accountID string) (string, error) {
	if !isUserAgreementAccepted() {
		return "", fmt.Errorf("请先阅读并同意用户协议")
	}
	key := strings.TrimSpace(accountID)
	if key == "" {
		return "", fmt.Errorf("账号标识不能为空")
	}
	accs, err := loadAccounts()
	if err != nil {
		return "", err
	}
	for _, a := range accs {
		if accountKey(a) == key {
			return launchAccount(a)
		}
	}
	return "", fmt.Errorf("找不到账号: %s", key)
}

func buildShortcutLinkPath(desktopDir, title string) string {
	safe := win.SanitizeShortcutName(title)
	return filepath.Join(desktopDir, fmt.Sprintf("光遇 - %s.lnk", safe))
}

func launcherShortcutLinkPath(desktopDir string) string {
	return filepath.Join(desktopDir, launcherShortcutTitle+".lnk")
}

// launcherDesktopShortcutInfo 检测桌面是否已存在启动器快捷方式，并返回路径、存在状态与当前指向的目标路径。
func launcherDesktopShortcutInfo() (lnkPath string, exists bool, target string) {
	desktop, err := shortcutDesktopDirFn()
	if err != nil || strings.TrimSpace(desktop) == "" {
		return "", false, ""
	}
	lnkPath = launcherShortcutLinkPath(desktop)
	if !shortcutVerifyFn(lnkPath) {
		return lnkPath, false, ""
	}
	t, err := shortcutReadTargetFn(lnkPath)
	if err != nil {
		return lnkPath, true, ""
	}
	return lnkPath, true, strings.TrimSpace(t)
}

// launcherDesktopShortcutStatus 检测桌面是否已存在启动器快捷方式，并返回期望路径与存在状态。
func launcherDesktopShortcutStatus() (string, bool) {
	p, exists, _ := launcherDesktopShortcutInfo()
	return p, exists
}

// createLauncherDesktopShortcutFor 在桌面为指定启动器路径创建快捷方式，并校验文件确实已生成。
func createLauncherDesktopShortcutFor(targetExe string) (string, error) {
	desktop, err := shortcutDesktopDirFn()
	if err != nil {
		return "", err
	}
	exe := strings.TrimSpace(targetExe)
	if exe == "" {
		exe, err = shortcutExeFn()
		if err != nil {
			return "", err
		}
	}
	linkPath := launcherShortcutLinkPath(desktop)
	err = shortcutCreateFn(win.ShortcutOptions{
		LinkPath:    linkPath,
		TargetPath:  exe,
		Arguments:   "",
		WorkingDir:  filepath.Dir(exe),
		Description: launcherShortcutTitle,
		IconPath:    exe,
		// 与账号/启动组快捷方式一致：不硬写 RunAsAdmin，冷启动由程序自提权、热启动免 UAC 唤醒。
		RunAsAdmin: false,
	})
	if err != nil {
		return "", err
	}
	if !shortcutVerifyFn(linkPath) {
		return "", fmt.Errorf("未检测到已生成的桌面快捷方式（%s），可能被安全软件拦截或桌面目录不可写", linkPath)
	}
	return linkPath, nil
}

// createLauncherDesktopShortcut 为当前运行模式的启动器创建桌面快捷方式。
func createLauncherDesktopShortcut() (string, error) {
	return createLauncherDesktopShortcutFor("")
}

// createAccountDesktopShortcut 为指定账号在桌面创建管理员权限快捷方式。
func createAccountDesktopShortcut(accountID string) (string, error) {
	key := strings.TrimSpace(accountID)
	if key == "" {
		return "", fmt.Errorf("账号标识不能为空")
	}
	accs, err := loadAccounts()
	if err != nil {
		return "", err
	}
	var found *Account
	for i := range accs {
		if accountKey(accs[i]) == key {
			found = &accs[i]
			break
		}
	}
	if found == nil {
		return "", fmt.Errorf("找不到账号: %s", key)
	}
	desktop, err := shortcutDesktopDirFn()
	if err != nil {
		return "", err
	}
	exe, err := shortcutExeFn()
	if err != nil {
		return "", err
	}
	name := displayName(*found)
	linkPath := buildShortcutLinkPath(desktop, name)
	err = shortcutCreateFn(win.ShortcutOptions{
		LinkPath:    linkPath,
		TargetPath:  exe,
		Arguments:   fmt.Sprintf(`--launch-account "%s"`, key),
		WorkingDir:  filepath.Dir(exe),
		Description: fmt.Sprintf("光遇账号登录器 - %s", name),
		IconPath:    exe,
		// 不在快捷方式强制 SLDF_RUNAS_USER：冷启动时由程序自身提权；
		// 登录器已在运行时可直接免 UAC 转发给现有实例，避免重复弹窗。
		RunAsAdmin: false,
	})
	if err != nil {
		return "", err
	}
	return linkPath, nil
}

// createGroupDesktopShortcut 为指定启动组在桌面创建管理员权限快捷方式。
func createGroupDesktopShortcut(groupID string) (string, error) {
	id := strings.TrimSpace(groupID)
	if id == "" {
		return "", fmt.Errorf("启动组标识不能为空")
	}
	list, err := loadGroups()
	if err != nil {
		return "", err
	}
	var found *LaunchGroup
	for i := range list {
		if list[i].ID == id {
			found = &list[i]
			break
		}
	}
	if found == nil {
		return "", fmt.Errorf("找不到启动组: %s", id)
	}
	desktop, err := shortcutDesktopDirFn()
	if err != nil {
		return "", err
	}
	exe, err := shortcutExeFn()
	if err != nil {
		return "", err
	}
	linkPath := buildShortcutLinkPath(desktop, found.Name)
	err = shortcutCreateFn(win.ShortcutOptions{
		LinkPath:    linkPath,
		TargetPath:  exe,
		Arguments:   fmt.Sprintf(`--launch-group "%s"`, id),
		WorkingDir:  filepath.Dir(exe),
		Description: fmt.Sprintf("光遇启动组 - %s", found.Name),
		IconPath:    exe,
		RunAsAdmin:  false,
	})
	if err != nil {
		return "", err
	}
	return linkPath, nil
}

// TryActivateRunningInstance 在提权之前先探测是否已有管理员实例在运行。
// 若存活：授权对方置前窗口；有快捷启动目标时直接转发启动，否则唤醒已有主窗口并置前。
// 返回 true 表示已接管处理，调用方可直接退出，全程不再弹 UAC。
func TryActivateRunningInstance(accountID, groupID string) bool {
	baseURL, pid, err := readCtlEndpointWithTimeout(500 * time.Millisecond)
	if err != nil {
		return false
	}
	if pid > 0 {
		win.AllowSetForegroundWindow(uint32(pid))
	}
	acc := strings.TrimSpace(accountID)
	grp := strings.TrimSpace(groupID)
	if acc != "" || grp != "" {
		if err := DispatchShortcutLaunch(acc, grp); err == nil {
			return true
		}
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Post(ctlURL(baseURL, "/api/window"), "application/json", strings.NewReader(`{"action":"focus"}`))
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<12))
	_ = resp.Body.Close()
	return true
}

// DispatchShortcutLaunch 向运行中的管理员登录器实例转发桌面快捷方式启动请求。
func DispatchShortcutLaunch(accountID, groupID string) error {
	baseURL, _, err := readCtlEndpoint()
	if err != nil {
		return err
	}
	var path string
	var body any
	switch {
	case strings.TrimSpace(groupID) != "":
		path = "/api/groups/launch"
		body = map[string]string{"id": strings.TrimSpace(groupID)}
	case strings.TrimSpace(accountID) != "":
		path = "/api/accounts/launch"
		body = map[string]string{"id": strings.TrimSpace(accountID)}
	default:
		return fmt.Errorf("未指定快捷启动目标")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Post(ctlURL(baseURL, path), "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var out struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return fmt.Errorf("解析应答失败: %w", err)
	}
	if !out.OK {
		if out.Message == "" {
			out.Message = "快捷启动失败"
		}
		return fmt.Errorf("%s", out.Message)
	}
	return nil
}
