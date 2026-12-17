package app

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"skylogin/internal/win"
)

func TestWebDockHubLifecycleDetachAndMerge(t *testing.T) {
	oldLaunch := webDockLaunchFn
	oldStop := webDockStopFn
	oldStopAll := webDockStopAllFn
	oldMainWin := webDockMainWinFn
	oldWinAlive := webDockWindowAliveFn
	oldAlive := webDockAliveFn
	oldStopPID := webDockStopPIDFn
	defer func() {
		webDockLaunchFn = oldLaunch
		webDockStopFn = oldStop
		webDockStopAllFn = oldStopAll
		webDockMainWinFn = oldMainWin
		webDockWindowAliveFn = oldWinAlive
		webDockAliveFn = oldAlive
		webDockStopPIDFn = oldStopPID
		DropAllWebDocks()
	}()

	setLocalServerURL("http://127.0.0.1:57396/")
	var launched []string
	var stopped []string
	mainWinCalls := 0
	winAlive := true
	hwndOffset := uint32(1000)
	webDockLaunchFn = func(o win.WebDockProcessOpts) error {
		launched = append(launched, o.DockID)
		return nil
	}
	webDockStopFn = func(id string) {
		stopped = append(stopped, id)
	}
	webDockStopAllFn = func() {}
	webDockMainWinFn = func(pid uint32) uintptr {
		mainWinCalls++
		return uintptr(hwndOffset + pid)
	}
	webDockWindowAliveFn = func(uintptr, uint32) bool { return winAlive }
	webDockAliveFn = func(uint32) bool { return true }
	webDockStopPIDFn = func(uint32) {}

	docks := []win.SolvedDock{
		{
			Dock: win.DockContainerConfig{
				ID:          "dock-main",
				Name:        "主容器",
				TemplateID:  "main_right",
				AccountKeys: []string{"k1", "k2", "k3"},
			},
			OuterRect: win.ComposeRect{X: 0, Y: 0, W: 1600, H: 900},
			Windows: []win.SolvedWindowRect{
				{AccountKey: "k1", IsPrimary: true},
				{AccountKey: "k2"},
				{AccountKey: "k3"},
			},
		},
	}
	cells := map[string]win.ClientCell{
		"k1": {PID: 101, Label: "大号"},
		"k2": {PID: 102, Label: "小号A"},
		"k3": {PID: 103, Label: "小号B"},
	}

	SetWebDocks(docks, cells, true, "")
	if len(launched) != 1 || launched[0] != "dock-main" {
		t.Fatalf("expected dock-main launched, got %v", launched)
	}
	callsAfterSet := mainWinCalls

	st, ok := GetWebDockState("dock-main")
	if !ok || len(st.Slots) != 3 {
		t.Fatalf("expected 3 slots in dock-main, got ok=%v len=%d", ok, len(st.Slots))
	}
	if mainWinCalls != callsAfterSet {
		t.Fatalf("expected GetWebDockState fast path not to call MainWindowOfPID, got +%d calls", mainWinCalls-callsAfterSet)
	}

	// HWND 失效时应回退调用 MainWindowOfPID 刷新，并递增 Version 通知前端同步
	winAlive = false
	hwndOffset = 2000
	stRefreshed, _ := GetWebDockState("dock-main")
	if mainWinCalls <= callsAfterSet {
		t.Fatalf("expected MainWindowOfPID refresh when HWND invalid")
	}
	if stRefreshed.Version <= st.Version {
		t.Fatalf("expected Version incremented when HWND changed: before=%d after=%d", st.Version, stRefreshed.Version)
	}
	if stRefreshed.Slots[0].HWND != 2101 {
		t.Fatalf("expected refreshed HWND 2101, got %d", stRefreshed.Slots[0].HWND)
	}
	winAlive = true

	// 脱离 102 为独立容器
	newID, err := DetachWebDock("dock-main", []uint32{102}, "小号A独立", win.TargetRect{X: 50, Y: 50, W: 800, H: 500})
	if err != nil {
		t.Fatalf("DetachWebDock failed: %v", err)
	}
	stMain, _ := GetWebDockState("dock-main")
	stNew, okNew := GetWebDockState(newID)
	if len(stMain.Slots) != 2 {
		t.Fatalf("expected 2 slots left in dock-main, got %d", len(stMain.Slots))
	}
	if !okNew || len(stNew.Slots) != 1 || stNew.Slots[0].PID != 102 {
		t.Fatalf("expected detached dock %s with PID 102, got %+v", newID, stNew)
	}
	if len(stNew.OtherDocks) != 1 || stNew.OtherDocks[0].ID != "dock-main" {
		t.Fatalf("expected OtherDocks to contain dock-main, got %+v", stNew.OtherDocks)
	}

	// 合并回 dock-main
	if err := MergeWebDock(newID, "dock-main", "right"); err != nil {
		t.Fatalf("MergeWebDock failed: %v", err)
	}
	if _, stillExists := GetWebDockState(newID); stillExists {
		t.Fatalf("expected %s deleted after merge", newID)
	}
	stMain, _ = GetWebDockState("dock-main")
	if len(stMain.Slots) != 3 || stMain.MergeHint != "right" {
		t.Fatalf("expected 3 slots & mergeHint=right after merge, got len=%d hint=%s", len(stMain.Slots), stMain.MergeHint)
	}
	if len(stopped) == 0 || stopped[len(stopped)-1] != newID {
		t.Fatalf("expected detached process %s stopped on merge, got %v", newID, stopped)
	}
}

func TestWebDockOriginRenameStablePeersAndSaveScope(t *testing.T) {
	oldData := dataDirFn
	tmpDir := t.TempDir()
	dataDirFn = func() string { return tmpDir }
	oldLaunch := webDockLaunchFn
	oldStop := webDockStopFn
	oldStopAll := webDockStopAllFn
	oldMainWin := webDockMainWinFn
	oldWinAlive := webDockWindowAliveFn
	oldWinRect := webDockWindowRectFn
	oldAlive := webDockAliveFn
	defer func() {
		dataDirFn = oldData
		webDockLaunchFn = oldLaunch
		webDockStopFn = oldStop
		webDockStopAllFn = oldStopAll
		webDockMainWinFn = oldMainWin
		webDockWindowAliveFn = oldWinAlive
		webDockWindowRectFn = oldWinRect
		webDockAliveFn = oldAlive
		DropAllWebDocks()
	}()

	setLocalServerURL("http://127.0.0.1:57396/")
	webDockLaunchFn = func(win.WebDockProcessOpts) error { return nil }
	webDockStopFn = func(string) {}
	webDockStopAllFn = func() {}
	webDockMainWinFn = func(pid uint32) uintptr { return uintptr(2000 + pid) }
	webDockWindowAliveFn = func(uintptr, uint32) bool { return true }
	webDockWindowRectFn = func(id string) (win.TargetRect, bool) {
		return win.TargetRect{X: 30, Y: 40, W: 1100, H: 700}, true
	}
	webDockAliveFn = func(uint32) bool { return true }

	gid, err := saveGroup(LaunchGroup{
		Name:          "多容器测试组",
		WindowMode:    "free",
		ContainerMode: "dock",
		Docks: []win.DockContainerConfig{
			{ID: "dock-orig", Name: "主容器", AccountKeys: []string{"k1", "k2", "k3"}},
		},
	})
	if err != nil {
		t.Fatalf("saveGroup failed: %v", err)
	}

	docks := []win.SolvedDock{
		{
			Dock: win.DockContainerConfig{
				ID:          "dock-orig",
				Name:        "主容器",
				TemplateID:  "main_right",
				AccountKeys: []string{"k1", "k2", "k3"},
				PrimaryKeys: []string{"k1"},
			},
			OuterRect: win.ComposeRect{X: 0, Y: 0, W: 1600, H: 900},
		},
	}
	cells := map[string]win.ClientCell{
		"k1": {PID: 101, Label: "大号"},
		"k2": {PID: 102, Label: "小号A"},
		"k3": {PID: 103, Label: "小号B"},
	}
	SetWebDocks(docks, cells, true, gid)

	// 脱离 102、103 形成两个分窗，验证继承 GroupID 与 Origin*，且 OtherDocks 原始容器排在最前
	d1, err := DetachWebDock("dock-orig", []uint32{102}, "分窗1", win.TargetRect{X: 100, Y: 100, W: 800, H: 500})
	if err != nil {
		t.Fatalf("DetachWebDock d1 failed: %v", err)
	}
	d2, err := DetachWebDock("dock-orig", []uint32{103}, "分窗2", win.TargetRect{X: 200, Y: 120, W: 800, H: 500})
	if err != nil {
		t.Fatalf("DetachWebDock d2 failed: %v", err)
	}

	stD1, ok := GetWebDockState(d1)
	if !ok || stD1.IsOrigin || stD1.OriginDockID != "dock-orig" || stD1.GroupID != gid {
		t.Fatalf("unexpected detached origin metadata: %+v", stD1)
	}
	// 稳定排序验证：dock-orig(IsOrigin=true) 应始终排在 d2 前面
	for i := 0; i < 10; i++ {
		st, _ := GetWebDockState(d1)
		if len(st.OtherDocks) != 2 || st.OtherDocks[0].ID != "dock-orig" || !st.OtherDocks[0].IsOrigin || st.OtherDocks[1].ID != d2 {
			t.Fatalf("peers order unstable on iter %d: %+v", i, st.OtherDocks)
		}
	}

	// 在线改名同步更新自身与衍生分窗的 OriginName
	if err := RenameWebDock("dock-orig", "主玩工作台"); err != nil {
		t.Fatalf("RenameWebDock failed: %v", err)
	}
	stD1, _ = GetWebDockState(d1)
	if stD1.OriginName != "主玩工作台" {
		t.Fatalf("expected OriginName updated to 主玩工作台, got %q", stD1.OriginName)
	}

	// 保存整组全部容器（应写回 3 个容器到 groups.json）
	cnt, err := SaveWebDockScope(d1, `{"dockId":"`+d1+`"}`, "group")
	if err != nil {
		t.Fatalf("SaveWebDockScope(group) failed: %v", err)
	}
	if cnt != 3 {
		t.Fatalf("expected 3 saved docks, got %d", cnt)
	}
	groups, err := loadGroups()
	if err != nil || len(groups) != 1 || len(groups[0].Docks) != 3 {
		t.Fatalf("expected 3 docks persisted in group, got err=%v groups=%+v", err, groups)
	}
	if groups[0].Docks[0].Name != "主玩工作台" || groups[0].Docks[0].W != 1100 {
		t.Fatalf("expected renamed & measured rect persisted, got %+v", groups[0].Docks[0])
	}
}

// dockHubCloseHarness 把容器枢纽的进程边界换成可观测的假实现。
type dockHubCloseHarness struct {
	mu        sync.Mutex
	stopped   []uint32 // webDockStopPIDFn 收到的 pid
	onExit    map[string]func()
	alive     map[uint32]bool
	syncCalls int
}

func (h *dockHubCloseHarness) install(t *testing.T) {
	t.Helper()
	oldLaunch, oldStop, oldStopAll := webDockLaunchFn, webDockStopFn, webDockStopAllFn
	oldMainWin, oldWinAlive, oldAlive, oldStopPID := webDockMainWinFn, webDockWindowAliveFn, webDockAliveFn, webDockStopPIDFn
	oldData := dataDirFn
	tmp := t.TempDir() // logf 写到这里，别混进用户真实的 log.txt
	dataDirFn = func() string { return tmp }
	h.alive = map[uint32]bool{}
	h.onExit = map[string]func(){}
	webDockLaunchFn = func(o win.WebDockProcessOpts) error {
		h.mu.Lock()
		h.onExit[o.DockID] = o.OnExit
		h.mu.Unlock()
		return nil
	}
	webDockStopFn = func(string) {}
	webDockStopAllFn = func() {}
	webDockMainWinFn = func(pid uint32) uintptr { return uintptr(1000 + pid) }
	webDockWindowAliveFn = func(uintptr, uint32) bool { return true }
	webDockAliveFn = func(pid uint32) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.alive[pid]
	}
	webDockStopPIDFn = func(pid uint32) {
		h.mu.Lock()
		h.stopped = append(h.stopped, pid)
		h.mu.Unlock()
	}
	t.Cleanup(func() {
		dataDirFn = oldData
		webDockLaunchFn, webDockStopFn, webDockStopAllFn = oldLaunch, oldStop, oldStopAll
		webDockMainWinFn, webDockWindowAliveFn, webDockAliveFn, webDockStopPIDFn = oldMainWin, oldWinAlive, oldAlive, oldStopPID
		DropAllWebDocks()
	})
}

func (h *dockHubCloseHarness) launch(t *testing.T) {
	t.Helper()
	setLocalServerURL("http://127.0.0.1:57396/")
	for _, pid := range []uint32{101, 102, 103} {
		h.alive[pid] = true
	}
	SetWebDocks([]win.SolvedDock{{
		Dock: win.DockContainerConfig{
			ID:          "dock-main",
			Name:        "主容器",
			AccountKeys: []string{"k1", "k2", "k3"},
		},
		OuterRect: win.ComposeRect{X: 0, Y: 0, W: 1600, H: 900},
	}}, map[string]win.ClientCell{
		"k1": {PID: 101, Label: "大号"},
		"k2": {PID: 102, Label: "小号A"},
		"k3": {PID: 103, Label: "小号B"},
	}, true, "")
	// 页面完成首次槽位同步
	if err := SaveWebDockSlots("dock-main", `{"cssW":800,"cssH":600,"slots":[{"pid":101,"visible":true,"x":0,"y":0,"w":400,"h":300}]}`); err != nil {
		t.Fatalf("SaveWebDockSlots failed: %v", err)
	}
}

// exit 模拟容器子进程退出（任何原因）；连带停止是各自一个协程，留一点时间落地。
func (h *dockHubCloseHarness) exit(t *testing.T, dockID string) {
	t.Helper()
	h.mu.Lock()
	fn := h.onExit[dockID]
	h.mu.Unlock()
	if fn == nil {
		t.Fatalf("容器 %s 没有登记退出回调", dockID)
	}
	fn()
	time.Sleep(80 * time.Millisecond)
}

func (h *dockHubCloseHarness) stoppedSnapshot() []uint32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]uint32(nil), h.stopped...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// 容器进程没了而登记还在（任务栏结束任务 / 任务管理器结束进程 / 宿主崩溃）：
// 按「关容器连带关游戏」收尾，并撤掉登记。
func TestWebDockProcessGoneWithoutAPICloseStopsGames(t *testing.T) {
	var h dockHubCloseHarness
	h.install(t)
	h.launch(t)

	h.exit(t, "dock-main")
	if got := h.stoppedSnapshot(); len(got) != 3 || got[0] != 101 || got[1] != 102 || got[2] != 103 {
		t.Fatalf("绕过接口关容器后应停止全部 3 个游戏，实际 %v", got)
	}
	if _, still := GetWebDockState("dock-main"); still {
		t.Fatal("容器登记应随子进程退出一起撤掉")
	}
}

// 走接口关的容器（页面 ✕ / 系统关闭转过来的请求）由接口自己停游戏，
// 子进程随后退出不能再停一遍，也不能在接口没要求停游戏时误停。
func TestWebDockProcessGoneAfterAPICloseDoesNotStopAgain(t *testing.T) {
	var h dockHubCloseHarness
	h.install(t)
	h.launch(t)

	if err := CloseWebDockContainer("dock-main", true); err != nil {
		t.Fatalf("CloseWebDockContainer failed: %v", err)
	}
	h.exit(t, "dock-main")
	if got := h.stoppedSnapshot(); len(got) != 3 {
		t.Fatalf("接口关闭应恰好各停一次，共 3 次，实际 %v", got)
	}

	// stopGames=false（只关窗口、游戏留着，比如保存启动组时容器被改回独立窗口之前）：进程退出后不补刀
	var h2 dockHubCloseHarness
	h2.install(t)
	h2.launch(t)
	if err := CloseWebDockContainer("dock-main", false); err != nil {
		t.Fatalf("CloseWebDockContainer(false) failed: %v", err)
	}
	h2.exit(t, "dock-main")
	if got := h2.stoppedSnapshot(); len(got) != 0 {
		t.Fatalf("接口没要求停游戏，进程退出后不该停，实际 %v", got)
	}
}

// 页面一次槽位都没同步过就退出 = 容器窗口没建起来就退了，不是用户关容器：不动游戏，登记保留。
func TestWebDockProcessGoneBeforeFirstSyncKeepsGames(t *testing.T) {
	var h dockHubCloseHarness
	h.install(t)
	for _, pid := range []uint32{101, 102, 103} {
		h.alive[pid] = true
	}
	setLocalServerURL("http://127.0.0.1:57396/")
	SetWebDocks([]win.SolvedDock{{
		Dock:      win.DockContainerConfig{ID: "dock-main", AccountKeys: []string{"k1", "k2", "k3"}},
		OuterRect: win.ComposeRect{X: 0, Y: 0, W: 1600, H: 900},
	}}, map[string]win.ClientCell{"k1": {PID: 101}, "k2": {PID: 102}, "k3": {PID: 103}}, true, "")

	h.exit(t, "dock-main")
	if got := h.stoppedSnapshot(); len(got) != 0 {
		t.Fatalf("容器窗口没建起来就退出，不该停游戏，实际 %v", got)
	}
	if _, ok := GetWebDockState("dock-main"); !ok {
		t.Fatal("这种情况下登记应保留")
	}
}

// 重新编排 / 全部停止会先清登记再结束旧进程：旧进程的退出回调不能把新一轮的游戏当成
// 「用户关了容器」停掉，更不能在全部停止之外多停一次。
func TestWebDockProcessGoneAfterDropAllIsIgnored(t *testing.T) {
	var h dockHubCloseHarness
	h.install(t)
	h.launch(t)

	h.mu.Lock()
	oldExit := h.onExit["dock-main"]
	h.mu.Unlock()

	// 模拟重新编排：清空后马上登记同 id 的新记录、拉起新进程
	DropAllWebDocks()
	h.launch(t)
	oldExit() // 旧进程这时候才退出
	if got := h.stoppedSnapshot(); len(got) != 0 {
		t.Fatalf("重新编排时旧容器的退出回调不该停游戏，实际 %v", got)
	}
	if st, ok := GetWebDockState("dock-main"); !ok || len(st.Slots) != 3 {
		t.Fatalf("新一轮的登记应完好，got ok=%v slots=%d", ok, len(st.Slots))
	}

	// 新进程自己退出才算数
	h.exit(t, "dock-main")
	if got := h.stoppedSnapshot(); len(got) != 3 {
		t.Fatalf("新一轮容器被关应停 3 个游戏，实际 %v", got)
	}
}

// 脱离出来的分窗走同一套：分窗进程没了，只停它自己带走的那一个游戏。
func TestWebDockProcessGoneForDetachedDockStopsOnlyItsGames(t *testing.T) {
	var h dockHubCloseHarness
	h.install(t)
	h.launch(t)

	newID, err := DetachWebDock("dock-main", []uint32{102}, "小号A独立", win.TargetRect{X: 50, Y: 50, W: 800, H: 500})
	if err != nil {
		t.Fatalf("DetachWebDock failed: %v", err)
	}
	h.exit(t, newID)
	if got := h.stoppedSnapshot(); len(got) != 1 || got[0] != 102 {
		t.Fatalf("分窗被关应只停 102，实际 %v", got)
	}
}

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

// dockExpectRect：页面 CSS 矩形换算到屏幕，和容器进程吸附窗口用的算法一致。
func TestDockExpectRect(t *testing.T) {
	vp := WebDockViewport{CssW: 1600, CssH: 960}
	client := win.TargetRect{X: 20, Y: 20, W: 2000, H: 1200} // 125% 缩放

	// (100, 40) 800x600 按 1.25 倍换算，再加上客户区原点
	got, ok := dockExpectRect(vp, client, WebDockSlotRect{PID: 1, Visible: true, X: 100, Y: 40, W: 800, H: 600})
	if !ok || got != (win.TargetRect{X: 145, Y: 70, W: 1000, H: 750}) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
	// 超出页面的部分钳制在客户区内
	got, ok = dockExpectRect(vp, client, WebDockSlotRect{PID: 1, Visible: true, X: 1500, Y: 900, W: 500, H: 500})
	if !ok || got != (win.TargetRect{X: 1895, Y: 1145, W: 125, H: 75}) {
		t.Fatalf("钳制到客户区: got %+v ok=%v", got, ok)
	}
	// 不可见 / 退化的矩形没有期望位置
	for _, s := range []WebDockSlotRect{
		{PID: 1, Visible: false, X: 100, Y: 40, W: 800, H: 600},
		{PID: 1, Visible: true, X: 0, Y: 0, W: 10, H: 10},
	} {
		if _, ok := dockExpectRect(vp, client, s); ok {
			t.Fatalf("%+v 不应有期望位置", s)
		}
	}
	// 页面尺寸还没报上来（0）时不能拿 0 去除
	if _, ok := dockExpectRect(WebDockViewport{}, client, WebDockSlotRect{Visible: true, X: 1, Y: 1, W: 800, H: 600}); ok {
		t.Fatal("页面尺寸没报上来时不应有期望位置")
	}
}

// 页面报了槽位矩形后，--ctl docks 给每个窗口标出期望位置；实测和期望对不上时给出偏移，
// 窗口叠在一起 / 空一格时能直接看出是谁没到位。
func TestListWebDocksReportsExpectAndDrift(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")
	oldClient := dockClientRectFn
	dockClientRectFn = func(string) (win.TargetRect, bool) { return win.TargetRect{X: 0, Y: 0, W: 1600, H: 900}, true }
	t.Cleanup(func() { dockClientRectFn = oldClient })

	// 页面 1600x900（和客户区一样大，不缩放）；pid 101 的格子 (8, 70) 600x820，pid 102 的格子 (1000, 70) 590x820
	if err := SaveWebDockSlots("dock-1", `{"cssW":1600,"cssH":900,"slots":[
		{"pid":101,"hwnd":1101,"visible":true,"x":8,"y":70,"w":600,"h":820},
		{"pid":102,"hwnd":1102,"visible":true,"x":1000,"y":70,"w":590,"h":820}]}`); err != nil {
		t.Fatal(err)
	}
	// pid 101 正好待在格子里；pid 102 被挤到 101 的格子上（两个窗口叠在一起）
	rects := map[uint32]win.TargetRect{
		101: {X: 8, Y: 70, W: 600, H: 820},
		102: {X: 8, Y: 70, W: 600, H: 820},
	}
	dockSlotRectFn = func(pid uint32) (win.TargetRect, bool) {
		r, ok := rects[pid]
		return r, ok
	}

	var dock1 map[string]any
	for _, d := range ListWebDocks() {
		if d["id"] == "dock-1" {
			dock1 = d
		}
	}
	slots, _ := dock1["slots"].([]map[string]any)
	if len(slots) != 2 {
		t.Fatalf("dock-1 应有 2 个槽位，实际 %d", len(slots))
	}
	expectOf := func(m map[string]any) win.TargetRect {
		e, _ := m["expect"].(map[string]any)
		return win.TargetRect{X: anyInt(e["x"]), Y: anyInt(e["y"]), W: anyInt(e["w"]), H: anyInt(e["h"])}
	}
	if exp := expectOf(slots[0]); exp != (win.TargetRect{X: 8, Y: 70, W: 600, H: 820}) {
		t.Fatalf("pid 101 期望位置不对: %+v", exp)
	}
	if drift, _ := slots[0]["drift"].(int); drift != 0 {
		t.Fatalf("pid 101 在格子里，偏移应为 0，实际 %d", drift)
	}
	if exp := expectOf(slots[1]); exp != (win.TargetRect{X: 1000, Y: 70, W: 590, H: 820}) {
		t.Fatalf("pid 102 期望位置不对: %+v", exp)
	}
	if drift, _ := slots[1]["drift"].(int); drift != 992 {
		t.Fatalf("pid 102 偏移应为 992（x 差 992 最大），实际 %d", drift)
	}

	// 文本输出：只有偏移超过 4px 的窗口标「偏移Npx」。
	// CLI 进程里拿到的是 JSON 解码后的结果（切片是 []any、数字是 float64），这里同样过一遍 JSON。
	raw, err := json.Marshal([]map[string]any{dock1})
	if err != nil {
		t.Fatal(err)
	}
	var decoded []any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	text := formatCtlDocks(decoded)
	if !strings.Contains(text, "#2 102 right 8,70 600x820 偏移992px") {
		t.Fatalf("应在 #2 上标出偏移，实际输出：\n%s", text)
	}
	if strings.Count(text, "偏移") != 1 {
		t.Fatalf("在格子里的窗口不应标偏移，实际输出：\n%s", text)
	}

	// 页面没报矩形的容器（dock-2）不报期望位置
	if err := SaveWebDockSlots("dock-nope", `{"cssW":1600,"cssH":900,"slots":[]}`); err == nil {
		t.Fatal("不存在的容器应报错")
	}
	if err := SaveWebDockSlots("dock-1", `not json`); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

// --ctl launch 的应答里带着账号名，输出前同样打码。
func TestPrintCtlResultMasksMessages(t *testing.T) {
	const msg = "已启动 2 个客户端：demo53580@example.com、小号 13800138000"
	want := "已启动 2 个客户端：de***@example.com、小号 138****8000"
	if got := printCtlResult("/api/groups/launch", "", map[string]any{"message": msg}); got != want {
		t.Fatalf("launch 应答打码后 = %q，期望 %q", got, want)
	}
	if got := printCtlResult("/api/ctl/close", "", map[string]any{"message": msg}); got != want {
		t.Fatalf("通用应答打码后 = %q，期望 %q", got, want)
	}
}
