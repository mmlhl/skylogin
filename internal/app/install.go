package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"skylogin/internal/release"
	"skylogin/internal/win"
)

// 运行模式与版本冲突处理偏好常量。
const (
	InstallModeAuto     = ""         // 尚未选择（首次外部启动时询问一次）
	InstallModeManaged  = "managed"  // 托管到数据目录 <DataDir>\bin\skylogin.exe
	InstallModePortable = "portable" // 纯绿色原地运行
)

const (
	ConflictActionAsk           = ""               // 每次询问
	ConflictActionLaunchManaged = "launch_managed" // 启动旧版时直接拉起数据目录最新版
	ConflictActionAutoReplace   = "auto_replace"   // 启动更高且通过正版校验的新版时自动替换
)

// InstallPrefs 记录用户的运行方式偏好与版本冲突记住动作。
type InstallPrefs struct {
	Mode        string `json:"mode,omitempty"`
	OlderAction string `json:"older_action,omitempty"`
	NewerAction string `json:"newer_action,omitempty"`
}

// InstallMeta 记录数据目录中托管可执行文件的版本与官方正版构建溯源元数据。
type InstallMeta struct {
	Version           string `json:"version"`
	Build             int    `json:"build"`
	BuildTime         string `json:"build_time"`
	SHA256            string `json:"sha256"`
	TrustedRepo       string `json:"trusted_repo,omitempty"`
	ProvenanceStatus  string `json:"provenance_status,omitempty"`
	ProvenanceSummary string `json:"provenance_summary,omitempty"`
	CommitSHA         string `json:"commit_sha,omitempty"`
	RunURL            string `json:"run_url,omitempty"`
	InstalledAt       string `json:"installed_at"`
	WasOfficialOrigin bool   `json:"was_official_origin"`
}

var (
	appDownloader = release.NewDownloader()

	provMu            sync.Mutex
	cachedProv        *release.ProvenanceResult
	cachedProvChecked bool

	osExecutableFn          = os.Executable
	installLaunchDetachedFn = win.LaunchDetached
	installReleaseLockFn    = win.ReleaseSingleInstance
	installExitFn           = os.Exit
	installAfterFuncFn      = time.AfterFunc
)

func managedBinDir() string {
	return filepath.Join(dataDir(), "bin")
}

func managedExePath() string {
	return filepath.Join(managedBinDir(), "skylogin.exe")
}

func managedMetaPath() string {
	return filepath.Join(managedBinDir(), "install.json")
}

func managedBundlePath() string {
	return filepath.Join(managedBinDir(), "skylogin.exe.sigstore.json")
}

func installPrefsPath() string {
	return filepath.Join(dataDir(), "install_prefs.json")
}

func readInstallPrefs() InstallPrefs {
	b, err := os.ReadFile(installPrefsPath())
	if err != nil {
		return InstallPrefs{}
	}
	var p InstallPrefs
	if err := json.Unmarshal(b, &p); err != nil {
		return InstallPrefs{}
	}
	return p
}

func writeInstallPrefs(p InstallPrefs) error {
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(installPrefsPath(), b)
}

// sameFilePath 比较两个文件路径是否指向同一位置（Windows 下忽略大小写并规范化绝对路径）。
func sameFilePath(a, b string) bool {
	na := normalizeFilePath(a)
	nb := normalizeFilePath(b)
	if na == "" || nb == "" {
		return false
	}
	return strings.EqualFold(na, nb)
}

func normalizeFilePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	} else if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return filepath.Clean(p)
}

// IsVolatileLaunchDir 判断启动目录（或可执行文件路径）是否位于易被清理的临时/下载目录。
func IsVolatileLaunchDir(dir string) bool {
	p := strings.TrimSpace(dir)
	if p == "" || p == "." {
		return false
	}
	if strings.HasSuffix(strings.ToLower(p), ".exe") {
		p = filepath.Dir(p)
	}
	p = filepath.Clean(p)
	if p == "" || p == "." {
		return false
	}
	norm := strings.ToLower(strings.ReplaceAll(p, "/", `\`))

	// 检查系统 Temp 目录（含 8.3 短路径解析后的路径）前缀
	if rawTmp := strings.TrimSpace(os.TempDir()); rawTmp != "" {
		tmpNorm := strings.ToLower(strings.ReplaceAll(filepath.Clean(rawTmp), "/", `\`))
		if tmpNorm != "" && (norm == tmpNorm || strings.HasPrefix(norm, strings.TrimRight(tmpNorm, `\`)+`\`)) {
			return true
		}
		if resolvedTmp, err := filepath.EvalSymlinks(rawTmp); err == nil {
			rtNorm := strings.ToLower(strings.ReplaceAll(filepath.Clean(resolvedTmp), "/", `\`))
			if rtNorm != "" && (norm == rtNorm || strings.HasPrefix(norm, strings.TrimRight(rtNorm, `\`)+`\`)) {
				return true
			}
		}
	}

	candidates := []string{norm}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		rNorm := strings.ToLower(strings.ReplaceAll(filepath.Clean(resolved), "/", `\`))
		if rNorm != norm {
			candidates = append(candidates, rNorm)
		}
	}

	volatileTokens := []string{
		`\appdata\local\temp`,
		`\windows\temp`,
		`\downloads`,
		`\rar$`,
		`\7zo`,
		`\bz_temp`,
		`\inetcache`,
	}
	for _, cand := range candidates {
		for _, tok := range volatileTokens {
			if strings.Contains(cand, tok) {
				return true
			}
		}
	}
	return false
}

// PrintVersionJSON 输出当前可执行文件的版本与构建元信息 JSON 到标准输出（供外部版本探测使用）。
func PrintVersionJSON() {
	payload := map[string]any{
		"version":            Version,
		"build":              Build,
		"build_num":          buildNumber(),
		"build_time":         BuildTime,
		"trusted_repo":       release.TrustedRepo,
		"provenance_enabled": release.ProvenanceEnabled(),
	}
	b, err := json.Marshal(payload)
	if err != nil {
		fmt.Println(`{}`)
		return
	}
	fmt.Println(string(b))
}

func probeExeVersion(exePath string) (version string, buildNum int, buildTime string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exePath, "--version-json")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return "", 0, ""
	}
	var parsed struct {
		Version   string `json:"version"`
		BuildNum  int    `json:"build_num"`
		BuildTime string `json:"build_time"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return "", 0, ""
	}
	return strings.TrimSpace(parsed.Version), parsed.BuildNum, strings.TrimSpace(parsed.BuildTime)
}

func readInstallMeta() (*InstallMeta, error) {
	b, err := os.ReadFile(managedMetaPath())
	if err != nil {
		return nil, err
	}
	var meta InstallMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

func writeInstallMeta(meta InstallMeta) error {
	if err := os.MkdirAll(managedBinDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(managedMetaPath(), b)
}

func copyFileAtomic(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + ".tmp"
	_ = os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func moveFileAtomic(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// 跨盘符（例如便携版位于 D:\ 而暂存目录在 C:\）时 os.Rename 会失败，回退为原子复制后删除源文件。
	if err := copyFileAtomic(src, dst); err != nil {
		return err
	}
	_ = os.Remove(src)
	return nil
}

func syncEnvFileIfPresent(srcExe string) {
	srcEnv := filepath.Join(filepath.Dir(srcExe), EnvFileName)
	dstEnv := filepath.Join(managedBinDir(), EnvFileName)
	if fileExists(srcEnv) && !fileExists(dstEnv) {
		_ = copyFileAtomic(srcEnv, dstEnv)
	}
}

func cleanupStaleOldExe(exePath string) {
	if strings.TrimSpace(exePath) == "" {
		return
	}
	oldPath := exePath + ".old"
	for attempt := 0; attempt < 5; attempt++ {
		if !fileExists(oldPath) {
			return
		}
		if err := os.Remove(oldPath); err == nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func cleanupStaleBinFiles() {
	dir := managedBinDir()
	targets := []string{
		filepath.Join(dir, "skylogin.exe.old"),
		filepath.Join(dir, "skylogin.exe.download"),
		filepath.Join(dir, "skylogin.exe.new"),
	}
	for attempt := 0; attempt < 5; attempt++ {
		allGone := true
		for _, p := range targets {
			if fileExists(p) {
				if err := os.Remove(p); err != nil {
					allGone = false
				}
			}
		}
		if allGone {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func syncManagedInstallMeta(curExe string) {
	curSHA, _, err := release.FileSHA256(curExe)
	if err != nil {
		return
	}
	meta, metaErr := readInstallMeta()
	if metaErr == nil && strings.EqualFold(meta.SHA256, curSHA) {
		if meta.Version == Version && meta.Build == buildNumber() && meta.BuildTime == BuildTime && meta.TrustedRepo == release.TrustedRepo {
			return
		}
		meta.Version = Version
		meta.Build = buildNumber()
		meta.BuildTime = BuildTime
		meta.TrustedRepo = release.TrustedRepo
		if meta.InstalledAt == "" {
			meta.InstalledAt = time.Now().UTC().Format(time.RFC3339)
		}
		_ = writeInstallMeta(*meta)
		return
	}
	_ = writeInstallMeta(InstallMeta{
		Version:           Version,
		Build:             buildNumber(),
		BuildTime:         BuildTime,
		SHA256:            curSHA,
		TrustedRepo:       release.TrustedRepo,
		InstalledAt:       time.Now().UTC().Format(time.RFC3339),
		WasOfficialOrigin: false,
	})
}

func hasNoInstallArg(rawArgs []string) bool {
	for _, arg := range rawArgs {
		if arg == "--no-install" || arg == "-no-install" || strings.HasPrefix(arg, "--no-install=") {
			return true
		}
	}
	return false
}

// HasDifferentManagedVersion 检测当前外部 exe 是否与数据目录已有托管版本不同（且未禁用自安装）。
// 用于在已有旧版实例常驻托盘时，仍允许用户双击新下载的外部 exe 弹出版本替换确认，而不是静默唤醒旧窗口。
func HasDifferentManagedVersion(rawArgs []string) bool {
	if os.Getenv("SKYLOGIN_NO_INSTALL") == "1" || hasNoInstallArg(rawArgs) {
		return false
	}
	if buildNumber() <= 0 && os.Getenv("SKYLOGIN_FORCE_INSTALL") != "1" {
		return false
	}
	if readInstallPrefs().Mode == InstallModePortable {
		return false
	}
	curExe, err := os.Executable()
	if err != nil {
		return false
	}
	managed := managedExePath()
	if sameFilePath(curExe, managed) || !fileExists(managed) {
		return false
	}
	curSHA, _, err1 := release.FileSHA256(curExe)
	managedSHA, _, err2 := release.FileSHA256(managed)
	if err1 != nil || err2 != nil {
		return false
	}
	return !strings.EqualFold(curSHA, managedSHA)
}

func requestRunningInstanceQuit() {
	baseURL, _, err := readCtlEndpointWithTimeout(400 * time.Millisecond)
	if err != nil || baseURL == "" {
		return
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Post(baseURL+"/api/app/quit", "application/json", strings.NewReader(`{}`))
	if err == nil {
		_ = resp.Body.Close()
	}
	// 等待旧进程释放单实例锁与 ctl.json（最多 2 秒）
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, pingErr := readCtlEndpointWithTimeout(200 * time.Millisecond); pingErr != nil {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func copyFirstManagedExe(curExe, curSHA, managed string) error {
	if err := copyFileAtomic(curExe, managed); err != nil {
		return err
	}
	syncEnvFileIfPresent(curExe)
	wasOfficial := false
	if sidecar := curExe + ".sigstore.json"; fileExists(sidecar) {
		if b, readErr := os.ReadFile(sidecar); readErr == nil && len(b) > 0 {
			if prov := release.VerifyBundleBytes(b, curSHA); prov.Status == release.ProvenanceVerified {
				_ = writeFileAtomic(managedBundlePath(), b)
				wasOfficial = true
			}
		}
	}
	_ = writeInstallMeta(InstallMeta{
		Version:           Version,
		Build:             buildNumber(),
		BuildTime:         BuildTime,
		SHA256:            curSHA,
		TrustedRepo:       release.TrustedRepo,
		InstalledAt:       time.Now().UTC().Format(time.RFC3339),
		WasOfficialOrigin: wasOfficial,
	})
	return nil
}

func replaceManagedExe(curExe, curSHA, managed string, incomingProv release.ProvenanceResult, incomingBundle []byte) error {
	// 若旧托管实例正在托盘运行，先礼貌请求其退出再替换并启动新版本。
	requestRunningInstanceQuit()
	oldPath := managed + ".old"
	_ = os.Remove(oldPath)
	hadManaged := fileExists(managed)
	if hadManaged {
		if err := os.Rename(managed, oldPath); err != nil {
			return fmt.Errorf("备份固定位置旧版本失败: %w", err)
		}
	}
	if err := copyFileAtomic(curExe, managed); err != nil {
		if hadManaged {
			_ = os.Rename(oldPath, managed)
		}
		return fmt.Errorf("替换固定位置版本失败: %w", err)
	}
	if incomingProv.Status == release.ProvenanceVerified && len(incomingBundle) > 0 {
		_ = writeFileAtomic(managedBundlePath(), incomingBundle)
	} else {
		_ = os.Remove(managedBundlePath())
	}
	_ = writeInstallMeta(InstallMeta{
		Version:           Version,
		Build:             buildNumber(),
		BuildTime:         BuildTime,
		SHA256:            curSHA,
		TrustedRepo:       release.TrustedRepo,
		ProvenanceStatus:  string(incomingProv.Status),
		ProvenanceSummary: incomingProv.Summary,
		CommitSHA:         incomingProv.CommitSHA,
		RunURL:            incomingProv.RunURL,
		InstalledAt:       time.Now().UTC().Format(time.RFC3339),
		WasOfficialOrigin: incomingProv.Status == release.ProvenanceVerified,
	})
	syncEnvFileIfPresent(curExe)
	return nil
}

func launchManagedOrFocus(managed string, rawArgs []string, allowWakeRunning bool) bool {
	if allowWakeRunning && TryActivateRunningInstance("", "") {
		return true
	}
	if err := win.LaunchDetached(managed, rawArgs, managedBinDir()); err != nil {
		logf("拉起数据目录托管版本失败: %v", err)
		return false
	}
	return true
}

// EnsureManagedInstall 确保正式发布版按用户偏好的模式运行（托管到数据目录或纯绿色原地运行）。
// 返回 true 表示调用方（main）应立即退出（已拉起托管版本或用户取消启动）；返回 false 表示继续当前进程启动。
func EnsureManagedInstall(rawArgs []string) bool {
	if os.Getenv("SKYLOGIN_NO_INSTALL") == "1" || hasNoInstallArg(rawArgs) {
		return false
	}
	if buildNumber() <= 0 && os.Getenv("SKYLOGIN_FORCE_INSTALL") != "1" {
		if curExe, exeErr := os.Executable(); exeErr == nil && fileExists(curExe+".old") {
			go cleanupStaleOldExe(curExe)
		}
		return false
	}

	curExe, err := os.Executable()
	if err != nil {
		return false
	}

	managed := managedExePath()
	if sameFilePath(curExe, managed) {
		go cleanupStaleBinFiles()
		syncManagedInstallMeta(curExe)
		return false
	}

	prefs := readInstallPrefs()
	if prefs.Mode == InstallModePortable {
		go cleanupStaleOldExe(curExe)
		return false
	}

	curSHA, _, err := release.FileSHA256(curExe)
	if err != nil {
		return false
	}

	// 情况 1：数据目录尚无托管可执行文件。
	if !fileExists(managed) {
		if prefs.Mode == InstallModeAuto {
			_, hasShortcut := launcherDesktopShortcutStatus()
			verifyText := "同时在桌面创建「光遇账号登录器」快捷方式"
			if hasShortcut {
				verifyText = "同时更新桌面「光遇账号登录器」快捷方式（当前桌面已存在）"
			}
			btnID, createShortcut, dlgErr := showTaskDialogWithCheckFn(win.TaskDialogOptions{
				Title:               "光遇账号登录器 - 选择启动器运行方式",
				MainIcon:            win.TaskIconInformation,
				Instruction:         "首次启动：是否将启动器放到固定位置？",
				Content:             "• 放到固定位置运行（推荐）：将启动器程序复制到固定目录运行（不影响账号与配置数据），后续应用内更新后，桌面快捷方式永不失效。\n• 保持当前位置绿色运行：不复制启动器，直接从当前位置启动；应用内更新将原地替换当前程序。\n\n此选择将被记住，后续可随时在「设置 -> 外观与启动」中修改。",
				Footer:              "启动器固定位置：" + managed,
				VerificationText:    verifyText,
				VerificationChecked: true,
				DefaultID:           201,
				UseCmdLinks:         true,
				AllowCancel:         true,
				Buttons: []win.TaskDialogButton{
					{ID: 201, Text: "将启动器放到固定位置并启动（推荐）\n复制启动器程序到固定位置运行，升级后桌面快捷方式无需重建"},
					{ID: 202, Text: "保持当前位置绿色运行\n不复制启动器，直接从当前路径启动"},
				},
			})
			if dlgErr != nil {
				logf("显示首次运行方式选择对话框失败: %v", dlgErr)
				return false
			}
			switch btnID {
			case 201:
				prefs.Mode = InstallModeManaged
				_ = writeInstallPrefs(prefs)
				if err := copyFirstManagedExe(curExe, curSHA, managed); err != nil {
					logf("首次复制到数据目录失败: %v", err)
					return false
				}
				if createShortcut {
					ensureLauncherShortcutWithVerify(managed)
				}
				return launchManagedOrFocus(managed, rawArgs, false)
			case 202:
				prefs.Mode = InstallModePortable
				_ = writeInstallPrefs(prefs)
				if createShortcut {
					ensureLauncherShortcutWithVerify(curExe)
				}
				return false
			default:
				return true
			}
		}

		// prefs.Mode == InstallModeManaged：静默安装到数据目录并启动。
		if err := copyFirstManagedExe(curExe, curSHA, managed); err != nil {
			logf("首次复制到数据目录失败: %v", err)
			return false
		}
		return launchManagedOrFocus(managed, rawArgs, false)
	}

	managedSHA, _, err := release.FileSHA256(managed)
	// 情况 2：内容完全一致，唤醒已运行实例或拉起数据目录中的托管副本。
	if err == nil && strings.EqualFold(managedSHA, curSHA) {
		syncEnvFileIfPresent(curExe)
		return launchManagedOrFocus(managed, rawArgs, true)
	}

	// 情况 3：版本/构建号/哈希不同，先检查已记住的冲突处理策略，再按需弹窗询问。
	meta, metaErr := readInstallMeta()
	instVer := ""
	instBuild := 0
	metaMatchesManaged := metaErr == nil && managedSHA != "" && strings.EqualFold(meta.SHA256, managedSHA)
	if metaMatchesManaged {
		instVer = meta.Version
		instBuild = meta.Build
	} else {
		instVer, instBuild, _ = probeExeVersion(managed)
	}

	curBuild := buildNumber()
	installedProv, incomingProv, incomingBundle := verifyPairQuick(managed, instBuild, curExe, curSHA, curBuild)
	installedIsOfficial := (metaMatchesManaged && meta.WasOfficialOrigin) || installedProv.Status == release.ProvenanceVerified

	installedStatusText := installedProv.Summary
	if installedProv.Status == release.ProvenanceVerified {
		installedStatusText = installedProv.Summary
	} else if installedIsOfficial {
		if metaMatchesManaged && meta.ProvenanceSummary != "" {
			installedStatusText = meta.ProvenanceSummary
		} else {
			installedStatusText = "官方构建（已记录来源）"
		}
	} else if installedStatusText == "" {
		installedStatusText = "未校验"
	}

	warnUnverified := installedIsOfficial && release.ProvenanceEnabled() && incomingProv.Status != release.ProvenanceVerified
	isOlder := instBuild > 0 && curBuild > 0 && curBuild < instBuild
	isNewer := instBuild > 0 && curBuild > instBuild

	// 已记住的快捷处理分支
	if isOlder && prefs.OlderAction == ConflictActionLaunchManaged {
		return launchManagedOrFocus(managed, rawArgs, true)
	}
	if isNewer && prefs.NewerAction == ConflictActionAutoReplace && !warnUnverified {
		if err := replaceManagedExe(curExe, curSHA, managed, incomingProv, incomingBundle); err != nil {
			logf("自动替换数据目录版本失败: %v", err)
			return false
		}
		return launchManagedOrFocus(managed, rawArgs, false)
	}

	curVerText := formatVersionLabel(Version)
	instVerText := "未知"
	if strings.TrimSpace(instVer) != "" {
		instVerText = formatVersionLabel(instVer)
	}
	instBuildText := "未知"
	if instBuild > 0 {
		instBuildText = fmt.Sprintf("%d", instBuild)
	}

	content := fmt.Sprintf(
		"当前双击的启动器：%s（构建 %d）｜%s\n已安装的启动器：%s（构建 %s）｜%s",
		curVerText, curBuild, incomingProv.Summary,
		instVerText, instBuildText, installedStatusText,
	)
	if warnUnverified {
		content += "\n\n⚠ 安全提示：当前已安装的启动器为官方构建，而您本次打开的文件未通过官方正版构建校验（可能是第三方修改版、离线状态或尚未发布）。如您确认信任该文件，仍可选择替换。"
	}

	mainIcon := win.TaskIconInformation
	if warnUnverified {
		mainIcon = win.TaskIconWarning
	}
	defaultID := int32(102)
	if curBuild > instBuild && !warnUnverified {
		defaultID = 101
	}

	btnID, checked, dlgErr := win.ShowTaskDialogWithCheck(win.TaskDialogOptions{
		Title:            "光遇账号登录器 - 检测到不同版本的启动器",
		MainIcon:         mainIcon,
		Instruction:      "当前打开的启动器与已安装的启动器版本不一致",
		Content:          content,
		Footer:           "已安装启动器位置：" + managed,
		VerificationText: "记住此次操作，后续遇到同情况不再提示（可在「设置 -> 外观与启动」中更改）",
		UseCmdLinks:      true,
		AllowCancel:      true,
		DefaultID:        defaultID,
		Buttons: []win.TaskDialogButton{
			{ID: 101, Text: "替换为当前启动器并启动\n用本次打开的启动器覆盖已安装版本，已有桌面快捷方式将自动指向新版本"},
			{ID: 102, Text: "保留已安装的启动器并启动\n不覆盖，直接启动固定位置中已安装的启动器"},
			{ID: 103, Text: "仅从当前位置绿色运行（不替换）\n不改动已安装的启动器；勾选下方「记住」将切换为纯绿色原地运行模式"},
		},
	})
	if dlgErr != nil {
		logf("显示版本冲突对话框失败: %v", dlgErr)
		return false
	}

	switch btnID {
	case 101:
		if checked {
			prefs.Mode = InstallModeManaged
			if isNewer && !warnUnverified {
				prefs.NewerAction = ConflictActionAutoReplace
			}
			_ = writeInstallPrefs(prefs)
		}
		if err := replaceManagedExe(curExe, curSHA, managed, incomingProv, incomingBundle); err != nil {
			logf("%v", err)
			return false
		}
		return launchManagedOrFocus(managed, rawArgs, false)

	case 102:
		if checked {
			prefs.Mode = InstallModeManaged
			if isOlder {
				prefs.OlderAction = ConflictActionLaunchManaged
			}
			_ = writeInstallPrefs(prefs)
		}
		return launchManagedOrFocus(managed, rawArgs, true)

	case 103:
		if checked {
			prefs.Mode = InstallModePortable
			prefs.OlderAction = ConflictActionAsk
			prefs.NewerAction = ConflictActionAsk
			_ = writeInstallPrefs(prefs)
		}
		return false

	default:
		// 用户点击取消或关闭弹窗时安静退出。
		return true
	}
}

func formatVersionLabel(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "未知"
	}
	return "v" + strings.TrimPrefix(v, "v")
}

func verifyPairQuick(managedPath string, instBuild int, curExe, curSHA string, curBuild int) (installedProv release.ProvenanceResult, incomingProv release.ProvenanceResult, incomingBundle []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 已安装版本先走本地缓存离线校验，保证瞬时返回。
	installedProv, _ = release.VerifyFileWithCache(ctx, managedPath, managedBundlePath(), instBuild, false)

	type verifyRes struct {
		prov   release.ProvenanceResult
		bundle []byte
	}
	ch := make(chan verifyRes, 1)
	go func() {
		p, b := release.VerifyFileWithCache(ctx, curExe, "", curBuild, true)
		ch <- verifyRes{prov: p, bundle: b}
	}()

	select {
	case res := <-ch:
		incomingProv = res.prov
		incomingBundle = res.bundle
	case <-ctx.Done():
		if !release.ProvenanceEnabled() {
			incomingProv = release.ProvenanceResult{
				Status:  release.ProvenanceDisabled,
				Summary: "已关闭官方正版校验（自定义构建）",
				SHA256:  curSHA,
				Build:   curBuild,
			}
		} else if curBuild <= 0 {
			incomingProv = release.ProvenanceResult{
				Status:  release.ProvenanceDev,
				Summary: "本地开发构建，未启用正式版校验",
				SHA256:  curSHA,
				Build:   curBuild,
			}
		} else {
			incomingProv = release.ProvenanceResult{
				Status:  release.ProvenanceUnverified,
				Summary: "校验超时，暂未验证官方构建证明",
				SHA256:  curSHA,
				Build:   curBuild,
			}
		}
	}
	return installedProv, incomingProv, incomingBundle
}

func isCurrentOriginOfficial() bool {
	provMu.Lock()
	if cachedProv != nil && cachedProv.Status == release.ProvenanceVerified {
		provMu.Unlock()
		return true
	}
	provMu.Unlock()

	curExe, exeErr := os.Executable()
	managed := managedExePath()
	isManaged := exeErr == nil && sameFilePath(curExe, managed)

	meta, err := readInstallMeta()
	if err != nil || !meta.WasOfficialOrigin {
		return false
	}

	if isManaged {
		if sha, _, shaErr := release.FileSHA256(curExe); shaErr == nil && strings.EqualFold(sha, meta.SHA256) {
			return true
		}
		return false
	}
	if fileExists(managed) {
		if sha, _, shaErr := release.FileSHA256(managed); shaErr == nil && strings.EqualFold(sha, meta.SHA256) {
			return true
		}
	}
	return false
}

var (
	showTaskDialogWithCheckFn = win.ShowTaskDialogWithCheck
	notifyShortcutWarningFn   = func(title, instruction, content string) {
		_, _ = win.ShowTaskDialog(win.TaskDialogOptions{
			Title:       title,
			MainIcon:    win.TaskIconWarning,
			Instruction: instruction,
			Content:     content,
			AllowCancel: true,
		})
	}
)

// ensureLauncherShortcutWithVerify 创建启动器桌面快捷方式并校验落盘；若失败或未检测到文件，记录日志并提示用户。
func ensureLauncherShortcutWithVerify(targetExe string) bool {
	linkPath, err := createLauncherDesktopShortcutFor(targetExe)
	if err != nil {
		logf("首次启动创建桌面快捷方式失败或校验未通过: %v", err)
		notifyShortcutWarningFn(
			"光遇账号登录器 - 桌面快捷方式提示",
			"未能自动创建桌面快捷方式",
			fmt.Sprintf("原因：%v\n\n这不会影响启动器正常运行，您稍后可在「设置 -> 外观与启动」中手动点击「发送到桌面」重试。", err),
		)
		return false
	}
	logf("首次启动已创建并校验桌面快捷方式: %s", linkPath)
	return true
}

func buildProvenanceInfoMap(prov release.ProvenanceResult, managed, curExe string, isManaged bool) map[string]any {
	prefs := readInstallPrefs()
	curExeClean := strings.TrimSpace(curExe)
	if curExeClean != "" {
		curExeClean = filepath.Clean(curExeClean)
	}
	expectedTarget, err := shortcutExeFn()
	if err != nil || strings.TrimSpace(expectedTarget) == "" {
		expectedTarget = curExeClean
	} else {
		expectedTarget = filepath.Clean(expectedTarget)
	}

	shortcutPath, shortcutExists, shortcutTarget := launcherDesktopShortcutInfo()
	shortcutStale := false
	if shortcutExists && expectedTarget != "" {
		if shortcutTarget == "" || !sameFilePath(shortcutTarget, expectedTarget) || !fileExists(shortcutTarget) {
			shortcutStale = true
		}
	}

	inVolatileDir := !isManaged && curExeClean != "" && IsVolatileLaunchDir(filepath.Dir(curExeClean))

	return map[string]any{
		"provenance":             prov,
		"provenanceEnabled":      release.ProvenanceEnabled(),
		"trustedRepo":            release.TrustedRepo,
		"managedPath":            managed,
		"isManaged":              isManaged,
		"managedCopyExists":      fileExists(managed),
		"wasOfficialOrigin":      isCurrentOriginOfficial(),
		"installMode":            prefs.Mode,
		"olderAction":            prefs.OlderAction,
		"newerAction":            prefs.NewerAction,
		"currentExe":             curExeClean,
		"isDevBuild":             buildNumber() <= 0,
		"inVolatileDir":          inVolatileDir,
		"launcherShortcutExists": shortcutExists,
		"launcherShortcutPath":   shortcutPath,
		"launcherShortcutTarget": shortcutTarget,
		"launcherShortcutStale":  shortcutStale,
		"expectedShortcutTarget": expectedTarget,
	}
}

// CurrentProvenanceInfo 查询（或返回缓存的）当前可执行文件的构建溯源状态信息。
func CurrentProvenanceInfo(refresh bool) map[string]any {
	curExe, exeErr := osExecutableFn()
	managed := managedExePath()
	isManaged := exeErr == nil && sameFilePath(curExe, managed)

	if !refresh {
		provMu.Lock()
		if cachedProvChecked && cachedProv != nil {
			p := *cachedProv
			provMu.Unlock()
			return buildProvenanceInfoMap(p, managed, curExe, isManaged)
		}
		provMu.Unlock()
	}

	var prov release.ProvenanceResult
	if exeErr == nil {
		bundlePath := ""
		if isManaged {
			bundlePath = managedBundlePath()
		} else if sidecar := curExe + ".sigstore.json"; fileExists(sidecar) {
			bundlePath = sidecar
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var bundleBytes []byte
		prov, bundleBytes = release.VerifyFileWithCache(ctx, curExe, bundlePath, buildNumber(), true)
		cancel()

		if prov.Version == "" {
			prov.Version = Version
		}
		if prov.Build == 0 {
			prov.Build = buildNumber()
		}

		if prov.Status == release.ProvenanceVerified && isManaged {
			if len(bundleBytes) > 0 && !prov.FromCache {
				_ = os.MkdirAll(managedBinDir(), 0o755)
				_ = writeFileAtomic(managedBundlePath(), bundleBytes)
			}
			updateInstallMetaVerified(curExe, prov)
		}
	} else {
		prov = release.ProvenanceResult{
			Status:  release.ProvenanceUnverified,
			Summary: "无法定位当前可执行文件：" + exeErr.Error(),
			Version: Version,
			Build:   buildNumber(),
		}
	}

	provMu.Lock()
	provCopy := prov
	cachedProv = &provCopy
	cachedProvChecked = true
	provMu.Unlock()

	return buildProvenanceInfoMap(prov, managed, curExe, isManaged)
}

// InstallModeUpdate 描述更新运行模式偏好与版本冲突处理策略的请求参数。
type InstallModeUpdate struct {
	Mode            *string `json:"mode,omitempty"`
	OlderAction     *string `json:"olderAction,omitempty"`
	NewerAction     *string `json:"newerAction,omitempty"`
	ResetRemembered bool    `json:"resetRemembered,omitempty"`
	MigrateNow      bool    `json:"migrateNow,omitempty"`
	LaunchMigrated  bool    `json:"launchMigrated,omitempty"`
	UpdateShortcut  bool    `json:"updateShortcut,omitempty"`
	CleanManaged    bool    `json:"cleanManaged,omitempty"`
}

// UpdateInstallMode 更新运行模式偏好、版本冲突处理策略、重置冲突记住动作，支持迁移并重启到固定目录及清理旧固定副本。
func UpdateInstallMode(req InstallModeUpdate) (map[string]any, error) {
	prefs := readInstallPrefs()
	if req.Mode != nil {
		mode := strings.TrimSpace(*req.Mode)
		if mode != InstallModeAuto && mode != InstallModeManaged && mode != InstallModePortable {
			return nil, fmt.Errorf("不支持的运行模式：%s", mode)
		}
		prefs.Mode = mode
		// 切回纯绿色原地运行模式时清空冲突记忆，避免再次触发固定目录版本冲突规则
		if mode == InstallModePortable {
			prefs.OlderAction = ConflictActionAsk
			prefs.NewerAction = ConflictActionAsk
		}
	}
	if req.OlderAction != nil {
		older := strings.TrimSpace(*req.OlderAction)
		if older != ConflictActionAsk && older != ConflictActionLaunchManaged {
			return nil, fmt.Errorf("不支持的旧版本处理策略：%s", older)
		}
		prefs.OlderAction = older
	}
	if req.NewerAction != nil {
		newer := strings.TrimSpace(*req.NewerAction)
		if newer != ConflictActionAsk && newer != ConflictActionAutoReplace {
			return nil, fmt.Errorf("不支持的新版本处理策略：%s", newer)
		}
		prefs.NewerAction = newer
	}
	if req.ResetRemembered {
		prefs.OlderAction = ConflictActionAsk
		prefs.NewerAction = ConflictActionAsk
	}

	curExe, exeErr := osExecutableFn()
	managed := managedExePath()

	if req.CleanManaged {
		if exeErr == nil && sameFilePath(curExe, managed) {
			return nil, errors.New("当前正在固定位置运行，无法直接删除正在运行中的程序；请将启动器放到其他目录运行后再清理")
		}
		for _, p := range []string{managed, managed + ".old", managedBundlePath(), managedMetaPath()} {
			_ = os.Remove(p)
		}
	}

	needLaunchManaged := false
	if req.MigrateNow {
		if exeErr != nil {
			return nil, fmt.Errorf("定位当前可执行文件失败：%w", exeErr)
		}
		if sameFilePath(curExe, managed) {
			syncManagedInstallMeta(curExe)
		} else {
			curSHA, _, err := release.FileSHA256(curExe)
			if err != nil {
				return nil, fmt.Errorf("读取当前程序哈希失败：%w", err)
			}
			oldPath := managed + ".old"
			_ = os.Remove(oldPath)
			hadManaged := fileExists(managed)
			if hadManaged {
				if err := os.Rename(managed, oldPath); err != nil {
					return nil, fmt.Errorf("备份固定位置已有版本失败：%w", err)
				}
			}
			if err := copyFileAtomic(curExe, managed); err != nil {
				if hadManaged {
					_ = os.Rename(oldPath, managed)
				}
				return nil, fmt.Errorf("复制到固定位置失败：%w", err)
			}
			if hadManaged {
				_ = os.Remove(oldPath)
			}
			syncEnvFileIfPresent(curExe)

			meta := InstallMeta{
				Version:     Version,
				Build:       buildNumber(),
				BuildTime:   BuildTime,
				SHA256:      curSHA,
				TrustedRepo: release.TrustedRepo,
				InstalledAt: time.Now().UTC().Format(time.RFC3339),
			}
			if sidecar := curExe + ".sigstore.json"; fileExists(sidecar) {
				if b, readErr := os.ReadFile(sidecar); readErr == nil && len(b) > 0 {
					if prov := release.VerifyBundleBytes(b, curSHA); prov.Status == release.ProvenanceVerified {
						_ = writeFileAtomic(managedBundlePath(), b)
						meta.ProvenanceStatus = string(prov.Status)
						meta.ProvenanceSummary = prov.Summary
						meta.CommitSHA = prov.CommitSHA
						meta.RunURL = prov.RunURL
						meta.WasOfficialOrigin = true
					}
				}
			}
			if !meta.WasOfficialOrigin {
				provMu.Lock()
				if cachedProv != nil && cachedProv.Status == release.ProvenanceVerified && (cachedProv.SHA256 == "" || strings.EqualFold(cachedProv.SHA256, curSHA)) {
					meta.ProvenanceStatus = string(cachedProv.Status)
					meta.ProvenanceSummary = cachedProv.Summary
					meta.CommitSHA = cachedProv.CommitSHA
					meta.RunURL = cachedProv.RunURL
					meta.WasOfficialOrigin = true
				}
				provMu.Unlock()
			}
			_ = writeInstallMeta(meta)
			if req.LaunchMigrated {
				needLaunchManaged = true
			}
		}
		prefs.Mode = InstallModeManaged
	}

	if err := writeInstallPrefs(prefs); err != nil {
		return nil, fmt.Errorf("保存运行模式偏好失败：%w", err)
	}

	if req.UpdateShortcut {
		if target, err := shortcutExeFn(); err == nil && strings.TrimSpace(target) != "" {
			if _, err := createLauncherDesktopShortcutFor(target); err != nil {
				logf("更新启动器桌面快捷方式失败: %v", err)
			}
		}
	}

	view := CurrentProvenanceInfo(false)
	if needLaunchManaged {
		// 延迟触发进程切换，确保 HTTP JSON 响应先完整写回前端再释放锁并拉起固定位置新进程
		installAfterFuncFn(250*time.Millisecond, func() {
			removeCtlFile()
			win.UnwrapAll()
			win.CleanupWallBackgroundPreview()
			installReleaseLockFn()
			if err := installLaunchDetachedFn(managed, nil, managedBinDir()); err != nil {
				logf("迁移后拉起固定目录程序失败: %v", err)
			}
			installExitFn(0)
		})
	}
	return view, nil
}

func updateInstallMetaVerified(curExe string, prov release.ProvenanceResult) {
	sha := prov.SHA256
	if sha == "" {
		sha, _, _ = release.FileSHA256(curExe)
	}
	meta, err := readInstallMeta()
	if err != nil || !strings.EqualFold(meta.SHA256, sha) {
		meta = &InstallMeta{
			Version:     Version,
			Build:       buildNumber(),
			BuildTime:   BuildTime,
			SHA256:      sha,
			TrustedRepo: release.TrustedRepo,
			InstalledAt: time.Now().UTC().Format(time.RFC3339),
		}
	}
	meta.ProvenanceStatus = string(release.ProvenanceVerified)
	meta.ProvenanceSummary = prov.Summary
	if prov.CommitSHA != "" {
		meta.CommitSHA = prov.CommitSHA
	}
	if prov.RunURL != "" {
		meta.RunURL = prov.RunURL
	}
	meta.WasOfficialOrigin = true
	_ = writeInstallMeta(*meta)
}

// StartAppUpdateDownload 启动应用内更新包的后台下载与构建证明校验。
func StartAppUpdateDownload(req release.Latest) (release.DownloadState, error) {
	if strings.TrimSpace(req.DirectURL) == "" {
		latest, _, err := release.CheckUpdate(buildNumber())
		if err != nil {
			return appDownloader.Status(), err
		}
		if latest == nil {
			return appDownloader.Status(), errors.New("云端暂未登记可用版本")
		}
		req = *latest
	}
	err := appDownloader.Start(req, managedBinDir(), isCurrentOriginOfficial())
	return appDownloader.Status(), err
}

// GetAppUpdateDownloadStatus 返回应用内更新下载任务的当前进度与状态。
func GetAppUpdateDownloadStatus() release.DownloadState {
	return appDownloader.Status()
}

// CancelAppUpdateDownload 取消正在进行中的应用内更新下载。
func CancelAppUpdateDownload() {
	appDownloader.Cancel()
}

// ApplyAppUpdate 将已就绪的暂存更新包原子替换到目标路径，并在响应刷出后重启新版本。
func ApplyAppUpdate(forceUnverified bool) error {
	st := appDownloader.Status()
	if st.Status != "ready" {
		return fmt.Errorf("更新包尚未准备就绪（当前状态：%s）", st.Status)
	}
	if st.RequiresConfirm && !forceUnverified {
		return errors.New("新版本未通过官方正版构建校验，请确认风险后再继续安装")
	}

	var err error
	st, err = appDownloader.MarkApplying()
	if err != nil {
		return err
	}

	managed := managedExePath()
	target := managed
	if curExe, exeErr := os.Executable(); exeErr == nil {
		switch {
		case sameFilePath(curExe, managed):
			target = managed
		case readInstallPrefs().Mode == InstallModePortable || buildNumber() <= 0:
			// 绿色模式或本地自编译版：原地原子替换当前可执行文件，保持路径与文件名不变。
			target = curExe
		case fileExists(managed):
			target = managed
		default:
			target = curExe
		}
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		appDownloader.Reset()
		return fmt.Errorf("创建安装目录失败：%w", err)
	}

	oldPath := target + ".old"
	_ = os.Remove(oldPath)
	hadTarget := fileExists(target)
	if hadTarget {
		if err := os.Rename(target, oldPath); err != nil {
			appDownloader.Reset()
			return fmt.Errorf("备份当前程序失败：%w", err)
		}
	}

	if err := moveFileAtomic(st.StagedPath, target); err != nil {
		if hadTarget {
			_ = os.Rename(oldPath, target)
		}
		appDownloader.Reset()
		return fmt.Errorf("替换新版本程序失败：%w", err)
	}

	bundleTarget := target + ".sigstore.json"
	if st.StagedBundlePath != "" {
		_ = os.Remove(bundleTarget)
		_ = moveFileAtomic(st.StagedBundlePath, bundleTarget)
	} else {
		_ = os.Remove(bundleTarget)
	}

	if sameFilePath(target, managedExePath()) {
		meta := InstallMeta{
			Version:           st.Version,
			Build:             st.Build,
			SHA256:            st.SHA256,
			TrustedRepo:       release.TrustedRepo,
			InstalledAt:       time.Now().UTC().Format(time.RFC3339),
			WasOfficialOrigin: st.Provenance != nil && st.Provenance.Status == release.ProvenanceVerified,
		}
		if st.Provenance != nil {
			meta.ProvenanceStatus = string(st.Provenance.Status)
			meta.ProvenanceSummary = st.Provenance.Summary
			meta.CommitSHA = st.Provenance.CommitSHA
			meta.RunURL = st.Provenance.RunURL
		}
		_ = writeInstallMeta(meta)
	}

	go func() {
		// 留出时间让 HTTP 成功响应刷回到 WebView，再执行轻量重启（不杀运行中的游戏进程）。
		time.Sleep(150 * time.Millisecond)
		removeCtlFile()
		win.UnwrapAll()
		win.CleanupWallBackgroundPreview()
		win.ReleaseSingleInstance()
		if err := win.LaunchDetached(target, nil, filepath.Dir(target)); err != nil {
			logf("更新后拉起新版本失败: %v", err)
		}
		os.Exit(0)
	}()
	return nil
}
