package win

// Compose 布局求解器测试：对齐 web/src/layout/composeLayout.ts 的行为契约。
// 覆盖 15 套内置模板 × 多种账号数，断言不重叠、不越界、数量一致、占满率与比例。

import (
	"fmt"
	"math"
	"testing"
)

// composeTestAccounts 造 n 个测试账号
func composeTestAccounts(n int) []ComposeAccount {
	accounts := make([]ComposeAccount, 0, n)
	for i := 0; i < n; i++ {
		accounts = append(accounts, ComposeAccount{AccountKey: fmt.Sprintf("acc-%d", i), Name: fmt.Sprintf("账号%d", i+1)})
	}
	return accounts
}

// checkWindowsInBounds 断言所有窗口外框在 workArea 内且两两不重叠（允许贴边）
func checkWindowsInBounds(t *testing.T, name string, windows []SolvedWindowRect, wa ComposeRect) {
	t.Helper()
	for _, w := range windows {
		if w.OuterX < wa.X || w.OuterY < wa.Y || w.OuterX+w.OuterW > wa.X+wa.W || w.OuterY+w.OuterH > wa.Y+wa.H {
			t.Fatalf("%s：窗口 %s 越界：外框(%d,%d,%d,%d) 工作区(%d,%d,%d,%d)",
				name, w.AccountKey, w.OuterX, w.OuterY, w.OuterW, w.OuterH, wa.X, wa.Y, wa.W, wa.H)
		}
		if w.W <= 0 || w.H <= 0 {
			t.Fatalf("%s：窗口 %s 尺寸非法：%dx%d", name, w.AccountKey, w.W, w.H)
		}
	}
	for i := 0; i < len(windows); i++ {
		for j := i + 1; j < len(windows); j++ {
			a, b := windows[i], windows[j]
			overlap := a.OuterX < b.OuterX+b.OuterW && b.OuterX < a.OuterX+a.OuterW &&
				a.OuterY < b.OuterY+b.OuterH && b.OuterY < a.OuterY+a.OuterH
			if overlap {
				t.Fatalf("%s：窗口 %s 与 %s 外框重叠：(%d,%d,%d,%d) vs (%d,%d,%d,%d)",
					name, a.AccountKey, b.AccountKey,
					a.OuterX, a.OuterY, a.OuterW, a.OuterH, b.OuterX, b.OuterY, b.OuterW, b.OuterH)
			}
			if a.AccountKey == b.AccountKey {
				t.Fatalf("%s：账号 %s 被分配到多个窗口", name, a.AccountKey)
			}
		}
	}
}

// TestComposeBuiltinTemplateDSL 15 套模板都能取到 DSL，未知 id 返回空串
func TestComposeBuiltinTemplateDSL(t *testing.T) {
	if len(builtinTemplateOrder) != 15 {
		t.Fatalf("内置模板应为 15 套，实际 %d", len(builtinTemplateOrder))
	}
	for _, id := range builtinTemplateOrder {
		dsl := BuiltinTemplateDSL(id)
		if dsl == "" {
			t.Fatalf("模板 %s 的 DSL 不应为空", id)
		}
		if _, err := ParseComposeDSL(dsl); err != nil {
			t.Fatalf("模板 %s 的 DSL 解析失败：%v", id, err)
		}
	}
	if BuiltinTemplateDSL("no-such-template") != "" {
		t.Fatal("未知模板 id 应返回空串")
	}
}

// TestComposeParseDSLErrors 解析错误要带精确行号的中文提示
func TestComposeParseDSLErrors(t *testing.T) {
	cases := []struct {
		code string
		want string
	}{
		{"Foo()\n", "未知节点"},
		{"Row() {\n", "缺少闭合"},
		{"}\n", "多余的 }"},
		{"Slot()\nSlot()\n", "只允许一个根节点"},
		{"Row(a=) {\n}\n", "缺少值"},
		{"Row(a) {\n}\n", "缺少 = 号"},
		{"", "内容为空"},
	}
	for _, c := range cases {
		_, err := ParseComposeDSL(c.code)
		if err == nil {
			t.Fatalf("%q 应解析失败", c.code)
		}
		if !contains(err.Error(), c.want) {
			t.Fatalf("%q 的错误 %q 应包含「%s」", c.code, err.Error(), c.want)
		}
		if c.code != "" && !contains(err.Error(), "第 ") {
			// 「内容为空」与前端一致不带行号，其余错误都要带
			t.Fatalf("错误应带行号：%q", err.Error())
		}
	}
	// 注释行不影响行号
	if _, err := ParseComposeDSL("// 说明\n\n# 另一条\nRow() {\n}\n"); err != nil {
		t.Fatalf("带注释的 DSL 应解析成功：%v", err)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestComposeSolveAllTemplates 15 套模板 × [1,2,3,4,6,8,9] 个账号：数量一致、不重叠、不越界
func TestComposeSolveAllTemplates(t *testing.T) {
	wa := ComposeRect{X: 0, Y: 0, W: 1920, H: 1040}
	for _, id := range builtinTemplateOrder {
		for _, n := range []int{1, 2, 3, 4, 6, 8, 9} {
			name := fmt.Sprintf("%s/%d开", id, n)
			windows, err := SolveComposeLayout(SolveComposeOptions{
				TemplateID:  id,
				Accounts:    composeTestAccounts(n),
				PrimaryKeys: []string{"acc-0"},
				WorkArea:    wa,
			})
			if err != nil {
				t.Fatalf("%s 求解失败：%v", name, err)
			}
			if len(windows) != n {
				t.Fatalf("%s：窗口数应為 %d，实际 %d", name, n, len(windows))
			}
			checkWindowsInBounds(t, name, windows, wa)
			// 账号键必须一一对应
			seen := map[string]bool{}
			for _, w := range windows {
				if seen[w.AccountKey] {
					t.Fatalf("%s：账号 %s 重复", name, w.AccountKey)
				}
				seen[w.AccountKey] = true
				if w.SlotLabel == "" {
					t.Fatalf("%s：窗口 %s 缺少槽位标签", name, w.AccountKey)
				}
			}
		}
	}
}

// TestComposeFillCoverage fill + 16:9 主位下，6 开与 8 开应占满工作区（≥98% 面积）
func TestComposeFillCoverage(t *testing.T) {
	wa := ComposeRect{X: 0, Y: 0, W: 1920, H: 1040}
	total := float64(wa.W * wa.H)
	for _, id := range builtinTemplateOrder {
		for _, n := range []int{6, 8} {
			windows, err := SolveComposeLayout(SolveComposeOptions{
				TemplateID:     id,
				Accounts:       composeTestAccounts(n),
				PrimaryKeys:    []string{"acc-0", "acc-1"},
				WorkArea:       wa,
				PrimaryAspect:  "16:9",
				AuxAspect:      "fill",
				FrameInsets:    &FrameInsets{Left: 4, Top: 28, Right: 4, Bottom: 4},
			})
			if err != nil {
				t.Fatalf("%s %d开求解失败：%v", id, n, err)
			}
			if len(windows) != n {
				t.Fatalf("%s %d开：窗口数应為 %d，实际 %d", id, n, n, len(windows))
			}
			checkWindowsInBounds(t, fmt.Sprintf("%s/%d开", id, n), windows, wa)
			area := 0.0
			for _, w := range windows {
				area += float64(w.OuterW * w.OuterH)
			}
			ratio := area / total
			if ratio < 0.98 {
				t.Fatalf("%s %d开：占满率 %.1f%% 低于 98%%", id, n, ratio*100)
			}
		}
	}
}

// TestComposeSquareAux 主位 16:9 + 辅位 1:1：辅窗客户区应为正方形（容差 2px）
func TestComposeSquareAux(t *testing.T) {
	wa := ComposeRect{X: 0, Y: 0, W: 1920, H: 1040}
	for _, id := range []string{"focus-left", "focus-right", "focus-left-2col", "compact-grid"} {
		windows, err := SolveComposeLayout(SolveComposeOptions{
			TemplateID:    id,
			Accounts:      composeTestAccounts(5),
			PrimaryKeys:   []string{"acc-0"},
			WorkArea:      wa,
			PrimaryAspect: "16:9",
			AuxAspect:     "1:1",
		})
		if err != nil {
			t.Fatalf("%s 求解失败：%v", id, err)
		}
		for _, w := range windows {
			if w.IsPrimary {
				continue // 主位按 16:9 分配空间，不要求正方形
			}
			if math.Abs(float64(w.W-w.H)) > 2 {
				t.Fatalf("%s：辅窗 %s 应为正方形，实际 %dx%d", id, w.AccountKey, w.W, w.H)
			}
		}
	}
}

// TestComposeDocksLayout 多容器求解：外框规则、contentRect 预留、不越界
func TestComposeDocksLayout(t *testing.T) {
	accounts := composeTestAccounts(6)
	monitors := []ComposeRect{
		{X: 0, Y: 0, W: 1920, H: 1040},
		{X: 1920, Y: 0, W: 1920, H: 1040},
	}
	docks := []DockContainerConfig{
		{
			ID: "d1", Name: "主屏", Monitor: "primary",
			X: 0, Y: 0, W: 1920, H: 1040,
			TemplateID:  "focus-left",
			PrimaryKeys: []string{"acc-0"},
			AccountKeys: []string{"acc-0", "acc-1", "acc-2", "acc-3"},
		},
		{
			ID: "d2", Name: "副屏", Monitor: "secondary",
			X: 0, Y: 0, W: 0, H: 0, // 宽高缺失 → 按 monitor 填 monitors[1] 完整工作区
			TemplateID:  "compact-grid",
			AccountKeys: []string{"acc-4", "acc-5"},
		},
		{
			ID: "d3", Name: "自定义 DSL", Monitor: "custom",
			X: 100, Y: 100, W: 800, H: 600,
			ComposeDSL: `Row(gap = 4) {
  Slot(primary = true, weight = 2, aspect = "fill")
  Grid(weight = 1, aspect = "fill", slots = "rest")
}`,
			AccountKeys: []string{"acc-1"},
		},
	}
	solved := SolveDocksLayout(docks, accounts, monitors)
	if len(solved) != len(docks) {
		t.Fatalf("容器数应為 %d，实际 %d", len(docks), len(solved))
	}
	// d2：宽高缺失时应取 monitors[1]
	if solved[1].OuterRect != monitors[1] {
		t.Fatalf("副屏容器应填 monitors[1]，实际 %+v", solved[1].OuterRect)
	}
	for _, s := range solved {
		// contentRect 必须扣掉顶栏 34 与内边距 8
		want := ComposeRect{
			X: s.OuterRect.X + 8,
			Y: s.OuterRect.Y + 34 + 8,
			W: s.OuterRect.W - 16,
			H: s.OuterRect.H - 34 - 16,
		}
		if s.ContentRect != want {
			t.Fatalf("容器 %s contentRect 应為 %+v，实际 %+v", s.Dock.ID, want, s.ContentRect)
		}
		// 窗口必须落在 contentRect 内且互不重叠
		for _, w := range s.Windows {
			if w.OuterX < s.ContentRect.X || w.OuterY < s.ContentRect.Y ||
				w.OuterX+w.OuterW > s.ContentRect.X+s.ContentRect.W ||
				w.OuterY+w.OuterH > s.ContentRect.Y+s.ContentRect.H {
				t.Fatalf("容器 %s 窗口 %s 越出 contentRect：(%d,%d,%d,%d) vs (%d,%d,%d,%d)",
					s.Dock.ID, w.AccountKey, w.OuterX, w.OuterY, w.OuterW, w.OuterH,
					s.ContentRect.X, s.ContentRect.Y, s.ContentRect.W, s.ContentRect.H)
			}
		}
		checkWindowsInBounds(t, fmt.Sprintf("dock-%s", s.Dock.ID), s.Windows, s.ContentRect)
	}
	// 账号分配核对：d1 四个、d2 两个、d3 一个（acc-1 重复分给 d1 与 d3 允许，容器之间独立）
	if len(solved[0].Windows) != 4 || len(solved[1].Windows) != 2 || len(solved[2].Windows) != 1 {
		t.Fatalf("各容器窗口数应为 4/2/1，实际 %d/%d/%d",
			len(solved[0].Windows), len(solved[1].Windows), len(solved[2].Windows))
	}
}

// TestSolveDocksLayoutMissingMonitorFallback 副屏拔掉后，保存于副屏坐标的容器应自动回落到主屏工作区内。
func TestSolveDocksLayoutMissingMonitorFallback(t *testing.T) {
	onlyPrimary := []ComposeRect{{X: 0, Y: 0, W: 1920, H: 1040}}
	docks := []DockContainerConfig{
		{
			ID:          "d-unplugged",
			Name:        "副屏容器",
			Monitor:     "secondary",
			X:           2560,
			Y:           0,
			W:           1280,
			H:           800,
			TemplateID:  "compact-grid",
			AccountKeys: []string{"acc-1", "acc-2"},
		},
		{
			ID:          "d-oversize",
			Name:        "超宽容器",
			Monitor:     "primary",
			X:           1600,
			Y:           800,
			W:           960,
			H:           600,
			TemplateID:  "compact-grid",
			AccountKeys: []string{"acc-3"},
		},
	}
	solved := SolveDocksLayout(docks, composeTestAccounts(3), onlyPrimary)
	if len(solved) != 2 {
		t.Fatalf("应返回 2 个容器，实际 %d", len(solved))
	}
	for _, s := range solved {
		if s.OuterRect.X < 0 || s.OuterRect.Y < 0 ||
			s.OuterRect.X+s.OuterRect.W > 1920 || s.OuterRect.Y+s.OuterRect.H > 1040 {
			t.Fatalf("容器 %s 未回落/夹紧到主屏工作区：%+v", s.Dock.ID, s.OuterRect)
		}
	}
}

// TestComposeFallback DSL 与 TemplateID 均为空、或解析失败时回退 compact-grid 且正常返回
func TestComposeFallback(t *testing.T) {
	wa := ComposeRect{X: 0, Y: 0, W: 1920, H: 1040}
	// 两者都空
	windows, err := SolveComposeLayout(SolveComposeOptions{Accounts: composeTestAccounts(4), WorkArea: wa})
	if err == nil || !contains(err.Error(), "compact-grid") {
		t.Fatalf("空 DSL 应回退 compact-grid 并带说明，实际 err=%v", err)
	}
	if len(windows) != 4 {
		t.Fatalf("回退后仍应正常求解 4 个窗口，实际 %d", len(windows))
	}
	// 解析失败
	windows, err = SolveComposeLayout(SolveComposeOptions{
		DSL:      "Row() {",
		Accounts: composeTestAccounts(2),
		WorkArea: wa,
	})
	if err == nil || !contains(err.Error(), "解析失败") {
		t.Fatalf("解析失败应回退并带说明，实际 err=%v", err)
	}
	if len(windows) != 2 {
		t.Fatalf("回退后仍应正常求解 2 个窗口，实际 %d", len(windows))
	}
	checkWindowsInBounds(t, "fallback", windows, wa)
}

// TestComposeShareAllocation 多 Grid 的 share 最大余数法：6 个剩余账号在 share 3:2 的两个 Grid 间分 4:2
func TestComposeShareAllocation(t *testing.T) {
	wa := ComposeRect{X: 0, Y: 0, W: 1920, H: 1040}
	// l-top-right：7 个账号 = 1 主位 + 6 剩余，按 share 3:2 分给两个 Grid → 4 + 2
	windows, err := SolveComposeLayout(SolveComposeOptions{
		TemplateID: "l-top-right",
		Accounts:   composeTestAccounts(7),
		WorkArea:   wa,
	})
	if err != nil {
		t.Fatalf("求解失败：%v", err)
	}
	if len(windows) != 7 {
		t.Fatalf("应有 7 个窗口，实际 %d", len(windows))
	}
	// 顶排 Grid（4 个窗口）应在同一行：前 4 个 label 对应窗口 y 相同
	rowY := map[int]int{}
	for _, w := range windows {
		rowY[w.OuterY]++
	}
	foundRow4 := false
	for _, cnt := range rowY {
		if cnt == 4 {
			foundRow4 = true
		}
	}
	if !foundRow4 {
		t.Fatalf("share=3 的 Grid 应分到 4 个同排窗口，实际行分布 %v", rowY)
	}
	// 账号数少于 Grid 数：share 高的优先各分 1 个
	windows2, err := SolveComposeLayout(SolveComposeOptions{
		TemplateID: "center-flank",
		Accounts:   composeTestAccounts(3),
		WorkArea:   wa,
	})
	if err != nil {
		t.Fatalf("求解失败：%v", err)
	}
	if len(windows2) != 3 {
		t.Fatalf("3 账号应有 3 个窗口，实际 %d", len(windows2))
	}
}

// TestComposeAutoSwapPrimaryMark 主位标记：primaryKeys 命中的账号 isPrimary 为真
func TestComposeAutoSwapPrimaryMark(t *testing.T) {
	wa := ComposeRect{X: 0, Y: 0, W: 1920, H: 1040}
	windows, err := SolveComposeLayout(SolveComposeOptions{
		TemplateID:  "dual-focus",
		Accounts:    composeTestAccounts(6),
		PrimaryKeys: []string{"acc-1", "acc-3"}, // 乱序主键也应绑定到前两个主位 Slot
		WorkArea:    wa,
	})
	if err != nil {
		t.Fatalf("求解失败：%v", err)
	}
	primaryCount := 0
	for _, w := range windows {
		if w.IsPrimary {
			primaryCount++
			if w.AccountKey != "acc-1" && w.AccountKey != "acc-3" {
				t.Fatalf("主位应为 acc-1/acc-3，实际 %s", w.AccountKey)
			}
		}
	}
	if primaryCount != 2 {
		t.Fatalf("双主模板应有 2 个主位，实际 %d", primaryCount)
	}
}

// TestComposeFrameInsetsZero 显式传 &FrameInsets{} 时客户区 = 外框（四边全 0）
func TestComposeFrameInsetsZero(t *testing.T) {
	wa := ComposeRect{X: 0, Y: 0, W: 1000, H: 800}
	windows, err := SolveComposeLayout(SolveComposeOptions{
		TemplateID:  "compact-grid",
		Accounts:    composeTestAccounts(4),
		WorkArea:    wa,
		FrameInsets: &FrameInsets{},
	})
	if err != nil {
		t.Fatalf("求解失败：%v", err)
	}
	for _, w := range windows {
		if w.X != w.OuterX || w.Y != w.OuterY || w.W != w.OuterW || w.H != w.OuterH {
			t.Fatalf("零外框时客户区应等于外框，实际 客户(%d,%d,%d,%d) 外框(%d,%d,%d,%d)",
				w.X, w.Y, w.W, w.H, w.OuterX, w.OuterY, w.OuterW, w.OuterH)
		}
	}
	// 不传时用默认 {4,28,4,4}
	windows2, _ := SolveComposeLayout(SolveComposeOptions{
		TemplateID: "compact-grid",
		Accounts:   composeTestAccounts(1),
		WorkArea:   wa,
	})
	if len(windows2) != 1 || windows2[0].X != windows2[0].OuterX+4 || windows2[0].Y != windows2[0].OuterY+28 {
		t.Fatalf("默认外框应为 {4,28,4,4}，实际 %+v", windows2[0])
	}
}
