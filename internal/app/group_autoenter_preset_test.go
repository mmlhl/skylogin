package app

import (
	"testing"

	"skylogin/internal/web"
	"skylogin/internal/win"
)

// ── 自动进入总开关（组级） ──────────────────────────────────────

// 组总开关关掉时，planGroupLaunch 里每个 picked 账号的 AutoEnter 都要被强制成 false：
// 成员显式开的、nil 跟随的、显式关的全部作废。
func TestPlanGroupLaunchAutoEnterOffForcesEveryMemberOff(t *testing.T) {
	on := true
	off := false
	g := LaunchGroup{
		ID:           "g1",
		Name:         "总开关关闭的组",
		AutoEnterOff: true,
		ScreenW:      1920, ScreenH: 1080,
		Slots: []GroupSlot{
			{AccountKey: "a", AutoEnter: &on},  // 成员想开
			{AccountKey: "b"},                  // 跟随账号设置
			{AccountKey: "c", AutoEnter: &off}, // 成员也关
		},
	}
	p := planGroupLaunch(g, accMap(
		Account{PlayerID: "a", Name: "A", AutoEnter: &on},
		Account{PlayerID: "b", Name: "B"},
		Account{PlayerID: "c", Name: "C"},
	), 1920, 1080)
	if len(p.picked) != 3 {
		t.Fatalf("三个成员都应被拉起：%+v", p)
	}
	for _, a := range p.picked {
		if a.AutoEnter == nil || *a.AutoEnter {
			t.Fatalf("总开关关闭后 %s 的 AutoEnter 必须是 false：%v", accountKey(a), a.AutoEnter)
		}
	}
}

// 没开总开关（AutoEnterOff=false，旧数据缺省）的组行为不变：
// 成员显式 false 仍是 false，成员 nil 仍是 nil，显式 true 仍是 true。
func TestPlanGroupLaunchKeepsMemberAutoEnterWhenGroupSwitchOn(t *testing.T) {
	on := true
	off := false
	g := LaunchGroup{
		ID: "g2", Name: "总开关打开的组",
		ScreenW: 1920, ScreenH: 1080,
		Slots: []GroupSlot{
			{AccountKey: "a", AutoEnter: &off},
			{AccountKey: "b"},
			{AccountKey: "c", AutoEnter: &on},
		},
	}
	p := planGroupLaunch(g, accMap(
		Account{PlayerID: "a", Name: "A"},
		Account{PlayerID: "b", Name: "B"},
		Account{PlayerID: "c", Name: "C"},
	), 1920, 1080)
	if len(p.picked) != 3 {
		t.Fatalf("三个成员都应被拉起：%+v", p)
	}
	byKey := map[string]*bool{}
	for _, a := range p.picked {
		byKey[accountKey(a)] = a.AutoEnter
	}
	if v := byKey["a"]; v == nil || *v {
		t.Fatalf("成员显式 false 应保持 false：%v", v)
	}
	if v := byKey["b"]; v != nil {
		t.Fatalf("成员 nil 应保持 nil（跟随账号设置）：%v", v)
	}
	if v := byKey["c"]; v == nil || !*v {
		t.Fatalf("成员显式 true 应保持 true：%v", v)
	}
}

// saveGroupFromPayload / groupsView：autoEnter true / false / 缺省 三种的落盘与回读。
func TestSaveGroupAutoEnterSwitchRoundTrip(t *testing.T) {
	setupStore(t, []Account{{PlayerID: "a", Name: "大号"}, {PlayerID: "b", Name: "小号"}})
	on := true
	off := false
	for _, c := range []struct {
		name       string
		autoEnter  *bool
		wantOff    bool // 磁盘上的 AutoEnterOff
		wantViewOn bool // groupsView 里的 autoEnter
	}{
		{"明确开启", &on, false, true},
		{"明确关闭", &off, true, false},
		{"缺省按开处理", nil, false, true},
	} {
		p := web.GroupPayload{
			ID: "g-auto", Name: "自动进入总开关",
			AutoEnter: c.autoEnter,
			Slots:     []web.GroupSlotPayload{{AccountKey: "a"}, {AccountKey: "b"}},
		}
		if _, err := saveGroupFromPayload(p); err != nil {
			t.Fatalf("%s: 保存失败: %v", c.name, err)
		}
		list, err := loadGroups()
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: 读回失败: %v", c.name, err)
		}
		if list[0].AutoEnterOff != c.wantOff {
			t.Fatalf("%s: 磁盘 AutoEnterOff 应为 %v，实际 %v", c.name, c.wantOff, list[0].AutoEnterOff)
		}
		views := groupsView()
		if len(views) != 1 {
			t.Fatalf("%s: groupsView 应有 1 条：%v", c.name, views)
		}
		if v, _ := views[0]["autoEnter"].(bool); v != c.wantViewOn {
			t.Fatalf("%s: groupsView autoEnter 应为 %v，实际 %v", c.name, c.wantViewOn, v)
		}
		// 下一轮覆盖同一条组
	}
}

// ── 预设字段（透传与规整） ──────────────────────────────────────

func TestNormalizePresetID(t *testing.T) {
	for _, c := range []struct {
		name       string
		preset     string
		templateID string
		want       string
	}{
		{"合法值原样保留", "dual", "", "dual"},
		{"空加自定义模板前缀归 custom", "", "custom-lz1qaz", "custom"},
		{"空加内置网格模板归 grid", "", "compact-grid", "grid"},
		{"空加双行条带模板也归 grid", "", "strip-2row", "grid"},
		{"空加其它模板归 auto", "", "main_right", "auto"},
		{"非法值按模板推导", "瞎写的", "custom-x", "custom"},
		{"非法值无模板归 auto", "瞎写的", "", "auto"},
	} {
		if got := normalizePresetID(c.preset, c.templateID); got != c.want {
			t.Fatalf("%s: normalizePresetID(%q, %q) = %q, want %q", c.name, c.preset, c.templateID, got, c.want)
		}
	}
}

// normalizeGroup 会把组的 Preset 规整一遍。
func TestNormalizeGroupPresetFollowsTemplate(t *testing.T) {
	g := normalizeGroup(LaunchGroup{Name: "预设组", TemplateID: "custom-abc"})
	if g.Preset != "custom" {
		t.Fatalf("自定义模板应推出 custom：%q", g.Preset)
	}
	g = normalizeGroup(LaunchGroup{Name: "预设组", Preset: "top"})
	if g.Preset != "top" {
		t.Fatalf("合法预设应原样保留：%q", g.Preset)
	}
}

// normalizeDocks 的 preset / LayoutJSON 兜底：空与非法归 auto，坏的布局 JSON 清空。
func TestNormalizeDocksPresetAndLayoutJSON(t *testing.T) {
	big := `{"pad":"` + string(make([]byte, dockLayoutJSONLimit)) + `"}`
	in := []win.DockContainerConfig{
		{ID: "d1", AccountKeys: []string{"a"}, Preset: "top", LayoutJSON: `{"centerSlots":[]}`},
		{ID: "d2", AccountKeys: []string{"b"}, Preset: "", LayoutJSON: "不是json"},
		{ID: "d3", AccountKeys: []string{"c"}, Preset: "瞎写", LayoutJSON: "null"},
		{ID: "d4", AccountKeys: []string{"d"}, LayoutJSON: big},
	}
	out := normalizeDocks(in)
	if len(out) != 4 {
		t.Fatalf("四个容器都应保留：%d", len(out))
	}
	if out[0].Preset != "top" || out[0].LayoutJSON != `{"centerSlots":[]}` {
		t.Fatalf("合法预设与布局应原样保留：%+v", out[0])
	}
	if out[1].Preset != "auto" || out[1].LayoutJSON != "" {
		t.Fatalf("空预设应补 auto、坏 JSON 应清空：%+v", out[1])
	}
	if out[2].Preset != "auto" || out[2].LayoutJSON != "" {
		t.Fatalf("非法预设应归 auto、null 不是对象应清空：%+v", out[2])
	}
	if out[3].Preset != "auto" || out[3].LayoutJSON != "" {
		t.Fatalf("超过 64KB 的布局应清空：%+v", out[3])
	}
}

func TestGroupAutoWallEnabledDockDefaultOffAndExplicitOn(t *testing.T) {
	dock := []win.DockContainerConfig{{ID: "d1", AccountKeys: []string{"a"}}}

	// 容器组即使 NoAutoWall=false（旧数据或默认结构体），只要没显式开启 DockAutoWall 就默认不开墙
	gDockDefault := LaunchGroup{
		WindowMode:    "free",
		ContainerMode: "dock",
		Docks:         dock,
		NoAutoWall:    false,
	}
	if groupAutoWallEnabled(gDockDefault) {
		t.Fatal("容器组默认不应拉起监控墙")
	}

	// 容器组显式开启 DockAutoWall 时允许开墙
	gDockOn := gDockDefault
	gDockOn.DockAutoWall = true
	if !groupAutoWallEnabled(gDockOn) {
		t.Fatal("容器组显式开启开关后应允许拉起监控墙")
	}

	// 非容器组仍完全沿用 !NoAutoWall
	gTrad := LaunchGroup{WindowMode: "native", NoAutoWall: false}
	if !groupAutoWallEnabled(gTrad) {
		t.Fatal("传统组默认应允许拉起监控墙")
	}
	gTradOff := LaunchGroup{WindowMode: "native", NoAutoWall: true}
	if groupAutoWallEnabled(gTradOff) {
		t.Fatal("传统组关闭开关时不应拉起监控墙")
	}
}
