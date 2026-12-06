package app

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	ID         string `json:"id"`
	Name       string `json:"name"`
	Count      int    `json:"count"`
	IsOrigin   bool   `json:"isOrigin"`
	OriginName string `json:"originName,omitempty"`
	CreatedSeq int64  `json:"createdSeq"`
}

// WebDockSlotRect 容器页上报的单个槽位矩形（CSS 像素，相对页面左上角）。
type WebDockSlotRect struct {
	PID     uint32  `json:"pid"`
	Visible bool    `json:"visible"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	W       float64 `json:"w"`
	H       float64 `json:"h"`
}

// WebDockViewport 容器页最近一次同步槽位时的页面尺寸和各槽位矩形。
type WebDockViewport struct {
	CssW  float64           `json:"cssW"`
	CssH  float64           `json:"cssH"`
	Slots []WebDockSlotRect `json:"slots"`
}

// WebDockRecord 单个 WebView2 单页容器的运行时状态。
type WebDockRecord struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	TemplateID string         `json:"templateId"`
	AutoSwap   bool           `json:"autoSwap"`
	OuterRect  win.TargetRect `json:"outerRect"`
	Slots      []WebDockSlot  `json:"slots"`
	// LayoutJSON 已保存的排列：启动组里记成自定义时的排列，或容器页点「保存」时写回来的。
	// 容器页重开时按它恢复。
	LayoutJSON string `json:"layoutJson,omitempty"`
	// LiveJSON 页面最新排列的内存快照（不落盘、不写回启动组），只给 --ctl docks 报区域用。
	// 手动调整在点「保存」之前只进这里，不能冲掉 LayoutJSON。
	LiveJSON string `json:"-"`
	// Viewport 页面最近一次同步的槽位矩形（只存内存）：--ctl docks 用它算期望位置和偏移。
	Viewport  WebDockViewport `json:"-"`
	MergeHint string          `json:"mergeHint,omitempty"` // 刚合入的目标区域提示：center/left/right/top/bottom
	Version   int64           `json:"version"`
	// GroupID 是哪套启动组拉起的；手工脱离出来的分窗也继承源容器 GroupID 以便整组保存。
	GroupID string `json:"groupId,omitempty"`
	// IsOrigin 标记是否为启动组原始容器（false 表示从其他容器脱离出的分窗）。
	IsOrigin     bool   `json:"isOrigin"`
	OriginDockID string `json:"originDockId,omitempty"`
	OriginName   string `json:"originName,omitempty"`
	CreatedSeq   int64  `json:"createdSeq"`
	// Preset 容器预设：auto/top/right/dual/grid/custom；空 = auto。
	Preset string `json:"preset,omitempty"`
	// CmdSeq 已下发给容器页的命令序号；Cmd 是最近一条命令的 JSON
	//（容器页轮询 /api/dock/state 时看到新的 seq 就执行）。
	CmdSeq int64  `json:"cmdSeq"`
	Cmd    string `json:"cmd,omitempty"`
}

// WebDockStateView 前端轮询 GET /api/dock/state 返回的完整视图。
type WebDockStateView struct {
	WebDockRecord
	OtherDocks      []WebDockPeer `json:"otherDocks"`
	AutoEnterActive bool          `json:"autoEnterActive"`
}

var (
	localServerURL atomic.Value // string

	dockHubMu   sync.RWMutex
	dockRecords = map[string]*WebDockRecord{}
	dockSeq     atomic.Int64

	dockSyncMu      sync.Mutex
	dockPendingSync = map[string]bool{}
	dockSyncedCh    chan struct{}

	// 测试替身（默认接真实 win 层与客户端停止函数）
	webDockLaunchFn      = win.LaunchWebDockProcess
	webDockStopFn        = win.StopWebDockProcess
	webDockStopAllFn     = win.StopAllWebDockProcesses
	webDockMainWinFn     = win.MainWindowOfPID
	webDockWindowAliveFn = win.WindowUsableForDock
	webDockWindowRectFn  = win.WebDockWindowRect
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
// groupID 记下这批容器是哪套启动组拉起的（手工脱离 / 与组无关时传空）。
func SetWebDocks(docks []win.SolvedDock, cellsByKey map[string]win.ClientCell, autoSwap bool, groupID string) {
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
			GroupID:    groupID,
			IsOrigin:   true,
			CreatedSeq: dockSeq.Add(1),
			Preset:     normalizePresetID(sd.Dock.Preset, sd.Dock.TemplateID),
		}
		// 记住的排列原样带给容器页，首帧就能恢复上次的侧边栏 / 槽位分配
		if lj := sd.Dock.LayoutJSON; lj != "" {
			rec.LayoutJSON = lj
		}
		dockRecords[rec.ID] = rec
		toLaunch = append(toLaunch, cloneWebDockRecord(rec))
	}
	dockHubMu.Unlock()

	resetWebDockFirstSync(toLaunch)

	for _, rec := range toLaunch {
		launchWebDockRecord(rec)
	}
}

func resetWebDockFirstSync(recs []WebDockRecord) {
	dockSyncMu.Lock()
	defer dockSyncMu.Unlock()
	dockPendingSync = make(map[string]bool, len(recs))
	for _, r := range recs {
		dockPendingSync[r.ID] = true
	}
	if len(dockPendingSync) == 0 {
		dockSyncedCh = nil
		return
	}
	dockSyncedCh = make(chan struct{})
}

func markWebDockSynced(dockID string) {
	dockSyncMu.Lock()
	defer dockSyncMu.Unlock()
	if !dockPendingSync[dockID] {
		return
	}
	delete(dockPendingSync, dockID)
	if len(dockPendingSync) == 0 && dockSyncedCh != nil {
		close(dockSyncedCh)
		dockSyncedCh = nil
	}
}

// waitWebDocksFirstSync 等待本批 WebView2 容器首次完成槽位同步，避免窗口还在创建或刚移动时抢点自动进入。
func waitWebDocksFirstSync(timeout time.Duration) bool {
	dockSyncMu.Lock()
	if len(dockPendingSync) == 0 || dockSyncedCh == nil {
		dockSyncMu.Unlock()
		return true
	}
	ch := dockSyncedCh
	dockSyncMu.Unlock()

	if timeout <= 0 {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

func buildWebDockSlots(sd win.SolvedDock, cellsByKey map[string]win.ClientCell) []WebDockSlot {
	// 主位直接按容器配置判定，不再信 Compose 求解结果——
	// 求解器会把主账号塞进角落、让非主账号占最大区域。
	// 配了 PrimaryKeys 就看键在不在里面；没配就第一个槽位是主位。
	primaryKeys := make(map[string]bool, len(sd.Dock.PrimaryKeys))
	for _, k := range sd.Dock.PrimaryKeys {
		primaryKeys[k] = true
	}
	useKeys := len(primaryKeys) > 0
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
		isPrimary := false
		if useKeys {
			isPrimary = primaryKeys[key]
		} else if len(slots) == 0 {
			isPrimary = true
		}
		slots = append(slots, WebDockSlot{
			PID:        cell.PID,
			HWND:       uint64(h),
			AccountKey: key,
			Label:      label,
			IsPrimary:  isPrimary,
			Alive:      true,
		})
	}
	return slots
}

func cloneWebDockRecord(r *WebDockRecord) WebDockRecord {
	cp := *r
	cp.Slots = append([]WebDockSlot(nil), r.Slots...)
	cp.Viewport.Slots = append([]WebDockSlotRect(nil), r.Viewport.Slots...)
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
	// 记下登记里的那一份：子进程退出时靠「它还在不在」分辨是不是绕过接口关的容器。
	dockHubMu.RLock()
	live := dockRecords[rec.ID]
	dockHubMu.RUnlock()
	if err := webDockLaunchFn(win.WebDockProcessOpts{
		DockID:   rec.ID,
		URL:      u,
		Title:    rec.Name,
		X:        rec.OuterRect.X,
		Y:        rec.OuterRect.Y,
		W:        w,
		H:        h,
		DataRoot: dataDir(),
		OnExit:   func() { onWebDockProcessGone(live) },
	}); err != nil {
		logf("WebView2 容器[%s] 拉起失败: %v", rec.ID, err)
	}
}

// onWebDockProcessGone 容器子进程退出了，而它的登记记录还在。
//
// 走接口关容器（页面 ✕、系统关闭转过来的请求）都是先删记录再结束进程，所以「进程没了、
// 记录还在」只可能是绕过接口的关闭：任务栏「结束任务」、任务管理器结束进程、宿主崩溃。
// 一律按「关容器连带关游戏」收尾——容器没了以后，里面的游戏只是一排无边框小窗。
//
// 两种情况不算：登记已经被删或换成了新一轮的记录（指针对不上）；页面一次槽位都没同步过
// 就退出的（容器窗口没建起来就退了，见 resetWebDockFirstSync）。
func onWebDockProcessGone(rec *WebDockRecord) {
	if rec == nil {
		return
	}
	dockSyncMu.Lock()
	neverSynced := dockPendingSync[rec.ID]
	dockSyncMu.Unlock()

	dockHubMu.Lock()
	cur, ok := dockRecords[rec.ID]
	if !ok || cur != rec || neverSynced {
		dockHubMu.Unlock()
		return
	}
	pids := make([]uint32, 0, len(cur.Slots))
	for _, sl := range cur.Slots {
		if sl.PID != 0 {
			pids = append(pids, sl.PID)
		}
	}
	name := cur.Name
	delete(dockRecords, rec.ID)
	dockHubMu.Unlock()

	if len(pids) == 0 {
		return
	}
	logf("容器「%s」的窗口已被关闭，已一并停止其中的 %d 个游戏", name, len(pids))
	for _, pid := range pids {
		go webDockStopPIDFn(pid)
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
			WebDockRecord:   cloneWebDockRecord(rec),
			OtherDocks:      peers,
			AutoEnterActive: isAutoEnterActive(),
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
		WebDockRecord:   cloneWebDockRecord(rec),
		OtherDocks:      buildWebDockPeersLocked(dockID),
		AutoEnterActive: isAutoEnterActive(),
	}, true
}

func buildWebDockPeersLocked(dockID string) []WebDockPeer {
	peers := make([]WebDockPeer, 0, len(dockRecords))
	for id, other := range dockRecords {
		if id == dockID || len(other.Slots) == 0 {
			continue
		}
		peers = append(peers, WebDockPeer{
			ID:         other.ID,
			Name:       other.Name,
			Count:      len(other.Slots),
			IsOrigin:   other.IsOrigin,
			OriginName: other.OriginName,
			CreatedSeq: other.CreatedSeq,
		})
	}
	// 稳定排序：原始容器优先，其后按创建顺序、ID 排序，避免 Go map 遍历导致合并菜单上下跳动。
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].IsOrigin != peers[j].IsOrigin {
			return peers[i].IsOrigin
		}
		if peers[i].CreatedSeq != peers[j].CreatedSeq {
			return peers[i].CreatedSeq < peers[j].CreatedSeq
		}
		return peers[i].ID < peers[j].ID
	})
	return peers
}

// SaveWebDockLayout 接收容器页发来的排列 JSON。
// persist=true（容器页点「保存」）：这是要记住的排列——记录与启动组里的 Preset 都归为
// custom（记录不跟着改的话，页面下一次轮询会把这次调整当成「预设被外部改了」重排回去）。
// persist=false（拖动中、自动切主位、预设重排）：只更新内存快照 LiveJSON，
// --ctl docks 靠它报每个窗口的区域；不碰已保存的排列，也不写回启动组。
// 超过 64KB 的布局直接忽略（只记日志，页面是 fire-and-forget，不报错）。
func SaveWebDockLayout(dockID, layoutJSON string, persist bool) error {
	if len(layoutJSON) > dockLayoutJSONLimit {
		logf("容器 %s 的布局 JSON 超过 %dKB，已忽略", dockID, dockLayoutJSONLimit>>10)
		return nil
	}
	dockHubMu.Lock()
	rec, ok := dockRecords[dockID]
	if !ok {
		dockHubMu.Unlock()
		return fmt.Errorf("容器 %s 不存在", dockID)
	}
	rec.LiveJSON = layoutJSON
	if persist {
		rec.LayoutJSON = layoutJSON
		rec.Preset = "custom"
	}
	groupID := rec.GroupID
	dockHubMu.Unlock()

	if persist && groupID != "" {
		writeBackDockLayout(groupID, dockID, layoutJSON, "custom")
	}
	return nil
}

// RenameWebDock 重命名运行中的容器；若其它分窗源自该容器，同步刷新其 OriginName。
func RenameWebDock(dockID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("容器名称不能为空")
	}
	dockHubMu.Lock()
	defer dockHubMu.Unlock()
	rec, ok := dockRecords[dockID]
	if !ok {
		return fmt.Errorf("容器 %s 不存在", dockID)
	}
	rec.Name = name
	rec.Version = dockSeq.Add(1)
	for _, other := range dockRecords {
		if other.OriginDockID == dockID {
			other.OriginName = name
			other.Version = dockSeq.Add(1)
		}
	}
	return nil
}

func dockRecordToConfig(rec WebDockRecord, layoutJSON string, existing *win.DockContainerConfig) win.DockContainerConfig {
	rect := rec.OuterRect
	if measured, ok := webDockWindowRectFn(rec.ID); ok && measured.W >= 320 && measured.H >= 240 {
		rect = measured
	}
	keys := make([]string, 0, len(rec.Slots))
	pKeys := make([]string, 0, 2)
	for _, sl := range rec.Slots {
		if sl.AccountKey == "" {
			continue
		}
		keys = append(keys, sl.AccountKey)
		if sl.IsPrimary {
			pKeys = append(pKeys, sl.AccountKey)
		}
	}
	cfg := win.DockContainerConfig{
		ID:            rec.ID,
		Name:          rec.Name,
		Monitor:       "custom",
		X:             rect.X,
		Y:             rect.Y,
		W:             rect.W,
		H:             rect.H,
		TemplateID:    rec.TemplateID,
		AutoSwapFocus: rec.AutoSwap,
		Preset:        "custom",
		LayoutJSON:    layoutJSON,
		PrimaryKeys:   pKeys,
		AccountKeys:   keys,
	}
	if existing != nil {
		cfg.ComposeDSL = existing.ComposeDSL
		cfg.PrimaryAspect = existing.PrimaryAspect
		cfg.AuxAspect = existing.AuxAspect
	}
	return cfg
}

// SaveWebDockScope 按指定范围保存容器布局、名称、窗口归属及外框位置回启动组：
// scope="single" 仅保存当前容器（分窗则追加到启动组并从同组其它容器摘除重复账号）；
// scope="group"  保存同启动组内全部在线容器及其窗口。
func SaveWebDockScope(dockID, layoutJSON, scope string) (int, error) {
	if len(layoutJSON) > dockLayoutJSONLimit {
		return 0, fmt.Errorf("容器布局 JSON 超过上限")
	}
	if scope != "group" {
		scope = "single"
	}

	dockHubMu.Lock()
	rec, ok := dockRecords[dockID]
	if !ok {
		dockHubMu.Unlock()
		return 0, fmt.Errorf("容器 %s 不存在", dockID)
	}
	if layoutJSON != "" {
		rec.LiveJSON = layoutJSON
		rec.LayoutJSON = layoutJSON
	} else if rec.LiveJSON != "" {
		rec.LayoutJSON = rec.LiveJSON
	}
	rec.Preset = "custom"
	groupID := rec.GroupID

	var targets []WebDockRecord
	if scope == "group" && groupID != "" {
		for _, r := range dockRecords {
			if r.GroupID != groupID || len(r.Slots) == 0 {
				continue
			}
			if r.ID != dockID && r.LiveJSON != "" {
				r.LayoutJSON = r.LiveJSON
			}
			r.Preset = "custom"
			targets = append(targets, cloneWebDockRecord(r))
		}
		sort.Slice(targets, func(i, j int) bool {
			if targets[i].IsOrigin != targets[j].IsOrigin {
				return targets[i].IsOrigin
			}
			if targets[i].CreatedSeq != targets[j].CreatedSeq {
				return targets[i].CreatedSeq < targets[j].CreatedSeq
			}
			return targets[i].ID < targets[j].ID
		})
	} else {
		targets = []WebDockRecord{cloneWebDockRecord(rec)}
	}
	dockHubMu.Unlock()

	if groupID == "" {
		return len(targets), nil
	}

	groupsMu.Lock()
	defer groupsMu.Unlock()
	list, err := loadGroups()
	if err != nil {
		return 0, err
	}
	updated := false
	for gi := range list {
		if list[gi].ID != groupID {
			continue
		}
		byID := make(map[string]win.DockContainerConfig, len(list[gi].Docks))
		for _, d := range list[gi].Docks {
			byID[d.ID] = d
		}
		if scope == "group" {
			nextDocks := make([]win.DockContainerConfig, 0, len(targets))
			for _, t := range targets {
				ex, has := byID[t.ID]
				var exPtr *win.DockContainerConfig
				if has {
					exPtr = &ex
				}
				nextDocks = append(nextDocks, dockRecordToConfig(t, t.LayoutJSON, exPtr))
			}
			list[gi].Docks = nextDocks
		} else {
			t := targets[0]
			ex, has := byID[t.ID]
			var exPtr *win.DockContainerConfig
			if has {
				exPtr = &ex
			}
			cfg := dockRecordToConfig(t, t.LayoutJSON, exPtr)
			moved := make(map[string]bool, len(cfg.AccountKeys))
			for _, k := range cfg.AccountKeys {
				moved[k] = true
			}
			replaced := false
			nextDocks := make([]win.DockContainerConfig, 0, len(list[gi].Docks)+1)
			for _, d := range list[gi].Docks {
				if d.ID == cfg.ID {
					nextDocks = append(nextDocks, cfg)
					replaced = true
					continue
				}
				kept := make([]string, 0, len(d.AccountKeys))
				for _, k := range d.AccountKeys {
					if !moved[k] {
						kept = append(kept, k)
					}
				}
				d.AccountKeys = kept
				if len(d.AccountKeys) > 0 {
					nextDocks = append(nextDocks, d)
				}
			}
			if !replaced {
				nextDocks = append(nextDocks, cfg)
			}
			list[gi].Docks = nextDocks
		}
		updated = true
		break
	}
	if updated {
		if err := saveGroups(list); err != nil {
			return 0, err
		}
	}
	return len(targets), nil
}

// SaveWebDockSlots 记下容器页最近一次同步的槽位矩形（只存内存，不落盘）：--ctl docks
// 拿它算每个窗口的期望位置和偏移，窗口叠在一起 / 空一格时能直接看出是谁没到位。
func SaveWebDockSlots(dockID, viewportJSON string) error {
	if len(viewportJSON) > dockLayoutJSONLimit {
		return nil
	}
	var vp WebDockViewport
	if err := json.Unmarshal([]byte(viewportJSON), &vp); err != nil {
		return fmt.Errorf("槽位矩形不是合法 JSON")
	}
	if len(vp.Slots) > 64 {
		vp.Slots = vp.Slots[:64]
	}
	dockHubMu.Lock()
	defer dockHubMu.Unlock()
	rec, ok := dockRecords[dockID]
	if !ok {
		return fmt.Errorf("容器 %s 不存在", dockID)
	}
	rec.Viewport = vp
	markWebDockSynced(dockID)
	return nil
}

// writeBackDockLayout 把容器的预设 / 排列写回启动组：磁盘上同 id 的容器改
// LayoutJSON 与 Preset（保存手动排列时 preset 传 "custom"——自定义过的排列
// 不再是预设；切换预设时传新预设、layoutJSON 传空串）。
func writeBackDockLayout(groupID, dockID, layoutJSON, preset string) {
	updateGroupDock(groupID, dockID, func(_ *LaunchGroup, d *win.DockContainerConfig) bool {
		d.LayoutJSON = layoutJSON
		d.Preset = preset
		return true
	})
}

// updateGroupDock 读出启动组，改其中同 id 的那个容器，再落盘（mutate 返回
// false = 没改动）。找不到组 / 容器就什么都不写；落盘失败只记日志，不返回
// 错误（页面是 fire-and-forget）。
func updateGroupDock(groupID, dockID string, mutate func(g *LaunchGroup, d *win.DockContainerConfig) bool) {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	list, err := loadGroups()
	if err != nil {
		if !os.IsNotExist(err) {
			logf("读取启动组失败，容器 %s 的设置未写回: %v", dockID, err)
		}
		return
	}
	changed := false
	for gi := range list {
		if list[gi].ID != groupID {
			continue
		}
		for di := range list[gi].Docks {
			if list[gi].Docks[di].ID != dockID {
				continue
			}
			if mutate(&list[gi], &list[gi].Docks[di]) {
				changed = true
			}
		}
	}
	if !changed {
		return
	}
	if err := saveGroups(list); err != nil {
		logf("容器 %s 的设置写回启动组失败: %v", dockID, err)
	}
}

// SetWebDockAutoSwap 改容器「自动切主位」开关：记在容器记录上（页面每次
// 重建排列都以它为准），容器是启动组拉起来的就写回启动组——组级开关和这个
// 容器自己的开关一起改，下次启动才是同一个值（两边是「或」的关系）。
func SetWebDockAutoSwap(dockID string, on bool) error {
	dockHubMu.Lock()
	rec, ok := dockRecords[dockID]
	if !ok {
		dockHubMu.Unlock()
		return fmt.Errorf("容器 %s 不存在", dockID)
	}
	rec.AutoSwap = on
	groupID := rec.GroupID
	dockHubMu.Unlock()

	if groupID != "" {
		updateGroupDock(groupID, dockID, func(g *LaunchGroup, d *win.DockContainerConfig) bool {
			g.AutoSwapFocus = on
			d.AutoSwapFocus = on
			return true
		})
	}
	return nil
}

// SetWebDockPreset 改容器预设：清掉记住的排列（预设重排不再沿用自定义布局）；
// 容器是启动组拉起来的就同步写回启动组（对应容器的 Preset / LayoutJSON）。
// 只接受内置预设 auto/top/right/dual/grid——custom 不允许从这里设，
// custom 由页面手动调整排列后自动产生（SaveWebDockLayout 的写回路径）。
func SetWebDockPreset(dockID, preset string) error {
	switch preset {
	case "auto", "top", "right", "dual", "grid":
	default:
		return fmt.Errorf("预设只认 auto/top/right/dual/grid：%q", preset)
	}
	dockHubMu.Lock()
	rec, ok := dockRecords[dockID]
	if !ok {
		dockHubMu.Unlock()
		return fmt.Errorf("容器 %s 不存在", dockID)
	}
	rec.Preset = preset
	rec.LayoutJSON = ""
	rec.LiveJSON = ""
	rec.Version = dockSeq.Add(1)
	groupID := rec.GroupID
	dockHubMu.Unlock()

	if groupID != "" {
		writeBackDockLayout(groupID, dockID, "", preset)
	}
	return nil
}

// SendWebDockCommand 给容器页下发一条命令：cmd 序列化成 JSON 存进记录，
// CmdSeq 递增。容器页轮询 /api/dock/state 时看到新的 seq 就执行。
func SendWebDockCommand(dockID string, cmd any) error {
	b, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("命令序列化失败: %w", err)
	}
	dockHubMu.Lock()
	defer dockHubMu.Unlock()
	rec, ok := dockRecords[dockID]
	if !ok {
		return fmt.Errorf("容器 %s 不存在", dockID)
	}
	rec.Cmd = string(b)
	rec.CmdSeq++
	return nil
}

// WebDockIDsOfGroup 某套启动组当前活着的容器 id（按 id 排序）。
func WebDockIDsOfGroup(groupID string) []string {
	if groupID == "" {
		return nil
	}
	dockHubMu.RLock()
	defer dockHubMu.RUnlock()
	ids := make([]string, 0, len(dockRecords))
	for id, rec := range dockRecords {
		if rec.GroupID == groupID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// closeRemovedGroupDocks 组保存成功后，把"不再属于这组"的容器连同里面的游戏一起收掉：
//   - 组整体改回非容器模式（!groupDockEnabled）；
//   - 或者容器被删掉 / 换了 id（id 不在 g.Docks 里）。
//
// 页面上的 ✕「关闭容器」已经传 stopGames: true，这里补的是保存路径。
func closeRemovedGroupDocks(g LaunchGroup) {
	if g.ID == "" {
		return
	}
	valid := make(map[string]bool, len(g.Docks))
	for _, d := range g.Docks {
		valid[d.ID] = true
	}
	for _, id := range WebDockIDsOfGroup(g.ID) {
		if groupDockEnabled(g) && valid[id] {
			continue
		}
		if err := CloseWebDockContainer(id, true); err != nil {
			logf("启动组 %s 关闭容器 %s 失败: %v", g.Name, id, err)
			continue
		}
		logf("启动组 %s 已关闭容器 %s，已一并停止其中的游戏", g.Name, id)
	}
}

// dockSlotRectFn / dockWinRectFn 测试替身：默认接真实 win 层的取矩形函数。
var (
	dockSlotRectFn = func(pid uint32) (win.TargetRect, bool) {
		r, _, ok := win.WindowRectOfPID(pid)
		return r, ok
	}
	dockWinRectFn = win.WebDockWindowRect
	// 容器客户区（页面就铺在这块上面）：把页面矩形换算成屏幕坐标的基准
	dockClientRectFn = win.WebDockClientRect
)

// dockExpectRect 页面上报的槽位 CSS 矩形 → 屏幕物理矩形。算法与容器进程吸附窗口时一致
// （按客户区 / 页面尺寸分别缩放，再钳制在客户区内）；不可见的、退化成 20px 以内的
// 矩形没有期望位置。
func dockExpectRect(vp WebDockViewport, client win.TargetRect, s WebDockSlotRect) (win.TargetRect, bool) {
	if !s.Visible || vp.CssW < 100 || vp.CssH < 100 || client.W <= 0 || client.H <= 0 || s.W <= 20 || s.H <= 20 {
		return win.TargetRect{}, false
	}
	clamp := func(v, lo, hi int) int {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	sx := float64(client.W) / vp.CssW
	sy := float64(client.H) / vp.CssH
	l := clamp(int(math.Round(s.X*sx)), 0, client.W)
	t := clamp(int(math.Round(s.Y*sy)), 0, client.H)
	r := clamp(int(math.Round((s.X+s.W)*sx)), 0, client.W)
	b := clamp(int(math.Round((s.Y+s.H)*sy)), 0, client.H)
	if r-l <= 20 || b-t <= 20 {
		return win.TargetRect{}, false
	}
	return win.TargetRect{X: client.X + l, Y: client.Y + t, W: r - l, H: b - t}, true
}

// rectDriftPx 两个矩形 x / y / 宽 / 高 四项差值里最大的那个绝对值（像素）。
func rectDriftPx(a, b win.TargetRect) int {
	abs := func(v int) int {
		if v < 0 {
			return -v
		}
		return v
	}
	d := abs(a.X - b.X)
	for _, v := range []int{abs(a.Y - b.Y), abs(a.W - b.W), abs(a.H - b.H)} {
		if v > d {
			d = v
		}
	}
	return d
}

// ListWebDocks 给 --ctl docks 用的容器清单：静态记录 + 实测窗口矩形，按容器 id 排序。
func ListWebDocks() []map[string]any {
	dockHubMu.RLock()
	ids := make([]string, 0, len(dockRecords))
	clones := make(map[string]WebDockRecord, len(dockRecords))
	for id, rec := range dockRecords {
		ids = append(ids, id)
		clones[id] = cloneWebDockRecord(rec)
	}
	dockHubMu.RUnlock()
	sort.Strings(ids)

	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		rec := clones[id]
		item := map[string]any{
			"id":         rec.ID,
			"name":       rec.Name,
			"groupId":    rec.GroupID,
			"preset":     rec.Preset,
			"cmdSeq":     rec.CmdSeq,
			"layoutJson": rec.LayoutJSON,
			"outerRect": map[string]any{
				"x": rec.OuterRect.X, "y": rec.OuterRect.Y, "w": rec.OuterRect.W, "h": rec.OuterRect.H,
			},
		}
		// 实测窗口矩形拿不到给 null：容器进程刚被杀掉是常态
		if r, ok := dockWinRectFn(rec.ID); ok {
			item["winRect"] = map[string]any{"x": r.X, "y": r.Y, "w": r.W, "h": r.H}
		} else {
			item["winRect"] = nil
		}
		// 页面的实时排列（手动调整过、还没保存的就是它；没调整过时为空）
		item["liveJson"] = rec.LiveJSON
		// 区域优先看页面的最新快照；预设排列没保存过也能报出来
		zones := dockSlotZones(rec.LiveJSON)
		if len(zones) == 0 {
			zones = dockSlotZones(rec.LayoutJSON)
		}
		// 期望位置 = 页面上报的矩形换算到屏幕；偏移 = 实测和期望差的最大值（像素）
		client, hasClient := dockClientRectFn(rec.ID)
		vp := rec.Viewport
		slots := make([]map[string]any, 0, len(rec.Slots))
		for _, sl := range rec.Slots {
			entry := map[string]any{
				"pid":        sl.PID,
				"hwnd":       sl.HWND,
				"accountKey": sl.AccountKey,
				"label":      sl.Label,
				"isPrimary":  sl.IsPrimary,
				"alive":      sl.Alive,
				"zone":       zones[sl.PID],
			}
			measured, hasMeasured := dockSlotRectFn(sl.PID)
			if hasMeasured {
				entry["rect"] = map[string]any{"x": measured.X, "y": measured.Y, "w": measured.W, "h": measured.H}
			} else {
				entry["rect"] = nil
			}
			if hasClient {
				for i := range vp.Slots {
					if vs := &vp.Slots[i]; vs.PID == sl.PID {
						if ex, ok := dockExpectRect(vp, client, *vs); ok {
							entry["expect"] = map[string]any{"x": ex.X, "y": ex.Y, "w": ex.W, "h": ex.H}
							if hasMeasured {
								entry["drift"] = rectDriftPx(measured, ex)
							}
						}
						break
					}
				}
			}
			slots = append(slots, entry)
		}
		item["slots"] = slots
		out = append(out, item)
	}
	return out
}

// dockSlotZones 从容器布局 JSON 里解析每个 pid 的区域：
// centerSlots → "center"；sidebars.<side>.slots → 该 side。
// 解析不了或没出现的 pid 拿到空串。
func dockSlotZones(layoutJSON string) map[uint32]string {
	zones := map[uint32]string{}
	if layoutJSON == "" {
		return zones
	}
	var layout struct {
		CenterSlots []struct {
			PID uint32 `json:"pid"`
		} `json:"centerSlots"`
		Sidebars map[string]struct {
			Slots []struct {
				PID uint32 `json:"pid"`
			} `json:"slots"`
		} `json:"sidebars"`
	}
	if err := json.Unmarshal([]byte(layoutJSON), &layout); err != nil {
		return zones
	}
	for _, sl := range layout.CenterSlots {
		if sl.PID != 0 {
			zones[sl.PID] = "center"
		}
	}
	for side, pane := range layout.Sidebars {
		for _, sl := range pane.Slots {
			if sl.PID != 0 {
				zones[sl.PID] = side
			}
		}
	}
	return zones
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
	originID := src.OriginDockID
	originName := src.OriginName
	if src.IsOrigin || originID == "" {
		originID = src.ID
		originName = src.Name
	}
	newRec := &WebDockRecord{
		ID:           newID,
		Name:         title,
		TemplateID:   "grid",
		AutoSwap:     src.AutoSwap,
		OuterRect:    rect,
		Slots:        moved,
		Version:      dockSeq.Add(1),
		GroupID:      src.GroupID,
		IsOrigin:     false,
		OriginDockID: originID,
		OriginName:   originName,
		CreatedSeq:   dockSeq.Add(1),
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
	name := ""
	if ok {
		name = rec.Name
		for _, sl := range rec.Slots {
			if sl.PID != 0 {
				pids = append(pids, sl.PID)
			}
		}
		// 先删登记再结束进程：onWebDockProcessGone 靠「登记还在」识别绕过接口的关闭。
		delete(dockRecords, dockID)
	}
	dockHubMu.Unlock()

	webDockStopFn(dockID)
	if stopGames {
		if len(pids) > 0 {
			logf("容器「%s」已关闭，已一并停止其中的 %d 个游戏", name, len(pids))
		}
		for _, pid := range pids {
			go webDockStopPIDFn(pid)
		}
	}
	return nil
}

// DropAllWebDocks 关闭所有 WebView2 容器子进程并清空注册表。
func DropAllWebDocks() {
	// 先清登记再结束进程：反过来的话，进程退出时登记还在，会被 onWebDockProcessGone
	// 当成用户关了容器——重新编排（SetWebDocks）和「全部停止」都会走到这里。
	dockHubMu.Lock()
	dockRecords = map[string]*WebDockRecord{}
	dockHubMu.Unlock()
	webDockStopAllFn()
}
