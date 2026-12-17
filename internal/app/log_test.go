package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 日志轮转：超限归档，且归档时要把老版本写下的明文凭证一起清掉。

func withTempDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := dataDirFn
	dataDirFn = func() string { return dir }
	t.Cleanup(func() { dataDirFn = old })
	return dir
}

func TestRotateLogArchivesAndRedacts(t *testing.T) {
	dir := withTempDataDir(t)

	// 造一份超过上限的日志，里面带明文 token（形态与真实日志一致）
	line := "查账号显示名失败: Get \"https://x/users/y?app_channel=a50&token=1-FAKEtokenVALUE&updater_cv=c1.0.0\": dial tcp: no such host\n"
	big := strings.Repeat(line, logMaxBytes/len(line)+20)
	cur := filepath.Join(dir, "log.txt")
	if err := os.WriteFile(cur, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}

	rotateLog()

	if _, err := os.Stat(cur); !os.IsNotExist(err) {
		t.Fatal("超限的原日志应被清掉，从新文件开始写")
	}
	b, err := os.ReadFile(filepath.Join(dir, "log.old.txt"))
	if err != nil {
		t.Fatalf("归档没生成: %v", err)
	}
	if strings.Contains(string(b), "FAKEtokenVALUE") {
		t.Fatal("归档里还留着明文 token——老版本写下的日志必须一并脱敏")
	}
	if !strings.Contains(string(b), "token=1-FAKE…") {
		t.Fatal("归档应保留脱敏后的形态，排查时还要能看出是哪个 token")
	}
	// 诊断信息本身不能丢
	if !strings.Contains(string(b), "dial tcp: no such host") {
		t.Fatal("归档里的非敏感内容不该被改动")
	}
}

func TestRotateLogSkipsSmallFile(t *testing.T) {
	dir := withTempDataDir(t)
	cur := filepath.Join(dir, "log.txt")
	content := "光遇账号登录器 1.6.2+dev 启动\n"
	if err := os.WriteFile(cur, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	rotateLog()

	if b, err := os.ReadFile(cur); err != nil || string(b) != content {
		t.Fatal("没超限的日志不该被动")
	}
	if _, err := os.Stat(filepath.Join(dir, "log.old.txt")); !os.IsNotExist(err) {
		t.Fatal("没超限时不该生成归档")
	}
}

func TestRotateLogKeepsOnlyOneArchive(t *testing.T) {
	dir := withTempDataDir(t)

	old := filepath.Join(dir, "log.old.txt")
	if err := os.WriteFile(old, []byte("上一轮的归档\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x\n", logMaxBytes)
	if err := os.WriteFile(filepath.Join(dir, "log.txt"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}

	rotateLog()

	b, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "上一轮的归档") {
		t.Fatal("旧归档应被替换，只保留一份——否则归档自己会越堆越多")
	}
}

func TestRotateLogNoFile(t *testing.T) {
	withTempDataDir(t)
	// 没有日志文件时不该 panic
	rotateLog()
}

// 老版本日志的就地脱敏：每个用户机器上只做一次。

func TestSanitizeLegacyLog(t *testing.T) {
	dir := withTempDataDir(t)
	cur := filepath.Join(dir, "log.txt")
	legacy := "2026-11-10 14:37:15  网易账号 zhangsan@example.com：正在现签票据…\n" +
		"2026-11-10 14:25:29  查账号显示名失败: Get \"https://x?token=1-FAKEtokenVALUE&a=1\": no such host\n" +
		"2026-11-10 14:28:24  多开：一号 凭证已失效，跳过\n"
	if err := os.WriteFile(cur, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	sanitizeLegacyLog()

	b, err := os.ReadFile(cur)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "zhangsan@example.com") {
		t.Fatal("旧日志里的邮箱没被清掉")
	}
	if strings.Contains(s, "FAKEtokenVALUE") {
		t.Fatal("旧日志里的 token 没被清掉")
	}
	if !strings.Contains(s, "z***@example.com") || !strings.Contains(s, "token=1-FAKE…") {
		t.Fatalf("应保留脱敏后的形态，实际: %s", s)
	}
	// 普通行必须原样保留，否则日志就没法用来排查了
	if !strings.Contains(s, "多开：一号 凭证已失效，跳过") {
		t.Fatal("非敏感内容不该被改动")
	}
	if _, err := os.Stat(filepath.Join(dir, "log.sanitized")); err != nil {
		t.Fatal("应留下已处理标记，避免每次启动都重扫")
	}
}

func TestSanitizeLegacyLogOnlyOnce(t *testing.T) {
	dir := withTempDataDir(t)
	cur := filepath.Join(dir, "log.txt")

	// 第一次：带明文
	if err := os.WriteFile(cur, []byte("token=1-FAKEfirstVALUE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sanitizeLegacyLog()

	// 之后用户又手工放了一份旧日志进来，也不该再处理（标记已存在）
	if err := os.WriteFile(cur, []byte("token=1-FAKEsecondVALUE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sanitizeLegacyLog()

	b, _ := os.ReadFile(cur)
	if !strings.Contains(string(b), "FAKEsecondVALUE") {
		t.Fatal("有标记时不该再动日志（每次启动重扫 2 MB 是浪费）")
	}
}

func TestSanitizeLegacyLogNoFile(t *testing.T) {
	withTempDataDir(t)
	// 没有日志文件时不该 panic，且应留下标记
	sanitizeLegacyLog()
}

// 日志会被用户贴到群里，凭证不能原样出去。
// 这里的样本全部是构造的假值，别把真实 token 写进测试。

func TestRedactMPayTokenInURL(t *testing.T) {
	in := `查账号显示名失败: Get "https://service.mkey.163.com/mpay/games/x/devices/y/users/z?app_channel=a50_sdk_cn&token=1-FAKEtokenVALUE&updater_cv=c1.0.0": dial tcp: no such host`
	out := redactLogLine(in)
	if strings.Contains(out, "FAKEtokenVALUE") {
		t.Fatalf("token 没被脱敏: %s", out)
	}
	if !strings.Contains(out, "token=1-FAKE…") {
		t.Fatalf("应保留前 6 位便于区分，实际: %s", out)
	}
	// 其余诊断信息必须完整保留，否则日志就没用了
	if !strings.Contains(out, "dial tcp: no such host") || !strings.Contains(out, "app_channel=a50_sdk_cn") {
		t.Fatalf("非敏感内容不该被改动: %s", out)
	}
}

func TestRedactAccessKey(t *testing.T) {
	in := `B站凭证验证失败（Post "https://wpg-api.biligame.com/api/pcg/auto.login?accesskey=FAKEACCESSKEY0000&gameid=183": ...）`
	out := redactLogLine(in)
	if strings.Contains(out, "FAKEACCESSKEY0000") {
		t.Fatalf("accesskey 没被脱敏: %s", out)
	}
	if !strings.Contains(out, "accesskey=FAKE…") {
		t.Fatalf("应保留前 4 位，实际: %s", out)
	}
}

func TestRedactAccessKeyWithUnderscore(t *testing.T) {
	// 参数名两种写法都出现过
	out := redactLogLine("?access_key=FAKEACCESSKEY0000&x=1")
	if strings.Contains(out, "FAKEACCESSKEY0000") {
		t.Fatalf("access_key 没被脱敏: %s", out)
	}
}

func TestRedactSign(t *testing.T) {
	out := redactLogLine("sign=0000000000000000&isgovver=1")
	if strings.Contains(out, "0000000000000000") {
		t.Fatalf("sign 没被脱敏: %s", out)
	}
	if !strings.Contains(out, "isgovver=1") {
		t.Fatalf("其他参数不该被改动: %s", out)
	}
}

func TestRedactEmail(t *testing.T) {
	out := redactLogLine("网易账号 zhangsan@example.com：正在现签票据…")
	if strings.Contains(out, "zhangsan") {
		t.Fatalf("邮箱没被脱敏: %s", out)
	}
	if !strings.Contains(out, "z***@example.com") {
		t.Fatalf("应保留首字符和域名，实际: %s", out)
	}
}

func TestRedactLeavesNormalLinesAlone(t *testing.T) {
	lines := []string{
		"光遇账号登录器 1.6.2+dev 启动（dev-c0bcba5，2026-11-10 19:42）",
		"账号: 一号 (玩家ID DEMOPLAYER000001)",
		"已更新平台身份凭证（a50，326 字符）",
		"多开：一号 凭证状态暂未确认，跳过",
		"mcount_app_key=EEkEEXLymcNjM42yLY3Bn6AO15aGy4yq",
	}
	for _, s := range lines {
		if got := redactLogLine(s); got != s {
			t.Errorf("不该改动：%q → %q", s, got)
		}
	}
}

func TestRedactShortValueFullyMasked(t *testing.T) {
	// 值比保留位数还短时，整个抹掉——否则"前 6 位"就是原文
	out := redactLogLine("token=abc")
	if strings.Contains(out, "abc") {
		t.Fatalf("短值应整体抹掉: %s", out)
	}
}

func TestRedactMultipleSecretsInOneLine(t *testing.T) {
	in := "token=1-FAKEsecondVALUE&sign=0000000000000000&mail=a@example.com"
	out := redactLogLine(in)
	for _, leaked := range []string{"FAKEsecondVALUE", "0000000000000000", "a@example.com"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("同一行里的 %q 没被脱敏: %s", leaked, out)
		}
	}
}
