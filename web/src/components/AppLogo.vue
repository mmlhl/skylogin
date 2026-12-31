<!-- @summary SkyLogin 品牌星翼几何矢量徽标组件（暖琥珀金与暗夜底色，支持徽章与纯图形两种形态） -->
<script setup lang="ts">
import { computed, useId } from "vue";

withDefaults(
  defineProps<{
    size?: number;
    variant?: "mark" | "badge";
  }>(),
  {
    size: 20,
    variant: "badge",
  }
);

// 为内联 SVG 渐变生成实例级唯一 ID，避免同一页面多处复用时相互覆盖
const uid = useId();
const bgId = computed(() => `skylogin-bg-${uid}`);
const rimId = computed(() => `skylogin-rim-${uid}`);
const starId = computed(() => `skylogin-star-${uid}`);
const wingId = computed(() => `skylogin-wing-${uid}`);
</script>

<template>
  <svg
    class="app-logo"
    :width="size"
    :height="size"
    viewBox="0 0 512 512"
    fill="none"
    aria-hidden="true"
  >
    <defs>
      <!-- 暗夜底板渐变：贴合主界面 #0b0b0d 与容器 #101012 深色基底 -->
      <linearGradient :id="bgId" x1="64" y1="36" x2="448" y2="476" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#1b1b21" />
        <stop offset="100%" stop-color="#0b0b0d" />
      </linearGradient>
      <!-- 暖琥珀金描边光环 -->
      <linearGradient :id="rimId" x1="64" y1="32" x2="448" y2="480" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#f2dab0" stop-opacity="0.46" />
        <stop offset="100%" stop-color="#b48a4e" stop-opacity="0.24" />
      </linearGradient>
      <!-- 星芒主体暖琥珀金渐变 -->
      <linearGradient :id="starId" x1="256" y1="88" x2="256" y2="296" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#fff4db" />
        <stop offset="52%" stop-color="#e7c993" />
        <stop offset="100%" stop-color="#d8b47c" />
      </linearGradient>
      <!-- 双翼折面琥珀金渐变 -->
      <linearGradient :id="wingId" x1="256" y1="224" x2="256" y2="412" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#e8c891" />
        <stop offset="100%" stop-color="#b6894a" />
      </linearGradient>
    </defs>

    <!-- 圆角暗夜底板（badge 模式） -->
    <template v-if="variant === 'badge'">
      <rect x="24" y="24" width="464" height="464" rx="112" :fill="`url(#${bgId})`" />
      <rect x="30" y="30" width="452" height="452" rx="106" :stroke="`url(#${rimId})`" stroke-width="6" />
    </template>

    <!-- 星翼几何主图形（mark 模式适当放大居中，确保 14px~18px 小尺寸下清晰锐利） -->
    <g :transform="variant === 'mark' ? 'translate(-78 -72) scale(1.3)' : undefined">
      <path
        d="M256 92 C266 156 286 178 344 192 C286 206 266 228 256 292 C246 228 226 206 168 192 C226 178 246 156 256 92 Z"
        :fill="`url(#${starId})`"
      />
      <path
        d="M104 236 C136 248 184 282 232 346 L232 406 C174 358 124 304 104 236 Z"
        :fill="`url(#${wingId})`"
      />
      <path
        d="M408 236 C376 248 328 282 280 346 L280 406 C338 358 388 304 408 236 Z"
        :fill="`url(#${wingId})`"
      />
      <path d="M256 356 L276 386 L256 416 L236 386 Z" fill="#efd5a6" />
    </g>
  </svg>
</template>

<style scoped>
.app-logo {
  display: inline-block;
  flex-shrink: 0;
  vertical-align: middle;
}
</style>
