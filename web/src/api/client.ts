/**
 * 前端与 Go 交互的唯一入口。
 *
 * 工作方式：
 *   1. Go 用 net/http 在 127.0.0.1 的随机端口起一个本地服务（internal/web/server.go）
 *   2. 界面（WebView2 里的这个页面）跟它是同源，所以直接 fetch 相对路径即可
 *   3. 所有接口都返回 JSON，失败时带 { ok: false, message }
 *
 * 想加新功能时，改这三处：
 *   - Go：internal/web/server.go 注册路由 + internal/app 里实现
 *   - 这里：加一个请求函数
 *   - types.ts：补上返回结构
 */
import type { ApiResult, AppState, GameUpdateView, GroupView } from "./types";
import type {
  LayoutRequest,
  LayoutPlan,
  MultiLaunchFreeOptions,
} from "../shellkit/contract";

export type LaunchResult = ApiResult<{
  needConfirm?: boolean;
  failed?: string[];
  validCount?: number;
  totalCount?: number;
}>;

/** 云端最新发行版元数据（对应 /api/release/check 返回中的 latest） */
export interface ReleaseLatest {
  version: string;
  build: number;
  download_url: string;
  direct_url?: string;
  sha256?: string;
  size?: number;
  attestation_url?: string;
  commit_sha?: string;
  run_url?: string;
  changelog: string;
  force: boolean;
  published_at: string;
}

/** 跨版本更新日志条目（对应 /api/release/check 返回中的 changelogs） */
export interface ReleaseChangelogItem {
  version: string;
  build: number;
  changelog: string;
  published_at?: string;
}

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

/** 当前运行程序的正版与构建溯源信息（对应 /api/release/provenance） */
export interface ProvenanceInfo {
  ok: boolean;
  message?: string;
  provenance: ProvenanceResult;
  provenanceEnabled: boolean;
  trustedRepo: string;
  managedPath: string;
  isManaged: boolean;
  wasOfficialOrigin: boolean;
  installMode?: "" | "managed" | "portable";
  olderAction?: "" | "launch_managed";
  newerAction?: "" | "auto_replace";
  currentExe?: string;
  isDevBuild?: boolean;
  launcherShortcutExists?: boolean;
  launcherShortcutPath?: string;
}

/** 应用内更新下载与校验状态（对应 /api/release/download(/status)） */
export interface ReleaseDownloadState {
  status: "idle" | "downloading" | "verifying" | "ready" | "applying" | "error" | "cancelled";
  version?: string;
  build?: number;
  downloaded: number;
  total: number;
  percent: number;
  speed_bps: number;
  sha256?: string;
  provenance?: ProvenanceResult;
  requires_confirm: boolean;
  warning?: string;
  error?: string;
}

const DEFAULT_REQUEST_TIMEOUT_MS = 35000;

/** 通用请求：自动带 JSON 头、自动解析、超时中断抛错、失败返回 { ok: false } */
async function request<T = ApiResult>(
  path: string,
  init?: RequestInit,
  timeoutMs = DEFAULT_REQUEST_TIMEOUT_MS,
): Promise<T> {
  const controller = timeoutMs > 0 ? new AbortController() : undefined;
  let timedOut = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  if (controller) {
    timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, timeoutMs);
  }
  const externalSignal = init?.signal;
  const onExternalAbort = () => controller?.abort();
  if (externalSignal && controller) {
    if (externalSignal.aborted) controller.abort();
    else externalSignal.addEventListener("abort", onExternalAbort, { once: true });
  }
  let res: Response;
  let text: string;
  try {
    res = await fetch(path, {
      cache: "no-store",
      ...init,
      signal: controller?.signal ?? externalSignal,
      headers: { "Content-Type": "application/json", ...(init?.headers || {}) },
    });
    text = await res.text();
  } catch (e) {
    if (
      timedOut ||
      (e instanceof DOMException && e.name === "AbortError") ||
      (e instanceof Error && e.name === "AbortError")
    ) {
      throw new Error("请求超时，请稍后重试");
    }
    throw e;
  } finally {
    if (timer !== undefined) clearTimeout(timer);
    if (externalSignal && controller) {
      externalSignal.removeEventListener("abort", onExternalAbort);
    }
  }
  let data: unknown = {};
  try {
    data = text ? JSON.parse(text) : {};
  } catch {
    // 非 JSON（典型是路由不存在时的 404 纯文本）：不要抛给调用方去猜，
    // 统一转成 { ok:false } —— 抛错的话调用方没 catch 就会**静默失败**，
    // 用户看到的就是"设了没反应"（2026-11-11 画质保存就是这么丢的）。
    return {
      ok: false,
      message: `接口返回异常（HTTP ${res.status}）：${path}`,
    } as T;
  }
  if (!res.ok) {
    const msg =
      (data as { message?: string })?.message ||
      `请求失败（HTTP ${res.status}）`;
    return { ok: false, message: msg, ...(data as object) } as T;
  }
  return data as T;
}

/** 把参数拼成 query string（只保留非 undefined） */
function qs(
  params: Record<string, string | number | boolean | undefined>,
): string {
  const u = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== "") u.set(k, String(v));
  }
  const s = u.toString();
  return s ? `?${s}` : "";
}

let stateReadSequence = 0;
let latestStateSnapshot: AppState | undefined;
export const latestStateReadSequence = () => stateReadSequence;

export const api = {
  /** 拉取整个界面状态（左栏账号、扫码进度、设置、提示） */
  state: async () => {
    const sequence = ++stateReadSequence;
    const data = await request<AppState>("/api/state", undefined, 8000);
    if ((data as { ok?: boolean }).ok === false) {
      throw new Error((data as { message?: string }).message || "获取状态失败");
    }
    // 轮询可以重叠，较早发出的慢响应不能把运行状态等其它字段整体带回旧快照。
    if (latestStateSnapshot && sequence < (latestStateSnapshot.clientReadSequence ?? 0)) return latestStateSnapshot;
    latestStateSnapshot = { ...data, clientReadSequence: sequence };
    return latestStateSnapshot;
  },

  /** 主窗口按钮：min / max（最大化与还原切换）/ close。
   *  窗口是无边框的，系统不再画标题栏，这三个动作由前端标题条触发。 */
  windowControl: (action: "min" | "max" | "close") =>
    request<ApiResult<{ zoomed?: boolean }>>("/api/window", {
      method: "POST",
      body: JSON.stringify({ action }),
    }),

  /** 触发无边框主窗口边缘拖动缩放（edge: n/s/e/w/ne/nw/se/sw）。 */
  windowResize: (edge: string) =>
    request<ApiResult<{ zoomed?: boolean }>>("/api/window", {
      method: "POST",
      body: JSON.stringify({ action: "resize", edge }),
    }),

  /** 查询主窗口当前状态（如是否最大化）。 */
  windowState: () =>
    request<ApiResult<{ zoomed?: boolean }>>("/api/window", {
      method: "GET",
    }),

  /** 让窗口进入系统拖动循环（标题条 mousedown 时调）。
   *  WebView2 的客户区被 Chromium 吃掉鼠标事件，页面里的拖拽不会变成窗口拖动。 */
  windowDrag: () =>
    request("/api/window", {
      method: "POST",
      body: JSON.stringify({ action: "drag" }),
    }),

  /** 挂起/恢复 WebView 渲染进程（窗口不可见时省内存）。
   *  挂起后页面状态保留，恢复不用重新加载。 */
  windowSuspend: (on: boolean) =>
    request("/api/window", {
      method: "POST",
      body: JSON.stringify({ action: on ? "suspend" : "resume" }),
    }),

  /** 启动游戏：Go 会关掉发烧平台、取票、冒充平台窗口 */
  launch: (id?: string) =>
    request(
      "/api/launch",
      {
        method: "POST",
        ...(id ? { body: JSON.stringify({ id }) } : {}),
      },
      45000,
    ),

  /** 多开：每个账号起一个客户端；带 cols/rows 时窗口就绪后渐进平铺；w/h 自定义窗口尺寸；
   *  display "cascade" = 窗口堆叠（文件窗式错开），"fullscreen" = 全屏（不排列，切换靠监控墙）；
   *  free 只在 windowMode === "free" 时透传：后端按模板/DSL 求解矩形并套容器框。 */
  launchMulti: (
    ids: string[],
    layout?: { cols: number; rows: number },
    size?: { w: number; h: number },
    display?: "tile" | "cascade" | `cascade:${string}` | "fullscreen",
    qualityMode?: string,
    qualityFps?: number,
    free?: MultiLaunchFreeOptions,
    skipFailed?: boolean,
  ): Promise<LaunchResult> =>
    request<LaunchResult>(
      "/api/launch-multi",
      {
        method: "POST",
        body: JSON.stringify({
          ids,
          cols: layout?.cols,
          rows: layout?.rows,
          w: size?.w,
          h: size?.h,
          display: display && display !== "tile" ? display : undefined,
          qualityMode,
          qualityFps,
          // 自由小窗：只有窗口形态是 free 时才带这一层参数，其它模式后端仍走传统网格
          windowMode: free?.windowMode,
          containerMode: free?.containerMode,
          preset: free?.preset,
          templateId: free?.templateId,
          composeDsl: free?.composeDsl,
          primaryAspect: free?.primaryAspect,
          auxAspect: free?.auxAspect,
          autoSwapFocus: free?.autoSwapFocus,
          primaryKeys: free?.primaryKeys,
          skipFailed: Boolean(skipFailed),
        }),
      },
      45000,
    ),

  /** 检查更新（构建号由后端注入，本地开发版为 0；sinceBuild 可选用于拉取指定构建以来的更新日志） */
  releaseCheck: (sinceBuild?: number) =>
    request<
      ApiResult & {
        build?: number;
        version?: string;
        hasUpdate?: boolean;
        latest?: ReleaseLatest;
        changelogs?: ReleaseChangelogItem[];
      }
    >("/api/release/check", {
      method: "POST",
      ...(sinceBuild && sinceBuild > 0
        ? { body: JSON.stringify({ sinceBuild }) }
        : {}),
    }),

  /** 查询当前运行程序（及可选刷新）的 Sigstore 构建溯源信息 */
  releaseProvenance: (refresh = false) =>
    request<ProvenanceInfo>(
      `/api/release/provenance?refresh=${refresh ? "1" : "0"}`,
    ),

  /** 设置启动器运行模式或更新版本冲突处理策略 */
  releaseSetInstallMode: (opts: {
    mode?: "" | "managed" | "portable";
    olderAction?: "" | "launch_managed";
    newerAction?: "" | "auto_replace";
    resetRemembered?: boolean;
    migrateNow?: boolean;
  }) =>
    request<ProvenanceInfo & { message?: string }>("/api/release/install-mode", {
      method: "POST",
      body: JSON.stringify(opts),
    }),

  /** 开始应用内下载更新包 */
  releaseStartDownload: (latest?: Partial<ReleaseLatest>) =>
    request<{
      ok: boolean;
      state: ReleaseDownloadState;
      error?: string;
      message?: string;
    }>("/api/release/download", {
      method: "POST",
      body: JSON.stringify(latest || {}),
    }),

  /** 轮询应用内更新下载与校验进度 */
  releaseDownloadStatus: () =>
    request<{
      ok: boolean;
      state: ReleaseDownloadState;
      message?: string;
    }>("/api/release/download/status"),

  /** 取消正在进行的应用内更新下载 */
  releaseCancelDownload: () =>
    request<{ ok: boolean; message?: string }>("/api/release/download/cancel", {
      method: "POST",
    }),

  /** 执行替换并重启应用完成更新 */
  releaseApplyUpdate: (forceUnverified = false) =>
    request<{ ok: boolean; error?: string; message?: string }>(
      "/api/release/apply",
      {
        method: "POST",
        body: JSON.stringify({ forceUnverified }),
      },
    ),

  /** 游戏版本：立刻重新比对一次（提示条上的「重新检查」） */
  gameUpdateCheck: () =>
    request<{ ok?: boolean; gameUpdate?: GameUpdateView }>(
      "/api/gameupdate/check",
      { method: "POST" },
    ),

  /** 游戏版本落后时：打开发烧平台本体让用户更新游戏（找不到本体时 Go 会开官网） */
  gameUpdateOpenPlatform: () =>
    request("/api/gameupdate/open-platform", { method: "POST" }),

  /** 增量拉取公告（since = 已见过的最大公告序号） */
  releaseAnnouncements: (since: number) =>
    request(`/api/release/announcements${qs({ since })}`, { method: "POST" }),

  /** 记录公告已读序号 / 被忽略的更新构建号（存后端配置） */
  releaseState: (
    annSeen: number,
    dismissedBuild: number,
    pendingBuild: number,
  ) =>
    request("/api/release/state", {
      method: "POST",
      body: JSON.stringify({ annSeen, dismissedBuild, pendingBuild }),
    }),

  /** 用系统浏览器打开下载渠道（白名单在 release 包里） */
  openExternal: (url: string) =>
    request("/api/openurl", { method: "POST", body: JSON.stringify({ url }) }),

  /** 切换隐私打码（窗口标题 / 监控墙标签 / 列表显示同一开关） */
  setMaskTitles: (on: boolean) =>
    request("/api/ui/mask", { method: "POST", body: JSON.stringify({ on }) }),

  /** 同意当前版本用户协议 */
  acceptAgreement: () =>
    request("/api/agreement/accept", { method: "POST" }),

  /** 退出登录器（用户拒绝协议时调用） */
  quitApp: () =>
    request("/api/app/quit", { method: "POST" }),

  /** 为单个账号在桌面创建管理员权限快捷方式 */
  createAccountShortcut: (id: string) =>
    request<ApiResult & { path?: string }>("/api/shortcuts/account", {
      method: "POST",
      body: JSON.stringify({ id }),
    }),

  /** 为启动组在桌面创建管理员权限快捷方式 */
  createGroupShortcut: (id: string) =>
    request<ApiResult & { path?: string }>("/api/shortcuts/group", {
      method: "POST",
      body: JSON.stringify({ id }),
    }),

  /** 为启动器本体在桌面创建快捷方式并校验落盘 */
  createLauncherShortcut: () =>
    request<ApiResult & { path?: string; exists?: boolean }>("/api/shortcuts/launcher", {
      method: "POST",
    }),

  /** 把正在运行的客户端窗口按 cols×rows 网格铺到主屏；w/h 自定义窗口尺寸 */
  arrange: (cols: number, rows: number, size?: { w: number; h: number }) =>
    request("/api/arrange", {
      method: "POST",
      body: JSON.stringify({ cols, rows, w: size?.w, h: size?.h }),
    }),

  /** 开/关监控墙（正在运行客户端的实时缩略图，点格子切到前台） */
  wallToggle: () =>
    request<ApiResult & { message?: string }>("/api/wall", { method: "POST" }),

  /** 记住界面壳偏好（WebView2 端口随机，localStorage 记不住，存后端配置） */
  saveShell: (shell: number) =>
    request("/api/ui/shell", {
      method: "POST",
      body: JSON.stringify({ shell }),
    }),

  /** 读取界面壳偏好（没有记录时返回 -1） */
  loadShell: () => request<ApiResult & { shell?: number }>("/api/ui/shell"),

  /** 切换当前账号 */
  selectAccount: (id: string) =>
    request(`/api/accounts/select${qs({ id })}`, { method: "POST" }),

  /** 改账号别名 */
  renameAccount: (id: string, name: string) =>
    request(`/api/accounts/rename${qs({ id, name })}`, { method: "POST" }),

  /** 停止这个账号正在运行的光遇 */
  stopAccount: (id: string) =>
    request(`/api/accounts/stop${qs({ id })}`, { method: "POST" }),

  /** 删除账号 */
  deleteAccount: (id: string) =>
    request(`/api/accounts/delete${qs({ id })}`, { method: "POST" }),

  /** 保存某行账号的画质/帧率（账号级 = 具体档位） */
  /** 保存账号级游戏设置：画质 / 帧率 / 显示方式（空/0 = 跟随游戏）
   *  autoEnter = 这一行的自动进入开关：true/false 明确设置，null 跟随全局 */
  setGameSettings: (
    id: string,
    mode: string,
    fps: number,
    display: string,
    autoEnter?: boolean | null,
  ) =>
    request("/api/accounts/gamesettings", {
      method: "POST",
      body: JSON.stringify({ id, mode, fps, display, autoEnter }),
    }),

  /**
   * 保存某个账号的标签（整组替换）。
   * 副本与原件各存各的：传的是哪一行的 id，就只改那一行。
   * 返回里带最新的聚合清单，界面不用等下一轮轮询。
   */
  setAccountTags: (id: string, tags: string[]) =>
    request<ApiResult & { account?: { id: string; tags: string[] }; tags?: { name: string; count: number }[] }>(
      "/api/accounts/tags",
      {
        method: "POST",
        body: JSON.stringify({ id, tags }),
      },
    ),

  /** 按给定顺序重排账号行序（顺序就是账号文件的行序） */
  reorderAccounts: (ids: string[]) =>
    request<ApiResult & { ids?: string[] }>("/api/accounts/reorder", {
      method: "POST",
      body: JSON.stringify({ ids }),
    }),

  setTagOrder: (tags: string[]) =>
    request<ApiResult & { tagOrder?: string[] }>("/api/accounts/tag-order", {
      method: "POST",
      body: JSON.stringify({ tags }),
    }),

  planLayout: (body: LayoutRequest) =>
    request<LayoutPlan>("/api/layout/plan", {
      method: "POST",
      body: JSON.stringify(body),
    }),

  /** 新建/更新一套启动组（带 id = 更新）。返回里带最新清单，省一次轮询 */
  saveGroup: (g: GroupView) =>
    request<ApiResult & { id?: string; groups?: GroupView[] }>(
      "/api/groups/save",
      {
        method: "POST",
        body: JSON.stringify(g),
      },
    ),

  /** 删除一套启动组（不存在也算成功） */
  deleteGroup: (id: string) =>
    request<ApiResult & { groups?: GroupView[] }>("/api/groups/delete", {
      method: "POST",
      body: JSON.stringify({ id }),
    }),

  /** 按一套启动组拉起客户端（后端会先停掉正在跑的，再按位置摆） */
  launchGroup: (id: string, skipFailed = false): Promise<LaunchResult> =>
    request<LaunchResult>(
      "/api/groups/launch",
      {
        method: "POST",
        body: JSON.stringify({ id, skipFailed: Boolean(skipFailed) }),
      },
      45000,
    ),

  /**
   * 读当前运行中客户端的窗口矩形（按启动顺序）。
   * 给「记住当前各窗口位置」用：用户手动摆好窗口，我们照抄坐标。
   */
  clientRects: () =>
    request<{
      ok?: boolean;
      message?: string;
      screenW?: number;
      screenH?: number;
      workArea?: { x: number; y: number; w: number; h: number };
      rects?: {
        id: string;
        name: string;
        x: number;
        y: number;
        w: number;
        h: number;
        fullscreen?: boolean;
        zOrder?: number;
      }[];
    }>("/api/clients/rects"),

  /** 创建一条账号的副本（name 为空时后端自动起名，region 为空表示副本先不选区） */
  duplicateAccount: (id: string, name: string, region = "") =>
    request("/api/accounts/duplicate", {
      method: "POST",
      body: JSON.stringify({ id, name, region }),
    }),

  /** 拉取同主号下的全部游戏小号（九游 / vivo） */
  listSubAccounts: (id: string) =>
    request<{
      ok?: boolean;
      message?: string;
      channel?: string;
      channelName?: string;
      masterLabel?: string;
      items?: {
        id: string;
        nickname: string;
        added: boolean;
        existingKey?: string;
        isCurrent: boolean;
        isLastLogin?: boolean;
        frozen?: boolean;
      }[];
    }>(`/api/accounts/subaccounts${qs({ id })}`),

  /** 一键添加或切换到同主号下的指定小号 */
  addSubAccount: (sourceId: string, subId: string, nickname = "") =>
    request<{
      ok?: boolean;
      message?: string;
      key?: string;
      name?: string;
      existed?: boolean;
    }>("/api/accounts/subaccounts/add", {
      method: "POST",
      body: JSON.stringify({ sourceId, subId, nickname }),
    }),

  /** 设置账号的所选渠道（仅网易官方账号；空值 = 先不选） */
  setAccountRegion: (id: string, region: string) =>
    request(`/api/accounts/region${qs({ id, region })}`, { method: "POST" }),

  /**
   * 无头账号密码登录：不弹网易登录窗，直接在这里收账号密码，
   * 由 mpay.dll 的无界面接口完成登录。
   *
   * 好处：① 凭证天然是游戏身份，选渠道能立刻生效；
   *       ② 密码能用 Windows DPAPI 加密存下来，凭证过期后自动重登。
   */
  headlessLogin: (user: string, password: string, region = "", name = "") =>
    request("/api/accounts/headless-login", {
      method: "POST",
      body: JSON.stringify({ user, password, region, name }),
    }),

  /**
   * 刷新凭证：用存下来的账号密码静默重登。
   * 没存密码（扫码 / 官方登录窗进来的）会返回 ok:false，调用方改成弹输入框。
   */
  reloginAccount: (id: string) =>
    request<{
      ok?: boolean;
      message?: string;
      result?: { name?: string; canHost?: boolean };
    }>("/api/accounts/relogin", {
      method: "POST",
      body: JSON.stringify({ id }),
    }),

  /**
   * 寄宿池状态：哪些账号能当宿主、槽里现在记着谁、还有没有空槽。
   *
   * 一个平台账号只能带一个扫码号（服务端一对一），槽满了要用新号就会顶掉旧号。
   */
  hostPool: () => request("/api/hosts"),

  /** 华为扫码：开始（Go 去华为申请二维码） */
  startHuaweiLogin: () => request("/api/login", { method: "POST" }),

  /** 华为扫码：取消 */
  cancelHuaweiLogin: () => request("/api/login/cancel", { method: "POST" }),

  /** 网易扫码：开始（Go 去 MPay 申请二维码） */
  /** 网易扫码：开始（Go 去 MPay 申请二维码）。host 非空表示指定寄宿到哪个平台账号的槽 */
  startScan: (host = "") =>
    request(
      `/api/scan/start${host ? `?host=${encodeURIComponent(host)}` : ""}`,
      { method: "POST" },
    ),

  /** 网易扫码：停止 */
  stopScan: () => request("/api/scan/stop", { method: "POST" }),

  /**
   * 渠道网页登录（B站 / 4399 / vivo 共用一套流程，key 区分渠道）。
   * 打开官方登录页子进程，捕获凭证后在线验证并存账号。
   *
   * key 不再由前端枚举：它是后端登录入口清单里的 action 字段
   * （后端少一个渠道，前端就不会传这个 key）。
   */
  startChannelLogin: (key: string, targetUserID = "") =>
    request(`/api/${key}/login/start`, {
      method: "POST",
      body: JSON.stringify({ targetUserId: targetUserID }),
    }),

  /** 渠道网页登录进度（waiting / done / failed） */
  channelLoginStatus: (key: string) => request(`/api/${key}/login/status`),

  /**
   * 渠道「协议登录」（九游密码 / 验证码）：不开窗，Go 侧直接算凭证。
   * method 传 password 或 sms（空即账号密码）。
   * 立即返回，进度走 channelLoginStatus；需要用户输入时 status 里带 ask。
   */
  startProtocolLogin: (key: string, method = "password") =>
    request("/api/channel/login/start", {
      method: "POST",
      body: JSON.stringify({ channel: key, method }),
    }),

  /** 提交上一步 ask 的答案（表单各字段或选项的 value） */
  answerChannelAsk: (key: string, values: Record<string, string>) =>
    request("/api/channel/login/answer", {
      method: "POST",
      body: JSON.stringify({ channel: key, values }),
    }),

  /**
   * 取消正在进行的协议登录。
   *
   * 扫码类流程（应用宝）会一直阻塞等用户扫，关掉对话框必须立刻取消，
   * 否则后端 tracker 会占着 5 分钟，用户再点就是"没反应"。
   */
  cancelChannelLogin: (key: string) =>
    request("/api/channel/login/cancel", {
      method: "POST",
      body: JSON.stringify({ channel: key }),
    }),

  /** 保存设置（只传要改的字段） */
  saveSettings: (payload: {
    skyExe?: string;
    deviceId?: string;
    mirrorDir?: string;
    closeLauncher?: boolean;
    multiQualityMode?: string;
    multiQualityFps?: number;
    mouseArbiter?: boolean;
    mouseArbiterMin?: number;
    /** 单开时自动点播放按钮进入游戏 */
    autoEnterPlay?: boolean;
    /** 多开时自动点播放按钮进入游戏 */
    multiAutoEnter?: boolean;
    /** 多开时每个账号的点击槽位（毫秒） */
    autoEnterSlotMs?: number;
    /** 小窗口模式：突破引擎 1024×720 的窗口下限 */
    smallWindow?: boolean;
    /** 小窗口模式的规划下限（默认 640×360） */
    smallWindowMinW?: number;
    smallWindowMinH?: number;
    /** 容器边框：登录器提供标题栏，拖动/缩放不触发引擎限制 */
    containerFrame?: boolean;
    /** 启动期绑 P 核（混合架构防掉号），默认开 */
    pinPCores?: boolean;
    /** 自动保存游戏截图与录屏 */
    autoSaveScreenshots?: boolean;
    /** 截图与录屏保存根目录（传空串恢复默认） */
    screenshotDir?: string;
  }) =>
    request("/api/settings", { method: "POST", body: JSON.stringify(payload) }),

  /** 选择游戏 exe（会弹系统文件框，传 0 不设超时） */
  pickSkyPath: () =>
    request<ApiResult & { path?: string }>(
      `/api/settings/pick-path${qs({})}`,
      { method: "POST" },
      0,
    ),

  /** 选择目录（会弹系统文件夹框，传 0 不设超时） */
  pickFolder: (title?: string) =>
    request<ApiResult & { path?: string }>(
      "/api/settings/pick-folder",
      {
        method: "POST",
        body: title ? JSON.stringify({ title }) : undefined,
      },
      0,
    ),

  /** 打开截图与录屏保存目录 */
  openScreenshotDir: () =>
    request("/api/settings/open-screenshot-dir", { method: "POST" }),

  /**
   * 重新注册设备号。
   * mode：fingerprint 固定算法 / random 随机（不传则沿用当前模式）
   */
  registerDevice: (mode?: "fingerprint" | "random") =>
    request("/api/device/register", {
      method: "POST",
      body: JSON.stringify(mode ? { mode } : {}),
    }),

  /** 手动指定设备号 */
  setCustomDevice: (id: string) =>
    request(`/api/device/custom${qs({ id })}`, { method: "POST" }),

  /** 清理工具产生的数据或缓存 */
  cleanup: (opts: { accounts?: boolean; cache?: boolean; logs?: boolean } = { cache: true, logs: true }) =>
    request<ApiResult<{ done?: string[] }>>("/api/cleanup", {
      method: "POST",
      body: JSON.stringify({
        accounts: !!opts.accounts,
        cache: !!opts.cache,
        logs: !!opts.logs,
      }),
    }),

  /** 导出账号、启动组与配置为跨设备 .zip 备份（会弹系统保存框，传 0 不设超时） */
  exportData: (): Promise<ApiResult<{ path?: string; cancelled?: boolean }>> =>
    request<ApiResult<{ path?: string; cancelled?: boolean }>>(
      "/api/data/export",
      { method: "POST" },
      0,
    ),

  /** 从 .zip 备份恢复账号、设备ID、渠道Cookie与配置（会弹系统打开框，传 0 不设超时） */
  importData: (): Promise<
    ApiResult<{
      path?: string;
      cancelled?: boolean;
      accounts?: number;
      groups?: number;
      devices?: number;
      cookies?: number;
    }>
  > =>
    request<
      ApiResult<{
        path?: string;
        cancelled?: boolean;
        accounts?: number;
        groups?: number;
        devices?: number;
        cookies?: number;
      }>
    >("/api/data/import", { method: "POST" }, 0),

  /** 记住左栏宽度（拖完调一次） */
  setRailWidth: (width: number) =>
    request("/api/ui/rail-width", {
      method: "POST",
      body: JSON.stringify({ width }),
    }),

  /** 打开日志文件夹 */
  openLogs: () => request("/api/open-logs", { method: "POST" }),

  /**
   * 网页登录：打开网易官方登录页，用户在页面里登录，后端存下 token。
   * targetUserId 非空表示给已有账号刷新凭证（后端会校验账号 id 是否一致）。
   */
  webLoginStart: (targetUserId = "") =>
    request("/api/web-login/start", {
      method: "POST",
      body: JSON.stringify({ targetUserId }),
    }),

  /** 网页登录进度（等待/成功/失败） */
  webLoginStatus: () => request("/api/web-login/status"),

  /**
   * 账号密码登录：起子进程加载官方 mpay.dll，弹网易自己的登录窗。
   * targetUserId 非空表示给已有账号刷新凭证（后端会校验账号 id 是否一致）。
   */
  mpayLoginStart: (targetUserId = "") =>
    request("/api/mpay-login/start", {
      method: "POST",
      body: JSON.stringify({ targetUserId }),
    }),

  /** 保存官方登录窗的调试参数（设置页「开发者调试」） */
  saveMpayDebug: (
    dll: string,
    game: string,
    skipLogout: boolean,
    dataPath: string,
  ) =>
    request("/api/mpay/debug", {
      method: "POST",
      body: JSON.stringify({ dll, game, skipLogout, dataPath }),
    }),

  /** 渠道服游戏内扫码：强制用游戏身份开窗，渠道服 App 也能扫 */
  mpayChannelStart: () =>
    request("/api/mpay-login/channel-start", { method: "POST", body: "{}" }),

  /** 账号密码登录进度 */
  mpayLoginStatus: () =>
    request<{
      phase?: string;
      message?: string;
      account?: string;
      userId?: string;
    }>("/api/mpay-login/status"),

  /** 取消账号密码登录（结束子进程） */
  mpayLoginCancel: () => request("/api/mpay-login/cancel", { method: "POST" }),

  /** 手机号登录：发送验证码 */
  smsSend: (mobile: string) =>
    request("/api/sms/send", {
      method: "POST",
      body: JSON.stringify({ mobile }),
    }),

  /**
   * 手机号登录：校验验证码并保存账号。
   * targetUserId 非空表示刷新已有账号，后端会校验登录的是不是同一个账号。
   */
  smsLogin: (mobile: string, code: string, targetUserId = "") =>
    request("/api/sms/login", {
      method: "POST",
      body: JSON.stringify({ mobile, code, targetUserId }),
    }),
};
