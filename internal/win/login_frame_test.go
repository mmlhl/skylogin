//go:build windows

package win

import "testing"

func TestLoginScalePxAndSizes(t *testing.T) {
	if got := loginTitleBarHeightForDPI(96); got != 36 {
		t.Fatalf("96 DPI 顶栏高度应为 36，实际 %d", got)
	}
	if got := loginTitleBarHeightForDPI(144); got != 54 {
		t.Fatalf("144 DPI 顶栏高度应为 54，实际 %d", got)
	}
	if got := loginButtonWidthForDPI(96); got != 46 {
		t.Fatalf("96 DPI 按钮宽度应为 46，实际 %d", got)
	}
	if got := loginScalePx(6, 0); got != 6 {
		t.Fatalf("非法 DPI 应回退 96，期望 6 实际 %d", got)
	}
}

func TestLoginHitButtonRect(t *testing.T) {
	const (
		cw = 520
		th = 36
		bw = 46
	)
	cases := []struct {
		name string
		x, y int32
		want int
	}{
		{"关闭按钮中心", cw - 20, 18, loginBtnClose},
		{"关闭按钮左边界", cw - bw, 0, loginBtnClose},
		{"最小化按钮中心", cw - bw - 20, 18, loginBtnMin},
		{"最小化按钮左边界", cw - 2*bw, 35, loginBtnMin},
		{"顶栏拖动区", cw - 2*bw - 1, 18, loginBtnNone},
		{"客户区下方", cw - 20, th, loginBtnNone},
		{"负坐标", cw - 20, -1, loginBtnNone},
	}
	for _, tc := range cases {
		if got := loginHitButtonRect(cw, th, bw, tc.x, tc.y); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestLoginNcHitTestRect(t *testing.T) {
	const (
		cw       = 520
		ch       = 760
		th       = 36
		bw       = 46
		borderPx = 6
	)
	cases := []struct {
		name   string
		x, y   int32
		zoomed bool
		want   uintptr
	}{
		{"左上角", 2, 2, false, htTopLeft},
		{"右上角", cw - 3, 2, false, htTopRight},
		{"左下角", 3, ch - 3, false, htBottomLeft},
		{"右下角", cw - 2, ch - 2, false, htBottomRight},
		{"左边", 2, 200, false, htLeft},
		{"右边", cw - 1, 200, false, htRight},
		{"顶边", 200, 2, false, htTop},
		{"底边", 200, ch - 2, false, htBottom},
		{"顶栏拖动区", 120, 18, false, htCaption},
		{"最小化按钮走客户区", cw - bw - 10, 18, false, htLoginClient},
		{"关闭按钮走客户区", cw - 10, 18, false, htLoginClient},
		{"内容客户区", 200, th + 20, false, htLoginClient},
		{"最大化时边缘不缩放", 2, 2, true, htCaption},
	}
	for _, tc := range cases {
		if got := loginNcHitTestRect(tc.x, tc.y, cw, ch, th, bw, borderPx, tc.zoomed); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestLoginWebHostRect(t *testing.T) {
	x, y, w, h := loginWebHostRect(520, 760, 36)
	if x != 1 || y != 36 || w != 518 || h != 723 {
		t.Fatalf("宿主矩形不符: (%d,%d,%d,%d)", x, y, w, h)
	}
	x2, y2, w2, h2 := loginWebHostRect(1, 10, 36)
	if x2 != 1 || y2 != 36 || w2 != 1 || h2 != 1 {
		t.Fatalf("极小窗口钳制不符: (%d,%d,%d,%d)", x2, y2, w2, h2)
	}
}

func TestMergeAdditionalBrowserArgs(t *testing.T) {
	const antiAuto = "--disable-blink-features=AutomationControlled"
	cases := []struct {
		name     string
		existing string
		extra    []string
		want     string
	}{
		{
			name:     "空环境变量",
			existing: "",
			extra:    []string{antiAuto},
			want:     antiAuto,
		},
		{
			name:     "保留已有调试端口",
			existing: "--remote-debugging-port=9223",
			extra:    []string{antiAuto},
			want:     "--remote-debugging-port=9223 " + antiAuto,
		},
		{
			name:     "已包含时不重复追加",
			existing: " --remote-debugging-port=9223   " + antiAuto + " ",
			extra:    []string{antiAuto},
			want:     "--remote-debugging-port=9223   " + antiAuto,
		},
		{
			name:     "合并到已有 blink features 开关",
			existing: "--remote-debugging-port=9223 --disable-blink-features=Foo",
			extra:    []string{antiAuto},
			want:     "--remote-debugging-port=9223 --disable-blink-features=Foo,AutomationControlled",
		},
		{
			name:     "多值 blink features 已含时不重复",
			existing: "--disable-blink-features=Foo,AutomationControlled --lang=zh-CN",
			extra:    []string{antiAuto},
			want:     "--disable-blink-features=Foo,AutomationControlled --lang=zh-CN",
		},
		{
			name:     "保留带引号参数",
			existing: `--user-agent="Mozilla/5.0 Test" --remote-debugging-port=9223`,
			extra:    []string{antiAuto},
			want:     `--user-agent="Mozilla/5.0 Test" --remote-debugging-port=9223 ` + antiAuto,
		},
	}
	for _, tc := range cases {
		if got := mergeAdditionalBrowserArgs(tc.existing, tc.extra...); got != tc.want {
			t.Errorf("%s:\n got: %q\nwant: %q", tc.name, got, tc.want)
		}
	}
}
