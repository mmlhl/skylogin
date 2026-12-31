<script setup lang="ts">
/**
 * 自绘标题栏。
 *
 * 为什么需要它：窗口去掉了系统标题栏（见 internal/win/window.go 的
 * MakeBorderless），因为系统标题栏的深浅由 DWM 决定，浅色主题下强制的
 * 深色会在拖动时被冲掉、标题栏反白。自己画就没有这个问题。
 *
 * 拖动不能靠 CSS：WebView2 的客户区被 Chromium 吃掉鼠标事件，页面里的
 * 拖拽不会变成窗口拖动，所以 mousedown 时要让 Go 那边补一次
 * WM_NCLBUTTONDOWN（HTCAPTION），由系统接管拖动循环。
 */
import { computed, onMounted, onUnmounted } from "vue";
import { Minus, Square, Copy, X } from "lucide-vue-next";
import AppLogo from "./AppLogo.vue";
import { api } from "../api/client";
import { state } from "../composables/useAppState";

/** 与后端主窗口同步最大化状态，驱动图标及边缘缩放热区显隐。 */
const zoomed = computed(() => Boolean(state.windowZoomed));

let resizeTimer: number | undefined;
let maxFallbackTimer: number | undefined;

async function syncZoomed() {
  try {
    const r = await api.windowState();
    if (typeof r.zoomed === "boolean") {
      state.windowZoomed = r.zoomed;
    }
  } catch {
    // 忽略瞬时网络/关闭期间错误
  }
}

function onWindowResize() {
  if (resizeTimer !== undefined) window.clearTimeout(resizeTimer);
  resizeTimer = window.setTimeout(() => {
    resizeTimer = undefined;
    void syncZoomed();
  }, 60);
}

onMounted(() => {
  void syncZoomed();
  window.addEventListener("resize", onWindowResize);
});

onUnmounted(() => {
  window.removeEventListener("resize", onWindowResize);
  if (resizeTimer !== undefined) {
    window.clearTimeout(resizeTimer);
    resizeTimer = undefined;
  }
  if (maxFallbackTimer !== undefined) {
    window.clearTimeout(maxFallbackTimer);
    maxFallbackTimer = undefined;
  }
});

function onDragStart(e: MouseEvent) {
  // 只响应左键；点在窗口按钮上时不启动拖动（否则点最小化会先抖一下）
  if (e.button !== 0) return;
  if ((e.target as HTMLElement).closest("button")) return;
  // 阻止默认选区行为并清理已选内容，防止拖拽标题栏时误选页面文字
  e.preventDefault();
  window.getSelection()?.removeAllRanges();
  void api.windowDrag();
}

function onDblClick(e: MouseEvent) {
  if ((e.target as HTMLElement).closest("button")) return;
  // 阻止双击标题栏时触发文本选中
  e.preventDefault();
  window.getSelection()?.removeAllRanges();
  void toggleMax();
}

async function toggleMax() {
  const r = await api.windowControl("max");
  if (typeof r.zoomed === "boolean") {
    state.windowZoomed = r.zoomed;
  }
  if (maxFallbackTimer !== undefined) window.clearTimeout(maxFallbackTimer);
  maxFallbackTimer = window.setTimeout(() => {
    maxFallbackTimer = undefined;
    void syncZoomed();
  }, 80);
}

function minimize() {
  void api.windowControl("min");
}

function close() {
  void api.windowControl("close");
}
</script>

<template>
  <header class="titlebar" @mousedown="onDragStart" @dblclick="onDblClick">
    <AppLogo class="brand-logo" :size="15" variant="mark" />
    <span class="name">光遇登录器</span>

    <div class="ctl">
      <button class="wbtn" title="最小化" @click="minimize"><Minus :size="14" :stroke-width="1.6" /></button>
      <button class="wbtn" :title="zoomed ? '还原' : '最大化'" @click="toggleMax">
        <Copy v-if="zoomed" :size="13" :stroke-width="1.5" />
        <Square v-else :size="12" :stroke-width="1.6" />
      </button>
      <button class="wbtn close" title="关闭" @click="close"><X :size="14" :stroke-width="1.8" /></button>
    </div>
  </header>
</template>

<style scoped>
.titlebar {
  flex: none;
  height: 36px;
  display: flex;
  align-items: center;
  gap: 8px;
  /* 16px = 界面壳里内容区的左右内边距（.rail 的标题行 padding: 14px 16px），
     标题条的文字与下面界面的内容左边缘对齐 */
  padding-left: 16px;
  background: #0b0b0d;
  border-bottom: 1px solid rgba(255, 255, 255, 0.06);
  user-select: none;
  /* 拖动时不要出现文本选择光标 */
  cursor: default;
}
.brand-logo {
  /* 标题栏图标仅作视觉标识，禁止拦截指针事件以免干扰窗口拖动 */
  pointer-events: none;
}
.name {
  font-size: 12.5px;
  letter-spacing: 0.02em;
  color: #8f8a80;
}
.ctl {
  margin-left: auto;
  display: flex;
  height: 100%;
}
.wbtn {
  width: 46px;
  height: 100%;
  display: grid;
  place-items: center;
  border: 0;
  background: transparent;
  color: #a5a29c;
  cursor: default;
}
.wbtn:hover {
  background: rgba(255, 255, 255, 0.07);
  color: #f4f2ef;
}
.wbtn.close:hover {
  background: #c0392b;
  color: #fff;
}
</style>
