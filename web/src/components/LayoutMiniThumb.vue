<script setup lang="ts">
/**
 * 布局缩略图：把 Compose 模板 / 聚合容器在 1920×1080 基准工作区上求一遍解，
 * 画成一眼能认出「哪块是主位、辅位怎么切」的小图。
 *
 * 为什么固定用 1920×1080 这套虚拟坐标：缩略图要表达的是「相对分配关系」，
 * 不是真实像素。真实分辨率每台机器都不一样，若跟着真实值算，同一个模板在
 * 不同机器上会长得完全不同，用户就没法靠小图认模板了。
 */
import { computed } from "vue";
import { Star } from "lucide-vue-next";
import {
  solveComposeLayout,
  solveDocksLayout,
  type DockContainerConfig,
  type Rect,
  type SolvedWindowRect,
} from "../layout/composeLayout";
import {
  DOCK_CHROME,
  FREE_CHROME,
  normalizePresetId,
  presetRects,
  workspaceRects,
  type PresetId,
} from "../dock/presetLayout";

const props = defineProps<{
  /** Compose DSL；给了 preset 时可省 */
  dsl?: string;
  count: number;
  cols?: number;
  rows?: number;
  aspect?: string;
  primaryAspect?: string;
  auxAspect?: string;
  docks?: DockContainerConfig[];
  active?: boolean;
  /** 布局预设：内置预设直接按 presetRects 画；custom + layoutJson 走 workspaceRects */
  preset?: PresetId;
  /** 预设几何用的边框口径：dock = 容器内 / free = 独立小窗（默认） */
  chrome?: "dock" | "free";
  /** custom 预设记住的手动排列（DockWorkspaceState JSON） */
  layoutJson?: string;
  /** 预设模式的主位键；缺省 = 第一个窗口 */
  primaryKeys?: string[];
}>();

/** 基准虚拟工作区：所有百分比都相对它换算 */
const BASE_W = 1920;
const BASE_H = 1080;
const BASE: Rect = { x: 0, y: 0, w: BASE_W, h: BASE_H };

/** 缩略图不画标题栏，外框内缩设为 0，色块才能撑满、边界差异看得清 */
const NO_INSETS = { left: 0, top: 0, right: 0, bottom: 0 };

/** 账号数为 0 时按 8 个示意：直接展现监控墙与 L 形满屏全貌 */
const shown = computed(() => {
  const n = Math.floor(Number(props.count) || 0);
  return n > 0 ? n : 8;
});

/** 有容器配置时走多容器求解，否则走单画布求解 */
const useDocks = computed(() => !!props.docks && props.docks.length > 0);

/**
 * 预设模式：内置预设 → presetRects 直接画（主位 = primaryKeys[0] / 第一个窗口）；
 * custom + layoutJson → workspaceRects 还原手动排列；
 * custom 无 layoutJson → 不画（回落 Compose / 空白）。
 */
const presetCells = computed<{ key: string; rect: Rect; primary: boolean }[]>(() => {
  const p = normalizePresetId(props.preset);
  if (!props.preset) return [];
  const keys = accounts.value.map((a) => a.accountKey);
  const pk = props.primaryKeys ?? [];
  const chrome = props.chrome === "dock" ? DOCK_CHROME : FREE_CHROME;
  if (p === "custom") {
    if (!props.layoutJson) return [];
    try {
      const ws = JSON.parse(props.layoutJson) as Parameters<typeof workspaceRects>[0];
      const solved = workspaceRects(ws, BASE_W, BASE_H, chrome);
      return keys
        .filter((k) => solved[k])
        .map((k, i) => ({
          key: k,
          rect: solved[k],
          primary: pk.includes(k) || (!pk.length && i === 0),
        }));
    } catch {
      return [];
    }
  }
  return presetRects(p, keys, BASE_W, BASE_H, chrome, pk).map((it, i) => ({
    key: it.key,
    rect: it.rect,
    primary: pk.includes(it.key) || (!pk.length && i === 0),
  }));
});

/**
 * 假账号：求解器只认 accountKey。
 * 容器模式下必须沿用容器里真实勾过的键，否则绑定不上、容器内部会全空；
 * 不足 count 个时补一批占位键，让「还没勾账号」的容器也能看出内部结构。
 */
const accounts = computed(() => {
  const keys = new Set<string>();
  if (useDocks.value)
    for (const d of props.docks ?? [])
      for (const k of d.accountKeys ?? []) keys.add(k);
  for (let i = 1; keys.size < shown.value; i++) keys.add(`slot-${i}`);
  return [...keys].map((k) => ({ accountKey: k, name: k }));
});

/**
 * 求解结果归一化成数组。
 * 求解器可能直接返回窗口数组，也可能包一层 { windows } 或带 error，
 * 这里不写死形态：并行开发期间接口细节还在变，写死会连带把缩略图弄崩。
 */
function windowsOf(res: unknown): SolvedWindowRect[] {
  if (Array.isArray(res)) return res as SolvedWindowRect[];
  const box = res as { windows?: SolvedWindowRect[] } | null | undefined;
  return box?.windows ?? [];
}

/** 单画布模板的求解结果（给了内置预设或 layoutJson 时让位给 presetCells） */
const winViews = computed<SolvedWindowRect[]>(() => {
  if (useDocks.value || !props.dsl || presetCells.value.length) return [];
  const res = solveComposeLayout({
    dsl: props.dsl,
    accounts: accounts.value,
    workArea: BASE,
    colsOverride: props.cols,
    rowsOverride: props.rows,
    aspectOverride: props.aspect,
    primaryAspect: props.primaryAspect || "16:9",
    auxAspect: props.auxAspect || "fill",
    frameInsets: NO_INSETS,
  });
  return windowsOf(res);
});

/** 等比缩放 + 平移一个矩形 */
function fitRect(r: Rect, k: number, dx: number, dy: number): Rect {
  return { x: r.x * k + dx, y: r.y * k + dy, w: r.w * k, h: r.h * k };
}

/**
 * 聚合容器模式的求解结果（容器外壳 + 内部窗格），已缩放进基准画布。
 * 容器坐标是真实像素（副屏可能在 x=2560 那么远），直接按基准画布画会被裁掉，
 * 所以先取所有容器的外接框，再整体等比缩放到画布中央。
 */
const dockViews = computed(() => {
  if (!useDocks.value) return [];
  const raw = solveDocksLayout(props.docks ?? [], accounts.value, BASE);
  if (!raw.length) return [];
  const left = Math.min(...raw.map((d) => d.outerRect.x));
  const top = Math.min(...raw.map((d) => d.outerRect.y));
  const right = Math.max(...raw.map((d) => d.outerRect.x + d.outerRect.w));
  const bottom = Math.max(...raw.map((d) => d.outerRect.y + d.outerRect.h));
  const boxW = Math.max(1, right - left);
  const boxH = Math.max(1, bottom - top);
  const k = Math.min(BASE_W / boxW, BASE_H / boxH);
  const dx = (BASE_W - boxW * k) / 2 - left * k;
  const dy = (BASE_H - boxH * k) / 2 - top * k;
  return raw.map((d) => ({
    dock: d.dock,
    windows: d.windows,
    outerRect: fitRect(d.outerRect, k, dx, dy),
    contentRect: fitRect(d.contentRect, k, dx, dy),
    // 子窗格按比例定位，比例在等比缩放下不变，所以用未缩放的内容区算即可
    rawContent: d.contentRect,
  }));
});

/** 换算成父容器的百分比，父容器尺寸怎么变都不会跑位 */
const pct = (v: number, total: number) => `${(v / (total || 1)) * 100}%`;

/** 相对基准画布的定位样式 */
function rectStyle(r: Rect) {
  return {
    left: pct(r.x, BASE_W),
    top: pct(r.y, BASE_H),
    width: pct(r.w, BASE_W),
    height: pct(r.h, BASE_H),
  };
}

/** 容器内部窗格：相对容器「内容区」定位，而不是相对整张画布 */
function innerStyle(w: SolvedWindowRect, content: Rect) {
  return {
    left: pct(w.x - content.x, content.w),
    top: pct(w.y - content.y, content.h),
    width: pct(w.w, content.w),
    height: pct(w.h, content.h),
  };
}

/** 内容区相对容器外壳的位置（让容器顶条占掉该占的高度） */
function contentStyle(outer: Rect, content: Rect) {
  return {
    left: pct(content.x - outer.x, outer.w),
    top: pct(content.y - outer.y, outer.h),
    width: pct(content.w, outer.w),
    height: pct(content.h, outer.h),
  };
}
</script>

<template>
  <div class="thumb" :class="{ active: props.active }">
    <div class="thumb-stage">
      <!-- 预设模式：直接按 presetRects / workspaceRects 画 -->
      <template v-if="presetCells.length">
        <span
          v-for="c in presetCells"
          :key="c.key"
          class="cell"
          :class="{ primary: c.primary }"
          :style="rectStyle(c.rect)"
        >
          <Star v-if="c.primary" class="star" :size="7" :stroke-width="2.4" />
        </span>
      </template>

      <!-- 聚合容器模式：先画容器外壳，再在里面画子窗格 -->
      <template v-else-if="useDocks">
        <div
          v-for="d in dockViews"
          :key="d.dock.id"
          class="dock"
          :style="rectStyle(d.outerRect)"
        >
          <span class="dock-bar" :title="d.dock.name" />
          <div class="dock-body" :style="contentStyle(d.outerRect, d.contentRect)">
            <i
              v-for="w in d.windows"
              :key="w.accountKey"
              class="cell"
              :class="{ primary: w.isPrimary }"
              :style="innerStyle(w, d.rawContent)"
            />
          </div>
        </div>
      </template>

      <!-- 独立窗口模式：一块格子代表一个游戏窗口 -->
      <template v-else>
        <span
          v-for="r in winViews"
          :key="r.accountKey"
          class="cell"
          :class="{ primary: r.isPrimary }"
          :style="rectStyle(r)"
        >
          <Star v-if="r.isPrimary" class="star" :size="7" :stroke-width="2.4" />
        </span>
      </template>
    </div>
  </div>
</template>

<style scoped>
.thumb {
  position: relative;
  width: 100%;
  box-sizing: border-box;
  padding: 4px;
  aspect-ratio: 16 / 9;
  border-radius: 5px;
  background: linear-gradient(180deg, #101116 0%, #090a0d 100%);
  border: 1px solid var(--line, rgba(255, 255, 255, 0.1));
  overflow: hidden;
}
.thumb-stage {
  position: relative;
  width: 100%;
  height: 100%;
}

/* 选中态：只加一圈暖金描边，不改变内部几何，缩略图之间还能横着比 */
.thumb.active {
  border-color: rgba(227, 194, 138, 0.65);
  box-shadow: 0 0 0 1px rgba(227, 194, 138, 0.3);
}

/* 普通辅位：柔和冷灰蓝半透，边界清晰且不抢主位视线 */
.cell {
  position: absolute;
  box-sizing: border-box;
  border-radius: 2px;
  background: rgba(165, 180, 204, 0.14);
  border: 1px solid rgba(195, 210, 232, 0.28);
}

/* 主位：暖琥珀金渐变 + 亮金描边，导播台主控质感 */
.cell.primary {
  background: linear-gradient(
    135deg,
    rgba(227, 194, 138, 0.36) 0%,
    rgba(216, 180, 124, 0.14) 100%
  );
  border-color: rgba(227, 194, 138, 0.85);
}

.star {
  position: absolute;
  top: 2px;
  right: 2px;
  color: var(--acc, #e3c28a);
  fill: rgba(227, 194, 138, 0.92);
}

/* 容器外壳：比子窗格更硬的边界 + 一条淡淡的金色顶条，表示它是被包起来的一组 */
.dock {
  position: absolute;
  box-sizing: border-box;
  border-radius: 3px;
  border: 1px solid rgba(216, 180, 124, 0.45);
  background: rgba(216, 180, 124, 0.06);
}

/* 容器顶条：缩略图尺寸下字看不清，所以只留一条金边，名字挂在 title 上 */
.dock-bar {
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  height: 3px;
  background: rgba(216, 180, 124, 0.45);
  border-radius: 2px 2px 0 0;
}

.dock-body {
  position: absolute;
}
</style>
