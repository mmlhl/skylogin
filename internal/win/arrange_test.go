package win

import (
	"reflect"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

// 级联排行的数学：放得下顺序铺，放不下等距错开且不出屏。
// 场景基准：2560×1440 屏 125% 缩放（工作区高约 1390），引擎最小窗 1024×720，
// 7 开收缩成 2 列 × 4 行——正是用户遇到的"有的窗口盖住别的"场景。
func TestCascadeYPositions(t *testing.T) {
	const top, bottom = int32(0), int32(1390)

	t.Run("放得下就顺序铺", func(t *testing.T) {
		got := cascadeYPositions([]int32{600, 600}, top, bottom)
		want := []int32{0, 600}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("行 %d: got %d want %d (all=%v)", i, got[i], want[i], got)
			}
		}
	})

	t.Run("7开4行级联错开", func(t *testing.T) {
		got := cascadeYPositions([]int32{720, 720, 720, 720}, top, bottom)
		// 步长 = (1390-720)/3 = 223，每行错开 223px，末行贴底
		want := []int32{0, 223, 446, 669}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("行 %d: got %d want %d (all=%v)", i, got[i], want[i], got)
			}
		}
		// 相邻两行必须错开足够一眼分辨、且点得到标题（≥32px）
		for i := 1; i < len(got); i++ {
			if got[i]-got[i-1] < 32 {
				t.Fatalf("行 %d 和 %d 只错开 %dpx，标题条点不到 (all=%v)", i-1, i, got[i]-got[i-1], got)
			}
		}
	})

	t.Run("任何一行底边不出屏", func(t *testing.T) {
		cases := [][]int32{
			{720, 720, 720, 720},
			{900, 300, 500, 720, 100},
			{1000, 1000},
		}
		for _, rowH := range cases {
			got := cascadeYPositions(rowH, top, bottom)
			for i, y := range got {
				if y < top {
					t.Fatalf("rowH=%v 行 %d 顶部越界 %d", rowH, i, y)
				}
				if y+rowH[i] > bottom {
					t.Fatalf("rowH=%v 行 %d 底部越界 %d+%d", rowH, i, y, rowH[i])
				}
			}
		}
	})

	t.Run("单行比屏幕还高时钉在顶部", func(t *testing.T) {
		got := cascadeYPositions([]int32{1500}, top, bottom)
		if got[0] != top {
			t.Fatalf("got %d want %d", got[0], top)
		}
	})

	t.Run("极端挤压也保持递增可点", func(t *testing.T) {
		// 10 行远超屏幕：步长被压到 1px 但顺序不乱、不出屏
		rows := make([]int32, 10)
		for i := range rows {
			rows[i] = 720
		}
		got := cascadeYPositions(rows, top, bottom)
		for i := 1; i < len(got); i++ {
			if got[i] < got[i-1] {
				t.Fatalf("行 %d 比上一行还高: %d < %d", i, got[i], got[i-1])
			}
		}
		last := len(got) - 1
		if got[last]+rows[last] > bottom {
			t.Fatalf("末行底部越界")
		}
	})
}

// --- 级联步长与堆叠方案 ---

// 级联步长自适应（2026-10-29 实测调整）：
// ≤4 开 44px 紧凑一摞；>4 开满扇形摊开；小屏富余不足自动收缩且不出屏。
// 基准屏：2K 200%（工作区 3000×2040）与 1080p（1920×1040）。
func TestPlanCascadeSteps(t *testing.T) {
	t.Run("小开数保持44px紧凑步长", func(t *testing.T) {
		wa := windowRect{left: 0, top: 0, right: 3000, bottom: 2040}
		for _, n := range []int{2, 4} {
			rects := planCascade(n, 0, 0, wa)
			step := rects[1].left - rects[0].left
			if step != 44 {
				t.Fatalf("N=%d 步长 %d，want 44", n, step)
			}
		}
	})

	t.Run("大开数切满扇形", func(t *testing.T) {
		wa := windowRect{left: 0, top: 0, right: 3000, bottom: 2040}
		n := 8
		rects := planCascade(n, 0, 0, wa)
		step := rects[1].left - rects[0].left
		// 满扇步长 = min(横富余, 竖富余)/(n-1) = min(1976,1320)/7 = 188
		if step != 188 {
			t.Fatalf("N=8 满扇步长 %d，want 188", step)
		}
		// 整摞居中且不出屏
		last := rects[n-1]
		if last.right > wa.right || last.bottom > wa.bottom {
			t.Fatalf("末窗出屏: %+v", last)
		}
	})

	t.Run("1080p 八开也满扇且不出屏", func(t *testing.T) {
		wa := windowRect{left: 0, top: 0, right: 1920, bottom: 1040}
		n := 8
		rects := planCascade(n, 0, 0, wa)
		// 满扇步长 = min(896,320)/7 = 45（恰好和紧凑步长一个量级，取满扇值）
		step := rects[1].left - rects[0].left
		if step < 1 {
			t.Fatalf("步长被压没了: %d", step)
		}
		for i, r := range rects {
			if r.left < wa.left || r.top < wa.top || r.right > wa.right || r.bottom > wa.bottom {
				t.Fatalf("窗 %d 出屏: %+v", i, r)
			}
		}
	})

	t.Run("小屏富余不足自动收缩", func(t *testing.T) {
		// 笔记本 1366×728：竖向富余只有 8px，步长必须收缩到 1 而不是出屏
		wa := windowRect{left: 0, top: 0, right: 1366, bottom: 728}
		n := 6
		rects := planCascade(n, 0, 0, wa)
		for i, r := range rects {
			if r.left < wa.left || r.top < wa.top || r.right > wa.right || r.bottom > wa.bottom {
				t.Fatalf("窗 %d 出屏: %+v", i, r)
			}
		}
	})
}

// 四种堆叠方案的结构特征 + 不出屏（基准屏 2560×1388 = 用户实测工作区）。
func TestStackSchemes(t *testing.T) {
	wa := windowRect{left: 0, top: 0, right: 2560, bottom: 1388}
	n := 8
	for _, tc := range []struct {
		scheme, name string
		check        func(t *testing.T, rs []windowRect)
	}{
		{SchemeDual, "双摞", func(t *testing.T, rs []windowRect) {
			// 左摞 4 个全在左半区、右摞 4 个全在右半区
			for i, r := range rs {
				mid := int32(1280)
				side := r.right <= mid+44
				if i < 4 && !side {
					t.Fatalf("窗 %d 应在左半区: %+v", i+1, r)
				}
				if i >= 4 && r.left < mid-44 {
					t.Fatalf("窗 %d 应在右半区: %+v", i+1, r)
				}
			}
		}},
		{SchemeRows, "两行横向", func(t *testing.T, rs []windowRect) {
			// 只有两个 y 值：上行 4 个贴顶、下行 4 个贴底
			ys := map[int32]int{}
			for _, r := range rs {
				ys[r.top]++
			}
			if len(ys) != 2 {
				t.Fatalf("应有且仅有两行，实际 y 值: %v", ys)
			}
		}},
		{SchemeCols, "两列竖向", func(t *testing.T, rs []windowRect) {
			// 只有两个 x 值，且两列不重叠（右列左 ≥ 左列右）
			if rs[4].left < rs[0].right {
				t.Fatalf("两列重叠: 左列右=%d 右列左=%d", rs[0].right, rs[4].left)
			}
		}},
		{SchemeFan, "满扇形", func(t *testing.T, rs []windowRect) {
			step := rs[1].left - rs[0].left
			if step <= 44 {
				t.Fatalf("满扇步长应 > 44，实际 %d", step)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := planStacking(tc.scheme, n, 0, 0, wa)
			if len(rs) != n {
				t.Fatalf("窗口数 %d != %d", len(rs), n)
			}
			for i, r := range rs {
				if r.left < wa.left || r.top < wa.top || r.right > wa.right || r.bottom > wa.bottom {
					t.Fatalf("窗 %d 出屏: %+v", i+1, r)
				}
				if r.right-r.left != 1024 || r.bottom-r.top != 720 {
					t.Fatalf("窗 %d 尺寸不对: %dx%d", i+1, r.right-r.left, r.bottom-r.top)
				}
			}
			if tc.check != nil {
				tc.check(t, rs)
			}
		})
	}
}

// --- 主窗默认尺寸与合法矩形 ---

// 主窗默认尺寸算法：设计尺寸要夹进工作区，小屏上宁可变小也不能出屏；
// 极小屏保底用整个工作区。场景：200% 缩放屏（物理 3000×2120）与
// 小屏（1366×768）两种典型。
func TestFitInWorkArea(t *testing.T) {
	t.Run("大屏不夹", func(t *testing.T) {
		w, h := fitInWorkArea(2800, 1800, 3000, 2040)
		if w != 2800 || h != 1800 {
			t.Fatalf("got %dx%d want 2800x1800", w, h)
		}
	})

	t.Run("小屏夹进工作区", func(t *testing.T) {
		w, h := fitInWorkArea(2800, 1800, 1366, 728)
		if w != 1366-48 || h != 728-48 {
			t.Fatalf("got %dx%d want %dx%d", w, h, 1366-48, 728-48)
		}
	})

	t.Run("极小屏保底用整个工作区", func(t *testing.T) {
		w, _ := fitInWorkArea(2800, 1800, 300, 400)
		if w != 300 {
			t.Fatalf("got %d want 300", w)
		}
	})
}

// 记录的矩形还能不能用：尺寸太小或完全在虚拟屏幕外的都要拒掉，
// 否则换了显示器布局后主窗会恢复到看不见的地方。
func TestSaneWinRect(t *testing.T) {
	t.Run("正常矩形", func(t *testing.T) {
		if !saneWinRect(100, 120, 2800, 1800) {
			t.Fatal("正常矩形被拒了")
		}
	})

	t.Run("太小", func(t *testing.T) {
		if saneWinRect(0, 0, 400, 300) {
			t.Fatal("过小矩形通过了")
		}
	})

	t.Run("完全在屏幕外", func(t *testing.T) {
		// 虚拟屏幕从 (0,0) 开始，(-32000,-32000) 是最小化窗口的老巢
		if saneWinRect(-32000, -32000, 2800, 1800) {
			t.Fatal("屏幕外矩形通过了")
		}
	})
}

// --- Z 序恢复 ---

func TestClientZRanksUseOnlyMappedMainWindows(t *testing.T) {
	got := clientZRanks([]uintptr{999, 20, 888, 10, 30}, map[uintptr]uint32{10: 72, 20: 31, 30: 99})
	if !reflect.DeepEqual(got, map[uint32]int{99: 1, 72: 2, 31: 3}) {
		t.Fatalf("主窗口排名错误：%v", got)
	}
}

func TestRestoreClientZOrderUsesExplicitNativeChain(t *testing.T) {
	cells := []ClientCell{{PID: 71}, {PID: 0}, {PID: 35}, {PID: 71}, {PID: 90}, {PID: 88}}
	var calls [][2]uintptr
	count := restoreClientZOrderWith(cells, func(pid uint32) uintptr {
		if pid == 90 {
			return 0
		}
		return uintptr(pid + 1000)
	}, func(hwnd, after, flags uintptr) bool {
		if flags&swpNoMove == 0 || flags&swpNoSize == 0 || flags&swpNoActivate == 0 || flags&swpNoZOrder != 0 {
			t.Fatalf("不应激活或移动：%x", flags)
		}
		calls = append(calls, [2]uintptr{hwnd, after})
		return true
	})
	want := [][2]uintptr{{1088, 0}, {1035, 1088}, {1071, 1035}}
	if count != 3 || !reflect.DeepEqual(calls, want) {
		t.Fatalf("必须从最前到最后建立明确插入链：%d %v", count, calls)
	}
}

func TestRestorePlannedLayersKeepsGeometryAndRetriesNativeMismatch(t *testing.T) {
	cells := []ClientCell{{PID: 1}, {PID: 2}, {PID: 3}}
	rects := []TargetRect{{X: 10, ZOrder: 3}, {X: 20, ZOrder: 1}, {X: 30, ZOrder: 2}}
	ordered := plannedClientZCells(cells, rects)
	if ordered[0].PID != 2 || ordered[1].PID != 3 || ordered[2].PID != 1 || cells[0].PID != 1 || rects[0].X != 10 {
		t.Fatal("层级排序不能改变几何绑定")
	}
	passes, checks := 0, 0
	got := restoreClientZOrderVerifiedWith(ordered, func(pid uint32) uintptr { return uintptr(pid) }, func(hwnd, after, flags uintptr) bool {
		if after == 0 {
			passes++
		}
		return true
	}, func() map[uint32]int {
		checks++
		if checks == 1 {
			return map[uint32]int{1: 1, 2: 2, 3: 3}
		}
		return map[uint32]int{2: 1, 3: 2, 1: 3}
	})
	if got != 3 || passes != 2 {
		t.Fatalf("原生未兑现时必须读取并重建链：%d %d", got, passes)
	}
}

// 使用不可见、无激活的测试窗验证真正的系统Z序；不会读取或移动任何游戏窗口。
func TestRestoreClientZOrderNativeHiddenWindows(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	create := user32dll.NewProc("CreateWindowExW")
	destroy := user32dll.NewProc("DestroyWindow")
	class, _ := syscall.UTF16PtrFromString("STATIC")
	wanted := map[uintptr]uint32{}
	handles := map[uint32]uintptr{}
	for pid := uint32(1); pid <= 3; pid++ {
		hwnd, _, err := create.Call(0, uintptr(unsafe.Pointer(class)), 0, 0x80000000, 0, 0, 40, 40, 0, 0, 0, 0)
		if hwnd == 0 {
			t.Fatalf("创建隐藏测试窗口失败：%v", err)
		}
		defer destroy.Call(hwnd)
		wanted[hwnd] = pid
		handles[pid] = hwnd
	}
	read := func() map[uint32]int {
		clientZEnum.Lock()
		defer clientZEnum.Unlock()
		clientZEnum.wanted, clientZEnum.top = wanted, nil
		procEnumWindows.Call(clientZCallback, 0)
		ranks := clientZRanks(clientZEnum.top, wanted)
		clientZEnum.wanted, clientZEnum.top = nil, nil
		return ranks
	}
	for _, cells := range [][]ClientCell{{{PID: 2}, {PID: 1}, {PID: 3}}, {{PID: 3}, {PID: 2}, {PID: 1}}} {
		moved := restoreClientZOrderVerifiedWith(cells, func(pid uint32) uintptr { return handles[pid] }, func(hwnd, after, flags uintptr) bool {
			ok, _, _ := procSetWindowPos.Call(hwnd, after, 0, 0, 0, 0, flags)
			return ok != 0
		}, read)
		if moved != 3 || !clientZOrderMatches(cells, read()) {
			t.Fatalf("真实原生层级未按计划恢复：moved=%d ranks=%v", moved, read())
		}
	}
}

// --- 前台窗口查询 ---

// 读前台必须和系统一致，且不能有副作用。
// 曾经的实现误用 SetForegroundWindow 读前台：返回值是 BOOL，
// 拿它当窗口句柄解析出 pid 恒为 0，且每次调用都可能把前台挪走。
func TestForegroundWindowMatchesSystem(t *testing.T) {
	gotH, _ := ForegroundWindow()
	wantH, _, _ := procGetForegroundW.Call()
	if gotH != wantH {
		t.Fatalf("ForegroundWindow() = %#x，系统 GetForegroundWindow = %#x", gotH, wantH)
	}
}

func TestCalcMainResizeRect(t *testing.T) {
	start := windowRect{left: 100, top: 80, right: 1100, bottom: 780} // 1000x700
	startPt := point{X: 500, Y: 400}

	// 1. 右下角拉伸与缩小钳制
	nx, ny, nw, nh, ok := calcMainResizeRect(start, startPt, point{X: 620, Y: 450}, "se", 720, 500)
	if !ok || nx != 100 || ny != 80 || nw != 1120 || nh != 750 {
		t.Fatalf("se 拉伸不符: (%d,%d,%d,%d) ok=%v", nx, ny, nw, nh, ok)
	}
	nx, ny, nw, nh, ok = calcMainResizeRect(start, startPt, point{X: -100, Y: -100}, "se", 720, 500)
	if !ok || nx != 100 || ny != 80 || nw != 720 || nh != 500 {
		t.Fatalf("se 最小尺寸钳制不符: (%d,%d,%d,%d) ok=%v", nx, ny, nw, nh, ok)
	}

	// 2. 左上角拉伸与触底锚定（右底边不能漂移）
	nx, ny, nw, nh, ok = calcMainResizeRect(start, startPt, point{X: 450, Y: 360}, "nw", 720, 500)
	if !ok || nx != 50 || ny != 40 || nw != 1050 || nh != 740 || nx+nw != 1100 || ny+nh != 780 {
		t.Fatalf("nw 拉伸不符: (%d,%d,%d,%d) ok=%v", nx, ny, nw, nh, ok)
	}
	nx, ny, nw, nh, ok = calcMainResizeRect(start, startPt, point{X: 900, Y: 900}, "nw", 720, 500)
	if !ok || nw != 720 || nh != 500 || nx != 1100-720 || ny != 780-500 {
		t.Fatalf("nw 缩小时对边锚定不符: (%d,%d,%d,%d) ok=%v", nx, ny, nw, nh, ok)
	}

	// 3. 单边（n/s/e/w）与对角（ne/sw）验证
	for _, tc := range []struct {
		edge       string
		dx, dy     int32
		wx, wy     int32
		ww, wh     int32
	}{
		{"n", 30, -20, 100, 60, 1000, 720},
		{"s", 30, 20, 100, 80, 1000, 720},
		{"e", 40, 20, 100, 80, 1040, 700},
		{"w", -40, 20, 60, 80, 1040, 700},
		{"ne", 20, -20, 100, 60, 1020, 720},
		{"sw", -20, 20, 80, 80, 1020, 720},
	} {
		gx, gy, gw, gh, gok := calcMainResizeRect(start, startPt, point{X: startPt.X + tc.dx, Y: startPt.Y + tc.dy}, tc.edge, 720, 500)
		if !gok || gx != tc.wx || gy != tc.wy || gw != tc.ww || gh != tc.wh {
			t.Fatalf("edge=%s 结果 (%d,%d,%d,%d) != 期望 (%d,%d,%d,%d)", tc.edge, gx, gy, gw, gh, tc.wx, tc.wy, tc.ww, tc.wh)
		}
	}

	// 4. 非法方向返回 false
	if _, _, _, _, ok := calcMainResizeRect(start, startPt, startPt, "invalid", 720, 500); ok {
		t.Fatal("非法 edge 应返回 ok=false")
	}
}
