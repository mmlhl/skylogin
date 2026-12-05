// 独立小窗按预设求解的接入测试 + 容器预设接口测试。
//
// 覆盖 G2 规格第 4 / 5 / 6 节：
//   - groupFreeLayoutFor：内置预设（auto / 空 / top）不再产出 Compose 的回退说明，
//     矩形条数 = 成员数；custom 维持旧的 Compose 求解行为；
//   - SetWebDockPreset：记录的 Preset / LayoutJSON 变化 + 写回启动组（临时数据目录）；
//     非法值 / custom 报错。
package app

import (
	"testing"

	"skylogin/internal/win"
)

// presetTestPlan 三个成员的启动计划（k1 主位、k2/k3 辅位）。
func presetTestPlan() (groupLaunchPlan, []Account) {
	started := []Account{
		{RowKey: "k1", PlayerID: "k1", Name: "大号"},
		{RowKey: "k2", PlayerID: "k2", Name: "小号A"},
		{RowKey: "k3", PlayerID: "k3", Name: "小号B"},
	}
	return groupLaunchPlan{picked: started}, started
}

// presetTestLayout 固定工作区，避免依赖本机屏幕。
func presetTestLayout() win.LayoutPlan {
	return win.LayoutPlan{WorkArea: win.TargetRect{X: 100, Y: 60, W: 2560, H: 1360}}
}

// 内置预设（auto）的独立小窗：message 为空（不再有 Compose 的回退说明），
// 矩形条数 = 成员数，主位按默认第一个。
func TestGroupFreeLayoutForPresetAuto(t *testing.T) {
	setupStore(t, nil)
	plan, started := presetTestPlan()
	g := LaunchGroup{ID: "gp1", Name: "预设组", WindowMode: "free", ContainerMode: "independent", Preset: "auto"}

	free := groupFreeLayoutFor(g, plan, started, presetTestLayout())

	if free.message != "" {
		t.Fatalf("内置预设不应产出求解说明（Compose 回退文案必须消失）：%q", free.message)
	}
	if len(free.rects) != len(started) {
		t.Fatalf("矩形条数应等于成员数：%d != %d", len(free.rects), len(started))
	}
	if !free.primary["k1"] || free.primary["k2"] || free.primary["k3"] {
		t.Fatalf("没配主位时第一个成员应是主位：%v", free.primary)
	}
	for _, a := range started {
		r, ok := free.rects[accountKey(a)]
		if !ok {
			t.Fatalf("成员 %s 没有矩形", accountKey(a))
		}
		if r.W <= 0 || r.H <= 0 {
			t.Fatalf("成员 %s 的矩形尺寸非法：%+v", accountKey(a), r)
		}
		if r.X < 100 || r.Y < 60 || r.X+r.W > 100+2560 || r.Y+r.H > 60+1360 {
			t.Fatalf("成员 %s 的矩形应落在工作区里：%+v", accountKey(a), r)
		}
	}
}

// Preset 为空字符串也当内置预设（normalizePresetID 归成 auto），与 auto 同一套几何。
func TestGroupFreeLayoutForPresetEmptyIsAuto(t *testing.T) {
	setupStore(t, nil)
	plan, started := presetTestPlan()
	auto := groupFreeLayoutFor(LaunchGroup{ID: "gp2", WindowMode: "free", Preset: "auto"}, plan, started, presetTestLayout())
	empty := groupFreeLayoutFor(LaunchGroup{ID: "gp2", WindowMode: "free", Preset: ""}, plan, started, presetTestLayout())

	if empty.message != "" || auto.message != "" {
		t.Fatalf("空 preset 应按 auto 求解，不应有说明：auto=%q empty=%q", auto.message, empty.message)
	}
	for key, r := range auto.rects {
		if empty.rects[key] != r {
			t.Fatalf("空 preset 与 auto 的矩形应逐位一致：%s %+v != %+v", key, empty.rects[key], r)
		}
	}
}

// custom 维持旧行为：走 Compose 求解，空模板带回回退说明。
func TestGroupFreeLayoutForPresetCustomKeepsCompose(t *testing.T) {
	setupStore(t, nil)
	plan, started := presetTestPlan()
	g := LaunchGroup{ID: "gp3", WindowMode: "free", Preset: "custom"}

	free := groupFreeLayoutFor(g, plan, started, presetTestLayout())

	if free.message == "" {
		t.Fatal("custom + 空模板应保留 Compose 的回退说明（旧行为）")
	}
	if len(free.rects) != len(started) {
		t.Fatalf("custom 也应摆出全部成员：%d != %d", len(free.rects), len(started))
	}
}

// 预设求解失败（成员数 0 之外的正经错误很难构造，这里直接验证
// custom 模板 / DSL 存在时仍走 Compose：预设分支只看 preset 字段）。
func TestGroupFreeLayoutForPresetCustomWithTemplate(t *testing.T) {
	setupStore(t, nil)
	plan, started := presetTestPlan()
	g := LaunchGroup{ID: "gp4", WindowMode: "free", Preset: "custom", TemplateID: "compact-grid"}

	free := groupFreeLayoutFor(g, plan, started, presetTestLayout())

	if free.message != "" {
		t.Fatalf("custom + 合法模板不应有说明：%q", free.message)
	}
	if len(free.rects) != len(started) {
		t.Fatalf("custom + 模板也应摆出全部成员：%d != %d", len(free.rects), len(started))
	}
}

// SetWebDockPreset：记录的 Preset 换掉、LayoutJSON 清掉，并写回启动组。
func TestSetWebDockPresetUpdatesRecordAndGroup(t *testing.T) {
	hubTestEnv(t)
	if err := saveGroups([]LaunchGroup{{
		ID: "g42", Name: "预设回写组", WindowMode: "free", ContainerMode: "dock",
		Docks: []win.DockContainerConfig{{
			ID: "dock-1", Name: "左容器", Preset: "top",
			LayoutJSON:  `{"centerSlots":[{"pid":101}]}`,
			AccountKeys: []string{"k1", "k2"},
		}},
	}}); err != nil {
		t.Fatal(err)
	}
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")

	if err := SetWebDockPreset("dock-1", "grid"); err != nil {
		t.Fatalf("切预设失败: %v", err)
	}
	st, ok := GetWebDockState("dock-1")
	if !ok {
		t.Fatal("dock-1 应存在")
	}
	if st.Preset != "grid" {
		t.Fatalf("记录的 Preset 应为 grid：%q", st.Preset)
	}
	if st.LayoutJSON != "" {
		t.Fatalf("记住的排列应被清掉：%q", st.LayoutJSON)
	}
	list, err := loadGroups()
	if err != nil {
		t.Fatal(err)
	}
	if list[0].Docks[0].Preset != "grid" {
		t.Fatalf("启动组里的 Preset 应写回为 grid：%q", list[0].Docks[0].Preset)
	}
	if list[0].Docks[0].LayoutJSON != "" {
		t.Fatalf("启动组里的 LayoutJSON 应清空：%q", list[0].Docks[0].LayoutJSON)
	}
}

// SetWebDockPreset：custom 不允许从这里设；非法值报错；容器不存在报错。
func TestSetWebDockPresetRejectsInvalid(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")

	for _, p := range []string{"custom", "bogus", ""} {
		if err := SetWebDockPreset("dock-1", p); err == nil {
			t.Fatalf("preset %q 应报错（custom 由页面手动调整产生，这里不许设）", p)
		}
	}
	if err := SetWebDockPreset("不存在的容器", "auto"); err == nil {
		t.Fatal("容器不存在应报错")
	}
	// 报错的调用不得动记录
	st, _ := GetWebDockState("dock-1")
	if st.Preset == "custom" || st.Preset == "bogus" {
		t.Fatalf("失败调用不应改记录：%q", st.Preset)
	}
}

// 容器不属于任何启动组（GroupID 为空）：只改记录，不写回。
func TestSetWebDockPresetWithoutGroupOnlyUpdatesRecord(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "")

	if err := SetWebDockPreset("dock-1", "right"); err != nil {
		t.Fatalf("切预设失败: %v", err)
	}
	st, _ := GetWebDockState("dock-1")
	if st.Preset != "right" || st.LayoutJSON != "" {
		t.Fatalf("记录应更新：preset=%q layout=%q", st.Preset, st.LayoutJSON)
	}
}

// SetWebDockAutoSwap：记录改了，启动组里组级开关和该容器自己的开关一起写回；
// 容器不属于启动组时只改记录；容器不存在报错。
func TestSetWebDockAutoSwapWritesBack(t *testing.T) {
	hubTestEnv(t)
	if err := saveGroups([]LaunchGroup{{
		ID: "g42", Name: "自动切主位组", WindowMode: "free", ContainerMode: "dock",
		AutoSwapFocus: true,
		Docks: []win.DockContainerConfig{{
			ID: "dock-1", Name: "容器", AutoSwapFocus: true, AccountKeys: []string{"k1", "k2"},
		}},
	}}); err != nil {
		t.Fatal(err)
	}
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")

	if err := SetWebDockAutoSwap("dock-1", false); err != nil {
		t.Fatalf("关自动切主位失败: %v", err)
	}
	st, ok := GetWebDockState("dock-1")
	if !ok || st.AutoSwap {
		t.Fatalf("记录的 AutoSwap 应为关：ok=%v autoSwap=%v", ok, st.AutoSwap)
	}
	list, err := loadGroups()
	if err != nil {
		t.Fatal(err)
	}
	if list[0].AutoSwapFocus || list[0].Docks[0].AutoSwapFocus {
		t.Fatalf("启动组里的两处开关都应写回为关：组=%v 容器=%v", list[0].AutoSwapFocus, list[0].Docks[0].AutoSwapFocus)
	}

	if err := SetWebDockAutoSwap("dock-1", true); err != nil {
		t.Fatalf("开自动切主位失败: %v", err)
	}
	list, err = loadGroups()
	if err != nil {
		t.Fatal(err)
	}
	if !list[0].AutoSwapFocus || !list[0].Docks[0].AutoSwapFocus {
		t.Fatal("启动组里的两处开关都应写回为开")
	}
	if err := SetWebDockAutoSwap("不存在的容器", true); err == nil {
		t.Fatal("容器不存在应报错")
	}
}

// 容器不属于启动组（GroupID 为空）：只改记录，写回不应报错也不该崩。
func TestSetWebDockAutoSwapWithoutGroup(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), false, "")
	if err := SetWebDockAutoSwap("dock-1", true); err != nil {
		t.Fatalf("只改记录不应报错: %v", err)
	}
	st, _ := GetWebDockState("dock-1")
	if !st.AutoSwap {
		t.Fatal("记录的 AutoSwap 应为开")
	}
}
