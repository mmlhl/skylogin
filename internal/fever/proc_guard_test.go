package fever

import (
	"os"
	"strings"
	"testing"
)

// TestIsImageBaseMatch 验证镜像基名大小写不敏感匹配逻辑。
func TestIsImageBaseMatch(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`C:\FeverApps\Sky\Sky.exe`, true},
		{`D:\SkyLoginMirror\sky-1\SKY.EXE`, true},
		{`sky.exe`, true},
		{`C:\Windows\System32\notepad.exe`, false},
		{`C:\FeverApps\Sky\sky.exe.bak`, false},
		{`C:\FeverApps\Sky\webview_support_browser.exe`, false},
		{"", false},
		{"   ", false},
	}
	for _, tc := range cases {
		if got := isImageBaseMatch(tc.path, "sky.exe"); got != tc.want {
			t.Fatalf("isImageBaseMatch(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// TestTerminateIfSkyProcessSkipsNonSkyProcess 验证对当前测试进程 PID 和无效 PID 调用校验与终止函数不会误杀。
func TestTerminateIfSkyProcessSkipsNonSkyProcess(t *testing.T) {
	selfPID := uint32(os.Getpid())

	path := queryProcessImagePath(selfPID)
	if path == "" {
		t.Fatalf("queryProcessImagePath(selfPID=%d) 返回空", selfPID)
	}
	if !strings.HasSuffix(strings.ToLower(path), ".exe") {
		t.Fatalf("当前测试进程路径异常: %q", path)
	}
	if isSkyProcess(selfPID) {
		t.Fatalf("当前测试进程不应被判定为 sky.exe: %q", path)
	}
	if isSkyProcess(0) {
		t.Fatal("pid=0 不应被判定为 sky.exe")
	}

	// 验证对非 sky.exe 进程与 pid=0 调用 terminateIfSkyProcess 与 KillProcessTree 均安全跳过
	if killed, err := terminateIfSkyProcess(0); killed || err != nil {
		t.Fatalf("terminateIfSkyProcess(0) = (%v, %v), want (false, nil)", killed, err)
	}
	if killed, err := terminateIfSkyProcess(selfPID); killed || err != nil {
		t.Fatalf("terminateIfSkyProcess(selfPID) = (%v, %v), want (false, nil)", killed, err)
	}
	if err := KillProcessTree(0); err != nil {
		t.Fatalf("KillProcessTree(0) 返回错误: %v", err)
	}
	if err := KillProcessTree(selfPID); err != nil {
		t.Fatalf("KillProcessTree(selfPID) 返回错误: %v", err)
	}
}
