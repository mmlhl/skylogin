<script setup lang="ts">
/**
 * 扫码弹窗的公共外壳：二维码区 + 一句提示 + 步骤条。
 *
 * 华为和网易两个渠道的流程完全一样（扫码 → 确认 → 完成），
 * 区别只在数据和接口，所以外观抽到这里，两个弹窗只管自己的数据。
 *
 * 二维码区的五种状态：
 *   生成中 → 转圈 + 「正在生成二维码」
 *   失败   → 提示 + 「重新获取」按钮
 *   已出码 → 二维码图片（留静区）
 *   已扫码 → 柔和虚化 + 居中半透明徽章提示等待确认
 *   已完成 → 金色对勾
 */
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { NModal, NSpin } from "naive-ui";
import { Smartphone } from "lucide-vue-next";
import ScanSteps from "./ScanSteps.vue";

const props = defineProps<{
  show: boolean;
  title: string;
  /** 二维码图片（data URL，可能为空） */
  qr: string;
  /** 1 扫码 / 2 确认 / 3 完成 */
  step: number;
  /** 提示语 */
  tip: string;
  /** 正在申请二维码 */
  loading?: boolean;
  /** 失败信息（有值时显示重试） */
  error?: string;
  /** 是否已扫码等待手机确认 */
  scanned?: boolean;
  /** 是否已完成（显示对勾，不再显示二维码） */
  done?: boolean;
  /** 二维码过期时间戳（毫秒，可选；传入时展示倒计时） */
  expireAt?: number;
  /** 弹窗宽度（px，默认 400） */
  width?: number;
  /** 二维码框尺寸（px，默认 208；底部带扩展配置区时可略缩紧凑） */
  qrSize?: number;
}>();

const emit = defineEmits<{
  (e: "update:show", v: boolean): void;
  (e: "retry"): void;
}>();

const nowMs = ref(Date.now());
let expireTimer: number | undefined;

function stopExpireTimer() {
  if (expireTimer !== undefined) {
    window.clearInterval(expireTimer);
    expireTimer = undefined;
  }
}

function syncExpireTimer() {
  stopExpireTimer();
  if (props.show && props.expireAt && props.expireAt > 0 && !props.done && !props.error) {
    nowMs.value = Date.now();
    expireTimer = window.setInterval(() => {
      nowMs.value = Date.now();
    }, 500);
  }
}

watch(() => [props.show, props.expireAt, props.done, props.error], syncExpireTimer, { immediate: true });

const remainingSeconds = computed(() => {
  if (!props.expireAt || props.expireAt <= 0 || props.done || props.error || props.loading || !props.qr || props.scanned) {
    return null;
  }
  return Math.max(0, Math.round((props.expireAt - nowMs.value) / 1000));
});

/** 弹窗打开且未进入完成态时，按 Escape 触发关闭取消 */
function onKeyDown(e: KeyboardEvent) {
  if (props.show && !props.done && e.key === "Escape") {
    e.preventDefault();
    emit("update:show", false);
  }
}

onMounted(() => {
  window.addEventListener("keydown", onKeyDown);
});

onBeforeUnmount(() => {
  window.removeEventListener("keydown", onKeyDown);
  stopExpireTimer();
});
</script>

<template>
  <n-modal
    :show="show"
    preset="card"
    :title="title"
    :style="{
      width: `${width || 400}px`,
      maxWidth: 'calc(100vw - 32px)',
      maxHeight: 'calc(100vh - 32px)',
    }"
    :content-style="{
      overflowY: 'auto',
      overflowX: 'hidden',
      maxHeight: 'calc(100vh - 96px)',
    }"
    :bordered="false"
    :close-on-esc="false"
    display-directive="if"
    @update:show="(v: boolean) => emit('update:show', v)"
  >
    <div class="body" :class="{ compact: Boolean($slots.default) }">
      <div
        class="qr"
        :style="qrSize ? { width: `${qrSize}px`, height: `${qrSize}px` } : undefined"
        :class="{
          empty: !qr && !done && !scanned,
          finished: done,
          'is-scanned': scanned && !done && !error,
          'is-scanned-no-qr': scanned && !done && !error && !qr,
        }"
      >
        <!-- 完成：金色对勾 -->
        <svg v-if="done" class="check" viewBox="0 0 48 48" width="48" height="48">
          <circle cx="24" cy="24" r="22" fill="none" stroke="currentColor" stroke-width="1.2" opacity="0.45" />
          <path d="M15 24.5l6.5 6.5L33 18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" />
        </svg>

        <!-- 生成中 -->
        <div v-else-if="loading" class="placeholder">
          <n-spin :size="18" />
          <span>正在生成二维码</span>
        </div>

        <!-- 失败 -->
        <div v-else-if="error" class="placeholder">
          <span>{{ error }}</span>
          <button class="retry" @click="emit('retry')">重新获取</button>
        </div>

        <!-- 已扫码等待确认：二维码虚化并叠加居中半透明徽章 -->
        <template v-else-if="scanned">
          <img v-if="qr" :src="qr" alt="扫码登录二维码" class="qr-img" />
          <div class="qr-overlay">
            <div class="qr-scanned-badge">
              <Smartphone :size="20" />
              <span>已扫码，请在手机上确认</span>
            </div>
          </div>
        </template>

        <!-- 还没出码 -->
        <div v-else-if="!qr" class="placeholder">
          <span>正在生成二维码</span>
        </div>

        <!-- 二维码 -->
        <img v-else :src="qr" alt="扫码登录二维码" class="qr-img" />
      </div>

      <div class="tip-wrap">
        <p class="tip">{{ done ? "登录成功，账号已添加" : tip }}</p>
        <p v-if="remainingSeconds !== null" class="expire-tip">
          {{ remainingSeconds > 0 ? `二维码 ${remainingSeconds} 秒后过期` : "二维码已过期，等待刷新" }}
        </p>
      </div>

      <ScanSteps :current="done ? 3 : step" />

      <div v-if="$slots.default" class="extra">
        <slot />
      </div>
    </div>
  </n-modal>
</template>

<style scoped>
.body {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 20px;
  min-width: 0;
}

.body.compact {
  gap: 12px;
}

/* 二维码区：出码时白底留静区；空态用极淡虚线框，避免一块死白 */
.qr {
  position: relative;
  display: grid;
  place-items: center;
  width: 208px;
  height: 208px;
  padding: 10px;
  border-radius: var(--r-md);
  background: #fff;
  overflow: hidden;
}

.qr.empty {
  background: rgba(255, 255, 255, 0.03);
  border: 1px dashed rgba(255, 255, 255, 0.12);
  padding: 0;
}

.qr.is-scanned-no-qr {
  background: rgba(255, 255, 255, 0.035);
  border: 1px solid rgba(255, 255, 255, 0.14);
  padding: 0;
}

.qr.finished {
  background: rgba(255, 255, 255, 0.03);
  border: 1px solid var(--accent-line);
  color: var(--accent);
}

.qr-img {
  width: 100%;
  height: 100%;
  object-fit: contain;
  transition: opacity 0.2s ease-out, filter 0.2s ease-out;
}

.qr.is-scanned .qr-img {
  opacity: 0.22;
  filter: blur(1.5px);
}

.qr-overlay {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  padding: 16px;
  background: rgba(14, 15, 20, 0.72);
  backdrop-filter: blur(2px);
}

.qr-scanned-badge {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  text-align: center;
  color: var(--text, #f4f2ef);
  font-size: 12.5px;
  font-weight: 500;
  line-height: 1.45;
}

.qr-scanned-badge svg {
  color: #7fc9a0;
}

.check {
  color: var(--accent);
}

.placeholder {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 0 16px;
  font-size: 12.5px;
  color: var(--dim);
  text-align: center;
}

.retry {
  padding: 4px 10px;
  border: 0;
  border-radius: var(--r-sm);
  background: transparent;
  color: var(--accent);
  font-family: inherit;
  font-size: 12.5px;
  cursor: pointer;
}
.retry:hover {
  background: var(--gold-soft);
}

.tip-wrap {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 4px;
}

.tip {
  margin: 0;
  min-height: 18px;
  font-size: 12.5px;
  color: var(--dim);
  text-align: center;
}

.expire-tip {
  margin: 0;
  font-size: 11.5px;
  color: var(--faint);
  font-variant-numeric: tabular-nums;
  text-align: center;
}

.extra {
  width: 100%;
  min-width: 0;
}
</style>

