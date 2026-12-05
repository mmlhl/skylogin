package app

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// 解析规则：BOM、注释、空行、引号、坏行跳过、同一键后者覆盖前者。
func TestParseEnvFile(t *testing.T) {
	content := "\uFEFF# 调试配置\r\nSKYLOGIN_DATA_DIR=\"E:\\tmp\\测试数据\"  \r\n" +
		"  SKYLOGIN_HTTP_PORT = 48123 # 行尾注释不处理，原样进值\r\n" +
		"\nSKYLOGIN_EMPTY=\n'single quoted'\n" +
		"1BAD=x\nbad-key=x\nnoequals\n\"unbalanced\n" +
		"SKYLOGIN_HTTP_PORT=50000\n"
	got := parseEnvFile(content)
	want := [][2]string{
		{"SKYLOGIN_DATA_DIR", "E:\\tmp\\测试数据"},
		{"SKYLOGIN_HTTP_PORT", "48123 # 行尾注释不处理，原样进值"},
		{"SKYLOGIN_EMPTY", ""},
		{"SKYLOGIN_HTTP_PORT", "50000"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("解析结果不对：\n得到 %+v\n期望 %+v", got, want)
	}
	if parseEnvFile("") != nil {
		t.Fatalf("空文件应返回 nil，实际 %+v", parseEnvFile(""))
	}
}

// 文件不存在是常态（返回 nil）；存在时按顺序写进 setEnv；setEnv 报错原样返回。
func TestLoadEnvFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, EnvFileName)
	if err := loadEnvFile(missing, func(string, string) error { return nil }); err != nil {
		t.Fatalf("文件不存在应返回 nil，实际 %v", err)
	}

	path := filepath.Join(dir, "a.env")
	if err := os.WriteFile(path, []byte("A=1\nB=two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var seen [][2]string
	if err := loadEnvFile(path, func(k, v string) error { seen = append(seen, [2]string{k, v}); return nil }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, [][2]string{{"A", "1"}, {"B", "two"}}) {
		t.Fatalf("应按顺序写入：%+v", seen)
	}

	boom := errors.New("boom")
	if err := loadEnvFile(path, func(string, string) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("setEnv 的错误应原样返回，实际 %v", err)
	}

	// 目录而不是文件：读失败要报出来，不能当成“不存在”
	if err := loadEnvFile(dir, func(string, string) error { return nil }); err == nil {
		t.Fatal("读到目录应返回错误")
	}
}

// 测试二进制旁边没有 skylogin.env：LoadEnvFileNextToExe 应当静默返回 nil。
func TestLoadEnvFileNextToExeWithoutFile(t *testing.T) {
	if err := LoadEnvFileNextToExe(); err != nil {
		t.Fatalf("exe 旁边没有 skylogin.env 时应返回 nil，实际 %v", err)
	}
}
