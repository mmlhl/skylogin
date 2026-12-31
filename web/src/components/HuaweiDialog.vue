<script setup lang="ts">
/**
 * 华为渠道：扫码登录。
 *
 * 和 Go 的交互：
 *   打开 → POST /api/login（Go 去华为申请二维码）
 *   轮询 → `/api/state` 的 login 字段：status / steps(1,2,3) / message
 *   关闭 → POST /api/login/cancel
 *
 * 登录成功后停 700ms 让「完成」那一步显示出来，再关窗——
 * 之前是状态一变立刻关，用户永远看不到成功确认。
 */
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { api } from "../api/client";
import { refresh, state } from "../composables/useAppState";
import ScanDialogShell from "./ScanDialogShell.vue";

const props = defineProps<{ show: boolean }>();
const emit = defineEmits<{ (e: "update:show", v: boolean): void }>();

const starting = ref(false);
const ready = ref(false);
const error = ref("");
let closeTimer: number | undefined;

const login = computed(() => state.login);

/** 当前在第几步：Go 侧 steps 是数字数组，取最大值 */
const step = computed(() => {
  const arr = login.value.steps || [];
  const max = arr.length ? Math.max(...arr.map((n) => Number(n) || 0)) : 0;
  if (login.value.status === "ok" || login.value.status === "success") return 3;
  if (login.value.status === "scanned") return 2;
  return max || 1;
});

/** 兼容后端实际返回的 status: "ok" 与旧值 "success" */
const done = computed(
  () =>
    ready.value &&
    !starting.value &&
    !error.value &&
    (login.value.status === "ok" || login.value.status === "success"),
);

/** 合并本地请求错误与轮询/换票阶段后端返回的 error 状态 */
const displayError = computed(
  () => error.value || (login.value.status === "error" ? login.value.message || "华为登录失败" : ""),
);

function clearCloseTimer() {
  if (closeTimer !== undefined) {
    window.clearTimeout(closeTimer);
    closeTimer = undefined;
  }
}

/** 申请二维码 */
async function start() {
  clearCloseTimer();
  error.value = "";
  starting.value = true;
  ready.value = false;
  try {
    const r = await api.startHuaweiLogin();
    if (r.ok === false) {
      error.value = r.message || "申请二维码失败";
    } else {
      // 立即刷新一次状态，避免上一次登录留下的 ok 状态短暂闪烁
      await refresh();
    }
  } finally {
    starting.value = false;
    ready.value = true;
  }
}

watch(
  () => props.show,
  (open) => {
    if (open) void start();
    else clearCloseTimer();
  }
);

/** 成功后先显示完成，再关闭 */
watch(done, (v) => {
  if (!v) return;
  clearCloseTimer();
  closeTimer = window.setTimeout(() => {
    closeTimer = undefined;
    emit("update:show", false);
  }, 700);
});

onBeforeUnmount(() => {
  clearCloseTimer();
});

function close() {
  clearCloseTimer();
  emit("update:show", false);
  void api.cancelHuaweiLogin();
}
</script>

<template>
  <ScanDialogShell
    :show="show"
    title="华为账号 · 扫码登录"
    :qr="login.qr"
    :step="step"
    :tip="login.message || '用华为手机扫一扫'"
    :loading="starting"
    :error="displayError"
    :scanned="step === 2 && !done && !displayError"
    :done="done"
    :expire-at="login.expireAt"
    @update:show="(v: boolean) => (v ? emit('update:show', true) : close())"
    @retry="start"
  />
</template>
