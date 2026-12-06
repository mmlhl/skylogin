package app

// 启动组：一套"可重复执行的启动配方"。
//
// 和账号列表的区别（用户 2026-11-15 定的）：
//   账号列表是"我有哪些号"；
//   启动组是"这次要拉起哪几个、各自摆在哪儿、用什么画质"。
//
// 参数分三层，改哪一层影响谁必须清楚：
//   组  —— 排列方式、默认画质/帧率/显示、启动行为（停旧的、间隔、开监控墙）
//   成员 —— 启动顺序、窗口位置、画质覆盖、显示覆盖、这次是否启用
//   账号 —— 它自己的画质（组和成员都没设时用它）
//
// 存储：%APPDATA%\SkyLogin\groups.json，和账号文件一样走 DPAPI 加密。
// 为什么不塞进 config.json：组是"用户数据"（可能有十几套、含账号键），
// 配置是"本机偏好"；混在一起以后改任何一个都要小心别覆盖另一个。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"skylogin/internal/secretfile"
	"skylogin/internal/web"
	"skylogin/internal/win"
)

// groupsMu 串行化启动组文件的读-改-写（和账号文件同一个理由：整文件覆盖写）。
var groupsMu sync.Mutex

func groupsPath() string { return filepath.Join(dataDir(), "groups.json") }

// GroupSlot 组里的一个成员。
//
// Disabled 用反向字段是因为 Go 的零值坑：`Enabled bool` 缺省是 false，
// 读旧数据/前端漏传时会静默变成"这个号不启动"。反向写就没有这个问题。
type GroupSlot struct {
	AccountKey string `json:"account_key"`
	Mode       string `json:"mode,omitempty"`    // "" = 跟随组
	Fps        int    `json:"fps,omitempty"`     // 0 = 跟随组
	Display    string `json:"display,omitempty"` // "" = 跟随组
	// AutoEnter 这套组里对这个账号的自动进入覆盖：nil = 跟随账号自己的设置。
	// 账号详情里已经有一份开关，这里再加一层是为了"同一套组里有的号点、有的不点"。
	AutoEnter *bool `json:"auto_enter,omitempty"`
	Disabled  bool  `json:"disabled,omitempty"`
	// 窗口位置（物理像素）。HasRect=false 表示"这套没记过位置"，
	// 启动时按排列方式算，不去摆一个 0,0,0,0。
	X       int  `json:"x,omitempty"`
	Y       int  `json:"y,omitempty"`
	W       int  `json:"w,omitempty"`
	H       int  `json:"h,omitempty"`
	HasRect bool `json:"has_rect,omitempty"`
	// 层级与启动顺序独立：一为最底，越大越靠前；旧零值按槽位顺序补齐。
	ZOrder int `json:"z_order,omitempty"`
}

// LaunchGroup 一套启动组。
//
// 自由小窗相关的字段（WindowMode / ContainerMode / TemplateID / ComposeDSL …）
// 是"声明式布局"那一层的参数：它们决定窗口怎么切成矩形、谁是主位，
// 传统字段（Layout / Cols / Rows / SmallWindow）继续服务旧界面与旧数据。
type LaunchGroup struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Layout  string `json:"layout"` // tile / cascade:cols / cascade:rows / fullscreen
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	Aspect  string `json:"aspect,omitempty"`
	DefMode string `json:"def_mode,omitempty"`
	DefFps  int    `json:"def_fps,omitempty"`
	DefDisp string `json:"def_display,omitempty"`
	// 启动行为
	StopFirst bool `json:"stop_first"` // 启动前停掉正在跑的客户端（默认开）
	// AutoEnterOff 自动进入总开关（反向字段）：旧数据没有这个字段 = 开。
	// 组总开关 + 成员开关都开，才自动进入；总开关一关，成员开关与账号
	// 自己的设置全部作废。
	AutoEnterOff bool `json:"auto_enter_off,omitempty"`
	NoAutoWall   bool `json:"no_auto_wall"` // 反向字段：缺省 = 自动开监控墙
	// DockAutoWall 容器模式是否自动开监控墙（正向字段）：容器多开默认不拉起监控墙，
	// 除非用户在启动组配置里显式开启。独立小窗/传统模式仍沿用 !NoAutoWall。
	DockAutoWall bool `json:"dock_auto_wall,omitempty"`
	SmallWindow  bool `json:"small_window,omitempty"`
	GapSec       int  `json:"gap_sec,omitempty"`
	// 窗口形态：free = 自由小窗（Compose 求解）／native = 跟随游戏／fullscreen = 全屏。
	// 旧数据只有 small_window，没有这个字段；normalizeGroup 会把它推成 free。
	WindowMode string `json:"window_mode,omitempty"`
	// 容器形态：independent = 每个窗口各自独立／dock = 多容器分屏（按 Docks 切区域）
	ContainerMode string `json:"container_mode,omitempty"`
	// 模板 id 与自定义 DSL：DSL 优先，为空时按模板 id 查内置模板
	TemplateID string `json:"template_id,omitempty"`
	ComposeDSL string `json:"compose_dsl,omitempty"`
	// 激活某个窗口时是否自动把它换成主位
	AutoSwapFocus bool `json:"auto_swap_focus,omitempty"`
	// 主位 Slot 比例与辅位 Grid 比例
	PrimaryAspect string `json:"primary_aspect,omitempty"`
	AuxAspect     string `json:"aux_aspect,omitempty"`
	// 主位账号键（按顺序绑定模板里的 primary Slot）
	PrimaryKeys []string `json:"primary_keys,omitempty"`
	// 容器预设：auto/top/right/dual/grid/custom；空 = auto。
	// 本批只透传与规整，几何求解下一批再做。
	Preset string `json:"preset,omitempty"`
	// 多容器模式下每个容器的区域与账号分配
	Docks []win.DockContainerConfig `json:"docks,omitempty"`
	// 内存里的当前屏幕尺寸（保存时记下，启动时对一对就知道位置还作不作数）
	ScreenW int         `json:"screen_w,omitempty"`
	ScreenH int         `json:"screen_h,omitempty"`
	Slots   []GroupSlot `json:"slots"`

	CreatedAt int64 `json:"created_at,omitempty"`
	UpdatedAt int64 `json:"updated_at,omitempty"`
}

// normalizeGroup 收拾前端传来的组：名字、排列、画质、槽位去重。
//
// 校验宁可"改"也不要"拒"：用户点了保存，因为一个不认识的画质档位整份丢掉
// 是最糟的体验。真正非法的（比如名字全空）才补默认值。
func normalizeGroup(g LaunchGroup) LaunchGroup {
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		g.Name = "未命名启动组"
	}
	if len([]rune(g.Name)) > 24 {
		g.Name = string([]rune(g.Name)[:24])
	}
	switch g.Layout {
	case "tile", "cascade:cols", "cascade:rows", "fullscreen":
	case "cascade", "dual":
		g.Layout = "cascade:cols"
	case "fan":
		g.Layout = "cascade:rows"
	default:
		g.Layout = "tile"
	}
	if g.Cols < 0 || g.Cols > 16 {
		g.Cols = 0
	}
	if g.Rows < 0 || g.Rows > 16 {
		g.Rows = 0
	}
	switch g.Aspect {
	case "", "fill", "16:9", "16:10", "4:3":
	default:
		g.Aspect = ""
	}
	// 窗口形态：认不出来的一律退回空（= 跟随传统排列），旧数据按 small_window 推。
	switch g.WindowMode {
	case "free", "native", "fullscreen":
	case "":
		if g.SmallWindow {
			g.WindowMode = "free"
		}
	default:
		g.WindowMode = ""
		if g.SmallWindow {
			g.WindowMode = "free"
		}
	}
	// SmallWindow 与窗口形态保持同源：窗口下限、容器边框、自动布局规划还在读它，
	// 让它跟着 WindowMode 走，两条路才不会一个开小窗一个不开。
	g.SmallWindow = g.WindowMode == "free"
	g.ContainerMode = normalizeContainerMode(g.ContainerMode, g.Docks)
	g.TemplateID = strings.TrimSpace(g.TemplateID)
	g.Preset = normalizePresetID(g.Preset, g.TemplateID)
	g.PrimaryAspect = normalizePrimaryAspect(g.PrimaryAspect)
	g.AuxAspect = normalizeAuxAspect(g.AuxAspect)
	g.PrimaryKeys = normalizeComposeKeys(g.PrimaryKeys)
	g.Docks = normalizeDocks(g.Docks)
	if !validQualityModes[g.DefMode] {
		g.DefMode = ""
	}
	if !validQualityFps[g.DefFps] {
		g.DefFps = 0
	}
	if !validDisplays[g.DefDisp] {
		g.DefDisp = ""
	}
	// 游戏的全局单实例要求多开同时拉起；旧界面的间隔从未生效，新保存统一清除。
	g.GapSec = 0
	if g.ScreenW <= 0 || g.ScreenH <= 0 {
		g.ScreenW, g.ScreenH = 0, 0
	}
	// 槽位：同一个 accountKey 只能占一个槽（副本是不同 key，可以各占一个），
	// 位置不能是负数。
	seen := make(map[string]bool, len(g.Slots))
	slots := make([]GroupSlot, 0, len(g.Slots))
	for _, s := range g.Slots {
		if s.AccountKey == "" || seen[s.AccountKey] {
			continue
		}
		seen[s.AccountKey] = true
		if !validQualityModes[s.Mode] {
			s.Mode = ""
		}
		if !validQualityFps[s.Fps] {
			s.Fps = 0
		}
		if !validDisplays[s.Display] {
			s.Display = ""
		}
		if s.X < 0 {
			s.X = 0
		}
		if s.Y < 0 {
			s.Y = 0
		}
		if s.W < 0 {
			s.W = 0
		}
		if s.H < 0 {
			s.H = 0
		}
		if s.W == 0 || s.H == 0 {
			s.HasRect = false
		}
		slots = append(slots, s)
	}
	g.Slots = slots
	normalizeSlotZOrders(g.Slots)
	return g
}

// normalizeContainerMode 容器形态的容错：认不出来的按独立窗口处理；
// "分了容器但一个容器配置都没有"也退回独立窗口——否则这批窗口无处可摆。
func normalizeContainerMode(mode string, docks []win.DockContainerConfig) string {
	switch mode {
	case "dock":
		if len(docks) == 0 {
			return "independent"
		}
		return "dock"
	case "independent":
		return "independent"
	default:
		return "independent"
	}
}

// normalizePresetID 规整容器预设 id：合法值原样保留；为空 / 非法时按模板 id 推——
// 自定义模板（id 以 custom- 开头，见前端 ComposeCodeDrawer.vue）归 custom，
// 内置网格模板（compact-grid / strip-2row）归 grid，其余归 auto。
func normalizePresetID(preset, templateID string) string {
	switch preset {
	case "auto", "top", "right", "dual", "grid", "custom":
		return preset
	}
	templateID = strings.TrimSpace(templateID)
	if strings.HasPrefix(templateID, "custom-") {
		return "custom"
	}
	switch templateID {
	case "compact-grid", "strip-2row":
		return "grid"
	}
	return "auto"
}

// normalizePrimaryAspect 主位比例只认引擎与前端都支持的那几档，其余按"跟随模板"（空串）。
func normalizePrimaryAspect(v string) string {
	switch v {
	case "fill", "16:9", "16:10", "4:3", "1:1":
		return v
	}
	return ""
}

// normalizeAuxAspect 辅位比例多支持两个"按数量 / 自动"档。
func normalizeAuxAspect(v string) string {
	switch v {
	case "fill", "auto", "1:1", "4:3", "16:9", "16:10":
		return v
	}
	return ""
}

// normalizeComposeKeys 去空白、去空串、保序去重；全空时返回 nil（下游按"没有主位绑定"处理）。
func normalizeComposeKeys(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, k := range in {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normalizeDocks 收拾多容器配置：补 id / 名字、认显示器标识、清掉没有成员的容器。
//
// 宽高缺失（<=0）时保留 0：SolveDocksLayout 会把这种容器铺满对应显示器的
// 完整工作区，比在这里瞎猜一个尺寸靠谱。
func normalizeDocks(in []win.DockContainerConfig) []win.DockContainerConfig {
	if len(in) == 0 {
		return nil
	}
	out := make([]win.DockContainerConfig, 0, len(in))
	used := make(map[string]bool, len(in))
	for i, d := range in {
		d.ID = strings.TrimSpace(d.ID)
		if d.ID == "" {
			d.ID = fmt.Sprintf("dock-%d", i+1)
		}
		if used[d.ID] {
			continue // 重复 id 会让"按 id 找容器"乱掉，直接丢掉后来的
		}
		used[d.ID] = true
		d.Name = strings.TrimSpace(d.Name)
		if d.Name == "" {
			d.Name = fmt.Sprintf("容器 %d", i+1)
		}
		switch d.Monitor {
		case "primary", "secondary", "custom":
		default:
			d.Monitor = "primary"
		}
		if d.X < 0 {
			d.X = 0
		}
		if d.Y < 0 {
			d.Y = 0
		}
		if d.W < 0 {
			d.W = 0
		}
		if d.H < 0 {
			d.H = 0
		}
		d.TemplateID = strings.TrimSpace(d.TemplateID)
		// 预设：为空补 auto，非法也归 auto（认不出来的值只会让容器页无所适从）
		switch d.Preset {
		case "auto", "top", "right", "dual", "grid", "custom":
		default:
			d.Preset = "auto"
		}
		d.LayoutJSON = sanitizeDockLayoutJSON(d.LayoutJSON)
		d.PrimaryAspect = normalizePrimaryAspect(d.PrimaryAspect)
		d.AuxAspect = normalizeAuxAspect(d.AuxAspect)
		d.PrimaryKeys = normalizeComposeKeys(d.PrimaryKeys)
		d.AccountKeys = normalizeComposeKeys(d.AccountKeys)
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// dockLayoutJSONLimit 单份容器布局 JSON 的上限：超过直接丢弃（只记日志），
// 别让一份失控的排列 JSON 把 groups.json 撑爆。
const dockLayoutJSONLimit = 64 << 10

// sanitizeDockLayoutJSON 规整容器布局 JSON：超 64KB 或不是 JSON 对象的清空并记日志。
func sanitizeDockLayoutJSON(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > dockLayoutJSONLimit {
		logf("容器布局 JSON 超过 %dKB，已忽略", dockLayoutJSONLimit>>10)
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil || obj == nil {
		logf("容器布局 JSON 不是 JSON 对象，已忽略")
		return ""
	}
	return s
}

// normalizeSlotZOrders 只改层级数字，不改槽位顺序；启动顺序仍由原数组决定。
func normalizeSlotZOrders(slots []GroupSlot) {
	order := make([]int, len(slots))
	for i := range order {
		order[i] = i
	}
	rank := func(i int) int {
		if slots[i].ZOrder > 0 {
			return slots[i].ZOrder
		}
		return i + 1
	}
	sort.SliceStable(order, func(i, j int) bool { return rank(order[i]) < rank(order[j]) })
	for z, i := range order {
		slots[i].ZOrder = z + 1
	}
}

// saveGroupFromPayload 把前端传来的结构转成磁盘结构再存。
//
// 坐标基准属于位置记录，不能因为改名字、画质而变成当前屏幕尺寸，
// 否则换屏后的旧坐标会被误判为仍然有效。
func saveGroupFromPayload(p web.GroupPayload) (string, error) {
	g := LaunchGroup{
		ID:        p.ID,
		Name:      p.Name,
		Layout:    p.Layout,
		Cols:      p.Cols,
		Rows:      p.Rows,
		Aspect:    p.Aspect,
		DefMode:   p.DefMode,
		DefFps:    p.DefFps,
		DefDisp:   p.DefDisplay,
		StopFirst: p.StopFirst,
		// 前端是"自动开监控墙"，磁盘上是反向字段；容器模式默认关闭，仅在显式开启时记录 DockAutoWall
		NoAutoWall:   !p.AutoWall,
		DockAutoWall: p.AutoWall && normalizeContainerMode(p.ContainerMode, p.Docks) == "dock",
		AutoEnterOff: p.AutoEnter != nil && !*p.AutoEnter,
		SmallWindow:  p.SmallWindow,
		GapSec:       p.GapSec,
		// 自由小窗 / 多容器这一层的参数：整份落盘，缺一个下次启动就走回传统排列
		WindowMode:    p.WindowMode,
		ContainerMode: p.ContainerMode,
		TemplateID:    p.TemplateID,
		ComposeDSL:    p.ComposeDSL,
		Preset:        p.Preset,
		AutoSwapFocus: p.AutoSwapFocus,
		PrimaryAspect: p.PrimaryAspect,
		AuxAspect:     p.AuxAspect,
		PrimaryKeys:   append([]string(nil), p.PrimaryKeys...),
		Docks:         append([]win.DockContainerConfig(nil), p.Docks...),
		ScreenW:       p.ScreenW,
		ScreenH:       p.ScreenH,
	}
	for _, s := range p.Slots {
		g.Slots = append(g.Slots, GroupSlot{
			AccountKey: s.AccountKey,
			Mode:       s.Mode,
			Fps:        s.Fps,
			Display:    s.Display,
			AutoEnter:  s.AutoEnter,
			Disabled:   s.Disabled,
			X:          s.X,
			Y:          s.Y,
			W:          s.W,
			H:          s.H,
			HasRect:    s.HasRect,
			ZOrder:     s.ZOrder,
		})
	}
	id, err := saveGroup(g)
	if err != nil {
		return "", err
	}
	// 保存后收尾：组里已经不走容器（或容器被删掉）的，连同里面的游戏一起关掉。
	closeRemovedGroupDocks(g)
	return id, nil
}

func loadGroups() ([]LaunchGroup, error) {
	b, err := secretfile.ReadFile(groupsPath())
	if err != nil {
		return nil, err
	}
	var list []LaunchGroup
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func saveGroups(list []LaunchGroup) error {
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return secretfile.WriteFile(groupsPath(), b, 0o600)
}

// groupsView 给界面用的启动组清单。
//
// 带上每个槽位的账号显示名和"这个号还在不在"：账号被删掉以后，
// 组里那条槽位不能静默消失（用户会以为配置丢了），要能显示成"已删除的账号"。
func groupsView() []map[string]any {
	list, err := loadGroups()
	if err != nil || len(list) == 0 {
		return []map[string]any{}
	}
	accs, _ := loadAccounts()
	byKey := make(map[string]Account, len(accs))
	for _, a := range accs {
		byKey[accountKey(a)] = a
	}

	out := make([]map[string]any, 0, len(list))
	for _, g := range list {
		g.Slots = append([]GroupSlot(nil), g.Slots...)
		normalizeSlotZOrders(g.Slots)
		slots := make([]map[string]any, 0, len(g.Slots))
		missing := 0
		for _, s := range g.Slots {
			a, ok := byKey[s.AccountKey]
			name := "已删除的账号"
			if ok {
				name = displayName(a)
			} else {
				missing++
			}
			slots = append(slots, map[string]any{
				"accountKey": s.AccountKey,
				"name":       name,
				"missing":    !ok,
				"mode":       s.Mode,
				"fps":        s.Fps,
				"display":    s.Display,
				"autoEnter":  s.AutoEnter,
				"disabled":   s.Disabled,
				"x":          s.X, "y": s.Y, "w": s.W, "h": s.H,
				"hasRect": s.HasRect,
				"zOrder":  s.ZOrder,
			})
		}
		out = append(out, map[string]any{
			"id":         g.ID,
			"name":       g.Name,
			"layout":     g.Layout,
			"cols":       g.Cols,
			"rows":       g.Rows,
			"aspect":     g.Aspect,
			"defMode":    g.DefMode,
			"defFps":     g.DefFps,
			"defDisplay": g.DefDisp,
			"stopFirst":  g.StopFirst,
			"autoWall":   groupAutoWallEnabled(g),
			// 自动进入总开关：磁盘上是反向字段，界面要正向
			"autoEnter":   !g.AutoEnterOff,
			"smallWindow": g.SmallWindow,
			"gapSec":      g.GapSec,
			// 自由小窗 / 多容器：前端草稿组与正式组是同一套字段，必须整份下发，
			// 否则"打开组 → 微调 → 保存"会把模板、主位比例悄悄丢掉。
			"windowMode":    g.WindowMode,
			"containerMode": g.ContainerMode,
			"templateId":    g.TemplateID,
			"composeDsl":    g.ComposeDSL,
			"preset":        g.Preset,
			"autoSwapFocus": g.AutoSwapFocus,
			"primaryAspect": g.PrimaryAspect,
			"auxAspect":     g.AuxAspect,
			"primaryKeys":   keysOrEmpty(g.PrimaryKeys),
			"docks":         docksOrEmpty(g.Docks),
			"screenW":       g.ScreenW,
			"screenH":       g.ScreenH,
			"slots":         slots,
			"missing":       missing,
			"updated":       fmtStamp(g.UpdatedAt),
		})
	}
	return out
}

// keysOrEmpty 让 JSON 里永远是数组而不是 null：前端拿到 null 会静默变成 undefined。
func keysOrEmpty(keys []string) []string {
	if keys == nil {
		return []string{}
	}
	return keys
}

// docksOrEmpty 同上：null 会让界面把"没有容器"错当成"后端不支持"。
func docksOrEmpty(docks []win.DockContainerConfig) []win.DockContainerConfig {
	if docks == nil {
		return []win.DockContainerConfig{}
	}
	return docks
}

// nextGroupID 必须在 groupsMu 内使用：删除组后列表长度会回退，不能拿长度作为唯一序号。
func nextGroupID(list []LaunchGroup, stamp int64) string {
	used := make(map[string]bool, len(list))
	for _, g := range list {
		used[g.ID] = true
	}
	for {
		id := fmt.Sprintf("g%d", stamp)
		if !used[id] {
			return id
		}
		stamp++
	}
}

// saveGroup 新建或更新一套启动组，返回它的 id。
func saveGroup(g LaunchGroup) (string, error) {
	g = normalizeGroup(g)
	now := time.Now().Unix()

	groupsMu.Lock()
	defer groupsMu.Unlock()
	list, err := loadGroups()
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("读启动组失败: %w", err)
	}

	if g.ID == "" {
		g.ID = nextGroupID(list, time.Now().UnixNano())
		g.CreatedAt = now
	}
	g.UpdatedAt = now
	replaced := false
	for i := range list {
		if list[i].ID != g.ID {
			continue
		}
		if g.CreatedAt == 0 {
			g.CreatedAt = list[i].CreatedAt
		}
		// 兼容旧调用方漏传基准：宁可沿用旧屏幕，也不能把旧位置认作当前屏幕。
		if g.ScreenW == 0 || g.ScreenH == 0 {
			g.ScreenW, g.ScreenH = list[i].ScreenW, list[i].ScreenH
		}
		list[i] = g
		replaced = true
		break
	}
	if !replaced {
		list = append(list, g)
	}
	if err := saveGroups(list); err != nil {
		return "", fmt.Errorf("保存启动组失败: %w", err)
	}
	return g.ID, nil
}

// deleteGroup 删除一套启动组。找不到也算成功（幂等）：
// 用户连点两次删除不该看到报错。
func deleteGroup(id string) error {
	if id == "" {
		return fmt.Errorf("缺少启动组")
	}
	groupsMu.Lock()
	defer groupsMu.Unlock()
	list, err := loadGroups()
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读启动组失败: %w", err)
	}
	out := list[:0]
	for _, g := range list {
		if g.ID != id {
			out = append(out, g)
		}
	}
	return saveGroups(out)
}
