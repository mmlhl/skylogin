package app

// 跨设备可迁移备份的导出与导入：
//   - 导出为 .zip：把本机 DPAPI 加密的文件（账号、配置、启动组、槽位账本、5 份设备指纹）
//     全部解开后装进压缩包，并把 Account.SavedPass 解密到 saved_pass_plain（清空密文），
//     同时附带 current.txt、protocol.json、profiles/ 与剔除浏览缓存后的 weblogin/；
//   - 导入支持 .zip（v2）与旧版 .json（v1）：校验路径防止目录穿越后，在目标机器上
//     用当前用户的 DPAPI 重新加密落盘，并刷新内存配置。

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"skylogin/internal/protocol"
	"skylogin/internal/secretfile"
	"skylogin/internal/win"
)

const backupFormatVersion = 2

// backupDataDirOverride 仅供单元测试覆盖备份的数据目录；为空时使用 dataDir()。
var backupDataDirOverride string

var exportTmpSeq atomic.Uint64

// backupDeviceFiles 是需要跨设备迁移的设备指纹文件（含统一 devices.json 与旧版 5 份文件）。
var backupDeviceFiles = []string{
	"devices.json",
	"sdk_device.json",
	"huawei_device.json",
	"android.json",
	"s4399_device.json",
	"phone_devices.json",
}

// allowedBackupDeviceFiles 用于导入时校验 devices/ 下的文件名白名单，避免写入无关文件。
var allowedBackupDeviceFiles = map[string]bool{
	"devices.json":       true,
	"sdk_device.json":    true,
	"huawei_device.json": true,
	"android.json":       true,
	"s4399_device.json":  true,
	"phone_devices.json": true,
}

// webLoginCacheSkipDirs 是 weblogin/ 导出时需要跳过的浏览器缓存与临时目录（小写匹配）。
var webLoginCacheSkipDirs = map[string]bool{
	"cache":          true,
	"code cache":     true,
	"gpucache":       true,
	"grshadercache":  true,
	"shadercache":    true,
	"dawncache":      true,
	"crashpad":       true,
	"blob_storage":   true,
	"service worker": true,
}

// backupStats 记录单次导出或导入的条目统计，供界面提示与单元测试校验。
type backupStats struct {
	Accounts      int
	Groups        int
	Devices       int
	Profiles      int
	WebLoginFiles int
}

// backupManifest 是 .zip 备份根目录 manifest.json 的结构。
type backupManifest struct {
	Version    int    `json:"version"`
	ExportedAt string `json:"exportedAt"`
}

// exportAccount 是可跨设备迁移的账号传输结构：导出时解出明文密码放进 saved_pass_plain，
// 清空绑定本机 DPAPI 的 saved_pass；导入时再在目标机器重新加密回 Account.SavedPass。
type exportAccount struct {
	Account
	SavedPassPlain string `json:"saved_pass_plain,omitempty"`
}

// legacyExportSnapshot 兼容旧版（v1）单文件 .json 导出格式的导入。
type legacyExportSnapshot struct {
	Version    int           `json:"version"`
	ExportedAt string        `json:"exportedAt"`
	CurrentKey string        `json:"currentKey"`
	Config     Config        `json:"config"`
	Accounts   []Account     `json:"accounts"`
	Groups     []LaunchGroup `json:"groups"`
}

// backupDataDir 返回备份/恢复操作实际读写的本地数据目录。
func backupDataDir() string {
	if backupDataDirOverride != "" {
		return backupDataDirOverride
	}
	return dataDir()
}

// readCurrentAccountKey 读取当前选中的账号键；未设置或读取失败时返回空串。
func readCurrentAccountKey() string {
	b, err := os.ReadFile(filepath.Join(backupDataDir(), "current.txt"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// toPortableAccounts 把本地账号转为可跨机迁移格式：解密 SavedPass 到 SavedPassPlain 并清空 SavedPass。
func toPortableAccounts(accounts []Account) []exportAccount {
	out := make([]exportAccount, 0, len(accounts))
	for _, acc := range accounts {
		ea := exportAccount{Account: acc}
		if acc.SavedPass != "" {
			if raw, err := base64.StdEncoding.DecodeString(acc.SavedPass); err == nil {
				if plain, uerr := secretfile.Unprotect(raw); uerr == nil {
					ea.SavedPassPlain = string(plain)
				}
			}
			// 无论解密是否成功都不把本机 DPAPI 密文带到目标机器，避免无法解密
			ea.SavedPass = ""
		}
		out = append(out, ea)
	}
	return out
}

// fromPortableAccounts 把导入的账号还原为本机存储结构，并在目标机器上重新 DPAPI 加密保存的密码。
func fromPortableAccounts(exported []exportAccount) ([]Account, error) {
	out := make([]Account, 0, len(exported))
	for _, ea := range exported {
		acc := ea.Account
		if ea.SavedPassPlain != "" {
			enc, err := secretfile.Protect([]byte(ea.SavedPassPlain))
			if err != nil {
				return nil, fmt.Errorf("加密账号密码失败: %w", err)
			}
			acc.SavedPass = base64.StdEncoding.EncodeToString(enc)
		}
		out = append(out, acc)
	}
	return out, nil
}

// readBackupAccounts 从数据目录读取并转为可迁移账号列表；文件不存在时返回空切片。
func readBackupAccounts(dir string) ([]exportAccount, error) {
	p := filepath.Join(dir, "accounts.json")
	b, err := secretfile.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return []exportAccount{}, nil
		}
		return nil, fmt.Errorf("读取账号失败: %w", err)
	}
	var accounts []Account
	if err := json.Unmarshal(b, &accounts); err != nil {
		return nil, fmt.Errorf("解析账号失败: %w", err)
	}
	return toPortableAccounts(accounts), nil
}

// readBackupConfig 从数据目录读取配置；文件不存在时返回零值配置。
func readBackupConfig(dir string) (Config, error) {
	var cfg Config
	p := filepath.Join(dir, "config.json")
	b, err := secretfile.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("读取配置失败: %w", err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("解析配置失败: %w", err)
	}
	return cfg, nil
}

// readBackupGroups 从数据目录读取启动组；文件不存在时返回空切片。
func readBackupGroups(dir string) ([]LaunchGroup, error) {
	p := filepath.Join(dir, "groups.json")
	b, err := secretfile.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return []LaunchGroup{}, nil
		}
		return nil, fmt.Errorf("读取启动组失败: %w", err)
	}
	var groups []LaunchGroup
	if err := json.Unmarshal(b, &groups); err != nil {
		return nil, fmt.Errorf("解析启动组失败: %w", err)
	}
	if groups == nil {
		groups = []LaunchGroup{}
	}
	return groups, nil
}

// writeZipBytes 把字节内容以 Deflate 压缩写入 zip 的指定相对路径。
func writeZipBytes(zw *zip.Writer, name string, data []byte) error {
	hdr := &zip.FileHeader{
		Name:     name,
		Method:   zip.Deflate,
		Modified: time.Now(),
	}
	fw, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("创建压缩条目 %s 失败: %w", name, err)
	}
	if _, err := fw.Write(data); err != nil {
		return fmt.Errorf("写入压缩条目 %s 失败: %w", name, err)
	}
	return nil
}

// writeZipJSON 把对象格式化为缩进 JSON 后写入 zip。
func writeZipJSON(zw *zip.Writer, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 %s 失败: %w", name, err)
	}
	return writeZipBytes(zw, name, b)
}

// addZipTree 遍历 srcDir 并把文件归档到 zipPrefix/ 下；skipDirs 按小写目录名整棵跳过。
func addZipTree(zw *zip.Writer, srcDir, zipPrefix string, skipDirs map[string]bool) (int, error) {
	st, err := os.Stat(srcDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	if !st.IsDir() {
		return 0, nil
	}
	count := 0
	err = filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != srcDir && skipDirs != nil && skipDirs[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("读取 %s 失败: %w", p, err)
		}
		entryName := path.Join(zipPrefix, filepath.ToSlash(rel))
		if err := writeZipBytes(zw, entryName, data); err != nil {
			return err
		}
		count++
		return nil
	})
	return count, err
}

// buildPortableBackupZip 把当前数据目录打包成可跨设备迁移的 .zip 备份。
func buildPortableBackupZip(w io.Writer) (backupStats, error) {
	var stats backupStats
	dir := backupDataDir()

	accounts, err := readBackupAccounts(dir)
	if err != nil {
		return stats, err
	}
	cfg, err := readBackupConfig(dir)
	if err != nil {
		return stats, err
	}
	groups, err := readBackupGroups(dir)
	if err != nil {
		return stats, err
	}

	zw := zip.NewWriter(w)
	closed := false
	defer func() {
		if !closed {
			_ = zw.Close()
		}
	}()

	manifest := backupManifest{
		Version:    backupFormatVersion,
		ExportedAt: time.Now().Format(time.RFC3339),
	}
	if err := writeZipJSON(zw, "manifest.json", manifest); err != nil {
		return stats, err
	}
	if err := writeZipJSON(zw, "accounts.json", accounts); err != nil {
		return stats, err
	}
	stats.Accounts = len(accounts)

	if err := writeZipJSON(zw, "config.json", cfg); err != nil {
		return stats, err
	}
	if err := writeZipJSON(zw, "groups.json", groups); err != nil {
		return stats, err
	}
	stats.Groups = len(groups)

	// 可选的槽位账本（DPAPI 加密存储，读取后写入明文 JSON）
	if b, err := secretfile.ReadFile(filepath.Join(dir, "hostslots.json")); err == nil {
		var ledger slotLedger
		if uerr := json.Unmarshal(b, &ledger); uerr != nil {
			return stats, fmt.Errorf("解析 hostslots.json 失败: %w", uerr)
		}
		if err := writeZipJSON(zw, "hostslots.json", ledger); err != nil {
			return stats, err
		}
	} else if !os.IsNotExist(err) {
		return stats, fmt.Errorf("读取 hostslots.json 失败: %w", err)
	}

	// 可选的明文状态/协议缓存文件
	for _, plainName := range []string{"current.txt", "protocol.json"} {
		b, err := os.ReadFile(filepath.Join(dir, plainName))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return stats, fmt.Errorf("读取 %s 失败: %w", plainName, err)
		}
		if err := writeZipBytes(zw, plainName, b); err != nil {
			return stats, err
		}
	}

	// 5 份设备指纹（均通过 secretfile 解密后存入 devices/）
	for _, devFile := range backupDeviceFiles {
		b, err := secretfile.ReadFile(filepath.Join(dir, devFile))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return stats, fmt.Errorf("读取设备指纹 %s 失败: %w", devFile, err)
		}
		if err := writeZipBytes(zw, path.Join("devices", devFile), b); err != nil {
			return stats, err
		}
		stats.Devices++
	}

	// 账号专属浏览器与游戏配置文件目录
	nProf, err := addZipTree(zw, filepath.Join(dir, "profiles"), "profiles", nil)
	if err != nil {
		return stats, fmt.Errorf("打包 profiles 失败: %w", err)
	}
	stats.Profiles = nProf

	// 网页登录态目录（跳过缓存与临时目录，保留 Cookie 与 localStorage）
	nWeb, err := addZipTree(zw, filepath.Join(dir, "weblogin"), "weblogin", webLoginCacheSkipDirs)
	if err != nil {
		return stats, fmt.Errorf("打包 weblogin 失败: %w", err)
	}
	stats.WebLoginFiles = nWeb

	closed = true
	if err := zw.Close(); err != nil {
		return stats, fmt.Errorf("完成压缩包写入失败: %w", err)
	}
	return stats, nil
}

// writePortableBackupZipFile 补齐 .zip 后缀并用临时文件原子写入便携备份压缩包。
func writePortableBackupZipFile(outPath string) (string, backupStats, error) {
	var stats backupStats
	if !strings.EqualFold(filepath.Ext(outPath), ".zip") {
		outPath += ".zip"
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", stats, fmt.Errorf("创建导出目录失败: %w", err)
	}
	tmp := fmt.Sprintf("%s.tmp%d", outPath, exportTmpSeq.Add(1))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", stats, fmt.Errorf("创建导出临时文件失败: %w", err)
	}
	stats, buildErr := buildPortableBackupZip(f)
	closeErr := f.Close()
	if buildErr != nil {
		_ = os.Remove(tmp)
		return "", stats, buildErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return "", stats, fmt.Errorf("关闭导出临时文件失败: %w", closeErr)
	}
	if err := os.Rename(tmp, outPath); err != nil {
		_ = os.Remove(tmp)
		return "", stats, fmt.Errorf("保存导出文件失败: %w", err)
	}
	return outPath, stats, nil
}

// exportDataDialog 弹出系统保存对话框并导出跨设备 .zip 备份；用户取消返回空串。
func exportDataDialog() (string, error) {
	defaultName := fmt.Sprintf("skylogin-backup-%s.zip", time.Now().Format("20060102-150405"))
	filter := "备份压缩包 (*.zip)\x00*.zip\x00所有文件 (*.*)\x00*.*\x00\x00"
	outPath, err := win.PickSaveFile("导出账号与配置备份", defaultName, filter)
	if err != nil {
		return "", err
	}
	if outPath == "" {
		return "", nil
	}
	savedPath, _, err := writePortableBackupZipFile(outPath)
	return savedPath, err
}

// cleanZipRelPath 校验并规范化 zip 条目路径，拦截空路径、绝对路径、盘符与任何 ".." 穿越片段。
func cleanZipRelPath(raw string) (isDir bool, cleaned string, err error) {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return false, "", errors.New("备份包含非法空路径")
	}
	norm := strings.ReplaceAll(raw, "\\", "/")
	isDir = strings.HasSuffix(norm, "/")
	trimmed := strings.TrimSuffix(norm, "/")
	if trimmed == "" {
		if isDir {
			return true, ".", nil
		}
		return false, "", errors.New("备份包含非法路径")
	}
	if strings.HasPrefix(trimmed, "/") || (len(trimmed) >= 2 && trimmed[1] == ':') {
		return false, "", fmt.Errorf("备份包含非法绝对路径: %s", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." || seg == "." || seg == "" {
			// 允许末尾空串已由 TrimSuffix 处理；中间出现空段、"." 或 ".." 均视为异常条目
			return false, "", fmt.Errorf("备份包含不安全路径: %s", raw)
		}
	}
	cleaned = path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return false, "", fmt.Errorf("备份包含不安全路径: %s", raw)
	}
	return isDir, cleaned, nil
}

// isWithinDir 再次确认目标文件系统路径严格落在 root 目录之内。
func isWithinDir(root, target string) bool {
	absRoot, err1 := filepath.Abs(root)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// readZipEntryBytes 读取单个 zip 条目的全部字节。
func readZipEntryBytes(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// writePlainFileAtomic 以临时文件原子写入普通文件（用于 current.txt / protocol.json / profiles / weblogin）。
func writePlainFileAtomic(dst string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp%d", dst, exportTmpSeq.Add(1))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// refreshImportedRuntime 在导入完成后刷新内存中的配置依赖（遮罩缓存、窗口下限、协议缓存等）。
func refreshImportedRuntime(dir string) {
	// 仅当导入目标是当前活动 dataDir 时才刷新全局运行态；单元测试用独立临时目录时不串改全局设置
	if dir != dataDir() {
		return
	}
	// 先通过 updateConfig 走一遍 configMu 读-改-写链路，保证配置文件已按最新格式落盘
	_ = updateConfig(func(*Config) error { return nil })

	maskMu.Lock()
	maskLoaded = false
	maskMu.Unlock()

	syncSmallWindowFloor()
	syncContainerFrames()
	protocol.Init(dir, "")
}

// importBackupZip 从 .zip 备份流恢复账号、配置、启动组、槽位账本、设备指纹、profiles 与 weblogin。
func importBackupZip(r io.ReaderAt, size int64) (backupStats, error) {
	var stats backupStats
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return stats, fmt.Errorf("打开备份压缩包失败: %w", err)
	}

	// 第一遍：先对所有条目做路径安全校验与元信息检查，任何越界条目都在动盘前直接拒绝
	type zipItem struct {
		file *zip.File
		path string
	}
	var items []zipItem
	hasManifest := false
	hasAccounts := false
	for _, f := range zr.File {
		isDir, cleaned, verr := cleanZipRelPath(f.Name)
		if verr != nil {
			return stats, verr
		}
		if isDir || f.FileInfo().IsDir() {
			continue
		}
		if cleaned == "manifest.json" {
			hasManifest = true
			raw, rerr := readZipEntryBytes(f)
			if rerr != nil {
				return stats, fmt.Errorf("读取 manifest.json 失败: %w", rerr)
			}
			var mf backupManifest
			if jerr := json.Unmarshal(raw, &mf); jerr != nil {
				return stats, fmt.Errorf("解析 manifest.json 失败: %w", jerr)
			}
			if mf.Version != backupFormatVersion {
				return stats, fmt.Errorf("不支持的备份版本: %d", mf.Version)
			}
		}
		if cleaned == "accounts.json" {
			hasAccounts = true
		}
		items = append(items, zipItem{file: f, path: cleaned})
	}
	if !hasManifest && !hasAccounts {
		return stats, errors.New("备份压缩包缺少 manifest.json 或 accounts.json")
	}

	dir := backupDataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return stats, fmt.Errorf("创建数据目录失败: %w", err)
	}

	// 按固定顺序加锁，防止导入期间后台巡检或界面写操作把旧快照写回磁盘
	configMu.Lock()
	accountsMu.Lock()
	groupsMu.Lock()
	slotMu.Lock()

	var importErr error
	func() {
		defer slotMu.Unlock()
		defer groupsMu.Unlock()
		defer accountsMu.Unlock()
		defer configMu.Unlock()

		for _, it := range items {
			raw, rerr := readZipEntryBytes(it.file)
			if rerr != nil {
				importErr = fmt.Errorf("读取压缩包条目 %s 失败: %w", it.path, rerr)
				return
			}

			switch {
			case it.path == "manifest.json":
				continue

			case it.path == "accounts.json":
				var exported []exportAccount
				if err := json.Unmarshal(raw, &exported); err != nil {
					importErr = fmt.Errorf("解析 accounts.json 失败: %w", err)
					return
				}
				restored, perr := fromPortableAccounts(exported)
				if perr != nil {
					importErr = perr
					return
				}
				b, merr := json.MarshalIndent(restored, "", "  ")
				if merr != nil {
					importErr = fmt.Errorf("序列化账号失败: %w", merr)
					return
				}
				if werr := secretfile.WriteFile(filepath.Join(dir, "accounts.json"), b, 0o600); werr != nil {
					importErr = fmt.Errorf("写入 accounts.json 失败: %w", werr)
					return
				}
				stats.Accounts = len(restored)

			case it.path == "config.json":
				var cfg Config
				if err := json.Unmarshal(raw, &cfg); err != nil {
					importErr = fmt.Errorf("解析 config.json 失败: %w", err)
					return
				}
				b, merr := json.MarshalIndent(cfg, "", "  ")
				if merr != nil {
					importErr = fmt.Errorf("序列化配置失败: %w", merr)
					return
				}
				if werr := secretfile.WriteFile(filepath.Join(dir, "config.json"), b, 0o600); werr != nil {
					importErr = fmt.Errorf("写入 config.json 失败: %w", werr)
					return
				}

			case it.path == "groups.json":
				var groups []LaunchGroup
				if err := json.Unmarshal(raw, &groups); err != nil {
					importErr = fmt.Errorf("解析 groups.json 失败: %w", err)
					return
				}
				if groups == nil {
					groups = []LaunchGroup{}
				}
				b, merr := json.MarshalIndent(groups, "", "  ")
				if merr != nil {
					importErr = fmt.Errorf("序列化启动组失败: %w", merr)
					return
				}
				if werr := secretfile.WriteFile(filepath.Join(dir, "groups.json"), b, 0o600); werr != nil {
					importErr = fmt.Errorf("写入 groups.json 失败: %w", werr)
					return
				}
				stats.Groups = len(groups)

			case it.path == "hostslots.json":
				var ledger slotLedger
				if err := json.Unmarshal(raw, &ledger); err != nil {
					importErr = fmt.Errorf("解析 hostslots.json 失败: %w", err)
					return
				}
				b, merr := json.MarshalIndent(ledger, "", "  ")
				if merr != nil {
					importErr = fmt.Errorf("序列化 hostslots.json 失败: %w", merr)
					return
				}
				if werr := secretfile.WriteFile(filepath.Join(dir, "hostslots.json"), b, 0o600); werr != nil {
					importErr = fmt.Errorf("写入 hostslots.json 失败: %w", werr)
					return
				}

			case it.path == "current.txt":
				if werr := writePlainFileAtomic(filepath.Join(dir, "current.txt"), raw); werr != nil {
					importErr = fmt.Errorf("写入 current.txt 失败: %w", werr)
					return
				}

			case it.path == "protocol.json":
				if !json.Valid(raw) {
					importErr = errors.New("protocol.json 不是合法 JSON")
					return
				}
				if werr := writePlainFileAtomic(filepath.Join(dir, "protocol.json"), raw); werr != nil {
					importErr = fmt.Errorf("写入 protocol.json 失败: %w", werr)
					return
				}

			case strings.HasPrefix(it.path, "devices/"):
				base := strings.TrimPrefix(it.path, "devices/")
				if !allowedBackupDeviceFiles[base] {
					continue
				}
				if !json.Valid(raw) {
					importErr = fmt.Errorf("设备文件 %s 不是合法 JSON", base)
					return
				}
				if werr := secretfile.WriteFile(filepath.Join(dir, base), raw, 0o600); werr != nil {
					importErr = fmt.Errorf("写入设备文件 %s 失败: %w", base, werr)
					return
				}
				stats.Devices++

			case strings.HasPrefix(it.path, "profiles/"):
				rel := strings.TrimPrefix(it.path, "profiles/")
				profRoot := filepath.Join(dir, "profiles")
				dst := filepath.Join(profRoot, filepath.FromSlash(rel))
				if !isWithinDir(profRoot, dst) {
					importErr = fmt.Errorf("profiles 目标路径越界: %s", it.path)
					return
				}
				if werr := writePlainFileAtomic(dst, raw); werr != nil {
					importErr = fmt.Errorf("写入 %s 失败: %w", it.path, werr)
					return
				}
				stats.Profiles++

			case strings.HasPrefix(it.path, "weblogin/"):
				rel := strings.TrimPrefix(it.path, "weblogin/")
				webRoot := filepath.Join(dir, "weblogin")
				dst := filepath.Join(webRoot, filepath.FromSlash(rel))
				if !isWithinDir(webRoot, dst) {
					importErr = fmt.Errorf("weblogin 目标路径越界: %s", it.path)
					return
				}
				if werr := writePlainFileAtomic(dst, raw); werr != nil {
					importErr = fmt.Errorf("写入 %s 失败: %w", it.path, werr)
					return
				}
				stats.WebLoginFiles++
			}
		}
	}()
	if importErr != nil {
		return stats, importErr
	}

	refreshImportedRuntime(dir)
	return stats, nil
}

// importLegacyJSONBackup 兼容导入旧版 v1（单文件 JSON 快照）备份。
func importLegacyJSONBackup(data []byte) (backupStats, error) {
	var stats backupStats
	var snap legacyExportSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return stats, fmt.Errorf("解析 JSON 备份失败: %w", err)
	}
	if snap.Version != 1 {
		return stats, fmt.Errorf("不支持的 JSON 备份版本: %d", snap.Version)
	}

	dir := backupDataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return stats, fmt.Errorf("创建数据目录失败: %w", err)
	}

	accounts := snap.Accounts
	if accounts == nil {
		accounts = []Account{}
	}
	groups := snap.Groups
	if groups == nil {
		groups = []LaunchGroup{}
	}

	configMu.Lock()
	accountsMu.Lock()
	groupsMu.Lock()

	var importErr error
	func() {
		defer groupsMu.Unlock()
		defer accountsMu.Unlock()
		defer configMu.Unlock()

		accBytes, err := json.MarshalIndent(accounts, "", "  ")
		if err != nil {
			importErr = fmt.Errorf("序列化账号失败: %w", err)
			return
		}
		if err := secretfile.WriteFile(filepath.Join(dir, "accounts.json"), accBytes, 0o600); err != nil {
			importErr = fmt.Errorf("写入 accounts.json 失败: %w", err)
			return
		}

		cfgBytes, err := json.MarshalIndent(snap.Config, "", "  ")
		if err != nil {
			importErr = fmt.Errorf("序列化配置失败: %w", err)
			return
		}
		if err := secretfile.WriteFile(filepath.Join(dir, "config.json"), cfgBytes, 0o600); err != nil {
			importErr = fmt.Errorf("写入 config.json 失败: %w", err)
			return
		}

		grpBytes, err := json.MarshalIndent(groups, "", "  ")
		if err != nil {
			importErr = fmt.Errorf("序列化启动组失败: %w", err)
			return
		}
		if err := secretfile.WriteFile(filepath.Join(dir, "groups.json"), grpBytes, 0o600); err != nil {
			importErr = fmt.Errorf("写入 groups.json 失败: %w", err)
			return
		}

		if cur := strings.TrimSpace(snap.CurrentKey); cur != "" {
			if err := writePlainFileAtomic(filepath.Join(dir, "current.txt"), []byte(cur)); err != nil {
				importErr = fmt.Errorf("写入 current.txt 失败: %w", err)
				return
			}
		}
	}()
	if importErr != nil {
		return stats, importErr
	}

	stats.Accounts = len(accounts)
	stats.Groups = len(groups)
	refreshImportedRuntime(dir)
	return stats, nil
}

// importBackupFile 根据备份文件格式（.json 旧版快照 或 .zip 便携备份）执行恢复。
func importBackupFile(backupPath string) (backupStats, error) {
	if strings.EqualFold(filepath.Ext(backupPath), ".json") {
		raw, err := os.ReadFile(backupPath)
		if err != nil {
			return backupStats{}, fmt.Errorf("读取备份文件失败: %w", err)
		}
		return importLegacyJSONBackup(raw)
	}
	f, err := os.Open(backupPath)
	if err != nil {
		return backupStats{}, fmt.Errorf("打开备份压缩包失败: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return backupStats{}, fmt.Errorf("读取备份文件信息失败: %w", err)
	}
	return importBackupZip(f, st.Size())
}

// importDataDialog 弹出系统文件选择框并导入 .zip 或旧版 .json 备份；取消时返回 cancelled=true。
func importDataDialog() (map[string]any, error) {
	filter := "备份文件 (*.zip;*.json)\x00*.zip;*.json\x00所有文件 (*.*)\x00*.*\x00\x00"
	backupPath, err := win.PickBackupFile("选择要导入的备份文件", filter)
	if err != nil {
		return nil, err
	}
	if backupPath == "" {
		return map[string]any{"ok": true, "cancelled": true}, nil
	}
	stats, err := importBackupFile(backupPath)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":       true,
		"path":     backupPath,
		"accounts": stats.Accounts,
		"groups":   stats.Groups,
		"devices":  stats.Devices,
		"cookies":  stats.WebLoginFiles,
	}, nil
}
