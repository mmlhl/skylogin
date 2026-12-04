package app

import (
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"

	"skylogin/internal/win"
)

// WebDockSlot 容器内的一个游戏槽位（与前端 DockSlotItem 对齐）。
type WebDockSlot struct {
	PID        uint32 `json:"pid"`
	HWND       uint64 `json:"hwnd"`
	AccountKey string `json:"accountKey"`
	Label      string `json:"label"`
	IsPrimary  bool   `json:"isPrimary"`
	Alive      bool   `json:"alive"`
}

// WebDockPeer 容器摘要，供“合并回已有容器”下拉菜单展示。
type WebDockPeer struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// WebDockRecord 单个 WebView2 单页容器的运行时状态。
type WebDockRecord struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	TemplateID string         `json:"templateId"`
	AutoSwap   bool           `json:"autoSwap"`
	OuterRect  win.TargetRect `json:"outerRect"`
	Slots      []WebDockSlot  `json:"slots"`
	LayoutJSON string         `json:"layoutJson,omitempty"`
	MergeHint  string         `json:"mergeHint,omitempty"` // 刚合入的目标区域提示：center/left/right/top/bottom
	Version    int64          `json:"version"`
}

// WebDockStateView 前端轮询 GET /api/dock/state 返回的完整视图。
type WebDockStateView struct {
	WebDockRecord
	OtherDocks []WebDockPeer `json:"otherDocks"`
}

var (
	localServerURL atomic.Value // string

	dockHubMu   sync.RWMutex
	dockRecords = map[string]*WebDockRecord{}
	dockSeq     atomic.Int64

	// 测试替身（默认接真实 win 层与客户端停止函数）
	webDockLaunchFn      = win.LaunchWebDockProcess
	webDockStopFn        = win.StopWebDockProcess
	webDockStopAllFn     = win.StopAllWebDockProcesses
	webDockMainWinFn     = win.MainWindowOfPID
	webDockWindowAliveFn = win.WindowUsableForDock
	webDockAliveFn       = func(pid uint32) bool { return arrangeAliveFn(pid) }
	webDockStopPIDFn     = func(pid uint32) { stopClientByPID(pid) }
)

// setLocalServerURL 记录本地 HTTP 服务根地址，供拉起 --dock-window 子进程时拼装页面 URL。
func setLocalServerURL(u string) {
	localServerURL.Store(u)
}

func getLocalServerURL() string {
	v, _ := localServerURL.Load().(string)
	return v
}

func dockPageURL(dockID string) string {
	base := getLocalServerURL()
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s?mode=dock&dockId=%s", base, url.QueryEscape(dockID))
}

// SetWebDocks 注册本次多容器编排结果，并拉起对应的 WebView2 单页容器子进程。
func SetWebDocks(docks []win.SolvedDock, cellsByKey map[string]win.ClientCell, autoSwap bool) {
	DropAllWebDocks()
	if len(docks) == 0 {
		return
	}

	toLaunch := make([]WebDockRecord, 0, len(docks))
	dockHubMu.Lock()
	for _, sd := range docks {
		slots := buildWebDockSlots(sd, cellsByKey)
		if len(slots) == 0 {
			continue
		}
		name := sd.Dock.Name
		if name == "" {
			name = sd.Dock.ID
		}
		rec := &WebDockRecord{
			ID:         sd.Dock.ID,
			Name:       name,
			TemplateID: sd.Dock.TemplateID,
			AutoSwap:   autoSwap,
			OuterRect:  win.TargetRect{X: sd.OuterRect.X, Y: sd.OuterRect.Y, W: sd.OuterRect.W, H: sd.OuterRect.H},
			Slots:      slots,
			Version:    dockSeq.Add(1),
		}
		dockRecords[rec.ID] = rec
		toLaunch = append(toLaunch, cloneWebDockRecord(rec))
	}
	dockHubMu.Unlock()

	for _, rec := range toLaunch {
		launchWebDockRecord(rec)
	}
}

func buildWebDockSlots(sd win.SolvedDock, cellsByKey map[string]win.ClientCell) []WebDockSlot {
	solvedBy := make(map[string]win.SolvedWindowRect, len(sd.Windows))
	for _, w := range sd.Windows {
		solvedBy[w.AccountKey] = w
	}
	slots := make([]WebDockSlot, 0, len(sd.Dock.AccountKeys))
	for _, key := range sd.Dock.AccountKeys {
		cell, ok := cellsByKey[key]
		if !ok || cell.PID == 0 {
			continue
		}
		h := webDockMainWinFn(cell.PID)
		if h == 0 {
			continue
		}
		label := cell.Label
		if label == "" {
			label = key
		}
		wr := solvedBy[key]
		slots = append(slots, WebDockSlot{
			PID:        cell.PID,
			HWND:       uint64(h),
			AccountKey: key,
			Label:      label,
			IsPrimary:  wr.IsPrimary,
			Alive:      true,
		})
	}
	return slots
}

func cloneWebDockRecord(r *WebDockRecord) WebDockRecord {
	cp := *r
	cp.Slots = append([]WebDockSlot(nil), r.Slots...)
	return cp
}

func launchWebDockRecord(rec WebDockRecord) {
	u := dockPageURL(rec.ID)
	if u == "" {
		logf("WebView2 容器[%s] 跳过拉起：本地 HTTP 服务地址尚未就绪", rec.ID)
		return
	}
	w, h := rec.OuterRect.W, rec.OuterRect.H
	if w < 480 {
		w = 1280
	}
	if h < 320 {
		h = 760
	}
	if err := webDockLaunchFn(win.WebDockProcessOpts{
		DockID:   rec.ID,
		URL:      u,
		Title:    rec.Name,
		X:        rec.OuterRect.X,
		Y:        rec.OuterRect.Y,
		W:        w,
		H:        h,
		DataRoot: dataDir(),
	}); err != nil {
		logf("WebView2 容器[%s] 拉起失败: %v", rec.ID, err)
	}
}

// GetWebDockState 返回指定容器的实时状态与其它可合并容器列表。
// 当全部槽位的进程和 HWND 均存活时走 RLock 快路径，避免高频轮询触发全桌面 EnumWindows。
func GetWebDockState(dockID string) (WebDockStateView, bool) {
	dockHubMu.RLock()
	rec, ok := dockRecords[dockID]
	if !ok {
		dockHubMu.RUnlock()
		return WebDockStateView{}, false
	}
	fastValid := true
	for _, sl := range rec.Slots {
		if sl.PID == 0 || !webDockAliveFn(sl.PID) || sl.HWND == 0 || !webDockWindowAliveFn(uintptr(sl.HWND), sl.PID) {
			fastValid = false
			break
		}
	}
	if fastValid {
		peers := buildWebDockPeersLocked(dockID)
		view := WebDockStateView{
			WebDockRecord: cloneWebDockRecord(rec),
			OtherDocks:    peers,
		}
		dockHubMu.RUnlock()
		return view, true
	}
	dockHubMu.RUnlock()

	dockHubMu.Lock()
	defer dockHubMu.Unlock()

	rec, ok = dockRecords[dockID]
	if !ok {
		return WebDockStateView{}, false
	}

	// 仅在有槽位退出或 HWND 失效时刷新并重建存活列表，变化时递增 Version 通知前端同步
	changed := false
	aliveSlots := rec.Slots[:0]
	for _, sl := range rec.Slots {
		if sl.PID == 0 || !webDockAliveFn(sl.PID) {
			changed = true
			continue
		}
		if sl.HWND == 0 || !webDockWindowAliveFn(uintptr(sl.HWND), sl.PID) {
			if h := webDockMainWinFn(sl.PID); h != 0 && uint64(h) != sl.HWND {
				sl.HWND = uint64(h)
				changed = true
			}
		}
		sl.Alive = true
		aliveSlots = append(aliveSlots, sl)
	}
	rec.Slots = aliveSlots
	if changed {
		rec.Version = dockSeq.Add(1)
	}

	return WebDockStateView{
		WebDockRecord: cloneWebDockRecord(rec),
		OtherDocks:    buildWebDockPeersLocked(dockID),
	}, true
}

func buildWebDockPeersLocked(dockID string) []WebDockPeer {
	peers := make([]WebDockPeer, 0, len(dockRecords))
	for id, other := range dockRecords {
		if id == dockID || len(other.Slots) == 0 {
			continue
		}
		peers = append(peers, WebDockPeer{
			ID:    other.ID,
			Name:  other.Name,
			Count: len(other.Slots),
		})
	}
	return peers
}

// SaveWebDockLayout 持久化前端侧边栏展开/收起/宽高/槽位分配 JSON。
func SaveWebDockLayout(dockID, layoutJSON string) error {
	dockHubMu.Lock()
	defer dockHubMu.Unlock()
	rec, ok := dockRecords[dockID]
	if !ok {
		return fmt.Errorf("容器 %s 不存在", dockID)
	}
	rec.LayoutJSON = layoutJSON
	return nil
}

// DetachWebDock 从源容器摘出指定 PID，新建独立 WebView2 容器窗口。
func DetachWebDock(sourceDockID string, pids []uint32, title string, rect win.TargetRect) (string, error) {
	if len(pids) == 0 {
		return "", fmt.Errorf("未指定要脱离的窗口")
	}
	want := make(map[uint32]bool, len(pids))
	for _, pid := range pids {
		want[pid] = true
	}

	dockHubMu.Lock()
	src, ok := dockRecords[sourceDockID]
	if !ok {
		dockHubMu.Unlock()
		return "", fmt.Errorf("源容器 %s 不存在", sourceDockID)
	}
	var moved []WebDockSlot
	var kept []WebDockSlot
	for _, sl := range src.Slots {
		if want[sl.PID] {
			sl.IsPrimary = len(moved) == 0
			moved = append(moved, sl)
		} else {
			kept = append(kept, sl)
		}
	}
	if len(moved) == 0 {
		dockHubMu.Unlock()
		return "", fmt.Errorf("源容器中未找到目标窗口")
	}
	src.Slots = kept
	src.Version = dockSeq.Add(1)
	srcEmpty := len(kept) == 0
	if srcEmpty {
		delete(dockRecords, sourceDockID)
	}

	newID := fmt.Sprintf("dock-detach-%d", dockSeq.Add(1))
	if title == "" {
		if len(moved) == 1 {
			title = moved[0].Label
		} else {
			title = fmt.Sprintf("%s · 独立窗(%d)", src.Name, len(moved))
		}
	}
	if rect.W <= 0 {
		rect.W = 960
	}
	if rect.H <= 0 {
		rect.H = 600
	}
	newRec := &WebDockRecord{
		ID:         newID,
		Name:       title,
		TemplateID: "grid",
		AutoSwap:   src.AutoSwap,
		OuterRect:  rect,
		Slots:      moved,
		Version:    dockSeq.Add(1),
	}
	dockRecords[newID] = newRec
	cp := cloneWebDockRecord(newRec)
	dockHubMu.Unlock()

	if srcEmpty {
		webDockStopFn(sourceDockID)
	}
	launchWebDockRecord(cp)
	return newID, nil
}

// MergeWebDock 将源容器的全部槽位合入目标容器，并关闭源容器子进程。
func MergeWebDock(sourceDockID, targetDockID, targetSide string) error {
	if sourceDockID == targetDockID {
		return fmt.Errorf("不能合并到自身")
	}
	dockHubMu.Lock()
	src, okS := dockRecords[sourceDockID]
	dst, okD := dockRecords[targetDockID]
	if !okS || !okD {
		dockHubMu.Unlock()
		return fmt.Errorf("源容器或目标容器不存在")
	}
	existing := make(map[uint32]bool, len(dst.Slots))
	for _, sl := range dst.Slots {
		existing[sl.PID] = true
	}
	for _, sl := range src.Slots {
		if !existing[sl.PID] {
			sl.IsPrimary = false
			dst.Slots = append(dst.Slots, sl)
			existing[sl.PID] = true
		}
	}
	if targetSide != "" {
		dst.MergeHint = targetSide
	}
	dst.Version = dockSeq.Add(1)
	delete(dockRecords, sourceDockID)
	dockHubMu.Unlock()

	webDockStopFn(sourceDockID)
	return nil
}

// CloseWebDockGame 从容器摘除并停止某个游戏客户端；若容器已空则关闭容器进程。
func CloseWebDockGame(dockID string, pid uint32) error {
	if pid == 0 {
		return fmt.Errorf("无效 PID")
	}
	dockHubMu.Lock()
	rec, ok := dockRecords[dockID]
	empty := false
	if ok {
		kept := rec.Slots[:0]
		for _, sl := range rec.Slots {
			if sl.PID != pid {
				kept = append(kept, sl)
			}
		}
		rec.Slots = kept
		rec.Version = dockSeq.Add(1)
		if len(rec.Slots) == 0 {
			delete(dockRecords, dockID)
			empty = true
		}
	}
	dockHubMu.Unlock()

	go webDockStopPIDFn(pid)
	if empty {
		webDockStopFn(dockID)
	}
	return nil
}

// CloseWebDockContainer 关闭整个容器窗口；stopGames=true 时连同内部游戏一起停止。
func CloseWebDockContainer(dockID string, stopGames bool) error {
	dockHubMu.Lock()
	rec, ok := dockRecords[dockID]
	var pids []uint32
	if ok {
		for _, sl := range rec.Slots {
			if sl.PID != 0 {
				pids = append(pids, sl.PID)
			}
		}
		delete(dockRecords, dockID)
	}
	dockHubMu.Unlock()

	webDockStopFn(dockID)
	if stopGames {
		for _, pid := range pids {
			go webDockStopPIDFn(pid)
		}
	}
	return nil
}

// DropAllWebDocks 关闭所有 WebView2 容器子进程并清空注册表。
func DropAllWebDocks() {
	webDockStopAllFn()
	dockHubMu.Lock()
	dockRecords = map[string]*WebDockRecord{}
	dockHubMu.Unlock()
}
