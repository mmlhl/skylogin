//go:build windows

package win

import "testing"

func TestDockFitAspect(t *testing.T) {
	w, h := dockFitAspect(1920, 1080, 200, 150)
	if w != 200 || h != 112 {
		t.Fatalf("16:9 缩放结果异常: got %dx%d, want 200x112", w, h)
	}
	w, h = dockFitAspect(600, 1200, 200, 120)
	if w != 60 || h != 120 {
		t.Fatalf("竖屏缩放结果异常: got %dx%d, want 60x120", w, h)
	}
	w, h = dockFitAspect(100, 80, 200, 150)
	if w != 100 || h != 80 {
		t.Fatalf("不放大约束异常: got %dx%d, want 100x80", w, h)
	}
	w, h = dockFitAspect(0, 100, 200, 150)
	if w != 0 || h != 0 {
		t.Fatalf("非法输入应返回 0x0: got %dx%d", w, h)
	}
}

func TestDockScaleBGRA(t *testing.T) {
	src := make([]byte, 4*4*4)
	for i := 0; i < len(src); i += 4 {
		src[i] = 0x11
		src[i+1] = 0x22
		src[i+2] = 0x33
		src[i+3] = 0x00
	}
	dst := dockScaleBGRA(src, 4, 4, 2, 2)
	if len(dst) != 2*2*4 {
		t.Fatalf("缩放后字节数异常: got %d", len(dst))
	}
	for i := 0; i < len(dst); i += 4 {
		if dst[i] != 0x11 || dst[i+1] != 0x22 || dst[i+2] != 0x33 || dst[i+3] != 255 {
			t.Fatalf("缩放像素或 alpha 异常: got %v", dst[i:i+4])
		}
	}
}
