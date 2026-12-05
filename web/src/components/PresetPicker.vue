<script setup lang="ts">
/**
 * 预设选择器：5 套预设（auto / top / right / dual / grid）+ 自定义，共 6 张卡片。
 *
 * 每张卡片里画一张示意缩略图：用 presetRects 按「当前窗口数 + 可排区域 + 边框」
 * 真求解一遍，把每个窗口画成小色块（主位高亮、顶栏一排、右栏一列）——
 * 窗口数量变了缩略图跟着变，直观表达「按数量给不同排法」。
 * custom 没有固定几何，画一个「记忆 / 记住当前排列」的占位图标。
 */
import { computed } from "vue";
import { Bookmark } from "lucide-vue-next";
import {
  DOCK_CHROME,
  FREE_CHROME,
  PRESET_META,
  presetRects,
  type PresetId,
} from "../dock/presetLayout";

const props = withDefaults(
  defineProps<{
    modelValue: PresetId;
    /** 窗口数；≤0 时缩略图按 4 个窗口画并标「示例」 */
    count: number;
    /** dock = 容器内（DOCK_CHROME） / free = 独立小窗（FREE_CHROME） */
    chrome?: "dock" | "free";
    /** 可排区域宽（容器传 w−2，独立小窗传工作区宽） */
    areaW?: number;
    /** 可排区域高（容器传 h−36，独立小窗传工作区高） */
    areaH?: number;
    primaryKeys?: string[];
  }>(),
  { chrome: "free", areaW: 2532, areaH: 1310, primaryKeys: () => [] },
);

const emit = defineEmits<{ "update:modelValue": [v: PresetId] }>();

const ORDER: readonly PresetId[] = ["auto", "top", "right", "dual", "grid", "custom"];

type PresetRectsPreset = Parameters<typeof presetRects>[0];

const chromeOf = computed(() => (props.chrome === "dock" ? DOCK_CHROME : FREE_CHROME));
const areaW = computed(() => Math.max(1, props.areaW));
const areaH = computed(() => Math.max(1, props.areaH));

const shownCount = computed(() => Math.max(1, Math.floor(Number(props.count) || 0)));
const isSample = computed(() => !(Number(props.count) > 0));

/** 缩略图用的示意账号键；主位缺省 = 第一个键 */
const sampleKeys = computed(() =>
  Array.from({ length: shownCount.value }, (_, i) => `w${i + 1}`),
);

interface ThumbCell {
  key: string;
  x: number;
  y: number;
  w: number;
  h: number;
  primary: boolean;
  zone: "center" | "top" | "right";
}

function thumbCells(p: PresetId): ThumbCell[] {
  if (p === "custom") return [];
  const items = presetRects(
    p as PresetRectsPreset,
    sampleKeys.value,
    areaW.value,
    areaH.value,
    chromeOf.value,
    props.primaryKeys,
  );
  const pk = props.primaryKeys ?? [];
  return items.map((it) => ({
    key: it.key,
    x: it.rect.x,
    y: it.rect.y,
    w: it.rect.w,
    h: it.rect.h,
    primary: pk.includes(it.key) || (!pk.length && it.key === sampleKeys.value[0]),
    zone: it.zone,
  }));
}

function cellStyle(c: ThumbCell) {
  return {
    left: `${(c.x / areaW.value) * 100}%`,
    top: `${(c.y / areaH.value) * 100}%`,
    width: `${(c.w / areaW.value) * 100}%`,
    height: `${(c.h / areaH.value) * 100}%`,
  };
}
</script>

<template>
  <div class="preset-picker" role="radiogroup" aria-label="布局预设">
    <button
      v-for="p in ORDER"
      :key="p"
      type="button"
      role="radio"
      :aria-checked="modelValue === p"
      class="preset-card"
      :class="{ on: modelValue === p }"
      :title="`${PRESET_META[p].label} — ${PRESET_META[p].tagline}`"
      @click="emit('update:modelValue', p)"
    >
      <span v-if="isSample && p !== 'custom'" class="preset-sample-badge">示例</span>
      <span class="preset-thumb" :style="{ aspectRatio: `${areaW} / ${areaH}` }">
        <template v-if="p === 'custom'">
          <span class="preset-custom-hint">
            <Bookmark :size="14" />
            <i>记忆当前排列</i>
          </span>
        </template>
        <template v-else>
          <i
            v-for="c in thumbCells(p)"
            :key="c.key"
            class="preset-cell"
            :class="{ primary: c.primary, [`z-${c.zone}`]: true }"
            :style="cellStyle(c)"
          />
        </template>
      </span>
      <b>{{ PRESET_META[p].label }}</b>
      <small>{{ PRESET_META[p].tagline }}</small>
    </button>
  </div>
</template>

<style scoped>
.preset-picker {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
  gap: 8px;
  margin-bottom: 10px;
}
.preset-card {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 8px;
  border: 1px solid var(--line2, rgba(255, 255, 255, 0.12));
  border-radius: 7px;
  background: var(--s1, rgba(255, 255, 255, 0.04));
  color: var(--dim, rgba(255, 255, 255, 0.6));
  text-align: left;
  cursor: pointer;
}
.preset-card:hover {
  border-color: rgba(216, 180, 124, 0.45);
}
.preset-card.on {
  border-color: var(--acc, #d8b47c);
  background: rgba(216, 180, 124, 0.09);
}
.preset-card.on b {
  color: var(--acc, #e3c28a);
}
.preset-card b {
  font-size: 12px;
  color: var(--tx, rgba(255, 255, 255, 0.9));
}
.preset-card small {
  font-size: 11px;
  line-height: 1.3;
  color: var(--faint, rgba(255, 255, 255, 0.42));
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.preset-sample-badge {
  position: absolute;
  top: 4px;
  right: 6px;
  z-index: 2;
  font-size: 10px;
  line-height: 1;
  padding: 2px 5px;
  border-radius: 4px;
  background: rgba(216, 180, 124, 0.2);
  color: var(--acc, #e3c28a);
}
.preset-thumb {
  position: relative;
  display: block;
  width: 100%;
  border-radius: 4px;
  background: linear-gradient(180deg, #101116 0%, #090a0d 100%);
  border: 1px solid var(--line, rgba(255, 255, 255, 0.1));
  overflow: hidden;
}
.preset-cell {
  position: absolute;
  box-sizing: border-box;
  border-radius: 2px;
  background: rgba(165, 180, 204, 0.16);
  border: 1px solid rgba(195, 210, 232, 0.3);
}
.preset-cell.z-top,
.preset-cell.z-right {
  background: rgba(142, 168, 204, 0.1);
  border-color: rgba(165, 186, 214, 0.24);
}
.preset-cell.primary {
  background: linear-gradient(
    135deg,
    rgba(227, 194, 138, 0.38) 0%,
    rgba(216, 180, 124, 0.14) 100%
  );
  border-color: rgba(227, 194, 138, 0.85);
}
.preset-custom-hint {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 4px;
  color: var(--faint, rgba(255, 255, 255, 0.42));
}
.preset-custom-hint i {
  font-style: normal;
  font-size: 10px;
}
</style>
