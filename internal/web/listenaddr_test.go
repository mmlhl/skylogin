package web

import "testing"

// 合法端口（1-65535 十进制整数）时监听 127.0.0.1:<端口>。
func TestListenAddrUsesSKYLOGINHTTPPort(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"8080", "127.0.0.1:8080"},
		{"1", "127.0.0.1:1"},
		{"65535", "127.0.0.1:65535"},
	} {
		t.Setenv("SKYLOGIN_HTTP_PORT", c.in)
		if got := listenAddr(); got != c.want {
			t.Fatalf("SKYLOGIN_HTTP_PORT=%s: got %s, want %s", c.in, got, c.want)
		}
	}
}

// 非法值（非数字 / 越界 / 非正 / 空）时保持随机端口。
func TestListenAddrKeepsRandomPortOnInvalidValue(t *testing.T) {
	for _, in := range []string{"", "abc", "70000", "0", "-1", "3.5", " 8080", "+80"} {
		t.Setenv("SKYLOGIN_HTTP_PORT", in)
		if got := listenAddr(); got != "127.0.0.1:0" {
			t.Fatalf("SKYLOGIN_HTTP_PORT=%q: got %s, want 127.0.0.1:0", in, got)
		}
	}
}
