<script setup lang="ts">
/**
 * 网易账号：手机扫码。
 *
 * 和 Go 的交互：
 *   打开 → GET /api/hosts 查寄宿池 → POST /api/scan/start?host=...（亮码并开始轮询）
 *   切换寄宿 → POST /api/scan/host（在手机确认前实时生效，无需重刷二维码）
 *   轮询 → `/api/state` 的 scan 字段：waiting → scanned → done
 *   关闭 → POST /api/scan/stop
 */
import { computed, ref, watch } from "vue";
import { api } from "../api/client";
import { state } from "../composables/useAppState";
import ScanDialogShell from "./ScanDialogShell.vue";
// 没有全局注册 Naive UI：模板里用到 n-select 就必须显式引入
import { NSelect } from "naive-ui";

interface HostSlotItem {
  accountId: string;
  name: string;
  canHost: boolean;
  available: boolean;
  hostedId?: string;
  hostedName?: string;
  reason?: string;
}

const HOST_NONE = "none";

const props = defineProps<{ show: boolean }>();
const emit = defineEmits<{ (e: "update:show", v: boolean): void }>();

const starting = ref(false);
const error = ref("");
const loadingHosts = ref(false);
const hosts = ref<HostSlotItem[]>([]);
/** "none" = 不寄宿；"host" = 寄宿到所选宿主槽 */
const hostMode = ref<"none" | "host">("none");
/** 选中的宿主 accountId */
const selectedHostId = ref("");

const scan = computed(() => state.scan);
/** start 请求返回前不认服务端状态：上一次登录留下的 done 会让弹窗一开就显示"已添加" */
const ready = ref(false);
const done = computed(() => ready.value && !starting.value && scan.value.status === "done");
const scanned = computed(() => ready.value && !starting.value && scan.value.status === "scanned");
const choiceLocked = computed(() => scanned.value || done.value);

/** 当前在第几步 */
const step = computed(() => {
  switch (scan.value.status) {
    case "done":
      return 3;
    case "scanned":
    case "ready":
      return 2;
    default:
      return 1;
  }
});

const hasHosts = computed(() => hosts.value.length > 0);
const freeHosts = computed(() => hosts.value.filter((h) => h.available));

const selectedHost = computed(
  () => hosts.value.find((h) => h.accountId === selectedHostId.value) ?? null
);

/** 传给后端的最终 host 参数：不寄宿固定传 "none"，寄宿传宿主 accountId */
const effectiveHost = computed(() => {
  if (hostMode.value !== "host" || !selectedHostId.value) return HOST_NONE;
  return selectedHostId.value;
});

const hostOptions = computed(() =>
  hosts.value.map((h) => ({
    label: h.available
      ? `${h.name} · 空槽（推荐）`
      : `${h.name} · 已寄宿「${h.hostedName || "其他账号"}」（将替换）`,
    value: h.accountId,
  }))
);

const tip = computed(() => {
  if (scanned.value) return "已扫码，请在手机上确认";
  return "用光遇手游或网易大神扫一扫";
});

/** 当前寄宿选择的效果说明（高亮风险：是否会替换旧寄宿号） */
const choiceSummary = computed<{ text: string; warn?: boolean }>(() => {
  if (loadingHosts.value) {
    return { text: "正在读取可用宿主槽位…" };
  }
  if (!hasHosts.value) {
    return {
      text: "当前暂无可用宿主，本次将直接以临时凭证登录；先用「账号密码登录」添加一个网易账号即可作为宿主。",
    };
  }
  if (hostMode.value === "none") {
    return {
      text: "不占用任何宿主槽位；拿到的是临时凭证，过期后需重新扫码，进游戏可能需要选区。",
    };
  }
  const h = selectedHost.value;
  if (!h) {
    return { text: "请选择要寄宿到的宿主账号。" };
  }
  if (h.available) {
    return {
      text: `将寄宿到「${h.name}」的空槽：凭证过期后可免扫自动续期，进游戏免选区。`,
    };
  }
  return {
    text: `注意：将替换「${h.name}」槽里原有的「${h.hostedName || "旧账号"}」，原账号之后过期需重新扫码。`,
    warn: true,
  };
});

async function loadHostPool() {
  loadingHosts.value = true;
  try {
    const r: any = await api.hostPool();
    if (r?.ok === false) return;
    const pool = r?.pool;
    const list: HostSlotItem[] = (pool?.hosts ?? []).filter((h: HostSlotItem) => h.canHost);
    hosts.value = list;
    const free = list.filter((h) => h.available);
    if (free.length > 0) {
      // 有空槽：默认勾选寄宿并预选第一个空槽（不顶任何旧号），用户可随时切「不寄宿」或换宿主
      hostMode.value = "host";
      selectedHostId.value = free[0].accountId;
    } else {
      // 无可用宿主或槽位全满：默认选「不寄宿」，避免未经确认直接顶掉已有寄宿号
      hostMode.value = "none";
      selectedHostId.value = list[0]?.accountId || "";
    }
  } catch {
    hosts.value = [];
    hostMode.value = "none";
    selectedHostId.value = "";
  } finally {
    loadingHosts.value = false;
  }
}

function setMode(mode: "none" | "host") {
  if (choiceLocked.value) return;
  if (mode === "host" && !hasHosts.value) return;
  hostMode.value = mode;
  if (mode === "host" && !selectedHostId.value && hosts.value.length > 0) {
    selectedHostId.value = freeHosts.value[0]?.accountId || hosts.value[0].accountId;
  }
  void syncHostSelection();
}

function onSelectHost(val: string) {
  if (choiceLocked.value) return;
  selectedHostId.value = val;
  hostMode.value = "host";
  void syncHostSelection();
}

async function syncHostSelection() {
  if (!props.show || choiceLocked.value) return;
  await api.setScanHost(effectiveHost.value);
}

/**
 * 展示在二维码区的提示。
 *
 * 除了 start 本身失败，还有一种情况：码扫了、也确认了，但换凭证/存账号失败
 * （status=ready 且没有二维码）。这时不能落回"正在生成二维码"——那会让人以为
 * 卡住了，得告诉用户重扫。
 */
const notice = computed(() => {
  if (error.value) return error.value;
  if (!scan.value.qr && !done.value && !starting.value && scan.value.status === "ready") {
    return scan.value.message || "账号没保存成功，请重新扫码";
  }
  return "";
});

async function start() {
  error.value = "";
  starting.value = true;
  ready.value = false;
  try {
    const r = await api.startScan(effectiveHost.value);
    if (r.ok === false) error.value = r.message || "申请二维码失败";
  } finally {
    starting.value = false;
    ready.value = true;
  }
}

async function openFlow() {
  await loadHostPool();
  if (!props.show) return;
  await start();
}

watch(
  () => props.show,
  (open) => {
    if (open) {
      void openFlow();
    }
  }
);

watch(done, (v) => {
  if (!v) return;
  // 已有账号只更新了凭证时，多留一会儿让用户看清提示
  const wait = scan.value.existing ? 2600 : 700;
  window.setTimeout(() => {
    emit("update:show", false);
    // 自动收起时也要停掉轮询，否则后端会一直停在 done，下次打开又是"已添加"的假象
    void api.stopScan();
  }, wait);
});

function close() {
  emit("update:show", false);
  void api.stopScan();
}
</script>

<template>
  <ScanDialogShell
    :show="show"
    :width="444"
    :qr-size="152"
    title="网易账号 · 扫码登录"
    :qr="scan.qr"
    :step="step"
    :tip="tip"
    :loading="starting"
    :error="notice"
    :scanned="scanned"
    :done="done"
    :expire-at="scan.expireAt"
    @update:show="(v: boolean) => (v ? emit('update:show', true) : close())"
    @retry="start"
  >
    <div v-if="!done" class="host-box">
      <div class="host-head">
        <span class="host-title">寄宿槽位</span>
        <div class="seg" role="radiogroup" aria-label="是否启用寄宿">
          <button
            type="button"
            class="seg-btn"
            :class="{ on: hostMode === 'none' }"
            :disabled="choiceLocked"
            @click="setMode('none')"
          >
            不寄宿
          </button>
          <button
            type="button"
            class="seg-btn"
            :class="{ on: hostMode === 'host' }"
            :disabled="choiceLocked || !hasHosts"
            :title="hasHosts ? '选择寄宿到某个账号密码登录的网易账号槽位' : '需先用账号密码登录一个网易账号作为宿主'"
            @click="setMode('host')"
          >
            寄宿到宿主槽
          </button>
        </div>
      </div>

      <div v-if="hostMode === 'host' && hasHosts" class="host-pick">
        <span class="pick-label">选择宿主</span>
        <n-select
          class="pick-select"
          :value="selectedHostId"
          size="small"
          :disabled="choiceLocked"
          :options="hostOptions"
          @update:value="onSelectHost"
        />
      </div>

      <p class="host-summary" :class="{ warn: choiceSummary.warn }">
        {{ choiceSummary.text }}
      </p>

      <div class="host-guide">
        <div class="guide-title">什么是寄宿？</div>
        <ul class="guide-list">
          <li><b>作用</b>：扫码为临时凭证，放久易过期；寄宿借账密号记住槽，过期免扫续期、进游戏免选区。</li>
          <li><b>规则</b>：1 个账密宿主带 1 个扫码号（一对一）；选已占槽会替换原号，选「不寄宿」不影响已有账号。</li>
          <li><b>安全</b>：仅借用记住槽位，不互通游戏数据，不影响宿主正常游玩。</li>
        </ul>
      </div>
    </div>
  </ScanDialogShell>
</template>

<style scoped>
.host-box {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 100%;
  min-width: 0;
  padding-top: 12px;
  border-top: 1px solid var(--line, rgba(255, 255, 255, 0.08));
}

.host-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  width: 100%;
  min-width: 0;
}

.host-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text, #f4f2ef);
}

.seg {
  display: inline-flex;
  max-width: 100%;
  padding: 2px;
  border-radius: var(--r-sm, 6px);
  border: 1px solid var(--line, rgba(255, 255, 255, 0.08));
  background: rgba(255, 255, 255, 0.02);
}

.seg-btn {
  height: 28px;
  padding: 0 12px;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--dim, #a5a29c);
  font-family: inherit;
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color 0.15s ease-out, color 0.15s ease-out, opacity 0.15s ease-out;
}

.seg-btn:hover:not(:disabled):not(.on) {
  color: var(--text, #f4f2ef);
}

.seg-btn.on {
  background: var(--accent, #d8b47c);
  color: #14120c;
  font-weight: 600;
}

.seg-btn:disabled {
  opacity: 0.42;
  cursor: not-allowed;
}

.host-pick {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-width: 0;
}

.pick-label {
  flex-shrink: 0;
  font-size: 12px;
  color: var(--dim, #a5a29c);
  white-space: nowrap;
}

.pick-select {
  flex: 1;
  min-width: 0;
}

.host-summary {
  margin: 0;
  font-size: 12px;
  line-height: 1.45;
  color: var(--dim, #a5a29c);
  overflow-wrap: anywhere;
}

.host-summary.warn {
  color: var(--accent, #d8b47c);
}

.host-guide {
  width: 100%;
  min-width: 0;
  padding: 8px 10px;
  border-radius: var(--r-sm, 6px);
  border: 1px solid var(--line, rgba(255, 255, 255, 0.08));
  background: rgba(255, 255, 255, 0.02);
}

.guide-title {
  margin-bottom: 4px;
  font-size: 12px;
  font-weight: 600;
  color: var(--text, #f4f2ef);
}

.guide-list {
  margin: 0;
  padding-left: 16px;
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--dim, #a5a29c);
  overflow-wrap: anywhere;
}

.guide-list b {
  color: var(--text, #f4f2ef);
  font-weight: 500;
}
</style>
