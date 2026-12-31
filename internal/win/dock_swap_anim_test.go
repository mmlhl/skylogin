//go:build windows

package win

import (
	"math"
	"testing"
)

func TestDockCubicBezierBoundsAndMonotonic(t *testing.T) {
	if got := dockCubicBezier(0, 0.4, 0, 0.2, 1); got != 0 {
		t.Fatalf("t=0 应返回 0，实际 %v", got)
	}
	if got := dockCubicBezier(1, 0.4, 0, 0.2, 1); got != 1 {
		t.Fatalf("t=1 应返回 1，实际 %v", got)
	}
	prev := 0.0
	for i := 1; i <= 20; i++ {
		cur := dockCubicBezier(float64(i)/20.0, 0.4, 0, 0.2, 1)
		if cur < prev-1e-9 || cur > 1.0+1e-9 {
			t.Fatalf("曲线在步 %d 不单调或越界: prev=%v cur=%v", i, prev, cur)
		}
		prev = cur
	}
}

func TestDockLerpRectAndMoved(t *testing.T) {
	a := windowRect{left: 100, top: 200, right: 500, bottom: 400}
	b := windowRect{left: 300, top: 100, right: 900, bottom: 700}
	mid := dockLerpRect(a, b, 0.5)
	if mid.left != 200 || mid.top != 150 || mid.right != 700 || mid.bottom != 550 {
		t.Fatalf("中点插值异常: %+v", mid)
	}
	if !dockRectMoved(a, b, 4) {
		t.Fatal("显著位移应判定为 moved=true")
	}
	if dockRectMoved(a, windowRect{left: 102, top: 199, right: 501, bottom: 400}, 4) {
		t.Fatal("容差内抖动不应判定为 moved")
	}
	if math.Abs(dockCubicBezier(0.5, 0.4, 0, 0.2, 1)-0.8) > 0.15 {
		t.Fatalf("标准 Material 曲线中点进度异常: %v", dockCubicBezier(0.5, 0.4, 0, 0.2, 1))
	}
}
