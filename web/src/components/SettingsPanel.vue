<script setup lang="ts">
/**
 * 设置弹层（桌面双栏卡片架构）。
 *
 * 「登录设备」有三档，对应 Go 侧的三种设备号来源：
 *   按本机  fingerprint —— 按本机硬件算，同一台机器永远一样
 *   随机    random      —— 重新生成一个，相当于换一个客户端身份
 *   填入已有 custom    —— 自己填，适合从别处抄来的设备号
 *
 * 和 Go 的交互（都走本地 /api）：
 *   /api/ui/shell                  界面方案偏好
 *   /api/device/register { mode }  按本机 / 重新申请
 *   /api/device/custom   ?id=      填入已有
 *   /api/settings/pick-path        选游戏 exe（Go 弹系统文件框）
 *   /api/settings/pick-folder      选多开镜像目录 / 截图与录屏保存目录
 *   /api/settings/open-screenshot-dir 打开截图与录屏保存目录
 *   /api/settings { closeLauncher / mirrorDir / autoSaveScreenshots / screenshotDir }
 *   /api/open-logs、/api/cleanup
 */
import { computed, onMounted, ref, watch } from "vue";
import {
  AlertTriangle,
  ArrowRightLeft,
  Check,
  Copy,
  Download,
  ExternalLink,
  FolderOpen,
  HardDrive,
  Info,
  RefreshCw,
  ShieldCheck,
  SlidersHorizontal,
  Terminal,
  Trash2,
  Upload,
  X,
} from "lucide-vue-next";
import { NTag, useDialog, useMessage } from "naive-ui";
import {
  api,
  type ProvenanceInfo,
  type ProvenanceResult,
  type ReleaseChangelogItem,
  type ReleaseLatest,
} from "../api/client";
import { refresh, state } from "../composables/useAppState";
import { SHELLS, activeShell } from "../shellkit/appearance";
import type { LauncherStore } from "../shellkit/contract";
import PromptDialog from "./PromptDialog.vue";
import UpdateModal from "./UpdateModal.vue";
import UserAgreementModal from "./UserAgreementModal.vue";

type SettingsTab = "general" | "data" | "about" | "dev";

const props = defineProps<{ show: boolean; store?: LauncherStore }>();
const emit = defineEmits<{
  (e: "update:show", v: boolean): void;
  (e: "close"): void;
}>();

const showAgreement = ref(false);

// 开发者调试（mpay.dll / game id / 数据目录）默认隐藏。
// 这几项会直接改变官方登录窗的行为，选错了登录窗就打不开，普通玩家不该看到；
// 需要时在地址后面加 ?dev=1 打开（设置页只在本机 127.0.0.1 上跑）。
const devMode = new URLSearchParams(location.search).has("dev");

const activeTab = ref<SettingsTab>("general");

const TAB_ITEMS = computed(() => {
  const items: Array<{ id: SettingsTab; label: string; subtitle: string }> = [
    { id: "general", label: "外观与启动", subtitle: "界面方案、游戏路径与多开策略" },
    { id: "data", label: "设备与数据", subtitle: "设备指纹、备份恢复与数据清理" },
    { id: "about", label: "更新与关于", subtitle: "版本检查、构建溯源与项目社区" },
  ];
  if (devMode) {
    items.push({ id: "dev", label: "开发者调试", subtitle: "官方登录窗参数与调试选项" });
  }
  return items;
});

const currentTabMeta = computed(
  () => TAB_ITEMS.value.find((item) => item.id === activeTab.value) ?? TAB_ITEMS.value[0],
);

watch(
  () => props.show,
  (visible) => {
    if (!visible) {
      confirmCleanManaged.value = false;
      return;
    }
    confirmCleanManaged.value = false;
    if (!devMode && activeTab.value === "dev") {
      activeTab.value = "general";
    }
    void loadProvenance(false);
  },
);

const message = useMessage();
const dialog = useDialog();
const working = ref(false);
const promptRef = ref<InstanceType<typeof PromptDialog> | null>(null);

const s = computed(() => state.settings);

/** 当前设备号来源，直接映射成三档 */
const mode = computed(() =>
  s.value.deviceIdSource === "custom"
    ? "custom"
    : s.value.deviceIdSource === "random"
      ? "random"
      : "fingerprint",
);

const deviceModeDesc = computed(() => {
  if (mode.value === "custom") {
    return "当前使用手动填入的已有设备号；可切回按本机或重新申请。";
  }
  if (mode.value === "random") {
    return "当前为随机申请的独立设备号，相当于新设备身份，切回按本机可恢复本机指纹。";
  }
  return "当前按本机硬件生成并固定复用，重启工具也不会变化。";
});

const versionMetaLine = computed(() => {
  const parts: string[] = [];
  if (s.value.appBuild && s.value.appBuild !== "0") {
    parts.push(`构建 ${s.value.appBuild}`);
  }
  if (s.value.appBuildTime) {
    parts.push(s.value.appBuildTime);
  }
  if (s.value.goVersion) {
    parts.push(s.value.goVersion);
  }
  return parts.join(" · ");
});

function close() {
  emit("update:show", false);
  emit("close");
}

/* ---- 开发者调试：官方登录窗的参数 ---- */
const mpayDll = ref("game");
const mpayGame = ref("a50");
const mpaySkipLogout = ref(false);
const mpayDataPath = ref("");
const savingDebug = ref(false);
const debugSaved = ref(false);

function markDebugDirty() {
  debugSaved.value = false;
}

// 只在「打开设置」时跟后端对齐一次。
// 不能盯着 state.settings 同步：那个对象每秒都被轮询换新，
// 用户刚选完下拉框，下一次轮询就把它弹回去了。
watch(
  () => props.show,
  (v) => {
    if (!v) return;
    const d = state.settings.mpayDebug;
    if (!d) return;
    mpayDll.value = d.dll || "game";
    mpayGame.value = d.game || "a50";
    mpaySkipLogout.value = !!d.skipLogout;
    mpayDataPath.value = d.dataPath || "";
    debugSaved.value = false;
  },
  { immediate: true },
);

async function saveMpayDebug(open: boolean) {
  savingDebug.value = true;
  try {
    const r = await api.saveMpayDebug(
      mpayDll.value,
      mpayGame.value,
      mpaySkipLogout.value,
      mpayDataPath.value.trim(),
    );
    if (r.ok === false) {
      message.error(r.message || "保存失败");
      return;
    }
    debugSaved.value = true;
    message.success("调试参数已保存");
    if (open) {
      const res = await api.mpayLoginStart("");
      if (res.ok === false) message.error(res.message || "打开登录窗失败");
    }
  } finally {
    savingDebug.value = false;
  }
}

/* ---- 界面方案 ---- */
function chooseShell(i: number) {
  if (activeShell.value === i) return;
  activeShell.value = i;
  void api.saveShell(i).then((r) => {
    if (r.ok === false) message.error(r.message || "保存偏好失败");
  });
}

/* ---- 启动 / 多开 ---- */
async function pickPath() {
  const r = await api.pickSkyPath();
  if (r.ok === false) message.error(r.message || "选择失败");
  else if (r.path) message.success("已更新游戏路径");
}

async function pickMirrorDir() {
  const r = await api.pickFolder();
  if (r.ok === false) {
    message.error(r.message || "选择失败");
    return;
  }
  if (!r.path) return;
  const save = await api.saveSettings({ mirrorDir: r.path });
  if (save.ok === false) message.error(save.message || "保存失败");
  else message.success("已更新多开目录");
}

async function toggleAutoSaveScreenshots(v: boolean) {
  const r = await api.saveSettings({ autoSaveScreenshots: v });
  if (r.ok === false) {
    message.error(r.message || "保存失败");
    await refresh();
    return;
  }
  state.settings.autoSaveScreenshots = v;
  message.success(v ? "已开启自动保存游戏截图与录屏" : "已关闭自动保存游戏截图与录屏");
}

const openingScreenshotDir = ref(false);
async function openScreenshotDir() {
  if (openingScreenshotDir.value) return;
  openingScreenshotDir.value = true;
  try {
    const r = await api.openScreenshotDir();
    if (r.ok === false) message.error(r.message || "打开截图目录失败");
    else message.success("已打开截图与录屏保存目录");
  } finally {
    openingScreenshotDir.value = false;
  }
}

async function pickScreenshotDir() {
  const r = await api.pickFolder("选择截图与录屏保存目录");
  if (r.ok === false) {
    message.error(r.message || "选择失败");
    return;
  }
  if (!r.path) return;
  const save = await api.saveSettings({ screenshotDir: r.path });
  if (save.ok === false) {
    message.error(save.message || "保存失败");
    return;
  }
  await refresh();
  message.success("已更新截图与录屏保存目录");
}

async function resetScreenshotDir() {
  const save = await api.saveSettings({ screenshotDir: "" });
  if (save.ok === false) {
    message.error(save.message || "恢复默认失败");
    return;
  }
  await refresh();
  message.success("已恢复默认截图与录屏保存目录");
}

async function toggleLauncher(v: boolean) {
  const r = await api.saveSettings({ closeLauncher: v });
  if (r.ok === false) message.error(r.message || "保存失败");
}

/* ---- 更新与关于 ---- */
const checking = ref(false);
const checkResult = ref<null | { hasUpdate: boolean; error?: string }>(null);
const showUpdateModal = ref(false);
const updateLatest = ref<ReleaseLatest | null>(null);
const updateChangelogs = ref<ReleaseChangelogItem[]>([]);
const currentBuildNum = ref(0);

async function checkUpdate() {
  checking.value = true;
  checkResult.value = null;
  try {
    const r = await api.releaseCheck();
    if (r.ok === false) {
      const err = r.message || "检查失败";
      checkResult.value = { hasUpdate: false, error: err };
      message.error(err);
      return;
    }
    currentBuildNum.value = Number(r.build ?? 0);
    if (r.hasUpdate && r.latest) {
      updateLatest.value = r.latest;
      updateChangelogs.value = r.changelogs ?? [];
      showUpdateModal.value = true;
    } else if ((r.build ?? 0) <= 0) {
      message.success(
        `已是最新版本（当前开发构建 v${state.version}，云端最新 v${r.latest?.version ?? state.version}）`,
      );
    } else {
      message.success(`已是最新版本（v${state.version}，Build ${r.build}）`);
    }
  } finally {
    checking.value = false;
  }
}

const provenanceInfo = ref<ProvenanceInfo | null>(null);
const refreshingProvenance = ref(false);
const savingInstallMode = ref(false);
const migratingToManaged = ref(false);
const confirmCleanManaged = ref(false);
const creatingLauncherShortcut = ref(false);

const launcherShortcutDesc = computed(() => {
  const info = provenanceInfo.value;
  if (!info) return "为启动器本体在桌面创建快捷方式，双击即可打开主界面";
  if (info.launcherShortcutExists && info.launcherShortcutStale) {
    return "桌面快捷方式当前指向与当前运行方式期望目标不一致，点击右侧按钮一键修复";
  }
  if (info.launcherShortcutExists) {
    return "已检测到桌面快捷方式且目标路径有效（固定位置升级后自动保持有效）";
  }
  return "桌面尚未检测到启动器快捷方式，点击右侧按钮一键发送到桌面";
});

const launcherShortcutBtnLabel = computed(() => {
  const info = provenanceInfo.value;
  if (creatingLauncherShortcut.value) {
    return info?.launcherShortcutStale ? "修复中…" : "创建中…";
  }
  if (info?.launcherShortcutExists && info.launcherShortcutStale) {
    return "修复桌面快捷方式";
  }
  return info?.launcherShortcutExists ? "重新发送到桌面" : "发送到桌面";
});

async function sendLauncherShortcutToDesktop() {
  if (creatingLauncherShortcut.value) return;
  creatingLauncherShortcut.value = true;
  const wasStale = Boolean(provenanceInfo.value?.launcherShortcutStale);
  try {
    const r = await api.createLauncherShortcut();
    if (r.ok === false) {
      message.error(r.message || "创建启动器桌面快捷方式失败");
      return;
    }
    await loadProvenance(false);
    message.success(
      wasStale
        ? "已修复桌面快捷方式指向目标"
        : r.path
          ? `已发送到桌面：${r.path}`
          : r.message || "已创建启动器桌面快捷方式",
    );
  } catch (e) {
    message.error(e instanceof Error ? e.message : "创建启动器桌面快捷方式失败");
  } finally {
    creatingLauncherShortcut.value = false;
  }
}

const isManagedMode = computed(() => {
  const info = provenanceInfo.value;
  if (!info) return false;
  return info.installMode === "managed" || (info.installMode !== "portable" && info.isManaged);
});

const showVolatileWarning = computed(() => {
  const info = provenanceInfo.value;
  return Boolean(info && info.inVolatileDir && !info.isManaged);
});

const showMigrateAction = computed(() => {
  const info = provenanceInfo.value;
  if (!info || info.isDevBuild || info.isManaged) return false;
  return isManagedMode.value || Boolean(info.inVolatileDir);
});

const showCleanManagedAction = computed(() => {
  const info = provenanceInfo.value;
  if (!info) return false;
  return info.installMode === "portable" && Boolean(info.managedCopyExists) && !info.isManaged;
});

const installModeDesc = computed(() => {
  const info = provenanceInfo.value;
  if (info?.isDevBuild) {
    return "当前为本地编译版本，默认原地绿色运行（不影响固定位置中的正式版启动器）";
  }
  if (info?.installMode === "portable") {
    return info.isManaged
      ? "当前已切换为绿色原地运行，但本次进程仍在固定目录运行中；将程序放到其他目录打开即可清理旧固定副本"
      : "当前为纯绿色原地运行模式（不复制启动器，应用内更新时原地替换）";
  }
  return info?.isManaged
    ? "当前已运行在固定位置（升级后桌面快捷方式无需重建）"
    : "已设为固定位置运行模式，当前进程仍从外部目录启动，可立即迁移并切换运行";
});

async function setInstallMode(mode: "managed" | "portable") {
  if (savingInstallMode.value || migratingToManaged.value) return;
  const info = provenanceInfo.value;
  if (mode === "managed" && info?.installMode === "managed") return;
  if (mode === "portable" && info?.installMode === "portable") return;
  savingInstallMode.value = true;
  confirmCleanManaged.value = false;
  try {
    const migrateNow = mode === "managed" && !info?.isManaged && !info?.isDevBuild;
    const r = await api.releaseSetInstallMode({
      mode,
      migrateNow,
      updateShortcut: mode === "managed" && Boolean(info?.launcherShortcutExists),
    });
    if (r.ok === false) {
      message.error(r.message || "切换运行模式失败");
      return;
    }
    provenanceInfo.value = r;
    if (mode === "managed") {
      message.success("已切换为固定位置运行模式，新建快捷方式将指向固定路径");
    } else {
      message.success("已切换为当前位置绿色运行模式，已清空冲突记忆");
    }
  } finally {
    savingInstallMode.value = false;
  }
}

async function migrateAndLaunchManaged() {
  if (savingInstallMode.value || migratingToManaged.value) return;
  migratingToManaged.value = true;
  confirmCleanManaged.value = false;
  try {
    const r = await api.releaseSetInstallMode({
      mode: "managed",
      migrateNow: true,
      launchMigrated: true,
      updateShortcut: Boolean(provenanceInfo.value?.launcherShortcutExists),
    });
    if (r.ok === false) {
      message.error(r.message || "迁移到固定位置失败");
      return;
    }
    provenanceInfo.value = r;
    message.success("已复制到固定位置并同步快捷方式，正在切换运行…");
  } finally {
    migratingToManaged.value = false;
  }
}

async function cleanManagedCopy() {
  if (savingInstallMode.value || migratingToManaged.value) return;
  savingInstallMode.value = true;
  try {
    const r = await api.cleanManagedCopy();
    if (r.ok === false) {
      message.error(r.message || "清理旧固定副本失败");
      return;
    }
    provenanceInfo.value = r;
    confirmCleanManaged.value = false;
    message.success("已清理旧固定副本");
  } finally {
    savingInstallMode.value = false;
  }
}

async function setConflictPolicy(patch: {
  olderAction?: "" | "launch_managed";
  newerAction?: "" | "auto_replace";
}) {
  if (savingInstallMode.value) return;
  const info = provenanceInfo.value;
  if (
    patch.olderAction !== undefined &&
    (info?.olderAction ?? "") === patch.olderAction
  ) {
    return;
  }
  if (
    patch.newerAction !== undefined &&
    (info?.newerAction ?? "") === patch.newerAction
  ) {
    return;
  }
  savingInstallMode.value = true;
  try {
    const r = await api.releaseSetInstallMode(patch);
    if (r.ok === false) {
      message.error(r.message || "更新版本冲突策略失败");
      return;
    }
    provenanceInfo.value = r;
    message.success("已更新版本冲突处理策略");
  } finally {
    savingInstallMode.value = false;
  }
}

const PROVENANCE_BADGES: Record<
  ProvenanceResult["status"],
  { type: "success" | "default" | "info" | "warning" | "error"; label: string }
> = {
  verified: { type: "success", label: "官方构建已校验" },
  dev: { type: "default", label: "本地开发构建" },
  disabled: { type: "info", label: "社区自定义构建" },
  unverified: { type: "warning", label: "暂未校验" },
  mismatch: { type: "error", label: "校验未通过（仅提示）" },
};

const provenanceBadge = computed(() => {
  const st = provenanceInfo.value?.provenance?.status;
  if (!st) return null;
  return PROVENANCE_BADGES[st] ?? { type: "default" as const, label: st };
});

async function loadProvenance(refreshFlag: boolean) {
  if (refreshingProvenance.value) return;
  if (refreshFlag) refreshingProvenance.value = true;
  try {
    const r = await api.releaseProvenance(refreshFlag);
    if (r.ok && r.provenance) {
      provenanceInfo.value = r;
      if (refreshFlag) {
        message.success("已完成构建溯源校验");
      }
    } else if (refreshFlag) {
      message.warning(r.message || "暂无法获取构建溯源信息");
    }
  } catch {
    /* 预览或离线模式下静默忽略 */
  } finally {
    refreshingProvenance.value = false;
  }
}

onMounted(() => {
  void loadProvenance(false);
});

function openChannel(url: string) {
  void api.openExternal(url);
}

/** 剪贴板写入（WebView2 里 navigator.clipboard 可用，失败退回 execCommand） */
async function copyText(text: string, okText: string, failText: string) {
  if (!text) return;
  try {
    await navigator.clipboard.writeText(text);
    message.success(okText);
    return;
  } catch {
    /* 退回到下面的兜底 */
  }
  const ta = document.createElement("textarea");
  ta.value = text;
  document.body.appendChild(ta);
  ta.select();
  try {
    document.execCommand("copy");
    message.success(okText);
  } catch {
    message.warning(failText);
  }
  document.body.removeChild(ta);
}

async function copyDeviceId() {
  const id = s.value.deviceId;
  if (!id) {
    message.warning("当前暂无可复制的设备号");
    return;
  }
  await copyText(id, "设备号已复制", "复制失败，请手动复制设备号");
}

/** 交流群 */
const QQ_GROUP = "1053415841";

async function copyGroup() {
  await copyText(QQ_GROUP, "群号已复制：" + QQ_GROUP, "复制失败，请手动记下：" + QQ_GROUP);
}

/** 重新申请：向服务器要一个新设备号，等于换一台设备登录，所以先二次确认 */
function confirmRenew() {
  dialog.warning({
    title: "重新申请设备号",
    content: "会向服务器申请一个新的设备号，等同换一台设备登录，可能触发验证。确定继续？",
    positiveText: "申请",
    negativeText: "取消",
    onPositiveClick: async () => {
      working.value = true;
      try {
        const r = await api.registerDevice("random");
        if (r.ok === false) message.error(r.message || "申请失败");
        else message.success("已换用新设备号");
      } finally {
        working.value = false;
      }
    },
  });
}

/** 切换来源：按本机是复用的；填入已有的会先弹输入框 */
async function changeMode(v: string) {
  if (v === "custom") {
    const input = await promptRef.value?.open(
      "手动指定设备号",
      s.value.deviceId,
      "服务器发过的设备号，可写成 设备号:key。留空取消",
    );
    if (!input) return;
    working.value = true;
    try {
      const r = await api.setCustomDevice(input.trim());
      if (r.ok === false) message.error(r.message || "设置失败");
      else message.success("已使用手动设备号");
    } finally {
      working.value = false;
    }
    return;
  }

  working.value = true;
  try {
    const r = await api.registerDevice("fingerprint");
    if (r.ok === false) message.error(r.message || "切换失败");
    else message.success("已改回按本机");
  } finally {
    working.value = false;
  }
}

function confirmCleanup() {
  dialog.warning({
    title: "清理工具数据",
    content: "会删除账号、启动组、设备标识、缓存与设置，无法撤销。",
    positiveText: "清理",
    negativeText: "取消",
    onPositiveClick: async () => {
      const r = await api.cleanup({ accounts: true, cache: true, logs: true });
      if (r.ok === false) {
        message.error(r.message || "清理失败");
        return;
      }
      await refresh();
      message.success(
        Array.isArray(r.done) && r.done.length > 0
          ? "已清理：" + r.done.join("、")
          : "已清理全部工具数据",
      );
    },
  });
}

const clearingCache = ref(false);
function confirmClearCache() {
  if (clearingCache.value) return;
  dialog.warning({
    title: "清除缓存",
    content:
      "将清理网页登录缓存、容器缓存、日志文件及空闲多开镜像，不会删除已保存的账号、启动组与基本配置。确认继续？",
    positiveText: "清除缓存",
    negativeText: "取消",
    onPositiveClick: async () => {
      if (clearingCache.value) return;
      clearingCache.value = true;
      try {
        const r = await api.cleanup({ accounts: false, cache: true, logs: true });
        if (r.ok === false) {
          message.error(r.message || "清除缓存失败");
          return;
        }
        await refresh();
        if (Array.isArray(r.done) && r.done.length > 0) {
          message.success("已清除：" + r.done.join("、"));
        } else {
          message.success("当前没有需要清理的残留缓存");
        }
      } finally {
        clearingCache.value = false;
      }
    },
  });
}

const openingLogs = ref(false);
async function openLogs() {
  if (openingLogs.value) return;
  openingLogs.value = true;
  try {
    const r = await api.openLogs();
    if (r.ok === false) message.error(r.message || "打开日志失败");
    else message.success("已打开日志目录");
  } finally {
    openingLogs.value = false;
  }
}

const exporting = ref(false);
async function doExport() {
  if (exporting.value) return;
  exporting.value = true;
  try {
    if (props.store?.exportData) {
      await props.store.exportData();
      return;
    }
    const res = await api.exportData();
    if (res.cancelled) return;
    if (res.ok === false) message.error(res.message || "导出失败");
    else if (res.path) message.success("已导出到: " + res.path);
  } finally {
    exporting.value = false;
  }
}

const importing = ref(false);
async function doImport() {
  if (importing.value) return;
  importing.value = true;
  try {
    if (props.store?.importData) {
      await props.store.importData();
      return;
    }
    const res = await api.importData();
    if (res.cancelled) return;
    if (!res.ok) {
      message.error(res.message || "导入失败");
      return;
    }
    await refresh();
    message.success(
      `已导入 ${res.accounts ?? 0} 个账号、${res.groups ?? 0} 个启动组（含设备ID与渠道Cookie）`,
    );
  } finally {
    importing.value = false;
  }
}
</script>

<template>
  <div v-if="props.show" class="mask" @click.self="close">
    <div class="modal" role="dialog" aria-modal="true" aria-label="设置">
      <!-- 顶栏 -->
      <header class="mhead">
        <div class="mhead-title">
          <b>设置</b>
          <span class="mhead-sub">{{ currentTabMeta.subtitle }}</span>
        </div>
        <button type="button" class="mclose" title="关闭" @click="close">
          <X :size="16" />
        </button>
      </header>

      <!-- 双栏主体 -->
      <div class="body">
        <!-- 左侧导航栏 -->
        <nav class="nav-rail" aria-label="设置分类">
          <button
            v-for="item in TAB_ITEMS"
            :key="item.id"
            type="button"
            class="nav-item"
            :class="{ active: activeTab === item.id }"
            @click="activeTab = item.id"
          >
            <SlidersHorizontal v-if="item.id === 'general'" :size="15" class="nav-ico" />
            <HardDrive v-else-if="item.id === 'data'" :size="15" class="nav-ico" />
            <Info v-else-if="item.id === 'about'" :size="15" class="nav-ico" />
            <Terminal v-else :size="15" class="nav-ico" />
            <span>{{ item.label }}</span>
          </button>
        </nav>

        <!-- 右侧内容区 -->
        <main class="content-pane">
          <!-- Tab 1: 外观与启动 -->
          <template v-if="activeTab === 'general'">
            <section class="card-group">
              <h3 class="card-title">界面风格</h3>
              <div class="shell-grid">
                <button
                  v-for="(sh, i) in SHELLS"
                  :key="sh.name"
                  type="button"
                  class="shell-card"
                  :class="{ on: i === activeShell }"
                  @click="chooseShell(i)"
                >
                  <span class="sdot" :style="{ background: sh.acc }" />
                  <span class="stxt">
                    <b>{{ sh.name }}</b>
                    <i>{{ sh.desc }}</i>
                  </span>
                  <span v-if="i === activeShell" class="scheck">
                    <Check :size="13" />
                  </span>
                </button>
              </div>
            </section>

            <section class="card-group">
              <h3 class="card-title">游戏与多开</h3>
              <div class="card">
                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">游戏路径</div>
                    <div class="srow-desc">
                      <span class="mono-pill ellipsis" :title="s.skyExe || '未设置'">
                        {{ s.skyExe || "未设置" }}
                      </span>
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <button type="button" class="ctrl-btn" @click="pickPath">
                      <FolderOpen :size="13" />
                      <span>修改</span>
                    </button>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">启动前关闭发烧平台</div>
                    <div class="srow-desc">避免官方启动器抢占窗口焦点</div>
                  </div>
                  <div class="srow-ctrl">
                    <input
                      type="checkbox"
                      class="switch"
                      :checked="s.closeLauncher"
                      @change="toggleLauncher(($event.target as HTMLInputElement).checked)"
                    />
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">
                      <span>多开镜像目录</span>
                      <span
                        class="tip-dot"
                        title="多开时第 2 个客户端从这里启动（硬链接，不额外占空间），退出后自动删除；必须和游戏同一个磁盘，且只能选空文件夹。多开启动前会强制窗口模式，并按账号设置预写画质/帧率。"
                      >
                        ?
                      </span>
                    </div>
                    <div class="srow-desc">
                      <span
                        class="mono-pill ellipsis"
                        :title="s.mirrorDir || s.mirrorDefault || '未设置'"
                      >
                        {{ s.mirrorDir || s.mirrorDefault || "未设置" }}
                      </span>
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <button type="button" class="ctrl-btn" @click="pickMirrorDir">
                      <FolderOpen :size="13" />
                      <span>修改</span>
                    </button>
                  </div>
                </div>

                <div v-if="!s.mirrorSameVolume" class="warn-banner">
                  <AlertTriangle :size="15" class="warn-ico" />
                  <span>
                    当前不在同一磁盘：会复制一份约 {{ s.mirrorSizeText }}，占用真实空间。
                  </span>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">
                      <span>自动保存游戏截图与录屏</span>
                      <span
                        class="tip-dot"
                        title="多开时游戏拍照与录屏会落在临时镜像目录，退出清理后可能丢失。开启后，多开镜像启动时自动直连至账号专属文件夹，单开退出时自动增量复制新拍照片与录屏，默认存放在 用户图片\sky\&lt;账号名&gt;。"
                      >
                        ?
                      </span>
                    </div>
                    <div class="srow-desc">按进程绑定账号自动归档到对应账号文件夹</div>
                  </div>
                  <div class="srow-ctrl">
                    <input
                      type="checkbox"
                      class="switch"
                      :checked="s.autoSaveScreenshots"
                      @change="toggleAutoSaveScreenshots(($event.target as HTMLInputElement).checked)"
                    />
                  </div>
                </div>

                <div class="srow" :class="{ 'srow-muted': !s.autoSaveScreenshots }">
                  <div class="srow-meta">
                    <div class="srow-title">截图保存目录</div>
                    <div class="srow-desc">
                      <span
                        class="mono-pill ellipsis"
                        :title="s.screenshotDir || s.screenshotDefault || '未设置'"
                      >
                        {{ s.screenshotDir || s.screenshotDefault || "未设置" }}
                      </span>
                    </div>
                    <div v-if="!s.autoSaveScreenshots" class="srow-desc">
                      当前已关闭自动保存，可提前配置归档目录
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      class="ctrl-btn"
                      :disabled="openingScreenshotDir"
                      @click="openScreenshotDir"
                    >
                      <FolderOpen :size="13" />
                      <span>{{ openingScreenshotDir ? "打开中…" : "打开" }}</span>
                    </button>
                    <button type="button" class="ctrl-btn" @click="pickScreenshotDir">
                      <span>修改</span>
                    </button>
                    <button
                      v-if="s.screenshotCustom"
                      type="button"
                      class="ctrl-btn"
                      @click="resetScreenshotDir"
                    >
                      <span>恢复默认</span>
                    </button>
                  </div>
                </div>
              </div>
            </section>

            <section class="card-group">
              <h3 class="card-title">启动器运行方式</h3>
              <div class="card">
                <div class="srow srow-wrap">
                  <div class="srow-meta">
                    <div class="srow-title">
                      <span>启动器运行位置</span>
                      <span
                        class="tip-dot"
                        title="固定位置运行（推荐）：将启动器程序复制到固定目录运行（不影响账号与配置数据），后续应用内更新后桌面快捷方式永不失效。当前位置绿色运行：不复制启动器，直接从当前位置启动，应用内更新时原地替换当前程序。本地自编译版本始终默认原地绿色运行。"
                      >
                        ?
                      </span>
                    </div>
                    <div class="srow-desc">{{ installModeDesc }}</div>
                    <div v-if="provenanceInfo?.currentExe" class="srow-desc">
                      <span class="mono-pill ellipsis" :title="provenanceInfo.currentExe">
                        {{ provenanceInfo.currentExe }}
                      </span>
                    </div>
                    <div
                      v-if="provenanceInfo?.managedCopyExists && !provenanceInfo?.isManaged && provenanceInfo?.managedPath"
                      class="srow-desc"
                    >
                      <span>固定位置副本：</span>
                      <span class="mono-pill ellipsis" :title="provenanceInfo.managedPath">
                        {{ provenanceInfo.managedPath }}
                      </span>
                    </div>
                  </div>
                  <div class="srow-ctrl srow-ctrl-wrap">
                    <div class="segs">
                      <button
                        type="button"
                        :class="{ on: isManagedMode }"
                        :disabled="savingInstallMode || migratingToManaged"
                        @click="setInstallMode('managed')"
                      >
                        固定位置运行
                      </button>
                      <button
                        type="button"
                        :class="{ on: provenanceInfo?.installMode === 'portable' }"
                        :disabled="savingInstallMode || migratingToManaged"
                        @click="setInstallMode('portable')"
                      >
                        当前位置绿色运行
                      </button>
                    </div>
                    <button
                      v-if="showMigrateAction"
                      type="button"
                      class="primary-btn sm"
                      :disabled="savingInstallMode || migratingToManaged"
                      @click="migrateAndLaunchManaged"
                    >
                      <ArrowRightLeft :size="13" />
                      <span>{{ migratingToManaged ? "迁移切换中…" : "迁移并立即切换运行" }}</span>
                    </button>
                    <template v-if="showCleanManagedAction">
                      <template v-if="confirmCleanManaged">
                        <button
                          type="button"
                          class="ctrl-btn"
                          :disabled="savingInstallMode"
                          @click="confirmCleanManaged = false"
                        >
                          取消
                        </button>
                        <button
                          type="button"
                          class="ctrl-btn danger"
                          :disabled="savingInstallMode"
                          @click="cleanManagedCopy"
                        >
                          确认清理
                        </button>
                      </template>
                      <button
                        v-else
                        type="button"
                        class="ctrl-btn danger"
                        :disabled="savingInstallMode"
                        @click="confirmCleanManaged = true"
                      >
                        <Trash2 :size="13" />
                        <span>清理旧固定副本</span>
                      </button>
                    </template>
                  </div>
                </div>

                <div v-if="showVolatileWarning" class="warn-banner">
                  <AlertTriangle :size="15" class="warn-ico" />
                  <span>
                    当前正从易被清理的临时/下载目录运行（桌面快捷方式或程序文件可能随时丢失），建议点击上方「迁移并立即切换运行」迁至固定位置
                    <template v-if="provenanceInfo?.launcherShortcutExists">（将同步更新桌面快捷方式）</template>。
                  </span>
                </div>

                <div v-if="confirmCleanManaged" class="warn-banner">
                  <AlertTriangle :size="15" class="warn-ico" />
                  <span>
                    将删除固定位置中的旧版副本（{{ provenanceInfo?.managedPath }}），不会影响账号、启动组与配置数据。请点击右侧「确认清理」继续。
                  </span>
                </div>

                <div class="srow srow-wrap">
                  <div class="srow-meta">
                    <div class="srow-title">
                      <span>启动器桌面快捷方式</span>
                      <span
                        v-if="provenanceInfo?.launcherShortcutExists"
                        :class="provenanceInfo.launcherShortcutStale ? 'stale-badge' : 'mode-badge'"
                      >
                        {{ provenanceInfo.launcherShortcutStale ? "目标已失效" : "已创建" }}
                      </span>
                    </div>
                    <div class="srow-desc">{{ launcherShortcutDesc }}</div>
                    <div v-if="provenanceInfo?.launcherShortcutPath" class="srow-desc">
                      <span>快捷方式：</span>
                      <span class="mono-pill ellipsis" :title="provenanceInfo.launcherShortcutPath">
                        {{ provenanceInfo.launcherShortcutPath }}
                      </span>
                    </div>
                    <div
                      v-if="provenanceInfo?.launcherShortcutExists && provenanceInfo?.launcherShortcutStale"
                      class="srow-desc shortcut-diff"
                    >
                      <div>
                        <span>当前指向：</span>
                        <span
                          class="mono-pill ellipsis"
                          :title="provenanceInfo.launcherShortcutTarget || '未知或已损坏'"
                        >
                          {{ provenanceInfo.launcherShortcutTarget || "未知或已损坏" }}
                        </span>
                      </div>
                      <div>
                        <span>期望路径：</span>
                        <span
                          class="mono-pill ellipsis"
                          :title="provenanceInfo.expectedShortcutTarget || provenanceInfo.currentExe || '—'"
                        >
                          {{ provenanceInfo.expectedShortcutTarget || provenanceInfo.currentExe || "—" }}
                        </span>
                      </div>
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      :class="provenanceInfo?.launcherShortcutStale ? 'primary-btn sm' : 'ctrl-btn'"
                      :disabled="creatingLauncherShortcut"
                      @click="sendLauncherShortcutToDesktop"
                    >
                      <ExternalLink :size="13" />
                      <span>{{ launcherShortcutBtnLabel }}</span>
                    </button>
                  </div>
                </div>

                <div v-if="provenanceInfo?.installMode !== 'portable'" class="srow srow-wrap">
                  <div class="srow-meta">
                    <div class="srow-title">手动打开新版启动器时</div>
                    <div class="srow-desc">
                      手动下载新版启动器并双击打开时，是否自动替换已安装的启动器（未通过官方正版校验时始终弹窗提示）
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <div class="segs">
                      <button
                        type="button"
                        :class="{ on: !provenanceInfo?.newerAction }"
                        :disabled="savingInstallMode"
                        @click="setConflictPolicy({ newerAction: '' })"
                      >
                        每次询问
                      </button>
                      <button
                        type="button"
                        :class="{ on: provenanceInfo?.newerAction === 'auto_replace' }"
                        :disabled="savingInstallMode"
                        @click="setConflictPolicy({ newerAction: 'auto_replace' })"
                      >
                        自动替换（仅正版）
                      </button>
                    </div>
                  </div>
                </div>

                <div v-if="provenanceInfo?.installMode !== 'portable'" class="srow srow-wrap">
                  <div class="srow-meta">
                    <div class="srow-title">手动打开旧版启动器时</div>
                    <div class="srow-desc">
                      误点桌面或下载目录中的旧版启动器时，是否直接拉起已安装的最新版本
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <div class="segs">
                      <button
                        type="button"
                        :class="{ on: !provenanceInfo?.olderAction }"
                        :disabled="savingInstallMode"
                        @click="setConflictPolicy({ olderAction: '' })"
                      >
                        每次询问
                      </button>
                      <button
                        type="button"
                        :class="{ on: provenanceInfo?.olderAction === 'launch_managed' }"
                        :disabled="savingInstallMode"
                        @click="setConflictPolicy({ olderAction: 'launch_managed' })"
                      >
                        直接启动新版
                      </button>
                    </div>
                  </div>
                </div>
              </div>
            </section>
          </template>

          <!-- Tab 2: 设备与数据 -->
          <template v-else-if="activeTab === 'data'">
            <section class="card-group">
              <h3 class="card-title">登录设备</h3>
              <div class="card">
                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">
                      <span>设备号</span>
                      <span
                        class="tip-dot"
                        title="这台机器在网易 / 华为侧登记的身份指纹：同一个设备号登录不会被当成新设备。重置或更换后，账号可能需要重新验证。清理数据会一并清掉它。"
                      >
                        ?
                      </span>
                    </div>
                    <div class="srow-desc">
                      <span class="mono-pill ellipsis" :title="s.deviceId">
                        {{ s.deviceId || "未生成" }}
                      </span>
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <button type="button" class="ctrl-btn" @click="copyDeviceId">
                      <Copy :size="13" />
                      <span>复制</span>
                    </button>
                  </div>
                </div>

                <div class="srow srow-wrap">
                  <div class="srow-meta">
                    <div class="srow-title">
                      <span>设备号来源</span>
                      <span
                        class="tip-dot"
                        title="按本机：申请一次后一直复用，重启也不变。填入已有：只能用服务器发过的设备号（比如从备份或旧机器复制），随手编的会被服务器拒绝。重新申请：向服务器要一个新号，等于换一台设备登录。"
                      >
                        ?
                      </span>
                      <span v-if="mode === 'random'" class="mode-badge">当前为随机设备号</span>
                    </div>
                    <div class="srow-desc">{{ deviceModeDesc }}</div>
                  </div>
                  <div class="srow-ctrl">
                    <div class="segs">
                      <button
                        type="button"
                        :class="{ on: mode === 'fingerprint' }"
                        :disabled="working"
                        @click="changeMode('fingerprint')"
                      >
                        按本机
                      </button>
                      <button
                        type="button"
                        :class="{ on: mode === 'custom' }"
                        :disabled="working"
                        @click="changeMode('custom')"
                      >
                        填入已有
                      </button>
                    </div>
                    <button
                      type="button"
                      class="ctrl-btn"
                      :disabled="working"
                      @click="confirmRenew"
                    >
                      <RefreshCw :size="13" :class="{ spin: working }" />
                      <span>重新申请</span>
                    </button>
                  </div>
                </div>
              </div>
            </section>

            <section class="card-group">
              <h3 class="card-title">数据与备份</h3>
              <div class="card">
                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">数据目录</div>
                    <div class="srow-desc">
                      <span class="mono-pill ellipsis" :title="s.dataDir">
                        {{ s.dataDir }}
                      </span>
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      class="ctrl-btn"
                      :disabled="openingLogs"
                      @click="openLogs"
                    >
                      <FolderOpen :size="13" />
                      <span>{{ openingLogs ? "打开中…" : "打开日志" }}</span>
                    </button>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">导出备份</div>
                    <div class="srow-desc">加密打包账号、配置与启动组</div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      class="ctrl-btn"
                      :disabled="exporting"
                      @click="doExport"
                    >
                      <Download :size="13" />
                      <span>{{ exporting ? "导出中…" : "导出" }}</span>
                    </button>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">导入备份</div>
                    <div class="srow-desc">从备份文件恢复，自动忽略旧设备绑定</div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      class="ctrl-btn"
                      :disabled="importing"
                      @click="doImport"
                    >
                      <Upload :size="13" />
                      <span>{{ importing ? "导入中…" : "导入" }}</span>
                    </button>
                  </div>
                </div>
              </div>
            </section>

            <section class="card-group">
              <h3 class="card-title">清理与重置</h3>
              <div class="card card-danger">
                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">清除缓存</div>
                    <div class="srow-desc">清除登录窗与内嵌浏览器缓存，保留账号与配置</div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      class="ctrl-btn warn"
                      :disabled="clearingCache"
                      @click="confirmClearCache"
                    >
                      <span>{{ clearingCache ? "清理中…" : "清除缓存" }}</span>
                    </button>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">清理全部数据</div>
                    <div class="srow-desc">删除所有账号、启动组、设备指纹与缓存，不可恢复</div>
                  </div>
                  <div class="srow-ctrl">
                    <button type="button" class="ctrl-btn danger" @click="confirmCleanup">
                      <Trash2 :size="13" />
                      <span>清理全部数据</span>
                    </button>
                  </div>
                </div>
              </div>
            </section>
          </template>

          <!-- Tab 3: 更新与关于 -->
          <template v-else-if="activeTab === 'about'">
            <div class="hero-card">
              <div class="hero-info">
                <div class="hero-title-row">
                  <b>光遇账号登录器</b>
                  <span class="ver-pill mono">v{{ state.version }}</span>
                </div>
                <div class="hero-meta mono">
                  {{ versionMetaLine || "当前版本信息" }}
                </div>
              </div>
              <button
                type="button"
                class="primary-btn"
                :disabled="checking"
                @click="checkUpdate"
              >
                <RefreshCw :size="14" :class="{ spin: checking }" />
                <span>{{ checking ? "检查中…" : "检查更新" }}</span>
              </button>
            </div>

            <section class="card-group">
              <h3 class="card-title">正版与构建溯源</h3>
              <div class="card">
                <div class="srow prov-row">
                  <div class="srow-meta">
                    <div class="prov-top">
                      <ShieldCheck :size="15" class="prov-ico" />
                      <template v-if="provenanceInfo?.provenance && provenanceBadge">
                        <n-tag :type="provenanceBadge.type" size="small" :bordered="false">
                          {{ provenanceBadge.label }}
                        </n-tag>
                        <span class="prov-summary">{{ provenanceInfo.provenance.summary }}</span>
                      </template>
                      <span v-else class="srow-desc">暂未获取构建溯源信息</span>
                    </div>
                    <div v-if="provenanceInfo?.provenance" class="prov-meta">
                      <span v-if="provenanceInfo.provenance.commit_sha" class="mono-pill">
                        {{ provenanceInfo.provenance.commit_sha.slice(0, 7) }}
                      </span>
                      <button
                        v-if="provenanceInfo.provenance.run_url"
                        type="button"
                        class="prov-link"
                        @click="openChannel(provenanceInfo.provenance.run_url)"
                      >
                        <span>查看构建溯源</span>
                        <ExternalLink :size="11" />
                      </button>
                      <span class="prov-managed">
                        {{
                          provenanceInfo.isManaged
                            ? "启动器运行于固定安装位置，升级后桌面快捷方式无需重建"
                            : provenanceInfo.installMode === "portable"
                              ? "当前为纯绿色原地运行模式（应用内更新将原地替换当前启动器）"
                              : "当前从外部路径运行"
                        }}
                      </span>
                    </div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      class="ctrl-btn"
                      :disabled="refreshingProvenance"
                      @click="loadProvenance(true)"
                    >
                      <RefreshCw :size="13" :class="{ spin: refreshingProvenance }" />
                      <span>{{ refreshingProvenance ? "校验中…" : "重新校验" }}</span>
                    </button>
                  </div>
                </div>
              </div>
            </section>

            <section class="card-group">
              <h3 class="card-title">项目与社区</h3>
              <div class="card">
                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">开源仓库</div>
                    <div class="srow-desc mono">github.com/mmlhl/skylogin</div>
                  </div>
                  <div class="srow-ctrl">
                    <button
                      type="button"
                      class="ctrl-btn"
                      @click="openChannel('https://github.com/mmlhl/skylogin')"
                    >
                      <span>GitHub 仓库</span>
                      <ExternalLink :size="12" />
                    </button>
                    <button
                      type="button"
                      class="ctrl-btn"
                      @click="openChannel(state.settings.release.github)"
                    >
                      <span>发布页</span>
                      <ExternalLink :size="12" />
                    </button>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">用户协议与免责声明</div>
                    <div class="srow-desc">查看软件使用条款与开源声明</div>
                  </div>
                  <div class="srow-ctrl">
                    <button type="button" class="ctrl-btn" @click="showAgreement = true">
                      查看协议
                    </button>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">交流群</div>
                    <div class="srow-desc mono">QQ 群 {{ QQ_GROUP }}</div>
                  </div>
                  <div class="srow-ctrl">
                    <button type="button" class="ctrl-btn" @click="copyGroup">
                      <Copy :size="13" />
                      <span>复制群号</span>
                    </button>
                  </div>
                </div>
              </div>
            </section>
          </template>

          <!-- Tab 4: 开发者调试（仅 ?dev=1 显示） -->
          <template v-else-if="activeTab === 'dev' && devMode">
            <section class="card-group">
              <h3 class="card-title">官方登录窗调试参数</h3>
              <div class="card">
                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">mpay.dll</div>
                    <div class="srow-desc">选择登录组件加载的 DLL 来源</div>
                  </div>
                  <div class="srow-ctrl">
                    <select v-model="mpayDll" class="ctrl-sel" @change="markDebugDirty">
                      <option value="game">游戏目录（4.20）</option>
                      <option value="platform">平台目录（4.21）</option>
                    </select>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">game id</div>
                    <div class="srow-desc">指定扫码/登录标识</div>
                  </div>
                  <div class="srow-ctrl">
                    <select v-model="mpayGame" class="ctrl-sel" @change="markDebugDirty">
                      <option value="a50">a50 · 平台码（只认网易大神）</option>
                      <option value="ma75">ma75 · 游戏码（光遇手游可扫）</option>
                    </select>
                  </div>
                </div>

                <div class="srow">
                  <div class="srow-meta">
                    <div class="srow-title">跳过清理登录态</div>
                    <div class="srow-desc">打开窗口前不清旧登录态（直接静默登录上次那个号）</div>
                  </div>
                  <div class="srow-ctrl">
                    <input
                      v-model="mpaySkipLogout"
                      type="checkbox"
                      class="switch"
                      @change="markDebugDirty"
                    />
                  </div>
                </div>

                <div class="srow srow-wrap">
                  <div class="srow-meta">
                    <div class="srow-title">数据目录</div>
                    <div class="srow-desc">留空 = 用默认（%APPDATA%\Netease\Mpay）</div>
                  </div>
                  <div class="srow-ctrl ctrl-grow">
                    <input
                      v-model="mpayDataPath"
                      class="ctrl-inp"
                      placeholder="留空 = 用默认（%APPDATA%\Netease\Mpay）"
                      @input="markDebugDirty"
                    />
                  </div>
                </div>

                <div class="dev-actions">
                  <button
                    type="button"
                    class="ctrl-btn"
                    :disabled="savingDebug"
                    @click="saveMpayDebug(false)"
                  >
                    保存
                  </button>
                  <button
                    type="button"
                    class="primary-btn sm"
                    :disabled="savingDebug"
                    @click="saveMpayDebug(true)"
                  >
                    保存并打开官方登录窗
                  </button>
                  <span v-if="debugSaved" class="saved-badge">
                    <Check :size="13" />
                    <span>已保存</span>
                  </span>
                </div>
              </div>
            </section>
          </template>
        </main>
      </div>

      <PromptDialog ref="promptRef" />
      <UserAgreementModal :show="showAgreement" @close="showAgreement = false" />
      <UpdateModal
        v-model:show="showUpdateModal"
        :latest="updateLatest"
        :changelogs="updateChangelogs"
        :current-version="state.version"
        :current-build="currentBuildNum"
        :github-url="state.settings.release.github"
        :show-dismiss="false"
      />
    </div>
  </div>
</template>

<style scoped>
.mask {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: grid;
  place-items: center;
  padding: 16px;
  background: rgba(8, 9, 12, 0.68);
  backdrop-filter: blur(8px);
}

.modal {
  --acc: #d8b47c;
  --acc-text: #e6c88f;
  --on: #17110a;
  --tx: #f0eee8;
  --dim: #9aa0ac;
  --faint: #6f7785;
  --line: rgba(255, 255, 255, 0.08);
  --line2: rgba(255, 255, 255, 0.14);
  width: 720px;
  max-width: calc(100vw - 32px);
  height: min(610px, calc(100vh - 48px));
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border: 1px solid rgba(255, 255, 255, 0.09);
  border-radius: 16px;
  background: #141418;
  color: var(--tx);
  box-shadow: 0 24px 64px rgba(0, 0, 0, 0.55);
}

/* 顶栏 */
.mhead {
  height: 52px;
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 16px 0 22px;
  border-bottom: 1px solid var(--line);
}

.mhead-title {
  display: flex;
  align-items: baseline;
  gap: 10px;
  min-width: 0;
}

.mhead-title b {
  font-size: 15.5px;
  font-weight: 600;
  letter-spacing: 0.01em;
}

.mhead-sub {
  font-size: 12px;
  color: var(--faint);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.mclose {
  display: grid;
  place-items: center;
  width: 30px;
  height: 30px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--dim);
  cursor: pointer;
  transition: background-color 0.15s ease-out, color 0.15s ease-out;
}

.mclose:hover {
  background: rgba(255, 255, 255, 0.08);
  color: var(--tx);
}

/* 双栏布局 */
.body {
  flex: 1;
  min-height: 0;
  display: flex;
}

.nav-rail {
  width: 164px;
  flex-shrink: 0;
  padding: 14px 10px;
  border-right: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.015);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.nav-item {
  position: relative;
  display: flex;
  align-items: center;
  gap: 9px;
  height: 36px;
  padding: 0 12px;
  border: 1px solid transparent;
  border-radius: 9px;
  background: transparent;
  color: var(--dim);
  font-family: inherit;
  font-size: 13px;
  font-weight: 500;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color 0.15s ease-out,
    color 0.15s ease-out,
    border-color 0.15s ease-out;
}

.nav-item:hover {
  background: rgba(255, 255, 255, 0.045);
  color: var(--tx);
}

.nav-item.active {
  background: rgba(216, 180, 124, 0.14);
  border-color: rgba(216, 180, 124, 0.22);
  color: var(--acc-text);
}

.nav-item.active::before {
  content: "";
  position: absolute;
  left: 3px;
  top: 8px;
  bottom: 8px;
  width: 3px;
  border-radius: 99px;
  background: var(--acc);
}

.nav-ico {
  flex: none;
  opacity: 0.9;
}

.content-pane {
  flex: 1;
  min-width: 0;
  overflow-y: auto;
  padding: 18px 22px 24px;
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.content-pane::-webkit-scrollbar {
  width: 6px;
}

.content-pane::-webkit-scrollbar-track {
  background: transparent;
}

.content-pane::-webkit-scrollbar-thumb {
  border-radius: 99px;
  background: rgba(255, 255, 255, 0.12);
}

.content-pane::-webkit-scrollbar-thumb:hover {
  background: rgba(255, 255, 255, 0.22);
}

/* 卡片分组 */
.card-group {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.card-title {
  margin: 0;
  padding-left: 2px;
  font-size: 12px;
  font-weight: 500;
  letter-spacing: 0.04em;
  color: var(--faint);
}

.card {
  border-radius: 12px;
  background: rgba(255, 255, 255, 0.028);
  border: 1px solid var(--line);
  overflow: hidden;
}

.card.card-danger {
  border-color: rgba(224, 141, 124, 0.22);
}

/* 通用设置行 */
.srow {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 13px 16px;
}

.srow + .srow,
.warn-banner + .srow {
  border-top: 1px solid var(--line);
}

.srow-muted .srow-meta {
  opacity: 0.72;
}

.srow-wrap {
  flex-wrap: wrap;
}

.srow-meta {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.srow-title {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 13.5px;
  font-weight: 500;
  color: var(--tx);
  line-height: 1.35;
}

.srow-desc {
  font-size: 12px;
  color: var(--dim);
  line-height: 1.5;
  word-break: break-word;
}

.srow-ctrl {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 8px;
}

.srow-ctrl-wrap {
  flex-wrap: wrap;
  justify-content: flex-end;
}

.shortcut-diff {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin-top: 2px;
}

.ctrl-grow {
  flex: 1 1 240px;
}

.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
}

.mono-pill {
  display: inline-block;
  max-width: 100%;
  padding: 2px 7px;
  border-radius: 6px;
  background: rgba(255, 255, 255, 0.045);
  border: 1px solid rgba(255, 255, 255, 0.06);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 11.5px;
  color: #c7ccd6;
  vertical-align: middle;
}

.ellipsis {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* 问号提示角标 */
.tip-dot {
  display: inline-grid;
  place-items: center;
  width: 15px;
  height: 15px;
  border: 1px solid var(--line2);
  border-radius: 50%;
  font-size: 10px;
  font-weight: 600;
  color: var(--dim);
  cursor: help;
  transition: border-color 0.15s ease-out, color 0.15s ease-out;
}

.tip-dot:hover {
  border-color: var(--acc);
  color: var(--acc-text);
}

.mode-badge {
  padding: 1px 7px;
  border-radius: 99px;
  background: rgba(216, 180, 124, 0.15);
  border: 1px solid rgba(216, 180, 124, 0.3);
  font-size: 11px;
  font-weight: 500;
  color: var(--acc-text);
}

.stale-badge {
  padding: 1px 7px;
  border-radius: 99px;
  background: rgba(245, 158, 11, 0.16);
  border: 1px solid rgba(245, 158, 11, 0.42);
  font-size: 11px;
  font-weight: 500;
  color: #fbbf24;
}

/* 跨磁盘警告条 */
.warn-banner {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 9px 16px;
  border-top: 1px solid rgba(232, 180, 92, 0.18);
  background: rgba(232, 180, 92, 0.09);
  color: #f0c272;
  font-size: 12px;
  line-height: 1.5;
}

.warn-ico {
  flex: none;
}

/* 界面风格 2x2 卡片 */
.shell-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.shell-card {
  position: relative;
  display: flex;
  align-items: center;
  gap: 11px;
  padding: 12px 14px;
  border: 1px solid var(--line);
  border-radius: 12px;
  background: rgba(255, 255, 255, 0.028);
  color: inherit;
  font-family: inherit;
  text-align: left;
  cursor: pointer;
  transition:
    transform 0.15s ease-out,
    border-color 0.15s ease-out,
    background-color 0.15s ease-out;
}

.shell-card:hover {
  transform: translateY(-1px);
  background: rgba(255, 255, 255, 0.055);
  border-color: var(--line2);
}

.shell-card.on {
  border-color: rgba(216, 180, 124, 0.55);
  background: rgba(216, 180, 124, 0.09);
}

.sdot {
  flex: none;
  width: 11px;
  height: 11px;
  border-radius: 50%;
  box-shadow: 0 0 0 3px rgba(255, 255, 255, 0.06);
}

.stxt {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.stxt b {
  font-size: 13px;
  font-weight: 600;
  color: var(--tx);
}

.stxt i {
  font-style: normal;
  font-size: 11.5px;
  color: var(--dim);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.scheck {
  position: absolute;
  top: 8px;
  right: 8px;
  display: grid;
  place-items: center;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  background: rgba(216, 180, 124, 0.2);
  color: var(--acc-text);
}

/* 按钮体系 */
.ctrl-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 30px;
  padding: 0 11px;
  border: 1px solid var(--line2);
  border-radius: 8px;
  background: rgba(255, 255, 255, 0.035);
  color: var(--tx);
  font-family: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color 0.15s ease-out,
    border-color 0.15s ease-out,
    color 0.15s ease-out;
}

.ctrl-btn:hover:not(:disabled) {
  background: rgba(255, 255, 255, 0.08);
  border-color: rgba(255, 255, 255, 0.22);
}

.ctrl-btn:disabled {
  opacity: 0.45;
  cursor: default;
}

.ctrl-btn.warn {
  border-color: rgba(232, 180, 92, 0.3);
  background: rgba(232, 180, 92, 0.08);
  color: #f0c272;
}

.ctrl-btn.warn:hover:not(:disabled) {
  background: rgba(232, 180, 92, 0.16);
  border-color: rgba(232, 180, 92, 0.48);
}

.ctrl-btn.danger {
  border-color: rgba(224, 141, 124, 0.34);
  background: rgba(224, 141, 124, 0.1);
  color: #f09e8f;
}

.ctrl-btn.danger:hover:not(:disabled) {
  background: rgba(224, 141, 124, 0.2);
  border-color: rgba(224, 141, 124, 0.55);
}

.primary-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 34px;
  padding: 0 15px;
  border: 0;
  border-radius: 9px;
  background: linear-gradient(135deg, #e5c38b 0%, #c99f62 100%);
  color: var(--on);
  font-family: inherit;
  font-size: 12.5px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
  transition: filter 0.15s ease-out, transform 0.15s ease-out;
}

.primary-btn.sm {
  height: 30px;
  padding: 0 12px;
  border-radius: 8px;
  font-size: 12px;
}

.primary-btn:hover:not(:disabled) {
  filter: brightness(1.06);
}

.primary-btn:disabled {
  opacity: 0.5;
  cursor: default;
}

/* 开关（原生 checkbox 画成 pill） */
.switch {
  appearance: none;
  flex: none;
  width: 36px;
  height: 20px;
  margin: 0;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.14);
  position: relative;
  cursor: pointer;
  transition: background-color 0.16s ease-out;
}

.switch::before {
  content: "";
  position: absolute;
  top: 2px;
  left: 2px;
  width: 16px;
  height: 16px;
  border-radius: 50%;
  background: #f0eee8;
  transition: transform 0.16s ease-out, background-color 0.16s ease-out;
}

.switch:checked {
  background: var(--acc);
}

.switch:checked::before {
  transform: translateX(16px);
  background: var(--on);
}

/* 分段按钮 */
.segs {
  display: inline-flex;
  padding: 2px;
  border-radius: 9px;
  border: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.02);
  gap: 2px;
}

.segs button {
  height: 26px;
  padding: 0 10px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--dim);
  font-family: inherit;
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color 0.15s ease-out, color 0.15s ease-out;
}

.segs button:hover:not(:disabled) {
  color: var(--tx);
}

.segs button.on {
  background: rgba(216, 180, 124, 0.18);
  color: var(--acc-text);
  font-weight: 500;
}

.segs button:disabled {
  opacity: 0.5;
  cursor: default;
}

/* 关于页版本 Hero 卡片 */
.hero-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 16px 18px;
  border-radius: 13px;
  border: 1px solid rgba(216, 180, 124, 0.24);
  background: linear-gradient(
    135deg,
    rgba(216, 180, 124, 0.12) 0%,
    rgba(255, 255, 255, 0.028) 65%
  );
}

.hero-info {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.hero-title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.hero-title-row b {
  font-size: 15px;
  font-weight: 600;
  color: var(--tx);
}

.ver-pill {
  padding: 2px 8px;
  border-radius: 99px;
  background: rgba(216, 180, 124, 0.18);
  border: 1px solid rgba(216, 180, 124, 0.3);
  font-size: 11.5px;
  font-weight: 600;
  color: var(--acc-text);
}

.hero-meta {
  font-size: 11.5px;
  color: var(--dim);
  line-height: 1.45;
  word-break: break-word;
}

/* 溯源状态 */
.prov-row {
  align-items: flex-start;
}

.prov-top {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 7px;
}

.prov-ico {
  flex: none;
  color: var(--acc-text);
}

.prov-summary {
  font-size: 12.5px;
  color: var(--tx);
}

.prov-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 4px;
  font-size: 11.5px;
  line-height: 1.5;
}

.prov-link {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--acc-text);
  font-family: inherit;
  font-size: 11.5px;
  text-decoration: underline;
  cursor: pointer;
}

.prov-link:hover {
  filter: brightness(1.12);
}

.prov-managed {
  color: var(--dim);
}

/* 开发者调试表单控件 */
.ctrl-sel,
.ctrl-inp {
  height: 30px;
  padding: 0 10px;
  border: 1px solid var(--line2);
  border-radius: 8px;
  background: rgba(12, 12, 16, 0.85);
  color: var(--tx);
  font-family: inherit;
  font-size: 12px;
  transition: border-color 0.15s ease-out;
}

.ctrl-sel {
  min-width: 210px;
  cursor: pointer;
}

.ctrl-inp {
  width: 100%;
  min-width: 0;
}

.ctrl-sel:focus,
.ctrl-inp:focus {
  outline: none;
  border-color: var(--acc);
}

.dev-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 12px 16px;
  border-top: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.015);
}

.saved-badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  margin-left: 4px;
  font-size: 12px;
  color: #8fd19e;
}

.spin {
  animation: spin 0.9s linear infinite;
}

@keyframes spin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

/* 窄视口自适应：折叠侧栏为顶部横向标签栏 */
@media (max-width: 600px) {
  .modal {
    height: min(640px, calc(100vh - 24px));
    max-width: calc(100vw - 20px);
  }

  .mhead-sub {
    display: none;
  }

  .body {
    flex-direction: column;
  }

  .nav-rail {
    width: 100%;
    flex-direction: row;
    overflow-x: auto;
    padding: 8px 12px;
    border-right: 0;
    border-bottom: 1px solid var(--line);
    gap: 6px;
  }

  .nav-item {
    flex: 0 0 auto;
    height: 32px;
    padding: 0 11px;
    font-size: 12.5px;
  }

  .nav-item.active::before {
    display: none;
  }

  .content-pane {
    padding: 14px 14px 18px;
  }

  .shell-grid {
    grid-template-columns: 1fr;
  }

  .hero-card,
  .srow {
    flex-wrap: wrap;
  }
}
</style>
