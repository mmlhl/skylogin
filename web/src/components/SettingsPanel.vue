<script setup lang="ts">
/**
 * 设置弹层（shellkit 设计语言）。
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
 *   /api/settings/pick-folder      选多开镜像目录
 *   /api/settings { closeLauncher / mirrorDir }
 *   /api/open-logs、/api/cleanup
 */
import { computed, onMounted, ref, watch } from "vue";
import { X, Check } from "lucide-vue-next";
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
import UserAgreementModal from "./UserAgreementModal.vue";
import UpdateModal from "./UpdateModal.vue";

const props = defineProps<{ show: boolean; store?: LauncherStore }>();
const emit = defineEmits<{ (e: "update:show", v: boolean): void }>();
const showAgreement = ref(false);

// 开发者调试（mpay.dll / game id / 数据目录）默认隐藏。
// 这几项会直接改变官方登录窗的行为，选错了登录窗就打不开，普通玩家不该看到；
// 需要时在地址后面加 ?dev=1 打开（设置页只在本机 127.0.0.1 上跑）。
const devMode = new URLSearchParams(location.search).has("dev");

const message = useMessage();
const dialog = useDialog();
const working = ref(false);
const promptRef = ref<InstanceType<typeof PromptDialog> | null>(null);

const s = computed(() => state.settings);

/** 当前设备号来源，直接映射成三档 */
const mode = computed(() => (s.value.deviceIdSource === "custom" ? "custom" : s.value.deviceIdSource === "random" ? "random" : "fingerprint"));

function close() {
  emit("update:show", false);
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

/* ---- 界面方案 ---- */function chooseShell(i: number) {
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

async function toggleLauncher(v: boolean) {
  const r = await api.saveSettings({ closeLauncher: v });
  if (r.ok === false) message.error(r.message || "保存失败");
}

// 启动期绑 P 核：下一批客户端生效（混合架构上防止启动阶段被 E 核拖到超时）
async function togglePinPCores(v: boolean) {
  const r = await api.saveSettings({ pinPCores: v });
  if (r.ok === false) message.error(r.message || "保存失败");
  else message.success(v ? "已开启启动期绑 P 核（下一批生效）" : "已关闭绑核，按系统默认调度");
}

/* ---- 网盘与关于 ---- */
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

/** 交流群：复制群号（WebView2 里 navigator.clipboard 可用，失败退回 execCommand） */
const QQ_GROUP = "1053415841";

async function copyGroup() {
  try {
    await navigator.clipboard.writeText(QQ_GROUP);
    message.success("群号已复制：" + QQ_GROUP);
    return;
  } catch {
    /* 退回到下面的兜底 */
  }
  const ta = document.createElement("textarea");
  ta.value = QQ_GROUP;
  document.body.appendChild(ta);
  ta.select();
  try {
    document.execCommand("copy");
    message.success("群号已复制：" + QQ_GROUP);
  } catch {
    message.warning("复制失败，请手动记下：" + QQ_GROUP);
  }
  document.body.removeChild(ta);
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
      "服务器发过的设备号，可写成 设备号:key。留空取消"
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
    content: "将清理网页登录缓存、容器缓存、日志文件及空闲多开镜像，不会删除已保存的账号、启动组与基本配置。确认继续？",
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
    <div class="modal">
      <div class="mhead">
        <b>设置</b>
        <button class="mclose" @click="close"><X /></button>
      </div>

      <div class="body">
        <!-- 界面方案 -->
        <p class="sect">界面方案</p>
        <div class="shellgrid">
          <button v-for="(sh, i) in SHELLS" :key="sh.name" class="shell" :class="{ on: i === activeShell }" @click="chooseShell(i)">
            <span class="sdot" :style="{ background: sh.acc }" />
            <span class="stxt">
              <b>{{ sh.name }}</b>
              <i>{{ sh.desc }}</i>
            </span>
            <span v-if="i === activeShell" class="scheck"><Check /></span>
          </button>
        </div>

        <!-- 启动 -->
        <p class="sect">启动</p>
        <div class="row">
          <span class="key">游戏路径</span>
          <span class="val mono ellipsis" :title="s.skyExe">{{ s.skyExe || "未设置" }}</span>
          <button class="act" @click="pickPath">修改</button>
        </div>
        <div class="row">
          <span class="key">关闭发烧平台</span>
          <span class="val dim">启动前自动关闭，避免抢窗口</span>
          <input type="checkbox" class="switch" :checked="s.closeLauncher" @change="toggleLauncher(($event.target as HTMLInputElement).checked)" />
        </div>
        

        <!-- 多开 -->
        <p class="sect">多开</p>
        <div class="row">
          <span class="key">镜像目录 <span class="iinfo" title="多开时第 2 个客户端从这里启动（硬链接，不额外占空间），退出后自动删除；必须和游戏同一个磁盘，且只能选空文件夹。多开启动前会强制窗口模式，并按账号设置预写画质/帧率。">i</span></span>
          <span class="val mono ellipsis" :title="s.mirrorDir">{{ s.mirrorDir || s.mirrorDefault }}</span>
          <button class="act" @click="pickMirrorDir">修改</button>
        </div>
        <p v-if="!s.mirrorSameVolume" class="note warn">{{ `当前不在同一磁盘：会复制一份约 ${s.mirrorSizeText}，占用真实空间。` }}</p>
        <div class="row">
          <span class="key">启动期绑 P 核 <span class="iinfo" title="混合架构 CPU（12 代以后的 Intel）里，E 核单线程吞吐只有 P 核的四成。游戏启动阶段（登记 + 一次约 1.1GB 的加载）有内部时限，被排到 E 核上的实例会拖到超时后自己退出——现场表现就是「多开掉几个」。开启后：启动瞬间把每个客户端绑到 P 核（实例多时每实例独占一个线程），30 秒后自动解绑，进游戏后照常用满所有核。关闭则完全按系统默认调度（排查问题时可关掉做对照）。">i</span></span>
          <span class="val dim">混合架构防掉号；30 秒后自动解绑</span>
          <input type="checkbox" class="switch" :checked="s.pinPCores" @change="togglePinPCores(($event.target as HTMLInputElement).checked)" />
        </div>
<!-- 登录设备 -->
        <p class="sect">登录设备</p>
        <div class="row">
          <span class="key">设备号 <span class="iinfo" title="这台机器在网易 / 华为侧登记的身份指纹：同一个设备号登录不会被当成新设备。重置或更换后，账号可能需要重新验证。清理数据会一并清掉它。">i</span></span>
          <span class="val mono ellipsis" :title="s.deviceId">{{ s.deviceId }}</span>
        </div>
        <div class="row">
          <span class="key">来源 <span class="iinfo" title="按本机：申请一次后一直复用，重启也不变。填入已有：只能用服务器发过的设备号（比如从备份或旧机器复制），随手编的会被服务器拒绝。重新申请：向服务器要一个新号，等于换一台设备登录。">i</span></span>
          <span class="val segs">
            <button :class="{ on: mode === 'fingerprint' }" :disabled="working" @click="changeMode('fingerprint')">按本机</button>
            <button :class="{ on: mode === 'custom' }" :disabled="working" @click="changeMode('custom')">填入已有</button>
          </span>
          <button class="act" :disabled="working" @click="confirmRenew">重新申请</button>
        </div>

        <!-- 数据 -->
        <p class="sect">网盘与关于</p>
        <div class="row">
          <span class="key">当前版本</span>
          <span class="val mono">v{{ state.version }}<template v-if="state.settings.appBuild !== '0'"> · 构建 {{ state.settings.appBuild }}</template><template v-if="state.settings.appBuildTime"> · {{ state.settings.appBuildTime }}</template> · {{ s.goVersion }}</span>
        </div>
        <div class="row">
          <span class="key">检查更新</span>
          <span class="val">
            <button class="btn sm" :disabled="checking" @click="checkUpdate">{{ checking ? "检查中…" : "检查更新" }}</button>
          </span>
        </div>
        <div class="row prov-row">
          <span class="key">正版与构建溯源</span>
          <div class="val prov-val">
            <template v-if="provenanceInfo?.provenance && provenanceBadge">
              <div class="prov-top">
                <n-tag :type="provenanceBadge.type" size="small" :bordered="false">
                  {{ provenanceBadge.label }}
                </n-tag>
                <span class="prov-summary">{{ provenanceInfo.provenance.summary }}</span>
              </div>
              <div class="prov-meta">
                <span v-if="provenanceInfo.provenance.commit_sha" class="mono">
                  {{ provenanceInfo.provenance.commit_sha.slice(0, 7) }}
                </span>
                <button
                  v-if="provenanceInfo.provenance.run_url"
                  type="button"
                  class="prov-link"
                  @click="openChannel(provenanceInfo.provenance.run_url)"
                >
                  查看构建溯源
                </button>
                <span class="dim">
                  {{
                    provenanceInfo.isManaged
                      ? "已托管至数据目录（快捷方式升级后无需重建）"
                      : "当前从外部路径运行"
                  }}
                </span>
              </div>
            </template>
            <span v-else class="dim">暂未获取构建溯源信息</span>
          </div>
          <button
            class="act"
            :disabled="refreshingProvenance"
            @click="loadProvenance(true)"
          >
            {{ refreshingProvenance ? "校验中…" : "重新校验" }}
          </button>
        </div>
        <div class="row">
          <span class="key">源码</span>
          <span class="val">
            <button class="btn sm" @click="openChannel('https://github.com/mmlhl/skylogin')">GitHub 仓库</button>
          </span>
        </div>
        <div class="row">
          <span class="key">查看发布版本</span>
          <span class="val">
            <button class="btn sm" @click="openChannel(state.settings.release.github)">GitHub 发布页</button>
            <button class="btn sm" @click="openChannel(state.settings.release.pan)">123 网盘</button>
          </span>
        </div>
        <div class="row">
          <span class="key">用户协议</span>
          <span class="val">
            <button class="btn sm" @click="showAgreement = true">查看用户协议与免责声明</button>
          </span>
        </div>
        <div class="row">
          <span class="key">交流群</span>
          <span class="val mono">{{ QQ_GROUP }}</span>
          <button class="act" @click="copyGroup">复制群号</button>
        </div>

        <!-- 开发者调试：默认隐藏，地址带 ?dev=1 才显示（见 script 里的 devMode）。
             这几项会直接改官方登录窗的行为，普通玩家误设会导致窗口打不开。 -->
        <template v-if="devMode">
        <p class="sect">开发者调试</p>
        <div class="row">
          <span class="key">mpay.dll</span>
          <span class="val">
            <select v-model="mpayDll" class="sel" @change="markDebugDirty">
              <option value="game">游戏目录（4.20）</option>
              <option value="platform">平台目录（4.21）</option>
            </select>
          </span>
        </div>
        <div class="row">
          <span class="key">game id</span>
          <span class="val">
            <select v-model="mpayGame" class="sel" @change="markDebugDirty">
              <option value="a50">a50 · 平台码（只认网易大神）</option>
              <option value="ma75">ma75 · 游戏码（光遇手游可扫）</option>
            </select>
          </span>
        </div>
        <div class="row">
          <span class="key">跳过清理登录态</span>
          <span class="val">
            <input v-model="mpaySkipLogout" type="checkbox" @change="markDebugDirty" />
            <span class="dim"> 打开窗口前不清旧登录态（让它直接静默登录上次那个号）</span>
          </span>
        </div>
        <div class="row">
          <span class="key">数据目录</span>
          <span class="val">
            <input v-model="mpayDataPath" class="inp" placeholder="留空 = 用默认（%APPDATA%\Netease\Mpay）" />
          </span>
        </div>
        <div class="row">
          <span class="key" />
          <span class="val">
            <button class="btn sm" :disabled="savingDebug" @click="saveMpayDebug(false)">保存</button>
            <button class="btn sm" :disabled="savingDebug" @click="saveMpayDebug(true)">保存并打开官方登录窗</button>
            <span v-if="debugSaved" class="dim">已保存</span>
          </span>
        </div>
        </template>

        <p class="sect">数据</p>
        <div class="row">
          <span class="key">数据目录</span>
          <span class="val mono ellipsis dim" :title="s.dataDir">{{ s.dataDir }}</span>
          <button class="act" :disabled="openingLogs" @click="openLogs">打开日志</button>
        </div>
        <div class="row">
          <span class="key">导出备份</span>
          <span class="val dim">导出账号密码、设备ID、渠道Cookie与配置为跨设备 .zip 备份（请妥善保管）</span>
          <button class="act" :disabled="exporting" @click="doExport">导出</button>
        </div>
        <div class="row">
          <span class="key">导入备份</span>
          <span class="val dim">从 .zip 备份恢复账号、设备ID、渠道Cookie与配置</span>
          <button class="act" :disabled="importing" @click="doImport">导入</button>
        </div>
        <div class="row">
          <span class="key">清除缓存</span>
          <span class="val dim">清理网页与容器缓存、日志文件与临时镜像（保留账号与配置）</span>
          <button class="act" :disabled="clearingCache" @click="confirmClearCache">清除缓存</button>
        </div>
        <div class="row">
          <span class="key">清理全部数据</span>
          <span class="val dim">删除账号、启动组、设备标识、缓存与设置，无法撤销</span>
          <button class="act" @click="confirmCleanup">清理</button>
        </div>
      </div>


      <PromptDialog ref="promptRef" />
      <UserAgreementModal :show="showAgreement" @close="showAgreement = false" />
      <UpdateModal
        v-model:show="showUpdateModal"
        :latest="updateLatest"
        :changelogs="updateChangelogs"
        :current-version="state.version"
        :current-build="currentBuildNum"
        :pan-url="state.settings.release.pan"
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
  background: rgba(0, 0, 0, 0.55);
}
.modal {
  --acc: #d8b47c;
  --on: #17110a;
  --tx: #f0eee8;
  --dim: #9aa0ac;
  --faint: #6b7382;
  --line: rgba(255, 255, 255, 0.08);
  --line2: rgba(255, 255, 255, 0.14);
  width: 480px;
  max-width: calc(100vw - 48px);
  max-height: calc(100vh - 80px);
  display: flex;
  flex-direction: column;
  padding: 20px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  border-radius: 16px;
  background: #17171b;
  color: var(--tx);
  box-shadow: 0 32px 80px rgba(0, 0, 0, 0.6);
}
.mhead {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex: none;
}
.mhead b {
  font-size: 16px;
  font-weight: 600;
}
.mclose {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: #8f8a80;
  cursor: pointer;
}
.mclose:hover {
  background: rgba(255, 255, 255, 0.07);
  color: var(--tx);
}
.mclose svg {
  width: 15px;
  height: 15px;
}
.body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding-right: 2px;
}

.iinfo {
  display: inline-grid;
  place-items: center;
  width: 14px;
  height: 14px;
  margin-left: 2px;
  border: 1px solid var(--line2, rgba(255, 255, 255, 0.15));
  border-radius: 50%;
  font-size: 10px;
  font-style: normal;
  color: var(--dim, #98a2ae);
  cursor: help;
  vertical-align: 1px;
}
.note.warn {
  color: #e8b45c;
}
.sect {
  margin: 18px 0 8px;
  font-size: 11.5px;
  letter-spacing: 0.04em;
  color: var(--faint);
}
.sect:first-child {
  margin-top: 14px;
}

/* 界面方案卡片 */
.shellgrid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
}
.shell {
  position: relative;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 11px 12px;
  border: 1px solid var(--line);
  border-radius: 12px;
  background: rgba(255, 255, 255, 0.03);
  color: inherit;
  font-family: inherit;
  text-align: left;
  cursor: pointer;
  transition: border-color 0.15s ease-out, background-color 0.15s ease-out;
}
.shell:hover {
  background: rgba(255, 255, 255, 0.06);
}
.shell.on {
  border-color: color-mix(in srgb, var(--acc) 55%, transparent);
  background: color-mix(in srgb, var(--acc) 9%, transparent);
}
.sdot {
  flex: none;
  width: 10px;
  height: 10px;
  border-radius: 50%;
}
.stxt {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}
.stxt b {
  font-size: 13px;
  font-weight: 600;
}
.stxt i {
  font-style: normal;
  font-size: 11px;
  color: var(--faint);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.scheck {
  position: absolute;
  top: 8px;
  right: 8px;
  color: var(--acc);
}
.scheck svg {
  width: 13px;
  height: 13px;
}

/* 行 */
.row {
  display: flex;
  align-items: center;
  gap: 12px;
  min-height: 42px;
  border-top: 1px solid var(--line);
  font-size: 13px;
}
.key {
  flex: none;
  width: 108px;
  white-space: nowrap;
  font-size: 12px;
  color: var(--faint);
}
.val {
  flex: 1;
  min-width: 0;
  color: var(--dim);
}
.dim {
  color: var(--faint);
}
.ellipsis {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.act {
  flex: none;
  height: 26px;
  padding: 0 10px;
  border: 1px solid var(--line);
  border-radius: 7px;
  background: transparent;
  color: var(--dim);
  font-family: inherit;
  font-size: 12px;
  cursor: pointer;
  transition: background 0.16s ease-out, color 0.16s ease-out;
}
.act:hover {
  background: rgba(255, 255, 255, 0.06);
  color: var(--tx);
}
.act:disabled {
  opacity: 0.4;
  cursor: default;
}

/* 开关（原生 checkbox 画成 pill） */
.switch {
  appearance: none;
  flex: none;
  width: 34px;
  height: 20px;
  margin: 0;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.14);
  position: relative;
  cursor: pointer;
  transition: background 0.16s ease-out;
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
  transition: transform 0.16s ease-out;
}
.switch:checked {
  background: var(--acc);
}
.switch:checked::before {
  transform: translateX(14px);
  background: var(--on);
}

/* 数字输入框：窄框、去步进箭头（开发者调试的数据目录输入沿用 .inp 质感） */
.inp.num {
  width: 74px;
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--line);
  border-radius: 7px;
  background: transparent;
  color: var(--tx);
  font-family: inherit;
  font-size: 12px;
}
.inp.num:focus {
  outline: none;
  border-color: var(--acc);
}
.inp.num::-webkit-outer-spin-button,
.inp.num::-webkit-inner-spin-button {
  appearance: none;
  margin: 0;
}

/* 分段按钮 */
.segs {
  display: flex;
  gap: 6px;
}
.segs button {
  height: 28px;
  padding: 0 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
  background: transparent;
  color: var(--dim);
  font-family: inherit;
  font-size: 12px;
  cursor: pointer;
}
.segs button.on {
  border-color: color-mix(in srgb, var(--acc) 55%, transparent);
  background: color-mix(in srgb, var(--acc) 12%, transparent);
  color: var(--acc);
}
.segs button:disabled {
  opacity: 0.5;
  cursor: default;
}

.note {
  margin: 6px 0 2px;
  font-size: 11.5px;
  line-height: 1.65;
  color: var(--faint);
}
.note b {
  color: var(--tx);
  font-weight: 400;
}
.hint {
  flex: none;
  margin: 12px 0 0;
  padding-top: 10px;
  border-top: 1px solid var(--line);
  font-size: 11.5px;
  line-height: 1.7;
  color: var(--faint);
}
.prov-row {
  align-items: flex-start;
  padding: 9px 0;
}
.prov-row .key {
  padding-top: 3px;
}
.prov-val {
  display: flex;
  flex-direction: column;
  gap: 5px;
}
.prov-top {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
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
  font-size: 11.5px;
  line-height: 1.5;
}
.prov-link {
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--acc);
  font-family: inherit;
  font-size: 11.5px;
  text-decoration: underline;
  cursor: pointer;
}
.prov-link:hover {
  filter: brightness(1.1);
}
</style>
