package app

import (
	"testing"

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
