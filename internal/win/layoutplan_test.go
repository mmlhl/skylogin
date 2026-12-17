//go:build windows

package win

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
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

// --- 小窗口下限与绕过 ---

// TestSmallWindowFloorDefaults 下限的钳制规则：越界/缺省回默认，
// 合法区间 [硬下限, 引擎下限) 内原样生效。
func TestSmallWindowFloorDefaults(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)

	SetSmallWindowFloor(true, 0, 0)
	if w, h := effectiveFloor(); w != DefaultSmallFloorW || h != DefaultSmallFloorH {
		t.Fatalf("缺省应回 %d×%d，得到 %d×%d", DefaultSmallFloorW, DefaultSmallFloorH, w, h)
	}
	SetSmallWindowFloor(true, 100, 100) // 比硬下限还小
	if w, _ := effectiveFloor(); w != DefaultSmallFloorW {
		t.Fatalf("低于硬下限应回默认，得到 %d", w)
	}
	SetSmallWindowFloor(true, 2000, 720) // 不小于引擎下限，没有"小"的意义
	if _, h := effectiveFloor(); h != DefaultSmallFloorH {
		t.Fatalf("不低于引擎下限应回默认，得到 %d", h)
	}
	SetSmallWindowFloor(true, 480, 270)
	if w, h := effectiveFloor(); w != 480 || h != 270 {
		t.Fatalf("合法下限应原样生效，得到 %d×%d", w, h)
	}
	SetSmallWindowFloor(false, 480, 270)
	if w, h := effectiveFloor(); w != EngineMinW || h != EngineMinH {
		t.Fatalf("关掉后应回引擎下限，得到 %d×%d", w, h)
	}
}

// TestSmallWindowBypassGuard 绕过条件：只在模式开着且目标比引擎下限小时
// 才绕过；正常尺寸或模式关着都走普通 MoveWindow。
func TestSmallWindowBypassGuard(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)

	if smallWindowBypass(800, 450) {
		t.Fatal("模式关着不应绕过")
	}
	SetSmallWindowFloor(true, 640, 360)
	if smallWindowBypass(EngineMinW, 720) {
		t.Fatal("不小于引擎下限不应绕过")
	}
	if !smallWindowBypass(1280, 600) {
		t.Fatal("任一维小于引擎下限都会被引擎夹回，应当绕过")
	}
	if !smallWindowBypass(640, 360) {
		t.Fatal("小窗口模式开着、目标小于引擎下限应绕过")
	}
}

// TestPlanLayoutSmallFloor 小窗口模式下平铺容量按配置下限算：
// 2560 宽的工作区按 640×360 能铺 4 列（引擎下限只有 2 列）。
func TestPlanLayoutSmallFloor(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)

	// 模式没开：下限应仍是引擎值
	p := CurrentLayoutPlan(LayoutRequest{Count: 4, Mode: "tile"})
	if p.MinW != EngineMinW || p.MinH != EngineMinH {
		t.Fatalf("模式没开应是引擎下限，得到 %d×%d", p.MinW, p.MinH)
	}

	SetSmallWindowFloor(true, 640, 360)
	p = CurrentLayoutPlan(LayoutRequest{Count: 12, Mode: "tile"})
	if p.MinW != 640 || p.MinH != 360 {
		t.Fatalf("规划下限应为 640×360，得到 %d×%d", p.MinW, p.MinH)
	}
	// 用固定 2560×1390 工作区验证 12 开平铺容量，避免 CI 1024×768 虚拟屏导致误判。
	p = PlanLayout(LayoutRequest{Count: 12, Mode: "tile"}, TargetRect{W: 2560, H: 1390}, p.MinW, p.MinH)
	if p.Mode != "tile" || !p.Feasible {
		t.Fatalf("12 开应可真平铺：mode=%s feasible=%v reason=%s", p.Mode, p.Feasible, p.Reason)
	}
	if len(p.Rects) != 12 {
		t.Fatalf("矩形数=%d", len(p.Rects))
	}
	for i, r := range p.Rects {
		if r.W < 640 || r.H < 360 {
			t.Fatalf("窗口%d小于配置下限：%+v", i, r)
		}
	}
}

// --- 快照缩放与拖拽停放状态机 ---

func TestScaleSnapshotSize(t *testing.T) {
	cases := []struct {
		w, h, maxW int32
		wantW      int32
		wantH      int32
	}{
		{0, 100, 480, 0, 0},
		{100, 0, 480, 0, 0},
		{320, 180, 480, 320, 180},
		{1920, 1080, 0, 1920, 1080},
		{1920, 1080, 480, 480, 270},
		{2560, 1440, 480, 480, 270},
		{1000, 1, 480, 480, 1},
	}
	for _, tc := range cases {
		gotW, gotH := scaleSnapshotSize(tc.w, tc.h, tc.maxW)
		if gotW != tc.wantW || gotH != tc.wantH {
			t.Fatalf("scaleSnapshotSize(%d,%d,%d) = (%d,%d), want (%d,%d)",
				tc.w, tc.h, tc.maxW, gotW, gotH, tc.wantW, tc.wantH)
		}
	}
}

func TestParkedGamesStateMachine(t *testing.T) {
	const fakeHwnd uintptr = 0xDEADBEEF
	parkedMu.Lock()
	delete(parkedGames, fakeHwnd)
	parkedMu.Unlock()

	if isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected unparked initially")
	}

	orig := windowRect{left: 100, top: 120, right: 500, bottom: 420}
	parkGameOffscreen(fakeHwnd, orig)
	if !isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected parked after parkGameOffscreen")
	}

	// 二次停放不应覆盖最初的 orig
	parkGameOffscreen(fakeHwnd, windowRect{left: -32000, top: -32000, right: -31600, bottom: -31700})
	parkedMu.Lock()
	gotOrig := parkedGames[fakeHwnd]
	parkedMu.Unlock()
	if gotOrig != orig {
		t.Fatalf("expected original rect %+v preserved, got %+v", orig, gotOrig)
	}

	unparkGameToRect(fakeHwnd, 200, 220, 400, 300)
	if isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected unparked after unparkGameToRect")
	}

	// 测试 restoreParkedGameIfAny 清理状态
	parkGameOffscreen(fakeHwnd, orig)
	restoreParkedGameIfAny(fakeHwnd)
	if isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected unparked after restoreParkedGameIfAny")
	}
}

// --- 窗口呈现模式切换 ---

func TestPresentationSwitchFastPathDoesNotWaitOrReapply(t *testing.T) {
	applied, pauses := 0, 0
	ready := false
	pause := func(time.Duration) { pauses++ }
	if !switchWindowPresentation(func() bool { return ready }, func() { applied++; ready = true }, pause) {
		t.Fatal("直接样式切换应成功")
	}
	if applied != 1 || pauses != 0 {
		t.Fatalf("成功后不能逐窗固定等待：apply=%d pause=%d", applied, pauses)
	}
	if !switchWindowPresentation(func() bool { return ready }, func() { applied++ }, pause) || applied != 1 || pauses != 0 {
		t.Fatal("已有目标状态应直接返回")
	}
}

func TestSevenPresentationSwitchesDoNotAccumulateFixedDelays(t *testing.T) {
	waited := time.Duration(0)
	for i := 0; i < 7; i++ {
		ready := false
		if !switchWindowPresentation(func() bool { return ready }, func() { ready = true }, func(d time.Duration) { waited += d }) {
			t.Fatal("窗口切换失败")
		}
	}
	if waited != 0 {
		t.Fatalf("七窗成功切换不应积累等待：%v", waited)
	}
}

func TestPresentationSwitchFailureHasBoundedPolling(t *testing.T) {
	applied, waited := 0, time.Duration(0)
	if switchWindowPresentation(func() bool { return false }, func() { applied++ }, func(d time.Duration) { waited += d }) {
		t.Fatal("样式未生效不能报成功")
	}
	if applied != 1 || waited != 80*time.Millisecond {
		t.Fatalf("失败探测应有界且不能循环模拟按键：apply=%d waited=%v", applied, waited)
	}
}

// 隐藏原生窗口可验证样式路径与真实边框，无需切换用户游戏或输入全局快捷键。
func TestSevenNativeHiddenPresentationRoundTrips(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	g, _ := enterPhysicalPixels()
	defer g.restore()
	create := user32dll.NewProc("CreateWindowExW")
	destroy := user32dll.NewProc("DestroyWindow")
	class, _ := syscall.UTF16PtrFromString("STATIC")
	var handles []uintptr
	for i := 0; i < 7; i++ {
		h, _, err := create.Call(0, uintptr(unsafe.Pointer(class)), 0, wsCaption|wsThickFrame|wsSysMenu, 0, 0, 1024, 720, 0, 0, 0, 0)
		if h == 0 {
			t.Fatalf("创建隐藏样式测试窗失败：%v", err)
		}
		defer destroy.Call(h)
		handles = append(handles, h)
	}
	start := time.Now()
	for _, h := range handles {
		if !enterFullscreen(h) || !exitFullscreen(h) {
			t.Fatal("隐藏原生窗全屏/窗口往返失败")
		}
	}
	elapsed := time.Since(start)
	t.Logf("七个隐藏原生窗口全屏/窗口往返耗时：%v", elapsed)
	if elapsed > 4*time.Second {
		t.Fatalf("不应再积累旧的逐窗快捷键等待：%v", elapsed)
	}
}
