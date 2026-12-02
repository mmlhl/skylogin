package win

import (
	"testing"
	"unsafe"
)

// TestFrameOuterFromGame 外框=游戏矩形上扩标题条、左右下各扩一条边框。
func TestFrameOuterFromGame(t *testing.T) {
	g := windowRect{left: 100, top: 200, right: 740, bottom: 560} // 640×360
	o := frameOuterFromGame(g)
	if o.left != g.left-frameBorderPx || o.top != g.top-frameTitlePx {
		t.Fatalf("外框左上：%+v", o)
	}
	if o.right != g.right+frameBorderPx || o.bottom != g.bottom+frameBorderPx {
		t.Fatalf("外框右下：%+v", o)
	}
	// 框本地坐标的挖孔区应正好是游戏矩形相对外框的偏移
	iw := (o.right - o.left) - 2*frameBorderPx
	ih := (o.bottom - o.top) - frameTitlePx - frameBorderPx
	if iw != g.right-g.left || ih != g.bottom-g.top {
		t.Fatalf("挖孔尺寸=%dx%d，游戏=%dx%d", iw, ih, g.right-g.left, g.bottom-g.top)
	}
}

// TestFrameHit 命中分区：标题条（拖）、控制按钮（最小化/最大化/关闭）、四边与四角（缩放）、孔区（不属于框）。
func TestFrameHit(t *testing.T) {
	w, hh := int32(652), int32(400) // 640×360 游戏 + 框
	if z := frameHit(w, hh, 100, 10); z != zoneTitle {
		t.Fatalf("标题条命中=%v", z)
	}
	if z := frameHit(w, hh, w-frameBorderPx-10, 10); z != zoneClose {
		t.Fatalf("✕ 命中=%v", z)
	}
	if z := frameHit(w, hh, w-frameBorderPx-frameBtnPx-10, 10); z != zoneMax {
		t.Fatalf("最大化命中=%v", z)
	}
	if z := frameHit(w, hh, w-frameBorderPx-2*frameBtnPx-10, 10); z != zoneMin {
		t.Fatalf("最小化命中=%v", z)
	}
	if z := frameHit(w, hh, 300, 2); z != zoneTop {
		t.Fatalf("上边框命中=%v", z)
	}
	if z := frameHit(w, hh, 2, 200); z != zoneLeft {
		t.Fatalf("左边框命中=%v", z)
	}
	if z := frameHit(w, hh, w-2, 200); z != zoneRight {
		t.Fatalf("右边框命中=%v", z)
	}
	if z := frameHit(w, hh, 300, hh-2); z != zoneBottom {
		t.Fatalf("底边框命中=%v", z)
	}
	// 四角斜向缩放
	if z := frameHit(w, hh, 3, 3); z != zoneTopLeft {
		t.Fatalf("左上角命中=%v", z)
	}
	if z := frameHit(w, hh, w-3, 3); z != zoneTopRight {
		t.Fatalf("右上角命中=%v", z)
	}
	if z := frameHit(w, hh, 3, hh-3); z != zoneBottomLeft {
		t.Fatalf("左下角命中=%v", z)
	}
	if z := frameHit(w, hh, w-3, hh-3); z != zoneBottomRight {
		t.Fatalf("右下角命中=%v", z)
	}
	// 孔区：框不应接管（那里是游戏自己的客户区）
	if z := frameHit(w, hh, 300, 200); z != zoneNone {
		t.Fatalf("孔区命中=%v", z)
	}
	// 标题条以内、四角与按钮以外的位置
	if z := frameHit(w, hh, 20, 10); z != zoneTitle {
		t.Fatalf("标题条左侧命中=%v", z)
	}
}

func TestFrameMinMaxInfoUsesHardSmallFloorWhenEnabled(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)

	SetSmallWindowFloor(false, 0, 0)
	var mmi minMaxInfo
	frameWndProc(0, wmFrameMinMaxInfo, 0, uintptr(unsafe.Pointer(&mmi)))
	if mmi.ptMinTrackSize.X != EngineMinW+2*frameBorderPx || mmi.ptMinTrackSize.Y != EngineMinH+frameTitlePx+frameBorderPx {
		t.Fatalf("关闭小窗时应使用引擎下限，得到 %+v", mmi.ptMinTrackSize)
	}

	SetSmallWindowFloor(true, 640, 360)
	mmi = minMaxInfo{}
	frameWndProc(0, wmFrameMinMaxInfo, 0, uintptr(unsafe.Pointer(&mmi)))
	wantX := int32(HardSmallFloorW + 2*frameBorderPx)
	wantY := int32(HardSmallFloorH + frameTitlePx + frameBorderPx)
	if mmi.ptMinTrackSize.X != wantX || mmi.ptMinTrackSize.Y != wantY {
		t.Fatalf("开启小窗时应使用硬下限 %dx%d，得到 %+v", wantX, wantY, mmi.ptMinTrackSize)
	}
}

