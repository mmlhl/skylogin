package vivosdk

import (
	"crypto/rand"
	"encoding/hex"
	"math/big"
)

// Device 表示上报给 vivo 服务端的设备环境参数。
type Device struct {
	Model      string
	IMEI       string
	EC         string
	AndroidVer string
}

// commonModels 是随机设备档案可选用的常见 Android 机型列表。
var commonModels = []string{
	"V2241A",
	"V2227A",
	"V2309A",
	"PD2242",
	"vivo X90",
	"vivo S16",
	"RMX3700",
	"2211133C",
}

// DefaultDevice 返回一组确定性的默认设备参数。
func DefaultDevice() Device {
	return Device{
		Model:      "V2241A",
		IMEI:       "012345678987654",
		EC:         "0123456789abcdef",
		AndroidVer: "33",
	}
}

// RandomDevice 生成包含随机 15 位数字 IMEI、16 位小写十六进制 EC 与常见 Android 机型的设备参数。
func RandomDevice() Device {
	return Device{
		Model:      pickRandomModel(),
		IMEI:       randomDigits(15),
		EC:         randomHex(16),
		AndroidVer: "33",
	}
}

// pickRandomModel 从常见机型列表中随机挑选一款机型。
func pickRandomModel() string {
	idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(commonModels))))
	if err != nil {
		return commonModels[0]
	}
	return commonModels[idx.Int64()]
}

// randomDigits 生成指定长度的十进制数字串，首位从 '1'-'9' 开始或按 IMEI 习惯以 '8' 开头。
func randomDigits(n int) string {
	if n <= 0 {
		return ""
	}
	buf := make([]byte, n)
	ten := big.NewInt(10)
	for i := range buf {
		v, err := rand.Int(rand.Reader, ten)
		if err != nil {
			buf[i] = byte('0' + (i % 10))
			continue
		}
		buf[i] = byte('0' + v.Int64())
	}
	if buf[0] == '0' {
		buf[0] = '8'
	}
	return string(buf)
}

// randomHex 生成指定字符数的小写十六进制随机串。
func randomHex(n int) string {
	if n <= 0 {
		return ""
	}
	raw := make([]byte, (n+1)/2)
	if _, err := rand.Read(raw); err != nil {
		return DefaultDevice().EC
	}
	return hex.EncodeToString(raw)[:n]
}
