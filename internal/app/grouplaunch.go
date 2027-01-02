package app

// 启动组先校验，再停旧进程、同时拉起新客户端，最后只排列本批的窗口成员。
// 位置记录必须沿用记录时的物理屏幕基准，不能被普通保存操作刷新。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"skylogin/internal/device"
	"skylogin/internal/fever"
	"skylogin/internal/win"
)

// 旧多开入口仍使用这个开关；组批次在排列闭包中捕获自己的开墙偏好。
var skipAutoWall atomic.Bool

// 只有真正启动成功的组才推进世代，旧排列回调不能替后来关闭开墙的组打开监控墙。
var groupLaunchGeneration atomic.Uint64

// groupLaunchPlan 的账号都是本次启动副本，不把组覆盖写回账号文件。
type groupLaunchPlan struct {
	picked     []Account
	rects      []win.TargetRect
	useRects   bool
	missing    int
	disabled   int
	rectReason string
	zorders    map[string]int
}

func groupAccountSettings(a Account, g LaunchGroup, s GroupSlot) Account {
	if g.DefMode != "" {
		a.QualityMode = g.DefMode
	}
	if g.DefFps > 0 {
		a.QualityFps = g.DefFps
	}
	// 旧组的全屏布局同时表达组级全屏默认；成员和独立的组显示设置仍可覆盖。
	if g.Layout == "fullscreen" {
		a.DisplayMode = "fullscreen"
	}
	if g.DefDisp != "" {
		a.DisplayMode = g.DefDisp
	}
	// 窗口形态优先于布局名与组级显示：window_mode = fullscreen 的组，
	// 成员一律按全屏启动（单个成员仍可在下面用 Display 覆盖）。
	if g.WindowMode == "fullscreen" {
		a.DisplayMode = "fullscreen"
	}
	if s.Mode != "" {
		a.QualityMode = s.Mode
	}
	if s.Fps > 0 {
		a.QualityFps = s.Fps
	}
	if s.Display != "" {
		a.DisplayMode = s.Display
	}
	// 组里单独指定了"这个号要不要自动进入"就覆盖账号自己的设置
	if s.AutoEnter != nil {
		a.AutoEnter = s.AutoEnter
	}
	if a.DisplayMode == "" {
		a.DisplayMode = "windowed"
	}
	return a
}

func planGroupLaunch(g LaunchGroup, byKey map[string]Account, screenW, screenH int) groupLaunchPlan {
	p := groupLaunchPlan{zorders: make(map[string]int)}
	allHaveRect, anyRect, windowed := true, false, 0
	for _, s := range g.Slots {
		if s.Disabled {
			p.disabled++
			continue
		}
		a, ok := byKey[s.AccountKey]
		if !ok {
			p.missing++
			continue
		}
		a = groupAccountSettings(a, g, s)
		// 组总开关关掉时，成员开关与账号自己的设置全部作废：统一指向 false，
		// scheduleAutoEnter 才会走"不允许 → 跳过"分支，不会为任何成员起自动进入。
		// 组总开关开着且成员未显式关闭（s.AutoEnter == nil，在启动组界面显示为已勾选）时，
		// 明确设为 true，避免回退读取全局 multiAutoEnter=false 导致启动组自动进入失效。
		if g.AutoEnterOff {
			off := false
			a.AutoEnter = &off
		} else if s.AutoEnter == nil {
			on := true
			a.AutoEnter = &on
		}
		p.picked = append(p.picked, a)
		p.zorders[accountKey(a)] = s.ZOrder
		p.rects = append(p.rects, win.TargetRect{X: s.X, Y: s.Y, W: s.W, H: s.H, ZOrder: s.ZOrder})
		// 全屏成员不接受位置排列，也不应让其他窗口的有效位置失效。
		if a.DisplayMode == "fullscreen" {
			continue
		}
		windowed++
		anyRect = anyRect || s.HasRect
		if !s.HasRect || s.W <= 0 || s.H <= 0 {
			allHaveRect = false
		}
	}
	sameScreen := screenW > 0 && screenH > 0 && g.ScreenW == screenW && g.ScreenH == screenH
	p.useRects = windowed > 0 && allHaveRect && sameScreen
	if anyRect && !p.useRects {
		if !sameScreen {
			p.rectReason = "屏幕分辨率和记录时不一样或缺少记录基准"
		} else {
			p.rectReason = "部分启用成员没有有效位置"
		}
	}
	if !p.useRects {
		p.rects = nil
	}
	return p
}

// stopGroupClients 保留停止前的 PID 快照：stopAccount 会先删注册表，不能拿表空当作进程退出。
func stopGroupClients(ids map[string]uint32, stop func(string) error, alive func(uint32) bool, sleep func(time.Duration)) error {
	for id := range ids {
		if err := stop(id); err != nil {
			logf("停止 %s 失败: %v", id, err)
		}
	}
	for attempt := 0; attempt < 60; attempt++ {
		pending := false
		for _, pid := range ids {
			if pid != 0 && alive(pid) {
				pending = true
				break
			}
		}
		if !pending {
			if len(ids) > 0 {
				sleep(200 * time.Millisecond)
			}
			return nil
		}
		sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("还有旧客户端未能及时退出，请稍等一下再重试")
}

func stopAllClients() error {
	clientsMu.Lock()
	ids := make(map[string]uint32, len(runningByAccount))
	for id, pid := range runningByAccount {
		ids[id] = pid
	}
	clientsMu.Unlock()
	if err := stopGroupClients(ids, stopAccount, fever.ProcessAlive, time.Sleep); err != nil {
		return err
	}
	// 全部客户端都停了：主位轮换控制器、多容器索引、容器框都是"这一批"的状态，
	// 留着会让下一批启动时按上一批的槽位换位、或跟新框抢同一个游戏窗口。
	dropAllDocks()
	win.DropAllFrames()
	cleanupLingeringMirrorChildren()
	return nil
}

// cleanupLingeringMirrorChildren 清理镜像目录里残留的浏览器和崩溃上报子进程，
// 防止 StopFirst 刚杀完主进程后子进程仍占着镜像目录文件锁。
func cleanupLingeringMirrorChildren() {
	exe := resolveSkyPath()
	if exe == "" {
		return
	}
	root := fever.MirrorRoot(exe, loadConfig().MirrorDir)
	if root == "" {
		return
	}
	rootPrefix := strings.ToLower(filepath.Clean(root)) + string(filepath.Separator)

	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	killed := 0
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		name := windows.UTF16ToString(entry.ExeFile[:])
		if !strings.EqualFold(name, shimBrowserName) &&
			!strings.EqualFold(name, shimRealName) &&
			!strings.EqualFold(name, "UniCrashReporter.exe") {
			continue
		}
		path := processImagePath(entry.ProcessID)
		if path == "" || !strings.HasPrefix(strings.ToLower(path), rootPrefix) {
			continue
		}
		if h, oerr := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, entry.ProcessID); oerr == nil {
			_ = windows.TerminateProcess(h, 1)
			_, _ = windows.WaitForSingleObject(h, 500)
			_ = windows.CloseHandle(h)
			killed++
			logf("已清理残留镜像子进程: %s（pid=%d）", name, entry.ProcessID)
		}
	}
	if killed > 0 {
		time.Sleep(200 * time.Millisecond)
	}
}

func processImagePath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

// groupBatchOps 把进程与网络边界集中起来，回归测试不需要启动游戏或访问真实数据。
type groupBatchOps struct {
	precheck func([]Account) ([]Account, []string, []string, int)
	before   func() error
	prepare  func(Account) (string, error)
	start    func(Account, string, string, string, int64) error
}

// 凭证刷新可能保存整个账号，必须只传原账号，不能把组的临时画质覆盖一起落盘。
func precheckGroupAccounts(picked []Account, originals map[string]Account, dev *device.ClientProfile) ([]Account, []string, []string, int) {
	accounts := make([]Account, 0, len(picked))
	for _, a := range picked {
		if original, ok := originals[accountKey(a)]; ok {
			accounts = append(accounts, original)
		}
	}
	return precheckLaunchable(accounts, dev)
}

func executeGroupBatch(plan groupLaunchPlan, ops groupBatchOps) ([]Account, error) {
	return executeGroupBatchWithSkip(plan, ops, false)
}

func executeGroupBatchWithSkip(plan groupLaunchPlan, ops groupBatchOps, skipFailed bool) ([]Account, error) {
	picked, tickets, channels, unverified := ops.precheck(plan.picked)
	if len(picked) == 0 {
		var failed []string
		for _, a := range plan.picked {
			failed = append(failed, displayName(a))
		}
		reason := "凭证校验未通过，请先检查这些账号"
		if unverified > 0 {
			reason = "网络或 DNS 异常，暂时无法确认凭证"
		}
		return nil, fmt.Errorf("%s：%s；尚未停止现有客户端", reason, strings.Join(failed, "、"))
	}
	if len(picked) != len(plan.picked) && !skipFailed {
		kept := make(map[string]bool, len(picked))
		for i, a := range picked {
			kept[accountKey(a)] = true
			if i < len(tickets) && i < len(channels) && tickets[i] != "" {
				storeFreshPrecheck(a, precheckOutcome{acc: a, ticket: tickets[i], channel: channels[i], keep: true, credState: "ok"}, time.Now())
			}
		}
		var failed []string
		for _, a := range plan.picked {
			if !kept[accountKey(a)] {
				failed = append(failed, displayName(a))
			}
		}
		reason := "凭证校验未通过，请先检查这些账号"
		if unverified > 0 {
			reason = "网络或 DNS 异常，暂时无法确认凭证"
		}
		return nil, &PartialPrecheckError{
			Failed:     failed,
			ValidCount: len(picked),
			TotalCount: len(plan.picked),
			Unverified: unverified,
			Message:    fmt.Sprintf("%s：%s；尚未停止现有客户端", reason, strings.Join(failed, "、")),
		}
	}
	if len(tickets) != len(picked) || len(channels) != len(picked) {
		return nil, fmt.Errorf("启动组预检结果不完整；尚未停止现有客户端")
	}
	// 刷新凭证可能重新读出账号原设置；只恢复本次设置，保留刷新后的凭证。
	settings := make(map[string]Account, len(plan.picked))
	for _, a := range plan.picked {
		settings[accountKey(a)] = a
	}
	for i := range picked {
		a := settings[accountKey(picked[i])]
		picked[i].QualityMode, picked[i].QualityFps, picked[i].DisplayMode, picked[i].AutoEnter = a.QualityMode, a.QualityFps, a.DisplayMode, a.AutoEnter
	}
	// 保护 StopFirst 空窗期和批量建镜像期间不被 watchMirrors 误删新镜像。
	preparingMirrors.Add(1)
	defer preparingMirrors.Add(-1)
	if err := ops.before(); err != nil {
		return nil, err
	}
	paths := make([]string, len(picked))
	for i, a := range picked {
		p, err := ops.prepare(a)
		if err != nil {
			return nil, fmt.Errorf("准备 %s 的镜像失败: %w", displayName(a), err)
		}
		paths[i] = p
	}
	// 启动期按需标题守卫 + 平滑错峰顺序拉起，避免瞬时资源洪峰。
	orderBase := allocLaunchOrders(len(picked))
	stagger := launchStaggerFn()
	if len(picked) > 1 {
		logf("启动组：按 %v 错峰顺序拉起 %d 个客户端", stagger, len(picked))
	}

	var started []Account
	var failed []string
	var breakerErr error
	for i, a := range picked {
		if i > 0 && stagger > 0 {
			time.Sleep(stagger)
		}
		if err := ops.start(a, paths[i], tickets[i], channels[i], orderBase+int64(i)); err != nil {
			failed = append(failed, fmt.Sprintf("%s：%v", displayName(a), err))
			if errors.Is(err, ErrLaunchCircuitOpen) {
				breakerErr = err
				setLaunchAlert("已触发多开失败熔断保护", err.Error())
				break
			}
			continue
		}
		started = append(started, a)
	}
	if breakerErr != nil {
		return started, fmt.Errorf("%d/%d 个客户端启动成功；%w", len(started), len(picked), breakerErr)
	}
	if len(failed) > 0 {
		return started, fmt.Errorf("%d/%d 个客户端启动成功；启动失败：%s", len(started), len(picked), strings.Join(failed, "；"))
	}
	return started, nil
}

func groupWindowCount(p groupLaunchPlan) int {
	n := 0
	for _, a := range p.picked {
		if a.DisplayMode != "fullscreen" {
			n++
		}
	}
	return n
}

// groupLayoutPlanFn 让预览与执行消费同一个物理规划，测试可注入工作区而不依赖本机屏幕。
var groupLayoutPlanFn = win.CurrentLayoutPlan

func groupAutoLayout(g LaunchGroup, p groupLaunchPlan) win.LayoutPlan {
	mode := g.Layout
	// 全屏成员已过滤；显式窗口覆盖的成员仍需要正常规划。
	if mode == "fullscreen" {
		mode = ""
	}
	sw := g.SmallWindow
	return groupLayoutPlanFn(win.LayoutRequest{Count: groupWindowCount(p), Mode: mode, Cols: g.Cols, Rows: g.Rows, Aspect: g.Aspect, SmallWindow: &sw})
}

func groupArrangeMode(g LaunchGroup, p groupLaunchPlan) string {
	if p.useRects {
		return "rects"
	}
	if groupFreeEnabled(g) && groupWindowCount(p) > 0 {
		return "free"
	}
	return groupAutoLayout(g, p).Mode
}

/* ──────────────────── 自由小窗（Compose 声明式布局）执行路径 ──────────────────── */

// groupFreeEnabled 这套组要不要按自由小窗执行。
//
// 旧数据只有 small_window、没有 window_mode：那种组当年就是"小窗"语义
// （normalizeGroup 会把它们补成 free），这里再兜一次底，防止没走 normalize
// 的调用方（测试、预览）拿到半套字段。
func groupFreeEnabled(g LaunchGroup) bool {
	return g.WindowMode == "free" || (g.WindowMode == "" && g.SmallWindow)
}

// groupDockEnabled 多容器分屏是否可用：必须有真实容器配置，否则退回独立小窗。
func groupDockEnabled(g LaunchGroup) bool {
	return groupFreeEnabled(g) && g.ContainerMode == "dock" && len(g.Docks) > 0
}

// groupAutoWallEnabled 返回该启动组是否自动拉起原生监控墙。
// 容器模式默认不拉起（除非用户显式保存了 dock_auto_wall=true）；
// 独立小窗与传统模式沿用反向字段 !NoAutoWall（默认拉起）。
func groupAutoWallEnabled(g LaunchGroup) bool {
	if groupDockEnabled(g) {
		return g.DockAutoWall
	}
	return !g.NoAutoWall
}

// freeFrameInsets 求解时按容器框的真实边距预留外框。
//
// 必须与 internal/win/frame.go 的 frameBorderPx / frameTitlePx（6 / 34）一致：
// 求解器把槽位切成"外框 + 游戏区"，套框后外框才正好铺满槽位。compose.go 的
// 默认 4/28 是给"没有容器框"的场景留的，用在这里会让相邻的框互相压 2~6px。
func freeFrameInsets() *win.FrameInsets {
	return &win.FrameInsets{Left: 6, Top: 34, Right: 6, Bottom: 6}
}

// freeWorkArea 求解用的工作区：优先复用物理规划里的工作区（与界面预览同一份），
// 规划没给出范围时退回组里记录的屏幕基准，最后才问系统。
func freeWorkArea(layout win.LayoutPlan, g LaunchGroup) win.ComposeRect {
	if layout.WorkArea.W > 0 && layout.WorkArea.H > 0 {
		return win.ComposeRect{X: layout.WorkArea.X, Y: layout.WorkArea.Y, W: layout.WorkArea.W, H: layout.WorkArea.H}
	}
	if g.ScreenW > 0 && g.ScreenH > 0 {
		return win.ComposeRect{W: g.ScreenW, H: g.ScreenH}
	}
	r := win.PrimaryWorkAreaRect()
	return win.ComposeRect{X: r.X, Y: r.Y, W: r.W, H: r.H}
}

// composeMonitors 求解多容器时要的显示器工作区列表（主屏在前，副屏按 Left 升序）。
func composeMonitors() []win.ComposeRect {
	return win.MonitorWorkAreas()
}

// composeAccountsOf 按给定顺序把账号键转成求解入参。
func composeAccountsOf(keys []string, names map[string]string) []win.ComposeAccount {
	out := make([]win.ComposeAccount, 0, len(keys))
	for _, k := range keys {
		out = append(out, win.ComposeAccount{AccountKey: k, Name: names[k]})
	}
	return out
}

// defaultPrimaryKeys 没指定主位时把第一个账号当主位：模板里的 primary Slot
// 总得有个人坐，否则主位框（★）和自动切主位都没有锚点。
func defaultPrimaryKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	return keys[:1]
}

// solveFreeTargets 自由小窗求解：账号键 → 求解结果。
//
// 结果里的 X/Y/W/H 是"游戏窗（客户区）"矩形：容器框会按 insets 在它外面长出来，
// 正好补齐成槽位外框。摆窗口时必须传这个值，不能传 Outer*，否则套框后整体偏移。
func solveFreeTargets(accounts []win.ComposeAccount, templateID, dsl, primaryAspect, auxAspect string, primaryKeys []string, cols, rows int, area win.ComposeRect) (map[string]win.SolvedWindowRect, string) {
	solved, err := win.SolveComposeLayout(win.SolveComposeOptions{
		DSL:           dsl,
		TemplateID:    templateID,
		Accounts:      accounts,
		PrimaryKeys:   primaryKeys,
		WorkArea:      area,
		ColsOverride:  cols,
		RowsOverride:  rows,
		PrimaryAspect: primaryAspect,
		AuxAspect:     auxAspect,
		FrameInsets:   freeFrameInsets(),
	})
	msg := ""
	if err != nil {
		// 求解器在 DSL/模板缺失或解析失败时会退回内置模板并带回说明：
		// 窗口照样摆得出来，但日志里必须留一行，否则用户会以为模板生效了。
		msg = err.Error()
		logf("自由小窗：%s", msg)
	}
	out := make(map[string]win.SolvedWindowRect, len(solved))
	for _, w := range solved {
		out[w.AccountKey] = w
	}
	return out, msg
}

// solveDockTargets 多容器求解：每个容器在自己的区域里独立求解，返回
// "容器求解结果 + 账号键 → 成员矩形 + 是否有容器要求自动切主位"。
func solveDockTargets(docks []win.DockContainerConfig, accounts []win.ComposeAccount) ([]win.SolvedDock, map[string]win.SolvedWindowRect, bool) {
	solved := win.SolveDocksLayout(docks, accounts, composeMonitors())
	out := make(map[string]win.SolvedWindowRect, len(accounts))
	autoSwap := false
	for _, d := range solved {
		for _, w := range d.Windows {
			out[w.AccountKey] = w
		}
		if d.Dock.AutoSwapFocus {
			autoSwap = true
		}
	}
	return solved, out, autoSwap
}

// solvedToRects 把求解结果拍成摆放用的矩形 + 主位集合（都按账号键）。
func solvedToRects(solved map[string]win.SolvedWindowRect) (map[string]win.TargetRect, map[string]bool) {
	rects := make(map[string]win.TargetRect, len(solved))
	primary := make(map[string]bool, len(solved))
	for k, w := range solved {
		rects[k] = win.TargetRect{X: w.X, Y: w.Y, W: w.W, H: w.H}
		if w.IsPrimary {
			primary[k] = true
		}
	}
	return rects, primary
}

// groupFreeLayout 一组自由小窗求解后的完整结果。
type groupFreeLayout struct {
	rects    map[string]win.TargetRect
	primary  map[string]bool // 账号键 → 是否主位
	autoSwap bool
	area     win.ComposeRect
	message  string
	dockMode bool
	// docks 非空 = 多容器模式：摆放完成后按它建立容器外壳
	docks []win.SolvedDock
}

// groupFreeLayoutFor 求本批自由小窗的目标矩形。
//
// 求解是纯计算（不碰系统窗口），调用两次也不会有副作用；groupPlannedCells 与
// 排列主体各求一次，是为了不改变前者的签名（预览与测试都复用它）。
func groupFreeLayoutFor(g LaunchGroup, plan groupLaunchPlan, started []Account, layout win.LayoutPlan) groupFreeLayout {
	out := groupFreeLayout{
		area:     freeWorkArea(layout, g),
		dockMode: groupDockEnabled(g),
	}
	names := make(map[string]string, len(started))
	present := make(map[string]bool, len(started))
	keys := make([]string, 0, len(started))
	for _, a := range started {
		if a.DisplayMode == "fullscreen" {
			continue // 全屏成员不参与排布，也不占格子
		}
		k := accountKey(a)
		keys = append(keys, k)
		names[k] = displayName(a)
		present[k] = true
	}
	// 位置始终按启动槽位顺序分配：某个成员启动失败不能把后面的成员挤到它的格子。
	ordered := make([]string, 0, len(keys))
	for _, a := range plan.picked {
		k := accountKey(a)
		if present[k] {
			ordered = append(ordered, k)
			present[k] = false
		}
	}
	accounts := composeAccountsOf(ordered, names)

	var solved map[string]win.SolvedWindowRect
	if out.dockMode {
		out.docks, solved, out.autoSwap = solveDockTargets(g.Docks, accounts)
	}
	if len(solved) == 0 {
		primary := g.PrimaryKeys
		if len(primary) == 0 {
			primary = defaultPrimaryKeys(ordered)
		}
		// 独立小窗：内置预设（空值经 normalizePresetID 归成 auto 也算）走预设引擎，
		// 与容器页 / 编辑器的预设预览同一套几何；custom（手动调过的排列或自定义模板）
		// 仍走 Compose 模板 / DSL 求解。
		preset := normalizePresetID(g.Preset, g.TemplateID)
		if preset != "custom" {
			if targets, err := win.SolvePresetTargets(preset, accounts, primary, out.area, *freeFrameInsets()); err != nil {
				out.message = fmt.Sprintf("预设 %s 求解失败，已退回模板求解：%v", preset, err)
				logf("自由小窗：%s", out.message)
			} else {
				solved = make(map[string]win.SolvedWindowRect, len(targets))
				for _, t := range targets {
					solved[t.AccountKey] = t
				}
			}
		}
		if len(solved) == 0 {
			var msg string
			solved, msg = solveFreeTargets(accounts, g.TemplateID, g.ComposeDSL,
				g.PrimaryAspect, g.AuxAspect, primary, g.Cols, g.Rows, out.area)
			if msg != "" {
				out.message = msg
			}
		}
	}
	out.rects, out.primary = solvedToRects(solved)
	// 组级开关与容器自身的开关是"或"：任一处要求自动切主位就生效。
	out.autoSwap = out.autoSwap || g.AutoSwapFocus
	return out
}

// primaryPIDs 把"账号键 → 主位"翻成"pid → 主位"（框的 ★ 只认 pid）。
func (f groupFreeLayout) primaryPIDs(byKey map[string]win.ClientCell) map[uint32]bool {
	out := make(map[uint32]bool, len(f.primary))
	for key := range f.primary {
		if c, ok := byKey[key]; ok && c.PID != 0 {
			out[c.PID] = true
		}
	}
	return out
}

// freeArrangeInput 一批自由小窗排列的输入。
type freeArrangeInput struct {
	cells      []win.ClientCell
	rects      []win.TargetRect
	primary    map[uint32]bool // pid → 是否主位
	autoSwap   bool
	onFirst    func()           // 首个窗口就位时回调（开监控墙）
	current    func() bool      // 世代校验：false 时立即停止
	docks      []win.SolvedDock // 非空 = 多容器：摆完建容器外壳，不再套单窗框
	cellsByKey map[string]win.ClientCell
	groupID    string // 非空 = 这批容器是哪套启动组拉起的（写回排列 / 连带关闭用）
}

// arrangeFreeWindows 自由小窗的统一摆放路径。
//
// 与"网格排列"的区别：矩形是求解出来的（模板/DSL/主位比例）而不是均分的，
// 并且多做两件事：
//   - 每个窗口落位时就套容器框、标主位（★ 实心/空心由 SetFramePrimary 决定）；
//   - 摆完建立主位轮换控制器：切到辅位时按 LRU 把主位换过去。
//
// 尺寸上不再走"全屏启动再缩小"：这里把窗口下限放到硬下限，摆放时由 win 层的
// SetWindowPos(SWP_NOSENDCHANGING) 绕过引擎的 1024×720 钳制。
//
// 多容器模式（docks 非空）不再给每个窗口套单窗框：外壳由容器窗接管
// （dock.go 的容器挖孔 + 每格 24px 细标题条），再套一层框会变成框里套框。
func arrangeFreeWindows(in freeArrangeInput) int {
	if len(in.cells) == 0 || len(in.rects) < len(in.cells) {
		return 0
	}
	dockMode := len(in.docks) > 0
	win.SetSmallWindowFloor(true, win.HardSmallFloorW, win.HardSmallFloorH)
	if dockMode {
		win.SetContainerFrames(false)
		win.DropAllFrames()
	} else {
		win.SetContainerFrames(true)
	}
	recordWindowSlots(in.cells)
	primary := in.primary
	if primary == nil {
		primary = map[uint32]bool{}
	}
	markPrimary := func(pid uint32) {
		if dockMode {
			return
		}
		win.SetFramePrimary(pid, primary[pid])
	}
	var first sync.Once
	moved := win.ArrangeByRectsWithOptions(in.cells, in.rects, win.ProgressiveOptions{
		StillValid: in.current,
		Alive:      groupAliveFn,
		OnPlaced: func(_ int, cell win.ClientCell, _ uintptr, _ int) {
			// 落位就套框：等整批排完再套，中间这段时间用户看到的是裸窗，会跳一下。
			if !dockMode && win.FramesEnabledNow() {
				wrapFramesFor([]uint32{cell.PID})
			}
			markPrimary(cell.PID)
			if in.onFirst != nil {
				first.Do(in.onFirst)
			}
		},
	})
	if moved == 0 {
		return 0
	}
	// 收尾补一遍：个别窗口可能在渐进路径里落了位却没套上框（刚落位就被引擎
	// 重排），补套 + 补主位标记，比让用户自己发现某个窗没框便宜。
	pids := make([]uint32, 0, len(in.cells))
	for _, c := range in.cells {
		if groupAliveFn(c.PID) {
			pids = append(pids, c.PID)
		}
	}
	if dockMode {
		// 容器是完整实心底窗，游戏窗去边框后直接吸附在其上方；由 WebView2 单页容器进程承载。
		stripClientFrames(pids)
		win.ClearActiveFocusSwap()
		SetWebDocks(in.docks, in.cellsByKey, in.autoSwap, in.groupID)
		return moved
	}
	wrapFramesFor(pids)
	for _, pid := range pids {
		win.SetFramePrimary(pid, primary[pid])
	}
	registerFreeFocusSwap(in.cells, in.rects, primary, in.autoSwap)
	return moved
}

// stripClientFrames 直接把游戏窗剥成无边框小窗，绝不创建单窗容器框（避免框里套框）。
func stripClientFrames(pids []uint32) {
	win.SetContainerFrames(false)
	win.DropAllFrames()
	if len(pids) == 0 {
		return
	}
	win.StripWindowFrames(pids)
}

// registerFreeFocusSwap 建立主位轮换控制器并注册成"当前生效"。
//
// 换位是跨进程动作（移两个窗口 + 改两个框的主位标记），win 层只做"该换谁"的
// 决策，动作从这里注入。没有主位、或只有一个窗口时不建控制器：那种情况下
// LRU 没有可顶的对象，建了也换不动。
func registerFreeFocusSwap(cells []win.ClientCell, rects []win.TargetRect, primary map[uint32]bool, autoSwap bool) {
	slots := make([]win.SwapSlot, 0, len(cells))
	primaryCount := 0
	for i, c := range cells {
		if i >= len(rects) {
			break
		}
		isPrimary := primary[c.PID]
		if isPrimary {
			primaryCount++
		}
		slots = append(slots, win.SwapSlot{PID: c.PID, Rect: rects[i], IsPrimary: isPrimary})
	}
	if len(slots) < 2 || primaryCount == 0 {
		win.ClearActiveFocusSwap()
		return
	}
	ctrl := win.NewFocusSwapController(slots, autoSwap, func(a, b win.SwapSlot) {
		// 互换：两个窗口各跑到对方的位置，主位身份跟着矩形一起换。
		win.ArrangeByRects(
			[]win.ClientCell{{PID: a.PID}, {PID: b.PID}},
			[]win.TargetRect{a.Rect, b.Rect},
		)
		win.SetFramePrimary(a.PID, a.IsPrimary)
		win.SetFramePrimary(b.PID, b.IsPrimary)
	})
	win.SetActiveFocusSwap(ctrl)
}

// dropAllDocks 收掉多容器/自由小窗留下的布局状态。
//
// 顺序有讲究：先摘主位轮换控制器（它带防抖定时器，留着会把下一批的窗口按
// 上一批的槽位换位），再销毁容器壳。框窗由调用方的 DropAllFrames 统一销毁
// ——不在这里删，是因为"停客户端"与"退出程序"两条路的框窗清理时机不同。
func dropAllDocks() {
	win.ClearActiveFocusSwap()
	DropAllWebDocks()
	win.DropAllDocks()
}

func validateGroupPlan(g LaunchGroup, p groupLaunchPlan) error {
	if len(p.picked) == 0 {
		return fmt.Errorf("这套里没有可启动的账号（%d 个已禁用，%d 个账号已不存在）", p.disabled, p.missing)
	}
	// 真实并排放不下时规划会明确回退标题布局，不以旧网格容量拒绝整个启动组。
	return nil
}

// filterRunningFromGroupPlan 在「不先停现有实例」模式下过滤掉自身已在运行的组员，
// 保持剩余成员与 rects/zorders 对齐，避免重复启动同一账号。
func filterRunningFromGroupPlan(p groupLaunchPlan, isRunning func(string) bool) (groupLaunchPlan, []string) {
	if isRunning == nil || len(p.picked) == 0 {
		return p, nil
	}
	filtered := p
	filtered.picked = make([]Account, 0, len(p.picked))
	if len(p.rects) == len(p.picked) {
		filtered.rects = make([]win.TargetRect, 0, len(p.rects))
	}
	var skipped []string
	for i, a := range p.picked {
		if isRunning(accountKey(a)) {
			skipped = append(skipped, displayName(a))
			continue
		}
		filtered.picked = append(filtered.picked, a)
		if len(p.rects) == len(p.picked) {
			filtered.rects = append(filtered.rects, p.rects[i])
		}
	}
	return filtered, skipped
}

func launchGroup(id string) (string, error) {
	return launchGroupWithOptions(id, false)
}

func launchGroupWithOptions(id string, skipFailed bool) (string, error) {
	releaseLaunch, ok := tryBeginLaunch()
	if !ok {
		return "", fmt.Errorf("正在启动游戏中，请稍候（上一次启动请求尚未完成）")
	}
	defer releaseLaunch()

	list, err := loadGroups()
	if err != nil {
		return "", fmt.Errorf("读启动组失败: %w", err)
	}
	var g LaunchGroup
	found := false
	for _, item := range list {
		if item.ID == id {
			g, found = item, true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("找不到这套启动组")
	}
	legacyGap := g.GapSec > 0
	g = normalizeGroup(g)
	accs, err := loadAccounts()
	if err != nil {
		return "", fmt.Errorf("读账号失败: %w", err)
	}
	byKey := make(map[string]Account, len(accs))
	for _, a := range accs {
		byKey[accountKey(a)] = a
	}
	sw, sh := win.ScreenSize()
	plan := planGroupLaunch(g, byKey, sw, sh)
	if err := validateGroupPlan(g, plan); err != nil {
		return "", err
	}

	// 这套组要不要走小窗容器：有窗口成员（全屏成员本来就不排），并且
	// 组是自由小窗、组里开了小窗、或全局容器边框已开。
	useContainer := groupWindowCount(plan) > 0 && (groupFreeEnabled(g) || loadConfig().ContainerFrameEnabled())
	// 一批结束就把"本批走小窗容器"的标记撤掉：它是给本批建镜像/启动兜底用的，
	// 留着会把下一次单开/副本也当成容器模式。
	defer nextContainerFullscreen.Store(false)

	reapDeadClients()
	exe := resolveSkyPath()
	if exe == "" {
		return "", fmt.Errorf("没有找到光遇主程序，请在设置里手动选择 sky.exe")
	}
	if _, err := os.Stat(exe); err != nil {
		return "", fmt.Errorf("找不到光遇主程序: %s", exe)
	}
	// 未开启「启动前停止全部实例」时，直接保留现有运行中的客户端并追加启动组内未运行的成员。
	var skippedRunning []string
	if !g.StopFirst {
		plan, skippedRunning = filterRunningFromGroupPlan(plan, accountRunning)
		if len(plan.picked) == 0 {
			return "", fmt.Errorf("这套组里启用的账号都已经在运行中（%s）", strings.Join(skippedRunning, "、"))
		}
		if len(skippedRunning) > 0 {
			logf("启动组「%s」：未开启先停后启，跳过已在运行中的账号：%s", g.Name, strings.Join(skippedRunning, "、"))
		}
	}
	dev, err := device.LoadOrCreateClient(filepath.Join(dataDir(), "sdk_device.json"))
	if err != nil {
		return "", err
	}
	// 启动组也是多开：自动进入要等各自窗口就位后立即开始，并尊重组的开墙开关；
	// 容器模式需等 WebView2 容器首帧槽位同步完成后再放行自动进入，避免抢焦点/挪位置导致漏点。
	armAutoEnterBatchEx(len(plan.picked), groupAutoWallEnabled(g), groupDockEnabled(g))

	// 网络预检（ops.precheck）不持有 hostMu，进入 ops.before 后再上锁保护宿主、镜像和启动过程。
	hostLocked := false
	defer func() {
		if hostLocked {
			hostMu.Unlock()
		}
	}()

	started, launchErr := executeGroupBatchWithSkip(plan, groupBatchOps{
		precheck: func(a []Account) ([]Account, []string, []string, int) {
			return precheckGroupAccounts(a, byKey, dev)
		},
		before: func() error {
			hostMu.Lock()
			hostLocked = true
			if g.StopFirst {
				if err := stopAllClients(); err != nil {
					return err
				}
			}
			if _, ok := launcherPIDFn(); ok && (host == nil || host.HWND() == 0) && loadConfig().CloseLauncherEnabled() {
				if err := killLauncherFn(); err != nil {
					return err
				}
			}
			// 窗口下限 / 容器开关必须在建镜像之前推给 win 层：预写设置
			// （makeIndependentPrefs）、排列规划、套框读的都是这里的生效值。
			if groupFreeEnabled(g) {
				// 自由小窗：下限直接放到硬下限（120×68）。模板切出来的格子常比
				// 配置的推荐下限还小，留 640×360 会把窗格撑爆；引擎的 1024×720
				// 钳制由摆放时的 SWP_NOSENDCHANGING 绕过。
				win.SetSmallWindowFloor(true, win.HardSmallFloorW, win.HardSmallFloorH)
				win.SetContainerFrames(true)
			} else if g.SmallWindow {
				// 组里显式开了小窗：不依赖全局配置，直接把这套组的下限和
				// 容器边框打开（组是自包含的，用户在哪套组里开就在哪套里生效）
				c := loadConfig()
				win.SetSmallWindowFloor(true, c.SmallWindowFloorW(), c.SmallWindowFloorH())
				win.SetContainerFrames(true)
			} else {
				syncSmallWindowFloor()
				syncContainerFrames()
			}
			if useContainer {
				// 容器模式标记：让启动后的兜底（EnsureWindowed）别去抢窗口样式。
				// 注意这里不再预写全屏启动——窗口模式启动，尺寸由排列阶段压小。
				nextContainerFullscreen.Store(true)
			}
			return ensureHostLocked()
		},
		// 不进入旧多开的全局显示覆盖，每个副本明确携带自己的显示设置。
		prepare: func(a Account) (string, error) { return prepareMirror(exe, a, "", 0) },
		start: func(a Account, path, tk, ch string, order int64) error {
			_, err := launchAt(a, dev, tk, ch, path, "", 0, order, true)
			if err == nil {
				markAccountLaunched(accountKey(a), "")
			}
			return err
		},
	}, skipFailed)
	if len(started) == 0 {
		// 一个都没起来：没有"窗口稳定"可言，直接放行等待方
		releaseAutoEnterBatch()
		return "", launchErr
	}
	rollAfterMultiLaunch(started)
	ArmMouseArbiter()
	generation := groupLaunchGeneration.Add(1)
	rememberWallGroup(g, started)
	arrangeGroupWhenReady(g, plan, started, generation)
	var names []string
	for _, a := range started {
		names = append(names, displayName(a))
	}
	msg := fmt.Sprintf("已启动 %d 个客户端：%s", len(started), strings.Join(names, "、"))
	if plan.missing > 0 {
		msg += fmt.Sprintf("（%d 个账号已不存在，已跳过）", plan.missing)
	}
	if plan.disabled > 0 {
		msg += fmt.Sprintf("（%d 个这轮禁用）", plan.disabled)
	}
	if len(skippedRunning) > 0 {
		msg += fmt.Sprintf("（%d 个已在运行，已跳过）", len(skippedRunning))
	}
	if legacyGap {
		msg += "（已自动使用平滑错峰启动）"
	}
	if plan.useRects {
		msg += "（窗口按这套记录的位置摆放）"
	} else if groupWindowCount(plan) > 0 && groupFreeEnabled(g) {
		// 自由小窗：说清是模板还是多容器在管布局，别让用户以为是自动网格
		if groupDockEnabled(g) {
			msg += fmt.Sprintf("（多容器：%d 个容器各自求解布局）", len(g.Docks))
		} else {
			msg += "（自由小窗：按预设摆放，可点标题条 ★ 换主位）"
		}
	} else if groupWindowCount(plan) > 0 {
		layout := groupAutoLayout(g, plan)
		if plan.rectReason != "" {
			msg += "（位置已失效：" + plan.rectReason + "）"
		}
		if layout.Message != "" {
			msg += "（" + layout.Message + "）"
		}
	}
	logf("启动组「%s」：%s", g.Name, msg)
	return msg, launchErr
}

// groupWindowCells 按账号键找位置，不能在某成员失败后把后续成员挤进它的坐标。
func groupWindowCells(plan groupLaunchPlan, started []Account, byKey map[string]win.ClientCell) ([]win.ClientCell, []win.TargetRect) {
	rects := make(map[string]win.TargetRect, len(plan.rects))
	for i, r := range plan.rects {
		rects[accountKey(plan.picked[i])] = r
	}
	var cells []win.ClientCell
	var targets []win.TargetRect
	for _, a := range started {
		if a.DisplayMode == "fullscreen" {
			continue
		}
		if c, ok := byKey[accountKey(a)]; ok {
			cells = append(cells, c)
			r := rects[accountKey(a)]
			if plan.useRects {
				r.ZOrder = plan.zorders[accountKey(a)]
			}
			targets = append(targets, r)
		}
	}
	// 几何及标题编号始终跟随启动槽位，层级只在最后单独恢复。
	return cells, targets
}

// shouldAutoOpenGroupWall 重新检查原批次的活进程，不能把排列前的快照当成排列后的事实。
func shouldAutoOpenGroupWall(noAutoWall bool, generation, current uint64, pids []uint32, alive func(uint32) bool) bool {
	if noAutoWall || generation != current {
		return false
	}
	seen := make(map[uint32]bool, len(pids))
	count := 0
	for _, pid := range pids {
		if pid == 0 || seen[pid] {
			continue
		}
		seen[pid] = true
		if alive(pid) {
			count++
			if count >= 2 {
				return true
			}
		}
	}
	return false
}

// groupPlannedCells 先按启动槽位确定几何位置，再把账号与矩形成对按层级排序。
// 前后层改变不能让账号从左侧跳到右侧；失败成员不挤占别人的保存位置。
func groupPlannedCells(g LaunchGroup, plan groupLaunchPlan, started []Account, byKey map[string]win.ClientCell) ([]win.ClientCell, []win.TargetRect) {
	if plan.useRects {
		return groupWindowCells(plan, started, byKey)
	}
	present := make(map[string]bool, len(started))
	count := 0
	for _, a := range started {
		key := accountKey(a)
		if _, ok := byKey[key]; ok && a.DisplayMode != "fullscreen" {
			present[key] = true
			count++
		}
	}
	mode := g.Layout
	if mode == "fullscreen" {
		mode = ""
	}
	sw := g.SmallWindow
	layout := groupLayoutPlanFn(win.LayoutRequest{Count: count, Mode: mode, Cols: g.Cols, Rows: g.Rows, Aspect: g.Aspect, SmallWindow: &sw})
	plan.rects = make([]win.TargetRect, len(plan.picked))
	// 自由小窗：矩形由 Compose 求解器给（模板/DSL + 主位比例 + 容器分区）。
	// 上面的自动规划照样跑一遍：界面消息、跑不动时的兜底都要用同一次规划结果。
	if groupFreeEnabled(g) && count > 0 {
		free := groupFreeLayoutFor(g, plan, started, layout)
		if len(free.rects) > 0 {
			at := 0
			for i, a := range plan.picked {
				if !present[accountKey(a)] {
					continue
				}
				if r, ok := free.rects[accountKey(a)]; ok {
					plan.rects[i] = r
				} else if at < len(layout.Rects) {
					// 求解漏了这个成员（账号键对不上）：退回均分格，别留一个 0 尺寸。
					plan.rects[i] = layout.Rects[at]
				}
				at++
			}
			return groupWindowCells(plan, started, byKey)
		}
	}
	at := 0
	for i, a := range plan.picked {
		if present[accountKey(a)] && at < len(layout.Rects) {
			plan.rects[i] = layout.Rects[at]
			at++
		}
	}
	return groupWindowCells(plan, started, byKey)
}

func groupLayerCells(plan groupLaunchPlan, started []Account, byKey map[string]win.ClientCell) []win.ClientCell {
	type layer struct {
		cell win.ClientCell
		z    int
	}
	var list []layer
	for i, a := range started {
		key := accountKey(a)
		if c, ok := byKey[key]; ok {
			z := plan.zorders[key]
			if z <= 0 {
				z = i + 1
			}
			list = append(list, layer{c, z})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].z < list[j].z })
	out := make([]win.ClientCell, len(list))
	for i, v := range list {
		out[i] = v.cell
	}
	return out
}

// groupFinalLayerCells 自动方案使用新计划层级；有效手动位置和纯全屏仍恢复保存层级。
// 混合显示时只替换窗口成员在全局序列中的相对顺序，不能让旧保存层级抹掉新方案。
func groupFinalLayerCells(plan groupLaunchPlan, started []Account, byKey map[string]win.ClientCell, cells []win.ClientCell, rects []win.TargetRect) []win.ClientCell {
	all := groupLayerCells(plan, started, byKey)
	if plan.useRects || len(cells) == 0 {
		return all
	}
	order := make([]int, len(cells))
	windowPIDs := make(map[uint32]bool, len(cells))
	for i, c := range cells {
		order[i] = i
		windowPIDs[c.PID] = true
	}
	z := func(i int) int {
		if i < len(rects) && rects[i].ZOrder > 0 {
			return rects[i].ZOrder
		}
		return i + 1
	}
	sort.SliceStable(order, func(i, j int) bool { return z(order[i]) < z(order[j]) })
	at := 0
	for i, c := range all {
		if windowPIDs[c.PID] {
			all[i] = cells[order[at]]
			at++
		}
	}
	return all
}

var (
	groupArrangeByRectsFn         = win.ArrangeByRects
	groupArrangeByRectsProgressFn = win.ArrangeByRectsWithOptions
	groupRestoreZOrderFn          = win.RestoreClientZOrder
	groupAliveFn                  = fever.ProcessAlive
	groupCountWindowsFn           = win.CountClientWindows
	groupAutoOpenWallFn           = autoOpenWall
	groupWrapFramesFn             = wrapFramesFor
)

// executeGroupPlacement 把实际排列和最终层级调用作为可回归的执行边界；新世代不得恢复旧层级。
func executeGroupPlacement(cells []win.ClientCell, rects []win.TargetRect, layers []win.ClientCell, current func() bool) int {
	if !current() {
		return 0
	}
	moved := 0
	if len(cells) > 0 {
		moved = groupArrangeByRectsFn(cells, rects)
	}
	hostMu.Lock()
	if current() {
		groupRestoreZOrderFn(layers)
	}
	hostMu.Unlock()
	return moved
}

func arrangeGroupWhenReady(g LaunchGroup, plan groupLaunchPlan, started []Account, generation uint64) {
	// 捕获本批 PID，避免异步排列时把后来另一套组的窗口也摆进去。
	byKey := make(map[string]win.ClientCell, len(started))
	clientsMu.Lock()
	for _, a := range started {
		if pid := runningByAccount[accountKey(a)]; pid != 0 {
			byKey[accountKey(a)] = win.ClientCell{PID: pid, Label: displayLabelOf(a)}
		}
	}
	clientsMu.Unlock()
	go func() {
		// 渐进排列与自动进入并发推进；早期开墙或排列收尾时放行批次闸门。
		defer releaseAutoEnterBatch()
		var batch []uint32
		for _, c := range byKey {
			batch = append(batch, c.PID)
		}
		wantWall := groupAutoWallEnabled(g)
		dockModeCfg := groupDockEnabled(g)
		var wallOnce sync.Once
		var wallOpened atomic.Bool
		var wallWg sync.WaitGroup
		openEarlyWall := func() {
			wallOnce.Do(func() {
				wallOpened.Store(true)
				wallWg.Add(1)
				go func() {
					defer wallWg.Done()
					hostMu.Lock()
					defer hostMu.Unlock()
					if shouldAutoOpenGroupWall(!wantWall, generation, groupLaunchGeneration.Load(), batch, groupAliveFn) {
						groupAutoOpenWallFn()
					}
				}()
				if !dockModeCfg {
					releaseAutoEnterBatch()
				}
			})
		}
		// 兜底开墙：若前面没有窗口触发提前开墙，收尾时仍按组配置与世代校验补开一次。
		defer func() {
			wallWg.Wait()
			if wallOpened.Load() || groupLaunchGeneration.Load() != generation {
				return
			}
			hostMu.Lock()
			defer hostMu.Unlock()
			if shouldAutoOpenGroupWall(!wantWall, generation, groupLaunchGeneration.Load(), batch, groupAliveFn) {
				groupAutoOpenWallFn()
			}
		}()

		if groupLaunchGeneration.Load() != generation || len(batch) == 0 {
			return
		}
		cells, rects := groupPlannedCells(g, plan, started, byKey)
		layers := groupFinalLayerCells(plan, started, byKey, cells, rects)

		// 纯全屏成员没有窗口目标矩形：等首个窗口出现后尽快开墙并恢复层级。
		if len(cells) == 0 {
			deadline := time.Now().Add(3 * time.Minute)
			for time.Now().Before(deadline) {
				if groupLaunchGeneration.Load() != generation {
					return
				}
				aliveAny := false
				for _, pid := range batch {
					if pid != 0 && groupAliveFn(pid) {
						aliveAny = true
						break
					}
				}
				if !aliveAny {
					return
				}
				if groupCountWindowsFn(batch) >= 1 {
					break
				}
				time.Sleep(400 * time.Millisecond)
			}
			time.Sleep(1500 * time.Millisecond)
			if groupLaunchGeneration.Load() != generation {
				return
			}
			openEarlyWall()
			hostMu.Lock()
			if groupLaunchGeneration.Load() == generation {
				groupRestoreZOrderFn(layers)
			}
			hostMu.Unlock()
			return
		}

		if groupDockEnabled(g) {
			// 聚合容器模式：由 WebView2 容器统一承载，禁止开启单窗自由边框。
			win.SetSmallWindowFloor(true, win.HardSmallFloorW, win.HardSmallFloorH)
			win.SetContainerFrames(false)
			win.DropAllFrames()
		} else if groupFreeEnabled(g) {
			// 自由小窗：下限放到硬下限（模板切出来的格子常比推荐下限还小）
			win.SetSmallWindowFloor(true, win.HardSmallFloorW, win.HardSmallFloorH)
			win.SetContainerFrames(true)
		} else if g.SmallWindow {
			c := loadConfig()
			win.SetSmallWindowFloor(true, c.SmallWindowFloorW(), c.SmallWindowFloorH())
			win.SetContainerFrames(true)
		} else {
			syncSmallWindowFloor()
			syncContainerFrames()
		}

		recordWindowSlots(cells)
		free := groupFreeEnabled(g)
		var freeLayout groupFreeLayout
		if free {
			// 求解一次拿到主位集合与自动切主位开关（矩形已经在 groupPlannedCells 里算好）。
			freeLayout = groupFreeLayoutFor(g, plan, started, groupAutoLayout(g, plan))
		}
		var moved int
		if free {
			moved = arrangeFreeWindows(freeArrangeInput{
				cells:      cells,
				rects:      rects,
				primary:    freeLayout.primaryPIDs(byKey),
				autoSwap:   freeLayout.autoSwap,
				onFirst:    openEarlyWall,
				current:    func() bool { return groupLaunchGeneration.Load() == generation },
				docks:      freeLayout.docks,
				cellsByKey: byKey,
				groupID:    g.ID,
			})
		} else {
			moved = groupArrangeByRectsProgressFn(cells, rects, win.ProgressiveOptions{
				StillValid: func() bool { return groupLaunchGeneration.Load() == generation },
				Alive:      groupAliveFn,
				OnPlaced: func(slot int, cell win.ClientCell, hwnd uintptr, total int) {
					if win.FramesEnabledNow() {
						groupWrapFramesFn([]uint32{cell.PID})
					}
					if total >= 1 {
						openEarlyWall()
					}
				},
			})
		}
		if groupLaunchGeneration.Load() != generation {
			return
		}
		dockMode := free && len(freeLayout.docks) > 0
		if dockMode {
			// 等待 WebView2 容器首次同步槽位，再留一小段窗口给异步 SetWindowPos 落稳，之后由 defer releaseAutoEnterBatch 放行点击。
			waitWebDocksFirstSync(4 * time.Second)
			time.Sleep(250 * time.Millisecond)
		}
		// 多容器模式下层级由容器壳管：容器窗和它的子窗格必须紧贴在一起，
		// 再按账号层级重排会把游戏窗推到别的容器上面。
		if !dockMode {
			hostMu.Lock()
			if groupLaunchGeneration.Load() == generation {
				groupRestoreZOrderFn(layers)
			}
			hostMu.Unlock()
		}

		pids := make([]uint32, 0, len(cells))
		for _, c := range cells {
			if groupAliveFn(c.PID) {
				pids = append(pids, c.PID)
			}
		}
		// 自由小窗已经在 arrangeFreeWindows 里套好框/建好容器，这里只补非自由路径。
		if !free && len(pids) > 0 && groupLaunchGeneration.Load() == generation {
			groupWrapFramesFn(pids)
		}
		logf("启动组自动排列: %d/%d 个窗口已就位", moved, len(cells))
	}()
}

// clientRects 返回账号键，前端必须按键对回成员，不能按当前窗口数量顺序覆盖槽位。
func clientRects() []map[string]any {
	out := make([]map[string]any, 0, 4)
	clientsMu.Lock()
	type item struct {
		key string
		pid uint32
		seq int64
	}
	items := make([]item, 0, len(runningByAccount))
	for key, pid := range runningByAccount {
		if pid == 0 || !fever.ProcessAlive(pid) {
			continue
		}
		var seq int64
		if s := clients[pid]; s != nil {
			seq = s.seq
		}
		items = append(items, item{key: key, pid: pid, seq: seq})
	}
	clientsMu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].seq < items[j].seq })
	zcells := make([]win.ClientCell, len(items))
	for i, it := range items {
		zcells[i] = win.ClientCell{PID: it.pid}
	}
	zorders := win.ClientZOrders(zcells)
	accs, _ := loadAccounts()
	byKey := make(map[string]Account, len(accs))
	for _, a := range accs {
		byKey[accountKey(a)] = a
	}
	for _, it := range items {
		rect, full, ok := win.WindowRectOfPID(it.pid)
		if !ok {
			continue
		}
		name := it.key
		if a, ok := byKey[it.key]; ok {
			name = displayName(a)
		}
		out = append(out, map[string]any{"id": it.key, "name": name, "x": rect.X, "y": rect.Y, "w": rect.W, "h": rect.H, "fullscreen": full, "zOrder": zorders[it.pid]})
	}
	return out
}
