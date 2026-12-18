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

func syncEnvFileIfPresent(srcExe string) {
	srcEnv := filepath.Join(filepath.Dir(srcExe), EnvFileName)
	dstEnv := filepath.Join(managedBinDir(), EnvFileName)
	if fileExists(srcEnv) && !fileExists(dstEnv) {
		_ = copyFileAtomic(srcEnv, dstEnv)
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

// EnsureManagedInstall 确保正式发布版从数据目录中的托管路径运行。
// 返回 true 表示调用方（main）应立即退出（已拉起托管版本或用户取消启动）；返回 false 表示继续当前进程启动。
func EnsureManagedInstall(rawArgs []string) bool {
	if os.Getenv("SKYLOGIN_NO_INSTALL") == "1" || hasNoInstallArg(rawArgs) {
		return false
	}
	if buildNumber() <= 0 && os.Getenv("SKYLOGIN_FORCE_INSTALL") != "1" {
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

	curSHA, _, err := release.FileSHA256(curExe)
	if err != nil {
		return false
	}

	// 情况 1：数据目录尚无托管可执行文件，首次安装并拉起。
	if !fileExists(managed) {
		if err := copyFileAtomic(curExe, managed); err != nil {
			logf("首次复制到数据目录失败: %v", err)
			return false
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
		if err := win.LaunchDetached(managed, rawArgs, managedBinDir()); err != nil {
			logf("拉起数据目录托管版本失败: %v", err)
			return false
		}
		return true
	}

	managedSHA, _, err := release.FileSHA256(managed)
	// 情况 2：内容完全一致，直接切换到数据目录中的托管副本运行。
	if err == nil && strings.EqualFold(managedSHA, curSHA) {
		syncEnvFileIfPresent(curExe)
		if err := win.LaunchDetached(managed, rawArgs, managedBinDir()); err != nil {
			logf("拉起数据目录托管版本失败: %v", err)
			return false
		}
		return true
	}

	// 情况 3：版本/构建号/哈希不同，弹窗由用户决定替换、保留或临时运行。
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

	installedProv, incomingProv, incomingBundle := verifyPairQuick(managed, instBuild, curExe, curSHA, buildNumber())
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
		"当前启动文件：%s（构建 %d）｜%s\n数据目录版本：%s（构建 %s）｜%s",
		curVerText, buildNumber(), incomingProv.Summary,
		instVerText, instBuildText, installedStatusText,
	)
	if warnUnverified {
		content += "\n\n⚠ 安全提示：数据目录当前版本为官方构建，而本次启动的文件未通过官方正版构建校验（可能是第三方修改版、离线状态或尚未发布）。如您确认信任该文件，仍可选择替换。"
	}

	mainIcon := win.TaskIconInformation
	if warnUnverified {
		mainIcon = win.TaskIconWarning
	}
	defaultID := int32(102)
	if buildNumber() > instBuild && !warnUnverified {
		defaultID = 101
	}

	btnID, dlgErr := win.ShowTaskDialog(win.TaskDialogOptions{
		Title:       "光遇账号登录器 - 检测到不同版本",
		MainIcon:    mainIcon,
		Instruction: "当前启动的版本与数据目录中已安装的版本不一致",
		Content:     content,
		Footer:      "数据目录路径：" + managed,
		UseCmdLinks: true,
		AllowCancel: true,
		DefaultID:   defaultID,
		Buttons: []win.TaskDialogButton{
			{ID: 101, Text: "替换数据目录中的版本并启动\n将当前程序复制到数据目录，已有桌面快捷方式将自动指向新版本"},
			{ID: 102, Text: "保留数据目录现有版本并启动\n不覆盖现有程序，直接启动数据目录中的版本"},
			{ID: 103, Text: "仅本次从此位置临时运行\n不替换数据目录文件（仅用于临时测试）"},
		},
	})
	if dlgErr != nil {
		logf("显示版本冲突对话框失败: %v", dlgErr)
		return false
	}

	switch btnID {
	case 101:
		// 若旧托管实例正在托盘运行，先礼貌请求其退出再替换并启动新版本。
		requestRunningInstanceQuit()
		oldPath := managed + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(managed, oldPath); err != nil {
			logf("备份数据目录旧版本失败: %v", err)
			return false
		}
		if err := copyFileAtomic(curExe, managed); err != nil {
			_ = os.Rename(oldPath, managed)
			logf("替换数据目录版本失败: %v", err)
			return false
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
		if err := win.LaunchDetached(managed, rawArgs, managedBinDir()); err != nil {
			logf("替换后拉起托管版本失败: %v", err)
			return false
		}
		return true

	case 102:
		// 若数据目录版本已在运行，直接免 UAC 唤醒即可；否则拉起它。
		if TryActivateRunningInstance("", "") {
			return true
		}
		if err := win.LaunchDetached(managed, rawArgs, managedBinDir()); err != nil {
			logf("拉起数据目录现有版本失败: %v", err)
			return false
		}
		return true

	case 103:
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

// CurrentProvenanceInfo 查询（或返回缓存的）当前可执行文件的构建溯源状态信息。
func CurrentProvenanceInfo(refresh bool) map[string]any {
	curExe, exeErr := os.Executable()
	managed := managedExePath()
	isManaged := exeErr == nil && sameFilePath(curExe, managed)

	if !refresh {
		provMu.Lock()
		if cachedProvChecked && cachedProv != nil {
			p := *cachedProv
			provMu.Unlock()
			return map[string]any{
				"provenance":        p,
				"provenanceEnabled": release.ProvenanceEnabled(),
				"trustedRepo":       release.TrustedRepo,
				"managedPath":       managed,
				"isManaged":         isManaged,
				"wasOfficialOrigin": isCurrentOriginOfficial(),
			}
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

	return map[string]any{
		"provenance":        prov,
		"provenanceEnabled": release.ProvenanceEnabled(),
		"trustedRepo":       release.TrustedRepo,
		"managedPath":       managed,
		"isManaged":         isManaged,
		"wasOfficialOrigin": isCurrentOriginOfficial(),
	}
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

	target := managedExePath()
	if curExe, exeErr := os.Executable(); exeErr == nil {
		if !sameFilePath(curExe, target) && !fileExists(target) && buildNumber() <= 0 {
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

	if err := os.Rename(st.StagedPath, target); err != nil {
		if hadTarget {
			_ = os.Rename(oldPath, target)
		}
		appDownloader.Reset()
		return fmt.Errorf("替换新版本程序失败：%w", err)
	}

	bundleTarget := target + ".sigstore.json"
	if st.StagedBundlePath != "" {
		_ = os.Remove(bundleTarget)
		if err := os.Rename(st.StagedBundlePath, bundleTarget); err != nil {
			_ = copyFileAtomic(st.StagedBundlePath, bundleTarget)
			_ = os.Remove(st.StagedBundlePath)
		}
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
