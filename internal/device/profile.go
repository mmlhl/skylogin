package device

// 设备指纹：SAUTH 和华为接口都会校验"同一个账号是否总在同一台设备上"，
// 所以这两份指纹要落盘复用，不能每次随机。

import (
	"encoding/json"
	"os"
	"path/filepath"

	"skylogin/internal/phone"
	"skylogin/internal/secretfile"
)

// ClientProfile 是 SAUTH 里 udid / sdklog 用到的那组参数。
type ClientProfile struct {
	DeviceModel string `json:"device_model"`
	OSName      string `json:"os_name"`
	OSVer       string `json:"os_ver"`
	Udid        string `json:"udid"`
	AppVer      string `json:"app_ver"`
	Imei        string `json:"imei"`
	CountryCode string `json:"country_code"`
	IsEmulator  int    `json:"is_emulator"`
	IsRoot      int    `json:"is_root"`
	Oaid        string `json:"oaid"`
}

// AndroidProfile 是华为 silent_token / getGameAuthSign 需要的手机信息。
type AndroidProfile struct {
	DeviceID       string `json:"deviceId"`
	DeviceUUID     string `json:"device_uuid"`
	Brand          string `json:"brand"`
	RomVersion     string `json:"romVersion"`
	AndroidVersion string `json:"androidVersion"`
	Manufacturer   string `json:"manufacturer"`
	PhoneType      string `json:"phoneType"`
	DeviceIDType   int    `json:"deviceIdType"`
}

// Udid16 是华为接口认的 device_id：uuid 去掉横线后取前 16 位。
func (p *AndroidProfile) Udid16() string {
	out := make([]byte, 0, 16)
	for i := 0; i < len(p.DeviceUUID) && len(out) < 16; i++ {
		if p.DeviceUUID[i] != '-' {
			out = append(out, p.DeviceUUID[i])
		}
	}
	return string(out)
}

// LoadOrCreateClient 读取已有指纹；没有或损坏就生成一份并存盘。
// 若路径文件名为 sdk_device.json，则透明路由到同目录的统一仓库 devices.json。
func LoadOrCreateClient(path string) (*ClientProfile, error) {
	if filepath.Base(path) == legacyClientFile {
		return LoadOrCreateClientInDir(filepath.Dir(path))
	}
	if raw, err := secretfile.ReadFile(path); err == nil {
		var p ClientProfile
		if json.Unmarshal(raw, &p) == nil && p.Udid != "" {
			if !secretfile.IsEncrypted(path) {
				_ = writeJSON(path, &p) // 旧明文：顺手升级加密
			}
			return &p, nil
		}
	}
	p := newClientProfile()
	if err := writeJSON(path, p); err != nil {
		return nil, err
	}
	return p, nil
}

// newClientProfile 生成默认 SAUTH 客户端设备指纹。
func newClientProfile() *ClientProfile {
	return &ClientProfile{
		DeviceModel: "M2102K1AC",
		OSName:      "android",
		OSVer:       "12",
		Udid:        randomHex(8),
		AppVer:      "157",
		Imei:        randomDigits(15),
		CountryCode: "CN",
		IsEmulator:  0,
		IsRoot:      0,
	}
}

// LoadOrCreateAndroid 同上，给华为/通用安卓渠道用。
// 若路径文件名为 huawei_device.json 或 android.json，则透明路由到同目录的 devices.json。
func LoadOrCreateAndroid(path string) (*AndroidProfile, error) {
	switch filepath.Base(path) {
	case legacyHuaweiFile:
		return LoadOrCreateHuaweiInDir(filepath.Dir(path))
	case legacyAndroidFile:
		return LoadOrCreateAndroidInDir(filepath.Dir(path))
	}
	if raw, err := secretfile.ReadFile(path); err == nil {
		var p AndroidProfile
		if json.Unmarshal(raw, &p) == nil && p.DeviceUUID != "" {
			if !secretfile.IsEncrypted(path) {
				_ = writeJSON(path, &p)
			}
			return &p, nil
		}
	}
	p := newHuaweiAndroidProfile()
	if err := writeJSON(path, p); err != nil {
		return nil, err
	}
	return p, nil
}

// newHuaweiAndroidProfile 从共享机型库挑一台华为/荣耀机型并生成指纹。
func newHuaweiAndroidProfile() *AndroidProfile {
	// 机型从共享的手机库里挑一台华为系：品牌、型号、系统版本必须对得上。
	// 以前这里是写死 brand + "SM-G9910"（三星型号），自相矛盾。
	hw := phone.RandomFrom(func(d phone.Device) bool {
		return d.Vendor == "HUAWEI" || d.Vendor == "HONOR"
	})
	return &AndroidProfile{
		DeviceID:       randomHex(32),
		DeviceUUID:     newUUID(),
		Brand:          hw.Vendor,
		RomVersion:     "V417IR release-keys",
		AndroidVersion: hw.OSRelease,
		Manufacturer:   hw.Vendor,
		PhoneType:      hw.Model,
		DeviceIDType:   4,
	}
}

// writeJSON 存盘（目录不存在就建）。
func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return secretfile.WriteFile(path, raw, 0o644)
}
