<!-- @summary 国服 7 大登录渠道与别名内联矢量徽标组件（支持单色继承与暗夜低饱和品牌着色） -->
<script setup lang="ts">
import { computed } from "vue";

const props = withDefaults(
  defineProps<{
    channel: string;
    size?: number;
    tinted?: boolean;
  }>(),
  {
    size: 14,
    tinted: false,
  }
);

// 归一化渠道标识，兼容前端别名与服务端登录渠道字面量
const canonicalChannel = computed(() => {
  const raw = (props.channel || "").trim().toLowerCase();
  switch (raw) {
    case "netease":
    case "official":
    case "mpay":
      return "netease";
    case "huawei":
      return "huawei";
    case "vivo":
    case "nearme_vivo":
      return "vivo";
    case "m4399":
    case "4399":
    case "4399com":
      return "m4399";
    case "bilibili":
    case "bili":
    case "bilibili_sdk":
      return "bilibili";
    case "uc":
    case "uc_platform":
    case "jiuyou":
      return "uc_platform";
    case "myapp":
    case "qq":
    case "ysdk":
      return "myapp";
    default:
      return raw;
  }
});

// 暗夜主题克制低饱和品牌色：清晰可辨且不刺眼
const brandColor = computed(() => {
  if (!props.tinted) return "currentColor";
  switch (canonicalChannel.value) {
    case "netease":
      return "#e28473";
    case "huawei":
      return "#e27d7d";
    case "vivo":
      return "#7caef2";
    case "m4399":
      return "#e49b5c";
    case "bilibili":
      return "#7bc2eb";
    case "uc_platform":
      return "#e8b45a";
    case "myapp":
      return "#75a9eb";
    default:
      return "currentColor";
  }
});
</script>

<template>
  <svg
    class="ch-icon"
    :width="size"
    :height="size"
    viewBox="0 0 24 24"
    fill="none"
    :style="{ color: brandColor }"
    aria-hidden="true"
  >
    <!-- 网易官服：简洁菱形外框 + 中心星印徽标 -->
    <template v-if="canonicalChannel === 'netease'">
      <path
        d="M12 2.8 21.2 12 12 21.2 2.8 12Z"
        stroke="currentColor"
        stroke-width="1.8"
        stroke-linejoin="round"
      />
      <path
        fill="currentColor"
        d="M12 7.2C12.5 10.2 13.8 11.5 16.8 12 13.8 12.5 12.5 13.8 12 16.8 11.5 13.8 10.2 12.5 7.2 12 10.2 11.5 11.5 10.2 12 7.2Z"
      />
    </template>

    <!-- 华为渠道：经典八瓣放射扇形花徽 -->
    <template v-else-if="canonicalChannel === 'huawei'">
      <g fill="currentColor">
        <path d="M11.45 14.3 9.7 5.2c-.12-.68.42-1.2 1.02-1.2.58 0 1.08.45 1.15 1.08l.02 9.22h-.44Z" />
        <path d="M12.55 14.3 14.3 5.2c.12-.68-.42-1.2-1.02-1.2-.58 0-1.08.45-1.15 1.08l-.02 9.22h.44Z" />
        <path d="M10.72 14.8 5.42 7.82c-.4-.53-.2-1.28.38-1.54.52-.23 1.16-.04 1.5.46l3.82 7.72-.4.34Z" />
        <path d="M13.28 14.8 18.58 7.82c.4-.53.2-1.28-.38-1.54-.52-.23-1.16-.04-1.5.46l-3.82 7.72.4.34Z" />
        <path d="M10.1 15.62 2.86 12.1c-.56-.28-.76-.98-.42-1.5.3-.47.92-.64 1.44-.38l6.48 4.92-.26.48Z" />
        <path d="M13.9 15.62 21.14 12.1c.56-.28.76-.98.42-1.5-.3-.47-.92-.64-1.44-.38l-6.48 4.92.26.48Z" />
        <path d="M9.75 16.65 2.7 16.4c-.58-.02-1.04-.5-1.02-1.08.02-.54.44-.96.98-.98l7.2 1.82-.11.49Z" />
        <path d="M14.25 16.65 21.3 16.4c.58-.02 1.04-.5 1.02-1.08-.02-.54-.44-.96-.98-.98l-7.2 1.82.11.49Z" />
      </g>
    </template>

    <!-- vivo 渠道：简洁对称几何 V 徽标 -->
    <template v-else-if="canonicalChannel === 'vivo'">
      <path
        fill="currentColor"
        d="M4.2 5.6h3.15l4.65 9.55L16.65 5.6h3.15l-6.18 11.95a1.82 1.82 0 0 1-3.24 0L4.2 5.6Z"
      />
    </template>

    <!-- 4399 渠道：圆角方形框内几何 4 徽标 -->
    <template v-else-if="canonicalChannel === 'm4399'">
      <rect
        x="3.2"
        y="3.2"
        width="17.6"
        height="17.6"
        rx="4.8"
        stroke="currentColor"
        stroke-width="1.8"
      />
      <path
        d="M13.6 7.5v9M13.6 7.5 8.2 13.6h7.6"
        stroke="currentColor"
        stroke-width="1.9"
        stroke-linecap="round"
        stroke-linejoin="round"
      />
    </template>

    <!-- B站渠道：经典双天线小电视轮廓标 -->
    <template v-else-if="canonicalChannel === 'bilibili'">
      <path
        d="M8.2 4.2 10.6 7M15.8 4.2 13.4 7"
        stroke="currentColor"
        stroke-width="1.75"
        stroke-linecap="round"
      />
      <rect
        x="3.5"
        y="7"
        width="17"
        height="12.5"
        rx="3.2"
        stroke="currentColor"
        stroke-width="1.75"
      />
      <path
        d="M8.6 11.8v2.6M15.4 11.8v2.6"
        stroke="currentColor"
        stroke-width="1.9"
        stroke-linecap="round"
      />
    </template>

    <!-- 九游（UC）渠道：开放星轨环与几何 U 核心 -->
    <template v-else-if="canonicalChannel === 'uc_platform'">
      <path
        d="M19.5 11.2A7.6 7.6 0 1 1 15.2 4.8"
        stroke="currentColor"
        stroke-width="1.85"
        stroke-linecap="round"
      />
      <path
        d="M9 8.8v4.1a3 3 0 0 0 6 0V8.8"
        stroke="currentColor"
        stroke-width="1.9"
        stroke-linecap="round"
      />
      <circle cx="18.2" cy="6.6" r="1.4" fill="currentColor" />
    </template>

    <!-- 应用宝渠道：折角应用卡片与核心三角标识 -->
    <template v-else-if="canonicalChannel === 'myapp'">
      <path
        d="M6.5 3.5h8l5 5v10a2 2 0 0 1-2 2h-11a2 2 0 0 1-2-2v-13a2 2 0 0 1 2-2Z"
        stroke="currentColor"
        stroke-width="1.75"
        stroke-linejoin="round"
      />
      <path
        d="M14.3 3.5v4.2a1 1 0 0 0 1 1h4.2"
        stroke="currentColor"
        stroke-width="1.65"
        stroke-linejoin="round"
      />
      <path
        fill="currentColor"
        d="M10.2 11.4l4.2 2.5-4.2 2.5v-5Z"
      />
    </template>

    <!-- 未知渠道兜底：简洁双层菱形几何标 -->
    <template v-else>
      <path
        d="M12 3.5 20.5 12 12 20.5 3.5 12Z"
        stroke="currentColor"
        stroke-width="1.8"
        stroke-linejoin="round"
      />
      <path
        fill="currentColor"
        d="M12 9 15 12 12 15 9 12Z"
      />
    </template>
  </svg>
</template>

<style scoped>
.ch-icon {
  display: inline-block;
  flex-shrink: 0;
  vertical-align: middle;
}
</style>
