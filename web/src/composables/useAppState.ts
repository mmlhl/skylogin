/**
 * 全局状态：每秒拉一次 `/api/state`，界面完全由它驱动。
 *
 * 设计取舍：不做复杂的本地状态同步（不需要 Vuex/Pinia），
 * 因为数据量小、来源单一——Go 是唯一的真相来源，前端只负责展示。
 * 这样别的开发者接手时，只要看懂 `state` 一个对象就够了。
 */
import { reactive, ref } from "vue";
import { api } from "../api/client";
import type { AccountView, AppState } from "../api/types";

/** 默认状态：第一次请求回来前先占位，避免界面闪烁 */
function emptyState(): AppState {
  return {
    accounts: [],
    game: "未启动",
    login: { status: "idle", message: "", qr: "", nick: "", player: "", expireAt: 0, attempt: 0, steps: [] },
    scan: { status: "idle", message: "", qr: "", channel: "", uuid: "", expireAt: 0 },
    settings: {
      skyExe: "",
      skyFound: false,
      skyAuto: false,
      deviceId: "",
      deviceIdSet: false,
      deviceIdSource: "",
      deviceInfo: { fingerprint: "", uniqueId: "", hasKey: false, mode: "" },
      closeLauncher: true,
      pinPCores: true,
      multiQualityMode: "",
      multiQualityFps: 0,
  mouseArbiter: false,
  mouseArbiterMin: 0,
      autoEnterPlay: true,
      multiAutoEnter: true,
  autoEnterSlotMs: 4000,
      smallWindow: false,
      smallWindowMinW: 640,
      smallWindowMinH: 360,
      containerFrame: false,
      railWidth: 0,
      accountTagOrder: [],
      maskTitles: true,
      appBuild: "0",
      appBuildTime: "",
      release: { github: "" },
      releaseAnnSeen: 0,
      updateDismissed: 0,
      updatePending: 0,
      agreementAccepted: true,
      agreementVersion: 1,
      mirrorDir: "",
      mirrorDefault: "",
      mirrorSameVolume: true,
      mirrorSizeText: "",
      autoSaveScreenshots: true,
      screenshotDir: "",
      screenshotDefault: "",
      screenshotCustom: false,
      dataDir: "",
      version: "",
      buildTime: "",
      repo: "",
      goVersion: "",
      protocol: "",
    mpayDebug: { dll: "game", game: "a50", skipLogout: false, dataPath: "" },
    },
    authHint: {},
    launchAlert: null,
    gameUpdate: { checked: false, update_needed: false, local_version: "", latest_version: "" },
    version: "",
    windowZoomed: false,
  };
}

/** 整个应用共享的状态对象 */
export const state = reactive<AppState>(emptyState());

/** 当前选中的账号 */

/** 最近一次轮询的错误（网络断了之类），给界面提示用 */
export const pollError = reactive({ message: "" });
/** 是否已至少成功拉取过一次服务端状态（避免已同意用户首帧闪现协议弹窗） */
export const stateLoaded = ref(false);

/** 拉一次状态 */
export async function refresh() {
  try {
    const data = await api.state();
    Object.assign(state, data);
    stateLoaded.value = true;
    pollError.message = "";
  } catch (e) {
    pollError.message = e instanceof Error ? e.message : String(e);
  }
}

/** 启动轮询；返回停止函数。
 *
 * 窗口不可见（最小化 / 切到后台）时把间隔拉到 10 秒：这时候没人看界面，
 * 每秒一次请求纯属白烧 CPU。可见时立刻恢复并补一次刷新，切回来不会看到旧数据。
 */
export function startPolling(intervalMs = 1000): () => void {
  const idleMs = Math.max(intervalMs * 10, 10000);
  let timer = 0;
  let current = intervalMs;

  const schedule = (ms: number) => {
    if (timer) window.clearInterval(timer);
    current = ms;
    timer = window.setInterval(refresh, ms);
  };

  const onVisibility = () => {
    if (document.visibilityState === "hidden") {
      schedule(idleMs);
    } else {
      void refresh(); // 立刻补一次，别让用户看到过期状态
      schedule(intervalMs);
    }
  };

  void refresh();
  timer = window.setInterval(refresh, intervalMs);
  document.addEventListener("visibilitychange", onVisibility);

  return () => {
    window.clearInterval(timer);
    document.removeEventListener("visibilitychange", onVisibility);
  };
}
