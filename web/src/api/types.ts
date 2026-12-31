/**
 * 后端数据结构定义。
 *
 * 对应 Go 侧 `internal/web/server.go` 里 `/api/state` 的返回。
 * 改后端字段时，这里必须同步改——这是前后端唯一的"契约"。
 */

/** 渠道：华为渠道 / 网易官方 / B站渠道 */
export type Channel =
  | "huawei"
  | "netease"
  | "bilibili"
  | "m4399"
  | "vivo"
  | "uc_platform"
  | "myapp";

/** 左栏里的一个账号（由 Go 侧的 accountView 组装） */
export interface AccountView {
  /** 账号唯一标识（华为是玩家 id，网易是 MPay 账号 id） */
  id: string;
  /** 显示名：优先别名，其次昵称/手机号 */
  name: string;
  /** 昵称（去别名后用来兜底） */
  nick: string;
  channel: Channel;
  /** 渠道的中文名，直接显示 */
  channelLabel: string;
  /** 账号 ID 的标题，目前统一是「账号 ID」 */
  idLabel: string;
  /** 账号 ID 原文（前端负责打码） */
  accountId: string;
  playerId: string;
  /** 这行账号自己的画质档位（空 = 跟随游戏） */
  qualityMode?: string;
  /** 这行账号自己的帧率（0 = 跟随游戏） */
  qualityFps?: number;
  /** 单开时的显示方式："" 跟随游戏 / "windowed" 窗口 / "fullscreen" 全屏 */
  displayMode?: string;
  /** 这一行账号的自动进入开关：true/false 明确设置，null/undefined = 跟随全局 */
  autoEnter?: boolean | null;
  /** 用户自己打的标签（多个，自由输入）；副本与原件各存各的 */
  tags?: string[];
  masked: string;
  level: string;
  updated: string;
  /** 这个账号的游戏进程是否在运行 */
  running?: boolean;
  /** 凭证状态：ok / stale / expired */
  credState?: string;
  /** 最近一次失败原因 */
  lastError?: string;
  /** 登录来源：scan / sms / mpaydll / channel */
  source?: string;
  /** 登录方式原文：qrcode / password / sms / channelscan */
  loginMethod?: string;
  /** 上次验证凭证的时间（unix 秒） */
  lastCheck?: number;

  // ── 详情页用的登录环境 / 时间信息（对应 Go 侧 Account 的同名字段）──
  /** 登录窗实际加载的 mpay.dll 完整路径（只有官方登录窗的账号才有） */
  mpayPath?: string;
  /** 那份 mpay.dll 的版本号 */
  mpayVersion?: string;
  /** 登录用的平台身份（ma75 / a50 …） */
  gameId?: string;
  /** 第一次添加到本机的时间（unix 秒） */
  createdAt?: number;
  /** 上面时间的展示串（"2026-11-05 21:30"） */
  created?: string;
  /** 最后一次成功启动的时间 */
  lastLogin?: number;
  lastLoginText?: string;
  /** 当前凭证等级：-9 账号级 / 3 会话级 / -4 大神 */
  tokenSa?: number;
  tokenSaLabel?: string;
  /** 当前凭证的签发时间 */
  tokenAt?: number;
  tokenAtText?: string;

  /** 本机行标识：只有「同账号的第二个区」这类副本才有，主记录为空 */
  /** 副本键（"PlayerID-2" 样式）；空 = 原始行 */
  copyKey?: string;
  /** 这一行走的区：android / ios / 空 = 还没标注 */
  region?: string;
  /** 区的中文名，直接显示（安卓区 / iOS 区 / 空） */
  regionLabel?: string;
  /** 非空 = 选了渠道但当前凭证用不了（原因是给用户看的） */
  regionBlocked?: string;
  /** 这个号住在某个平台账号的寄宿槽里：渠道由扫码设备固定，不再显示选区 */
  hosted?: boolean;
  /** 提供槽位的宿主账号 id（UserID == PlayerID）；空 = 没被寄宿 */
  hostedBy?: string;
  /** 存过账号密码：凭证过期能静默自动重登 */
  hasPassword?: boolean;
  /** 该渠道支持「小号管理」（目前为九游与 vivo） */
  canSubAccounts?: boolean;
  /** vivo 主账号 openid（识别同主号小号用） */
  masterOpenId?: string;
  /** vivo 是否已保存纯协议主会话 vivotoken */
  hasVivoMaster?: boolean;
  /** vivo 是否已保存持久化网页 Cookie（可纯 HTTP 静默换票） */
  hasVivoCookies?: boolean;
  /** 是否持有长效 refresh_token（4399 / 九游） */
  hasRefreshToken?: boolean;
  /** 按渠道与登录方式定制的续期策略说明 */
  renewalStrategy?: string;
  /** 统一设备库（devices.json）里该账号绑定的设备摘要 */
  deviceSummary?: {
    kind: string;
    model: string;
    os: string;
    id: string;
    sourceFile: string;
  };
  /** 上次登录用的账号名（邮箱 / 手机号），刷新时预填 */
  loginUser?: string;

  /** 是否是当前选中的账号 */
  current: boolean;
}

/** 华为扫码登录的进度 */
export interface LoginState {
  status: "idle" | "waiting" | "scanned" | "ok" | "success" | "error";
  message: string;
  /** 二维码图片（data URL） */
  qr: string;
  nick: string;
  player: string;
  /** 二维码过期时间戳（毫秒），用于倒计时 */
  expireAt: number;
  attempt: number;
  /** 底部步骤条：1 等待扫码 / 2 确认登录 / 3 完成（Go 侧是 []int） */
  steps: number[];
}

/** 手机扫码添加网易账号的进度 */
export interface ScanState {
  status: "idle" | "waiting" | "scanned" | "ready" | "done" | "error";
  message: string;
  qr: string;
  channel: string;
  uuid: string;
  expireAt: number;
  /** 这次登录的是列表里已有的账号（只是更新了凭证，没有新增） */
  existing?: boolean;
}

/** 设置面板需要的全部信息 */
export interface Settings {
  skyExe: string;
  skyFound: boolean;
  skyAuto: boolean;
  deviceId: string;
  deviceIdSet: boolean;
  deviceIdSource: string;
  deviceInfo: {
    fingerprint: string;
    uniqueId: string;
    hasKey: boolean;
    mode: string;
  };
  closeLauncher: boolean;
  /** 多开默认画质（游戏内部档位名：LowPower / Presentation；空 = 跟随游戏） */
  multiQualityMode: string;
  /** 多开默认帧率（0 = 跟随游戏） */
  multiQualityFps: number;
  /** 鼠标仲裁开关（多开后防后台客户端抢鼠标） */
  mouseArbiter: boolean;
  /** 仲裁持续时长（分钟） */
  mouseArbiterMin: number;
  /** 单开时自动点播放按钮进入游戏 */
  autoEnterPlay: boolean;
  /** 多开时自动点播放按钮进入游戏 */
  multiAutoEnter: boolean;
  /** 多开时每个账号的点击槽位（毫秒，默认 4000） */
  autoEnterSlotMs: number;
  /** 小窗口模式：突破引擎 1024×720 的窗口下限 */
  smallWindow: boolean;
  /** 小窗口模式的规划下限（默认 640×360，硬下限 320×180） */
  smallWindowMinW: number;
  smallWindowMinH: number;
  /** 容器边框：登录器提供标题栏，拖动/缩放不触发引擎限制 */
  containerFrame: boolean;
  /** 左栏宽度（像素，0 表示用默认值） */
  railWidth: number;
  accountTagOrder?: string[];
  /** 窗口标题 / 监控墙标签 / 列表的隐私打码开关（同一状态） */
  maskTitles: boolean;
  /** CI 注入的构建号（本地开发版 0）与构建时间 */
  appBuild: string;
  appBuildTime: string;
  /** 下载渠道（独立模块 release 注入） */
  release: { github: string };
  /** 官方登录窗的调试参数（设置页「开发者调试」） */
  mpayDebug: {
    /** game = 游戏目录的 4.20；platform = 平台目录的 4.21 */
    dll: string;
    /** a50 = 平台上下文（二维码只认网易大神）；ma75 = 游戏上下文（光遇手游可扫） */
    game: string;
    /** 打开窗口前不清旧登录态 */
    skipLogout: boolean;
    /** 自定义数据目录（空 = 用默认） */
    dataPath: string;
  };
  /** 公告已读序号 / 被忽略的更新构建号（存后端，localStorage 端口随机记不住） */
  releaseAnnSeen: number;
  updateDismissed: number;
  updatePending: number;
  /** 是否已同意当前版本用户协议 */
  agreementAccepted?: boolean;
  agreementVersion?: number;
  /** 多开镜像目录（第 2 个客户端从这里启动） */
  mirrorDir: string;
  /** 默认镜像目录（游戏所在盘） */
  mirrorDefault: string;
  /** 镜像目录和游戏是否同一磁盘（同盘才是硬链接、不占空间） */
  mirrorSameVolume: boolean;
  /** 游戏目录的逻辑大小，用于提示 */
  mirrorSizeText: string;
  /** 自动保存游戏截图与录屏，默认开启 */
  autoSaveScreenshots: boolean;
  /** 当前生效的截图与录屏保存根目录 */
  screenshotDir: string;
  /** 默认目录，通常为 用户图片\sky */
  screenshotDefault: string;
  /** 是否使用了自定义目录，用于决定是否显示「恢复默认」 */
  screenshotCustom: boolean;
  dataDir: string;
  version: string;
  /** exe 构建时间（文件修改时间） */
  buildTime: string;
  repo: string;
  goVersion: string;
  protocol: string;
}

/** 一条待处理的账号提示（一个账号一条） */
export interface AuthHintItem {
  kind: string;
  /** 短原因，清单里用它（message 是整句） */
  title?: string;
  message: string;
  account?: string;
  /** 相关账号的 ID：界面按它精确回跳到该账号（重名也不会串） */
  accountId?: string;
}

/** 需要用户处理的问题（比如网易凭证过期），空对象表示没有 */
export interface AuthHint {
  kind?: string;
  title?: string;
  message?: string;
  account?: string;
  accountId?: string;
  /** 一共几条待处理；>1 时界面给清单 */
  count?: number;
  /** 全部待处理提示，按发生时间排序 */
  items?: AuthHintItem[];
}

/** 一种登录方式，由后端声明，前端只负责渲染 */
export interface LoginMethodView {
  /** web | qr | sms | password | channelscan | package */
  kind: string;
  label: string;
  hint: string;
  /** 方式的唯一标识（回传给后端）；同一 kind 有多个方式时靠它区分 */
  method?: string;
}

/**
 * 「添加账号」列表里的一项。
 *
 * 前端不认识任何具体渠道：后端返回几项就渲染几行，
 * group 为 true 的点了进二级菜单（目前只有「网易账号」）。
 */
export interface LoginEntryView {
  id: string;
  /** 调用接口时用的标识：bilibili / m4399 / vivo / huawei / netease */
  action: string;
  /** 分类：official | channel | tools */
  category?: string;
  label: string;
  hint: string;
  /** 二级菜单顶部渠道详细说明 */
  summary?: string;
  /** 渠道能力标签 */
  badges?: string[];
  initial: string;
  group: boolean;
  /** 只在刷新凭证时出现，不进「添加账号」列表 */
  onlyRefresh?: boolean;
  methods: LoginMethodView[];
}

/** `/api/state` 的完整返回 */
export interface AppState {
  /** 仅前端赋值：请求发起序号，用于拒绝旧轮询对保存字段的覆盖。 */
  clientReadSequence?: number;
  accounts: AccountView[];
  /** 全部标签的聚合清单（名称 + 命中数），按首次出现顺序 */
  tags?: { name: string; count: number }[];
  /** 启动组（可重复执行的启动配方） */
  groups?: GroupView[];
  /** 当前已连接显示器工作区列表（主屏在前） */
  monitors?: { x: number; y: number; w: number; h: number }[];
  game: string;
  login: LoginState;
  scan: ScanState;
  settings: Settings;
  authHint: AuthHint;
  /** 渠道服扫码的说明（渠道清单在 Go 侧维护） */
  channelScan?: { help?: string; channels?: unknown[] };
  /** 添加账号的入口清单（Go 是唯一真相来源） */
  loginChannels?: { entries: LoginEntryView[] };
  /** 启动事件弹窗（如客户端闪退）；id 递增，前端按 id 去重展示 */
  launchAlert: { id: number; title: string; message: string } | null;
  /** 游戏版本比对（启动器打开时后台查官方接口；落后提示去发烧平台更新） */
  gameUpdate?: GameUpdateView;
  version: string;
  /** 主窗口当前是否处于最大化状态（由后端窗口状态同步） */
  windowZoomed?: boolean;
}

/** `/api/state` 里 gameUpdate 的结构（Go: fever.GameUpdate） */
export interface GameUpdateView {
  /** 是否完成了一次成功比对（网络失败 / 还没查完时 false） */
  checked: boolean;
  /** 本地包版本落后于服务器 → 提示去发烧平台更新 */
  update_needed: boolean;
  /** 展示用的版本号（"build 5219" 形式；空 = 没走平台安装，无本地基准） */
  local_version: string;
  latest_version: string;
  /** 完整版本串（v3_5219_...），排查用 */
  local_full?: string;
  latest_full?: string;
  /** 比对失败原因（网络断等），checked=false 时可能有 */
  error?: string;
}
/** 接口统一的返回包装 */
export type ApiResult<T = Record<string, unknown>> = {
  ok?: boolean;
  message?: string;
  [key: string]: unknown;
} & T;

/** 启动组里的一个成员：账号 + 它在这套里的启动参数 */
export interface GroupSlotView {
  accountKey: string;
  /** 账号显示名；账号被删掉时后端给"已删除的账号" */
  name: string;
  missing?: boolean;
  /** 画质 / 帧率 / 显示的覆盖值，空 = 跟随组 */
  mode?: string;
  fps?: number;
  display?: string;
  /** 这次启动要不要自动点进游戏；null/undefined = 跟随账号设置 */
  autoEnter?: boolean | null;
  /** 这次不启动这个号，但保留它的位置与参数 */
  disabled?: boolean;
  /** 窗口位置（物理像素）；hasRect=false 表示这套没记过位置 */
  x?: number;
  y?: number;
  w?: number;
  h?: number;
  hasRect?: boolean;
  zOrder?: number;
}

/** 一套启动组 */
export interface GroupView {
  id: string;
  name: string;
  layout: "tile" | "cascade" | "fullscreen" | string;
  cols: number;
  rows: number;
  aspect?: string;
  defMode?: string;
  defFps?: number;
  defDisplay?: string;
  /** 启动前先停掉正在跑的客户端 */
  stopFirst?: boolean;
  /** 全部就位后自动开监控墙 */
  autoWall?: boolean;
  /** 本组启用小窗口容器模式（突破 1024×720 下限并套自定义容器标题栏） */
  smallWindow?: boolean;
  gapSec?: number;
  screenW?: number;
  screenH?: number;
  slots: GroupSlotView[];
  /** 有几个槽位的账号已经不存在了 */
  missing?: number;
  updated?: string;
  // ── Compose 声明式布局扩展（可选，旧数据缺省 = 传统排列）──
  /** 窗口形态：free 自由摆位 / native 跟随游戏 / fullscreen 全屏 */
  windowMode?: "free" | "native" | "fullscreen";
  /** 容器形态：independent 各自独立窗口 / dock 统一容器分屏 */
  containerMode?: "independent" | "dock";
  /** 布局预设（与 dock/presetLayout 的 PresetId 同名）；缺省 = auto */
  preset?: "auto" | "top" | "right" | "dual" | "grid" | "custom";
  /** 启动后自动进入游戏总开关；缺省 = 开 */
  autoEnter?: boolean;
  /** 使用的内置/自定义模板 id */
  templateId?: string;
  /** 自定义 Compose 布局代码（优先于 templateId） */
  composeDsl?: string;
  /** 激活某个窗口时自动把它换到主位 */
  autoSwapFocus?: boolean;
  /** 主位 Slot 比例 */
  primaryAspect?: string;
  /** 辅位 Grid 比例 */
  auxAspect?: string;
  /** 主位账号键（按顺序绑定 primary Slot） */
  primaryKeys?: string[];
  /** 多容器配置 */
  docks?: {
    id: string;
    name: string;
    monitor: "primary" | "secondary" | "custom";
    x: number;
    y: number;
    w: number;
    h: number;
    /** 布局预设；缺省 = auto */
    preset?: "auto" | "top" | "right" | "dual" | "grid" | "custom";
    /** 自定义模式下记住的手动排列（DockWorkspaceState JSON） */
    layoutJson?: string;
    templateId?: string;
    composeDsl?: string;
    autoSwapFocus?: boolean;
    primaryKeys?: string[];
    accountKeys: string[];
  }[];
  /** 未落库的临时组（预览草稿） */
  isTemp?: boolean;
}

/** 启动器运行模式（"" 表示尚未选定，首次弹窗决定） */
export type InstallMode = "" | "managed" | "portable";

/** 手动打开旧版启动器时的处理策略 */
export type InstallOlderAction = "" | "launch_managed";

/** 手动打开新版启动器时的处理策略 */
export type InstallNewerAction = "" | "auto_replace";

/** Sigstore 官方构建溯源校验结果 */
export interface ProvenanceResult {
  status: "verified" | "disabled" | "dev" | "unverified" | "mismatch";
  summary: string;
  detail?: string;
  sha256?: string;
  repo?: string;
  workflow?: string;
  commit_sha?: string;
  run_url?: string;
  version?: string;
  build?: number;
  verified_at?: string;
  from_cache?: boolean;
}

/** 当前运行程序的正版溯源、托管位置与桌面快捷方式状态（对应 /api/release/provenance） */
export interface ProvenanceInfo {
  ok: boolean;
  message?: string;
  provenance: ProvenanceResult;
  provenanceEnabled: boolean;
  trustedRepo: string;
  managedPath: string;
  isManaged: boolean;
  managedCopyExists?: boolean;
  wasOfficialOrigin: boolean;
  installMode?: InstallMode;
  olderAction?: InstallOlderAction;
  newerAction?: InstallNewerAction;
  currentExe?: string;
  isDevBuild?: boolean;
  inVolatileDir?: boolean;
  launcherShortcutExists?: boolean;
  launcherShortcutPath?: string;
  launcherShortcutTarget?: string;
  launcherShortcutStale?: boolean;
  expectedShortcutTarget?: string;
}

/** 修改运行模式、冲突策略、迁移切换或清理旧固定副本请求体（对应 /api/release/install-mode） */
export interface InstallModeUpdateRequest {
  mode?: InstallMode;
  olderAction?: InstallOlderAction;
  newerAction?: InstallNewerAction;
  resetRemembered?: boolean;
  migrateNow?: boolean;
  launchMigrated?: boolean;
  updateShortcut?: boolean;
  cleanManaged?: boolean;
}
