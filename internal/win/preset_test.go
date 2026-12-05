// 预设引擎测试：与前端生成的黄金样本逐位对账 + 摆放矩形的基本性质。
//
// 黄金样本 internal/win/testdata/preset_golden.json 由 web/tests/preset-golden.mjs
// 用前端实现生成；本文件不改样本、也不改算法去凑——有对不上的用例如实写进报告。
package win

import (
	"encoding/json"
	"math"
	"os"
	"strconv"
	"testing"
)

// goldenCase 黄金样本里的一条用例（JSON 结构见 spec-w1-preset.md「黄金样本」一节）。
type goldenCase struct {
	Preset      string   `json:"preset"`
	Chrome      string   `json:"chrome"` // dock / free
	W           float64  `json:"w"`
	H           float64  `json:"h"`
	Keys        []string `json:"keys"`
	PrimaryKeys []string `json:"primaryKeys"`
	Top         float64  `json:"top"`
	Right       float64  `json:"right"`
	CenterCols  int      `json:"centerCols"`
	Items       []struct {
		Key  string  `json:"key"`
		Zone string  `json:"zone"`
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
		W    float64 `json:"w"`
		H    float64 `json:"h"`
	} `json:"items"`
}

// goldenFile 黄金样本文件结构。
type goldenFile struct {
	Version int          `json:"version"`
	Cases   []goldenCase `json:"cases"`
}

// loadGoldenCases 读黄金样本；文件缺失时跳过测试（生成脚本在前端那批交付）。
func loadGoldenCases(t *testing.T) []goldenCase {
	t.Helper()
	b, err := os.ReadFile("testdata/preset_golden.json")
	if err != nil {
		t.Fatalf("读黄金样本失败: %v", err)
	}
	var g goldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatalf("黄金样本 JSON 解析失败: %v", err)
	}
	return g.Cases
}

// coordEqual 坐标比对：期望值已四舍五入到 4 位小数，实际值容差 1e-4。
func coordEqual(t *testing.T, what, desc string, want, got float64) bool {
	t.Helper()
	if math.Abs(want-got) > 1e-4 {
		t.Errorf("%s %s：期望 %.4f，实际 %.4f（差 %.6g）", desc, what, want, got, math.Abs(want-got))
		return false
	}
	return true
}

// TestSolvePresetGolden 用 SolvePreset 重算黄金样本的每一条用例并逐字段对账：
// top / right / centerCols、items 的条数与顺序（key、zone）、每个坐标（容差 1e-4）。
func TestSolvePresetGolden(t *testing.T) {
	cases := loadGoldenCases(t)
	if len(cases) == 0 {
		t.Fatal("黄金样本没有任何用例")
	}
	passed := 0
	for _, tc := range cases {
		desc := tc.Preset + "/" + tc.Chrome +
			" " + strconv.FormatFloat(tc.W, 'f', -1, 64) + "x" + strconv.FormatFloat(tc.H, 'f', -1, 64) +
			" n=" + strconv.Itoa(len(tc.Keys)) + " primaryKeys=" + strconv.Itoa(len(tc.PrimaryKeys))
		c := DockChrome
		if tc.Chrome == "free" {
			c = FreeChrome
		} else if tc.Chrome != "dock" {
			t.Errorf("%s：未知的 chrome %q", desc, tc.Chrome)
			continue
		}
		res, err := SolvePreset(tc.Preset, tc.Keys, tc.W, tc.H, c, tc.PrimaryKeys, DefaultTarget)
		if err != nil {
			t.Errorf("%s：SolvePreset 报错: %v", desc, err)
			continue
		}
		ok := true
		ok = coordEqual(t, "top", desc, tc.Top, res.Top) && ok
		ok = coordEqual(t, "right", desc, tc.Right, res.Right) && ok
		if tc.CenterCols != res.CenterCols {
			t.Errorf("%s：centerCols 期望 %d，实际 %d", desc, tc.CenterCols, res.CenterCols)
			ok = false
		}
		if len(res.Items) != len(tc.Items) {
			t.Errorf("%s：items 条数期望 %d，实际 %d", desc, len(tc.Items), len(res.Items))
			ok = false
		} else {
			for i, want := range tc.Items {
				got := res.Items[i]
				if got.Key != want.Key || got.Zone != want.Zone {
					t.Errorf("%s：items[%d] 期望 %s/%s，实际 %s/%s", desc, i, want.Key, want.Zone, got.Key, got.Zone)
					ok = false
					continue
				}
				ok = coordEqual(t, "items["+strconv.Itoa(i)+"].x", desc, want.X, got.X) && ok
				ok = coordEqual(t, "items["+strconv.Itoa(i)+"].y", desc, want.Y, got.Y) && ok
				ok = coordEqual(t, "items["+strconv.Itoa(i)+"].w", desc, want.W, got.W) && ok
				ok = coordEqual(t, "items["+strconv.Itoa(i)+"].h", desc, want.H, got.H) && ok
			}
		}
		if ok {
			passed++
		}
	}
	if passed != len(cases) {
		t.Fatalf("对账结果：%d/%d 条通过（未通过的已逐条列在上面）", passed, len(cases))
	}
	t.Logf("黄金样本对账：%d/%d 条全部通过", passed, len(cases))
}

// TestSolvePresetRejectsUnknownPreset 预设引擎只解内置预设：custom / 乱值要报错。
func TestSolvePresetRejectsUnknownPreset(t *testing.T) {
	keys := []string{"a1", "a2", "a3"}
	for _, p := range []string{"custom", "", "nope", "AUTO"} {
		if _, err := SolvePreset(p, keys, 2560, 1360, FreeChrome, nil, DefaultTarget); err == nil {
			t.Errorf("preset %q 应返回错误", p)
		}
	}
	for _, p := range []string{"auto", "top", "right", "dual", "grid"} {
		if _, err := SolvePreset(p, keys, 2560, 1360, FreeChrome, nil, DefaultTarget); err != nil {
			t.Errorf("preset %q 不应报错: %v", p, err)
		}
	}
}

// TestPlanAutoTrivialPlan 单个窗口没有侧栏：planAuto 返回全零。
func TestPlanAutoTrivialPlan(t *testing.T) {
	plan := PlanAuto(1, 2560, 1360, FreeChrome, DefaultTarget, 1)
	if plan.K != 0 || plan.M != 0 || plan.Top != 0 || plan.Right != 0 {
		t.Fatalf("n=1 应返回全零 plan：%+v", plan)
	}
}

// TestPlanAutoKnownSplit auto 在 2560×1360 独立小窗下 n=6 应切出 3 顶栏 + 2 右栏
// （黄金样本同一条用例，厚度已在逐位对账里核对，这里只锁 k / m）。
func TestPlanAutoKnownSplit(t *testing.T) {
	plan := PlanAuto(6, 2560, 1360, FreeChrome, DefaultTarget, 1)
	if plan.K != 3 || plan.M != 2 {
		t.Fatalf("n=6 的 (k,m) 应为 (3,2)：%+v", plan)
	}
}

// TestSolvePresetTopExactThickness 手算一例精确断言（与前端单测同一题，keys a…f 共 6 个：
// 主位在主区、顶栏 5 个槽位——规格原文「keys a…e」与公式矛盾，见 w1-report 第 1 条）：
// FREE_CHROME、W=3440、H=1400、preset top：
// top = 34 + 6 + ((3440 − 4·6)/5 − 12) / (16/9)，未触上限 (1−0.58)×1400 = 588。
func TestSolvePresetTopExactThickness(t *testing.T) {
	keys := []string{"a", "b", "c", "d", "e", "f"}
	res, err := SolvePreset("top", keys, 3440, 1400, FreeChrome, nil, DefaultTarget)
	if err != nil {
		t.Fatal(err)
	}
	wantTop := 34 + 6 + ((3440.0-4*6.0)/5-12)/(16.0/9.0)
	if math.Abs(res.Top-wantTop) > 1e-9 {
		t.Fatalf("top 期望 %.10f，实际 %.10f", wantTop, res.Top)
	}
	for i, it := range res.Items {
		if it.Zone == "top" {
			wantX := float64(i-1) * ((3440.0-24.0)/5 + 6) // i=0 是主位，顶栏从 i=1 起
			tw := (3440.0 - 24.0) / 5
			if math.Abs(it.X-wantX) > 1e-9 || math.Abs(it.Y) > 1e-9 ||
				math.Abs(it.W-tw) > 1e-9 || math.Abs(it.H-res.Top) > 1e-9 {
				t.Fatalf("顶栏第 %d 个槽位不对：%+v（期望 x=%.4f w=%.4f h=%.4f）", i, it, wantX, tw, res.Top)
			}
		} else if it.Zone == "center" {
			if math.Abs(it.X) > 1e-9 || math.Abs(it.Y-(res.Top+6)) > 1e-9 ||
				math.Abs(it.W-3440) > 1e-9 || math.Abs(it.H-(1400-res.Top-6)) > 1e-9 {
				t.Fatalf("主位槽位不对：%+v", it)
			}
		}
	}
}

// TestSolvePresetTargetsAutoPrimaryAndInsets 3 个账号 + auto 在 2560×1360 工作区：
// 主位标记、客户区与外框的收缩关系、槽位说明都要对。
func TestSolvePresetTargetsAutoPrimaryAndInsets(t *testing.T) {
	accounts := []ComposeAccount{{AccountKey: "a1"}, {AccountKey: "a2"}, {AccountKey: "a3"}}
	area := ComposeRect{X: 100, Y: 60, W: 2560, H: 1360}
	insets := FrameInsets{Left: 6, Top: 34, Right: 6, Bottom: 6}
	targets, err := SolvePresetTargets("auto", accounts, []string{"a2"}, area, insets)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 3 {
		t.Fatalf("应有 3 个矩形：%d", len(targets))
	}
	for i, w := range targets {
		if w.Index != i {
			t.Fatalf("Index 应按 keys 顺序：%d != %d", w.Index, i)
		}
		if w.X != w.OuterX+insets.Left || w.Y != w.OuterY+insets.Top ||
			w.W != w.OuterW-insets.Left-insets.Right || w.H != w.OuterH-insets.Top-insets.Bottom {
			t.Fatalf("客户区应等于外框按 insets 收缩：%+v", w)
		}
		if w.OuterX < area.X || w.OuterY < area.Y || w.OuterX+w.OuterW > area.X+area.W || w.OuterY+w.OuterH > area.Y+area.H {
			t.Fatalf("外框应落在工作区里（含 area 偏移）：%+v", w)
		}
	}
	// 主位是 a2（标了 ★ 的那个），不管它被分到哪个区
	primaryCount := 0
	for _, w := range targets {
		if w.AccountKey == "a2" {
			if !w.IsPrimary {
				t.Fatal("a2 标了 ★ 应是主位")
			}
			primaryCount++
		} else if w.IsPrimary {
			t.Fatalf("%s 没标 ★ 不应是主位：%+v", w.AccountKey, w)
		}
	}
	if primaryCount != 1 {
		t.Fatalf("主位应有 1 个：%d", primaryCount)
	}
	// 槽位说明按区域给
	for _, w := range targets {
		switch {
		case w.SlotLabel == "主位":
		case w.SlotLabel == "顶部栏":
		case w.SlotLabel == "右侧栏":
		default:
			t.Fatalf("槽位说明不对：%+v", w)
		}
	}
}

// TestSolvePresetTargetsGridNoPrimary grid 预设没有主位：全部分到主区且 IsPrimary 全 false。
func TestSolvePresetTargetsGridNoPrimary(t *testing.T) {
	accounts := []ComposeAccount{{AccountKey: "a1"}, {AccountKey: "a2"}, {AccountKey: "a3"}}
	area := ComposeRect{W: 2560, H: 1360}
	targets, err := SolvePresetTargets("grid", accounts, []string{"a1"}, area, FrameInsets{})
	if err != nil {
		t.Fatal(err)
	}
	// grid 铺满整个工作区（列数按宽高比自动定，逐个格子不一定都贴原点）：
	// 左上角从 (0,0) 起，右下角到 (W,H) 止
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, w := range targets {
		if w.IsPrimary {
			t.Fatalf("grid 下不应有主位：%+v", w)
		}
		if w.SlotLabel != "主位" {
			t.Fatalf("grid 全在主区，说明应是主位：%+v", w)
		}
		minX = math.Min(minX, float64(w.OuterX))
		minY = math.Min(minY, float64(w.OuterY))
		maxX = math.Max(maxX, float64(w.OuterX+w.OuterW))
		maxY = math.Max(maxY, float64(w.OuterY+w.OuterH))
	}
	if minX != 0 || minY != 0 || maxX != float64(area.W) || maxY != float64(area.H) {
		t.Fatalf("grid 应铺满工作区：左上 (%.0f,%.0f) 右下 (%.0f,%.0f)，期望 (0,0)-(%d,%d)",
			minX, minY, maxX, maxY, area.W, area.H)
	}
}

// TestSolvePresetTargetsInvalidPreset 非法 preset 返回错误，不给任何矩形。
func TestSolvePresetTargetsInvalidPreset(t *testing.T) {
	accounts := []ComposeAccount{{AccountKey: "a1"}}
	if _, err := SolvePresetTargets("custom", accounts, nil, ComposeRect{W: 800, H: 600}, FrameInsets{}); err == nil {
		t.Fatal("custom 应返回错误")
	}
}

// TestSolvePresetTargetsEmptyAccounts 没有账号时不求解、返回空表。
func TestSolvePresetTargetsEmptyAccounts(t *testing.T) {
	targets, err := SolvePresetTargets("auto", nil, nil, ComposeRect{W: 800, H: 600}, FrameInsets{})
	if err != nil {
		t.Fatalf("空账号不应报错: %v", err)
	}
	if len(targets) != 0 {
		t.Fatalf("空账号应返回空表：%d", len(targets))
	}
}
