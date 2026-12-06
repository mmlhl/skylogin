package app

import (
	"sort"
	"sync"
	"testing"
	"time"

	"skylogin/internal/win"
)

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
