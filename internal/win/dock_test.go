package win

// dock.go 的纯几何辅助函数单测。
// 这些测试不依赖真实显示器布局之外的任何窗口状态：
//   · MonitorWorkAreas 在真实 Windows 上枚举，只验证「非空 + 主屏宽高 > 0」；
//   · 挖孔几何 / 平移增量 / 位置钳制全部是纯函数，离线可验证。

import (
	"testing"
)

// rectsOverlap 两矩形是否有面积不为零的交集。
func rectsOverlap(a, b windowRect) bool {
	ix0, iy0 := maxInt32(a.left, b.left), maxInt32(a.top, b.top)
	ix1, iy1 := minInt32(a.right, b.right), minInt32(a.bottom, b.bottom)
	return ix1 > ix0 && iy1 > iy0
}

func maxInt32(a, b int32) int32 {
	if a > b {
		return a
	}
	return b
}

func minInt32(a, b int32) int32 {
	if a < b {
		return a
	}
	return b
}

// TestMonitorWorkAreas 多显示器枚举：非空且主屏（下标 0）宽高 > 0。
func TestMonitorWorkAreas(t *testing.T) {
	areas := MonitorWorkAreas()
	if len(areas) == 0 {
		t.Fatalf("MonitorWorkAreas() 返回空切片")
	}
	p := areas[0]
	if p.W <= 0 || p.H <= 0 {
		t.Fatalf("主屏工作区尺寸非法: %+v", p)
	}
	for i, a := range areas {
		if a.W <= 0 || a.H <= 0 {
			t.Fatalf("第 %d 个显示器工作区尺寸非法: %+v", i, a)
		}
	}
	// 副屏（下标 ≥ 1）按 Left 升序
	for i := 2; i < len(areas); i++ {
		if areas[i].X < areas[i-1].X {
			t.Fatalf("副屏未按 Left 升序: areas[%d].X=%d < areas[%d].X=%d", i, areas[i].X, i-1, areas[i-1].X)
		}
	}
}

// TestComputeDockHoleRegionNoOverlap 可见外壳条带与任何子窗客户区零重叠。
func TestComputeDockHoleRegionNoOverlap(t *testing.T) {
	cases := []struct {
		name  string
		w, hh int32
		holes []windowRect
	}{
		{"单孔居中", 800, 600, []windowRect{{left: 8, top: 58, right: 792, bottom: 598}}},
		{"双孔并排", 1200, 700, []windowRect{
			{left: 6, top: 60, right: 600, bottom: 300},
			{left: 600, top: 60, right: 1194, bottom: 696},
		}},
		{"孔贴满整窗", 400, 300, []windowRect{{left: 0, top: 0, right: 400, bottom: 300}}},
		{"孔越界裁剪", 400, 300, []windowRect{{left: -50, top: -50, right: 450, bottom: 350}}},
		{"多行网格", 1000, 800, []windowRect{
			{left: 2, top: 26, right: 500, bottom: 400},
			{left: 500, top: 26, right: 998, bottom: 400},
			{left: 2, top: 406, right: 998, bottom: 796},
		}},
		{"孔为零", 500, 400, nil},
		{"零尺寸容器", 0, 0, []windowRect{{left: 0, top: 0, right: 0, bottom: 0}}},
	}
	for _, tc := range cases {
		strips := computeDockHoleRegion(tc.w, tc.hh, tc.holes)
		for si, s := range strips {
			if s.right <= s.left || s.bottom <= s.top {
				t.Fatalf("%s: 第 %d 条条带是空的: %+v", tc.name, si, s)
			}
			if s.left < 0 || s.top < 0 || s.right > tc.w || s.bottom > tc.hh {
				t.Fatalf("%s: 第 %d 条条带越出容器: %+v", tc.name, si, s)
			}
			for hi, h := range tc.holes {
				if rectsOverlap(s, h) {
					t.Fatalf("%s: 条带 %d (%+v) 与孔 %d (%+v) 重叠", tc.name, si, s, hi, h)
				}
			}
		}
	}
}

// TestComputeDockHoleRegionCoversShell 挖孔之外的外壳区域应被条带完整覆盖：
// 任取外壳上的采样点，必须落在某个条带内。
func TestComputeDockHoleRegionCoversShell(t *testing.T) {
	w, hh := int32(640), int32(480)
	holes := []windowRect{{left: 10, top: 40, right: 630, bottom: 470}}
	strips := computeDockHoleRegion(w, hh, holes)
	// 外壳采样点：四角、边框中点、顶栏中点
	samples := [][2]int32{
		{1, 1}, {w - 2, 1}, {1, hh - 2}, {w - 2, hh - 2},
		{w / 2, 10}, {3, hh / 2}, {w - 3, hh / 2}, {w / 2, hh - 2},
	}
	for _, p := range samples {
		x, y := p[0], p[1]
		hit := false
		for _, s := range strips {
			if x >= s.left && x < s.right && y >= s.top && y < s.bottom {
				hit = true
				break
			}
		}
		if !hit {
			t.Fatalf("外壳采样点 (%d,%d) 没有被任何条带覆盖", x, y)
		}
	}
}

// TestDockPanDelta 容器平移增量计算与边界处理。
func TestDockPanDelta(t *testing.T) {
	old := windowRect{left: 100, top: 200, right: 500, bottom: 600}
	// 同尺寸纯移动
	if dx, dy := dockPanDelta(old, windowRect{left: 150, top: 260, right: 550, bottom: 660}); dx != 50 || dy != 60 {
		t.Fatalf("平移增量应为 (50,60)，得到 (%d,%d)", dx, dy)
	}
	// 负方向（拖去左上 / 跨屏）
	if dx, dy := dockPanDelta(old, windowRect{left: -1920, top: 100, right: -1520, bottom: 500}); dx != -2020 || dy != -100 {
		t.Fatalf("负方向增量应为 (-2020,-100)，得到 (%d,%d)", dx, dy)
	}
	// 尺寸变了（缩放）：增量必须为 0，缩放走重排路径
	if dx, dy := dockPanDelta(old, windowRect{left: 100, top: 200, right: 600, bottom: 700}); dx != 0 || dy != 0 {
		t.Fatalf("缩放时增量应为人 (0,0)，得到 (%d,%d)", dx, dy)
	}
	// 没动
	if dx, dy := dockPanDelta(old, old); dx != 0 || dy != 0 {
		t.Fatalf("未移动时增量应为 (0,0)，得到 (%d,%d)", dx, dy)
	}
}

// TestDockClampRect 容器位置钳制：夹回工作区，尺寸不变。
func TestDockClampRect(t *testing.T) {
	wa := windowRect{left: 0, top: 0, right: 1920, bottom: 1040}
	// 越出右下：夹回右下角
	r := dockClampRect(windowRect{left: 2000, top: 1200, right: 2600, bottom: 1600}, wa)
	if r.left != 1920-600 || r.top != 1040-400 {
		t.Fatalf("越出右下未夹回: %+v", r)
	}
	if r.right-r.left != 600 || r.bottom-r.top != 400 {
		t.Fatalf("钳制改变了尺寸: %+v", r)
	}
	// 越出左上：夹回原点
	r = dockClampRect(windowRect{left: -500, top: -300, right: 100, bottom: 100}, wa)
	if r.left != 0 || r.top != 0 {
		t.Fatalf("越出左上未夹回: %+v", r)
	}
	// 容器比工作区还大：左上角对齐工作区（宁可裁边不掉出屏）
	r = dockClampRect(windowRect{left: 100, top: 100, right: 2100, bottom: 1200}, wa)
	if r.left != 0 || r.top != 0 {
		t.Fatalf("超大容器未对齐工作区: %+v", r)
	}
	// 正常在界内：不动
	r = dockClampRect(windowRect{left: 10, top: 20, right: 610, bottom: 420}, wa)
	if r.left != 10 || r.top != 20 {
		t.Fatalf("界内容器被误动: %+v", r)
	}
}

// TestDockTitleHit 容器标题栏按钮命中（最小化 / 最大化 / 关闭 / 拖动区）。
func TestDockTitleHit(t *testing.T) {
	w := int32(800) // rightEdge = 800-6 = 794
	if z := dockTitleHit(w, 788, 10); z != dockZoneCls {
		t.Fatalf("最右侧应为关闭按钮，得到 %d", z)
	}
	if z := dockTitleHit(w, 760, 10); z != dockZoneMax {
		t.Fatalf("关闭左侧应为最大化按钮，得到 %d", z)
	}
	if z := dockTitleHit(w, 730, 10); z != dockZoneMin {
		t.Fatalf("再往左应为最小化按钮，得到 %d", z)
	}
	if z := dockTitleHit(w, 100, 10); z != dockZoneNone {
		t.Fatalf("按钮之外应为拖动区，得到 %d", z)
	}
	if z := dockTitleHit(w, 100, 40); z != dockZoneNone {
		t.Fatalf("顶栏之外应不命中，得到 %d", z)
	}
}

// TestDockCellHit 子窗格细标题条的 ★ / × 命中与序号定位，以及细标题条与挖孔区零重叠。
func TestDockCellHit(t *testing.T) {
	g1, b1 := dockCellLocalRects(8, 58+dockCellTitle, 392, 240)
	g2, b2 := dockCellLocalRects(400, 58+dockCellTitle, 392, 240)
	if b1.bottom != g1.top || b1.top != g1.top-dockCellTitle {
		t.Fatalf("细标题条应紧贴在游戏挖孔区正上方：bar=%+v game=%+v", b1, g1)
	}
	// 细标题条必须与游戏挖孔区零重叠，否则标题条会被 SetWindowRgn 裁掉
	strips := computeDockHoleRegion(800, 400, []windowRect{g1, g2})
	barVisible := false
	for _, s := range strips {
		if s.left <= b1.left && s.right >= b1.right && s.top <= b1.top && s.bottom >= b1.bottom {
			barVisible = true
			break
		}
	}
	if !barVisible {
		t.Fatalf("细标题条区域 %+v 不应被挖孔裁掉，可见条带=%+v", b1, strips)
	}

	cells := []*dockCell{
		{label: "甲", gameLocalRc: g1, barLocalRc: b1},
		{label: "乙", gameLocalRc: g2, barLocalRc: b2},
	}
	// 第一格细标题条的 ★ 区（右端 2 个按钮宽）
	if i, z := dockCellHit(cells, 400-2*dockCellBtn, 58+dockCellTitle/2); i != 0 || z != 1 {
		t.Fatalf("应命中第 0 格 ★，得到 (%d,%d)", i, z)
	}
	// 第一格 × 区
	if i, z := dockCellHit(cells, 400-dockCellBtn/2, 58+dockCellTitle/2); i != 0 || z != 2 {
		t.Fatalf("应命中第 0 格 ×，得到 (%d,%d)", i, z)
	}
	// 第二格标题条空白区：命中格但非按钮
	if i, z := dockCellHit(cells, 500, 70); i != 1 || z != 0 {
		t.Fatalf("应命中第 1 格非按钮区，得到 (%d,%d)", i, z)
	}
	// 游戏画面区（细标题条以下）：不命中
	if i, _ := dockCellHit(cells, 200, 200); i != -1 {
		t.Fatalf("画面区不应命中，得到 %d", i)
	}
}
