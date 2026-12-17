package app

// 启动组的落盘与校验测试。
//
// 背景（2026-11-15）：启动组是"可重复执行的启动配方"，用户可能存十几套。
// 这里钉死四件事：存得住、名字有兜底、槽位不重复、账号被删了要能看出来。

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"skylogin/internal/web"
	"skylogin/internal/win"
)

func TestSaveGroupRoundTrip(t *testing.T) {
	setupStore(t, []Account{
		{PlayerID: "a", Name: "星野"},
		{PlayerID: "b", Name: "云间"},
	})

	id, err := saveGroup(LaunchGroup{
		Name:      "  日常双开  ",
		Layout:    "tile",
		Cols:      2,
		Rows:      2,
		DefMode:   "HighQuality",
		DefFps:    60,
		StopFirst: true,
		Slots: []GroupSlot{
			{AccountKey: "a", Mode: "LowPower", Fps: 30, X: 0, Y: 0, W: 960, H: 540, HasRect: true},
			{AccountKey: "b"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("应返回生成的 id")
	}

	list, err := loadGroups()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("应存下 1 套，实际 %d 套", len(list))
	}
	g := list[0]
	if g.Name != "日常双开" {
		t.Fatalf("名字应去掉首尾空格，实际 %q", g.Name)
	}
	if len(g.Slots) != 2 || g.Slots[0].Mode != "LowPower" || g.Slots[0].W != 960 {
		t.Fatalf("槽位没存对：%+v", g.Slots)
	}
	if !g.Slots[0].HasRect || g.Slots[1].HasRect {
		t.Fatalf("HasRect 应逐槽保留：%+v", g.Slots)
	}
	if g.CreatedAt == 0 || g.UpdatedAt == 0 {
		t.Fatal("应记下创建/更新时间")
	}
}

// 同一个 accountKey 只能占一个槽；不同副本（key 不同）可以各占一个。
func TestSaveGroupDedupesSlots(t *testing.T) {
	setupStore(t, nil)
	_, err := saveGroup(LaunchGroup{
		Name: "去重",
		Slots: []GroupSlot{
			{AccountKey: "900"},
			{AccountKey: "900"},   // 重复，应被丢掉
			{AccountKey: "900-2"}, // 副本，保留
			{AccountKey: ""},      // 空键，丢掉
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := loadGroups()
	if len(list[0].Slots) != 2 {
		t.Fatalf("应只剩 2 个槽（原件 + 副本），实际 %d：%+v", len(list[0].Slots), list[0].Slots)
	}
}

// 非法值不拒收，改成安全值：用户点了保存，不该因为一个档位名整份丢掉。
func TestNormalizeGroupFallsBack(t *testing.T) {
	setupStore(t, nil)
	_, err := saveGroup(LaunchGroup{
		Name:    "   ",
		Layout:  "随便",
		Cols:    99,
		Rows:    -1,
		Aspect:  "21:9",
		DefMode: "Ultra",
		DefFps:  15,
		DefDisp: "picture-in-picture",
		GapSec:  -3,
		Slots: []GroupSlot{
			{AccountKey: "k", Mode: "Ultra", Fps: 15, Display: "x", X: -20, Y: -5, W: 0, H: 600, HasRect: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := loadGroups()
	got := g[0]
	if got.Name != "未命名启动组" {
		t.Fatalf("空名字应兜底，实际 %q", got.Name)
	}
	if got.Layout != "tile" || got.Cols != 0 || got.Rows != 0 || got.Aspect != "" {
		t.Fatalf("排列名称、越界行列与未知比例应兜底为自动，实际 %s %d×%d aspect=%q", got.Layout, got.Cols, got.Rows, got.Aspect)
	}
	if got.DefMode != "" || got.DefFps != 0 || got.DefDisp != "" {
		t.Fatalf("不认识的档位应清空，实际 %q/%d/%q", got.DefMode, got.DefFps, got.DefDisp)
	}
	if got.GapSec != 0 {
		t.Fatalf("负间隔应变 0，实际 %d", got.GapSec)
	}
	slot := got.Slots[0]
	if slot.X != 0 || slot.Y != 0 {
		t.Fatalf("负坐标应变 0，实际 %d,%d", slot.X, slot.Y)
	}
	if slot.HasRect {
		t.Fatal("宽为 0 的槽位不能标成记录过位置")
	}
}

// 账号被删掉之后，组里那条槽位要显示成"已删除的账号"，不能静默消失。
func TestGroupsViewFlagsMissingAccount(t *testing.T) {
	setupStore(t, []Account{{PlayerID: "a", Name: "星野"}})
	if _, err := saveGroup(LaunchGroup{
		Name:  "含失效号",
		Slots: []GroupSlot{{AccountKey: "a"}, {AccountKey: "已删除的键"}},
	}); err != nil {
		t.Fatal(err)
	}
	view := groupsView()
	if len(view) != 1 {
		t.Fatalf("应有 1 套，实际 %d", len(view))
	}
	slots, _ := view[0]["slots"].([]map[string]any)
	if len(slots) != 2 {
		t.Fatalf("两个槽都要在，实际 %d", len(slots))
	}
	if slots[0]["name"] != "星野" || slots[0]["missing"] == true {
		t.Fatalf("正常槽位名字不对：%+v", slots[0])
	}
	if slots[1]["missing"] != true || slots[1]["name"] != "已删除的账号" {
		t.Fatalf("失效槽位应被标出来：%+v", slots[1])
	}
	if view[0]["missing"] != 1 {
		t.Fatalf("应有 1 个失效槽，实际 %v", view[0]["missing"])
	}
}

// 删除要幂等：连点两次不该报错；也不该把别的组删掉。
func TestDeleteGroupIdempotent(t *testing.T) {
	setupStore(t, nil)
	id1, _ := saveGroup(LaunchGroup{Name: "A"})
	id2, _ := saveGroup(LaunchGroup{Name: "B"})
	if err := deleteGroup(id1); err != nil {
		t.Fatal(err)
	}
	if err := deleteGroup(id1); err != nil {
		t.Fatalf("重复删除应幂等，实际报错：%v", err)
	}
	list, _ := loadGroups()
	if len(list) != 1 || list[0].ID != id2 {
		t.Fatalf("应该只剩下 B，实际 %+v", list)
	}
}

// 启动组文件也要加密（和账号文件同一套 DPAPI）。
func TestGroupsFileIsEncrypted(t *testing.T) {
	setupStore(t, nil)
	if _, err := saveGroup(LaunchGroup{Name: "加密"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(groupsPath())
	if err != nil {
		t.Fatal(err)
	}
	var probe []LaunchGroup
	if json.Unmarshal(b, &probe) == nil {
		t.Fatal("启动组文件应该是加密的，不该能直接解析成 JSON")
	}
}

// 普通保存不能把旧坐标重新盖章成当前屏幕；漏传基准时必须沿用旧记录。
func TestSaveGroupPayloadPreservesCoordinateBasis(t *testing.T) {
	setupStore(t, nil)
	id, err := saveGroupFromPayload(web.GroupPayload{Name: "旧坐标", ScreenW: 1920, ScreenH: 1080, GapSec: 5, Slots: []web.GroupSlotPayload{{AccountKey: "a", HasRect: true, W: 800, H: 600}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = saveGroupFromPayload(web.GroupPayload{ID: id, Name: "只改名字", Slots: []web.GroupSlotPayload{{AccountKey: "a", HasRect: true, W: 800, H: 600}}})
	if err != nil {
		t.Fatal(err)
	}
	list, err := loadGroups()
	if err != nil {
		t.Fatal(err)
	}
	g := list[0]
	if g.ScreenW != 1920 || g.ScreenH != 1080 || g.Slots[0].W != 800 || g.GapSec != 0 {
		t.Fatalf("旧基准和坐标应保留，废弃间隔应归零：%+v", g)
	}
	_, err = saveGroupFromPayload(web.GroupPayload{ID: id, Name: "重新记录", ScreenW: 2560, ScreenH: 1440})
	if err != nil {
		t.Fatal(err)
	}
	list, _ = loadGroups()
	if list[0].ScreenW != 2560 || list[0].ScreenH != 1440 {
		t.Fatal("显式传入的新记录基准应更新")
	}
}

func TestNewGroupWithoutBasisDoesNotClaimCurrentScreen(t *testing.T) {
	setupStore(t, nil)
	_, err := saveGroupFromPayload(web.GroupPayload{Name: "未知来源坐标", Slots: []web.GroupSlotPayload{{AccountKey: "a", HasRect: true, W: 800, H: 600}}})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := loadGroups()
	if list[0].ScreenW != 0 || list[0].ScreenH != 0 {
		t.Fatal("未知基准不能猜成当前屏幕")
	}
}

func TestNextGroupIDSurvivesDeletionAtSameTimestamp(t *testing.T) {
	const stamp int64 = 123456789
	list := []LaunchGroup{{ID: "旧组", Name: "旧组"}}
	first := nextGroupID(list, stamp)
	list = append(list, LaunchGroup{ID: first})
	second := nextGroupID(list, stamp)
	list = append(list, LaunchGroup{ID: second})
	// 删除第一套后长度回退，但仍存在的第二套不能被后续新建覆盖。
	list = append(list[:1], list[2:]...)
	third := nextGroupID(list, stamp)
	if third == second || third == "旧组" {
		t.Fatalf("相同时刻删除再新建不得撞到仍存在的组：first=%s second=%s third=%s", first, second, third)
	}
	if list[0].ID != "旧组" || list[1].ID != second {
		t.Fatalf("生成新 ID 不能迁移或修改已有 ID：%+v", list)
	}
	list = append(list, LaunchGroup{ID: third})
	fourth := nextGroupID(list, stamp)
	for _, g := range list {
		if fourth == g.ID {
			t.Fatalf("连续碰撞必须继续递增，不能覆盖 %s", g.ID)
		}
	}
}

func TestSaveGroupKeepsExistingIDs(t *testing.T) {
	setupStore(t, nil)
	id, err := saveGroup(LaunchGroup{ID: "g旧格式123", Name: "旧组"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := saveGroup(LaunchGroup{ID: id, Name: "更新旧组"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := loadGroups()
	if err != nil || id != "g旧格式123" || updated != id || len(list) != 1 || list[0].Name != "更新旧组" {
		t.Fatalf("修改已有组必须保留其 ID：id=%s updated=%s list=%+v err=%v", id, updated, list, err)
	}
}

func TestSaveGroupPayloadPersistsAspectAndAutoGrid(t *testing.T) {
	setupStore(t, []Account{{PlayerID: "a", Name: "星野"}})
	id, err := saveGroupFromPayload(web.GroupPayload{
		Name:        "小窗自由铺满",
		Layout:      "tile",
		Cols:        0,
		Rows:        0,
		Aspect:      "4:3",
		SmallWindow: true,
		Slots:       []web.GroupSlotPayload{{AccountKey: "a"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	view := groupsView()
	if len(view) != 1 || view[0]["id"] != id {
		t.Fatalf("groupsView 异常：%+v", view)
	}
	if view[0]["cols"] != 0 || view[0]["rows"] != 0 || view[0]["aspect"] != "4:3" || view[0]["smallWindow"] != true {
		t.Fatalf("应保留 cols=0 rows=0 aspect=4:3 smallWindow=true，实际=%+v", view[0])
	}
}

func TestWallSaveMergesByAccountAndPreservesInactive(t *testing.T) {
	setupStore(t, nil)
	original := LaunchGroup{ID: "daily", Name: "日常", Layout: "tile", Cols: 2, Rows: 2,
		DefMode: "Default", StopFirst: true, ScreenW: 1920, ScreenH: 1080,
		Slots: []GroupSlot{
			{AccountKey: "a", Mode: "LowPower", X: 10, W: 500, H: 400, HasRect: true},
			{AccountKey: "missing", Mode: "HighQuality", X: 20, W: 500, H: 400, HasRect: true},
			{AccountKey: "b", Disabled: true, Mode: "Presentation", X: 30, W: 500, H: 400, HasRect: true},
		}}
	if err := saveGroups([]LaunchGroup{original}); err != nil {
		t.Fatal(err)
	}
	captured := []GroupSlot{
		{AccountKey: "b", Mode: "Default", Display: "windowed", W: 900, H: 600, HasRect: true},
		{AccountKey: "a", Mode: "Presentation", Fps: 120, Display: "windowed", X: 100, Y: 80, W: 800, H: 500, HasRect: true},
	}
	got, err := persistWallGroup("daily", false, captured, 1920, 1080, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.Slots[0] != captured[1] || got.Slots[1] != original.Slots[1] || got.Slots[2] != original.Slots[2] {
		t.Fatalf("必须按键合并且保留未运行、禁用成员：%+v", got.Slots)
	}
	if got.Name != original.Name || got.DefMode != original.DefMode || !got.StopFirst {
		t.Fatalf("不应覆盖组级偏好：%+v", got)
	}
	list, err := loadGroups()
	if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], got) {
		t.Fatalf("磁盘结果不一致：%+v, %v", list, err)
	}
}

func TestWallSaveAsKeepsSourceAndDisabledMembers(t *testing.T) {
	setupStore(t, nil)
	original := LaunchGroup{ID: "daily", Name: "日常", Layout: "cascade", Cols: 2, Rows: 2,
		ScreenW: 1920, ScreenH: 1080, Slots: []GroupSlot{{AccountKey: "a"}, {AccountKey: "b", Disabled: true}}}
	if err := saveGroups([]LaunchGroup{original}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 15, 22, 30, 0, 0, time.Local)
	captured := []GroupSlot{{AccountKey: "a", Mode: "LowPower", Fps: 30, Display: "fullscreen", W: 1920, H: 1080}}
	got, err := persistWallGroup("daily", true, captured, 1920, 1080, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == original.ID || !strings.HasPrefix(got.Name, "监控墙 ") || len(got.Slots) != 2 || !got.Slots[1].Disabled {
		t.Fatalf("另存必须复制组并生成合理名字：%+v", got)
	}
	list, _ := loadGroups()
	if len(list) != 2 || !reflect.DeepEqual(list[0], original) || list[1].Slots[0] != captured[0] {
		t.Fatalf("另存不能改变原组：%+v", list)
	}
}

func TestWallSaveWithoutOwnerRequiresSaveAs(t *testing.T) {
	setupStore(t, nil)
	captured := []GroupSlot{{AccountKey: "a", W: 800, H: 600, HasRect: true}}
	for _, id := range []string{"", "deleted"} {
		if _, err := persistWallGroup(id, false, captured, 1920, 1080, time.Now()); err == nil {
			t.Fatal("无归属或已删除的组不能覆盖保存")
		}
	}
	got, err := persistWallGroup("", true, captured, 1920, 1080, time.Now())
	if err != nil || len(got.Slots) != 1 || got.ID == "" {
		t.Fatalf("无归属仍应允许另存：%+v，%v", got, err)
	}
	if _, err := persistWallGroup(got.ID, false, nil, 1920, 1080, time.Now()); err == nil {
		t.Fatal("空快照不能擦掉已有组")
	}
}

func TestWallSaveReadErrorDoesNotOverwriteFile(t *testing.T) {
	setupStore(t, nil)
	bad := []byte("损坏的启动组数据")
	if err := os.WriteFile(groupsPath(), bad, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := persistWallGroup("", true, []GroupSlot{{AccountKey: "a"}}, 1920, 1080, time.Now())
	if err == nil {
		t.Fatal("读取失败必须反馈错误")
	}
	got, _ := os.ReadFile(groupsPath())
	if string(got) != string(bad) {
		t.Fatal("读取失败不能用新数据覆盖原文件")
	}
}

func TestWallSaveScreenChangeAndManyWindows(t *testing.T) {
	g := LaunchGroup{Layout: "tile", ScreenW: 1920, ScreenH: 1080, Slots: []GroupSlot{
		{AccountKey: "old", Disabled: true, X: 12, W: 600, H: 400, HasRect: true},
	}}
	var captured []GroupSlot
	for i := 0; i < 6; i++ {
		captured = append(captured, GroupSlot{AccountKey: fmt.Sprint(i), W: 700, H: 500, HasRect: true})
	}
	got := mergeWallSlots(g, captured, 2560, 1440)
	if got.Layout != "tile" || got.Slots[0].HasRect || !got.Slots[0].Disabled || got.Slots[0].X != 12 {
		t.Fatalf("保存应保留布局偏好，旧屏幕位置只能撤销生效标记：%+v", got)
	}
	if len(g.Slots) != 1 || !g.Slots[0].HasRect {
		t.Fatal("合并函数不得修改调用方原组")
	}
}

func TestWallOwnedGroupChecksPIDAndMixedClients(t *testing.T) {
	setWallGroupContext("daily", map[string]uint32{"a": 11, "b": 22})
	t.Cleanup(func() { setWallGroupContext("", nil) })
	if wallOwnedGroup([]wallRunningSlot{{key: "a", pid: 11}}) != "daily" {
		t.Fatal("部分成功或部分退出后仍属于原组")
	}
	for _, slots := range [][]wallRunningSlot{nil, {{key: "a", pid: 33}}, {{key: "a", pid: 11}, {key: "other", pid: 44}}} {
		if id := wallOwnedGroup(slots); id != "" {
			t.Fatalf("空客户端、重启或混入其他账号不能沿用旧组：%s", id)
		}
	}
}

func TestWallLaunchSettingsCapturesTemporaryOverrides(t *testing.T) {
	oldBatch, oldFull := inMultiBatch.Load(), nextFullscreen.Load()
	t.Cleanup(func() { inMultiBatch.Store(oldBatch); nextFullscreen.Store(oldFull) })
	inMultiBatch.Store(true)
	nextFullscreen.Store(true)
	a := Account{PlayerID: "a", QualityMode: "Presentation", QualityFps: 120, DisplayMode: "windowed", MpayToken: "凭证"}
	got := wallLaunchSettings(a, "LowPower", 30)
	if got.QualityMode != "LowPower" || got.QualityFps != 30 || got.DisplayMode != "fullscreen" || got.MpayToken != a.MpayToken {
		t.Fatalf("本次参数或凭证不对：%+v", got)
	}
	got = wallLaunchSettings(a, "", 60)
	if got.QualityMode != "" || got.QualityFps != 60 {
		t.Fatal("必须遵循旧多开覆盖参数的取值规则")
	}
	inMultiBatch.Store(false)
	if got := wallLaunchSettings(a, "", 0); !reflect.DeepEqual(got, a) {
		t.Fatal("无覆盖的组或单开必须保留参数及凭证")
	}
}

func TestWallSaveSerializesConcurrentGroupChanges(t *testing.T) {
	setupStore(t, nil)
	if _, err := saveGroup(LaunchGroup{ID: "daily", Name: "日常"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			_, err := saveGroup(LaunchGroup{ID: fmt.Sprint(i), Name: "并发新组"})
			errs <- err
		}(i)
		go func() {
			defer wg.Done()
			_, err := persistWallGroup("daily", false, []GroupSlot{{AccountKey: "a", W: 800, H: 600}}, 1920, 1080, time.Now())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := loadGroups()
	if err != nil || len(list) != 7 {
		t.Fatalf("并发保存不能丢其他启动组：%d，%v", len(list), err)
	}
}

func TestGroupAutomaticLayoutUsesPhysicalCapacity(t *testing.T) {
	old := groupLayoutPlanFn
	defer func() { groupLayoutPlanFn = old }()
	groupLayoutPlanFn = func(req win.LayoutRequest) win.LayoutPlan {
		return win.PlanLayout(req, win.TargetRect{W: 2560, H: 1390}, 1024, 720)
	}
	for _, count := range []int{1, 2, 3, 4, 5, 7, 9, 16} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			g := LaunchGroup{Layout: "tile", Cols: 2, Rows: 2, ScreenW: 2560, ScreenH: 1440}
			accounts := map[string]Account{}
			for i := 0; i < count; i++ {
				key := fmt.Sprint(i)
				accounts[key] = Account{PlayerID: key}
				g.Slots = append(g.Slots, GroupSlot{AccountKey: key})
			}
			p := planGroupLaunch(g, accounts, 2560, 1440)
			want := "tile"
			if count > 2 {
				want = "cascade:cols"
			}
			if got := groupArrangeMode(g, p); got != want {
				t.Fatalf("实际只能并排2窗，%d窗口应%s，得到%s", count, want, got)
			}
			if err := validateGroupPlan(g, p); err != nil {
				t.Fatal(err)
			}
			for i := range g.Slots {
				g.Slots[i].HasRect, g.Slots[i].W, g.Slots[i].H = true, 1024, 720
			}
			p = planGroupLaunch(g, accounts, 2560, 1440)
			if groupArrangeMode(g, p) != "rects" {
				t.Fatal("有效手动位置应保留")
			}
			p = planGroupLaunch(g, accounts, 1920, 1080)
			if groupArrangeMode(g, p) != want {
				t.Fatal("换屏应重新规划")
			}
		})
	}
}

func TestGroupLayoutCountsOnlyActualWindowMembers(t *testing.T) {
	old := groupLayoutPlanFn
	defer func() { groupLayoutPlanFn = old }()
	groupLayoutPlanFn = func(req win.LayoutRequest) win.LayoutPlan {
		return win.PlanLayout(req, win.TargetRect{W: 2560, H: 1390}, 1024, 720)
	}
	g := LaunchGroup{Layout: "tile"}
	accounts := map[string]Account{}
	for i := 0; i < 5; i++ {
		key := fmt.Sprint(i)
		accounts[key] = Account{PlayerID: key}
		g.Slots = append(g.Slots, GroupSlot{AccountKey: key})
	}
	g.Slots[2].Disabled = true
	g.Slots[3].Display = "fullscreen"
	delete(accounts, "4")
	p := planGroupLaunch(g, accounts, 2560, 1440)
	if groupWindowCount(p) != 2 || groupArrangeMode(g, p) != "tile" {
		t.Fatal("禁用、全屏、缺失成员不占物理容量")
	}
}

func TestGroupLayerOrderKeepsAccountRectangleBinding(t *testing.T) {
	g := LaunchGroup{ScreenW: 2560, ScreenH: 1440, Slots: []GroupSlot{{AccountKey: "a", HasRect: true, X: 10, W: 1024, H: 720, ZOrder: 2}, {AccountKey: "b", HasRect: true, X: 1000, W: 1024, H: 720, ZOrder: 1}}}
	p := planGroupLaunch(g, accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"}), 2560, 1440)
	cells, rects := groupWindowCells(p, p.picked, map[string]win.ClientCell{"a": {PID: 1}, "b": {PID: 2}})
	if cells[0].PID != 1 || rects[0].X != 10 || cells[1].PID != 2 || rects[1].X != 1000 {
		t.Fatalf("层级排序必须带对应矩形一起排序：%+v %+v", cells, rects)
	}
	if p.picked[0].PlayerID != "a" {
		t.Fatal("不得改变启动顺序")
	}
}

func TestGroupAutomaticPositionIndependentFromLayerOrder(t *testing.T) {
	old := groupLayoutPlanFn
	defer func() { groupLayoutPlanFn = old }()
	groupLayoutPlanFn = func(req win.LayoutRequest) win.LayoutPlan {
		return win.PlanLayout(req, win.TargetRect{W: 2560, H: 1390}, 1024, 720)
	}
	g := LaunchGroup{Layout: "tile", Slots: []GroupSlot{{AccountKey: "a", ZOrder: 2}, {AccountKey: "b", ZOrder: 1}, {AccountKey: "full", Display: "fullscreen", ZOrder: 3}}}
	p := planGroupLaunch(g, accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"}, Account{PlayerID: "full"}), 2560, 1440)
	byKey := map[string]win.ClientCell{"a": {PID: 1}, "b": {PID: 2}, "full": {PID: 3}}
	cells, rects := groupPlannedCells(g, p, p.picked, byKey)
	if len(cells) != 2 || cells[0].PID != 1 || rects[0].X >= rects[1].X {
		t.Fatalf("B置后仍在右，A仍在左：%+v %+v", cells, rects)
	}
	layers := groupLayerCells(p, p.picked, byKey)
	if len(layers) != 3 || layers[0].PID != 2 || layers[1].PID != 1 || layers[2].PID != 3 {
		t.Fatalf("最终层级也必须含全屏成员：%+v", layers)
	}
}

func TestOldArrangementBatchCannotTouchNewClients(t *testing.T) {
	original := []win.ClientCell{{PID: 1}, {PID: 2}}
	alive := func(pid uint32) bool { return pid == 2 || pid == 3 }
	if got := liveArrangementCells(original, 1, 2, alive); len(got) != 0 {
		t.Fatal("旧世代不得排列新组")
	}
	got := liveArrangementCells(original, 2, 2, alive)
	if len(got) != 1 || got[0].PID != 2 {
		t.Fatalf("只保留原PID集合，不能混入新PID3：%+v", got)
	}
}

func TestGroupLayoutPassesAspectAndSmallWindow(t *testing.T) {
	old := groupLayoutPlanFn
	defer func() { groupLayoutPlanFn = old }()
	var gotReqs []win.LayoutRequest
	groupLayoutPlanFn = func(req win.LayoutRequest) win.LayoutPlan {
		gotReqs = append(gotReqs, req)
		return win.PlanLayout(req, win.TargetRect{W: 2560, H: 1390}, win.HardSmallFloorW, win.HardSmallFloorH)
	}
	g := LaunchGroup{
		Layout:      "tile",
		Cols:        0,
		Rows:        0,
		Aspect:      "16:10",
		SmallWindow: true,
		Slots:       []GroupSlot{{AccountKey: "a"}, {AccountKey: "b"}},
	}
	p := planGroupLaunch(g, accMap(Account{PlayerID: "a"}, Account{PlayerID: "b"}), 2560, 1440)
	_ = groupAutoLayout(g, p)
	byKey := map[string]win.ClientCell{"a": {PID: 1}, "b": {PID: 2}}
	_, _ = groupPlannedCells(g, p, p.picked, byKey)
	if len(gotReqs) != 2 {
		t.Fatalf("期望 2 次规划调用，实际 %d", len(gotReqs))
	}
	for i, r := range gotReqs {
		if r.Aspect != "16:10" || r.Cols != 0 || r.Rows != 0 || r.SmallWindow == nil || !*r.SmallWindow {
			t.Fatalf("调用 %d 未透传 Aspect/Cols/Rows/SmallWindow：%+v", i, r)
		}
	}
}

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

func TestGroupLayerNormalizationKeepsLaunchOrder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		z, want []int
	}{
		{"旧零值", []int{0, 0, 0}, []int{1, 2, 3}},
		{"独立层级", []int{3, 1, 2}, []int{3, 1, 2}},
		{"重复及缺省", []int{10, 10, 0, -2}, []int{3, 4, 1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var slots []GroupSlot
			for i, z := range tc.z {
				slots = append(slots, GroupSlot{AccountKey: string(rune('a' + i)), ZOrder: z})
			}
			normalizeSlotZOrders(slots)
			for i, s := range slots {
				if s.AccountKey != string(rune('a'+i)) || s.ZOrder != tc.want[i] {
					t.Fatalf("归一化不能重排启动顺序：%+v", slots)
				}
			}
			before := append([]GroupSlot(nil), slots...)
			normalizeSlotZOrders(slots)
			if !reflect.DeepEqual(slots, before) {
				t.Fatal("重复归一化必须稳定")
			}
		})
	}
}

func TestGroupPayloadPersistsIndependentLayerByAccount(t *testing.T) {
	setupStore(t, []Account{{PlayerID: "a", Name: "甲"}, {PlayerID: "b", Name: "乙"}})
	id, err := saveGroupFromPayload(web.GroupPayload{Name: "层级", Slots: []web.GroupSlotPayload{
		{AccountKey: "a", ZOrder: 2}, {AccountKey: "b", ZOrder: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	list, err := loadGroups()
	if err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("落盘失败：%+v %v", list, err)
	}
	if list[0].Slots[0].AccountKey != "a" || list[0].Slots[0].ZOrder != 2 || list[0].Slots[1].AccountKey != "b" || list[0].Slots[1].ZOrder != 1 {
		t.Fatalf("启动顺序和层级不可混用：%+v", list[0].Slots)
	}
	view := groupsView()[0]["slots"].([]map[string]any)
	if view[0]["accountKey"] != "a" || view[0]["zOrder"] != 2 || view[1]["zOrder"] != 1 {
		t.Fatalf("界面层级未按账号返回：%+v", view)
	}
}

func TestWallSaveLayerOrderSurvivesInactiveMembersAndSaveAs(t *testing.T) {
	for _, asNew := range []bool{false, true} {
		t.Run(map[bool]string{false: "保存", true: "另存"}[asNew], func(t *testing.T) {
			setupStore(t, nil)
			g := LaunchGroup{ID: "g", Name: "组", Layout: "cascade:cols", ScreenW: 1920, ScreenH: 1080, Slots: []GroupSlot{
				{AccountKey: "a", ZOrder: 3, Mode: "LowPower"},
				{AccountKey: "b", ZOrder: 1},
				{AccountKey: "c", ZOrder: 2, Disabled: true, Mode: "Presentation", X: 77},
			}}
			if err := saveGroups([]LaunchGroup{g}); err != nil {
				t.Fatal(err)
			}
			// 捕获顺序与启动顺序不同，层级以捕获的真实前后关系为准。
			captured := []GroupSlot{{AccountKey: "b", ZOrder: 2, W: 800, H: 600, HasRect: true}, {AccountKey: "a", ZOrder: 1, W: 800, H: 600, HasRect: true}, {AccountKey: "d", ZOrder: 3, W: 800, H: 600, HasRect: true}}
			saved, err := persistWallGroup("g", asNew, captured, 1920, 1080, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			list, err := loadGroups()
			if err != nil {
				t.Fatal(err)
			}
			var got LaunchGroup
			for _, item := range list {
				if item.ID == saved.ID {
					got = item
				}
			}
			if len(got.Slots) != 4 {
				t.Fatalf("成员丢失：%+v", got.Slots)
			}
			keys := []string{}
			z := map[string]int{}
			for _, s := range got.Slots {
				keys = append(keys, s.AccountKey)
				z[s.AccountKey] = s.ZOrder
			}
			if !reflect.DeepEqual(keys, []string{"a", "b", "c", "d"}) || !(z["a"] < z["b"] && z["b"] < z["d"]) {
				t.Fatalf("捕获层级与启动顺序未独立：%+v", got.Slots)
			}
			if !got.Slots[2].Disabled || got.Slots[2].Mode != "Presentation" || got.Slots[2].X != 77 {
				t.Fatal("未运行/禁用成员配置被改写")
			}
			if asNew && !reflect.DeepEqual(list[0], g) {
				t.Fatal("另存不能改变源组")
			}
		})
	}
}

func TestGroupLegacyLayoutNamesRemainCompatible(t *testing.T) {
	for from, to := range map[string]string{"cascade": "cascade:cols", "dual": "cascade:cols", "fan": "cascade:rows", "cascade:rows": "cascade:rows"} {
		if got := normalizeGroup(LaunchGroup{Layout: from, Cols: 4, Rows: 3}); got.Layout != to || got.Cols != 4 || got.Rows != 3 {
			t.Fatalf("旧布局兼容失败：%+v", got)
		}
	}
}

func TestGroupAutomaticLayersUseNewPlanWithoutChangingPositionsOrNumbers(t *testing.T) {
	old := groupLayoutPlanFn
	t.Cleanup(func() { groupLayoutPlanFn = old })
	groupLayoutPlanFn = func(win.LayoutRequest) win.LayoutPlan {
		return win.LayoutPlan{Rects: []win.TargetRect{{X: 10, W: 1024, H: 720, ZOrder: 1}, {X: 1200, W: 1024, H: 720, ZOrder: 2}}}
	}
	started := []Account{{PlayerID: "a", DisplayMode: "windowed"}, {PlayerID: "b", DisplayMode: "windowed"}}
	plan := groupLaunchPlan{picked: started, zorders: map[string]int{"a": 2, "b": 1}}
	byKey := map[string]win.ClientCell{"a": {PID: 11}, "b": {PID: 22}}
	cells, rects := groupPlannedCells(LaunchGroup{Layout: "cascade:cols"}, plan, started, byKey)
	if cells[0].PID != 11 || cells[1].PID != 22 || rects[0].X != 10 || rects[1].X != 1200 || rects[0].ZOrder != 1 || rects[1].ZOrder != 2 {
		t.Fatalf("新方案不能套用旧层级或重排几何：%+v %+v", cells, rects)
	}
	layers := groupFinalLayerCells(plan, started, byKey, cells, rects)
	if layers[0].PID != 11 || layers[1].PID != 22 {
		t.Fatalf("最终恢复不能重新套用旧保存Z：%+v", layers)
	}
}

func TestGroupManualLayersRestoreSavedOrderAndFullscreenCannotOverwriteAutoWindows(t *testing.T) {
	started := []Account{{PlayerID: "a", DisplayMode: "windowed"}, {PlayerID: "b", DisplayMode: "windowed"}, {PlayerID: "c", DisplayMode: "fullscreen"}}
	byKey := map[string]win.ClientCell{"a": {PID: 11}, "b": {PID: 22}, "c": {PID: 33}}
	plan := groupLaunchPlan{picked: started, useRects: true, zorders: map[string]int{"a": 3, "b": 1, "c": 2}, rects: []win.TargetRect{{X: 10, W: 1024, H: 720}, {X: 1200, W: 1024, H: 720}, {}}}
	cells, rects := groupWindowCells(plan, started, byKey)
	if rects[0].ZOrder != 3 || rects[1].ZOrder != 1 {
		t.Fatal("有效手动位置必须采用保存Z")
	}
	layers := groupFinalLayerCells(plan, started, byKey, cells, rects)
	if layers[0].PID != 22 || layers[2].PID != 11 {
		t.Fatalf("手动配置层级不对：%+v", layers)
	}
	plan.useRects = false
	rects[0].ZOrder, rects[1].ZOrder = 1, 2
	layers = groupFinalLayerCells(plan, started, byKey, cells, rects)
	var windows []uint32
	for _, c := range layers {
		if c.PID != 33 {
			windows = append(windows, c.PID)
		}
	}
	if !reflect.DeepEqual(windows, []uint32{11, 22}) {
		t.Fatalf("混合全屏的旧全局Z破坏自动窗口层级：%v", layers)
	}
}

func TestGroupPlacementExecutesGeometryThenNativeLayerRestoreAndSkipsStaleBatch(t *testing.T) {
	oldPlace, oldRestore := groupArrangeByRectsFn, groupRestoreZOrderFn
	t.Cleanup(func() { groupArrangeByRectsFn, groupRestoreZOrderFn = oldPlace, oldRestore })
	cells := []win.ClientCell{{PID: 11}, {PID: 22}}
	rects := []win.TargetRect{{X: 10, ZOrder: 2}, {X: 1200, ZOrder: 1}}
	layers := []win.ClientCell{{PID: 22}, {PID: 11}}
	var calls []string
	current := true
	groupArrangeByRectsFn = func(got []win.ClientCell, r []win.TargetRect) int {
		if got[0].PID != 11 || r[0].X != 10 {
			t.Fatal("实际排列前不可按层级交换坐标")
		}
		calls = append(calls, "place")
		return 2
	}
	groupRestoreZOrderFn = func(got []win.ClientCell) int {
		if got[0].PID != 22 || got[1].PID != 11 {
			t.Fatal("实际恢复未采用期望层级")
		}
		calls = append(calls, "native-z")
		return 2
	}
	if got := executeGroupPlacement(cells, rects, layers, func() bool { return current }); got != 2 || !reflect.DeepEqual(calls, []string{"place", "native-z"}) {
		t.Fatalf("调用链错误：%d %v", got, calls)
	}
	calls = nil
	groupArrangeByRectsFn = func([]win.ClientCell, []win.TargetRect) int {
		calls = append(calls, "place")
		current = false
		return 2
	}
	executeGroupPlacement(cells, rects, layers, func() bool { return current })
	if !reflect.DeepEqual(calls, []string{"place"}) {
		t.Fatalf("旧批次结束后不得恢复新批层级：%v", calls)
	}
}
