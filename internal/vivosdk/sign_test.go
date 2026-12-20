package vivosdk

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestSignSaltLength(t *testing.T) {
	if got := len(signSalt); got != 361 {
		t.Fatalf("signSalt 长度应为 361 字节，实际为 %d", got)
	}
}

func TestMD5Hex(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "d41d8cd98f00b204e9800998ecf8427e"},
		{"abc", "900150983cd24fb0d6963f7d28e17f72"},
		{"test_password_123", "c28c1c5174a5d292d57c9e9f9d4a62d8"},
	}
	for _, tc := range cases {
		// 用标准库计算参照值，避免手工常量笔误。
		sum := md5.Sum([]byte(tc.in))
		expected := hex.EncodeToString(sum[:])
		if got := MD5Hex(tc.in); got != expected {
			t.Fatalf("MD5Hex(%q) = %q，期望 %q", tc.in, got, expected)
		}
		if len(MD5Hex(tc.in)) != 32 {
			t.Fatalf("MD5Hex 长度应为 32")
		}
	}
}

func TestSignGoldenAndProperties(t *testing.T) {
	// 构造一组包含空串、数字、中文与已存在 "s" 键的参数映射。
	params := map[string]string{
		"account":    "13800138000",
		"pwd":        MD5Hex("test_password"),
		"e":          "1",
		"pkgName":    PkgName,
		"model":      "V2241A",
		"from":       PkgName + "_game",
		"locale":     "zh_CN",
		"verCode":    VerCode,
		"androidVer": "33",
		"imei":       "012345678987654",
		"ec":         "",
		"cloud_game": "1",
		"s":          "2|999999999", // 必须被忽略
	}

	// 按规范独立演算基准黄金值（注意 ASCII 字典序：数字 '0'-'9' < 大写 'A'-'Z' < 小写 'a'-'z'）：
	// test_password 的 MD5 为 "16ec1e870b5c0c980f877292e411c194"，以 '1' 开头，排在 "138..." 之后、"33" 之前。
	pwdMD5 := MD5Hex("test_password")
	raw := ":" + strings.Join([]string{
		"",
		"012345678987654",
		"1",
		"1",
		"13800138000",
		pwdMD5,
		"33",
		"V2241A",
		VerCode,
		PkgName,
		PkgName + "_game",
		"zh_CN",
	}, ":")
	sum := md5.Sum([]byte(signSalt + raw))
	oldMD5 := hex.EncodeToString(sum[:])
	rev := make([]byte, len(oldMD5))
	for i := range oldMD5 {
		rev[i] = oldMD5[len(oldMD5)-1-i]
	}
	reMD5 := string(rev)
	a, err := strconv.ParseUint(reMD5[7:14], 16, 64)
	if err != nil {
		t.Fatalf("解析 remd5[7:14] 失败: %v", err)
	}
	b, err := strconv.ParseUint(reMD5[14:24], 16, 64)
	if err != nil {
		t.Fatalf("解析 remd5[14:24] 失败: %v", err)
	}
	want := fmt.Sprintf("2|%d", uint32(a+b))

	got := Sign(params)
	if got != want {
		t.Fatalf("Sign() = %q，期望 %q", got, want)
	}

	// 验证剔除 "s" 后签名不变。
	delete(params, "s")
	if got2 := Sign(params); got2 != got {
		t.Fatalf("移除 s 键后签名变化：%q != %q", got2, got)
	}

	// 验证键名无关性：仅交换键名，签名应保持一致。
	renamed := map[string]string{
		"k01": params["account"],
		"k02": params["pwd"],
		"k03": params["e"],
		"k04": params["pkgName"],
		"k05": params["model"],
		"k06": params["from"],
		"k07": params["locale"],
		"k08": params["verCode"],
		"k09": params["androidVer"],
		"k10": params["imei"],
		"k11": params["ec"],
		"k12": params["cloud_game"],
	}
	if got3 := Sign(renamed); got3 != got {
		t.Fatalf("仅变更键名后签名应一致，得到 %q，期望 %q", got3, got)
	}
}

func TestSignExactVector(t *testing.T) {
	// 最小确定性输入向量验证，确保跨平台及后续重构输出稳定。
	params := map[string]string{
		"b": "alpha",
		"a": "beta",
	}
	// raw = ":alpha:beta"
	sum := md5.Sum([]byte(signSalt + ":alpha:beta"))
	oldMD5 := hex.EncodeToString(sum[:])
	var rev strings.Builder
	for i := len(oldMD5) - 1; i >= 0; i-- {
		rev.WriteByte(oldMD5[i])
	}
	reMD5 := rev.String()
	a, _ := strconv.ParseUint(reMD5[7:14], 16, 64)
	b, _ := strconv.ParseUint(reMD5[14:24], 16, 64)
	want := fmt.Sprintf("2|%d", uint32(a+b))

	if got := Sign(params); got != want {
		t.Fatalf("Sign(alpha, beta) = %q，期望 %q", got, want)
	}
	if !strings.HasPrefix(want, "2|") {
		t.Fatalf("签名结果应以 2| 开头: %q", want)
	}
}

func TestDeviceHelpers(t *testing.T) {
	def := DefaultDevice()
	if def.Model == "" || len(def.IMEI) != 15 || len(def.EC) != 16 || def.AndroidVer != "33" {
		t.Fatalf("DefaultDevice 返回字段不合法: %+v", def)
	}

	rnd := RandomDevice()
	if rnd.Model == "" {
		t.Fatalf("RandomDevice.Model 不应为空")
	}
	if rnd.AndroidVer != "33" {
		t.Fatalf("RandomDevice.AndroidVer 应为 33，实际 %q", rnd.AndroidVer)
	}
	if len(rnd.IMEI) != 15 {
		t.Fatalf("RandomDevice.IMEI 长度应为 15，实际 %q", rnd.IMEI)
	}
	for i, ch := range rnd.IMEI {
		if ch < '0' || ch > '9' {
			t.Fatalf("RandomDevice.IMEI 第 %d 位非数字: %q", i, rnd.IMEI)
		}
	}
	if len(rnd.EC) != 16 {
		t.Fatalf("RandomDevice.EC 长度应为 16，实际 %q", rnd.EC)
	}
	if _, err := hex.DecodeString(rnd.EC); err != nil {
		t.Fatalf("RandomDevice.EC 不是合法十六进制串 %q: %v", rnd.EC, err)
	}
}
