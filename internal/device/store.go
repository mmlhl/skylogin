package device

// 统一设备指纹仓库：把各渠道分散的设备档案（sdk_device / huawei_device /
// android / s4399_device / phone_devices）收敛进单个 DPAPI 加密文件
// devices.json，并在首次访问目录时无损、幂等地自动迁移旧文件到归档目录。

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"skylogin/internal/phone"
	"skylogin/internal/secretfile"
)

const (
	// BundleFileName 是统一设备仓库的文件名。
	BundleFileName = "devices.json"
	// LegacyBackupDir 是迁移成功后旧设备文件的归档子目录名。
	LegacyBackupDir = "legacy_devices_backup"

	bundleVersion = 1

	legacyClientFile = "sdk_device.json"
	legacyHuaweiFile = "huawei_device.json"
	legacyAndroidFile = "android.json"
	legacyM4399File  = "s4399_device.json"
	legacyPhoneFile  = "phone_devices.json"
)

// M4399Profile 是 4399 侧的稳定设备身份，与账号凭证绑定。
type M4399Profile struct {
	DeviceIdentifier string `json:"device_identifier"`
	Udid             string `json:"udid"`
}

// NewM4399Profile 生成 4399 SDK 风格的 62 位 UDID：
// 时间戳(14) + 随机十六进制(32) + "00" + md5("cn.m4399.uuid"+prefix)[:14]。
func NewM4399Profile() M4399Profile {
	prefix := time.Now().Format("20060102150405") + randomHex(16) + "00"
	sum := md5.Sum([]byte("cn.m4399.uuid" + prefix))
	return M4399Profile{
		DeviceIdentifier: "pc-skylogin",
		Udid:             prefix + hex.EncodeToString(sum[:])[:14],
	}
}

// Bundle 是 devices.json 的顶层持久化结构。
type Bundle struct {
	Version int                     `json:"version"`
	Client  *ClientProfile          `json:"client,omitempty"`
	Huawei  *AndroidProfile         `json:"huawei,omitempty"`
	Android *AndroidProfile         `json:"android,omitempty"`
	M4399   *M4399Profile           `json:"m4399,omitempty"`
	Phones  map[string]phone.Device `json:"phones,omitempty"`
}

// DeviceSummary 是面向展示层的单账号渠道设备摘要。
type DeviceSummary struct {
	Kind       string `json:"kind"`
	Model      string `json:"model"`
	OS         string `json:"os"`
	ID         string `json:"id"`
	SourceFile string `json:"sourceFile"`
}

// storeMu 串行化 devices.json 的全部读取、迁移与落盘操作。
var storeMu sync.Mutex

// MigrateLegacy 将 dir 下的旧版 5 个设备文件无损合并进 devices.json。
// 迁移先加密写盘 devices.json，成功后再把已迁移的旧文件移入 legacy_devices_backup/；
// 多次调用幂等，不会覆盖 devices.json 中已有条目。
func MigrateLegacy(dir string) (*Bundle, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	return migrateLegacyLocked(dir)
}

// LoadBundle 读取 dir 下的统一设备仓库（必要时自动执行旧文件迁移）。
func LoadBundle(dir string) (*Bundle, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	return migrateLegacyLocked(dir)
}

// LoadOrCreateClientInDir 从 dir/devices.json 读取或生成 SAUTH 客户端指纹。
func LoadOrCreateClientInDir(dir string) (*ClientProfile, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	b, err := migrateLegacyLocked(dir)
	if err != nil {
		return nil, err
	}
	if b.Client != nil && b.Client.Udid != "" {
		cp := *b.Client
		return &cp, nil
	}
	p := newClientProfile()
	b.Client = p
	if err := saveBundleLocked(dir, b); err != nil {
		return nil, err
	}
	cp := *p
	return &cp, nil
}

// LoadOrCreateHuaweiInDir 从 dir/devices.json 读取或生成华为直连设备指纹。
func LoadOrCreateHuaweiInDir(dir string) (*AndroidProfile, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	b, err := migrateLegacyLocked(dir)
	if err != nil {
		return nil, err
	}
	if b.Huawei != nil && b.Huawei.DeviceUUID != "" {
		cp := *b.Huawei
		return &cp, nil
	}
	p := newHuaweiAndroidProfile()
	b.Huawei = p
	if err := saveBundleLocked(dir, b); err != nil {
		return nil, err
	}
	cp := *p
	return &cp, nil
}

// LoadOrCreateAndroidInDir 从 dir/devices.json 读取或生成通用安卓设备指纹。
func LoadOrCreateAndroidInDir(dir string) (*AndroidProfile, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	b, err := migrateLegacyLocked(dir)
	if err != nil {
		return nil, err
	}
	if b.Android != nil && b.Android.DeviceUUID != "" {
		cp := *b.Android
		return &cp, nil
	}
	p := newHuaweiAndroidProfile()
	b.Android = p
	if err := saveBundleLocked(dir, b); err != nil {
		return nil, err
	}
	cp := *p
	return &cp, nil
}

// LoadOrCreateM4399InDir 从 dir/devices.json 读取或生成 4399 设备身份。
func LoadOrCreateM4399InDir(dir string) (M4399Profile, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	b, err := migrateLegacyLocked(dir)
	if err != nil {
		return M4399Profile{}, err
	}
	if b.M4399 != nil && b.M4399.Udid != "" && b.M4399.DeviceIdentifier != "" {
		return *b.M4399, nil
	}
	m := NewM4399Profile()
	b.M4399 = &m
	if err := saveBundleLocked(dir, b); err != nil {
		return m, err
	}
	return m, nil
}

// LoadOrCreatePhoneInDir 从 dir/devices.json 按 scope/key 读取或分配真机档案。
func LoadOrCreatePhoneInDir(dir, scope, key string) (*phone.Device, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	b, err := migrateLegacyLocked(dir)
	if err != nil {
		return nil, err
	}
	id := scope + "/" + key
	if b.Phones != nil {
		if d, ok := b.Phones[id]; ok && d.Valid() {
			cp := d
			return &cp, nil
		}
	}
	d := phone.Random()
	if b.Phones == nil {
		b.Phones = map[string]phone.Device{}
	}
	b.Phones[id] = d
	if err := saveBundleLocked(dir, b); err != nil {
		return &d, err
	}
	cp := d
	return &cp, nil
}

// SummarizeChannelDevice 返回指定渠道账号当前使用的设备摘要（型号、系统、脱敏短 ID 与存储文件名）。
func SummarizeChannelDevice(dir, ch, source, loginUser, accDevID, mpayDevID string) DeviceSummary {
	_ = source
	b, _ := LoadBundle(dir)
	if b == nil {
		b = &Bundle{Version: bundleVersion}
	}

	out := DeviceSummary{
		Kind:       ch,
		SourceFile: BundleFileName,
	}

	switch ch {
	case "netease":
		out.Kind = "netease"
		devID := firstNonEmpty(accDevID, mpayDevID)
		if b.Client != nil {
			out.Model = b.Client.DeviceModel
			out.OS = formatClientOS(b.Client)
			devID = firstNonEmpty(devID, b.Client.Udid)
		} else {
			out.Model = "PC / MPay"
			out.OS = "Windows"
		}
		out.ID = shortDeviceID(devID)

	case "", "huawei":
		out.Kind = "huawei"
		ap := b.Huawei
		if ap == nil {
			ap = b.Android
		}
		if ap != nil {
			out.Model = strings.TrimSpace(ap.Brand + " " + ap.PhoneType)
			if ap.AndroidVersion != "" {
				out.OS = "Android " + ap.AndroidVersion
			}
			out.ID = shortDeviceID(firstNonEmpty(ap.DeviceUUID, ap.DeviceID, accDevID))
		} else if b.Client != nil {
			out.Model = b.Client.DeviceModel
			out.OS = formatClientOS(b.Client)
			out.ID = shortDeviceID(firstNonEmpty(accDevID, b.Client.Udid))
		} else {
			out.ID = shortDeviceID(accDevID)
		}

	case "m4399":
		out.Kind = "m4399"
		if b.M4399 != nil {
			out.Model = firstNonEmpty(b.M4399.DeviceIdentifier, "pc-skylogin")
			out.OS = "Android 13"
			out.ID = shortDeviceID(b.M4399.Udid)
		} else if b.Client != nil {
			out.Model = b.Client.DeviceModel
			out.OS = formatClientOS(b.Client)
			out.ID = shortDeviceID(firstNonEmpty(accDevID, b.Client.Udid))
		} else {
			out.ID = shortDeviceID(accDevID)
		}

	case "uc_platform":
		out.Kind = "uc_platform"
		if d, ok := lookupPhone(b, "uc", loginUser); ok {
			out.Model = strings.TrimSpace(d.Vendor + " " + d.Model)
			out.OS = "Android " + d.OSRelease
			out.ID = shortDeviceID(d.AndroidID)
		} else if b.Client != nil {
			out.Model = b.Client.DeviceModel
			out.OS = formatClientOS(b.Client)
			out.ID = shortDeviceID(firstNonEmpty(accDevID, b.Client.Udid))
		} else {
			out.ID = shortDeviceID(accDevID)
		}

	case "vivo":
		out.Kind = "vivo"
		if d, ok := lookupPhone(b, "vivo", loginUser); ok {
			out.Model = strings.TrimSpace(d.Vendor + " " + d.Model)
			out.OS = "Android " + d.OSRelease
			out.ID = shortDeviceID(d.AndroidID)
		} else if b.Client != nil {
			out.Model = b.Client.DeviceModel
			out.OS = formatClientOS(b.Client)
			out.ID = shortDeviceID(firstNonEmpty(accDevID, b.Client.Udid))
		} else {
			out.ID = shortDeviceID(accDevID)
		}

	case "bilibili", "myapp":
		if b.Client != nil {
			out.Model = b.Client.DeviceModel
			out.OS = formatClientOS(b.Client)
			out.ID = shortDeviceID(firstNonEmpty(accDevID, b.Client.Udid))
		} else {
			out.ID = shortDeviceID(accDevID)
		}

	default:
		if b.Android != nil {
			out.Model = strings.TrimSpace(b.Android.Brand + " " + b.Android.PhoneType)
			if b.Android.AndroidVersion != "" {
				out.OS = "Android " + b.Android.AndroidVersion
			}
			out.ID = shortDeviceID(firstNonEmpty(accDevID, b.Android.DeviceUUID))
		} else if b.Client != nil {
			out.Model = b.Client.DeviceModel
			out.OS = formatClientOS(b.Client)
			out.ID = shortDeviceID(firstNonEmpty(accDevID, b.Client.Udid))
		} else {
			out.ID = shortDeviceID(accDevID)
		}
	}

	return out
}

// migrateLegacyLocked 在持有 storeMu 时执行读取、旧文件合并、写盘与归档。
func migrateLegacyLocked(dir string) (*Bundle, error) {
	if dir == "" {
		dir = "."
	}
	bundlePath := filepath.Join(dir, BundleFileName)

	var b Bundle
	bundleExisted := false
	if _, statErr := os.Stat(bundlePath); statErr == nil {
		raw, err := secretfile.ReadFile(bundlePath)
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败: %w", BundleFileName, err)
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, fmt.Errorf("解析 %s 失败: %w", BundleFileName, err)
		}
		bundleExisted = true
	} else if !os.IsNotExist(statErr) {
		return nil, statErr
	}

	if b.Version == 0 {
		b.Version = bundleVersion
	}

	var migratedFiles []string

	// 1. sdk_device.json -> Client
	if raw, ok := readLegacyIfExists(filepath.Join(dir, legacyClientFile)); ok {
		var p ClientProfile
		if json.Unmarshal(raw, &p) == nil && p.Udid != "" {
			if b.Client == nil || b.Client.Udid == "" {
				b.Client = &p
				migratedFiles = append(migratedFiles, legacyClientFile)
			}
		}
	}

	// 2. huawei_device.json -> Huawei
	if raw, ok := readLegacyIfExists(filepath.Join(dir, legacyHuaweiFile)); ok {
		var p AndroidProfile
		if json.Unmarshal(raw, &p) == nil && p.DeviceUUID != "" {
			if b.Huawei == nil || b.Huawei.DeviceUUID == "" {
				b.Huawei = &p
				migratedFiles = append(migratedFiles, legacyHuaweiFile)
			}
		}
	}

	// 3. android.json -> Android
	if raw, ok := readLegacyIfExists(filepath.Join(dir, legacyAndroidFile)); ok {
		var p AndroidProfile
		if json.Unmarshal(raw, &p) == nil && p.DeviceUUID != "" {
			if b.Android == nil || b.Android.DeviceUUID == "" {
				b.Android = &p
				migratedFiles = append(migratedFiles, legacyAndroidFile)
			}
		}
	}

	// 4. s4399_device.json -> M4399
	if raw, ok := readLegacyIfExists(filepath.Join(dir, legacyM4399File)); ok {
		var m M4399Profile
		if json.Unmarshal(raw, &m) == nil && m.Udid != "" && m.DeviceIdentifier != "" {
			if b.M4399 == nil || b.M4399.Udid == "" || b.M4399.DeviceIdentifier == "" {
				b.M4399 = &m
				migratedFiles = append(migratedFiles, legacyM4399File)
			}
		}
	}

	// 5. phone_devices.json -> Phones（逐条校验 Valid()，不覆盖 devices.json 中已有记录）
	if raw, ok := readLegacyIfExists(filepath.Join(dir, legacyPhoneFile)); ok {
		var phones map[string]phone.Device
		if json.Unmarshal(raw, &phones) == nil && len(phones) > 0 {
			mergedAny := false
			for k, d := range phones {
				if !d.Valid() {
					continue
				}
				if b.Phones == nil {
					b.Phones = map[string]phone.Device{}
				}
				if existing, exists := b.Phones[k]; !exists || !existing.Valid() {
					b.Phones[k] = d
					mergedAny = true
				}
			}
			if mergedAny {
				migratedFiles = append(migratedFiles, legacyPhoneFile)
			}
		}
	}

	if len(migratedFiles) > 0 {
		// 先加密落盘 devices.json，确认写成功后再归档旧文件。
		if err := saveBundleLocked(dir, &b); err != nil {
			return nil, err
		}
		archiveMigratedFiles(dir, migratedFiles)
	} else if bundleExisted && !secretfile.IsEncrypted(bundlePath) {
		// 若已有 devices.json 是明文格式，顺手升级为 DPAPI 加密存储。
		_ = saveBundleLocked(dir, &b)
	}

	return &b, nil
}

// readLegacyIfExists 判断旧文件是否存在并读取其解密/明文内容。
func readLegacyIfExists(path string) ([]byte, bool) {
	if _, err := os.Stat(path); err != nil {
		return nil, false
	}
	raw, err := secretfile.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return raw, true
}

// saveBundleLocked 将 Bundle 序列化后通过 DPAPI 写入 dir/devices.json。
func saveBundleLocked(dir string, b *Bundle) error {
	if dir == "" {
		dir = "."
	}
	if b.Version == 0 {
		b.Version = bundleVersion
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return secretfile.WriteFile(filepath.Join(dir, BundleFileName), raw, 0o600)
}

// archiveMigratedFiles 把已成功合并的旧文件移动到 legacy_devices_backup/，避免覆盖既有备份。
func archiveMigratedFiles(dir string, files []string) {
	backupDir := filepath.Join(dir, LegacyBackupDir)
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return
	}
	for _, name := range files {
		src := filepath.Join(dir, name)
		dst := uniqueBackupPath(filepath.Join(backupDir, name))
		_ = os.Rename(src, dst)
	}
}

// uniqueBackupPath 若目标备份文件已存在，自动追加 .bak / .bakN 后缀以免覆盖。
func uniqueBackupPath(dst string) string {
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		return dst
	}
	candidate := dst + ".bak"
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	for i := 1; ; i++ {
		numbered := fmt.Sprintf("%s.bak%d", dst, i)
		if _, err := os.Stat(numbered); os.IsNotExist(err) {
			return numbered
		}
	}
}

func lookupPhone(b *Bundle, scope, key string) (phone.Device, bool) {
	if b == nil || b.Phones == nil || key == "" {
		return phone.Device{}, false
	}
	d, ok := b.Phones[scope+"/"+key]
	return d, ok && d.Valid()
}

func formatClientOS(c *ClientProfile) string {
	if c == nil {
		return ""
	}
	if strings.EqualFold(c.OSName, "android") {
		if c.OSVer != "" {
			return "Android " + c.OSVer
		}
		return "Android"
	}
	return strings.TrimSpace(c.OSName + " " + c.OSVer)
}

func shortDeviceID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) <= 10 {
		return id
	}
	return id[:6] + "…" + id[len(id)-4:]
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
