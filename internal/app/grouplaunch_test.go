package app

// 启动组的"这次启动什么"是纯计算，单独测。
//
// 这块最容易出错的不是启动本身，而是**决定**：
// 哪些槽这次要拉起、位置还能不能用、有多少槽已经失效。
// 一旦这里算错，用户看到的是"少开一个号"或"窗口跑到屏幕外"，很难查。

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"skylogin/internal/device"
	"skylogin/internal/web"
	"skylogin/internal/win"
)

func accMap(list ...Account) map[string]Account {
	m := make(map[string]Account, len(list))
	for _, a := range list {
		m[accountKey(a)] = a
	}
	return m
}

func TestPlanGroupLaunchUsesRectsWhenScreenMatches(t *testing.T) {
	byKey := accMap(
		Account{PlayerID: "a", Name: "A"},
		Account{PlayerID: "b", Name: "B"},
	)
	g := LaunchGroup{
		ScreenW: 1920,
		ScreenH: 1080,
		Slots: []GroupSlot{
			{AccountKey: "a", HasRect: true, X: 0, Y: 0, W: 960, H: 540},
			{AccountKey: "b", HasRect: true, X: 960, Y: 540, W: 960, H: 540},
		},
	}
	p := planGroupLaunch(g, byKey, 1920, 1080)
	if len(p.picked) != 2 || !p.useRects || len(p.rects) != 2 {
		t.Fatalf("两槽齐全且屏幕一致时应按位置摆：%+v", p)
	}
	if p.rects[1].X != 960 || p.rects[1].H != 540 {
		t.Fatalf("矩形要和槽位一一对应：%+v", p.rects)
	}
}

func TestPlanGroupLaunchFallsBackWhenScreenChanged(t *testing.T) {
	byKey := accMap(Account{PlayerID: "a"})
	g := LaunchGroup{
		ScreenW: 1920,
		ScreenH: 1080,
		Slots:   []GroupSlot{{AccountKey: "a", HasRect: true, X: 10, Y: 10, W: 800, H: 600}},
	}
	// 换了显示器：坐标作废，必须退化成网格（不然窗口可能整块在屏幕外）
	p := planGroupLaunch(g, byKey, 2560, 1440)
	if p.useRects || p.rects != nil {
		t.Fatalf("屏幕不一致时不该用记录的位置：%+v", p)
	}
	if len(p.picked) != 1 {
		t.Fatal("账号还是照样要启动")
	}
}

func TestPlanGroupLaunchNeedsEverySlotHaveRect(t *testing.T) {
	byKey := accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"})
	g := LaunchGroup{
		ScreenW: 1920, ScreenH: 1080,
		Slots: []GroupSlot{
			{AccountKey: "a", HasRect: true, W: 960, H: 540},
			{AccountKey: "b"}, // 没记过位置
		},
	}
	if p := planGroupLaunch(g, byKey, 1920, 1080); p.useRects {
		t.Fatal("只要有一个槽没位置，就整组按排列方式算（否则两个窗口会叠一起）")
	}
	// 宽高为 0 也算"没记过"
	g.Slots[1] = GroupSlot{AccountKey: "b", HasRect: true, W: 0, H: 540}
	if p := planGroupLaunch(g, byKey, 1920, 1080); p.useRects {
		t.Fatal("宽为 0 的位置不能用")
	}
}

func TestPlanGroupLaunchSkipsDisabledAndMissing(t *testing.T) {
	byKey := accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"})
	g := LaunchGroup{
		ScreenW: 1920, ScreenH: 1080,
		Slots: []GroupSlot{
			{AccountKey: "a", HasRect: true, W: 960, H: 540},
			{AccountKey: "b", Disabled: true},    // 这轮禁用
			{AccountKey: "已删除的键", HasRect: true}, // 账号已不存在
		},
	}
	p := planGroupLaunch(g, byKey, 1920, 1080)
	if len(p.picked) != 1 || p.picked[0].PlayerID != "a" {
		t.Fatalf("只应启动 a：%+v", p.picked)
	}
	if p.disabled != 1 || p.missing != 1 {
		t.Fatalf("要分别记账（界面要提示）：disabled=%d missing=%d", p.disabled, p.missing)
	}
	// 位置判断只看"要启动的槽"：b 禁用、第三个已删，都不该把位置打成失效
	if !p.useRects || len(p.rects) != 1 {
		t.Fatalf("被禁用/已删除的槽不该影响位置可用性：%+v", p)
	}
}

func TestPlanGroupLaunchAllDisabled(t *testing.T) {
	byKey := accMap(Account{PlayerID: "a"})
	g := LaunchGroup{Slots: []GroupSlot{{AccountKey: "a", Disabled: true}}}
	if p := planGroupLaunch(g, byKey, 1920, 1080); len(p.picked) != 0 {
		t.Fatal("全禁用时不该有可启动的账号（调用方会报错，不该静默启动一个空的）")
	}
}

// 独立小窗按预设求解的接入测试 + 容器预设接口测试。
//
// 覆盖 G2 规格第 4 / 5 / 6 节：
//   - groupFreeLayoutFor：内置预设（auto / 空 / top）不再产出 Compose 的回退说明，
//     矩形条数 = 成员数；custom 维持旧的 Compose 求解行为；
//   - SetWebDockPreset：记录的 Preset / LayoutJSON 变化 + 写回启动组（临时数据目录）；
//     非法值 / custom 报错。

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

func TestGroupSettingsResolveEachFieldWithoutChangingAccount(t *testing.T) {
	a := Account{PlayerID: "a", QualityMode: "Default", QualityFps: 30, DisplayMode: "windowed"}
	g := LaunchGroup{Layout: "fullscreen", DefMode: "HighQuality", DefFps: 60, DefDisp: "fullscreen", Slots: []GroupSlot{{AccountKey: "a", Mode: "LowPower", Display: "windowed"}}}
	p := planGroupLaunch(g, accMap(a), 1920, 1080)
	got := p.picked[0]
	if got.QualityMode != "LowPower" || got.QualityFps != 60 || got.DisplayMode != "windowed" {
		t.Fatalf("成员和组应逐字段覆盖：%+v", got)
	}
	if a.QualityMode != "Default" || a.QualityFps != 30 || a.DisplayMode != "windowed" {
		t.Fatal("不得修改账号本身")
	}
	g.DefMode, g.DefFps, g.DefDisp, g.Slots[0].Mode, g.Slots[0].Display = "", 0, "", "", ""
	got = planGroupLaunch(g, accMap(a), 1920, 1080).picked[0]
	if got.QualityMode != "Default" || got.QualityFps != 30 || got.DisplayMode != "fullscreen" {
		t.Fatalf("画质帧率跟随账号，全屏布局应作为组级显示默认：%+v", got)
	}
	g.DefDisp = "windowed"
	if got := planGroupLaunch(g, accMap(a), 1920, 1080).picked[0]; got.DisplayMode != "windowed" {
		t.Fatal("独立组显示默认应覆盖旧全屏布局")
	}
	g.Layout, g.DefDisp = "tile", ""
	if got := planGroupLaunch(g, accMap(a), 1920, 1080).picked[0]; got.DisplayMode != "windowed" {
		t.Fatal("未设组显示的窗口布局应跟随账号")
	}
}

func TestGroupFullscreenDoesNotInvalidateWindowRects(t *testing.T) {
	g := LaunchGroup{Layout: "tile", ScreenW: 1920, ScreenH: 1080, Slots: []GroupSlot{
		{AccountKey: "a", HasRect: true, X: 20, Y: 30, W: 800, H: 600},
		{AccountKey: "b", Display: "fullscreen"},
	}}
	p := planGroupLaunch(g, accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"}), 1920, 1080)
	if !p.useRects {
		t.Fatalf("全屏成员无位置不应拖累窗口成员：%+v", p)
	}
	cells, rects := groupWindowCells(p, p.picked, map[string]win.ClientCell{"a": {PID: 1}, "b": {PID: 2}})
	if len(cells) != 1 || cells[0].PID != 1 || rects[0].X != 20 {
		t.Fatalf("全屏不能被切回窗口排列：%+v %+v", cells, rects)
	}
}

func TestGroupRectsRemainBoundToAccountAfterFailure(t *testing.T) {
	g := LaunchGroup{ScreenW: 1920, ScreenH: 1080, Slots: []GroupSlot{
		{AccountKey: "a", HasRect: true, W: 800, H: 600, X: 10}, {AccountKey: "b", HasRect: true, W: 800, H: 600, X: 900},
	}}
	p := planGroupLaunch(g, accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"}), 1920, 1080)
	cells, rects := groupWindowCells(p, p.picked[1:], map[string]win.ClientCell{"b": {PID: 2}})
	if len(cells) != 1 || cells[0].PID != 2 || rects[0].X != 900 {
		t.Fatalf("失败后不能把 b 摆进 a 的位置：%+v %+v", cells, rects)
	}
}

func TestGroupLayoutFallbackAndCapacity(t *testing.T) {
	g := LaunchGroup{Layout: "cascade", Cols: 1, Rows: 1, ScreenW: 1920, ScreenH: 1080, Slots: []GroupSlot{{AccountKey: "a", HasRect: true, W: 800, H: 600}, {AccountKey: "b", HasRect: true, W: 800, H: 600}}}
	p := planGroupLaunch(g, accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"}), 2560, 1440)
	if groupArrangeMode(g, p) != "cascade:cols" || !strings.Contains(p.rectReason, "屏幕") {
		t.Fatalf("失效坐标应回到标题布局并保留失效原因：%+v", p)
	}
	if err := validateGroupPlan(g, p); err != nil {
		t.Fatal("旧网格容量不应阻止可执行的后端规划")
	}
	g.Slots[0].HasRect, g.Slots[1].HasRect = false, false
	p = planGroupLaunch(g, accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"}), 2560, 1440)
	if groupArrangeMode(g, p) != "cascade:cols" || p.rectReason != "" {
		t.Fatal("自动堆叠不应误报屏幕改变")
	}
	if err := validateGroupPlan(g, p); err != nil {
		t.Fatal(err)
	}
}

func TestGroupBatchSingleAndMultiplePreserveOverrides(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var picked []Account
			for i := 0; i < count; i++ {
				picked = append(picked, Account{PlayerID: fmt.Sprint(i), QualityMode: "Presentation", QualityFps: 120, DisplayMode: "fullscreen"})
			}
			var mu sync.Mutex
			prepared, launched := 0, 0
			ops := groupBatchOps{
				precheck: func(list []Account) ([]Account, []string, []string, int) {
					var refreshed []Account
					var tickets, channels []string
					for _, a := range list {
						a.QualityMode = "Default"
						a.QualityFps = 30
						a.DisplayMode = "windowed"
						a.MpayToken = "新凭证"
						refreshed = append(refreshed, a)
						tickets = append(tickets, "预签票")
						channels = append(channels, "netease")
					}
					return refreshed, tickets, channels, 0
				},
				before: func() error { return nil },
				prepare: func(a Account) (string, error) {
					if a.QualityMode != "Presentation" || a.QualityFps != 120 || a.DisplayMode != "fullscreen" || a.MpayToken != "新凭证" {
						t.Errorf("刷新后丢失本次设置或新凭证：%+v", a)
					}
					prepared++
					return "镜像" + a.PlayerID, nil
				},
				start: func(a Account, path, tk, ch string, order int64) error {
					mu.Lock()
					defer mu.Unlock()
					if prepared != count {
						t.Error("所有镜像准备完之前不能启动任何客户端")
					}
					if path != "镜像"+a.PlayerID || tk != "预签票" || ch != "netease" || order < 0 || order >= int64(count) {
						t.Errorf("启动参数未透传：%+v %s %s %s %d", a, path, tk, ch, order)
					}
					if a.QualityFps != 120 || a.DisplayMode != "fullscreen" {
						t.Error("启动设置丢失")
					}
					launched++
					return nil
				},
			}
			got, err := executeGroupBatch(groupLaunchPlan{picked: picked}, ops)
			if err != nil || len(got) != count || launched != count {
				t.Fatalf("单多成员应走同一批次：%+v %v", got, err)
			}
		})
	}
}

func TestGroupBatchPrecheckFailureDoesNotStopClients(t *testing.T) {
	before := false
	ops := groupBatchOps{precheck: func([]Account) ([]Account, []string, []string, int) { return nil, nil, nil, 1 }, before: func() error { before = true; return nil }}
	_, err := executeGroupBatch(groupLaunchPlan{picked: []Account{{PlayerID: "a", Name: "星野"}}}, ops)
	if before || err == nil || !strings.Contains(err.Error(), "星野") || !strings.Contains(err.Error(), "网络") {
		t.Fatalf("校验失败应先报具体账号、保留已有客户端：%v before=%v", err, before)
	}
}

func TestGroupBatchReportsPartialFailure(t *testing.T) {
	list := []Account{{PlayerID: "a", Name: "甲"}, {PlayerID: "b", Name: "乙"}}
	ops := groupBatchOps{
		precheck: func([]Account) ([]Account, []string, []string, int) {
			return list, []string{"t1", "t2"}, []string{"c", "c"}, 0
		},
		before: func() error { return nil }, prepare: func(a Account) (string, error) { return a.PlayerID, nil },
		start: func(a Account, _, _, _ string, _ int64) error {
			if a.PlayerID == "a" {
				return fmt.Errorf("模拟权限失败")
			}
			return nil
		},
	}
	got, err := executeGroupBatch(groupLaunchPlan{picked: list}, ops)
	if len(got) != 1 || got[0].PlayerID != "b" || err == nil || !strings.Contains(err.Error(), "甲：模拟权限失败") || !strings.Contains(err.Error(), "1/2") {
		t.Fatalf("部分启动失败应保留成功名单并说明详情：%+v %v", got, err)
	}
}

func TestStopGroupClientsWaitsForOriginalPID(t *testing.T) {
	checks := 0
	var sleeps []time.Duration
	stopped := false
	err := stopGroupClients(map[string]uint32{"a": 42}, func(id string) error { stopped = id == "a"; return nil }, func(pid uint32) bool {
		if pid != 42 {
			t.Fatal("等待错了进程")
		}
		checks++
		return checks < 3
	}, func(d time.Duration) { sleeps = append(sleeps, d) })
	if err != nil || !stopped || checks != 3 || !reflect.DeepEqual(sleeps, []time.Duration{250 * time.Millisecond, 250 * time.Millisecond, 1200 * time.Millisecond}) {
		t.Fatalf("必须等原进程消失再留收尾时间：%v checks=%d sleeps=%v", err, checks, sleeps)
	}
}

func TestStopGroupClientsTimeoutDoesNotProceed(t *testing.T) {
	sleeps := 0
	err := stopGroupClients(map[string]uint32{"a": 42}, func(string) error { return fmt.Errorf("模拟停止失败") }, func(uint32) bool { return true }, func(time.Duration) { sleeps++ })
	if err == nil || sleeps != 60 {
		t.Fatalf("停止失败不能继续启动：%v sleeps=%d", err, sleeps)
	}
}

// 模拟真实刷新边界的整行落盘，防止仅检查值拷贝而漏掉刷新时保存组临时设置。
func TestGroupPrecheckRefreshCannotPersistGroupOverrides(t *testing.T) {
	original := Account{PlayerID: "a", Channel: "huawei", QualityMode: "Default", QualityFps: 30, DisplayMode: "windowed"}
	setupStore(t, []Account{original})
	oldRefresh, oldMintOther := refreshFn, precheckMintOtherFn
	defer func() {
		refreshFn = oldRefresh
		precheckMintOtherFn = oldMintOther
	}()
	precheckMintOtherFn = func(a Account, dev *device.ClientProfile) (string, string, error) {
		return "MOCK-HW-TICKET", "huawei", nil
	}
	called := false
	refreshFn = func(a Account) (Account, error) {
		called = true
		if a.QualityMode != "Default" || a.QualityFps != 30 || a.DisplayMode != "windowed" {
			t.Fatalf("预检拿到了组临时覆盖：%+v", a)
		}
		a.AccessToken = "模拟刷新后的凭证"
		return a, saveAccount(a)
	}
	g := LaunchGroup{DefMode: "Presentation", DefFps: 120, DefDisp: "fullscreen", Slots: []GroupSlot{{AccountKey: "a"}}}
	byKey := accMap(original)
	plan := planGroupLaunch(g, byKey, 1920, 1080)
	prepared := false
	_, err := executeGroupBatch(plan, groupBatchOps{
		precheck: func(a []Account) ([]Account, []string, []string, int) { return precheckGroupAccounts(a, byKey, nil) },
		before:   func() error { return nil },
		prepare: func(a Account) (string, error) {
			prepared = true
			if a.QualityMode != "Presentation" || a.QualityFps != 120 || a.DisplayMode != "fullscreen" || a.AccessToken != "模拟刷新后的凭证" {
				t.Fatalf("镜像仍应收到组设置和新凭证：%+v", a)
			}
			return "测试镜像", nil
		},
		start: func(Account, string, string, string, int64) error { return nil },
	})
	if err != nil || !called || !prepared {
		t.Fatalf("未走通安全预检和镜像边界：%v", err)
	}
	stored, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].QualityMode != "Default" || stored[0].QualityFps != 30 || stored[0].DisplayMode != "windowed" || stored[0].AccessToken != "模拟刷新后的凭证" {
		t.Fatalf("账号库应只更新凭证，不保存组覆盖：%+v", stored)
	}
}

func TestGroupWallRequiresCurrentGenerationAndLiveOriginalBatch(t *testing.T) {
	cases := []struct {
		name                string
		noAuto              bool
		generation, current uint64
		pids                []uint32
		alive               map[uint32]bool
		want                bool
	}{
		{name: "当前批次两个存活", generation: 2, current: 2, pids: []uint32{10, 20}, alive: map[uint32]bool{10: true, 20: true}, want: true},
		{name: "旧组回调不能替新组开墙", generation: 1, current: 2, pids: []uint32{10, 20}, alive: map[uint32]bool{10: true, 20: true}},
		{name: "关闭自动开墙", noAuto: true, generation: 2, current: 2, pids: []uint32{10, 20}, alive: map[uint32]bool{10: true, 20: true}},
		{name: "旧进程退出不能用历史快照开墙", generation: 2, current: 2, pids: []uint32{10, 20}, alive: map[uint32]bool{30: true, 40: true}},
		{name: "只剩一个原进程", generation: 2, current: 2, pids: []uint32{10, 20}, alive: map[uint32]bool{10: true, 30: true}},
		{name: "重复PID只算一个", generation: 2, current: 2, pids: []uint32{10, 10, 0}, alive: map[uint32]bool{10: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldAutoOpenGroupWall(tc.noAuto, tc.generation, tc.current, tc.pids, func(pid uint32) bool { return tc.alive[pid] })
			if got != tc.want {
				t.Fatalf("开墙判断=%v，预期%v", got, tc.want)
			}
		})
	}
}

func TestGroupWallRechecksLivenessAfterBlockingArrange(t *testing.T) {
	live := true
	alive := func(uint32) bool { return live }
	batch := []uint32{10, 20}
	if !shouldAutoOpenGroupWall(false, 1, 1, batch, alive) {
		t.Fatal("排列前本批应该可开墙")
	}
	// 模拟排列阻塞期间原客户端全部退出，其他组启动；回调必须重新检查。
	live = false
	if shouldAutoOpenGroupWall(false, 1, 1, batch, alive) {
		t.Fatal("排列前的快照不能代替排列后的存活检查")
	}
	live = true
	if shouldAutoOpenGroupWall(false, 1, 2, batch, alive) {
		t.Fatal("世代变化后即使旧PID仍存活也不能开墙")
	}
}

// TestGroupBatchPreservesSlotAutoEnter 验证 precheck 刷新账号后，槽位/账号的 AutoEnter 覆盖不会丢失。
func TestGroupBatchPreservesSlotAutoEnter(t *testing.T) {
	g := LaunchGroup{
		Slots: []GroupSlot{
			{AccountKey: "a", AutoEnter: boolPtr(false)},
			{AccountKey: "b", AutoEnter: boolPtr(true)},
		},
	}
	byKey := accMap(
		Account{PlayerID: "a", AutoEnter: boolPtr(true)},
		Account{PlayerID: "b", AutoEnter: boolPtr(false)},
	)
	plan := planGroupLaunch(g, byKey, 1920, 1080)
	gotPrepare := map[string]*bool{}
	gotStart := map[string]*bool{}
	var mu sync.Mutex
	_, err := executeGroupBatch(plan, groupBatchOps{
		precheck: func(list []Account) ([]Account, []string, []string, int) {
			// 模拟刷新凭证返回原账号配置（AutoEnter 与组槽位相反）
			out := make([]Account, len(list))
			tickets := make([]string, len(list))
			channels := make([]string, len(list))
			for i, a := range list {
				if a.PlayerID == "a" {
					a.AutoEnter = boolPtr(true)
				} else {
					a.AutoEnter = nil
				}
				out[i] = a
				tickets[i] = "tk"
				channels[i] = "netease"
			}
			return out, tickets, channels, 0
		},
		before: func() error { return nil },
		prepare: func(a Account) (string, error) {
			gotPrepare[a.PlayerID] = a.AutoEnter
			return "mirror-" + a.PlayerID, nil
		},
		start: func(a Account, _, _, _ string, _ int64) error {
			mu.Lock()
			gotStart[a.PlayerID] = a.AutoEnter
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("executeGroupBatch 失败: %v", err)
	}
	if gotPrepare["a"] == nil || *gotPrepare["a"] || gotStart["a"] == nil || *gotStart["a"] {
		t.Fatalf("账号 a 的 AutoEnter=false 覆盖丢失: prepare=%v start=%v", gotPrepare["a"], gotStart["a"])
	}
	if gotPrepare["b"] == nil || !*gotPrepare["b"] || gotStart["b"] == nil || !*gotStart["b"] {
		t.Fatalf("账号 b 的 AutoEnter=true 覆盖丢失: prepare=%v start=%v", gotPrepare["b"], gotStart["b"])
	}
}

// TestGroupNoAutoWallDisablesEnsureWall 验证 NoAutoWall 启动组会抑制自动进入里的兜底开墙，且不影响下一批普通多开。
func TestGroupNoAutoWallDisablesEnsureWall(t *testing.T) {
	t.Cleanup(func() {
		releaseAutoEnterBatch()
		aeNoAutoWall.Store(false)
		resetAutoEnterSettled()
	})

	armAutoEnterBatchWithWall(2, false)
	if !aeNoAutoWall.Load() {
		t.Fatal("禁用自动开墙时 aeNoAutoWall 应该为 true")
	}
	// ensureWallForAutoEnter 必须在 aeNoAutoWall 为 true 时直接跳过，不触发 ToggleWall
	ensureWallForAutoEnter()
	markAutoEnterSettled(7701)

	// 下一批正常多开必须把 aeNoAutoWall 与 settled 记账一起重置
	armAutoEnterBatch(2)
	if aeNoAutoWall.Load() {
		t.Fatal("新一轮 armAutoEnterBatch 必须重置 aeNoAutoWall")
	}
	aeSettledMu.Lock()
	leaked := aeSettled[7701]
	aeSettledMu.Unlock()
	if leaked {
		t.Fatal("新一轮 armAutoEnterBatch 必须重置 aeSettled")
	}
	releaseAutoEnterBatch()
}

// TestGroupBatchDoesNotArmSuspendBatch 验证启动组批量执行不再启用 CREATE_SUSPENDED 挂起冻结。
func TestGroupBatchDoesNotArmSuspendBatch(t *testing.T) {
	list := []Account{{PlayerID: "a", Name: "甲"}, {PlayerID: "b", Name: "乙"}}
	_, err := executeGroupBatch(groupLaunchPlan{picked: list}, groupBatchOps{
		precheck: func([]Account) ([]Account, []string, []string, int) {
			return list, []string{"t1", "t2"}, []string{"netease", "netease"}, 0
		},
		before:  func() error { return nil },
		prepare: func(a Account) (string, error) { return a.PlayerID, nil },
		start: func(Account, string, string, string, int64) error {
			if currentSuspendBatch() != nil {
				return fmt.Errorf("不应该启用 suspendBatch 挂起冻结")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("executeGroupBatch 不应启用 suspendBatch: %v", err)
	}
}

// TestArrangeWhenReadyOpensWallEarlyWithoutWaitingAutoEnter 验证普通多开渐进排列
// 不再等待 waitAllAutoEnterSettled，在首个窗口落位时即通过 sync.Once 提前开墙，
// 且与 autoenter 并发执行；若全程未触发提前开墙，收尾仍执行兜底开墙。
func TestArrangeWhenReadyOpensWallEarlyWithoutWaitingAutoEnter(t *testing.T) {
	oldAlive := arrangeAliveFn
	oldProg := progressiveArrangeProgressFn
	oldWall := arrangeAutoOpenWallFn
	oldWrap := arrangeWrapFramesFn
	oldGen := groupLaunchGeneration.Load()
	t.Cleanup(func() {
		clientsMu.Lock()
		runningByAccount = map[string]uint32{}
		clients = map[uint32]*multiSlot{}
		clientsMu.Unlock()
		arrangeAliveFn = oldAlive
		progressiveArrangeProgressFn = oldProg
		arrangeAutoOpenWallFn = oldWall
		arrangeWrapFramesFn = oldWrap
		groupLaunchGeneration.Store(oldGen)
		releaseAutoEnterBatch()
		resetAutoEnterSettled()
	})

	accs := []Account{
		{PlayerID: "a", Name: "一号"},
		{PlayerID: "b", Name: "二号"},
	}
	setupStore(t, accs)

	clientsMu.Lock()
	runningByAccount = map[string]uint32{"a": 21001, "b": 21002}
	clients = map[uint32]*multiSlot{
		21001: {pid: 21001, acc: &accs[0], seq: 0},
		21002: {pid: 21002, acc: &accs[1], seq: 1},
	}
	clientsMu.Unlock()

	arrangeAliveFn = func(pid uint32) bool { return pid == 21001 || pid == 21002 }
	arrangeWrapFramesFn = func([]uint32) {}

	// 场景 1：首个窗口落位即触发早期开墙（Sync.Once 仅开一次），且完全不等待 autoenter settled
	armAutoEnterBatch(2) // aeSettled 为空，若仍调用 waitAllAutoEnterSettled 会卡死
	var wallCalls atomic.Int32
	wallOpenedCh := make(chan struct{}, 2)
	arrangeAutoOpenWallFn = func() {
		if wallCalls.Add(1) == 1 {
			close(wallOpenedCh)
		}
	}
	secondWindowReady := make(chan struct{})
	arrangeFinished := make(chan struct{})
	progressiveArrangeProgressFn = func(cells []win.ClientCell, mode string, cols, rows, wantW, wantH int, opts win.ProgressiveOptions) int {
		if len(cells) != 2 {
			t.Fatalf("期望 2 个待排客户端，实际 %d", len(cells))
		}
		// 第 1 个窗口先落位：此时第 2 个窗口尚未出现，autoenter 也未完成
		opts.OnPlaced(0, cells[0], 1001, 1)
		// 第 2 个窗口随后落位：应复用 sync.Once，不重复开墙
		<-secondWindowReady
		opts.OnPlaced(1, cells[1], 1002, 2)
		close(arrangeFinished)
		return 2
	}

	gen := groupLaunchGeneration.Add(1)
	_ = gen
	arrangeWhenReady(2, 1, 0, 0, "tile")

	select {
	case <-wallOpenedCh:
	case <-time.After(1 * time.Second):
		t.Fatal("首个窗口落位后应立即提前打开监控墙，不该等待全部窗口或 autoenter 完成")
	}
	close(secondWindowReady)
	select {
	case <-arrangeFinished:
	case <-time.After(1 * time.Second):
		t.Fatal("渐进排列未及时完成")
	}
	time.Sleep(80 * time.Millisecond)
	if got := wallCalls.Load(); got != 1 {
		t.Fatalf("监控墙应通过 sync.Once 仅打开 1 次，实际 %d 次", got)
	}

	// 场景 2：若渐进排列过程中没有窗口触发 OnPlaced（如全部摆动失败返回 0），收尾必须兜底开墙
	wallCalls.Store(0)
	fallbackCh := make(chan struct{}, 1)
	arrangeAutoOpenWallFn = func() {
		wallCalls.Add(1)
		select {
		case fallbackCh <- struct{}{}:
		default:
		}
	}
	progressiveArrangeProgressFn = func([]win.ClientCell, string, int, int, int, int, win.ProgressiveOptions) int {
		return 0
	}
	groupLaunchGeneration.Add(1)
	arrangeWhenReady(2, 1, 0, 0, "tile")
	select {
	case <-fallbackCh:
	case <-time.After(1 * time.Second):
		t.Fatal("无窗口早期落位时，收尾兜底开墙未被触发")
	}
}

// TestArrangeGroupWhenReadyEarlyWallAndNoAutoWall 验证启动组排列同样不等待 autoenter settled，
// 首个窗口落位即提前开墙并尊重 NoAutoWall 与世代隔离，且在未早期落位时兜底开墙。
func TestArrangeGroupWhenReadyEarlyWallAndNoAutoWall(t *testing.T) {
	oldProgress, oldRestore := groupArrangeByRectsProgressFn, groupRestoreZOrderFn
	oldAlive, oldWall, oldWrap := groupAliveFn, groupAutoOpenWallFn, groupWrapFramesFn
	oldGen := groupLaunchGeneration.Load()
	t.Cleanup(func() {
		clientsMu.Lock()
		runningByAccount = map[string]uint32{}
		clientsMu.Unlock()
		groupArrangeByRectsProgressFn = oldProgress
		groupRestoreZOrderFn = oldRestore
		groupAliveFn = oldAlive
		groupAutoOpenWallFn = oldWall
		groupWrapFramesFn = oldWrap
		groupLaunchGeneration.Store(oldGen)
		releaseAutoEnterBatch()
		resetAutoEnterSettled()
	})

	started := []Account{
		{PlayerID: "a", Name: "一号", DisplayMode: "windowed"},
		{PlayerID: "b", Name: "二号", DisplayMode: "windowed"},
	}
	clientsMu.Lock()
	runningByAccount = map[string]uint32{"a": 22001, "b": 22002}
	clientsMu.Unlock()

	groupAliveFn = func(pid uint32) bool { return pid == 22001 || pid == 22002 }
	groupWrapFramesFn = func([]uint32) {}
	zRestored := make(chan struct{}, 4)
	groupRestoreZOrderFn = func([]win.ClientCell) int {
		select {
		case zRestored <- struct{}{}:
		default:
		}
		return 2
	}

	g := LaunchGroup{ID: "g1", Name: "测试组", ScreenW: 1920, ScreenH: 1080, Slots: []GroupSlot{
		{AccountKey: "a", HasRect: true, X: 10, Y: 10, W: 800, H: 600},
		{AccountKey: "b", HasRect: true, X: 820, Y: 10, W: 800, H: 600},
	}}
	plan := planGroupLaunch(g, accMap(started...), 1920, 1080)

	// 场景 1：允许开墙时，首个窗口落位即触发开墙，且不等待 waitAllAutoEnterSettled
	armAutoEnterBatchWithWall(2, true)
	var wallCalls atomic.Int32
	wallCh := make(chan struct{}, 1)
	groupAutoOpenWallFn = func() {
		if wallCalls.Add(1) == 1 {
			close(wallCh)
		}
	}
	releaseSecond := make(chan struct{})
	groupArrangeByRectsProgressFn = func(cells []win.ClientCell, rects []win.TargetRect, opts win.ProgressiveOptions) int {
		opts.OnPlaced(0, cells[0], 2001, 1)
		<-releaseSecond
		opts.OnPlaced(1, cells[1], 2002, 2)
		return 2
	}

	gen := groupLaunchGeneration.Add(1)
	arrangeGroupWhenReady(g, plan, started, gen)

	select {
	case <-wallCh:
	case <-time.After(1 * time.Second):
		t.Fatal("启动组首个窗口落位后应立即提前开墙")
	}
	close(releaseSecond)
	select {
	case <-zRestored:
	case <-time.After(1 * time.Second):
		t.Fatal("启动组渐进排列完成后应恢复窗口层级")
	}
	if got := wallCalls.Load(); got != 1 {
		t.Fatalf("启动组监控墙应通过 sync.Once 仅打开 1 次，实际 %d 次", got)
	}

	// 场景 2：NoAutoWall=true 时，即使窗口落位也不允许打开监控墙
	wallCalls.Store(0)
	g.NoAutoWall = true
	armAutoEnterBatchWithWall(2, false)
	doneNoWall := make(chan struct{})
	groupArrangeByRectsProgressFn = func(cells []win.ClientCell, rects []win.TargetRect, opts win.ProgressiveOptions) int {
		opts.OnPlaced(0, cells[0], 2001, 1)
		close(doneNoWall)
		return 1
	}
	gen2 := groupLaunchGeneration.Add(1)
	arrangeGroupWhenReady(g, plan, started, gen2)
	select {
	case <-doneNoWall:
	case <-time.After(1 * time.Second):
		t.Fatal("NoAutoWall 启动组排列未完成")
	}
	time.Sleep(80 * time.Millisecond)
	if got := wallCalls.Load(); got != 0 {
		t.Fatalf("NoAutoWall=true 不得打开监控墙，实际触发 %d 次", got)
	}
}

// TestGroupSlotAutoEnterSaveAndReadback 验证槽位级自动进入开关（false / nil / true）在保存与回读中保持原样。
func TestGroupSlotAutoEnterSaveAndReadback(t *testing.T) {
	setupStore(t, []Account{
		{PlayerID: "a", Name: "甲"},
		{PlayerID: "b", Name: "乙"},
		{PlayerID: "c", Name: "丙"},
	})
	fVal, tVal := false, true
	id, err := saveGroupFromPayload(web.GroupPayload{
		Name:   "自动进入覆盖测试",
		Layout: "tile",
		Cols:   2,
		Rows:   2,
		Slots: []web.GroupSlotPayload{
			{AccountKey: "a", AutoEnter: &fVal},
			{AccountKey: "b", AutoEnter: nil},
			{AccountKey: "c", AutoEnter: &tVal},
		},
	})
	if err != nil {
		t.Fatalf("保存启动组失败: %v", err)
	}
	views := groupsView()
	if len(views) != 1 || views[0]["id"] != id {
		t.Fatalf("回读启动组数量或 id 不符: %+v", views)
	}
	slots, ok := views[0]["slots"].([]map[string]any)
	if !ok || len(slots) != 3 {
		t.Fatalf("槽位结构不符: %#v", views[0]["slots"])
	}
	check := func(idx int, key string, want *bool) {
		t.Helper()
		if slots[idx]["accountKey"] != key {
			t.Fatalf("第 %d 槽账号键不对: %v", idx, slots[idx]["accountKey"])
		}
		got, exists := slots[idx]["autoEnter"].(*bool)
		if !exists {
			t.Fatalf("第 %d 槽缺少 autoEnter 字段或类型不对: %#v", idx, slots[idx]["autoEnter"])
		}
		if want == nil {
			if got != nil {
				t.Fatalf("第 %d 槽期望 autoEnter=nil，实际 %v", idx, *got)
			}
			return
		}
		if got == nil || *got != *want {
			t.Fatalf("第 %d 槽期望 autoEnter=%v，实际 %v", idx, *want, got)
		}
	}
	check(0, "a", &fVal)
	check(1, "b", nil)
	check(2, "c", &tVal)
}
