package web

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/skip2/go-qrcode"

	"skylogin/internal/channel"
	"skylogin/internal/huawei"
	"skylogin/internal/release"
	"skylogin/internal/win"
)

// 前端构建产物（web/ 目录用 Vite 构建到这里）。
//
// 改界面：cd web && npm run build，再 go build 就是最新界面。
//
//go:embed dist
var assets embed.FS

// LoginState 是扫码登录的当前状态。
type LoginState struct {
	Status   string `json:"status"` // idle|waiting|scanned|ok|error
	Message  string `json:"message"`
	QR       string `json:"qr"` // data:image/png;base64,...
	Nick     string `json:"nick"`
	Player   string `json:"player"`
	ExpireAt int64  `json:"expireAt"` // 二维码过期时间（unix 毫秒）
	Attempt  int    `json:"attempt"`
	Steps    []int  `json:"steps"` // 1=等待扫码 2=已扫码 3=完成
}

// Hooks 是业务回调集合，由 app 层注入，避免 web 包反向依赖。
type Hooks struct {
	OnLogin   func(*huawei.Client, *huawei.ScanCode, *huawei.ScanReply) (string, string, error)
	Accounts  func() []map[string]any
	Start                 func() (string, error)
	StartAccount          func(id string) (string, error)
	CreateAccountShortcut  func(id string) (string, error)
	CreateGroupShortcut    func(id string) (string, error)
	CreateLauncherShortcut func() (string, error)
	AcceptAgreement       func() error
	QuitApp               func()
	StartMany             func(ids []string) (string, error)
	// StartManyLayout 多开并自动排列。参数结构里同时带着传统网格参数与
	// 自由小窗参数；WindowMode 为空 = 传统网格，行为与旧版完全一致。
	StartManyLayout func(o MultiLaunchOptions) (string, error)
	Arrange         func(cols, rows, w, h int) error
	WallToggle      func() (string, error)
	// WindowControl 主窗口按钮动作：min / max（最大化与还原切换）/ close。
	// 窗口是无边框的，标题栏由前端自绘，系统不再提供这三个按钮。
	WindowControl func(action string) error
	// WindowDrag 让主窗口进入系统拖动循环（前端标题栏 mousedown 时调）。
	WindowDrag func()
	// WindowResize 从主窗口边缘/角拖拽调整尺寸（前端边缘热区 pointerdown 时调）。
	WindowResize func(edge string)
	// WindowZoomed 返回主窗口当前是否处于最大化状态。
	WindowZoomed func() bool
	// WindowFocus 将主窗口恢复显示并置前。
	WindowFocus func() bool
	// WindowSuspend 挂起/恢复主界面 WebView（窗口不可见时省内存）。
	WindowSuspend func(on bool)
	StopAccount   func(id string) error
	Status        func() string
	Select        func(string) error
	Rename        func(string, string) error
	SetGameID     func(string, string) error
	Delete        func(string) error
	// GameSettings 保存某行账号的"游戏设置"：画质 / 帧率 / 显示方式 / 自动进入。
	// mode 空 = 跟随游戏，fps 0 = 跟随游戏，display 空 = 跟随游戏，
	// autoEnter nil = 跟随全局。
	GameSettings  func(id, mode string, fps int, display string, autoEnter *bool) error
	SetMaskTitles func(on bool) bool
	// GetBuild 返回 CI 注入的构建号（本地构建为 0）。
	GetBuild func() int
	// SetReleaseState 记录公告已读序号与被忽略的更新构建号。
	SetReleaseState func(annSeen, dismissedBuild, pendingBuild int) error
	// GetProvenance 查询当前可执行文件的官方正版构建溯源状态。
	GetProvenance func(refresh bool) map[string]any
	// UpdateInstallMode 更新运行模式偏好（固定位置/绿色）、版本冲突处理策略、迁移重启或清理旧固定副本。
	UpdateInstallMode func(InstallModeUpdate) (map[string]any, error)
	// StartReleaseDownload 启动应用内更新包的后台下载与校验。
	StartReleaseDownload func(req release.Latest) (release.DownloadState, error)
	// GetReleaseDownloadStatus 查询应用内更新下载任务的进度与状态。
	GetReleaseDownloadStatus func() release.DownloadState
	// CancelReleaseDownload 取消正在进行的应用内更新下载。
	CancelReleaseDownload func()
	// ApplyReleaseUpdate 执行已暂存更新包的原子替换并重启应用。
	ApplyReleaseUpdate func(forceUnverified bool) error
	// OpenURL 用系统浏览器打开下载渠道链接（白名单在 release 包里）。
	OpenURL func(url string) error
	// Duplicate 创建一条账号的副本（同 PlayerID 的第二条本地记录，键 xxx-2）。
	// region 是副本自己的渠道（空 = 先不选），可与原行不同。
	Duplicate func(id, name, region string) (string, error)
	// ListSubAccounts 拉取同主号下全部游戏小号列表（九游 / vivo）。
	ListSubAccounts func(accountID string) (map[string]any, error)
	// AddSubAccount 一键添加或切换到同主号下的指定小号。
	AddSubAccount func(sourceID, subID, nickname string) (map[string]any, error)
	// SetRegion 设置某条账号记录的所选渠道（仅网易官方账号）。
	SetRegion func(id, region string) error
	// SetTags 保存某条账号记录的标签（副本与原件各存各的，互不影响）。
	SetTags     func(id string, tags []string) error
	SetTagOrder func(tags []string) ([]string, error)
	// Tags 全部标签的聚合清单（名称 + 命中数），给列表的标签视图和筛选条用。
	Tags func() []map[string]any
	// Reorder 按给定顺序重排账号行序（列表顺序 = 文件行序）。
	// 未提到的行保持原相对顺序追加在末尾；未知 id 忽略。
	Reorder func(ids []string) error

	// Groups 全部启动组（含槽位的账号显示名与"账号是否还在"）。
	Groups func() []map[string]any
	// Monitors 当前已连接显示器工作区列表（主屏在前）。
	Monitors func() []win.ComposeRect
	// SaveGroup 新建/更新一套启动组，返回 id。
	SaveGroup func(p GroupPayload) (string, error)
	// DeleteGroup 删除一套启动组（不存在也算成功）。
	DeleteGroup func(id string) error
	// LaunchGroup 按一套启动组拉起客户端：先停旧的 → 再拉新的 → 按记录的位置摆。
	LaunchGroup func(id string) (string, error)
	// LaunchGroupEx 支持 skipFailed（部分账号失效时由用户确认后跳过继续）。
	LaunchGroupEx func(id string, skipFailed bool) (string, error)
	// ClientRects 读当前运行中客户端的窗口矩形，给「记住当前各窗口位置」用。
	ClientRects func() []map[string]any
	// LayoutPlan 与实际排列共享物理尺寸规划，预览不触碰运行窗口。
	LayoutPlan func(win.LayoutRequest) win.LayoutPlan
	// HeadlessLogin 用账号密码无头添加/更新网易账号（不弹网易登录窗）。
	// 返回给界面用的结果（id / name / existed / region）。
	HeadlessLogin func(user, password, region, name string) (map[string]any, error)
	// Relogin 用保存的密码自动重登某个账号（界面「刷新凭证」用）。
	// 没存密码时返回错误，界面据此转成弹输入框。
	Relogin func(id string) (map[string]any, error)
	// HostPool 返回寄宿池状态：哪些账号能当宿主、槽里记着谁。
	HostPool     func() any
	Settings     func() map[string]any
	SaveSettings func(skyExe, deviceID, mirrorDir *string, closeLauncher *bool, multiQuality *string, multiFps *int, mouseArbiter *bool, arbiterMin *int, autoEnterPlay *bool, multiAutoEnter *bool, autoEnterSlotMs *int, smallWindow *bool, smallMinW, smallMinH *int, containerFrame *bool, autoSaveScreenshots *bool, screenshotDir *string) error
	// SaveMpayDebug 保存官方登录窗的调试参数（用哪份 DLL / 哪个 game id / 是否跳过清理）。
	SaveMpayDebug func(dll, game string, skipLogout bool, dataPath string) error
	// MpayChannelStart 打开官方登录窗并强制用游戏身份（ma75），让渠道服 App 也能扫码。
	MpayChannelStart func() error
	// ChannelScanInfo 给界面用的「渠道服扫码」说明（支持哪些渠道、各自注意什么）。
	ChannelScanInfo func() map[string]any
	// LoginMethods 给界面用的「添加账号」入口清单（渠道 × 登录方式）。
	// 界面不再硬编码渠道，后端少一项界面就少一行。
	LoginMethods func() map[string]any
	Cleanup      func(accounts, cache, logs bool) ([]string, error)
	OpenLogs     func() error
	PickPath          func() (string, error)
	PickFolder        func(title string) (string, error)
	OpenScreenshotDir func() error
	// ExportData 弹出保存对话框并导出跨设备备份压缩包（.zip），返回保存路径（取消返回空串）。
	ExportData func() (string, error)
	// ImportData 弹出文件选择对话框并从 .zip 或旧版 .json 备份恢复数据，返回结果统计或取消标记。
	ImportData func() (map[string]any, error)
	ScanStart   func(hostUserID string) (map[string]any, error)
	ScanSetHost func(hostUserID string)
	ScanStop    func()
	ScanNow     func() map[string]any
	// 渠道网页登录（B站 / 4399 / vivo 共用一套，key 区分）
	ChannelLoginStart  func(key, targetUserID string) error
	ChannelLoginStatus func(key string) map[string]any
	// 渠道协议登录（九游账号密码）：不开窗，Go 侧直接算凭证，
	// 进度复用 ChannelLoginStatus（其中 ask 非空时要弹表单）。
	ChannelPasswordStart func(key, method string) error
	ChannelAnswer        func(key string, vals map[string]string) error
	// ChannelCancel 取消正在进行的协议登录（用户关掉扫码对话框时调）。
	// 不取消的话 tracker 会一直占着，5 分钟内无法重新登录。
	ChannelCancel func(key string)
	AuthHint      func() map[string]any
	LaunchAlert   func() map[string]any
	// GameUpdate 给界面用的游戏版本比对结果（启动时后台查，落后提示去发烧平台更新）。
	GameUpdate func() map[string]any
	// GameUpdateCheck 立刻重新查一次游戏版本（界面点「重新检查」用）。
	GameUpdateCheck func() map[string]any
	// GameUpdateOpenPlatform 打开发烧平台本体（没有就退回官网）。
	GameUpdateOpenPlatform func() error
	Version                func() string
	Reregister             func(mode string) (string, error)
	SetDeviceID            func(id string) error
	SMSSend                func(mobile string) error
	SMSLogin               func(mobile, code, targetUserID string) error
	WebLoginStart          func(targetUserID string) error
	WebLoginStatus         func() map[string]any
	MpayLoginStart         func(targetUserID string) error
	MpayLoginStatus        func() map[string]any
	MpayLoginCancel        func()
	SaveRailWidth          func(width int) error
	SaveShell              func(shell int) error
	LoadShell              func() int
	MouseState             func() map[string]any // 诊断：多开时鼠标占用与仲裁状态

	// WebView2 单页容器控制面回调
	DockState          func(dockID string) (any, bool)
	DockSaveLayout     func(dockID, layoutJSON string, persist bool) error
	DockSaveScope      func(dockID, layoutJSON, scope string) (int, error)
	DockRename         func(dockID, name string) error
	DockSetPreset      func(dockID, preset string) error
	DockSetAutoSwap    func(dockID string, on bool) error
	DockSaveSlots      func(dockID, viewportJSON string) error
	DockDetach         func(sourceDockID string, pids []uint32, title string, rect win.TargetRect) (string, error)
	DockMerge          func(sourceDockID, targetDockID, targetSide string) error
	DockCloseGame      func(dockID string, pid uint32) error
	DockCloseContainer func(dockID string, stopGames bool) error

	// —— 指令接口（外部 skylogin --ctl 走这些） ——
	// CtlPing 回报进程号与版本，给 --ctl ping 与 ctl.json 的一致性校验。
	CtlPing func() map[string]any
	// CtlDocks 容器清单（静态记录 + 实测窗口矩形），给 --ctl docks。
	CtlDocks func() []map[string]any
	// DockCmd 把一条命令转交给指定容器（容器页轮询到新 seq 就执行）。
	DockCmd func(dockID string, cmd json.RawMessage) error
	// StopAll 停掉全部客户端，给 --ctl stop。
	StopAll func() error
}

// InstallModeUpdate 描述运行模式、冲突策略、迁移切换及清理旧固定副本的 HTTP 请求体。
type InstallModeUpdate struct {
	Mode            *string `json:"mode"`
	OlderAction     *string `json:"olderAction"`
	NewerAction     *string `json:"newerAction"`
	ResetRemembered bool    `json:"resetRemembered"`
	MigrateNow      bool    `json:"migrateNow"`
	LaunchMigrated  bool    `json:"launchMigrated"`
	UpdateShortcut  bool    `json:"updateShortcut"`
	CleanManaged    bool    `json:"cleanManaged"`
}

// GroupSlotPayload / GroupPayload 是启动组的传输结构。
//
// 为什么放在 web 包而不是 app 包：这是"前端发过来的形状"，属于传输层；
// app 里那套 LaunchGroup 是持久化结构（带反向字段、有校验）。
// 两者刻意分开——传输出问题不影响磁盘上的数据，磁盘结构改动也不用动前端。
type GroupSlotPayload struct {
	AccountKey string `json:"accountKey"`
	Mode       string `json:"mode"`
	Fps        int    `json:"fps"`
	Display    string `json:"display"`
	AutoEnter  *bool  `json:"autoEnter"`
	Disabled   bool   `json:"disabled"`
	X          int    `json:"x"`
	Y          int    `json:"y"`
	W          int    `json:"w"`
	H          int    `json:"h"`
	HasRect    bool   `json:"hasRect"`
	ZOrder     int    `json:"zOrder"`
}

// GroupPayload 一套启动组。
//
// 自由小窗 / 多容器那一层的字段（windowMode … docks）是声明式布局的参数，
// 刻意与磁盘结构同名不同形：这里一律 camelCase 对齐前端，磁盘上是 snake_case。
type GroupPayload struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Layout      string `json:"layout"`
	Cols        int    `json:"cols"`
	Rows        int    `json:"rows"`
	Aspect      string `json:"aspect,omitempty"`
	DefMode     string `json:"defMode"`
	DefFps      int    `json:"defFps"`
	DefDisplay  string `json:"defDisplay"`
	StopFirst   bool   `json:"stopFirst"`
	AutoWall    bool   `json:"autoWall"`
	SmallWindow bool   `json:"smallWindow"`
	GapSec      int    `json:"gapSec"`
	// AutoEnter 自动进入总开关：nil = 开（旧前端不传这个字段，行为不变），
	// false = 组级关掉，成员开关与账号设置全部作废。
	AutoEnter *bool `json:"autoEnter"`
	// 窗口形态：free 自由小窗 / native 跟随游戏 / fullscreen 全屏
	WindowMode string `json:"windowMode"`
	// 容器形态：independent 各自独立 / dock 多容器分屏
	ContainerMode string                    `json:"containerMode"`
	TemplateID    string                    `json:"templateId"`
	ComposeDSL    string                    `json:"composeDsl"`
	Preset        string                    `json:"preset"`
	AutoSwapFocus bool                      `json:"autoSwapFocus"`
	PrimaryAspect string                    `json:"primaryAspect"`
	AuxAspect     string                    `json:"auxAspect"`
	PrimaryKeys   []string                  `json:"primaryKeys"`
	Docks         []win.DockContainerConfig `json:"docks"`
	ScreenW       int                       `json:"screenW"`
	ScreenH       int                       `json:"screenH"`
	Slots         []GroupSlotPayload        `json:"slots"`
}

// MultiLaunchOptions 一次多开请求的完整参数。
//
// 为什么用结构体而不是继续加长参数表：多开弹窗现在要透传自由小窗这一层的
// 参数（模板 / DSL / 主位比例 / 自动切主位），再往下加只会让调用点无法阅读。
// 老调用方（不带任何新字段）行为完全不变：WindowMode 为空即走传统网格。
type MultiLaunchOptions struct {
	IDs     []string
	Cols    int
	Rows    int
	W       int
	H       int
	Display string // 空 / "tile" = 平铺；"cascade[:方案]" = 堆叠；"fullscreen" = 全屏
	// 本次多开的画质 / 帧率覆盖（空 / 0 = 跟随各账号自己的配置）
	QualityMode string
	QualityFps  int
	// 自由小窗：WindowMode = "free" 时按 Compose 模板求解矩形
	WindowMode    string
	ContainerMode string
	TemplateID    string
	ComposeDSL    string
	PrimaryAspect string
	AuxAspect     string
	AutoSwapFocus bool
	// PrimaryKeys 为空时由后端把第一个账号当主位
	PrimaryKeys []string
	// Preset 容器预设（JSON 字段 preset）：本批只透传，多开求解下一批再接。
	Preset     string
	SkipFailed bool
}

type partialLaunchError interface {
	error
	PartialLaunchInfo() ([]string, int, int)
}

func writeLaunchError(w http.ResponseWriter, err error) {
	if pe, ok := err.(partialLaunchError); ok {
		failed, valid, total := pe.PartialLaunchInfo()
		writeJSON(w, map[string]any{
			"ok":          false,
			"needConfirm": true,
			"failed":      failed,
			"validCount":  valid,
			"totalCount":  total,
			"message":     err.Error(),
		})
		return
	}
	writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
}

// Server 是对外的本地 Web 服务。
type Server struct {
	mu      sync.Mutex
	state   LoginState
	session *huawei.Client
	cancel  chan struct{}
	hooks   Hooks
}

func New(h Hooks) *Server {
	return &Server{
		hooks: h,
		state: LoginState{Status: "idle", Steps: []int{}},
	}
}

func (s *Server) getState() LoginState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *Server) setState(st LoginState) {
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
}

// Handler 返回 http.Handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 静态资源：全部来自 web/ 用 Vite 构建出来的 dist 目录
	mux.Handle("/", staticHandler())

	// 一次性拿全量状态：账号、设置、登录态、游戏状态
	// 浏览器会自动请求这两个图标，回 204 免得日志里一堆 404
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/apple-touch-icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"login":         s.getState(),
			"game":          safeStatus(s.hooks.Status),
			"accounts":      safeAccounts(s.hooks.Accounts),
			"tags":          safeTags(s.hooks.Tags),
			"groups":        safeGroups(s.hooks.Groups),
			"monitors":      safeMonitors(s.hooks.Monitors),
			"settings":      safeSettings(s.hooks.Settings),
			"scan":          safeScan(s.hooks.ScanNow),
			"channelScan":   safeMap(s.hooks.ChannelScanInfo),
			"loginChannels": safeMap(s.hooks.LoginMethods),

			"authHint":    safeMap(s.hooks.AuthHint),
			"launchAlert": safeMap(s.hooks.LaunchAlert),
			"gameUpdate":   safeMap(s.hooks.GameUpdate),
			"version":      safeStatus(s.hooks.Version),
			"windowZoomed": s.hooks.WindowZoomed != nil && s.hooks.WindowZoomed(),
		})
	})

	// 游戏版本：立刻重新比对一次（界面提示条上的「重新检查」按钮）。
	mux.HandleFunc("/api/gameupdate/check", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.GameUpdateCheck == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "版本检查不可用"})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "gameUpdate": s.hooks.GameUpdateCheck()})
	})

	// 打开发烧平台本体（用户去那里把游戏更新到最新版）。
	mux.HandleFunc("/api/gameupdate/open-platform", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.GameUpdateOpenPlatform == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "不可用"})
			return
		}
		if err := s.hooks.GameUpdateOpenPlatform(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/login", func(w http.ResponseWriter, r *http.Request) {
		st := s.getState()
		if st.Status == "waiting" || st.Status == "scanned" {
			writeJSON(w, map[string]any{"ok": true})
			return
		}
		s.mu.Lock()
		s.cancel = make(chan struct{})
		cancel := s.cancel
		s.mu.Unlock()
		s.setState(LoginState{Status: "waiting", Message: "正在申请二维码…", Steps: []int{1}})
		go s.runLogin(cancel)
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/login/cancel", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if s.cancel != nil {
			close(s.cancel)
			s.cancel = nil
		}
		s.mu.Unlock()
		s.setState(LoginState{Status: "idle", Message: "已取消"})
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/launch", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				writeJSON(w, map[string]any{"ok": false, "message": "请求格式有误"})
				return
			}
		}
		var (
			msg string
			err error
		)
		if id := strings.TrimSpace(body.ID); id != "" && s.hooks.StartAccount != nil {
			msg, err = s.hooks.StartAccount(id)
		} else {
			msg, err = s.hooks.Start()
		}
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": msg})
	})

	// 多开：一次启动多个客户端，每个账号一个。
	// 带 cols/rows 时，窗口就绪后由后端自动按网格排列（正方形网格，保持画面比例）；
	// w/h 是自定义窗口尺寸（0 = 铺满格子）。
	// windowMode = "free" 时改走自由小窗：模板 / DSL / 主位比例由后端求解矩形。
	mux.HandleFunc("/api/launch-multi", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IDs     []string `json:"ids"`
			Cols    int      `json:"cols"`
			Rows    int      `json:"rows"`
			W       int      `json:"w"`
			H       int      `json:"h"`
			Display string   `json:"display"` // 空 / "tile" = 窗口平铺；"cascade[:方案]" = 堆叠；"fullscreen" = 全屏
			// QualityMode/QualityFps 是多开弹窗里选的"本次覆盖"；空/0 = 按各账号自己的配置
			QualityMode string `json:"qualityMode"`
			QualityFps  int    `json:"qualityFps"`
			// 自由小窗（全部可选）：窗口形态与声明式布局参数
			WindowMode    string   `json:"windowMode"`
			ContainerMode string   `json:"containerMode"`
			TemplateID    string   `json:"templateId"`
			ComposeDSL    string   `json:"composeDsl"`
			PrimaryAspect string   `json:"primaryAspect"`
			AuxAspect     string   `json:"auxAspect"`
			AutoSwapFocus bool     `json:"autoSwapFocus"`
			PrimaryKeys   []string `json:"primaryKeys"`
			// Preset 容器预设：本批只透传，多开求解下一批再接
			Preset     string `json:"preset"`
			SkipFailed bool   `json:"skipFailed"`
		}
		// 布局 DSL 可能比请求体里其它字段大得多，上限放宽到 256 KB
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<18)).Decode(&body)
		opts := MultiLaunchOptions{
			IDs:           body.IDs,
			Cols:          body.Cols,
			Rows:          body.Rows,
			W:             body.W,
			H:             body.H,
			Display:       body.Display,
			QualityMode:   body.QualityMode,
			QualityFps:    body.QualityFps,
			WindowMode:    strings.ToLower(strings.TrimSpace(body.WindowMode)),
			ContainerMode: strings.ToLower(strings.TrimSpace(body.ContainerMode)),
			TemplateID:    strings.TrimSpace(body.TemplateID),
			ComposeDSL:    body.ComposeDSL,
			PrimaryAspect: body.PrimaryAspect,
			AuxAspect:     body.AuxAspect,
			AutoSwapFocus: body.AutoSwapFocus,
			PrimaryKeys:   body.PrimaryKeys,
			Preset:        body.Preset,
			SkipFailed:    body.SkipFailed,
		}
		var msg string
		var err error
		// 只有"真的要排列"的请求才走排列路径；纯启动保持旧行为（不排窗口）。
		arrange := opts.Display != "" || (opts.Cols >= 1 && opts.Rows >= 1) ||
			opts.WindowMode != "" || opts.TemplateID != "" || opts.ComposeDSL != "" || opts.SkipFailed
		if arrange {
			if s.hooks.StartManyLayout != nil {
				msg, err = s.hooks.StartManyLayout(opts)
			} else if s.hooks.StartMany != nil {
				msg, err = s.hooks.StartMany(opts.IDs)
			}
		} else if s.hooks.StartMany != nil {
			msg, err = s.hooks.StartMany(opts.IDs)
		} else if s.hooks.StartManyLayout != nil {
			msg, err = s.hooks.StartManyLayout(opts)
		}
		if err != nil {
			writeLaunchError(w, err)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": msg})
	})

	// 手动排列：把当前正在运行的客户端窗口按 cols×rows 网格铺开
	mux.HandleFunc("/api/arrange", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.Arrange == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "不支持窗口排列"})
			return
		}
		var body struct {
			Cols int `json:"cols"`
			Rows int `json:"rows"`
			W    int `json:"w"`
			H    int `json:"h"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.Arrange(body.Cols, body.Rows, body.W, body.H); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 监控墙：把正在运行客户端的实时画面缩进格子里，点格子切到前台
	mux.HandleFunc("/api/wall", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "用 POST 开/关监控墙"})
			return
		}
		if s.hooks.WallToggle == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "不支持监控墙"})
			return
		}
		msg, err := s.hooks.WallToggle()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": msg})
	})

	// 主窗口控制：无边框后系统不再画标题栏按钮，前端的自绘标题条走这里
	mux.HandleFunc("/api/window", func(w http.ResponseWriter, r *http.Request) {
		zoomedNow := func() bool {
			return s.hooks.WindowZoomed != nil && s.hooks.WindowZoomed()
		}
		if r.Method == http.MethodGet {
			writeJSON(w, map[string]any{"ok": true, "zoomed": zoomedNow()})
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "用 GET 或 POST"})
			return
		}
		var body struct {
			Action string `json:"action"`
			Edge   string `json:"edge"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body.Action {
		case "state":
			writeJSON(w, map[string]any{"ok": true, "zoomed": zoomedNow()})
			return
		case "focus":
			if s.hooks.WindowFocus != nil {
				s.hooks.WindowFocus()
			}
			writeJSON(w, map[string]any{"ok": true, "zoomed": zoomedNow()})
			return
		case "drag":
			if s.hooks.WindowDrag != nil {
				s.hooks.WindowDrag()
			}
			writeJSON(w, map[string]any{"ok": true, "zoomed": zoomedNow()})
			return
		case "resize":
			if s.hooks.WindowResize != nil {
				s.hooks.WindowResize(body.Edge)
			}
			writeJSON(w, map[string]any{"ok": true, "zoomed": zoomedNow()})
			return
		case "suspend", "resume":
			if s.hooks.WindowSuspend != nil {
				s.hooks.WindowSuspend(body.Action == "suspend")
			}
			writeJSON(w, map[string]any{"ok": true})
			return
		}
		if s.hooks.WindowControl == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "不支持窗口控制"})
			return
		}
		if err := s.hooks.WindowControl(body.Action); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "zoomed": zoomedNow()})
	})

	// 界面壳偏好（控制台 / 账号库…）：WebView2 端口随机，localStorage 记不住，存后端
	mux.HandleFunc("/api/ui/shell", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			shell := 0
			if s.hooks.LoadShell != nil {
				shell = s.hooks.LoadShell()
			}
			writeJSON(w, map[string]any{"ok": true, "shell": shell})
			return
		}
		if s.hooks.SaveShell == nil {
			writeJSON(w, map[string]any{"ok": true})
			return
		}
		var body struct {
			Shell int `json:"shell"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.SaveShell(body.Shell); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 手机号验证码登录：纯 HTTP，不需要浏览器
	mux.HandleFunc("/api/sms/send", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Mobile string `json:"mobile"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.SMSSend(body.Mobile); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/sms/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Mobile       string `json:"mobile"`
			Code         string `json:"code"`
			TargetUserID string `json:"targetUserId"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.SMSLogin(body.Mobile, body.Code, body.TargetUserID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 网页登录：打开一个独立窗口，用户在网易页面里登录，我们把 token 存下来
	mux.HandleFunc("/api/web-login/start", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TargetUserID string `json:"targetUserId"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.WebLoginStart(body.TargetUserID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/web-login/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.hooks.WebLoginStatus())
	})

	// 账号密码登录：交给官方 mpay.dll 弹它自己的登录窗（不走网页、不走代理）
	mux.HandleFunc("/api/mpay-login/start", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TargetUserID string `json:"targetUserId"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.MpayLoginStart(body.TargetUserID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 渠道服游戏内扫码：强制用游戏身份开窗，扫完存成渠道账号
	mux.HandleFunc("/api/mpay-login/channel-start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if err := s.hooks.MpayChannelStart(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/mpay-login/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.hooks.MpayLoginStatus())
	})

	mux.HandleFunc("/api/mpay-login/cancel", func(w http.ResponseWriter, r *http.Request) {
		s.hooks.MpayLoginCancel()
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/accounts/stop", func(w http.ResponseWriter, r *http.Request) {
		if err := s.hooks.StopAccount(r.URL.Query().Get("id")); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/accounts/select", func(w http.ResponseWriter, r *http.Request) {
		if err := s.hooks.Select(r.URL.Query().Get("id")); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/accounts/rename", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if err := s.hooks.Rename(q.Get("id"), q.Get("name")); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/accounts/delete", func(w http.ResponseWriter, r *http.Request) {
		if err := s.hooks.Delete(r.URL.Query().Get("id")); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/accounts/duplicate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Region string `json:"region"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		id, err := s.hooks.Duplicate(body.ID, body.Name, body.Region)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "id": id})
	})

	// 渠道小号管理：拉取同主号下的全部子身份列表（九游 / vivo）
	mux.HandleFunc("/api/accounts/subaccounts", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.ListSubAccounts == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "后端未注册小号管理能力"})
			return
		}
		id := r.URL.Query().Get("id")
		if id == "" && r.Method == http.MethodPost {
			var body struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			id = body.ID
		}
		data, err := s.hooks.ListSubAccounts(id)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		out := map[string]any{"ok": true}
		for k, v := range data {
			out[k] = v
		}
		writeJSON(w, out)
	})

	// 渠道小号管理：添加或切换到指定子身份
	mux.HandleFunc("/api/accounts/subaccounts/add", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.AddSubAccount == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "后端未注册小号管理能力"})
			return
		}
		var body struct {
			SourceID string `json:"sourceId"`
			SubID    string `json:"subId"`
			Nickname string `json:"nickname"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		res, err := s.hooks.AddSubAccount(body.SourceID, body.SubID, body.Nickname)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		out := map[string]any{"ok": true}
		for k, v := range res {
			out[k] = v
		}
		writeJSON(w, out)
	})

	// 设置所选渠道（仅网易官方账号；空值 = 先不选）。
	// 只改记录，不立即签发：下次启动按新渠道走（见 channelplatform.go）。
	mux.HandleFunc("/api/accounts/region", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if err := s.hooks.SetRegion(q.Get("id"), q.Get("region")); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 账号标签：一个账号可以有多个（自由输入），只用于分组/筛选。
	mux.HandleFunc("/api/accounts/tags", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.SetTags == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持标签"})
			return
		}
		var body struct {
			ID   string   `json:"id"`
			Tags []string `json:"tags"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "标签格式无效"})
			return
		}
		if err := s.hooks.SetTags(body.ID, body.Tags); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		// 直接回最新的聚合清单：界面改完标签立刻就能拿到新的筛选条内容，
		// 不用再等下一轮 /api/state。
		var tags []map[string]any
		if s.hooks.Tags != nil {
			tags = s.hooks.Tags()
		}
		var account map[string]any
		if s.hooks.Accounts != nil {
			for _, a := range s.hooks.Accounts() {
				if a["id"] == body.ID {
					account = map[string]any{"id": body.ID, "tags": a["tags"]}
					break
				}
			}
		}
		writeJSON(w, map[string]any{"ok": true, "tags": tags, "account": account})
	})

	// 账号列表的顺序：前端算好整表顺序后整体传上来（规则只写在前端一份）。
	mux.HandleFunc("/api/accounts/reorder", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.Reorder == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持排序"})
			return
		}
		var body struct {
			IDs []string `json:"ids"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "账号顺序格式无效"})
			return
		}
		if err := s.hooks.Reorder(body.IDs); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		ids := []string{}
		if s.hooks.Accounts != nil {
			for _, a := range s.hooks.Accounts() {
				if id, ok := a["id"].(string); ok {
					ids = append(ids, id)
				}
			}
		}
		writeJSON(w, map[string]any{"ok": true, "ids": ids})
	})

	mux.HandleFunc("/api/accounts/tag-order", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.SetTagOrder == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持标签顺序"})
			return
		}
		var body struct {
			Tags []string `json:"tags"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "标签顺序格式无效"})
			return
		}
		order, err := s.hooks.SetTagOrder(body.Tags)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "tagOrder": order})
	})

	// 启动组：一套"可重复执行的启动配方"（账号组合 + 位置 + 画质 + 启动行为）。
	// 存 groups.json，和账号文件一样走 DPAPI。
	mux.HandleFunc("/api/groups/save", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.SaveGroup == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持启动组"})
			return
		}
		var body GroupPayload
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<18)).Decode(&body)
		id, err := s.hooks.SaveGroup(body)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		var groups []map[string]any
		if s.hooks.Groups != nil {
			groups = s.hooks.Groups()
		}
		writeJSON(w, map[string]any{"ok": true, "id": id, "groups": groups})
	})

	mux.HandleFunc("/api/groups/delete", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.DeleteGroup == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持启动组"})
			return
		}
		var body struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.DeleteGroup(body.ID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		var groups []map[string]any
		if s.hooks.Groups != nil {
			groups = s.hooks.Groups()
		}
		writeJSON(w, map[string]any{"ok": true, "groups": groups})
	})

	// 按一套启动组拉起客户端。
	mux.HandleFunc("/api/groups/launch", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.LaunchGroup == nil && s.hooks.LaunchGroupEx == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持按组启动"})
			return
		}
		var body struct {
			ID         string `json:"id"`
			SkipFailed bool   `json:"skipFailed"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		var (
			msg string
			err error
		)
		if s.hooks.LaunchGroupEx != nil {
			msg, err = s.hooks.LaunchGroupEx(body.ID, body.SkipFailed)
		} else {
			msg, err = s.hooks.LaunchGroup(body.ID)
		}
		if err != nil {
			writeLaunchError(w, err)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": msg})
	})

	// 当前运行中客户端的窗口矩形（「记住当前各窗口位置」）。
	mux.HandleFunc("/api/layout/plan", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var req win.LayoutRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil || req.Count < 0 || req.Count > 256 {
			writeJSON(w, map[string]any{"ok": false, "message": "排列参数不合法"})
			return
		}
		planFn := s.hooks.LayoutPlan
		if planFn == nil {
			planFn = win.CurrentLayoutPlan
		}
		plan := planFn(req)
		writeJSON(w, struct {
			OK bool `json:"ok"`
			win.LayoutPlan
		}{true, plan})
	})

	mux.HandleFunc("/api/clients/rects", func(w http.ResponseWriter, r *http.Request) {
		var rects []map[string]any
		if s.hooks.ClientRects != nil {
			rects = s.hooks.ClientRects()
		}
		if rects == nil {
			rects = []map[string]any{}
		}
		// 浏览器的 screen 是逻辑像素，位置记录必须带后端量到的物理屏幕基准。
		sw, sh := win.ScreenSize()
		wa := win.PrimaryWorkAreaRect()
		writeJSON(w, map[string]any{"ok": true, "rects": rects, "screenW": sw, "screenH": sh,
			"workArea": map[string]int{"x": wa.X, "y": wa.Y, "w": wa.W, "h": wa.H}})
	})

	// 账号级"游戏设置"：画质 / 帧率 / 显示方式（窗口还是全屏）。
	//
	// 以前前端调的是 /api/accounts/quality，后端**从来没注册过这个路由**，
	// 请求 404 → 前端 request() 解析失败抛错 → 没有 catch → 静默失败。
	// 表现就是"在界面里设了画质，关掉窗口再打开又变回去了"。
	mux.HandleFunc("/api/accounts/gamesettings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.GameSettings == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持保存游戏设置"})
			return
		}
		var body struct {
			ID        string `json:"id"`
			Mode      string `json:"mode"`
			Fps       int    `json:"fps"`
			Display   string `json:"display"`
			AutoEnter *bool  `json:"autoEnter"` // nil = 跟随全局
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.GameSettings(body.ID, body.Mode, body.Fps, body.Display, body.AutoEnter); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 刷新凭证：存过密码的号直接静默重登，不打扰用户。
	// 没存密码（扫码 / 官方登录窗进来的）会返回错误，界面改成弹输入框。
	mux.HandleFunc("/api/accounts/relogin", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		res, err := s.hooks.Relogin(body.ID)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "result": res})
	})

	// 无头账号密码登录：自己收账号密码，调 mpay.dll 的无界面接口登录，
	// 全程不弹网易窗口。成功后顺手保存密码（DPAPI），以后凭证过期能自动重登。
	mux.HandleFunc("/api/accounts/headless-login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			User     string `json:"user"`
			Password string `json:"password"`
			Region   string `json:"region"`
			Name     string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "请求格式不对"})
			return
		}
		if s.hooks.HeadlessLogin == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持无头登录"})
			return
		}
		res, err := s.hooks.HeadlessLogin(body.User, body.Password, body.Region, body.Name)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "result": res})
	})

	// 寄宿池状态：给界面展示"哪些账号能当宿主、槽里现在记着谁"。
	// 一个平台账号只能带一个扫码号，槽满了要用新号就得顶掉一个。
	mux.HandleFunc("/api/hosts", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.HostPool == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持寄宿池"})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pool": s.hooks.HostPool()})
	})

	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, s.hooks.Settings())
			return
		}
		var body struct {
			SkyExe           *string `json:"skyExe"`
			DeviceID         *string `json:"deviceId"`
			MirrorDir        *string `json:"mirrorDir"`
			CloseLauncher    *bool   `json:"closeLauncher"`
			MultiQualityMode *string `json:"multiQualityMode"`
			MultiQualityFps  *int    `json:"multiQualityFps"`
			MouseArbiter     *bool   `json:"mouseArbiter"`
			MouseArbiterMin  *int    `json:"mouseArbiterMin"`
			AutoEnterPlay    *bool   `json:"autoEnterPlay"`
			MultiAutoEnter   *bool   `json:"multiAutoEnter"`
			AutoEnterSlotMs  *int    `json:"autoEnterSlotMs"`
			SmallWindow      *bool   `json:"smallWindow"`
			SmallWindowMinW  *int    `json:"smallWindowMinW"`
			SmallWindowMinH  *int    `json:"smallWindowMinH"`
			ContainerFrame      *bool   `json:"containerFrame"`
			AutoSaveScreenshots *bool   `json:"autoSaveScreenshots"`
			ScreenshotDir       *string `json:"screenshotDir"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "请求格式有误"})
			return
		}
		if err := s.hooks.SaveSettings(body.SkyExe, body.DeviceID, body.MirrorDir, body.CloseLauncher, body.MultiQualityMode, body.MultiQualityFps, body.MouseArbiter, body.MouseArbiterMin, body.AutoEnterPlay, body.MultiAutoEnter, body.AutoEnterSlotMs, body.SmallWindow, body.SmallWindowMinW, body.SmallWindowMinH, body.ContainerFrame, body.AutoSaveScreenshots, body.ScreenshotDir); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "settings": s.hooks.Settings()})
	})

	// 官方登录窗的调试参数（设置页「开发者调试」）
	mux.HandleFunc("/api/mpay/debug", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DLL        string `json:"dll"`
			Game       string `json:"game"`
			SkipLogout bool   `json:"skipLogout"`
			DataPath   string `json:"dataPath"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "请求格式有误"})
			return
		}
		if err := s.hooks.SaveMpayDebug(body.DLL, body.Game, body.SkipLogout, body.DataPath); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "settings": s.hooks.Settings()})
	})

	// 左栏宽度：用户拖完存到本地配置（WebView2 每次端口都是随机的，
	// localStorage 按端口隔离，靠它记不住）
	// ── 版本检查 / 公告 / 下载渠道（独立模块，fork 移除见 internal/release）──
	mux.HandleFunc("/api/release/check", func(w http.ResponseWriter, r *http.Request) {
		build := 0
		if s.hooks.GetBuild != nil {
			build = s.hooks.GetBuild()
		}
		version := ""
		if s.hooks.Version != nil {
			version = strings.TrimSpace(s.hooks.Version())
		}
		sinceBuild := 0
		if v := strings.TrimSpace(r.URL.Query().Get("sinceBuild")); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				sinceBuild = n
			}
		}
		if sinceBuild == 0 && r.Body != nil {
			var body struct {
				SinceBuild int `json:"sinceBuild"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body); err == nil && body.SinceBuild > 0 {
				sinceBuild = body.SinceBuild
			}
		}
		res, err := release.CheckUpdateDetailed(build, version, sinceBuild)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		changelogs := res.Changelogs
		if changelogs == nil {
			changelogs = []release.VersionChangelog{}
		}
		writeJSON(w, map[string]any{
			"ok":         true,
			"hasUpdate":  res.HasUpdate,
			"latest":     res.Latest,
			"changelogs": changelogs,
			"build":      build,
			"version":    version,
		})
	})

	mux.HandleFunc("/api/release/announcements", func(w http.ResponseWriter, r *http.Request) {
		since := 0
		if v := r.URL.Query().Get("since"); v != "" {
			_, _ = fmt.Sscanf(v, "%d", &since)
		}
		list, err := release.Announcements(since)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "list": list})
	})

	mux.HandleFunc("/api/openurl", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URL string `json:"url"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if !release.AllowExternal(body.URL) {
			writeJSON(w, map[string]any{"ok": false, "message": "该链接不在允许的下载渠道里"})
			return
		}
		if s.hooks.OpenURL != nil {
			if err := s.hooks.OpenURL(body.URL); err != nil {
				writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
				return
			}
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/release/state", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AnnSeen        int `json:"annSeen"`
			DismissedBuild int `json:"dismissedBuild"`
			PendingBuild   int `json:"pendingBuild"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
		if s.hooks.SetReleaseState != nil {
			if err := s.hooks.SetReleaseState(body.AnnSeen, body.DismissedBuild, body.PendingBuild); err != nil {
				writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
				return
			}
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/release/provenance", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.GetProvenance == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "构建溯源校验不可用"})
			return
		}
		q := strings.TrimSpace(r.URL.Query().Get("refresh"))
		refresh := q == "1" || strings.EqualFold(q, "true")
		if !refresh && r.Method == http.MethodPost {
			var body struct {
				Refresh bool `json:"refresh"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
			refresh = body.Refresh
		}
		info := s.hooks.GetProvenance(refresh)
		out := make(map[string]any, len(info)+1)
		for k, v := range info {
			out[k] = v
		}
		out["ok"] = true
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/release/install-mode", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "仅支持 POST 请求"})
			return
		}
		if s.hooks.UpdateInstallMode == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "运行模式设置不可用"})
			return
		}
		var body InstallModeUpdate
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, map[string]any{"ok": false, "message": "请求格式有误"})
			return
		}
		info, err := s.hooks.UpdateInstallMode(body)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		out := make(map[string]any, len(info)+1)
		for k, v := range info {
			out[k] = v
		}
		out["ok"] = true
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/install/clean-managed", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "仅支持 POST 请求"})
			return
		}
		if s.hooks.UpdateInstallMode == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "清理固定位置副本功能不可用"})
			return
		}
		info, err := s.hooks.UpdateInstallMode(InstallModeUpdate{CleanManaged: true})
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		out := make(map[string]any, len(info)+1)
		for k, v := range info {
			out[k] = v
		}
		out["ok"] = true
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/release/download", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "仅支持 POST 请求"})
			return
		}
		if s.hooks.StartReleaseDownload == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "应用内更新下载不可用"})
			return
		}
		var req release.Latest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, map[string]any{"ok": false, "message": "请求格式有误"})
			return
		}
		st, err := s.hooks.StartReleaseDownload(req)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error(), "state": st})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "state": st})
	})

	mux.HandleFunc("/api/release/download/status", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.GetReleaseDownloadStatus == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "应用内更新状态查询不可用"})
			return
		}
		st := s.hooks.GetReleaseDownloadStatus()
		writeJSON(w, map[string]any{"ok": true, "state": st})
	})

	mux.HandleFunc("/api/release/download/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "仅支持 POST 请求"})
			return
		}
		if s.hooks.CancelReleaseDownload != nil {
			s.hooks.CancelReleaseDownload()
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/release/apply", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "仅支持 POST 请求"})
			return
		}
		if s.hooks.ApplyReleaseUpdate == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "应用内更新安装不可用"})
			return
		}
		var body struct {
			ForceUnverified bool `json:"forceUnverified"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, map[string]any{"ok": false, "message": "请求格式有误"})
			return
		}
		if err := s.hooks.ApplyReleaseUpdate(body.ForceUnverified); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/accounts/launch", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
		if s.hooks.StartAccount == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "单账号快捷启动不可用"})
			return
		}
		msg, err := s.hooks.StartAccount(body.ID)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "message": msg})
	})

	mux.HandleFunc("/api/shortcuts/account", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
		if s.hooks.CreateAccountShortcut == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "创建桌面快捷方式不可用"})
			return
		}
		p, err := s.hooks.CreateAccountShortcut(body.ID)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": p, "message": "已创建桌面快捷方式"})
	})

	mux.HandleFunc("/api/shortcuts/group", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
		if s.hooks.CreateGroupShortcut == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "创建桌面快捷方式不可用"})
			return
		}
		p, err := s.hooks.CreateGroupShortcut(body.ID)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": p, "message": "已创建桌面快捷方式"})
	})

	mux.HandleFunc("/api/shortcuts/launcher", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.CreateLauncherShortcut == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "创建启动器桌面快捷方式不可用"})
			return
		}
		p, err := s.hooks.CreateLauncherShortcut()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": p, "exists": true, "message": "已创建启动器桌面快捷方式"})
	})

	mux.HandleFunc("/api/agreement/accept", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.AcceptAgreement == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "不可用"})
			return
		}
		if err := s.hooks.AcceptAgreement(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/app/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true})
		if s.hooks.QuitApp != nil {
			s.hooks.QuitApp()
		}
	})

	mux.HandleFunc("/api/ui/mask", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			On *bool `json:"on"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
		if body.On == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "缺少 on"})
			return
		}
		final := s.hooks.SetMaskTitles(*body.On)
		writeJSON(w, map[string]any{"ok": true, "on": final})
	})

	mux.HandleFunc("/api/ui/rail-width", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			Width int `json:"width"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.SaveRailWidth(body.Width); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/cleanup", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Accounts bool `json:"accounts"`
			Cache    bool `json:"cache"`
			Logs     bool `json:"logs"`
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "读取请求失败"})
			return
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			// 兼容无请求体的旧调用：默认只清缓存与日志，不删账号
			body.Cache = true
			body.Logs = true
		} else if err := json.Unmarshal(raw, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "请求格式有误"})
			return
		}
		done, err := s.hooks.Cleanup(body.Accounts, body.Cache, body.Logs)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error(), "done": done})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "done": done})
	})

	// 渠道网页登录（B站 / 4399 / vivo）：子进程打开官方登录页，
	// 捕获凭证后在线验证并存账号。路径保留各渠道原入口。
	channelKeys := []string{channel.KeyBili, channel.KeyM4399, channel.KeyVivo}
	for _, ck := range channelKeys {
		key := ck
		mux.HandleFunc("/api/"+key+"/login/start", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				TargetUserID string
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
			if err := s.hooks.ChannelLoginStart(key, body.TargetUserID); err != nil {
				writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
				return
			}
			writeJSON(w, map[string]any{"ok": true})
		})
	}
	// 进度查询对所有渠道开放：协议登录（九游账号密码）也查同一份状态
	for _, ck := range []string{channel.KeyBili, channel.KeyM4399, channel.KeyVivo, channel.KeyUC, channel.KeyMyapp} {
		key := ck
		mux.HandleFunc("/api/"+key+"/login/status", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, s.hooks.ChannelLoginStatus(key))
		})
	}

	// 渠道协议登录（九游账号密码）：不开窗，直接走 Go 协议。
	// 进度、表单都复用上面那套 status（ask 非空 = 等用户输入）。
	mux.HandleFunc("/api/channel/login/start", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Channel string `json:"channel"`
			// Method 是登录方式：password / sms。空表示账号密码。
			Method string `json:"method"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if err := s.hooks.ChannelPasswordStart(body.Channel, body.Method); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/channel/login/answer", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Channel string            `json:"channel"`
			Values  map[string]string `json:"values"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<13)).Decode(&body)
		if err := s.hooks.ChannelAnswer(body.Channel, body.Values); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/channel/login/cancel", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Channel string `json:"channel"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		if body.Channel != "" && s.hooks.ChannelCancel != nil {
			s.hooks.ChannelCancel(body.Channel)
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/scan/start", func(w http.ResponseWriter, r *http.Request) {
		host := r.URL.Query().Get("host")
		st, err := s.hooks.ScanStart(host)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error(), "scan": st})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "scan": st})
	})

	mux.HandleFunc("/api/scan/host", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "仅支持 POST"})
			return
		}
		var body struct {
			Host string `json:"host"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&body)
		host := body.Host
		if host == "" {
			host = r.URL.Query().Get("host")
		}
		if s.hooks.ScanSetHost != nil {
			s.hooks.ScanSetHost(host)
		}
		writeJSON(w, map[string]any{"ok": true, "host": host})
	})

	mux.HandleFunc("/api/scan/stop", func(w http.ResponseWriter, r *http.Request) {
		s.hooks.ScanStop()
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/device/register", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Mode string `json:"mode"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&body)
		id, err := s.hooks.Reregister(body.Mode)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "deviceId": id, "settings": s.hooks.Settings()})
	})

	mux.HandleFunc("/api/device/custom", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if err := s.hooks.SetDeviceID(id); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "settings": s.hooks.Settings()})
	})

	mux.HandleFunc("/api/settings/pick-path", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.PickPath == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "不支持选择文件"})
			return
		}
		path, err := s.hooks.PickPath()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": path})
	})

	// 选一个文件夹（多开镜像目录 / 截图保存目录共用，可选传入对话框标题）
	mux.HandleFunc("/api/settings/pick-folder", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Title string `json:"title"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body)
		}
		p, err := s.hooks.PickFolder(body.Title)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": p})
	})

	// 打开当前生效的截图/录屏保存目录
	mux.HandleFunc("/api/settings/open-screenshot-dir", func(w http.ResponseWriter, r *http.Request) {
		if s.hooks.OpenScreenshotDir == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持打开截图目录"})
			return
		}
		if err := s.hooks.OpenScreenshotDir(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/open-logs", func(w http.ResponseWriter, r *http.Request) {
		if err := s.hooks.OpenLogs(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 导出账号与配置备份压缩包（.zip，弹出系统保存对话框）。
	mux.HandleFunc("/api/data/export", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.ExportData == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持导出数据"})
			return
		}
		path, err := s.hooks.ExportData()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		if path == "" {
			writeJSON(w, map[string]any{"ok": true, "cancelled": true})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": path})
	})

	// 从本地备份文件（.zip 或旧版 .json）导入账号、配置、设备指纹与网页登录态。
	mux.HandleFunc("/api/data/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.ImportData == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "当前版本不支持导入数据"})
			return
		}
		res, err := s.hooks.ImportData()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		if res == nil {
			res = map[string]any{"ok": true}
		} else if _, hasOK := res["ok"]; !hasOK {
			res["ok"] = true
		}
		writeJSON(w, res)
	})

	// —— WebView2 单页容器 API ——
	mux.HandleFunc("/api/dock/state", func(w http.ResponseWriter, r *http.Request) {
		dockID := strings.TrimSpace(r.URL.Query().Get("id"))
		if dockID == "" || s.hooks.DockState == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "缺少容器 id"})
			return
		}
		st, ok := s.hooks.DockState(dockID)
		if !ok {
			writeJSON(w, map[string]any{"ok": false, "message": "容器不存在或已关闭"})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "dock": st})
	})

	mux.HandleFunc("/api/dock/layout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID     string `json:"dockId"`
			LayoutJSON string `json:"layoutJson"`
			// Persist 缺省（nil）= true：调整过程可以只存内存，拖完落一次盘
			Persist *bool `json:"persist"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockSaveLayout == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		persist := body.Persist == nil || *body.Persist
		if err := s.hooks.DockSaveLayout(body.DockID, body.LayoutJSON, persist); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/dock/save", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID     string `json:"dockId"`
			LayoutJSON string `json:"layoutJson"`
			Scope      string `json:"scope"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockSaveScope == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		savedCount, err := s.hooks.DockSaveScope(body.DockID, body.LayoutJSON, body.Scope)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "savedCount": savedCount})
	})

	mux.HandleFunc("/api/dock/rename", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID string `json:"dockId"`
			Name   string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockRename == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockRename(body.DockID, body.Name); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 改容器预设：容器页轮询到 preset 变了会按预设自己重排；
	// 记住的排列被清掉，属于启动组的容器同步写回。
	mux.HandleFunc("/api/dock/preset", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID string `json:"dockId"`
			Preset string `json:"preset"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockSetPreset == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockSetPreset(body.DockID, body.Preset); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 改容器「自动切主位」开关：容器页标题栏上的开关点一下就调它，值记在容器
	// 记录上（预设排列不存排列快照，不记下来下次启动就丢），并写回启动组。
	mux.HandleFunc("/api/dock/autoswap", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID string `json:"dockId"`
			On     bool   `json:"on"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockSetAutoSwap == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockSetAutoSwap(body.DockID, body.On); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// 容器页每次同步槽位后报上来的「页面上各槽位的矩形」：只存内存，给 --ctl docks
	// 算每个窗口的期望位置和偏移。
	mux.HandleFunc("/api/dock/slots", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID   string          `json:"dockId"`
			Viewport json.RawMessage `json:"viewport"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.DockID == "" || len(body.Viewport) == 0 {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockSaveSlots == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockSaveSlots(body.DockID, string(body.Viewport)); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/dock/detach", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			SourceDockID string         `json:"sourceDockId"`
			PIDs         []uint32       `json:"pids"`
			Title        string         `json:"title"`
			Rect         win.TargetRect `json:"rect"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockDetach == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		newID, err := s.hooks.DockDetach(body.SourceDockID, body.PIDs, body.Title, body.Rect)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "dockId": newID})
	})

	mux.HandleFunc("/api/dock/merge", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			SourceDockID string `json:"sourceDockId"`
			TargetDockID string `json:"targetDockId"`
			TargetSide   string `json:"targetSide"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockMerge == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockMerge(body.SourceDockID, body.TargetDockID, body.TargetSide); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/dock/close-game", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID string `json:"dockId"`
			PID    uint32 `json:"pid"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockCloseGame == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockCloseGame(body.DockID, body.PID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/dock/close-container", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID    string `json:"dockId"`
			StopGames bool   `json:"stopGames"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if s.hooks.DockCloseContainer == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockCloseContainer(body.DockID, body.StopGames); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// —— 指令接口（外部 skylogin --ctl） ——
	mux.HandleFunc("/api/ctl/ping", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"ok": true}
		if s.hooks.CtlPing != nil {
			for k, v := range s.hooks.CtlPing() {
				out[k] = v
			}
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/ctl/groups", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "groups": safeGroups(s.hooks.Groups)})
	})

	mux.HandleFunc("/api/ctl/docks", func(w http.ResponseWriter, r *http.Request) {
		docks := []map[string]any{}
		if s.hooks.CtlDocks != nil {
			docks = s.hooks.CtlDocks()
		}
		if docks == nil {
			docks = []map[string]any{}
		}
		writeJSON(w, map[string]any{"ok": true, "docks": docks})
	})

	mux.HandleFunc("/api/ctl/dock-cmd", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		var body struct {
			DockID string          `json:"dockId"`
			Cmd    json.RawMessage `json:"cmd"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "参数无效"})
			return
		}
		if body.DockID == "" || len(body.Cmd) == 0 {
			writeJSON(w, map[string]any{"ok": false, "message": "缺少容器 id 或命令"})
			return
		}
		if s.hooks.DockCmd == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.DockCmd(body.DockID, body.Cmd); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/ctl/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, map[string]any{"ok": false, "message": "只支持 POST"})
			return
		}
		if s.hooks.StopAll == nil {
			writeJSON(w, map[string]any{"ok": false, "message": "未实现"})
			return
		}
		if err := s.hooks.StopAll(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	return mux
}

func (s *Server) runLogin(cancel chan struct{}) {
	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		sess := huawei.NewClient()
		info, err := sess.GetScanCode()
		if err != nil {
			s.setState(LoginState{Status: "error", Message: "申请二维码失败: " + err.Error(), Steps: []int{}})
			return
		}
		png, err := qrPNG(info.Content)
		if err != nil {
			s.setState(LoginState{Status: "error", Message: "生成二维码失败: " + err.Error(), Steps: []int{}})
			return
		}
		msg := "用华为手机扫一扫"
		if attempt > 1 {
			msg = fmt.Sprintf("已换一张二维码（第 %d 张），请重新扫描", attempt)
		}
		exp := int64(info.ExpiredTime)
		if exp > 0 && exp < 1e12 { // 秒 → 毫秒
			exp *= 1000
		}
		s.setState(LoginState{
			Status:   "waiting",
			Message:  msg,
			QR:       "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
			ExpireAt: exp,
			Attempt:  attempt,
			Steps:    []int{1},
		})

		scan, err := sess.WaitForScan(info, nil, cancel)
		if err != nil {
			if errors.Is(err, huawei.ErrExpired) && attempt < maxAttempts {
				s.setState(LoginState{Status: "waiting", Message: "二维码过期了，正在换一张…", Attempt: attempt, Steps: []int{1}})
				continue
			}
			if errors.Is(err, huawei.ErrCanceled) {
				s.setState(LoginState{Status: "idle", Message: "已取消", Steps: []int{}})
				return
			}
			s.setState(LoginState{Status: "error", Message: err.Error(), Steps: []int{}})
			return
		}
		s.setState(LoginState{Status: "scanned", Message: "已扫码，正在换取凭证…", Attempt: attempt, Steps: []int{1, 2}})

		nick, player, err := s.hooks.OnLogin(sess, info, scan)
		if err != nil {
			s.setState(LoginState{Status: "error", Message: err.Error(), Steps: []int{1, 2}})
			return
		}
		s.setState(LoginState{Status: "ok", Message: "登录成功", Nick: nick, Player: player, Steps: []int{1, 2, 3}})
		return
	}
}

// listenAddr 服务监听地址：SKYLOGIN_HTTP_PORT 是 1–65535 的十进制整数时监听
// 127.0.0.1:<端口>（调试用；shell 环境变量提权重启会丢，要靠 exe 旁边的
// skylogin.env 带过来），否则（没设 / 非法）随机空闲端口。
func listenAddr() string {
	if p, err := strconv.ParseUint(os.Getenv("SKYLOGIN_HTTP_PORT"), 10, 16); err == nil && p >= 1 {
		return "127.0.0.1:" + strconv.FormatUint(p, 10)
	}
	return "127.0.0.1:0"
}

// Serve 在随机空闲端口（或 SKYLOGIN_HTTP_PORT 指定端口）上启动服务，返回访问地址。
func (s *Server) Serve() (string, error) {
	ln, err := net.Listen("tcp", listenAddr())
	if err != nil {
		return "", err
	}
	go func() { _ = http.Serve(ln, s.Handler()) }()
	return "http://" + ln.Addr().String() + "/", nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func qrPNG(content string) ([]byte, error) {
	return qrcode.Encode(content, qrcode.Medium, 480)
}

// 下面这些包装让缺省回调不至于把整个状态接口打挂。
func safeMap(f func() map[string]any) map[string]any {
	if f == nil {
		return map[string]any{}
	}
	return f()
}

func safeStatus(f func() string) string {
	if f == nil {
		return "未知"
	}
	return f()
}

func safeAccounts(f func() []map[string]any) []map[string]any {
	if f == nil {
		return []map[string]any{}
	}
	return f()
}

func safeSettings(f func() map[string]any) map[string]any {
	if f == nil {
		return map[string]any{}
	}
	return f()
}

// safeTags 标签聚合清单：没接钩子时给空数组（前端直接 .map()，不能给 null）。
func safeTags(f func() []map[string]any) []map[string]any {
	if f == nil {
		return []map[string]any{}
	}
	return f()
}

// safeGroups 启动组清单，理由同 safeTags。
func safeGroups(f func() []map[string]any) []map[string]any {
	if f == nil {
		return []map[string]any{}
	}
	return f()
}

func safeMonitors(f func() []win.ComposeRect) []win.ComposeRect {
	if f == nil {
		return []win.ComposeRect{}
	}
	return f()
}

func safeScan(f func() map[string]any) map[string]any {
	if f == nil {
		return map[string]any{"status": "idle"}
	}
	return f()
}

// staticHandler 提供前端构建产物。
//
// 规则：
//   - 路径能对上文件就返回文件
//   - 对不上就回 index.html（单页应用的前端路由兜底）
func staticHandler() http.Handler {
	sub, err := fs.Sub(assets, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	files := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "." {
			name = "index.html"
		}
		if _, statErr := fs.Stat(sub, name); statErr != nil {
			// 单页应用兜底：未知路径一律给首页
			name = "index.html"
		}
		if name == "index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			b, readErr := fs.ReadFile(sub, "index.html")
			if readErr != nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + name
		files.ServeHTTP(w, r2)
	})
}
