<script setup lang="ts">
/**
 * 渠道「协议登录」通用对话框（九游 / vivo / 4399 / 应用宝）。
 *
 * 流程完全由后端驱动：打开时调 start，定时轮询 status。
 * 支持四种后端交互形态：
 *   1. form（普通表单 / 图形验证码 / 手动点击发送短信验证码 + 60s 倒计时）
 *   2. choice（多小号/多身份列表点选）
 *   3. captcha_slider（vivo 顶象 JS 滑块风控兜底）
 *   4. qr（纯 HTTP 二维码扫码，支持 PNG/JPEG 与 data URL）
 */
import { computed, nextTick, onUnmounted, ref, watch } from "vue";
import { AlertCircle, Check, ChevronRight, Info, QrCode, RefreshCw, Send, ShieldCheck, X } from "lucide-vue-next";
import { api } from "../api/client";

interface AskField {
  name: string;
  label: string;
  type: string;
  placeholder: string;
  maxLen: number;
  default?: string;
}
interface AskOption {
  value: string;
  label: string;
  hint?: string;
  disabled?: boolean;
}
interface Ask {
  kind: string;
  title: string;
  fields: AskField[];
  options: AskOption[];
  image?: string;
  extra?: Record<string, any>;
}

const props = defineProps<{ show: boolean; kind: string; method?: string; title?: string }>();
const emit = defineEmits<{ (e: "update:show", v: boolean): void; (e: "done"): void }>();

const message = ref("");
const error = ref("");
const ask = ref<Ask | null>(null);
const qr = ref("");
const values = ref<Record<string, string>>({});
const busy = ref(false);
const failed = ref(false);
const sendCooldown = ref(0);
const lastSendNonce = ref(0);
const lastAttempt = ref(-1);
const selectedChoices = ref<string[]>([]);
const sliderEl = ref<HTMLElement | null>(null);
const sliderLoading = ref(false);
const sliderFailed = ref(false);
const sendingCode = ref(false);
const captchaImgBroken = ref(false);

const scriptPromises = new Map<string, Promise<void>>();

let timer: number | undefined;
let cooldownTimer: number | undefined;

const qrSrc = computed(() => {
  if (!qr.value) return "";
  return qr.value.startsWith("data:") ? qr.value : "data:image/png;base64," + qr.value;
});

const submitLabel = computed(() => {
  const custom = ask.value?.extra?.submitLabel;
  if (typeof custom === "string" && custom.trim()) return custom;
  return "登录";
});

const enabledChoiceValues = computed(() =>
  (ask.value?.options || []).filter((o) => !o.disabled).map((o) => o.value)
);
const allChoicesSelected = computed(
  () =>
    enabledChoiceValues.value.length > 0 &&
    enabledChoiceValues.value.every((v) => selectedChoices.value.includes(v))
);

function syncMultiChoices(next: Ask) {
  const enabled = (next.options || []).filter((o) => !o.disabled).map((o) => o.value);
  const def = Array.isArray(next.extra?.defaultSelected)
    ? (next.extra!.defaultSelected as string[]).filter((v) => enabled.includes(v))
    : enabled;
  selectedChoices.value = [...new Set(def)];
}

function toggleChoice(val: string, disabled?: boolean) {
  if (disabled || busy.value) return;
  const idx = selectedChoices.value.indexOf(val);
  if (idx >= 0) {
    selectedChoices.value = selectedChoices.value.filter((v) => v !== val);
  } else {
    selectedChoices.value = [...selectedChoices.value, val];
  }
}

function toggleSelectAllChoices() {
  if (busy.value) return;
  if (allChoicesSelected.value) {
    selectedChoices.value = [];
  } else {
    selectedChoices.value = [...enabledChoiceValues.value];
  }
}

async function submitMultiChoice() {
  if (!ask.value || busy.value || selectedChoices.value.length === 0) return;
  values.value = { values: JSON.stringify(selectedChoices.value) };
  await submit();
}
const canSendCode = computed(() => !!ask.value?.extra?.canSendCode);
const canRefreshCaptcha = computed(() => !!ask.value?.extra?.canRefreshCaptcha);

const headerTitle = computed(() => ask.value?.title || props.title || "渠道账号登录");

const CHANNEL_NAMES: Record<string, string> = {
  vivo: "vivo 协议登录",
  uc_platform: "九游协议登录",
  m4399: "4399 协议登录",
  myapp: "应用宝扫码登录",
};

const headerSub = computed(() => {
  const base = CHANNEL_NAMES[props.kind] || "渠道安全验证";
  if (props.method && props.method !== "password" && props.method !== "qr") {
    return `${base} · ${props.method}`;
  }
  return base;
});

function clearTimer() {
  if (timer) {
    window.clearInterval(timer);
    timer = undefined;
  }
}

function clearCooldown() {
  if (cooldownTimer) {
    window.clearInterval(cooldownTimer);
    cooldownTimer = undefined;
  }
  sendCooldown.value = 0;
}

function startCooldown(sec = 60) {
  clearCooldown();
  sendCooldown.value = sec;
  cooldownTimer = window.setInterval(() => {
    if (sendCooldown.value <= 1) {
      clearCooldown();
    } else {
      sendCooldown.value -= 1;
    }
  }, 1000);
}

/** 动态加载外部滑块脚本（失败后自动清理节点以便重试，避免重复注入竞态） */
function loadScript(src: string): Promise<void> {
  const existingPromise = scriptPromises.get(src);
  if (existingPromise) return existingPromise;
  const p = new Promise<void>((resolve, reject) => {
    const el = document.createElement("script");
    el.src = src;
    el.async = true;
    el.onload = () => resolve();
    el.onerror = () => {
      el.remove();
      scriptPromises.delete(src);
      reject(new Error("加载安全滑块脚本失败，请检查网络连接"));
    };
    document.head.appendChild(el);
  });
  scriptPromises.set(src, p);
  return p;
}

async function mountSlider(extra: Record<string, any>) {
  await nextTick();
  const host = sliderEl.value;
  if (!host) return;
  host.innerHTML = "";
  error.value = "";
  sliderFailed.value = false;

  const sdkParams = (extra.sdkParams || {}) as Record<string, any>;
  const wrapperUrl = typeof extra.sdkUrl === "string" ? extra.sdkUrl.trim() : "";
  const directJsUrl = typeof sdkParams.jsSdkUrl === "string" ? sdkParams.jsSdkUrl.trim() : "";
  if (!wrapperUrl && !directJsUrl) {
    sliderFailed.value = true;
    error.value = "未收到滑块验证地址";
    return;
  }

  sliderLoading.value = true;
  const onSuccess = (token: string, fallbackConstID = "") => {
    const constID = (window as any)._dx?.constID || fallbackConstID || "";
    values.value = { ticket: token || "", constID };
    void submit();
  };
  const onLoadFail = (reason: string) => {
    sliderLoading.value = false;
    sliderFailed.value = true;
    error.value = reason || "滑块图片加载失败，请点击下方重新加载";
  };

  try {
    // 优先使用 vivo 官方 dingxiang-sdk.js（window.VivoCaptcha）并以 style:"embed" 渲染，
    // 完整透传 sdkParams（含 isSaaS:false），避免 style:"inline" 在弹窗内丢失拼图背景图。
    if (wrapperUrl && sdkParams.appId) {
      try {
        await loadScript(wrapperUrl);
        const VivoCaptcha = (window as any).VivoCaptcha;
        if (typeof VivoCaptcha === "function") {
          const vc = new VivoCaptcha(Object.assign({}, sdkParams), {
            element: host,
            style: "embed",
            width: 320,
            verifySuccess(token: string) {
              const cid = typeof vc?.constId === "function" ? vc.constId() : "";
              onSuccess(token, cid);
            },
            ready() {
              sliderLoading.value = false;
            },
            bgRendered() {
              sliderLoading.value = false;
            },
            loadSdkFail() {
              onLoadFail("滑块组件脚本加载失败，请点击重试");
            },
            loadFail() {
              onLoadFail("滑块背景图片加载失败，请点击重试");
            },
          });
          vc.show();
          return;
        }
      } catch {
        // 官方封装加载失败时降级直连 index.js
      }
    }

    const fallbackUrl = directJsUrl || wrapperUrl;
    await loadScript(fallbackUrl);
    const dx = (window as any)._dx;
    if (!dx || typeof dx.Captcha !== "function") {
      onLoadFail("滑块组件初始化失败，请稍后重试");
      return;
    }
    const inst = dx.Captcha(host, {
      ...sdkParams,
      style: "embed",
      width: 320,
      success(token: string) {
        onSuccess(token);
      },
      fail() {
        // 滑块拼合偏差由组件内部提示重试，无需关闭弹窗
      },
    });
    if (inst && typeof inst.on === "function") {
      inst.on("ready", () => {
        sliderLoading.value = false;
      });
      inst.on("bgRendered", () => {
        sliderLoading.value = false;
      });
      inst.on("loadFail", () => {
        onLoadFail("滑块背景图片加载失败，请点击重试");
      });
    } else {
      sliderLoading.value = false;
    }
  } catch (e: any) {
    onLoadFail(e?.message || "加载滑块失败");
  }
}

function reloadSlider() {
  if (ask.value?.kind === "captcha_slider" && ask.value.extra) {
    void mountSlider(ask.value.extra);
  }
}

/** 同步表单字段默认值（优先使用后端下发的 f.default 回填账号/手机号） */
function syncFormValues(fields: AskField[] | undefined) {
  const nextVals: Record<string, string> = {};
  for (const f of fields || []) {
    const isOneTime = f.type === "password" || f.type === "code";
    if (typeof f.default === "string" && f.default !== "") {
      nextVals[f.name] = f.default;
    } else if (!isOneTime && values.value[f.name] !== undefined) {
      nextVals[f.name] = values.value[f.name];
    } else {
      nextVals[f.name] = "";
    }
  }
  values.value = nextVals;
}

/** 拉一次状态：有 ask 就渲染，到终态就收尾 */
async function poll() {
  try {
    const st = (await api.channelLoginStatus(props.kind)) as Record<string, any>;
    message.value = st.message || "";
    qr.value = st.qr || "";

    if (st.ask) {
      sendingCode.value = false;
      failed.value = false;
      const next = st.ask as Ask;
      const nextNonce = Number(next.extra?.sendNonce || 0);
      if (nextNonce > lastSendNonce.value) {
        lastSendNonce.value = nextNonce;
        if (sendCooldown.value < 58) startCooldown(60);
      }
      const nextAttempt = Number(next.extra?.attempt ?? -1);
      const nextErr = typeof next.extra?.error === "string" ? next.extra.error : "";
      const changed =
        !ask.value ||
        ask.value.title !== next.title ||
        ask.value.kind !== next.kind ||
        ask.value.image !== next.image ||
        nextAttempt !== lastAttempt.value;
      if (changed) {
        lastAttempt.value = nextAttempt;
        captchaImgBroken.value = false;
        ask.value = next;
        error.value = nextErr;
        syncFormValues(next.fields);
        if (next.kind === "multi_choice") {
          syncMultiChoices(next);
        } else if (next.kind === "captcha_slider" && next.extra) {
          void mountSlider(next.extra);
        }
      } else {
        ask.value = next;
        if (nextErr) {
          error.value = nextErr;
        }
        // 若字段列表扩展了新字段，补齐而不清空已有输入
        for (const f of next.fields || []) {
          if (values.value[f.name] === undefined) {
            values.value[f.name] = f.default || "";
          }
        }
      }
    } else {
      ask.value = null;
    }

    if (st.phase === "done") {
      clearTimer();
      clearCooldown();
      emit("done");
      emit("update:show", false);
    } else if (st.phase === "failed") {
      clearTimer();
      clearCooldown();
      failed.value = true;
      error.value = st.message || "登录失败";
    }
  } catch (e: any) {
    error.value = e?.message || "查询登录进度失败";
  }
}

async function start() {
  clearTimer();
  message.value = "正在准备…";
  error.value = "";
  ask.value = null;
  values.value = {};
  selectedChoices.value = [];
  failed.value = false;
  qr.value = "";
  lastSendNonce.value = 0;
  lastAttempt.value = -1;
  sendingCode.value = false;
  captchaImgBroken.value = false;
  sliderFailed.value = false;
  clearCooldown();
  try {
    await api.startProtocolLogin(props.kind, props.method || "password");
    void poll();
    timer = window.setInterval(poll, 1200);
  } catch (e: any) {
    failed.value = true;
    error.value = e?.message || "启动登录失败";
  }
}

async function retry() {
  if (busy.value) return;
  busy.value = true;
  try {
    await api.cancelChannelLogin(props.kind).catch(() => {});
    await start();
  } finally {
    busy.value = false;
  }
}

async function submit() {
  if (!ask.value || busy.value) return;
  busy.value = true;
  error.value = "";
  try {
    await api.answerChannelAsk(props.kind, { ...values.value });
    ask.value = null;
    message.value = "正在提交…";
    void poll();
  } catch (e: any) {
    error.value = e?.message || "提交失败";
  } finally {
    busy.value = false;
  }
}

/** 手动点击发送验证码（绝不自动发送；仅等后端真正发码递增 sendNonce 后再启动 60s 冷却） */
async function triggerSendCode() {
  if (!ask.value || busy.value || sendingCode.value || sendCooldown.value > 0) return;
  busy.value = true;
  sendingCode.value = true;
  error.value = "";
  try {
    await api.answerChannelAsk(props.kind, { ...values.value, _action: "send_code" });
    message.value = "正在请求发送验证码…";
    void poll();
  } catch (e: any) {
    sendingCode.value = false;
    error.value = e?.message || "发送验证码失败";
  } finally {
    busy.value = false;
  }
}

/** 点击图片/按钮刷新图形验证码（4399 等支持换一张的场景） */
async function refreshCaptcha() {
  if (!ask.value || busy.value || !canRefreshCaptcha.value) return;
  busy.value = true;
  error.value = "";
  captchaImgBroken.value = false;
  try {
    await api.answerChannelAsk(props.kind, { ...values.value, _action: "refresh_captcha" });
    message.value = "正在刷新图形验证码…";
    void poll();
  } catch (e: any) {
    error.value = e?.message || "刷新图形验证码失败";
  } finally {
    busy.value = false;
  }
}

/** 选项直接点选，不需要再点确定 */
function pick(v: string) {
  values.value = { value: v };
  void submit();
}

function close() {
  clearTimer();
  clearCooldown();
  void api.cancelChannelLogin(props.kind).catch(() => {});
  emit("update:show", false);
}

watch(
  () => props.show,
  (v) => {
    if (v) void start();
    else {
      clearTimer();
      clearCooldown();
    }
  },
  { immediate: true }
);

onUnmounted(() => {
  clearTimer();
  clearCooldown();
});
</script>

<template>
  <div v-if="show" class="mask" role="dialog" aria-modal="true">
    <div class="modal">
      <header class="mhead">
        <div class="mhead-title">
          <b>{{ headerTitle }}</b>
          <span class="mhead-sub">{{ headerSub }}</span>
        </div>
        <button type="button" class="mclose" title="关闭" @click="close">
          <X :size="15" />
        </button>
      </header>

      <div class="mbody">
        <div v-if="message" class="callout info">
          <Info :size="14" class="callout-ico" />
          <span>{{ message }}</span>
        </div>

        <!-- 表单：账密 / 图形验证码 / 手动触发短信验证 -->
        <form
          v-if="ask && ask.kind === 'form'"
          id="channel-ask-form"
          class="form"
          @submit.prevent="submit"
        >
          <div v-if="ask.image" class="captcha-card">
            <div
              class="captcha-plate"
              :class="{ clickable: canRefreshCaptcha }"
              :title="canRefreshCaptcha ? '点击图片换一张' : undefined"
              @click="canRefreshCaptcha && refreshCaptcha()"
            >
              <img
                v-if="!captchaImgBroken"
                :src="ask.image"
                alt="图形验证码"
                class="captcha-img"
                @error="captchaImgBroken = true"
              />
              <span v-else class="captcha-broken">图片加载失败</span>
            </div>
            <div class="captcha-meta">
              <span class="captcha-tip">
                {{ captchaImgBroken ? "验证码图片未能正常显示，请刷新重试" : "请输入图中显示的验证码" }}
              </span>
              <button
                v-if="canRefreshCaptcha"
                type="button"
                class="captcha-refresh"
                :disabled="busy"
                @click="refreshCaptcha"
              >
                <RefreshCw :size="12" />
                <span>换一张</span>
              </button>
            </div>
          </div>

          <label v-for="f in ask.fields" :key="f.name" class="field-row">
            <span class="field-label">{{ f.label }}</span>
            <div v-if="canSendCode && f.type === 'code'" class="code-row">
              <input
                v-model="values[f.name]"
                class="field-inp"
                type="text"
                :placeholder="f.placeholder"
                :maxlength="f.maxLen || undefined"
                autocomplete="off"
              />
              <button
                type="button"
                class="send-btn"
                :disabled="busy || sendingCode || sendCooldown > 0"
                @click="triggerSendCode"
              >
                <Send v-if="sendCooldown <= 0 && !sendingCode" :size="13" />
                <span>
                  {{
                    sendingCode
                      ? "发送中…"
                      : sendCooldown > 0
                        ? `${sendCooldown}s 后重发`
                        : ask.extra?.codeSent
                          ? "重新发送"
                          : "发送验证码"
                  }}
                </span>
              </button>
            </div>
            <input
              v-else
              v-model="values[f.name]"
              class="field-inp"
              :type="f.type === 'password' ? 'password' : 'text'"
              :placeholder="f.placeholder"
              :maxlength="f.maxLen || undefined"
              autocomplete="off"
            />
          </label>
        </form>

        <!-- 多选：登录完成后一次性勾选要导入的多个小号 -->
        <div v-else-if="ask && ask.kind === 'multi_choice'" class="multi-choices">
          <div class="mc-bar">
            <span class="mc-count">
              已选 <b>{{ selectedChoices.length }}</b> / {{ enabledChoiceValues.length }} 个可用小号
            </span>
            <button
              type="button"
              class="captcha-refresh"
              :disabled="busy || enabledChoiceValues.length === 0"
              @click="toggleSelectAllChoices"
            >
              {{ allChoicesSelected ? "取消全选" : "全选" }}
            </button>
          </div>
          <div class="choices">
            <button
              v-for="o in ask.options"
              :key="o.value"
              type="button"
              class="choice-card multi-item"
              :class="{
                checked: selectedChoices.includes(o.value),
                disabled: !!o.disabled,
              }"
              :disabled="busy || !!o.disabled"
              @click="toggleChoice(o.value, o.disabled)"
            >
              <span class="mc-box" :class="{ on: selectedChoices.includes(o.value) }">
                <Check v-if="selectedChoices.includes(o.value)" :size="12" />
              </span>
              <span class="choice-label">{{ o.label }}</span>
              <span v-if="o.hint" class="mc-hint" :class="{ frozen: o.disabled }">{{ o.hint }}</span>
            </button>
          </div>
        </div>

        <!-- 选项：选游戏账号/小号（单选） -->
        <div v-else-if="ask && ask.kind === 'choice'" class="choices">
          <button
            v-for="o in ask.options"
            :key="o.value"
            type="button"
            class="choice-card"
            :disabled="busy"
            @click="pick(o.value)"
          >
            <span class="choice-label">{{ o.label }}</span>
            <ChevronRight :size="15" class="choice-arrow" />
          </button>
        </div>

        <!-- 滑块风控（vivo 10110/10300/10303 兜底） -->
        <div v-else-if="ask && ask.kind === 'captcha_slider'" class="slider-frame">
          <div class="slider-head">
            <ShieldCheck :size="14" class="slider-ico" />
            <span>{{ sliderLoading ? "正在加载安全滑块…" : "请向右拖动滑块完成安全验证" }}</span>
          </div>
          <div ref="sliderEl" class="slider-mount" />
          <button
            v-if="sliderFailed"
            type="button"
            class="captcha-refresh"
            @click="reloadSlider"
          >
            <RefreshCw :size="12" />
            <span>重新加载滑块</span>
          </button>
        </div>

        <!-- 扫码：二维码由后端生成后经 /status 送过来 -->
        <div v-else-if="qrSrc" class="qr-panel">
          <div class="qr-plate">
            <img :src="qrSrc" alt="扫码登录" class="qr-img" />
          </div>
          <div class="qr-guide">
            <QrCode :size="14" class="qr-guide-ico" />
            <span>请使用手机对应客户端扫描二维码</span>
          </div>
          <div class="qr-status">
            <span class="live-dot" />
            <span>等待扫码确认…</span>
          </div>
        </div>

        <!-- 失败终态：弹窗内一键重试，无需关闭重新点添加账号 -->
        <div v-else-if="failed" class="waiting">
          <span class="wait-text">本次登录未能完成，可直接点击下方「重新尝试」</span>
        </div>

        <!-- 等待后端 -->
        <div v-else class="waiting">
          <div class="wait-dots">
            <span class="dot" />
            <span class="dot" />
            <span class="dot" />
          </div>
          <span class="wait-text">正在连接渠道服务…</span>
        </div>

        <div v-if="error" class="callout err">
          <AlertCircle :size="14" class="callout-ico" />
          <span>{{ error }}</span>
        </div>
      </div>

      <footer class="mfoot">
        <button type="button" class="ghost-btn" @click="close">{{ failed ? "关闭" : "取消" }}</button>
        <button
          v-if="ask && ask.kind === 'form'"
          type="submit"
          form="channel-ask-form"
          class="primary-btn"
          :disabled="busy"
        >
          {{ busy ? "处理中…" : submitLabel }}
        </button>
        <button
          v-else-if="ask && ask.kind === 'multi_choice'"
          type="button"
          class="primary-btn"
          :disabled="busy || selectedChoices.length === 0"
          @click="submitMultiChoice"
        >
          {{
            busy
              ? "正在添加…"
              : `${submitLabel}（已选 ${selectedChoices.length} 个）`
          }}
        </button>
        <button
          v-else-if="failed"
          type="button"
          class="primary-btn"
          :disabled="busy"
          @click="retry"
        >
          <RefreshCw :size="13" />
          <span>{{ busy ? "重试中…" : "重新尝试" }}</span>
        </button>
      </footer>
    </div>
  </div>
</template>

<style scoped>
.mask {
  position: fixed;
  inset: 0;
  z-index: 65;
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
  width: 440px;
  max-width: calc(100vw - 32px);
  max-height: calc(100vh - 48px);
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
  gap: 12px;
  padding: 0 16px 0 20px;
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
  color: var(--tx);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.mhead-sub {
  font-size: 12px;
  color: var(--faint);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.mclose {
  flex: none;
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

/* 内容区 */
.mbody {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 18px 20px;
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.mbody::-webkit-scrollbar {
  width: 6px;
}

.mbody::-webkit-scrollbar-track {
  background: transparent;
}

.mbody::-webkit-scrollbar-thumb {
  border-radius: 99px;
  background: rgba(255, 255, 255, 0.12);
}

.mbody::-webkit-scrollbar-thumb:hover {
  background: rgba(255, 255, 255, 0.22);
}

/* 提示与报错框 */
.callout {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 10px;
  font-size: 12.5px;
  line-height: 1.5;
  word-break: break-word;
}

.callout-ico {
  flex: none;
  margin-top: 2px;
}

.callout.info {
  border: 1px solid rgba(216, 180, 124, 0.24);
  background: rgba(216, 180, 124, 0.09);
  color: var(--acc-text);
}

.callout.err {
  border: 1px solid rgba(224, 108, 117, 0.32);
  background: rgba(224, 108, 117, 0.11);
  color: #f39ca3;
}

/* 表单 */
.form {
  display: flex;
  flex-direction: column;
  gap: 13px;
}

.captcha-card {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding: 12px;
  border-radius: 12px;
  border: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.025);
}

.captcha-plate {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 120px;
  min-height: 44px;
  padding: 6px 12px;
  border-radius: 10px;
  background: #ffffff;
  box-shadow: 0 2px 10px rgba(0, 0, 0, 0.25);
}

.captcha-plate.clickable {
  cursor: pointer;
}

.captcha-img {
  display: block;
  max-height: 64px;
  max-width: 100%;
  object-fit: contain;
}

.captcha-broken {
  font-size: 12px;
  color: #b91c1c;
}

.captcha-meta {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  flex-wrap: wrap;
}

.captcha-tip {
  font-size: 11.5px;
  color: var(--dim);
}

.captcha-refresh {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 3px 9px;
  border-radius: 999px;
  border: 1px solid rgba(216, 180, 124, 0.4);
  background: rgba(216, 180, 124, 0.08);
  color: var(--acc-text);
  font-family: inherit;
  font-size: 11.5px;
  cursor: pointer;
  transition: background-color 0.15s ease-out, border-color 0.15s ease-out;
}

.captcha-refresh:hover:not(:disabled) {
  background: rgba(216, 180, 124, 0.16);
  border-color: var(--acc);
}

.captcha-refresh:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.field-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.field-label {
  font-size: 12px;
  font-weight: 500;
  color: var(--dim);
}

.code-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.code-row .field-inp {
  flex: 1;
  min-width: 0;
}

.field-inp {
  width: 100%;
  height: 38px;
  padding: 0 12px;
  border: 1px solid var(--line2);
  border-radius: 10px;
  background: rgba(12, 12, 16, 0.85);
  color: var(--tx);
  font-family: inherit;
  font-size: 13px;
  outline: none;
  box-sizing: border-box;
  transition: border-color 0.15s ease-out, box-shadow 0.15s ease-out;
}

.field-inp::placeholder {
  color: var(--faint);
}

.field-inp:focus {
  border-color: var(--acc);
  box-shadow: 0 0 0 3px rgba(216, 180, 124, 0.14);
}

.send-btn {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 38px;
  padding: 0 14px;
  border-radius: 10px;
  border: 1px solid rgba(216, 180, 124, 0.55);
  background: rgba(216, 180, 124, 0.1);
  color: var(--acc-text);
  font-family: inherit;
  font-size: 12.5px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color 0.15s ease-out, border-color 0.15s ease-out;
}

.send-btn:hover:not(:disabled) {
  background: rgba(216, 180, 124, 0.18);
  border-color: var(--acc);
}

.send-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

/* 多选小号列表 */
.multi-choices {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.mc-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 0 2px;
}

.mc-count {
  font-size: 12px;
  color: var(--dim);
}

.mc-count b {
  color: var(--acc-text);
  font-weight: 600;
}

.choice-card.multi-item.checked {
  border-color: rgba(216, 180, 124, 0.58);
  background: rgba(216, 180, 124, 0.11);
}

.choice-card.multi-item.disabled {
  opacity: 0.48;
  cursor: not-allowed;
}

.mc-box {
  flex: none;
  width: 18px;
  height: 18px;
  border-radius: 5px;
  border: 1px solid var(--line2);
  background: rgba(12, 12, 16, 0.8);
  display: grid;
  place-items: center;
  color: #17110a;
  transition: background-color 0.14s ease-out, border-color 0.14s ease-out;
}

.mc-box.on {
  border-color: var(--acc);
  background: var(--acc);
}

.mc-hint {
  flex: none;
  padding: 2px 7px;
  border-radius: 999px;
  font-size: 11px;
  color: var(--acc-text);
  background: rgba(216, 180, 124, 0.14);
}

.mc-hint.frozen {
  color: #f39ca3;
  background: rgba(224, 108, 117, 0.14);
}

/* 选项卡片（对齐 SettingsPanel .shell-card） */
.choices {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.choice-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  width: 100%;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.028);
  color: var(--tx);
  font-family: inherit;
  font-size: 13.5px;
  font-weight: 500;
  text-align: left;
  cursor: pointer;
  transition:
    transform 0.15s ease-out,
    border-color 0.15s ease-out,
    background-color 0.15s ease-out;
}

.choice-card:hover:not(:disabled) {
  transform: translateY(-1px);
  border-color: rgba(216, 180, 124, 0.5);
  background: rgba(216, 180, 124, 0.08);
}

.choice-card:disabled {
  opacity: 0.55;
  cursor: not-allowed;
}

.choice-label {
  flex: 1;
  min-width: 0;
  word-break: break-word;
}

.choice-arrow {
  flex: none;
  color: var(--faint);
  transition: transform 0.15s ease-out, color 0.15s ease-out;
}

.choice-card:hover:not(:disabled) .choice-arrow {
  transform: translateX(2px);
  color: var(--acc-text);
}

/* 滑块风控 */
.slider-frame {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 14px;
  border-radius: 12px;
  border: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.025);
}

.slider-head {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  color: var(--dim);
}

.slider-ico {
  color: var(--acc);
}

.slider-mount {
  width: 320px;
  max-width: 100%;
  min-height: 215px;
  display: flex;
  justify-content: center;
  align-items: flex-start;
  color: #333;
}

/* 二维码扫码区 */
.qr-panel {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
  padding: 14px 12px 6px;
}

.qr-plate {
  display: grid;
  place-items: center;
  padding: 12px;
  border-radius: 14px;
  background: #ffffff;
  box-shadow: 0 8px 28px rgba(0, 0, 0, 0.35);
}

.qr-img {
  display: block;
  width: 204px;
  height: 204px;
  object-fit: contain;
}

.qr-guide {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 500;
  color: var(--tx);
}

.qr-guide-ico {
  color: var(--acc);
}

.qr-status {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 4px 10px;
  border-radius: 99px;
  border: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.03);
  font-size: 11.5px;
  color: var(--dim);
}

.live-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--acc);
  box-shadow: 0 0 0 0 rgba(216, 180, 124, 0.6);
  animation: pulse 1.6s infinite ease-out;
}

@keyframes pulse {
  0% {
    box-shadow: 0 0 0 0 rgba(216, 180, 124, 0.55);
  }
  70% {
    box-shadow: 0 0 0 6px rgba(216, 180, 124, 0);
  }
  100% {
    box-shadow: 0 0 0 0 rgba(216, 180, 124, 0);
  }
}

/* 等待态 */
.waiting {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 26px 0;
}

.wait-dots {
  display: flex;
  gap: 6px;
}

.dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--acc);
  animation: blink 1.2s infinite ease-in-out;
}

.dot:nth-child(2) {
  animation-delay: 0.2s;
}

.dot:nth-child(3) {
  animation-delay: 0.4s;
}

.wait-text {
  font-size: 12px;
  color: var(--dim);
}

@keyframes blink {
  0%,
  80%,
  100% {
    opacity: 0.25;
  }
  40% {
    opacity: 1;
  }
}

/* 底栏按钮 */
.mfoot {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 10px;
  padding: 13px 20px;
  border-top: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.018);
}

.ghost-btn,
.primary-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 36px;
  border-radius: 9px;
  font-family: inherit;
  font-size: 13px;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color 0.15s ease-out,
    border-color 0.15s ease-out,
    color 0.15s ease-out,
    filter 0.15s ease-out,
    transform 0.15s ease-out;
}

.ghost-btn {
  padding: 0 16px;
  border: 1px solid var(--line2);
  background: rgba(255, 255, 255, 0.035);
  color: var(--dim);
  font-weight: 500;
}

.ghost-btn:hover {
  background: rgba(255, 255, 255, 0.08);
  border-color: rgba(255, 255, 255, 0.22);
  color: var(--tx);
}

.primary-btn {
  padding: 0 20px;
  border: 0;
  background: linear-gradient(135deg, #e5c38b 0%, #c99f62 100%);
  color: var(--on);
  font-weight: 700;
  box-shadow: 0 2px 10px rgba(216, 180, 124, 0.22);
}

.primary-btn:hover:not(:disabled) {
  filter: brightness(1.06);
  transform: translateY(-0.5px);
}

.primary-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
  box-shadow: none;
}

@media (max-width: 520px) {
  .mhead-sub {
    display: none;
  }
}
</style>
