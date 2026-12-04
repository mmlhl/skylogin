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

// TestFrameShouldShowState 框显隐判定的真值表：七个信号全对上才显示。
func TestFrameShouldShowState(t *testing.T) {
	// 全部满足 → 显示
	if !shouldShowFrameState(true, true, false, false, false, false, false) {
		t.Fatalf("全部满足时应显示")
	}
	// 逐个破坏条件都不显示
	for i := 0; i < 7; i++ {
		args := []bool{true, true, false, false, false, false, false}
		switch i {
		case 0: // alive=false
			args[0] = false
		case 1: // visible=false
			args[1] = false
		case 2: // iconic=true
			args[2] = true
		case 3: // backgrounded=true
			args[3] = true
		case 4: // alphaZero=true
			args[4] = true
		case 5: // cloaked=true
			args[5] = true
		case 6: // behindDesktop=true
			args[6] = true
		}
		if shouldShowFrameState(args[0], args[1], args[2], args[3], args[4], args[5], args[6]) {
			t.Fatalf("第 %d 组条件不满足时应隐藏：%v", i, args)
		}
	}
}

// TestIsTargetBehindDesktopInZOrder Z 序向上撞桌面/到顶的行为。
func TestIsTargetBehindDesktopInZOrder(t *testing.T) {
	// Z 序（从下往上编号）：1 → 2 → 3；桌面=4 不在链上，从 3 向上撞不到
	chain := map[uintptr]uintptr{3: 2, 2: 1, 1: 0}
	prevOf := func(h uintptr) uintptr { return chain[h] }
	if isTargetBehindDesktopInZOrder(3, 4, prevOf) {
		t.Fatalf("桌面上方的窗不应判定为被压在桌面下")
	}
	// 紧贴桌面上方的窗：沿 Z 序向上立即撞到桌面
	if !isTargetBehindDesktopInZOrder(2, 1, prevOf) {
		t.Fatalf("紧邻桌面上方的窗应判定为被压在桌面下")
	}
	// 到顶（prevOf 返回 0）要安全终止
	if isTargetBehindDesktopInZOrder(9, 1, prevOf) {
		t.Fatalf("不在链上的窗不应判定为被压在桌面下")
	}
	// prevOf 永远不返回 0 时也不能死循环（512 步上限）
	loop := func(h uintptr) uintptr { return h + 1 }
	if isTargetBehindDesktopInZOrder(0, 1, loop) {
		t.Fatalf("自增链永远撞不到桌面")
	}
}

// TestFitGameRectForFrame 超出工作区的游戏矩形要收进内框，工作区内的原样返回。
func TestFitGameRectForFrame(t *testing.T) {
	// 已在工作区内：原样返回
	wa := windowRect{left: 0, top: 0, right: 2560, bottom: 1400}
	g := windowRect{left: 100, top: 100, right: 740, bottom: 460}
	if got := fitGameRectForFrame(g, wa); got != g {
		t.Fatalf("工作区内的矩形不应改动：%+v", got)
	}
	// 全屏 2560×1440 超出工作区：等比缩进内框且不小于硬下限
	full := windowRect{left: 0, top: 0, right: 2560, bottom: 1440}
	got := fitGameRectForFrame(full, wa)
	outer := frameOuterFromGame(got)
	if outer.overflows(wa) {
		t.Fatalf("收进后仍超出工作区：%+v", got)
	}
	w, hh := got.right-got.left, got.bottom-got.top
	if w < HardSmallFloorW || hh < HardSmallFloorH {
		t.Fatalf("缩进后小于硬下限：%dx%d", w, hh)
	}
	// 等比：2560/1440≈16:9
	if int(w)*9 < int(hh)*16-64 || int(w)*9 > int(hh)*16+64 {
		t.Fatalf("缩进后明显偏离原比例：%dx%d", w, hh)
	}
	// 目标窗口太小装不下：夹紧到内框
	tiny := windowRect{left: 0, top: 0, right: 200, bottom: 100}
	smallWa := windowRect{left: 0, top: 0, right: 400, bottom: 300}
	got2 := fitGameRectForFrame(tiny, smallWa)
	if frameOuterFromGame(got2).overflows(smallWa) {
		t.Fatalf("夹紧后仍超出工作区：%+v", got2)
	}
}

// TestSetFrameHooksCloseHook 钩子注入与读取的并发安全。
func TestSetFrameHooksCloseHook(t *testing.T) {
	called := make(chan uint32, 1)
	SetFrameHooks(FrameHooks{OnClose: func(pid uint32) { called <- pid }})
	hook := getFrameHooks().OnClose
	if hook == nil {
		t.Fatalf("注入的 OnClose 不应读回 nil")
	}
	go hook(42)
	if pid := <-called; pid != 42 {
		t.Fatalf("回调 PID=%d，期望 42", pid)
	}
	SetFrameHooks(FrameHooks{})
	if getFrameHooks().OnClose != nil {
		t.Fatalf("清空后 OnClose 应为 nil")
	}
}

