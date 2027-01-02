package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"skylogin/internal/device"
	"skylogin/internal/fever"
	"skylogin/internal/protocol"
	"skylogin/internal/release"
)

// Version 是版本号，发布构建时用链接参数注入：
//
//	go build -ldflags "-X skylogin/internal/app.Version=1.2.0 ..."
//
// 不注入时（本地开发构建）用 debug.ReadBuildInfo 动态取：
// 版本 = 基础版本号 + "-<git短哈希>"，构建时间 = 提交时间——规范且能对上是哪份代码。
// 发布构建由 CI 通过链接参数注入，两者互不干扰。
var Version = "1.0.0"

// Build 是 CI 注入的构建号（run_number），本地构建为 0；BuildTime 同理。
// 更新检查按 Build 与云端比较：0 = 开发版，启动时不做自动检查。
var (
	Build     = "0"
	BuildTime = ""
)

func init() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}
	Version, Build, BuildTime = applyBuildInfo(Version, Build, BuildTime, info)
}

// applyBuildInfo 用构建信息补齐版本号、构建号、构建时间。
//
// 关键：CI 注入的构建号必须原样保留。构建机在 git 仓库里构建时，Go 会把
// vcs.revision 一起嵌进来；如果拿它无条件覆盖 Build，发布版就会变成
// "dev-xxxx"，buildNumber() 解析失败的 0 会让更新检查把它当成开发版跳过——
// 表现就是"装了新版，旧版打开却不提示更新"。
func applyBuildInfo(version, build, buildTime string, info *debug.BuildInfo) (string, string, string) {
	if info == nil {
		return version, build, buildTime
	}
	if version == "1.0.0" && info.Main.Version != "" && info.Main.Version != "(devel)" {
		version = normalizeVersion(info.Main.Version)
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			// 只有本机构建（没注入构建号）才用提交哈希兜底展示
			if build == "0" && len(s.Value) >= 7 {
				build = "dev-" + s.Value[:7]
			}
		case "vcs.time":
			if buildTime == "" && s.Value != "" {
				buildTime = s.Value
			}
		}
	}
	return version, build, buildTime
}

// Go 伪版本的两种形态：
//
//	1.6.2-0.20261110110731-f342dcfbcae5    tag 之后构建（带预发布号 0.）
//	0.0.0-20261110110731-f342dcfbcae5      仓库里一个 tag 都没有
var (
	pseudoWithPre = regexp.MustCompile(`^(.+?)-0\.\d{14}-[0-9a-f]{12}$`)
	pseudoNoPre   = regexp.MustCompile(`^(.+?)-\d{14}-[0-9a-f]{12}$`)
)

// normalizeVersion 把 Go 的模块版本整理成给人看的形式。
//
// 本地构建时 Main.Version 是 Go 算出来的伪版本：
//
//	v1.6.2-0.20261110110731-f342dcfbcae5
//
// 又长又难读，而且 commit 在 Build 里已经有了（dev-f342dcf），
// 日志里会重复两遍。整理成：
//
//	1.6.2+dev      tag 之后的自定义构建
//	1.6.1          正好在 tag 上
//	dev            仓库里一个 tag 都没有
func normalizeVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	// Go 会在工作区不干净时追加 +dirty。先摘掉，否则正则匹配不到结尾的哈希。
	dirty := strings.Contains(v, "+dirty")
	if i := strings.Index(v, "+"); i >= 0 {
		v = v[:i]
	}
	base := ""
	switch {
	case pseudoWithPre.MatchString(v):
		base = pseudoWithPre.FindStringSubmatch(v)[1]
	case pseudoNoPre.MatchString(v):
		base = pseudoNoPre.FindStringSubmatch(v)[1]
	default:
		// 不是伪版本（正好在 tag 上）：原样返回
		if dirty {
			return v + "+dirty"
		}
		return v
	}
	if base == "0.0.0" {
		if dirty {
			return "dev.dirty"
		}
		return "dev"
	}
	if dirty {
		return base + "+dev.dirty"
	}
	return base + "+dev"
}

// setReleaseState 记录公告已读序号 / 被忽略的更新构建号 / 待更新的构建号。
//
// 走 updateConfig 而不是"读整份 → 改三个字段 → 整份写回"：公告被标记已读
// 和窗口尺寸被保存常常前后脚发生，整份覆盖会把对方刚写的字段吞掉。
func setReleaseState(annSeen, dismissedBuild, pendingBuild int) error {
	return updateConfig(func(c *Config) error {
		c.ReleaseAnnSeen = annSeen
		c.UpdateDismissedBuild = dismissedBuild
		c.UpdatePendingBuild = pendingBuild
		return nil
	})
}

func isUserAgreementAccepted() bool {
	return loadConfig().UserAgreementAccepted()
}

func acceptUserAgreement() error {
	if err := updateConfig(func(c *Config) error {
		c.AgreementAcceptedVersion = CurrentAgreementVersion
		return nil
	}); err != nil {
		return err
	}
	triggerPendingStartupShortcut()
	return nil
}

// buildNumber 把注入的构建号转成整数（本地未注入时 0 = 开发版，不做自动检查）。
func buildNumber() int {
	n, _ := strconv.Atoi(Build)
	return n
}

// RepoURL 是项目地址。
const RepoURL = "https://github.com/mmlhl/skylogin"

// settingsView 给界面用的设置快照。
func settingsView() map[string]any {
	c := loadConfig()
	mp := mpayDebug()
	exe := c.SkyExe
	auto := false
	if !fileExists(exe) {
		if p, err := findSkyFn(); err == nil {
			exe = p
			auto = c.SkyExe == ""
		}
	}
	found := fileExists(exe)
	return map[string]any{
		"skyExe":          exe,
		"skyFound":        found,
		"skyAuto":         auto,
		"deviceId":        deviceIDForUI(),
		"deviceIdSet":     true,
		"deviceIdSource":  deviceIDSource(),
		"deviceInfo":      deviceInfoForUI(),
		"closeLauncher":   c.CloseLauncherEnabled(),
		"accountTagOrder": normalizeTagOrder(c.AccountTagOrder),
		"railWidth":       c.RailWidth,
		"appBuild":        Build,
		"appBuildTime":    BuildTime,
		"release": map[string]any{
			"github":            release.GitHubURL,
			"trustedRepo":       release.TrustedRepo,
			"provenanceEnabled": release.ProvenanceEnabled(),
			"managedPath":       managedExePath(),
		},
		"maskTitles":       maskEnabled(),
		"releaseAnnSeen":   c.ReleaseAnnSeen,
		"updateDismissed":   c.UpdateDismissedBuild,
		"updatePending":     c.UpdatePendingBuild,
		"agreementAccepted": c.UserAgreementAccepted(),
		"agreementVersion":  CurrentAgreementVersion,
		"mirrorDir":           fever.MirrorRoot(exe, c.MirrorDir),
		"mirrorDefault":       fever.DefaultMirrorRoot(exe),
		"mirrorSameVolume":    fever.SameVolume(fever.MirrorRoot(exe, c.MirrorDir), filepath.Dir(exe)),
		"mirrorSizeText":      fever.HumanSize(mirrorLogicalSize(exe)),
		"autoSaveScreenshots": c.AutoSaveScreenshotsEnabled(),
		"screenshotDir":       effectiveScreenshotDir(c.ScreenshotDir),
		"screenshotDefault":   defaultScreenshotDir(),
		"screenshotCustom":    strings.TrimSpace(c.ScreenshotDir) != "",
		"multiQualityMode": c.MultiQualityMode,
		"multiQualityFps":  c.MultiQualityFps,
		"mouseArbiter":     c.MouseArbiterEnabled,
		"mouseArbiterMin":  c.MouseArbiterMin,
		"autoEnterPlay":    c.AutoEnterPlayEnabled(),
		"multiAutoEnter":   c.MultiAutoEnterEnabled(),
		"autoEnterSlotMs":  int(c.AutoEnterSlot().Milliseconds()),
		"smallWindow":      c.SmallWindowEnabled(),
		"smallWindowMinW":  c.SmallWindowFloorW(),
		"smallWindowMinH":  c.SmallWindowFloorH(),
		"containerFrame":   c.ContainerFrameEnabled(),
		"dataDir":          dataDir(),
		"version":          Version,
		"repo":             RepoURL,
		"goVersion":        runtime.Version(),
		"protocol":         protocolSource(),
		"mpayDebug": map[string]any{
			"dll":        mp.DLL,
			"game":       mp.Game,
			"skipLogout": mp.SkipLogout,
			"dataPath":   mp.DataPath,
		},
	}
}

// applySettings 保存界面上改动的设置；传 nil 表示不改这一项。
func applySettings(skyExe, deviceID, mirrorDir *string, closeLauncher *bool, multiQuality *string, multiFps *int, mouseArbiter *bool, arbiterMin *int, autoEnterPlay *bool, multiAutoEnter *bool, autoEnterSlotMs *int, smallWindow *bool, smallMinW, smallMinH *int, containerFrame *bool, autoSaveScreenshots *bool, screenshotDir *string) error {
	err := updateConfig(func(c *Config) error {
		if skyExe != nil {
			p := *skyExe
			if p != "" {
				if _, err := os.Stat(p); err != nil {
					return fmt.Errorf("这个路径不存在: %s", p)
				}
				if filepath.Base(p) != "sky.exe" {
					return errors.New("请选择 sky.exe（光遇主程序）")
				}
			}
			c.SkyExe = p
		}
		if deviceID != nil {
			c.MpayDeviceID = *deviceID
		}
		if mirrorDir != nil {
			v := strings.TrimSpace(*mirrorDir)
			if v == "" {
				c.MirrorDir = "" // 空 = 回到默认（游戏盘根目录）
			} else {
				sky := c.SkyExe
				if sky == "" {
					sky = resolveSkyPath()
				}
				if sky == "" {
					return errors.New("还没设置游戏路径，请先选择 sky.exe")
				}
				// 硬链接只能在同一磁盘内建立；跨盘会退化成复制（多占好几 GB）
				if !fever.SameVolume(v, filepath.Dir(sky)) {
					return fmt.Errorf("多开目录必须和游戏在同一个磁盘（游戏在 %s）", filepath.VolumeName(filepath.Dir(sky)))
				}
				// 只接受空目录或还不存在的目录，避免动到用户已有的文件
				if entries, err := os.ReadDir(v); err == nil && len(entries) > 0 {
					return errors.New("多开目录必须是空文件夹（里面已有文件的话请换一个）")
				}
				c.MirrorDir = v
			}
		}
		if closeLauncher != nil {
			c.CloseLauncher = closeLauncher
		}
		if multiQuality != nil {
			c.MultiQualityMode = strings.TrimSpace(*multiQuality)
		}
		if mouseArbiter != nil {
			c.MouseArbiterEnabled = *mouseArbiter
		}
		if arbiterMin != nil {
			c.MouseArbiterMin = *arbiterMin
		}
		if mouseArbiter != nil || arbiterMin != nil {
			SyncMouseGuardConfig(c.MouseArbiterEnabled, c.MouseArbiterMin)
		}
		if multiFps != nil {
			if *multiFps < 0 {
				*multiFps = 0
			}
			c.MultiQualityFps = *multiFps
		}
		if autoEnterPlay != nil {
			c.AutoEnterPlay = autoEnterPlay
		}
		if multiAutoEnter != nil {
			c.MultiAutoEnter = multiAutoEnter
		}
		if autoEnterSlotMs != nil {
			v := *autoEnterSlotMs
			if v < 1000 {
				v = 1000
			}
			if v > 30000 {
				v = 30000
			}
			c.AutoEnterSlotMs = v
		}
		if autoSaveScreenshots != nil {
			c.AutoSaveScreenshots = autoSaveScreenshots
		}
		if screenshotDir != nil {
			v := strings.TrimSpace(*screenshotDir)
			if v == "" {
				c.ScreenshotDir = "" // 空 = 恢复默认（用户图片\sky）
			} else {
				sky := c.SkyExe
				if sky == "" {
					sky = resolveSkyPath()
				}
				mirrorRoot := fever.MirrorRoot(sky, c.MirrorDir)
				if err := validateScreenshotDir(v, sky, mirrorRoot); err != nil {
					return err
				}
				c.ScreenshotDir = filepath.Clean(v)
			}
		}
		if smallWindow != nil {
			c.SmallWindow = smallWindow
		}
		if smallMinW != nil {
			c.SmallWindowMinW = *smallMinW
		}
		if smallMinH != nil {
			c.SmallWindowMinH = *smallMinH
		}
		if containerFrame != nil {
			c.ContainerFrame = containerFrame
		}
		return nil
	})
	if err == nil {
		// 下限变了要立刻推给 win 层，下一次排列/预览就用新值
		syncSmallWindowFloor()
		if smallWindow != nil || containerFrame != nil {
			// 容器开关与小窗口联动即时生效：开=给现有客户端套框，关=解框恢复标题栏
			syncContainerFrames()
			if loadConfig().ContainerFrameEnabled() {
				wrapFramesFor(runningPids())
			} else {
				unwrapAllFrames()
			}
		}
	}
	return err
}

// cleanupOptions 是"清理工具数据"里勾选的项。
type cleanupOptions struct {
	Accounts bool `json:"accounts"`
	Cache    bool `json:"cache"`
	Logs     bool `json:"logs"`
}

const pendingWebViewCleanupFile = ".cleanup_webview_on_exit"

var (
	explorerStartFn = func(cmd *exec.Cmd) error { return cmd.Start() }
	cleanupSkyExeFn = resolveSkyPath
	cleanupLiveFn   = liveClients
)

// isDirEmpty 判断目录是否为空（不含任何子项）。
func isDirEmpty(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}

// removeDirBestEffort 尽力删除目录中的所有未锁定文件与空子目录。
// Windows 上主窗口 WebView2 运行期间部分缓存文件会被独占锁住；逐个清理并在遇锁时继续，
// 避免单个文件 Access Denied 导致整个清理中断。
func removeDirBestEffort(dir string) (removedAny bool, remainingLocked bool) {
	if _, err := os.Stat(dir); err != nil {
		return false, false
	}
	if err := os.RemoveAll(dir); err == nil {
		return true, false
	}
	var dirs []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			remainingLocked = true
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if err := os.Remove(p); err == nil {
			removedAny = true
		} else {
			remainingLocked = true
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Remove(dirs[i]); err == nil {
			removedAny = true
		} else if _, stErr := os.Stat(dirs[i]); stErr == nil {
			remainingLocked = true
		}
	}
	return removedAny, remainingLocked
}

func markPendingWebViewCleanup() {
	_ = os.WriteFile(filepath.Join(dataDir(), pendingWebViewCleanupFile), []byte("1"), 0o600)
}

// flushPendingWebViewCleanup 在主窗口 WebView2 尚未打开或刚刚退出后，补清上次遗留的锁定缓存目录。
func flushPendingWebViewCleanup() {
	dir := dataDir()
	marker := filepath.Join(dir, pendingWebViewCleanupFile)
	if _, err := os.Stat(marker); err != nil {
		return
	}
	stillLocked := false
	for _, name := range []string{"webview", "webview-dock"} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			if err := os.RemoveAll(p); err != nil {
				stillLocked = true
			}
		}
	}
	if !stillLocked {
		_ = os.Remove(marker)
	}
}

// cleanupData 按勾选删除本地数据，返回删掉的条目说明。
func cleanupData(o cleanupOptions) ([]string, error) {
	if !o.Accounts && !o.Cache && !o.Logs {
		return nil, errors.New("没有选择要清理的内容")
	}
	dir := dataDir()
	var done []string

	if o.Accounts {
		for _, f := range []string{
			"accounts.json",
			"groups.json",
			"current.txt",
			"last_scan.json",
			"devices.json",
			"sdk_device.json",
			"huawei_device.json",
			"android.json",
			"phone_devices.json",
			"s4399_device.json",
			"hostslots.json",
			"channel_login_slots.json",
			"netease_slots.json",
		} {
			if err := os.Remove(filepath.Join(dir, f)); err == nil {
				done = append(done, f)
			}
		}
		legacyBak := filepath.Join(dir, device.LegacyBackupDir)
		if _, err := os.Stat(legacyBak); err == nil {
			if err := os.RemoveAll(legacyBak); err == nil {
				done = append(done, device.LegacyBackupDir)
			}
		}
		if err := os.Remove(configPath()); err == nil {
			done = append(done, "config.json")
		}
		profilesDir := filepath.Join(dir, "profiles")
		if _, err := os.Stat(profilesDir); err == nil {
			if err := os.RemoveAll(profilesDir); err == nil {
				done = append(done, "账号独立游戏设置")
			}
		}
	}

	if o.Cache {
		for _, item := range []struct {
			name  string
			label string
		}{
			{name: "weblogin", label: "网页登录缓存"},
			{name: "webview-dock", label: "容器缓存"},
			{name: "qr", label: "二维码缓存"},
		} {
			p := filepath.Join(dir, item.name)
			if _, err := os.Stat(p); err != nil {
				continue
			}
			removed, locked := removeDirBestEffort(p)
			if locked {
				markPendingWebViewCleanup()
				done = append(done, item.label+"（剩余占用文件将在退出时自动清除）")
			} else if removed {
				done = append(done, item.label)
			}
		}

		webviewDir := filepath.Join(dir, "webview")
		if _, err := os.Stat(webviewDir); err == nil {
			removed, locked := removeDirBestEffort(webviewDir)
			if locked {
				markPendingWebViewCleanup()
				done = append(done, "webview 缓存（剩余占用文件将在退出时自动清除）")
			} else if removed {
				done = append(done, "webview 缓存")
			}
		}

		if cleanupLiveFn() == 0 {
			if sky := cleanupSkyExeFn(); sky != "" {
				root := fever.MirrorRoot(sky, loadConfig().MirrorDir)
				if _, err := os.Stat(root); err == nil {
					prepareMirrorsForCleanup(sky, root, nil)
					restoreAllShims(sky, root)
					fever.RemoveMirrors(sky, root)
					if _, err := os.Stat(root); os.IsNotExist(err) || isDirEmpty(root) {
						done = append(done, "多开临时镜像")
					}
				}
			}
		}
	}

	if o.Logs {
		logMu.Lock()
		var removedLogs []string
		for _, f := range []string{"log.txt", "log.old.txt", "log.sanitized"} {
			if err := os.Remove(filepath.Join(dir, f)); err == nil {
				removedLogs = append(removedLogs, f)
			}
		}
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				if strings.EqualFold(filepath.Ext(name), ".log") {
					if err := os.Remove(filepath.Join(dir, name)); err == nil {
						removedLogs = append(removedLogs, name)
					}
				}
			}
		}
		logMu.Unlock()
		if len(removedLogs) > 0 {
			done = append(done, fmt.Sprintf("日志文件（%d 个）", len(removedLogs)))
		}
	}

	return done, nil
}

// buildExplorerCommand 构造资源管理器命令。
// 绝不能设 HideWindow: true（会把 explorer.exe 的启动窗口隐藏），
// 选文件时用 CmdLine 原样拼 `/select,"<path>"` 避免 Go 转义把引号加到 /select, 前面。
func buildExplorerCommand(target string, selectFile bool) *exec.Cmd {
	clean := filepath.Clean(target)
	if selectFile {
		cmd := exec.Command("explorer.exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CmdLine: fmt.Sprintf(`explorer.exe /select,"%s"`, clean),
		}
		return cmd
	}
	return exec.Command("explorer.exe", clean)
}

func openPathInExplorer(target string, selectFile bool) error {
	_ = os.MkdirAll(dataDir(), 0o755)
	return explorerStartFn(buildExplorerCommand(target, selectFile))
}

// openLogFile 在资源管理器里定位日志文件；没有日志就打开数据目录。
func openLogFile() error {
	logPath := filepath.Join(dataDir(), "log.txt")
	if _, err := os.Stat(logPath); err == nil {
		return openPathInExplorer(logPath, true)
	}
	return openPathInExplorer(dataDir(), false)
}

// revealInExplorer 在资源管理器里选中一个文件。
func revealInExplorer(path string) error {
	return openPathInExplorer(path, true)
}

// fileExists 判断路径是不是一个存在的文件。
func fileExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// protocolSource 说明协议参数的来源，方便排查"为什么参数不对"。
func protocolSource() string {
	p := protocol.Get()
	if p.UpdatedAt != "" {
		return "远程配置 " + p.UpdatedAt
	}
	if fileExists(filepath.Join(dataDir(), "protocol.json")) {
		return "本地缓存"
	}
	return "内置默认"
}

// mirrorLogicalSize 缓存游戏目录的逻辑大小：/api/state 每秒轮询一次，
// 每次去遍历几千个文件太浪费。
var (
	mirrorSizeMu   sync.Mutex
	mirrorSizePath string
	mirrorSizeVal  int64
)

func mirrorLogicalSize(skyExe string) int64 {
	dir := filepath.Dir(skyExe)
	mirrorSizeMu.Lock()
	defer mirrorSizeMu.Unlock()
	if mirrorSizePath == dir && mirrorSizeVal > 0 {
		return mirrorSizeVal
	}
	mirrorSizeVal = fever.DirLogicalSize(dir)
	mirrorSizePath = dir
	return mirrorSizeVal
}

// buildTimeText 返回 exe 的构建时间（就是文件修改时间）。
//
// 界面上显示出来，用户一眼能确认自己跑的是不是刚构建的那个版本——
// 之前换 exe 时踩过"以为重启了、其实还是旧进程"的坑。
func buildTimeText() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	st, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	return st.ModTime().Format("01-02 15:04")
}
