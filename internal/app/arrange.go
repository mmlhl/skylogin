package app

// 窗口排列服务：把正在运行的客户端窗口按网格铺到主屏工作区。
//
// 网格只用正方形的（2×2 / 3×3 / 4×4）：16:9 的屏幕均分成 n×n，
// 每格恰好还是 16:9，游戏画面不变形。两个窗口就是四分屏占两格。

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"skylogin/internal/fever"
	"skylogin/internal/win"
)

// runningPids 按启动顺序返回活着的客户端 pid（网格按这个顺序填充）。
func runningPids() []uint32 {
	clientsMu.Lock()
	type entry struct {
		pid uint32
		seq int64
	}
	list := make([]entry, 0, len(runningByAccount))
	for _, pid := range runningByAccount {
		if pid == 0 || !arrangeAliveFn(pid) {
			continue
		}
		seq := int64(0)
		if s := clients[pid]; s != nil {
			seq = s.seq
		}
		list = append(list, entry{pid: pid, seq: seq})
	}
	clientsMu.Unlock()

	sort.Slice(list, func(i, j int) bool { return list[i].seq < list[j].seq })
	pids := make([]uint32, len(list))
	for i, e := range list {
		pids[i] = e.pid
	}
	return pids
}

// arrangeClients 立即把现有客户端窗口排进网格。
// w/h > 0 时用自定义窗口尺寸，否则每格 = 工作区均分。
// 顺带把每个窗口标题改成「序号 · 账号名」，不然一排窗口全叫"光遇"。
func arrangeClients(cols, rows, w, h int) (string, error) {
	pids := runningPids()
	if len(pids) == 0 {
		return "", fmt.Errorf("没有正在运行的客户端")
	}
	if win.CountClientWindows(pids) == 0 {
		return "", fmt.Errorf("客户端窗口还没出现（游戏可能还在启动）")
	}

	// pid → 账号显示名（窗口标题用）
	cells := clientCells()

	moved := win.ArrangeByGrid(cells, cols, rows, w, h)
	if moved == 0 {
		return "", fmt.Errorf("窗口没排动：全屏切不回窗口模式（详见日志）或权限不足")
	}
	// 容器边框开着：排完立刻套框（标签、序号与排列一致）
	wrapFramesFor(pids)
	msg := fmt.Sprintf("已把 %d 个客户端按 %d×%d 排列", moved, cols, rows)
	if w > 0 && h > 0 {
		msg += fmt.Sprintf("（窗口 %d×%d）", w, h)
	}
	return msg, nil
}

// clientCells 按启动顺序返回活着的客户端名单（整批排列和渐进排列共用）。
func clientCells() []win.ClientCell {
	pids := runningPids()
	labels := clientLabels()
	cells := make([]win.ClientCell, len(pids))
	for i, pid := range pids {
		cells[i] = win.ClientCell{PID: pid, Label: labels[pid]}
	}
	return cells
}

// clientLabels 返回 pid → 账号显示名（排列窗口标题和监控墙标签共用）。
func clientLabels() map[uint32]string {
	labels := map[uint32]string{}
	if accs, err := loadAccounts(); err == nil {
		clientsMu.Lock()
		for _, a := range accs {
			if pid, ok := runningByAccount[accountKey(a)]; ok && arrangeAliveFn(pid) {
				labels[pid] = displayLabelOf(a)
			}
		}
		clientsMu.Unlock()
	}
	return labels
}

// arrangeRects 下一批要按"记录的位置"摆的矩形（空 = 按排列方式算）。
//
// 用全局 + 互斥而不是参数透传：排列是后台协程干的，它从启动那一刻起
// 就不知道自己是哪套组拉起来的；这里跟 nextFullscreen 是同一个套路，
// 都是"拉起前置位、排列时取走"。
var (
	arrangeRectsMu sync.Mutex
	arrangeRects   []win.TargetRect
)

func setArrangeRects(r []win.TargetRect) {
	arrangeRectsMu.Lock()
	arrangeRects = r
	arrangeRectsMu.Unlock()
}

func takeArrangeRects() []win.TargetRect {
	arrangeRectsMu.Lock()
	defer arrangeRectsMu.Unlock()
	r := arrangeRects
	arrangeRects = nil
	return r
}

var (
	arrangeAliveFn               = fever.ProcessAlive
	arrangeCountWindowsFn        = win.CountClientWindows
	arrangeByRectsProgressFn     = win.ArrangeByRectsWithOptions
	progressiveArrangeProgressFn = win.ProgressiveArrangeWithOptions
	arrangeAutoOpenWallFn        = autoOpenWall
	arrangeWrapFramesFn          = wrapFramesFor
)

// arrangeWhenReady 多开后渐进排列：客户端窗口出一个摆一个（MainWindowOfPID != 0 且尺寸稳定），
// 不等全部客户端签票或自动进入收尾，与自动进入统一队列“一边摆一边点击”并发推进；
// 首个窗口就位后立即通过 sync.Once 提前拉起监控墙，收尾再兜底确认一次。
// mode = "cascade" 级联堆叠（文件窗式），"fullscreen" 全屏（不排窗口，仅在出窗后开监控墙）；
// "rects" 按记录的位置摆（矩形由 setArrangeRects 预置）；"tile"/空 = 网格平铺。
func arrangeWhenReady(cols, rows, w, h int, mode string) {
	generation := groupLaunchGeneration.Load()
	originalCells := clientCells()
	originalPIDs := make([]uint32, len(originalCells))
	for i, c := range originalCells {
		originalPIDs[i] = c.PID
	}
	pendingRects := takeArrangeRects()
	go func() {
		// 排列结束（或早期开墙时）释放批次闸门；放在 defer 里确保任何提前退出都不挂死等待方。
		defer releaseAutoEnterBatch()

		var wallOnce sync.Once
		var wallOpened atomic.Bool
		var wallWg sync.WaitGroup
		openEarlyWall := func() {
			wallOnce.Do(func() {
				if groupLaunchGeneration.Load() != generation {
					return
				}
				if len(liveArrangementCells(originalCells, generation, groupLaunchGeneration.Load(), arrangeAliveFn)) == 0 {
					return
				}
				wallOpened.Store(true)
				wallWg.Add(1)
				go func() {
					defer wallWg.Done()
					hostMu.Lock()
					defer hostMu.Unlock()
					if groupLaunchGeneration.Load() == generation &&
						len(liveArrangementCells(originalCells, generation, groupLaunchGeneration.Load(), arrangeAliveFn)) > 0 {
						arrangeAutoOpenWallFn()
					}
				}()
				releaseAutoEnterBatch()
			})
		}
		// 兜底开墙：若前面没有窗口提前触发开墙（例如 0 窗落位或全屏等待提前结束），收尾时再确认一次。
		defer func() {
			wallWg.Wait()
			if !wallOpened.Load() && groupLaunchGeneration.Load() == generation {
				hostMu.Lock()
				if len(liveArrangementCells(originalCells, generation, groupLaunchGeneration.Load(), arrangeAliveFn)) > 0 {
					arrangeAutoOpenWallFn()
				}
				hostMu.Unlock()
			}
		}()

		if len(originalCells) == 0 {
			return
		}

		// 闪退检测旁路运行，绝不阻塞窗口渐进摆放与早期开墙。
		go watchLaunchCrashes(originalCells, generation)

		if mode == "fullscreen" {
			// 全屏模式不摆几何，等首个窗口出现后尽快打开监控墙。
			deadline := time.Now().Add(3 * time.Minute)
			for time.Now().Before(deadline) {
				if groupLaunchGeneration.Load() != generation {
					return
				}
				if len(liveArrangementCells(originalCells, generation, groupLaunchGeneration.Load(), arrangeAliveFn)) == 0 {
					return
				}
				if arrangeCountWindowsFn(originalPIDs) >= 1 {
					break
				}
				time.Sleep(400 * time.Millisecond)
			}
			time.Sleep(1500 * time.Millisecond)
			if groupLaunchGeneration.Load() == generation {
				openEarlyWall()
			}
			return
		}

		waitStart := time.Now()
		recordWindowSlots(originalCells)
		opts := win.ProgressiveOptions{
			StillValid: func() bool { return groupLaunchGeneration.Load() == generation },
			Alive:      arrangeAliveFn,
			OnPlaced: func(slot int, cell win.ClientCell, hwnd uintptr, placed int) {
				// 每个窗口一落位就贴合套框：等整批排完再套，中间这段时间
				// 先到位的窗口是"带系统标题栏的裸窗"，用户会看到一波跳变；
				// 而且框要按游戏窗的最终矩形算外框，越早套越不会错位。
				if win.FramesEnabledNow() {
					arrangeWrapFramesFn([]uint32{cell.PID})
				}
				if placed >= 1 {
					openEarlyWall()
				}
			},
		}

		finalMoved := 0
		if len(pendingRects) >= len(originalCells) {
			finalMoved = arrangeByRectsProgressFn(originalCells, pendingRects[:len(originalCells)], opts)
		} else {
			finalMoved = progressiveArrangeProgressFn(originalCells, mode, cols, rows, w, h, opts)
		}

		if groupLaunchGeneration.Load() != generation {
			return
		}
		if finalMoved == 0 {
			logf("自动排列失败: 窗口没排动（全屏切不回窗口模式或权限不足），详见上面的诊断")
			return
		}
		logf("自动排列: %d/%d 个客户端已就位（用时 %.1f 秒）", finalMoved, len(originalCells), time.Since(waitStart).Seconds())
		live := liveArrangementCells(originalCells, generation, groupLaunchGeneration.Load(), arrangeAliveFn)
		pids := make([]uint32, len(live))
		for i, c := range live {
			pids[i] = c.PID
		}
		arrangeWrapFramesFn(pids)
	}()
}

// watchLaunchCrashes 在后台旁路巡检启动期是否发生未出票即退出的闪退，不阻塞窗口摆放与开墙。
func watchLaunchCrashes(originalCells []win.ClientCell, generation uint64) {
	if len(originalCells) == 0 {
		return
	}
	nameByPID := make(map[uint32]string, len(originalCells))
	keyByPID := make(map[uint32]string, len(originalCells))
	batch := make([]uint32, 0, len(originalCells))
	clientsMu.Lock()
	for _, c := range originalCells {
		if c.PID == 0 {
			continue
		}
		nameByPID[c.PID] = c.Label
		if s := clients[c.PID]; s != nil && s.acc != nil {
			keyByPID[c.PID] = accountKey(*s.acc)
		}
		batch = append(batch, c.PID)
	}
	clientsMu.Unlock()
	type crashedItem struct {
		name string
		key  string
	}
	var crashed []crashedItem
	softDeadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(softDeadline) {
		time.Sleep(500 * time.Millisecond)
		if groupLaunchGeneration.Load() != generation || len(batch) == 0 {
			break
		}
		st := batchStatus(batch)
		pending := 0
		var aliveBatch []uint32
		for _, c := range st {
			alive := c.Alive || arrangeAliveFn(c.PID)
			if alive {
				aliveBatch = append(aliveBatch, c.PID)
				if !c.TicketSent {
					pending++
				}
				continue
			}
			if !c.TicketSent {
				name := c.Name
				if name == "" {
					name = nameByPID[c.PID]
				}
				if name != "" {
					crashed = append(crashed, crashedItem{name: name, key: keyByPID[c.PID]})
				}
			}
		}
		batch = aliveBatch
		if pending == 0 || len(batch) == 0 {
			break
		}
	}
	if len(crashed) > 0 && groupLaunchGeneration.Load() == generation {
		// 给原地自动补启（retryDelay=3s）留出恢复时间，已成功补回的账号不误报闪退弹窗。
		time.Sleep(retryDelay + 2*time.Second)
		var stillDown []string
		for _, item := range crashed {
			if item.key != "" && accountRunning(item.key) {
				continue
			}
			stillDown = append(stillDown, item.name)
		}
		if len(stillDown) > 0 && groupLaunchGeneration.Load() == generation {
			setLaunchAlert("有客户端闪退",
				fmt.Sprintf("以下客户端在启动期间退出了：%s。系统已尝试原地补启但仍未存活，可能因镜像被占用、显存不足或凭证异常。"+
					"你可以直接单独重新启动这些账号，无需停止其他正在运行的客户端。",
					strings.Join(dedupeStrings(stillDown), "、")))
		}
	}
}

// liveArrangementCells 只允许原批次当前仍活着的窗口；世代变化后旧任务立即失效。
func liveArrangementCells(cells []win.ClientCell, generation, current uint64, alive func(uint32) bool) []win.ClientCell {
	if generation != current {
		return nil
	}
	out := make([]win.ClientCell, 0, len(cells))
	for _, c := range cells {
		if alive(c.PID) {
			out = append(out, c)
		}
	}
	return out
}

// liveBatchPids 从批次状态里挑出还活着的 pid。
func liveBatchPids(st []BatchClientStatus) []uint32 {
	out := make([]uint32, 0, len(st))
	for _, c := range st {
		if c.Alive {
			out = append(out, c.PID)
		}
	}
	return out
}

// dedupeStrings 保序去重。
func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// autoOpenWall 多开（2 个及以上）时自动打开监控墙：窗口一多就有遮挡，
// 监控墙是主要的查看与切换方式。
func autoOpenWall() {
	// 组级开关：有的用户就是不想让墙挡在游戏前面
	if skipAutoWall.Load() {
		return
	}
	if !win.WallOpen() && len(runningPids()) >= 2 {
		if _, err := ToggleWall(); err != nil {
			logf("自动打开监控墙失败: %v", err)
			return
		}
		// 以前只看 ToggleWall 的返回值就报"已打开"，可窗口可能根本没建出来。
		// 这里再确认一次，没起来就明确记一笔（自动进入前还会再试）。
		for i := 0; i < 20 && !win.WallOpen(); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if win.WallOpen() {
			syncWallPassthrough()
			logf("已自动打开监控墙")
		} else {
			logf("自动打开监控墙：调用了但墙没起来，稍后自动进入会再试一次")
		}
	}
}
