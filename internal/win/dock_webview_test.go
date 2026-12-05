//go:build windows

package win

import "testing"

func TestComputeDockHolesPhysical(t *testing.T) {
	// 125% DPI 缩放示例：物理 2000x1200，CSS 1600x960（比例 1.25）
	holes := computeDockHolesPhysical(2000, 1200, 1600, 960, []DockHoleCSS{
		{X: 100, Y: 40, W: 800, H: 600},
		{X: -10, Y: 10, W: 50, H: 50},  // 左边界裁剪
		{X: 1590, Y: 10, W: 10, H: 10}, // 太小（<=20px）
		{X: 1590, Y: 10, W: 0, H: 10},  // 宽度为 0
		{X: 1500, Y: 500, W: 80, H: 60},
	})
	// 和入参一一对应：退化的是空矩形，不能被跳过（调用方按下标配回各个槽位）
	if len(holes) != 5 {
		t.Fatalf("expected 5 physical holes (one per input), got %d (%+v)", len(holes), holes)
	}
	if holes[0] != (windowRect{left: 125, top: 50, right: 1125, bottom: 800}) {
		t.Fatalf("unexpected hole[0]: %+v", holes[0])
	}
	if holes[1].left != 0 || holes[1].right != 50 {
		t.Fatalf("unexpected clipped hole[1]: %+v", holes[1])
	}
	if holes[2] != (windowRect{}) || holes[3] != (windowRect{}) {
		t.Fatalf("expected empty holes for degenerate inputs, got %+v / %+v", holes[2], holes[3])
	}
	if holes[4] != (windowRect{left: 1875, top: 625, right: 1975, bottom: 700}) {
		t.Fatalf("unexpected hole[4]: %+v", holes[4])
	}
}

func TestComputeDockSlotMoveAction(t *testing.T) {
	prev := windowRect{left: 100, top: 100, right: 500, bottom: 400}

	// 1. 完全一致：跳过 SetWindowPos
	need, resized := computeDockSlotMoveAction(prev, prev, true)
	if need || resized {
		t.Fatalf("expected (false, false) for identical rect, got (%v, %v)", need, resized)
	}

	// 2. 仅平移：不触发交换链重建（sizeChanged=false）
	moved := windowRect{left: 140, top: 120, right: 540, bottom: 420}
	need, resized = computeDockSlotMoveAction(prev, moved, true)
	if !need || resized {
		t.Fatalf("expected (true, false) for pure pan, got (%v, %v)", need, resized)
	}

	// 3. 尺寸变化或无历史缓存：走带尺寸更新
	bigger := windowRect{left: 100, top: 100, right: 600, bottom: 450}
	need, resized = computeDockSlotMoveAction(prev, bigger, true)
	if !need || !resized {
		t.Fatalf("expected (true, true) for resize, got (%v, %v)", need, resized)
	}
	need, resized = computeDockSlotMoveAction(prev, prev, false)
	if !need || !resized {
		t.Fatalf("expected (true, true) when hasPrev=false, got (%v, %v)", need, resized)
	}
}

func TestBuildDockZOrderAndMatches(t *testing.T) {
	const container = uintptr(0x1000)
	vis := []uintptr{0x2001, 0x2002, 0x2003}

	// leadGame 置首，容器永远排在可见游戏之后
	order := buildDockZOrder(container, vis, 0x2002)
	want := []uintptr{0x2002, 0x2001, 0x2003, container}
	if len(order) != len(want) {
		t.Fatalf("unexpected order len: %+v", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order[%d] = %#x, want %#x", i, order[i], want[i])
		}
	}

	if !dockZOrderMatches([]uintptr{0x2002, 0x2001, 0x2003, container, 0x9999}, order) {
		t.Fatalf("expected chain prefix to match")
	}
	if dockZOrderMatches([]uintptr{container, 0x2002, 0x2001, 0x2003}, order) {
		t.Fatalf("expected container-above-games chain not to match")
	}
}

func TestCollapsedSlotRectClampsInsideContainer(t *testing.T) {
	winRc := windowRect{left: 200, top: 100, right: 1200, bottom: 800}

	// 游戏原本在容器外且比容器大：应缩进容器内部居中，绝不出现 -32000
	cur := windowRect{left: -32000, top: -32000, right: -30400, bottom: -31000}
	col := collapsedSlotRect(winRc, cur)
	if col.left < winRc.left || col.top < winRc.top || col.right > winRc.right || col.bottom > winRc.bottom {
		t.Fatalf("collapsed rect %+v escaped container %+v", col, winRc)
	}

	// 已在容器内部且尺寸合适的游戏窗：保持原地不动
	inside := windowRect{left: 300, top: 200, right: 700, bottom: 500}
	col2 := collapsedSlotRect(winRc, inside)
	if col2 != inside {
		t.Fatalf("expected inside rect unchanged, got %+v", col2)
	}
}

func TestDockWindowRectUsable(t *testing.T) {
	// 窄条小窗（如侧边栏压扁后的 549x57）及最小化态均应放行
	if !dockWindowRectUsable(549, 57, false) {
		t.Fatalf("expected 549x57 narrow game window to be usable")
	}
	if !dockWindowRectUsable(549, 58, false) {
		t.Fatalf("expected 549x58 narrow game window to be usable")
	}
	if !dockWindowRectUsable(120, 40, false) {
		t.Fatalf("expected 120x40 small window to be usable")
	}
	if !dockWindowRectUsable(0, 0, true) || !dockWindowRectUsable(160, 28, true) {
		t.Fatalf("expected iconic window to be usable")
	}
	// 非最小化的 0x0 / 1x1 / 10x10 辅助窗应过滤
	if dockWindowRectUsable(0, 0, false) || dockWindowRectUsable(1, 1, false) || dockWindowRectUsable(10, 10, false) {
		t.Fatalf("expected tiny non-iconic helper window not to be usable")
	}
}
