package app

import (
	"sync"
	"testing"
	"time"

	"skylogin/internal/win"
)

// hubTestEnv 起一个干净的容器枢纽测试环境：临时数据目录 + 全套测试替身。
// 返回的 stopCalls / stopPIDCalls 记录关容器与停游戏的调用。
func hubTestEnv(t *testing.T) (stopCalls *[]string, stopPIDCalls *[]uint32, mu *sync.Mutex) {
	t.Helper()
	setupStore(t, nil)
	mu = &sync.Mutex{}
	oldLaunch, oldStop, oldStopAll := webDockLaunchFn, webDockStopFn, webDockStopAllFn
	oldMainWin, oldWinAlive, oldAlive, oldStopPID := webDockMainWinFn, webDockWindowAliveFn, webDockAliveFn, webDockStopPIDFn
	oldSlotRect, oldWinRect := dockSlotRectFn, dockWinRectFn
	stopCalls, stopPIDCalls = &[]string{}, &[]uint32{} // 返回指针：闭包里 append 之后测试才看得到
	webDockLaunchFn = func(o win.WebDockProcessOpts) error { return nil }
	webDockStopFn = func(id string) {
		mu.Lock()
		*stopCalls = append(*stopCalls, id)
		mu.Unlock()
	}
	webDockStopAllFn = func() {}
	webDockMainWinFn = func(pid uint32) uintptr { return uintptr(1000 + pid) }
	webDockWindowAliveFn = func(uintptr, uint32) bool { return true }
	webDockAliveFn = func(uint32) bool { return true }
	webDockStopPIDFn = func(pid uint32) {
		mu.Lock()
		*stopPIDCalls = append(*stopPIDCalls, pid)
		mu.Unlock()
	}
	dockSlotRectFn = func(uint32) (win.TargetRect, bool) { return win.TargetRect{X: 1, Y: 2, W: 800, H: 600}, true }
	dockWinRectFn = func(string) (win.TargetRect, bool) { return win.TargetRect{X: 0, Y: 0, W: 1600, H: 900}, true }
	t.Cleanup(func() {
		webDockLaunchFn, webDockStopFn, webDockStopAllFn = oldLaunch, oldStop, oldStopAll
		webDockMainWinFn, webDockWindowAliveFn, webDockAliveFn, webDockStopPIDFn = oldMainWin, oldWinAlive, oldAlive, oldStopPID
		dockSlotRectFn, dockWinRectFn = oldSlotRect, oldWinRect
		DropAllWebDocks()
	})
	setLocalServerURL("http://127.0.0.1:57397/")
	return stopCalls, stopPIDCalls, mu
}

// hubTestDocks 两个容器的编排结果（k1 主位、k2/k3 辅位）。
func hubTestDocks() []win.SolvedDock {
	return []win.SolvedDock{
		{
			Dock: win.DockContainerConfig{
				ID: "dock-1", Name: "左容器", TemplateID: "main_right",
				Preset: "right", LayoutJSON: `{"centerSlots":[{"pid":101}],"sidebars":{"right":{"slots":[{"pid":102}]}}}`,
				AccountKeys: []string{"k1", "k2"},
			},
			OuterRect: win.ComposeRect{X: 0, Y: 0, W: 1600, H: 900},
			Windows: []win.SolvedWindowRect{
				{AccountKey: "k1", IsPrimary: true},
				{AccountKey: "k2"},
			},
		},
		{
			Dock: win.DockContainerConfig{
				ID: "dock-2", Name: "右容器", TemplateID: "grid",
				AccountKeys: []string{"k3"},
			},
			OuterRect: win.ComposeRect{X: 1600, Y: 0, W: 800, H: 900},
			Windows:   []win.SolvedWindowRect{{AccountKey: "k3"}},
		},
	}
}

func hubTestCells() map[string]win.ClientCell {
	return map[string]win.ClientCell{
		"k1": {PID: 101, Label: "大号"},
		"k2": {PID: 102, Label: "小号A"},
		"k3": {PID: 103, Label: "小号B"},
	}
}

// SetWebDocks 要把 groupID、preset、LayoutJSON 都记进容器记录，并能在清单里看到。
func TestSetWebDocksRecordsGroupPresetAndLayout(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")

	st, ok := GetWebDockState("dock-1")
	if !ok {
		t.Fatal("dock-1 应已注册")
	}
	if st.GroupID != "g42" {
		t.Fatalf("GroupID 应为 g42：%q", st.GroupID)
	}
	if st.Preset != "right" {
		t.Fatalf("Preset 应为 right：%q", st.Preset)
	}
	if st.LayoutJSON == "" {
		t.Fatal("LayoutJSON 应原样带回给容器页首帧")
	}

	docks := ListWebDocks()
	if len(docks) != 2 {
		t.Fatalf("清单应有 2 个容器：%d", len(docks))
	}
	if docks[0]["id"] != "dock-1" || docks[1]["id"] != "dock-2" {
		t.Fatalf("清单要按容器 id 排序：%v %v", docks[0]["id"], docks[1]["id"])
	}
	if docks[0]["groupId"] != "g42" || docks[0]["preset"] != "right" {
		t.Fatalf("清单里 groupId/preset 不对：%v %v", docks[0]["groupId"], docks[0]["preset"])
	}
	slots, _ := docks[0]["slots"].([]map[string]any)
	if len(slots) != 2 {
		t.Fatalf("dock-1 应有 2 个槽位：%v", slots)
	}
	// zone 从 LayoutJSON 解析：101 在 centerSlots → center；102 在 sidebars.right → right
	if slots[0]["zone"] != "center" || slots[1]["zone"] != "right" {
		t.Fatalf("槽位 zone 解析不对：%v %v", slots[0]["zone"], slots[1]["zone"])
	}
	if slots[0]["rect"] == nil || docks[0]["winRect"] == nil {
		t.Fatal("实测矩形应能拿到")
	}
	// dock-2 没有 LayoutJSON：zone 应为空串
	slots2, _ := docks[1]["slots"].([]map[string]any)
	if len(slots2) != 1 || slots2[0]["zone"] != "" {
		t.Fatalf("无布局时 zone 应为空：%v", slots2)
	}
}

// 主位直接按容器配置判定，不再信 Compose 求解结果。
func TestWebDockSlotsIsPrimaryFollowsPrimaryKeys(t *testing.T) {
	hubTestEnv(t)
	docks := hubTestDocks()
	// 求解器把 k1 标成主位，但容器配置说主位是 k2：必须以配置为准
	docks[0].Dock.PrimaryKeys = []string{"k2"}
	SetWebDocks(docks, hubTestCells(), true, "g42")
	st, _ := GetWebDockState("dock-1")
	if len(st.Slots) != 2 {
		t.Fatalf("应有 2 个槽位：%+v", st.Slots)
	}
	if st.Slots[0].IsPrimary {
		t.Fatal("求解结果的主位标记必须被忽略：k1 不是主位")
	}
	if !st.Slots[1].IsPrimary {
		t.Fatal("PrimaryKeys 里的 k2 必须是主位")
	}
}

// PrimaryKeys 为空 → 第一个槽位是主位。
func TestWebDockSlotsFirstSlotPrimaryWhenNoPrimaryKeys(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")
	st, _ := GetWebDockState("dock-1")
	if !st.Slots[0].IsPrimary || st.Slots[1].IsPrimary {
		t.Fatalf("没配 PrimaryKeys 时第一个槽位是主位：%+v", st.Slots)
	}
}

// PrimaryKeys 含不在容器里的键 → 谁都不是主位（不能退回第一个槽位）。
func TestWebDockSlotsNoPrimaryWhenKeysNotInDock(t *testing.T) {
	hubTestEnv(t)
	docks := hubTestDocks()
	docks[0].Dock.PrimaryKeys = []string{"不存在的键"}
	SetWebDocks(docks, hubTestCells(), true, "g42")
	st, _ := GetWebDockState("dock-1")
	for _, sl := range st.Slots {
		if sl.IsPrimary {
			t.Fatalf("配置的主键不在容器里时不应有人当主位：%+v", st.Slots)
		}
	}
}

// SendWebDockCommand 递增 CmdSeq 并存下命令 JSON；容器不存在要报错。
func TestSendWebDockCommandIncrementsSeq(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")

	cmd := map[string]any{"op": "setRect", "x": 10, "y": 20, "w": 800, "h": 600}
	if err := SendWebDockCommand("dock-1", cmd); err != nil {
		t.Fatalf("下发失败: %v", err)
	}
	if err := SendWebDockCommand("dock-1", map[string]any{"op": "preset", "id": "grid"}); err != nil {
		t.Fatalf("第二次下发失败: %v", err)
	}
	st, ok := GetWebDockState("dock-1")
	if !ok {
		t.Fatal("dock-1 应存在")
	}
	if st.CmdSeq != 2 {
		t.Fatalf("CmdSeq 应递增到 2：%d", st.CmdSeq)
	}
	want := `{"id":"grid","op":"preset"}`
	if st.Cmd != want {
		t.Fatalf("最近一条命令应已存下：got %s want %s", st.Cmd, want)
	}
	if err := SendWebDockCommand("不存在的容器", cmd); err == nil {
		t.Fatal("容器不存在应报错")
	}
}

// SaveWebDockLayout：persist=false 只进内存快照（不写回、不动已保存的排列和预设）；
// persist=true 写回启动组、记录与启动组的 Preset 都变 custom。
func TestSaveWebDockLayoutWriteBack(t *testing.T) {
	hubTestEnv(t)
	if err := saveGroups([]LaunchGroup{{
		ID: "g42", Name: "回写组", WindowMode: "free", ContainerMode: "dock",
		Docks: []win.DockContainerConfig{{ID: "dock-1", Name: "左容器", AccountKeys: []string{"k1"}}},
	}}); err != nil {
		t.Fatal(err)
	}
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")
	savedBefore, _ := GetWebDockState("dock-1")
	// "right" 和这段排列是 hubTestDocks 给记录的预设 / 已保存排列
	if savedBefore.Preset != "right" || savedBefore.LayoutJSON == "" {
		t.Fatalf("前置条件不对：preset=%q layout=%q", savedBefore.Preset, savedBefore.LayoutJSON)
	}

	// 手动调整、还没点保存：只进内存快照，已保存的排列和预设都不动
	layout := `{"centerSlots":[{"pid":101,"accountKey":"k1"}]}`
	if err := SaveWebDockLayout("dock-1", layout, false); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	list, _ := loadGroups()
	if list[0].Docks[0].LayoutJSON != "" || list[0].Docks[0].Preset != "" {
		t.Fatalf("persist=false 不应写回启动组：%+v", list[0].Docks[0])
	}
	st, _ := GetWebDockState("dock-1")
	if st.Preset != savedBefore.Preset || st.LayoutJSON != savedBefore.LayoutJSON {
		t.Fatalf("persist=false 不该动已保存的排列和预设：preset=%q layout=%q", st.Preset, st.LayoutJSON)
	}
	if st.LiveJSON != layout {
		t.Fatalf("persist=false 应更新内存快照：%q", st.LiveJSON)
	}

	// 点了保存：写回并归为 custom
	if err := SaveWebDockLayout("dock-1", layout, true); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	list, _ = loadGroups()
	if list[0].Docks[0].LayoutJSON != layout {
		t.Fatalf("排列应写回启动组：%q", list[0].Docks[0].LayoutJSON)
	}
	if list[0].Docks[0].Preset != "custom" {
		t.Fatalf("写回后 Preset 应变 custom：%q", list[0].Docks[0].Preset)
	}
	// 记录上也得是 custom，否则页面下一次轮询会把这次调整当成「预设被外部改了」
	st, _ = GetWebDockState("dock-1")
	if st.Preset != "custom" || st.LayoutJSON != layout || st.LiveJSON != layout {
		t.Fatalf("写回后记录应为 custom 且排列一致：preset=%q layout=%q live=%q", st.Preset, st.LayoutJSON, st.LiveJSON)
	}

	// 超过 64KB 的布局直接忽略：内存与磁盘都不收
	huge := `{"pad":"` + string(make([]byte, dockLayoutJSONLimit)) + `"}`
	if err := SaveWebDockLayout("dock-1", huge, true); err != nil {
		t.Fatalf("超大布局不应报错: %v", err)
	}
	st, _ = GetWebDockState("dock-1")
	if st.LayoutJSON == huge {
		t.Fatal("超大布局不应存进记录")
	}
	list, _ = loadGroups()
	if list[0].Docks[0].LayoutJSON == huge {
		t.Fatal("超大布局不应写回启动组")
	}
}

// 组保存后的连带关闭：改回非容器模式、或容器被删掉，都要关容器并停游戏；容器仍在时不关。
func TestCloseRemovedGroupDocks(t *testing.T) {
	for _, c := range []struct {
		name        string
		group       func() LaunchGroup // 组保存后的新形态
		wantStop    []string           // 期望被关的容器
		wantStopPID []uint32           // 期望被停的游戏
		wantKeep    []string           // 期望活着的容器
	}{
		{
			name: "组改回独立小窗模式",
			group: func() LaunchGroup {
				return LaunchGroup{ID: "g77", Name: "改回独立", WindowMode: "free", ContainerMode: "independent"}
			},
			wantStop:    []string{"dock-a", "dock-b"},
			wantStopPID: []uint32{101, 102, 103},
			wantKeep:    nil,
		},
		{
			name: "容器被删掉一个",
			group: func() LaunchGroup {
				return LaunchGroup{ID: "g77", Name: "删容器", WindowMode: "free", ContainerMode: "dock",
					Docks: []win.DockContainerConfig{{ID: "dock-a", AccountKeys: []string{"k1"}}}}
			},
			wantStop:    []string{"dock-b"},
			wantStopPID: []uint32{103},
			wantKeep:    []string{"dock-a"},
		},
		{
			name: "容器都还在",
			group: func() LaunchGroup {
				return LaunchGroup{ID: "g77", Name: "没变化", WindowMode: "free", ContainerMode: "dock",
					Docks: []win.DockContainerConfig{
						{ID: "dock-a", AccountKeys: []string{"k1"}},
						{ID: "dock-b", AccountKeys: []string{"k3"}},
					}}
			},
			wantStop: nil,
			wantKeep: []string{"dock-a", "dock-b"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			stopCalls, stopPIDCalls, mu := hubTestEnv(t)
			// 两套容器都属于 g77：dock-a 带 k1/k2（pid 101、102），dock-b 带 k3（pid 103）
			SetWebDocks([]win.SolvedDock{
				{
					Dock:      win.DockContainerConfig{ID: "dock-a", Name: "A", TemplateID: "grid", AccountKeys: []string{"k1", "k2"}},
					OuterRect: win.ComposeRect{W: 800, H: 600},
					Windows:   []win.SolvedWindowRect{{AccountKey: "k1"}, {AccountKey: "k2"}},
				},
				{
					Dock:      win.DockContainerConfig{ID: "dock-b", Name: "B", TemplateID: "grid", AccountKeys: []string{"k3"}},
					OuterRect: win.ComposeRect{W: 800, H: 600},
					Windows:   []win.SolvedWindowRect{{AccountKey: "k3"}},
				},
			}, hubTestCells(), true, "g77")

			closeRemovedGroupDocks(c.group())

			// CloseWebDockContainer 里停游戏是 goroutine，等它们记完账
			deadline := time.Now().Add(2 * time.Second)
			for {
				mu.Lock()
				done := len(*stopPIDCalls) >= len(c.wantStopPID)
				mu.Unlock()
				if done || time.Now().After(deadline) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(*stopCalls) != len(c.wantStop) {
				t.Fatalf("关容器调用数不对：got %v want %v", *stopCalls, c.wantStop)
			}
			setCalls := map[string]bool{}
			for _, id := range *stopCalls {
				setCalls[id] = true
			}
			for _, id := range c.wantStop {
				if !setCalls[id] {
					t.Fatalf("容器 %s 应被关闭：实际 %v", id, *stopCalls)
				}
			}
			if len(c.wantKeep) > 0 {
				st, ok := GetWebDockState("dock-a")
				if c.wantKeep[0] == "dock-a" && (!ok || len(st.Slots) == 0) {
					t.Fatal("容器还在时不应被关闭")
				}
			}
			pidSet := map[uint32]bool{}
			for _, pid := range *stopPIDCalls {
				pidSet[pid] = true
			}
			for _, pid := range c.wantStopPID {
				if !pidSet[pid] {
					t.Fatalf("游戏 %d 应被停止：实际 %v", pid, *stopPIDCalls)
				}
			}
		})
	}
}
