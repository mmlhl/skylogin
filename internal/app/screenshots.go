package app

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"skylogin/internal/fever"
	"skylogin/internal/win"
)

const (
	// mirrorMetaFileName 记录镜像归属账号与目录链接信息，供清理或重启残留回收时溯源。
	mirrorMetaFileName = ".skylogin-mirror-meta.json"
)

var (
	skyImagesRel = filepath.Join("data", "ThatGameCompany", "com.netease.sky", "images")
	skyRecordRel = filepath.Join("data", "ThatGameCompany", "com.netease.sky", "Record", "Record")

	// picturesDirFn 便于离线单测替换系统「图片」库目录。
	picturesDirFn = win.PicturesDir
	// createDirLinkFn 便于单测模拟链接创建成功或降级失败。
	createDirLinkFn = win.CreateDirLink
	// removeDirLinkFn 便于单测校验联接点断开行为。
	removeDirLinkFn = win.RemoveDirLink
	// isReparseDirFn 便于单测判断是否已建立目录链接。
	isReparseDirFn = win.IsReparseDir
)

// mirrorMediaMeta 写入镜像根目录的轻量归属元数据。
type mirrorMediaMeta struct {
	AccountKey      string `json:"account_key"`
	AccountName     string `json:"account_name"`
	TargetDir       string `json:"target_dir,omitempty"`
	LinkedImages    bool   `json:"linked_images,omitempty"`
	LinkedRecord    bool   `json:"linked_record,omitempty"`
	TargetExisted   bool   `json:"target_existed,omitempty"`
	CreatedAtUnixMs int64  `json:"created_at_unix_ms"`
}

// mediaFileStamp 记录单个媒体文件在启动前的元数据指纹，用于单开本体目录增量 Diff。
type mediaFileStamp struct {
	Size       int64
	ModUnixNan int64
}

// mediaSnapshot 记录单开本体目录启动前已有的截图与录屏，避免退出时误复制历史文件。
type mediaSnapshot struct {
	TakenAt time.Time
	Files   map[string]mediaFileStamp
}

// defaultScreenshotDir 返回默认的截图/录屏归档根目录：用户图片\sky。
func defaultScreenshotDir() string {
	pic, err := picturesDirFn()
	if err != nil || strings.TrimSpace(pic) == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(pic), "sky")
}

// effectiveScreenshotDir 解析当前生效的截图/录屏归档根目录，空配置回退默认目录。
func effectiveScreenshotDir(configured string) string {
	v := strings.TrimSpace(configured)
	if v == "" {
		return defaultScreenshotDir()
	}
	return filepath.Clean(v)
}

// validateScreenshotDir 校验用户选择的截图保存目录：
// 允许已存在且非空目录（方便归档到玩家现有的图片目录），但禁止指向游戏安装目录或镜像目录，
// 防止清理镜像或游戏更新时误删已保存的截图与录屏。
func validateScreenshotDir(dir, skyExe, mirrorRoot string) error {
	v := strings.TrimSpace(dir)
	if v == "" {
		return nil
	}
	absDir, err := filepath.Abs(v)
	if err != nil {
		return fmt.Errorf("截图保存目录路径无效: %w", err)
	}
	if st, err := os.Stat(absDir); err == nil && !st.IsDir() {
		return errors.New("截图保存路径必须是文件夹，不能选择文件")
	}
	if skyExe != "" {
		gameDir, err := filepath.Abs(filepath.Dir(skyExe))
		if err == nil && isSameOrSubPath(absDir, gameDir) {
			return errors.New("截图保存目录不能设在游戏安装目录里面，请换到其他位置")
		}
	}
	if mirrorRoot != "" {
		mRoot, err := filepath.Abs(mirrorRoot)
		if err == nil && isSameOrSubPath(absDir, mRoot) {
			return errors.New("截图保存目录不能设在多开镜像目录里面（清理镜像时会删掉）")
		}
	}
	return nil
}

// isSameOrSubPath 判断 candidate 是否等于 base 或位于 base 目录之下（Windows 大小写不敏感）。
func isSameOrSubPath(candidate, base string) bool {
	c := strings.ToLower(filepath.Clean(candidate))
	b := strings.ToLower(filepath.Clean(base))
	if c == b {
		return true
	}
	if !strings.HasSuffix(b, string(filepath.Separator)) {
		b += string(filepath.Separator)
	}
	return strings.HasPrefix(c, b)
}

// sanitizeFolderSegment 把账号显示名整理成合法的 Windows 子文件夹名。
func sanitizeFolderSegment(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r < 0x20:
			continue
		case strings.ContainsRune(`\/:*?"<>|`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimRight(strings.TrimSpace(b.String()), ". ")
	if s == "" {
		return "未命名账号"
	}
	// 限制目录段长度，避免超长昵称触发路径上限
	if runes := []rune(s); len(runes) > 64 {
		s = strings.TrimRight(strings.TrimSpace(string(runes[:64])), ". ")
		if s == "" {
			return "未命名账号"
		}
	}
	// 规避 Windows 保留设备名（CON/PRN/AUX/NUL/COM1..9/LPT1..9）
	upper := strings.ToUpper(s)
	switch upper {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		s += "_"
	}
	return s
}

// accountMediaDir 计算某个账号对应的截图/录屏归档目录（<保存根目录>\<账号名>）。
func accountMediaDir(baseDir string, acc Account) string {
	if strings.TrimSpace(baseDir) == "" {
		return ""
	}
	return filepath.Join(baseDir, sanitizeFolderSegment(displayName(acc)))
}

// resolveAccountFolderByKey 根据 accountKey 查当前最新账号显示名，查不到时回退记录时的名称。
func resolveAccountFolderByKey(accKey, fallbackName string) string {
	if accKey != "" {
		list, _ := loadAccounts()
		for _, a := range list {
			if accountKey(a) == accKey {
				return sanitizeFolderSegment(displayName(a))
			}
		}
	}
	if strings.TrimSpace(fallbackName) != "" {
		return sanitizeFolderSegment(fallbackName)
	}
	return "未识别账号"
}

// isScreenshotImageFile 判断是否为 images 目录下需要保存的拍照截图文件。
func isScreenshotImageFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".bmp", ".webp", ".heic":
		return true
	default:
		return false
	}
}

// isRecordVideoFile 判断是否为 Record\Record 目录下需要保存的游戏录屏文件。
func isRecordVideoFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".mov", ".mkv", ".avi", ".webm":
		return true
	default:
		return false
	}
}

// writeMirrorMediaMeta 将账号归属与链接状态写入镜像根目录的元数据文件。
func writeMirrorMediaMeta(mirrorDir string, meta mirrorMediaMeta) {
	b, err := json.Marshal(meta)
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(mirrorDir, mirrorMetaFileName), b, 0o644)
}

// readMirrorMediaMeta 读取镜像根目录的归属元数据。
func readMirrorMediaMeta(mirrorDir string) (mirrorMediaMeta, bool) {
	var meta mirrorMediaMeta
	b, err := os.ReadFile(filepath.Join(mirrorDir, mirrorMetaFileName))
	if err != nil {
		return meta, false
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return meta, false
	}
	return meta, true
}

// attachMirrorMediaLinks 在多开镜像就绪后登记账号归属，并在开启自动保存时
// 将镜像内的 images 和 Record\Record 目录直接链接（NTFS Junction/Symlink）到
// <保存目录>\<账号名>；若因目标文件系统不支持链接而失败，则平滑降级为退出/清理时复制。
func attachMirrorMediaLinks(mirrorDir string, acc Account) {
	cfg := loadConfig()
	accKey := accountKey(acc)
	accName := displayName(acc)
	meta := mirrorMediaMeta{
		AccountKey:      accKey,
		AccountName:     accName,
		CreatedAtUnixMs: time.Now().UnixMilli(),
	}

	if cfg.AutoSaveScreenshotsEnabled() {
		baseDir := effectiveScreenshotDir(cfg.ScreenshotDir)
		if baseDir != "" {
			targetDir := accountMediaDir(baseDir, acc)
			meta.TargetDir = targetDir
			if _, err := os.Stat(targetDir); err == nil {
				meta.TargetExisted = true
			}

			imagesLink := filepath.Join(mirrorDir, skyImagesRel)
			if err := createDirLinkFn(imagesLink, targetDir); err == nil {
				meta.LinkedImages = true
			} else {
				logf("截图目录直连失败（将降级为清理时复制）: %s -> %s（%v）", imagesLink, targetDir, err)
			}

			recordLink := filepath.Join(mirrorDir, skyRecordRel)
			if err := createDirLinkFn(recordLink, targetDir); err == nil {
				meta.LinkedRecord = true
			} else {
				logf("录屏目录直连失败（将降级为清理时复制）: %s -> %s（%v）", recordLink, targetDir, err)
			}

			if meta.LinkedImages || meta.LinkedRecord {
				logf("多开媒体目录已直连至账号文件夹: %s -> %s", accName, targetDir)
			}
		}
	}

	writeMirrorMediaMeta(mirrorDir, meta)
}

// captureBaseMediaSnapshot 在单开（本体游戏目录）启动前拍一份已有截图与录屏的轻量快照。
func captureBaseMediaSnapshot(installDir string) *mediaSnapshot {
	snap := &mediaSnapshot{
		TakenAt: time.Now(),
		Files:   make(map[string]mediaFileStamp),
	}
	if strings.TrimSpace(installDir) == "" {
		return snap
	}
	scanMediaDir(filepath.Join(installDir, skyImagesRel), "images", isScreenshotImageFile, func(rel, _ string, info os.FileInfo) {
		snap.Files[rel] = mediaFileStamp{Size: info.Size(), ModUnixNan: info.ModTime().UnixNano()}
	})
	scanMediaDir(filepath.Join(installDir, skyRecordRel), "record", isRecordVideoFile, func(rel, _ string, info os.FileInfo) {
		snap.Files[rel] = mediaFileStamp{Size: info.Size(), ModUnixNan: info.ModTime().UnixNano()}
	})
	return snap
}

// scanMediaDir 扫描指定媒体目录（仅当目录存在且不是重解析点时），按过滤条件回调每个匹配文件。
func scanMediaDir(dir, prefix string, match func(string) bool, fn func(relKey, fullPath string, info os.FileInfo)) {
	if isReparseDirFn(dir) {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !match(d.Name()) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return nil
		}
		relKey := prefix + "/" + strings.ToLower(filepath.ToSlash(rel))
		fn(relKey, p, info)
		return nil
	})
}

// onClientExited 在某个游戏进程退出（正常退出、手动停止、路由回收）后触发一次归档收尾：
// - 单开本体目录：按启动前快照 Diff，仅把本次新拍的照片与录屏复制到账号文件夹（原目录不动）。
// - 多开镜像目录（降级复制模式）：若该镜像未直连且已无存活游戏进程，提前复制归档，无需等到全员退出。
func onClientExited(slot *multiSlot, async bool) {
	if slot == nil || slot.acc == nil || strings.TrimSpace(slot.installDir) == "" {
		return
	}
	if !slot.mediaArchived.CompareAndSwap(false, true) {
		return
	}
	if !loadConfig().AutoSaveScreenshotsEnabled() {
		return
	}
	run := func() {
		if async {
			// 给游戏/录屏进程短暂时间刷盘收尾
			time.Sleep(300 * time.Millisecond)
		}
		if !slot.isMirror {
			archiveBaseInstallDelta(slot)
			return
		}
		// 多开镜像：直连模式下文件已实时落盘；仅在降级未直连且无进程占用时提前复制一份。
		if len(fever.ProcessesFrom(slot.installDir)) > 0 {
			return
		}
		archiveUnlinkedMirrorDir(slot.installDir, resolveSkyPath(), slot.acc)
	}
	if async {
		go run()
	} else {
		run()
	}
}

// archiveBaseInstallDelta 将单开本体目录中本次运行期间新增的截图与录屏复制到账号目录。
func archiveBaseInstallDelta(slot *multiSlot) {
	cfg := loadConfig()
	if !cfg.AutoSaveScreenshotsEnabled() {
		return
	}
	baseDir := effectiveScreenshotDir(cfg.ScreenshotDir)
	if baseDir == "" {
		return
	}
	accName := displayName(*slot.acc)
	destDir := accountMediaDir(baseDir, *slot.acc)
	snap := slot.baseSnapshot

	shouldCopy := func(relKey string, info os.FileInfo) bool {
		if snap != nil {
			old, existed := snap.Files[relKey]
			if !existed {
				return true
			}
			return old.Size != info.Size() || old.ModUnixNan != info.ModTime().UnixNano()
		}
		// 兜底（如热重启恢复的客户端无启动前快照）：按启动时间之后写入的文件筛选
		return !slot.createdAt.IsZero() && !info.ModTime().Before(slot.createdAt.Add(-2*time.Second))
	}

	copied := 0
	copyOne := func(relKey, fullPath string, info os.FileInfo) {
		if !shouldCopy(relKey, info) {
			return
		}
		ok, err := copyMediaFileIdempotent(fullPath, destDir)
		if err != nil {
			logf("单开媒体归档失败（%s）: %v", filepath.Base(fullPath), err)
			return
		}
		if ok {
			copied++
		}
	}

	scanMediaDir(filepath.Join(slot.installDir, skyImagesRel), "images", isScreenshotImageFile, copyOne)
	scanMediaDir(filepath.Join(slot.installDir, skyRecordRel), "record", isRecordVideoFile, copyOne)

	if copied > 0 {
		logf("已自动归档单开账号「%s」的 %d 个新截图/录屏 -> %s", accName, copied, destDir)
	}
}

// prepareMirrorsForCleanup 在清理多开镜像目录之前统一执行：
//  1. 对未直连的镜像（降级模式或旧版本残留镜像）执行一次幂等复制归档（跳过本体硬链接旧文件）；
//  2. 安全断开 images 与 Record\Record 的目录联接点（绝不穿透删目标文件）；
//  3. 若账号目标目录是本次新建且至今为空（且没有其他镜像正在使用它），自动删掉空壳目录。
//
// names 为空时扫描 root 下所有属于 skyExe 的镜像目录。
func prepareMirrorsForCleanup(skyExe, root string, names []string) {
	if root == "" {
		root = fever.MirrorRoot(skyExe, loadConfig().MirrorDir)
	}
	if root == "" {
		return
	}
	if len(names) == 0 {
		if skyExe == "" {
			return
		}
		prefix := filepath.Base(filepath.Dir(skyExe)) + "-"
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
				names = append(names, e.Name())
			}
		}
	}
	if len(names) == 0 {
		return
	}

	// 收集将要清理的目录，逐一处理仍在运行则跳过。
	for _, name := range names {
		dir := filepath.Join(root, name)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		if len(fever.ProcessesFrom(dir)) > 0 {
			continue
		}

		meta, hasMeta := readMirrorMediaMeta(dir)
		// 1. 若开启自动保存，且目录未直连（降级或旧版残留），先做兜底复制归档
		if loadConfig().AutoSaveScreenshotsEnabled() {
			archiveUnlinkedMirrorDir(dir, skyExe, nil)
		}

		// 2. 显式安全断开联接点（仅删重解析点本身，绝不删目标照片）
		_ = removeDirLinkFn(filepath.Join(dir, skyImagesRel))
		_ = removeDirLinkFn(filepath.Join(dir, skyRecordRel))

		// 3. 若本次新建的账号目录仍为空（全程没拍照也没录屏），且没被其他存活镜像指向，则顺手清理空壳
		if hasMeta && !meta.TargetExisted && strings.TrimSpace(meta.TargetDir) != "" {
			if !isTargetDirUsedByOtherMirror(root, name, meta.TargetDir) && isDirEmpty(meta.TargetDir) {
				_ = os.Remove(meta.TargetDir)
			}
		}
	}
}

// isTargetDirUsedByOtherMirror 检查镜像根目录下是否还有其他镜像的 meta 指向同一个目标目录。
func isTargetDirUsedByOtherMirror(root, selfName, targetDir string) bool {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	want := strings.ToLower(filepath.Clean(targetDir))
	for _, e := range entries {
		if !e.IsDir() || strings.EqualFold(e.Name(), selfName) {
			continue
		}
		m, ok := readMirrorMediaMeta(filepath.Join(root, e.Name()))
		if !ok || m.TargetDir == "" {
			continue
		}
		if strings.ToLower(filepath.Clean(m.TargetDir)) == want {
			return true
		}
	}
	return false
}

// archiveUnlinkedMirrorDir 对未直连的多开镜像执行兜底复制归档（跳过与原游戏目录同 inode 的旧硬链接）。
func archiveUnlinkedMirrorDir(mirrorDir, skyExe string, hintAcc *Account) {
	cfg := loadConfig()
	if !cfg.AutoSaveScreenshotsEnabled() {
		return
	}
	baseDir := effectiveScreenshotDir(cfg.ScreenshotDir)
	if baseDir == "" {
		return
	}

	imagesDir := filepath.Join(mirrorDir, skyImagesRel)
	recordDir := filepath.Join(mirrorDir, skyRecordRel)
	imagesUnlinked := !isReparseDirFn(imagesDir)
	recordUnlinked := !isReparseDirFn(recordDir)
	if !imagesUnlinked && !recordUnlinked {
		return
	}

	meta, hasMeta := readMirrorMediaMeta(mirrorDir)
	var folderName string
	switch {
	case hintAcc != nil:
		folderName = sanitizeFolderSegment(displayName(*hintAcc))
	case hasMeta:
		folderName = resolveAccountFolderByKey(meta.AccountKey, meta.AccountName)
	default:
		folderName = "未识别账号"
	}
	destDir := filepath.Join(baseDir, folderName)

	origDir := ""
	if skyExe != "" {
		origDir = filepath.Dir(skyExe)
	}

	copied := 0
	copyIfNew := func(subRel string, match func(string) bool) {
		srcRoot := filepath.Join(mirrorDir, subRel)
		scanMediaDir(srcRoot, subRel, match, func(_ string, fullPath string, info os.FileInfo) {
			// 双保险：若旧版残留镜像硬链接了原目录历史文件，通过 SameFile 精准跳过
			if origDir != "" {
				if rel, err := filepath.Rel(mirrorDir, fullPath); err == nil {
					if origInfo, oerr := os.Stat(filepath.Join(origDir, rel)); oerr == nil && os.SameFile(info, origInfo) {
						return
					}
				}
			}
			ok, err := copyMediaFileIdempotent(fullPath, destDir)
			if err != nil {
				logf("镜像媒体归档失败（%s）: %v", filepath.Base(fullPath), err)
				return
			}
			if ok {
				copied++
			}
		})
	}

	if imagesUnlinked {
		copyIfNew(skyImagesRel, isScreenshotImageFile)
	}
	if recordUnlinked {
		copyIfNew(skyRecordRel, isRecordVideoFile)
	}

	if copied > 0 {
		logf("已自动归档镜像（%s）账号「%s」的 %d 个截图/录屏 -> %s",
			filepath.Base(mirrorDir), folderName, copied, destDir)
	}
}

// copyMediaFileIdempotent 将源文件幂等、原子地复制到目标目录：
// - 目标已存在完全相同内容（大小+SHA256一致）的文件时直接跳过（返回 copied=false, err=nil）；
// - 目标已存在同名但内容不同的文件时自动编号 "name (2).ext"，绝不覆盖已有照片；
// - 保留原文件修改时间，确保按拍照时间排序准确；
// - 读文件遇短暂锁定时自动重试。
func copyMediaFileIdempotent(srcPath, destDir string) (bool, error) {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return false, err
	}

	var srcInfo os.FileInfo
	var srcHash [sha256.Size]byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		srcInfo, err = os.Stat(srcPath)
		if err == nil {
			srcHash, err = sha256File(srcPath)
		}
		if err == nil {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if err != nil {
		return false, err
	}

	base := filepath.Base(srcPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	finalPath := ""
	for idx := 1; idx <= 9999; idx++ {
		cand := base
		if idx > 1 {
			cand = fmt.Sprintf("%s (%d)%s", stem, idx, ext)
		}
		p := filepath.Join(destDir, cand)
		st, statErr := os.Stat(p)
		if os.IsNotExist(statErr) {
			finalPath = p
			break
		}
		if statErr != nil {
			return false, statErr
		}
		if st.Size() == srcInfo.Size() {
			if h, herr := sha256File(p); herr == nil && h == srcHash {
				return false, nil // 内容完全相同，已经归档过
			}
		}
	}
	if finalPath == "" {
		return false, fmt.Errorf("目标目录同名冲突过多: %s", base)
	}

	tmp, err := os.CreateTemp(destDir, ".sky-media-*.tmp")
	if err != nil {
		return false, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	in, err := os.Open(srcPath)
	if err != nil {
		tmp.Close()
		return false, err
	}
	_, copyErr := io.Copy(tmp, in)
	in.Close()
	closeErr := tmp.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}

	mod := srcInfo.ModTime()
	_ = os.Chtimes(tmpPath, mod, mod)

	if err := os.Rename(tmpPath, finalPath); err != nil {
		return false, err
	}
	cleanupTmp = false
	return true, nil
}

// sha256File 计算文件 SHA-256 摘要，用于幂等去重。
func sha256File(path string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, err
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// openScreenshotDir 用系统资源管理器打开当前生效的截图保存目录（不存在时先建好）。
func openScreenshotDir() error {
	dir := effectiveScreenshotDir(loadConfig().ScreenshotDir)
	if dir == "" {
		return errors.New("无法确定截图保存目录")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建截图保存目录失败: %w", err)
	}
	return explorerStartFn(buildExplorerCommand(dir, false))
}
