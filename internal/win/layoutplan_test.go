package win

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func overlaps(a, b TargetRect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

func TestLayoutPlannerPhysicalMatrix(t *testing.T) {
	for _, area := range []TargetRect{{W: 1920, H: 1040}, {W: 2560, H: 1390}, {W: 3840, H: 2110}} {
		for _, n := range []int{1, 2, 3, 4, 5, 7, 9, 16} {
			for _, mode := range []string{"tile", "cascade:cols", "cascade:rows", "fullscreen"} {
				t.Run(fmt.Sprintf("%dx%d/%d/%s", area.W, area.H, n, mode), func(t *testing.T) {
					p := PlanLayout(LayoutRequest{Count: n, Mode: mode}, area, 1024, 720)
					if mode == "fullscreen" {
						if len(p.Rects) != 0 {
							t.Fatal("全屏不应移动窗口")
						}
						return
					}
					if len(p.Rects) != n {
						t.Fatalf("数量=%d", len(p.Rects))
					}
					for i, r := range p.Rects {
						if r.W < 1024 || r.H < 720 {
							t.Fatalf("窗口%d小于引擎下限：%+v", i, r)
						}
						if r.X < area.X || r.Y < area.Y || r.X+r.W > area.X+area.W || r.Y+r.H > area.Y+area.H {
							t.Fatalf("窗口%d越界：%+v", i, r)
						}
						if r.ZOrder != i+1 {
							t.Fatal("层级应为底1顶N")
						}
					}
					capacity := area.W / 1024 * (area.H / 720)
					if p.Mode == "tile" {
						if n > capacity {
							t.Fatal("不得提供伪平铺")
						}
						for i, a := range p.Rects {
							for _, b := range p.Rects[i+1:] {
								if overlaps(a, b) {
									t.Fatal("真平铺发生遮挡")
								}
							}
						}
					}
					if mode == "tile" && n > capacity {
						if p.Mode != "cascade:cols" || p.Feasible || p.Reason == "" {
							t.Fatal("无法平铺应明确回退标题布局")
						}
					}
					if p.Mode == "cascade:cols" && p.Reason == "" {
						last := map[int]int{}
						for _, r := range p.Rects {
							if y, ok := last[r.X]; ok && r.Y-y < 44 {
								t.Fatalf("标题间隔不足44：%d", r.Y-y)
							}
							last[r.X] = r.Y
						}
					}
				})
			}
		}
	}
}

func TestLayoutMeasuredTwoColumnAndPicturePositions(t *testing.T) {
	area := TargetRect{W: 2560, H: 1390}
	four := PlanLayout(LayoutRequest{Count: 4, Mode: "cascade:cols"}, area, 1024, 720)
	want := [][2]int{{0, 0}, {0, 670}, {1536, 0}, {1536, 670}}
	for i, r := range four.Rects {
		if r.X != want[i][0] || r.Y != want[i][1] {
			t.Fatalf("4窗口标题位置%d=%+v", i, r)
		}
	}
	seven := PlanLayout(LayoutRequest{Count: 7, Mode: "cascade:cols"}, area, 1024, 720)
	if seven.Rects[3].Y != 670 || seven.Rects[6].Y != 670 || seven.Rects[1].Y < 44 || seven.Rects[5].Y < 44 {
		t.Fatalf("7窗口必须充分利用670纵向余量：%+v", seven.Rects)
	}
	picture := PlanLayout(LayoutRequest{Count: 7, Mode: "cascade:rows"}, area, 1024, 720)
	if picture.Rects[3].X != 1536 || picture.Rects[4].Y != 670 || picture.Rects[6].X != 1536 {
		t.Fatalf("画面方案应上下4+3：%+v", picture.Rects)
	}
	if p := PlanLayout(LayoutRequest{Count: 2, Mode: "tile", Cols: 2, Rows: 2}, area, 1024, 720); p.Mode != "tile" || !p.Feasible {
		t.Fatal("2K工作区两窗确实可并排，不能受旧2×2偏好误导")
	}
}

func TestLayoutSmallScreenKeepsMinimumAndTitle(t *testing.T) {
	area := TargetRect{X: 20, Y: 30, W: 800, H: 600}
	p := PlanLayout(LayoutRequest{Count: 7, Mode: "cascade:cols"}, area, 1024, 720)
	if p.Feasible || p.Reason == "" {
		t.Fatal("小于引擎下限必须明确提示")
	}
	for _, r := range p.Rects {
		if r.W != 1024 || r.H != 720 || r.X != 20 || r.Y != 30 {
			t.Fatalf("不能假缩小或将标题放屏外：%+v", r)
		}
	}
}

func TestLayoutCanonicalCompatibilityAndRecommendation(t *testing.T) {
	area := TargetRect{W: 2560, H: 1390}
	for _, mode := range []string{"cascade", "cascade:dual", "cascade:cols"} {
		if p := PlanLayout(LayoutRequest{Count: 7, Mode: mode}, area, 0, 0); p.Mode != "cascade:cols" {
			t.Fatal(mode)
		}
	}
	if p := PlanLayout(LayoutRequest{Count: 7, Mode: "cascade:fan"}, area, 0, 0); p.Mode != "cascade:rows" {
		t.Fatal("旧满扇应映射画面方案")
	}
	if p := PlanLayout(LayoutRequest{Count: 2}, area, 0, 0); p.Mode != "tile" {
		t.Fatal("空模式采用推荐")
	}
	if p := PlanLayout(LayoutRequest{Count: 0}, area, 0, 0); len(p.Rects) != 0 || len(p.Options) != 4 {
		t.Fatal("空组仍提供选项与环境")
	}
}

// 只在人工指定路径时输出审阅数据，正常测试不产生仓库外文件。
func TestLayoutMeasuredReport(t *testing.T) {
	path := os.Getenv("SKYLOGIN_LAYOUT_REPORT")
	if path == "" {
		t.Skip("未请求规划报告")
	}
	out := map[string]map[string]LayoutPlan{}
	for _, n := range []int{1, 2, 3, 4, 5, 7, 9} {
		m := map[string]LayoutPlan{}
		for _, mode := range []string{"tile", "cascade:cols", "cascade:rows", "fullscreen"} {
			p := PlanLayout(LayoutRequest{Count: n, Mode: mode}, TargetRect{W: 2560, H: 1390}, 1024, 720)
			p.ScreenW, p.ScreenH = 2560, 1440
			m[mode] = p
		}
		out[fmt.Sprint(n)] = m
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLayoutPictureInsufficientSpanDoesNotPretendExposure(t *testing.T) {
	for _, area := range []TargetRect{{W: 2560, H: 720}, {W: 1024, H: 1040}} {
		p := PlanLayout(LayoutRequest{Count: 4, Mode: "cascade:rows"}, area, 1024, 720)
		if p.Mode != "cascade:cols" || p.Feasible || p.Reason == "" {
			t.Fatalf("完全遮挡方案必须禁用并明确回退：%+v", p)
		}
		for _, o := range p.Options {
			if o.ID == "cascade:rows" && o.Enabled {
				t.Fatal("无展开余量不能推荐画面方案")
			}
		}
	}
}

func TestLayoutSmallWindowMultiColumnAndFrameInsets(t *testing.T) {
	area := TargetRect{X: 0, Y: 0, W: 2560, H: 1390}
	inset := FrameInsets{Left: frameBorderPx, Top: frameTitlePx, Right: frameBorderPx, Bottom: frameBorderPx}

	// 1) tile 模式即使带了旧默认 Cols:2，小窗口也应按可容纳列数铺开（6 个 640×360 带框窗 = 3 列×2 行）
	tile := PlanLayoutWithInsets(LayoutRequest{Count: 6, Mode: "tile", Cols: 2, Rows: 2}, area, 640, 360, inset)
	if !tile.Feasible || tile.Mode != "tile" || len(tile.Rects) != 6 {
		t.Fatalf("小窗口平铺失败：%+v", tile)
	}
	xs := map[int]bool{}
	for _, r := range tile.Rects {
		xs[r.X] = true
		outer := TargetRect{X: r.X - inset.Left, Y: r.Y - inset.Top, W: r.W + inset.Left + inset.Right, H: r.H + inset.Top + inset.Bottom}
		if outer.X < area.X || outer.Y < area.Y || outer.X+outer.W > area.X+area.W || outer.Y+outer.H > area.Y+area.H {
			t.Fatalf("容器外框越界：outer=%+v area=%+v", outer, area)
		}
	}
	if len(xs) != 3 {
		t.Fatalf("期望 3 列，实际列数=%d rects=%+v", len(xs), tile.Rects)
	}
	// 相邻容器外框也不应重叠
	for i := range tile.Rects {
		a := TargetRect{X: tile.Rects[i].X - inset.Left, Y: tile.Rects[i].Y - inset.Top, W: tile.Rects[i].W + inset.Left + inset.Right, H: tile.Rects[i].H + inset.Top + inset.Bottom}
		for j := i + 1; j < len(tile.Rects); j++ {
			b := TargetRect{X: tile.Rects[j].X - inset.Left, Y: tile.Rects[j].Y - inset.Top, W: tile.Rects[j].W + inset.Left + inset.Right, H: tile.Rects[j].H + inset.Top + inset.Bottom}
			if overlaps(a, b) {
				t.Fatalf("容器外框发生重叠：%d=%+v %d=%+v", i, a, j, b)
			}
		}
	}

	// 2) cascade:cols 也应突破 2 列上限，利用可用列数
	colsPlan := PlanLayoutWithInsets(LayoutRequest{Count: 6, Mode: "cascade:cols"}, area, 640, 360, inset)
	colXs := map[int]bool{}
	for _, r := range colsPlan.Rects {
		colXs[r.X] = true
		if r.Y < inset.Top {
			t.Fatalf("标题条上沿出屏：r=%+v", r)
		}
	}
	if len(colXs) != 3 {
		t.Fatalf("标题易切换期望 3 列，实际=%d", len(colXs))
	}

	// 3) 未显式指定 W/H 时，小窗口模式指定 16:9 应放大到格子内最大 16:9；默认不锁比例时铺满格子
	sw := true
	fill := PlanLayoutWithInsets(LayoutRequest{Count: 6, Mode: "tile", SmallWindow: &sw}, area, 640, 360, inset)
	if fill.RecommendedW != 2560/3-12 || fill.RecommendedH != 1390/2-40 {
		t.Fatalf("默认不锁比例应铺满格子，实际=%dx%d", fill.RecommendedW, fill.RecommendedH)
	}
	smart := PlanLayoutWithInsets(LayoutRequest{Count: 6, Mode: "tile", Aspect: "16:9", SmallWindow: &sw}, area, 640, 360, inset)
	if smart.RecommendedW <= 640 || smart.RecommendedH <= 360 {
		t.Fatalf("6 个窗口在 2560×1390 应推荐高于下限的 16:9 尺寸，实际=%dx%d", smart.RecommendedW, smart.RecommendedH)
	}
	if diff := smart.RecommendedW*9 - smart.RecommendedH*16; diff < -16 || diff > 16 {
		t.Fatalf("指定 16:9 应保持精确比例，实际=%dx%d", smart.RecommendedW, smart.RecommendedH)
	}
	for _, r := range smart.Rects {
		if r.Y < inset.Top {
			t.Fatalf("智能推荐尺寸下标题条不得出屏：r=%+v", r)
		}
	}
}

func TestLayoutSmallWindowFill14On2560x1390(t *testing.T) {
	area := TargetRect{X: 0, Y: 0, W: 2560, H: 1390}
	inset := FrameInsets{Left: frameBorderPx, Top: frameTitlePx, Right: frameBorderPx, Bottom: frameBorderPx}
	padW, padH := inset.Left+inset.Right, inset.Top+inset.Bottom
	sw := true

	for _, aspect := range []string{"", "fill"} {
		p := PlanLayoutWithInsets(LayoutRequest{Count: 14, Mode: "tile", Aspect: aspect, SmallWindow: &sw}, area, HardSmallFloorW, HardSmallFloorH, inset)
		if !p.Feasible || p.Mode != "tile" || len(p.Rects) != 14 {
			t.Fatalf("aspect=%q 14 窗平铺失败：%+v", aspect, p)
		}
		if p.Cols*p.Rows < 14 || p.Cols <= 0 || p.Rows <= 0 {
			t.Fatalf("aspect=%q 网格行列非法：%d×%d", aspect, p.Cols, p.Rows)
		}
		if p.RecommendedW != area.W/p.Cols-padW || p.RecommendedH != area.H/p.Rows-padH {
			t.Fatalf("aspect=%q 应铺满格子，got=%dx%d want=%dx%d", aspect, p.RecommendedW, p.RecommendedH, area.W/p.Cols-padW, area.H/p.Rows-padH)
		}
		if p.RecommendedW*9 == p.RecommendedH*16 {
			t.Fatalf("aspect=%q 不应被 16:9 锁死，got=%dx%d", aspect, p.RecommendedW, p.RecommendedH)
		}
		for i := range p.Rects {
			a := TargetRect{X: p.Rects[i].X - inset.Left, Y: p.Rects[i].Y - inset.Top, W: p.Rects[i].W + padW, H: p.Rects[i].H + padH}
			if a.X < area.X || a.Y < area.Y || a.X+a.W > area.X+area.W || a.Y+a.H > area.Y+area.H {
				t.Fatalf("外框越界：%d=%+v", i, a)
			}
			for j := i + 1; j < len(p.Rects); j++ {
				b := TargetRect{X: p.Rects[j].X - inset.Left, Y: p.Rects[j].Y - inset.Top, W: p.Rects[j].W + padW, H: p.Rects[j].H + padH}
				if overlaps(a, b) {
					t.Fatalf("外框重叠：%d=%+v %d=%+v", i, a, j, b)
				}
			}
		}
	}
}

func TestLayoutSmallWindowCustomColsRows(t *testing.T) {
	area := TargetRect{X: 0, Y: 0, W: 2560, H: 1390}
	inset := FrameInsets{Left: frameBorderPx, Top: frameTitlePx, Right: frameBorderPx, Bottom: frameBorderPx}
	padW, padH := inset.Left+inset.Right, inset.Top+inset.Bottom
	sw := true

	for _, tc := range []struct{ cols, rows int }{{5, 3}, {7, 2}, {4, 4}} {
		p := PlanLayoutWithInsets(LayoutRequest{Count: 14, Mode: "tile", Cols: tc.cols, Rows: tc.rows, SmallWindow: &sw}, area, HardSmallFloorW, HardSmallFloorH, inset)
		if !p.Feasible || p.Cols != tc.cols || p.Rows != tc.rows || len(p.Rects) != 14 {
			t.Fatalf("自定义 %d×%d 失败：got=%d×%d feasible=%v len=%d", tc.cols, tc.rows, p.Cols, p.Rows, p.Feasible, len(p.Rects))
		}
		wantW, wantH := area.W/tc.cols-padW, area.H/tc.rows-padH
		if p.RecommendedW != wantW || p.RecommendedH != wantH {
			t.Fatalf("自定义 %d×%d 尺寸应铺满格子，got=%dx%d want=%dx%d", tc.cols, tc.rows, p.RecommendedW, p.RecommendedH, wantW, wantH)
		}
		for i, r := range p.Rects {
			outer := TargetRect{X: r.X - inset.Left, Y: r.Y - inset.Top, W: r.W + padW, H: r.H + padH}
			if outer.X < area.X || outer.Y < area.Y || outer.X+outer.W > area.X+area.W || outer.Y+outer.H > area.Y+area.H {
				t.Fatalf("%d×%d 窗口 %d 外框越界：%+v", tc.cols, tc.rows, i, outer)
			}
		}
	}
}

func TestLayoutSmallWindowAspectPresets(t *testing.T) {
	area := TargetRect{X: 0, Y: 0, W: 2560, H: 1390}
	inset := FrameInsets{Left: frameBorderPx, Top: frameTitlePx, Right: frameBorderPx, Bottom: frameBorderPx}
	padW, padH := inset.Left+inset.Right, inset.Top+inset.Bottom
	sw := true

	cases := []struct {
		aspect string
		num    int
		den    int
	}{
		{"16:9", 16, 9},
		{"16:10", 16, 10},
		{"4:3", 4, 3},
	}
	for _, tc := range cases {
		p := PlanLayoutWithInsets(LayoutRequest{Count: 14, Mode: "tile", Aspect: tc.aspect, SmallWindow: &sw}, area, HardSmallFloorW, HardSmallFloorH, inset)
		if !p.Feasible || p.Mode != "tile" || p.Aspect != tc.aspect || len(p.Rects) != 14 {
			t.Fatalf("%s 预设规划失败：%+v", tc.aspect, p)
		}
		if p.RecommendedW < HardSmallFloorW || p.RecommendedH < HardSmallFloorH {
			t.Fatalf("%s 低于硬下限：%dx%d", tc.aspect, p.RecommendedW, p.RecommendedH)
		}
		availW := area.W/p.Cols - padW
		availH := area.H/p.Rows - padH
		if p.RecommendedW > availW || p.RecommendedH > availH {
			t.Fatalf("%s 超出格子：%dx%d > %dx%d", tc.aspect, p.RecommendedW, p.RecommendedH, availW, availH)
		}
		diff := p.RecommendedW*tc.den - p.RecommendedH*tc.num
		if diff < -tc.num || diff > tc.num {
			t.Fatalf("%s 比例偏差过大：%dx%d", tc.aspect, p.RecommendedW, p.RecommendedH)
		}
		for i := range p.Rects {
			a := TargetRect{X: p.Rects[i].X - inset.Left, Y: p.Rects[i].Y - inset.Top, W: p.Rects[i].W + padW, H: p.Rects[i].H + padH}
			for j := i + 1; j < len(p.Rects); j++ {
				b := TargetRect{X: p.Rects[j].X - inset.Left, Y: p.Rects[j].Y - inset.Top, W: p.Rects[j].W + padW, H: p.Rects[j].H + padH}
				if overlaps(a, b) {
					t.Fatalf("%s 外框重叠：%d=%+v %d=%+v", tc.aspect, i, a, j, b)
				}
			}
		}
	}
}

func TestResolveLayoutFloorUsesHardSmallFloor(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)
	SetSmallWindowFloor(true, 640, 360)
	sw := true
	fw, fh, inset := resolveLayoutFloorAndInsets(LayoutRequest{SmallWindow: &sw})
	if fw != HardSmallFloorW || fh != HardSmallFloorH {
		t.Fatalf("显式 SmallWindow=true 应使用硬下限 %dx%d，实际=%dx%d", HardSmallFloorW, HardSmallFloorH, fw, fh)
	}
	if inset.Top != frameTitlePx || inset.Left != frameBorderPx {
		t.Fatalf("应预留容器外框：%v", inset)
	}
}
