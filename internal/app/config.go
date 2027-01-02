package app

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"time"

	"skylogin/internal/win"

	"skylogin/internal/secretfile"
)

// Config 是用户的本地设置。
type Config struct {
	SkyExe        string `json:"sky_exe"`                   // 手动指定光遇主程序路径
	MpayDeviceID  string `json:"mpay_device_id"`            // 本机在 MPay 登记的设备 id
	MpayDeviceKey string `json:"mpay_device_key,omitempty"` // 登记时服务器给的 key

	// 官方登录窗的调试参数（设置页「开发者调试」里改，普通用户不用管）。
	// 以前这些是 %APPDATA%\SkyLogin 下的 .on 开关文件，测试时来回建删很容易搞混，
	// 改成界面上可见可改。
	MpayDebugDLL        string `json:"mpay_debug_dll,omitempty"`         // game | platform
	MpayDebugGame       string `json:"mpay_debug_game,omitempty"`        // a50 | ma75
	MpayDebugSkipLogout bool   `json:"mpay_debug_skip_logout,omitempty"` // 打开窗口前不清旧登录态
	MpayDebugDataPath   string `json:"mpay_debug_data_path,omitempty"`   // 自定义数据目录
	DeviceUniqueID      string `json:"device_unique_id,omitempty"`       // 登记用的唯一串（随机模式下保存）
	DeviceIDMode        string `json:"device_id_mode,omitempty"`         // fingerprint | random | custom

	// 按本机指纹申请过的那一个设备号，单独留一份底账。
	// 用户中途切到「手动/重新申请」再切回「按本机」时，直接恢复这个号，
	// 而不是又去服务器换一个新的。
	FingerprintDeviceID  string `json:"fingerprint_device_id,omitempty"`
	FingerprintDeviceKey string `json:"fingerprint_device_key,omitempty"`
	FingerprintUniqueID  string `json:"fingerprint_unique_id,omitempty"`
	CloseLauncher        *bool  `json:"close_launcher,omitempty"` // 启动前是否关闭发烧平台，默认 true

	// 多开镜像目录（第 2 个客户端从这里启动）。空 = 游戏所在盘的 \SkyLoginMirror。
	MirrorDir string `json:"mirror_dir,omitempty"`

	// 自动保存游戏截图与录屏：默认开。
	// 多开镜像启动时将 images / Record\Record 直接链接到账号文件夹（不支持链接时降级为清理前复制）；
	// 单开本体目录在游戏退出时按启动前快照增量复制到账号文件夹。
	AutoSaveScreenshots *bool  `json:"auto_save_screenshots,omitempty"`
	ScreenshotDir       string `json:"screenshot_dir,omitempty"` // 空 = 默认「用户图片\sky」

	// 标签分组的显式顺序，新标签由界面追加，不改账号本身的标签。
	AccountTagOrder []string `json:"account_tag_order,omitempty"`
	// 左栏宽度（像素）。用户能拖，拖完存这里；0 表示用默认值。
	RailWidth int `json:"rail_width,omitempty"`

	// 界面壳偏好：0=账号库 1=此刻 2=控制台 3=晨白（见前端 shellkit）。
	// WebView2 每次端口随机，localStorage 记不住，所以存后端。
	UiShell int `json:"ui_shell,omitempty"`

	// 监控墙上次的窗口位置尺寸（W/H 为 0 = 还没记过，用默认值）。
	WallX int `json:"wall_x,omitempty"`
	WallY int `json:"wall_y,omitempty"`
	WallW int `json:"wall_w,omitempty"`
	WallH int `json:"wall_h,omitempty"`

	// 主界面上次的窗口位置尺寸（物理像素，见 win/wingeo.go）。
	// WinScreenW/H 是记录时的主屏物理分辨率：恢复前先对一对，
	// 屏幕换过（换显示器/改分辨率）就丢弃记录，按默认算法重新开。
	WinX       int `json:"win_x,omitempty"`
	WinY       int `json:"win_y,omitempty"`
	WinW       int `json:"win_w,omitempty"`
	WinH       int `json:"win_h,omitempty"`
	WinScreenW int `json:"win_screen_w,omitempty"`
	WinScreenH int `json:"win_screen_h,omitempty"`
	// WinMax = 1 表示关窗时是最大化；恢复时先摆 WinX/Y/W/H（还原矩形）再最大化
	WinMax int `json:"win_max,omitempty"`
	// MaskTitles = false 表示游戏窗口标题 / 监控墙标签不打码；缺省 = 打码（true）
	MaskTitles *bool `json:"mask_titles,omitempty"`
	// 公告与更新弹窗的"已读"状态：WebView2 端口随机、localStorage 记不住，
	// 所以存这里（与界面壳偏好同因同解）
	ReleaseAnnSeen       int `json:"release_ann_seen,omitempty"`
	UpdateDismissedBuild int `json:"update_dismissed_build,omitempty"`
	// UpdatePendingBuild = 云端提示过、等用户更新的构建号；用户更新到位后
	// 弹一次「已更新到 vX」然后清零——实现"更新后弹一次，之后不再弹"
	UpdatePendingBuild int `json:"update_pending_build,omitempty"`

	// 多开默认设置：启动前写进每个客户端的 preferences.sav（internal/prefs）。
	// 画质用游戏认识的名字（实测见过 LowPower / Presentation），空 = 跟随游戏；
	// 帧率 0 = 跟随游戏。窗口模式恒为开（排列的前提）。
	MultiQualityMode string `json:"multi_quality_mode,omitempty"`
	MultiQualityFps  int    `json:"multi_quality_fps,omitempty"`

	// 鼠标守护：防后台客户端自认持有鼠标 + 游戏内按住 Alt 必释放鼠标（不影响其他应用）。
	// MouseArbiterMin: 0 = 默认 3 分钟上限（并在全部登录/进入游戏后 10 秒提前结束）；
	// >0 = 自定义上限分钟数（同样在全部登录/进入游戏后 10 秒提前结束）；<0（如 -1）= 全程守护。
	MouseArbiterEnabled bool `json:"mouse_arbiter_enabled,omitempty"`
	MouseArbiterMin     int  `json:"mouse_arbiter_min,omitempty"`

	// LaunchStaggerMs 多开/启动组顺序拉起相邻客户端的错峰间隔（毫秒）。
	// 0 = 默认 800ms（配合启动期标题守卫，平滑摊平 CPU/磁盘/Vulkan 启动峰值）；
	// 负数 = 关闭错峰（0ms）；正数自动钳制在 100~5000ms。
	LaunchStaggerMs int `json:"launch_stagger_ms,omitempty"`
	// MaxLaunchFailuresLimit 多开连续启动失败熔断阈值。
	// 0 = 默认 3 次；负数 = 关闭熔断；正数钳制在 1~10 次。
	MaxLaunchFailuresLimit int `json:"max_launch_failures,omitempty"`

	// 自动进入：平台签票（op14 发出）后的 10 秒内，替用户点一下登录界面上的
	// 播放按钮。两个默认值分别管单开和多开；账号上还有一份单独的覆盖
	// （Account.AutoEnter），nil = 跟随这里。默认都开。
	AutoEnterPlay  *bool `json:"auto_enter_play,omitempty"`
	MultiAutoEnter *bool `json:"multi_auto_enter,omitempty"`
	// ReplyBurst / ReplyWindowMs 发票节流：每 window 最多回 burst 个，
	// 其余排队。默认 3 个 / 150ms，现场要改直接改配置即可。
	TicketBurst    int `json:"ticket_burst,omitempty"`
	TicketWindowMs int `json:"ticket_window_ms,omitempty"`
	// 后台省资源：多开时只有前台客户端用满速，其余切到 Windows 后台模式
	// （EcoQoS），并定期压缩工作集。默认关——未显式开启时不强限 CPU、
	// 不换出内存，避免游戏卡顿和启动期掉号；开启后 IdleTrimSec > 0
	// 才会按该间隔压缩工作集。
	IdlePowerSave *bool `json:"idle_power_save,omitempty"`
	IdleTrimSec   int   `json:"idle_trim_sec,omitempty"`
	// IdleCPUPercent 后台客户端的 CPU 硬上限（占整机百分比）。
	// 0（或负数）= 不设 CPU 硬上限（只降优先级）；正数才生效，
	// 且最小钳到 15%、最大 100%。
	IdleCPUCap int `json:"idle_cpu_percent,omitempty"`
	// AutoEnterSlotMs 多开时每个账号的"点按钮"槽位（毫秒）。
	// 0 = 默认 4000；开的号越多，整批耗时就是 数量 × 这个值。
	AutoEnterSlotMs int `json:"auto_enter_slot_ms,omitempty"`

	// 小窗口模式：突破引擎 1024×720 的窗口下限（摆放改走
	// SetWindowPos + SWP_NOSENDCHANGING，引擎不再拦截尺寸）。默认关；
	// 开启后平铺容量按 SmallWindowMinW/H 算（0 = 默认 640×360）。
	SmallWindow     *bool `json:"small_window,omitempty"`
	SmallWindowMinW int   `json:"small_window_min_w,omitempty"`
	SmallWindowMinH int   `json:"small_window_min_h,omitempty"`

	// 容器边框：给小窗口套上登录器自己的标题栏和外框（游戏窗去边框，
	// 中间挖空可直接玩；拖标题条/边框由登录器接管，引擎收不到尺寸提议）。
	// 依赖小窗口模式，默认关。
	ContainerFrame *bool `json:"container_frame,omitempty"`

	// a50（发烧平台）上下文的设备号：签票走 a50 优先时用它。
	// MPay 的设备号按上下文发：本机指纹登记的号属于 ma75，a50 不认识，
	// 拿去签 a50 的票每张都会被当成新设备（登录设备列表一条条涨）。
	// 用同一个 unique_id 在 a50 再登记一遍即可长期复用。
	A50DeviceID  string `json:"a50_device_id,omitempty"`
	A50DeviceKey string `json:"a50_device_key,omitempty"`

	// 备用 a50 签票设备号：供历史短信账号等 acc.DeviceID 恰好等于 A50DeviceID
	// 的账号在渠道签发（create_login/confirm_login）时避开同设备自扫。
	// 同设备 confirm_login 会立刻触发 MPay 1311（临时失效约 2~3 分钟）并导致游戏拒票。
	A50AltDeviceID  string `json:"a50_alt_device_id,omitempty"`
	A50AltDeviceKey string `json:"a50_alt_device_key,omitempty"`

	// AgreementAcceptedVersion 用户已同意的协议版本号；< CurrentAgreementVersion 时首次启动弹窗确认。
	AgreementAcceptedVersion int `json:"agreement_accepted_version,omitempty"`
}

// CurrentAgreementVersion 当前用户协议版本号。
const CurrentAgreementVersion = 1

// UserAgreementAccepted 判断用户是否已同意当前版本的用户协议。
func (c Config) UserAgreementAccepted() bool {
	return c.AgreementAcceptedVersion >= CurrentAgreementVersion
}

// MaskTitlesEnabled 返回打码开关，未设置时默认开启。
func (c Config) MaskTitlesEnabled() bool {
	if c.MaskTitles == nil {
		return true
	}
	return *c.MaskTitles
}

// CloseLauncherEnabled 返回设置值，未设置时默认开启。
func (c Config) CloseLauncherEnabled() bool {
	if c.CloseLauncher == nil {
		return true
	}
	return *c.CloseLauncher
}

// AutoEnterPlayEnabled 单开时是否自动点播放按钮，未设置时默认开启。
func (c Config) AutoEnterPlayEnabled() bool {
	if c.AutoEnterPlay == nil {
		return true
	}
	return *c.AutoEnterPlay
}

// MultiAutoEnterEnabled 多开时是否自动点播放按钮，未设置时默认开启。
func (c Config) MultiAutoEnterEnabled() bool {
	if c.MultiAutoEnter == nil {
		return true
	}
	return *c.MultiAutoEnter
}

// LaunchStagger 返回多开顺序拉起相邻客户端的错峰间隔。
// 0 = 默认 800ms；负数 = 0（关闭错峰）；正数钳制在 100ms~5000ms。
func (c Config) LaunchStagger() time.Duration {
	if c.LaunchStaggerMs < 0 {
		return 0
	}
	if c.LaunchStaggerMs == 0 {
		return defaultLaunchStagger
	}
	ms := c.LaunchStaggerMs
	if ms < 100 {
		ms = 100
	}
	if ms > 5000 {
		ms = 5000
	}
	return time.Duration(ms) * time.Millisecond
}

// MaxLaunchFailures 返回多开连续启动失败熔断阈值（0 = 关闭）。
func (c Config) MaxLaunchFailures() int {
	return NormalizeMaxLaunchFailures(c.MaxLaunchFailuresLimit)
}

// AutoSaveScreenshotsEnabled 自动保存游戏截图与录屏的开关，未设置时默认开启。
func (c Config) AutoSaveScreenshotsEnabled() bool {
	if c.AutoSaveScreenshots == nil {
		return true
	}
	return *c.AutoSaveScreenshots
}

// IdlePowerSaveEnabled 后台省资源开关。默认关：后台省资源会强限 CPU 并
// 换出内存，未显式开启时容易导致游戏卡顿和启动期掉号，宁可多费电也要稳。
func (c Config) IdlePowerSaveEnabled() bool {
	if c.IdlePowerSave == nil {
		return false
	}
	return *c.IdlePowerSave
}

// SmallWindowEnabled 小窗口模式开关，默认关（保持引擎 1024×720 下限）。
func (c Config) SmallWindowEnabled() bool {
	return c.SmallWindow != nil && *c.SmallWindow
}

// SmallWindowFloorW/H 小窗口模式的规划下限。0/越界 = 默认 640×360；
// 硬下限 320×180（再小 UI 布局失效、鼠标点不中控件），上限取引擎
// 下限（等于引擎下限就没有"小"的意义了）。
func (c Config) SmallWindowFloorW() int {
	w := c.SmallWindowMinW
	if w < win.HardSmallFloorW || w >= win.EngineMinW {
		w = win.DefaultSmallFloorW
	}
	return w
}

func (c Config) SmallWindowFloorH() int {
	h := c.SmallWindowMinH
	if h < win.HardSmallFloorH || h >= win.EngineMinH {
		h = win.DefaultSmallFloorH
	}
	return h
}

// syncSmallWindowFloor 把配置里的小窗口下限推给 win 层（排列规划与
// 摆放都从那里取生效值）。启动时和改设置后各调一次。
func syncSmallWindowFloor() {
	c := loadConfig()
	w, h := 0, 0
	if c.SmallWindowEnabled() {
		w, h = c.SmallWindowFloorW(), c.SmallWindowFloorH()
	}
	win.SetSmallWindowFloor(c.SmallWindowEnabled(), w, h)
}

// ContainerFrameEnabled 容器边框开关，开启小窗口模式时默认开启（避免拖动回弹到 1024×720）。
func (c Config) ContainerFrameEnabled() bool {
	if !c.SmallWindowEnabled() {
		return false
	}
	return c.ContainerFrame == nil || *c.ContainerFrame
}

// syncContainerFrames 把容器边框开关推给 win 层。启动时和改设置后各调一次。
func syncContainerFrames() {
	c := loadConfig()
	win.SetContainerFrames(c.ContainerFrameEnabled())
}

// wrapFramesFor 给正在运行的客户端套上容器边框（排列完成后调用）。
// 只要容器开关已激活（全局开启或启动组开启），就执行包裹。
func wrapFramesFor(pids []uint32) {
	if !win.FramesEnabledNow() || len(pids) == 0 {
		return
	}
	labels := clientLabels()
	for i, pid := range pids {
		if h := win.MainWindowOfPID(pid); h != 0 {
			win.WrapCell(h, labels[pid], i+1)
		}
	}
}

// unwrapAllFrames 解掉全部容器并恢复系统标题栏（关闭开关时用）。
func unwrapAllFrames() {
	win.UnwrapAll()
}

// IdleCPUPercent 后台客户端的 CPU 硬上限（占整机百分比）。
//
// 0（或负数）= 不设 CPU 硬上限，只靠后台优先级压；只有用户显式配置了
// 正整数才限制，并保证最小不低于 15%、上限 100%（低于 15% 会把游戏
// 压到掉线边缘，没有实际意义）。
func (c Config) IdleCPUPercent() int {
	v := c.IdleCPUCap
	if v <= 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	if v < 15 {
		return 15
	}
	return v
}

// IdleTrimInterval 后台客户端压缩工作集的间隔；只有显式配置了正的
// IdleTrimSec 才返回对应时长，否则返回 0（默认不调用 EmptyWorkingSet
// 强行换出工作集，避免启动期和前台游玩时内存被无谓换出）。
func (c Config) IdleTrimInterval() time.Duration {
	if c.IdleTrimSec <= 0 {
		return 0
	}
	return time.Duration(c.IdleTrimSec) * time.Second
}

// ReplyBurst / ReplyWindow 发票节流参数（默认 3 个 / 150ms，
// 与 clients.go 里的 defaultReplyBurst/defaultReplyWindow 保持一致）。
func (c Config) ReplyBurst() int {
	if c.TicketBurst <= 0 {
		return 3
	}
	return c.TicketBurst
}

func (c Config) ReplyWindow() time.Duration {
	ms := c.TicketWindowMs
	if ms <= 0 {
		ms = 150
	}
	if ms < 20 {
		ms = 20
	}
	return time.Duration(ms) * time.Millisecond
}

// AutoEnterSlot 多开时每个窗口的点击计时：默认 10 秒，限制在 1~30 秒。
//
// 每个窗口单独算，排队等别的窗口的时间不算（见 autoenter.go）。
func (c Config) AutoEnterSlot() time.Duration {
	ms := c.AutoEnterSlotMs
	if ms <= 0 {
		return autoEnterSlotDefault
	}
	if ms < 1000 {
		ms = 1000
	}
	if ms > 30000 {
		ms = 30000
	}
	return time.Duration(ms) * time.Millisecond
}

func configPath() string { return filepath.Join(dataDir(), "config.json") }

// configMu 串行化配置的"读-改-写"。
//
// 为什么必须有：saveConfig 是整文件覆盖，而界面上每个开关都走
// "loadConfig → 改一个字段 → saveConfig"。两个 goroutine 同时这么做时，
// 后写的那个会把先写的那份**旧快照**带回去，等于把对方的修改吞掉
// （典型：拖完左栏宽度立刻关窗，窗口位置没存上）。
var configMu sync.Mutex

// updateConfig 串行地改配置：mut 里只改需要的字段，返回错误就不落盘。
func updateConfig(mut func(*Config) error) error {
	configMu.Lock()
	defer configMu.Unlock()
	c := loadConfig()
	if err := mut(&c); err != nil {
		return err
	}
	return saveConfig(c)
}

func loadConfig() Config {
	var c Config
	b, err := secretfile.ReadFile(configPath())
	if err == nil {
		_ = json.Unmarshal(b, &c)
		// 旧版明文：解析成功立即升级成加密存储
		if !secretfile.IsEncrypted(configPath()) {
			_ = saveConfig(c)
		}
	}
	return c
}

func saveConfig(c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return secretfile.WriteFile(configPath(), b, 0o600)
}

// 左栏宽度的允许范围与默认值。
const (
	RailWidthDefault = 288
	RailWidthMin     = 220
	RailWidthMax     = 520
)

// saveRailWidth 保存用户拖出来的左栏宽度（越界会被夹回范围内）。
func saveRailWidth(w int) error {
	if w < RailWidthMin {
		w = RailWidthMin
	}
	if w > RailWidthMax {
		w = RailWidthMax
	}
	return updateConfig(func(c *Config) error {
		c.RailWidth = w
		return nil
	})
}

// saveWallRect 保存监控墙窗口的位置尺寸（拖拽结束/关闭时回传）。
func saveWallRect(x, y, w, h int) error {
	return updateConfig(func(c *Config) error {
		c.WallX, c.WallY, c.WallW, c.WallH = x, y, w, h
		return nil
	})
}

// saveWinRect 保存主界面的窗口位置尺寸（物理像素 + 当时的主屏分辨率，
// 由 win 层停稳后/关窗前回传）。
func saveWinRect(x, y, w, h, screenW, screenH int, zoomed bool) error {
	return updateConfig(func(c *Config) error {
		c.WinX, c.WinY, c.WinW, c.WinH = x, y, w, h
		c.WinScreenW, c.WinScreenH = screenW, screenH
		if zoomed {
			c.WinMax = 1
		} else {
			c.WinMax = 0
		}
		return nil
	})
}

// saveShell 保存界面壳偏好。存储用 1-based（0..3 → 1..4）：
// 0 留给"从未设置"，让 LoadShell 能区分"没选过"（回默认壳=控制台）
// 和"明确选了账号库（索引 0）"。
func saveShell(shell int) error {
	if shell < 0 || shell > 3 {
		shell = 0
	}
	return updateConfig(func(c *Config) error {
		c.UiShell = shell + 1
		return nil
	})
}

// loadShellIndex 读壳偏好；从未设置返回 -1（前端用默认壳=控制台）。
func loadShellIndex() int {
	v := loadConfig().UiShell
	if v <= 0 || v > 4 {
		return -1
	}
	return v - 1
}
