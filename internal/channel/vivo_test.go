package channel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"skylogin/internal/vivosdk"
)

// 注入脚本：刷新指定小号时脚本里必须带 target；包名必须是光遇 vivo 包；
// 结果统一走 uid + secret schema。
func TestVivoLoginScriptTarget(t *testing.T) {
	withTarget := VivoLoginScript("900001")
	if !strings.Contains(withTarget, `"900001"`) {
		t.Fatal("脚本应嵌入目标小号 id")
	}
	if !strings.Contains(withTarget, VivoGamePackage) {
		t.Fatalf("脚本应包含光遇 vivo 包名 %q", VivoGamePackage)
	}
	if strings.Contains(withTarget, "TARGET = 900001") {
		t.Fatal("target 必须是 JS 字符串而不是裸数字拼接（防注入）")
	}
	empty := VivoLoginScript("")
	if !strings.Contains(empty, `TARGET = ""`) {
		t.Fatal("无目标时 TARGET 应为空字符串")
	}
	if !strings.Contains(withTarget, "secret:") {
		t.Fatal("脚本应回传统一 schema 的 secret 字段")
	}
}

// passport 登录页地址必须指向 vivo 通行证并回跳 joint。
func TestVivoPassportURL(t *testing.T) {
	if !strings.HasPrefix(VivoPassportURL, "https://passport.vivo.com.cn/") {
		t.Fatalf("登录页地址不对: %q", VivoPassportURL)
	}
	if !strings.Contains(VivoPassportURL, "joint.vivo.com.cn") {
		t.Fatal("登录页应回跳 joint.vivo.com.cn")
	}
}

// 渠道身份参数：渠道名必须与账号文件 / uni_sauth 用的取值一致。
func TestInfoOf(t *testing.T) {
	if info, ok := InfoOf(KeyBili); !ok || info.Login != "bilibili_sdk" {
		t.Fatalf("B站渠道名错误: %q", info.Login)
	}
	if info, ok := InfoOf(KeyM4399); !ok || info.Login != "4399com" {
		t.Fatalf("4399 渠道名错误: %q", info.Login)
	}
	if info, ok := InfoOf(KeyVivo); !ok || info.Login != "nearme_vivo" {
		t.Fatalf("vivo 渠道名错误: %q", info.Login)
	}
	// 不认识的渠道必须明确报错：静默回落华为会让新渠道的 Key 拼错时
	// 表现为“华为身份验证失败”，排查方向全错
	if info, ok := InfoOf("whatever"); ok {
		t.Fatalf("未知渠道不应返回参数，实际拿到 %+v", info)
	}
}

// 生成注入后的真实脚本（含 target 替换），供 node --check 做 JS 语法验证：
// SKYLOGIN_DUMP_SCRIPT=输出目录 go test -run TestDumpScripts ./internal/channel/
// 三个渠道各写一份 <key>.js。
func TestDumpScripts(t *testing.T) {
	dir := os.Getenv("SKYLOGIN_DUMP_SCRIPT")
	if dir == "" {
		t.Skip("未设置 SKYLOGIN_DUMP_SCRIPT，跳过")
	}
	dumps := map[string]string{
		"bilibili": BiliLoginScript(),
		"m4399":    M4399LoginScript(),
		"vivo":     VivoLoginScript("900001"),
	}
	for key, script := range dumps {
		if strings.Contains(script, "Go 拼接") || strings.Contains(script, "jsonJSString") {
			t.Fatalf("%s 脚本不应残留 Go 拼接占位", key)
		}
		if err := os.WriteFile(filepath.Join(dir, key+".js"), []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFormatSubAccountName(t *testing.T) {
	cases := []struct {
		master string
		sub    string
		want   string
	}{
		{"138****8000", "默认账号", "138****8000 · 默认账号"},
		{"vivo玩家", "小号1", "vivo玩家 · 小号1"},
		{"138****8000", "138****8000", "138****8000"},
		{"", "默认账号", "默认账号"},
		{"138****8000", "", "138****8000"},
	}
	for _, tc := range cases {
		if got := FormatSubAccountName(tc.master, tc.sub); got != tc.want {
			t.Fatalf("FormatSubAccountName(%q, %q) = %q, want %q", tc.master, tc.sub, got, tc.want)
		}
	}
	// 超过 24 字符应安全截断
	long := FormatSubAccountName("很长很长的主账号名称一二三四", "很长很长的子账号昵称五六七八九十")
	if len([]rune(long)) > 24 {
		t.Fatalf("超长组合名未截断至 24 字以内: len=%d (%q)", len([]rune(long)), long)
	}
}

func TestParseMultiPickValues(t *testing.T) {
	got := parseMultiPickValues(map[string]string{"values": `["sub1","sub2"]`})
	if len(got) != 2 || got[0] != "sub1" || got[1] != "sub2" {
		t.Fatalf("JSON 数组解析失败: %v", got)
	}
	got2 := parseMultiPickValues(map[string]string{"value": "subOnly"})
	if len(got2) != 1 || got2[0] != "subOnly" {
		t.Fatalf("单选兼容解析失败: %v", got2)
	}
}

func TestVivoMasterLabel(t *testing.T) {
	if got := vivoMasterLabel(&vivosdk.Session{Nickname: "vivo玩家A", PhoneNum: "13800138000"}, "13800138000"); got != "vivo玩家A" {
		t.Fatalf("期望取真实昵称 vivo玩家A，实际=%q", got)
	}
	if got := vivoMasterLabel(&vivosdk.Session{PhoneNum: "13800138000"}, "13800138000"); got != "138****8000" {
		t.Fatalf("期望降级脱敏手机号 138****8000，实际=%q", got)
	}
}
