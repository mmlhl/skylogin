<script setup lang="ts">
/**
 * 通用版本更新弹窗：展示更新日志、应用内高速下载进度、SHA-256 与 Sigstore 官方构建溯源校验状态，
 * 以及 GitHub / 123 网盘兜底下载入口。由 ReleaseNotice（自动检查）与 SettingsPanel（手动检查）共同复用。
 */
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { NAlert, NButton, NModal, NProgress, NTag } from "naive-ui";
import {
  api,
  type ReleaseChangelogItem,
  type ReleaseDownloadState,
  type ReleaseLatest,
} from "../api/client";

const props = withDefaults(
  defineProps<{
    show: boolean;
    latest: ReleaseLatest | null;
    changelogs?: ReleaseChangelogItem[];
    currentVersion?: string;
    currentBuild?: number;
    panUrl?: string;
    githubUrl?: string;
    showDismiss?: boolean;
  }>(),
  {
    changelogs: () => [],
    currentVersion: "",
    currentBuild: 0,
    panUrl: "",
    githubUrl: "",
    showDismiss: false,
  },
);

const emit = defineEmits<{
  (e: "update:show", v: boolean): void;
  (e: "dismiss"): void;
}>();

const DEFAULT_PAN_URL =
  "https://1822397226.share.123pan.cn/123pan/87OJjv-vhMl?pwd=l5sX";

function emptyDownloadState(): ReleaseDownloadState {
  return {
    status: "idle",
    downloaded: 0,
    total: 0,
    percent: 0,
    speed_bps: 0,
    requires_confirm: false,
  };
}

const dlState = ref<ReleaseDownloadState>(emptyDownloadState());
const hasStarted = ref(false);
const starting = ref(false);
const cancelling = ref(false);
const applying = ref(false);
const autoApplyScheduled = ref(false);

let pollTimer: number | null = null;
let autoApplyTimer: number | null = null;

function stopPolling() {
  if (pollTimer !== null) {
    window.clearInterval(pollTimer);
    pollTimer = null;
  }
}

function clearAutoApply() {
  if (autoApplyTimer !== null) {
    window.clearTimeout(autoApplyTimer);
    autoApplyTimer = null;
  }
}

function cleanupTimers() {
  stopPolling();
  clearAutoApply();
}

function formatBytes(bytes?: number): string {
  if (!bytes || !Number.isFinite(bytes) || bytes <= 0) return "0 B";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`;
  if (bytes < 1024 * 1024 * 1024) {
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  }
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

function formatSpeed(bps?: number): string {
  if (!bps || !Number.isFinite(bps) || bps <= 0) return "";
  if (bps < 1024) return `${Math.round(bps)} B/s`;
  if (bps < 1024 * 1024) return `${Math.round(bps / 1024)} KB/s`;
  return `${(bps / (1024 * 1024)).toFixed(1)} MB/s`;
}

const isBusy = computed(
  () =>
    starting.value ||
    applying.value ||
    dlState.value.status === "downloading" ||
    dlState.value.status === "verifying" ||
    dlState.value.status === "applying",
);

const canClose = computed(() => !isBusy.value && !props.latest?.force);

const canInAppUpdate = computed(() => Boolean(props.latest?.direct_url?.trim()));

function normalizeVersion(v?: string): string {
  if (!v) return "";
  return v.trim().replace(/^v/i, "").split("+")[0];
}

const isSameVersionRevision = computed(() => {
  if (!props.latest || !props.currentVersion || !props.currentBuild) {
    return false;
  }
  if (props.currentBuild <= 0 || props.latest.build <= props.currentBuild) {
    return false;
  }
  const cur = normalizeVersion(props.currentVersion);
  const next = normalizeVersion(props.latest.version);
  return Boolean(cur && next && cur === next);
});

const effectiveChangelogs = computed<ReleaseChangelogItem[]>(() => {
  if (props.changelogs && props.changelogs.length > 0) {
    return [...props.changelogs].sort((a, b) => (b.build ?? 0) - (a.build ?? 0));
  }
  if (props.latest?.changelog) {
    return [
      {
        version: props.latest.version,
        build: props.latest.build,
        changelog: props.latest.changelog,
        published_at: props.latest.published_at,
      },
    ];
  }
  return [];
});

const resolvedGithubUrl = computed(
  () => props.latest?.download_url || props.githubUrl || "",
);

const resolvedPanUrl = computed(() => props.panUrl || DEFAULT_PAN_URL);

const showProgressSection = computed(
  () => hasStarted.value || dlState.value.status !== "idle",
);

const showActionFooter = computed(
  () =>
    dlState.value.status === "idle" ||
    dlState.value.status === "error" ||
    dlState.value.status === "cancelled",
);

const progressStatus = computed<
  "default" | "success" | "error" | "warning" | "info"
>(() => {
  const st = dlState.value.status;
  if (st === "error") return "error";
  if (st === "cancelled") return "warning";
  if (st === "ready") {
    return dlState.value.requires_confirm ? "warning" : "success";
  }
  if (st === "applying") return "success";
  return "info";
});

const sizeDisplay = computed(() => {
  const total = dlState.value.total || props.latest?.size || 0;
  const downloaded = dlState.value.downloaded || 0;
  if (total > 0) {
    return `${formatBytes(downloaded)} / ${formatBytes(total)}`;
  }
  if (downloaded > 0) {
    return formatBytes(downloaded);
  }
  return "";
});

const speedDisplay = computed(() =>
  dlState.value.status === "downloading"
    ? formatSpeed(dlState.value.speed_bps)
    : "",
);

function syncFromState(next: ReleaseDownloadState) {
  dlState.value = next;
  if (next.status === "downloading" || next.status === "verifying") {
    hasStarted.value = true;
    return;
  }
  stopPolling();
  if (next.status === "ready" && !next.requires_confirm) {
    hasStarted.value = true;
    if (!autoApplyScheduled.value && !applying.value) {
      autoApplyScheduled.value = true;
      clearAutoApply();
      autoApplyTimer = window.setTimeout(() => {
        autoApplyTimer = null;
        void applyUpdate(false);
      }, 500);
    }
  } else if (next.status !== "idle") {
    hasStarted.value = true;
  }
}

async function pollOnce() {
  try {
    const r = await api.releaseDownloadStatus();
    if (!props.show) return;
    if (r.ok && r.state) {
      syncFromState(r.state);
      return;
    }
    if (r.ok === false) {
      stopPolling();
      dlState.value = {
        ...dlState.value,
        status: "error",
        speed_bps: 0,
        error: r.message || "获取下载进度失败",
      };
    }
  } catch {
    // 轮询偶发异常不立即中断，下一拍继续
  }
}

function startPolling() {
  stopPolling();
  pollTimer = window.setInterval(() => {
    void pollOnce();
  }, 250);
}

async function startDownload() {
  if (!props.latest || starting.value) return;
  clearAutoApply();
  autoApplyScheduled.value = false;
  starting.value = true;
  hasStarted.value = true;
  dlState.value = {
    ...emptyDownloadState(),
    status: "downloading",
    version: props.latest.version,
    build: props.latest.build,
    total: props.latest.size || 0,
  };
  try {
    const r = await api.releaseStartDownload(props.latest);
    if (r.ok === false || !r.state) {
      dlState.value = {
        ...dlState.value,
        status: "error",
        speed_bps: 0,
        error: r.error || r.message || "启动下载失败",
      };
      return;
    }
    syncFromState(r.state);
    if (r.state.status === "downloading" || r.state.status === "verifying") {
      startPolling();
    }
  } catch (e) {
    dlState.value = {
      ...dlState.value,
      status: "error",
      speed_bps: 0,
      error: e instanceof Error ? e.message : "启动下载失败",
    };
  } finally {
    starting.value = false;
  }
}

async function cancelDownload() {
  if (cancelling.value) return;
  cancelling.value = true;
  clearAutoApply();
  stopPolling();
  try {
    await api.releaseCancelDownload();
  } catch {
    /* 即使后端已结束也回落为已取消 */
  } finally {
    dlState.value = {
      ...dlState.value,
      status: "cancelled",
      speed_bps: 0,
    };
    cancelling.value = false;
  }
}

async function applyUpdate(forceUnverified: boolean) {
  if (applying.value) return;
  clearAutoApply();
  stopPolling();
  applying.value = true;
  dlState.value = {
    ...dlState.value,
    status: "applying",
    speed_bps: 0,
  };
  try {
    const r = await api.releaseApplyUpdate(forceUnverified);
    if (r.ok === false) {
      dlState.value = {
        ...dlState.value,
        status: "error",
        error: r.error || r.message || "启动更新替换失败",
      };
    }
  } catch (e) {
    dlState.value = {
      ...dlState.value,
      status: "error",
      error: e instanceof Error ? e.message : "启动更新替换失败",
    };
  } finally {
    applying.value = false;
  }
}

function openExternal(url: string) {
  if (!url) return;
  void api.openExternal(url);
}

function handleDismiss() {
  emit("dismiss");
  emit("update:show", false);
}

function handleUpdateShow(v: boolean) {
  if (!v && !canClose.value) return;
  emit("update:show", v);
}

watch(
  () => props.show,
  async (v) => {
    if (!v) {
      cleanupTimers();
      return;
    }
    cleanupTimers();
    autoApplyScheduled.value = false;
    hasStarted.value = false;
    dlState.value = emptyDownloadState();
    try {
      const r = await api.releaseDownloadStatus();
      if (!props.show) return;
      if (r.ok && r.state && r.state.status && r.state.status !== "idle") {
        syncFromState(r.state);
        if (r.state.status === "downloading" || r.state.status === "verifying") {
          startPolling();
        }
      }
    } catch {
      /* 预览或离线模式下忽略初始状态查询失败 */
    }
  },
);

onBeforeUnmount(cleanupTimers);
</script>

<template>
  <n-modal
    :show="show"
    preset="card"
    style="width: 480px; max-width: calc(100vw - 32px)"
    :mask-closable="canClose"
    :closable="canClose"
    :close-on-esc="canClose"
    @update:show="handleUpdateShow"
  >
    <template #header>
      <div class="um-head">
        <span class="um-title">
          {{
            latest?.force
              ? `需要更新到 v${latest.version}`
              : `发现新版本 v${latest?.version ?? ""}`
          }}
        </span>
        <div v-if="latest" class="um-tags">
          <n-tag size="small" :bordered="false">
            Build {{ latest.build }}
          </n-tag>
          <n-tag
            v-if="isSameVersionRevision"
            size="small"
            :bordered="false"
            class="um-tag-revision"
          >
            同版本修订 Build {{ currentBuild }} → {{ latest.build }}
          </n-tag>
          <n-tag
            v-if="effectiveChangelogs.length > 1"
            size="small"
            type="info"
            :bordered="false"
          >
            跨越 {{ effectiveChangelogs.length }} 个版本
          </n-tag>
          <n-tag
            v-if="latest.size && latest.size > 0"
            size="small"
            :bordered="false"
          >
            {{ formatBytes(latest.size) }}
          </n-tag>
          <n-tag v-if="latest.force" size="small" type="error" :bordered="false">
            必须更新
          </n-tag>
        </div>
      </div>
    </template>

    <div v-if="latest" class="um-body">
      <div class="um-changelog">
        <template v-if="effectiveChangelogs.length > 1">
          <div
            v-for="item in effectiveChangelogs"
            :key="`${item.version}-${item.build}`"
            class="um-cl-item"
          >
            <div class="um-cl-head">
              <strong class="um-cl-ver">v{{ item.version.replace(/^v/i, "") }}</strong>
              <n-tag size="tiny" :bordered="false" class="um-cl-build">
                Build {{ item.build }}
              </n-tag>
              <span v-if="item.published_at" class="um-cl-date">
                {{ item.published_at.slice(0, 10) }}
              </span>
            </div>
            <div class="um-cl-body">
              {{ item.changelog || "暂无更新说明" }}
            </div>
          </div>
        </template>
        <div v-else class="um-cl-body">
          {{ effectiveChangelogs[0]?.changelog || latest.changelog || "暂无更新说明" }}
        </div>
      </div>

      <div v-if="showProgressSection" class="um-progress-box">
        <n-progress
          type="line"
          :percentage="Math.min(100, Math.max(0, Math.round(dlState.percent)))"
          :status="progressStatus"
          :processing="
            dlState.status === 'downloading' || dlState.status === 'verifying'
          "
        />

        <div class="um-metrics">
          <span class="um-size">{{ sizeDisplay }}</span>
          <span v-if="speedDisplay" class="um-speed">{{ speedDisplay }}</span>
        </div>

        <p
          v-if="dlState.status === 'downloading'"
          class="um-status"
        >
          正在从高速节点下载更新包...
        </p>
        <p
          v-else-if="dlState.status === 'verifying'"
          class="um-status"
        >
          下载完成，正在校验 SHA-256 与 GitHub 官方构建证明...
        </p>
        <p
          v-else-if="dlState.status === 'applying'"
          class="um-status um-status-accent"
        >
          正在替换程序并重启光遇账号登录器（不会关闭运行中的游戏）...
        </p>
        <p
          v-else-if="dlState.status === 'cancelled'"
          class="um-status um-status-muted"
        >
          已取消下载
        </p>

        <n-alert
          v-if="dlState.status === 'ready' && !dlState.requires_confirm"
          type="success"
          :bordered="false"
          class="um-alert"
        >
          已通过完整性与官方正版构建校验，正在准备重启更新...
        </n-alert>

        <n-alert
          v-else-if="dlState.status === 'ready' && dlState.requires_confirm"
          type="warning"
          title="官方正版构建校验未通过（仅提示）"
          class="um-alert"
        >
          <div class="um-warn-content">
            <p v-if="dlState.warning" class="um-warn-msg">
              {{ dlState.warning }}
            </p>
            <p v-if="dlState.provenance?.detail" class="um-warn-detail">
              {{ dlState.provenance.detail }}
            </p>
            <div class="um-warn-actions">
              <n-button
                size="small"
                :disabled="cancelling || applying"
                @click="cancelDownload"
              >
                取消更新
              </n-button>
              <n-button
                size="small"
                type="warning"
                :loading="applying"
                @click="applyUpdate(true)"
              >
                已知悉风险，仍要继续更新
              </n-button>
            </div>
          </div>
        </n-alert>

        <n-alert
          v-else-if="dlState.status === 'error'"
          type="error"
          class="um-alert"
        >
          <div class="um-err-content">
            <span>{{ dlState.error || "下载或校验失败，请重试或改用手动下载" }}</span>
            <n-button
              v-if="canInAppUpdate"
              size="tiny"
              type="error"
              secondary
              @click="startDownload"
            >
              重试下载
            </n-button>
          </div>
        </n-alert>
      </div>
    </div>

    <template #footer>
      <div v-if="latest" class="um-footer">
        <template v-if="showActionFooter">
          <div class="um-footer-left">
            <n-button
              v-if="showDismiss && !latest.force"
              size="small"
              quaternary
              @click="handleDismiss"
            >
              本版本不再提示
            </n-button>
          </div>
          <div class="um-footer-right">
            <n-button
              v-if="resolvedPanUrl"
              size="small"
              secondary
              @click="openExternal(resolvedPanUrl)"
            >
              123 网盘
            </n-button>
            <n-button
              v-if="resolvedGithubUrl"
              size="small"
              secondary
              @click="openExternal(resolvedGithubUrl)"
            >
              GitHub 下载
            </n-button>
            <n-button
              v-if="canInAppUpdate"
              size="small"
              type="primary"
              :loading="starting"
              @click="startDownload"
            >
              立即应用内更新
            </n-button>
          </div>
        </template>

        <template
          v-else-if="
            dlState.status === 'downloading' || dlState.status === 'verifying'
          "
        >
          <div class="um-footer-right">
            <n-button
              size="small"
              :loading="cancelling"
              @click="cancelDownload"
            >
              取消下载
            </n-button>
          </div>
        </template>

        <template
          v-else-if="dlState.status === 'ready' && !dlState.requires_confirm"
        >
          <div class="um-footer-right">
            <n-button
              size="small"
              type="primary"
              :loading="applying"
              @click="applyUpdate(false)"
            >
              立即重启更新
            </n-button>
          </div>
        </template>

        <template v-else-if="dlState.status === 'applying'">
          <div class="um-footer-right">
            <n-button size="small" type="primary" loading disabled>
              正在重启更新...
            </n-button>
          </div>
        </template>
      </div>
    </template>
  </n-modal>
</template>

<style scoped>
.um-head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.um-title {
  font-size: 16px;
  font-weight: 600;
  color: var(--text, #f4f2ef);
}
.um-tags {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.um-tag-revision {
  color: var(--dim, #c9c6c0);
}
.um-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.um-changelog {
  max-height: 220px;
  overflow-y: auto;
  padding: 10px 12px;
  border: 1px solid var(--line, rgba(255, 255, 255, 0.08));
  border-radius: 10px;
  background: rgba(255, 255, 255, 0.03);
  color: var(--dim, #c9c6c0);
  font-size: 13px;
  line-height: 1.65;
  word-break: break-word;
}
.um-cl-item {
  padding: 8px 0;
  border-bottom: 1px solid var(--line, rgba(255, 255, 255, 0.08));
}
.um-cl-item:first-child {
  padding-top: 0;
}
.um-cl-item:last-child {
  padding-bottom: 0;
  border-bottom: none;
}
.um-cl-head {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 4px;
}
.um-cl-ver {
  font-size: 13px;
  font-weight: 600;
  color: var(--text, #f4f2ef);
}
.um-cl-build {
  color: var(--faint, #8f8a80);
}
.um-cl-date {
  margin-left: auto;
  font-size: 11.5px;
  color: var(--faint, #6d6a65);
  font-variant-numeric: tabular-nums;
}
.um-cl-body {
  white-space: pre-wrap;
  word-break: break-word;
}
.um-progress-box {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px;
  border: 1px solid var(--line, rgba(255, 255, 255, 0.08));
  border-radius: 10px;
  background: rgba(255, 255, 255, 0.025);
}
.um-metrics {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 12px;
  color: var(--dim, #a5a29c);
  font-variant-numeric: tabular-nums;
}
.um-speed {
  color: var(--accent, #d8b47c);
  font-weight: 500;
}
.um-status {
  margin: 0;
  font-size: 12.5px;
  color: var(--text, #f4f2ef);
}
.um-status-accent {
  color: var(--accent, #d8b47c);
}
.um-status-muted {
  color: var(--faint, #6d6a65);
}
.um-alert {
  margin-top: 2px;
}
.um-warn-content {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.um-warn-msg,
.um-warn-detail {
  margin: 0;
}
.um-warn-detail {
  font-size: 11.5px;
  opacity: 0.78;
  word-break: break-word;
}
.um-warn-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 2px;
}
.um-err-content {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.um-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
}
.um-footer-left {
  display: flex;
  align-items: center;
  gap: 8px;
}
.um-footer-right {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  margin-left: auto;
}
</style>
