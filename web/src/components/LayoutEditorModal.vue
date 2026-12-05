<script setup lang="ts">
/**
 * 超大 / 全屏精细布局画布弹窗：
 *   - 独立小窗模式：拖拽移动、8 向自由缩放（不设 1024×720/320×180 硬限制）、磁吸对齐参考线、主位星标切换
 *   - 聚合容器模式：直接拖动与缩放多个容器大窗，右侧可切屏幕与分配成员、切换容器内部模板
 *   - 支持内嵌 Compose 代码抽屉，改代码毫秒级驱动中央画布预览
 */
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import {
  Code2,
  Crosshair,
  Lock,
  Magnet,
  Maximize2,
  Minimize2,
  RotateCcw,
  Star,
  X,
} from "lucide-vue-next";
import {
  BUILTIN_TEMPLATES,
  solveComposeLayout,
  solveDocksLayout,
  updateComposeSplitWeight,
  type ComposeTemplate,
  type LayoutSplitter,
  type Rect,
  type SolvedDock,
} from "../layout/composeLayout";
import type { DockContainerConfig } from "../shellkit/contract";
import {
  DOCK_CHROME,
  FREE_CHROME,
  normalizePresetId,
  presetRects,
  workspaceRects,
  type PresetId,
} from "../dock/presetLayout";
import ComposeCodeDrawer from "./ComposeCodeDrawer.vue";
import PresetPicker from "./PresetPicker.vue";

export interface EditorAccountInput {
  accountKey: string;
  name: string;
  hasRect?: boolean;
  x: number;
  y: number;
  w: number;
  h: number;
  zOrder?: number;
}

interface LocalWinRect {
  accountKey: string;
  name: string;
  x: number;
  y: number;
  w: number;
  h: number;
  zOrder: number;
}

type ResizeDir = "n" | "s" | "e" | "w" | "nw" | "ne" | "sw" | "se";

const props = defineProps<{
  open: boolean;
  groupName: string;
  windowMode: "free" | "native";
  containerMode: "independent" | "dock";
  screenW: number;
  screenH: number;
  workArea: { x: number; y: number; w: number; h: number };
  accounts: EditorAccountInput[];
  primaryKeys: string[];
  /** 布局预设（5 套内置 + custom）；缺省 = auto */
  preset?: PresetId;
  templateId: string;
  composeDsl: string;
  cols: number;
  rows: number;
  aspect: string;
  primaryAspect?: string;
  auxAspect?: string;
  docks: DockContainerConfig[];
  customTemplates: ComposeTemplate[];
}>();

const emit = defineEmits<{
  close: [];
  apply: [
    payload: {
      preset: PresetId;
      templateId: string;
      composeDsl: string;
      primaryKeys: string[];
      rects: { accountKey: string; x: number; y: number; w: number; h: number; zOrder: number }[];
      docks: DockContainerConfig[];
      cols: number;
      rows: number;
      aspect: string;
      primaryAspect: string;
      auxAspect: string;
    },
  ];
  capture: [];
}>();

const MIN_WIN_W = 120;
const MIN_WIN_H = 68;
const MIN_DOCK_W = 240;
const MIN_DOCK_H = 160;
const SNAP_TOL = 8;
const DIRS: ResizeDir[] = ["n", "s", "e", "w", "nw", "ne", "sw", "se"];

const isFullscreen = ref(false);
const snapEnabled = ref(true);
const lock169 = ref(false);
const showCode = ref(false);

const localTplId = ref("");
const localDsl = ref("");
const localCols = ref(0);
const localRows = ref(0);
const localAspect = ref("");
const localPrimaryAspect = ref("16:9");
const localAuxAspect = ref("fill");
const localPrimary = ref<string[]>([]);
const localRects = ref<LocalWinRect[]>([]);
const localSplitters = ref<LayoutSplitter[]>([]);
const manualEdited = ref(false);
const localDocks = ref<DockContainerConfig[]>([]);
const extraTemplates = ref<ComposeTemplate[]>([]);

const selectedWinKey = ref("");
const selectedDockId = ref("");
const stageRef = ref<HTMLElement | null>(null);
const stageBounds = ref({ w: 800, h: 450 });

const DEFAULT_COMPACT_TPL =
  BUILTIN_TEMPLATES.find((t) => t.id === "compact-grid") ?? BUILTIN_TEMPLATES[0];

/** 编辑器内的当前预设（进入弹窗时从 props 初始化） */
const localPreset = ref<PresetId>("auto");

/** 预设选择卡的可排区域：容器 = 当前容器 (w−2, h−36)，独立小窗 = 工作区 */
const pickerArea = computed(() => {
  if (props.containerMode === "dock" && selDock.value) {
    return {
      w: Math.max(1, selDock.value.w - 2),
      h: Math.max(1, selDock.value.h - 36),
      chrome: "dock" as const,
      count: selDock.value.accountKeys.length,
      primaryKeys: selDock.value.primaryKeys ?? [],
    };
  }
  return {
    w: Math.max(1, safeWorkArea.value.w),
    h: Math.max(1, safeWorkArea.value.h),
    chrome: "free" as const,
    count: props.accounts.length,
    primaryKeys: localPrimary.value,
  };
});

const activePreset = computed<PresetId>(() => {
  if (props.containerMode === "dock") {
    const d = localDocks.value.find((x) => x.id === selectedDockId.value) ?? localDocks.value[0];
    return normalizePresetId(d?.preset ?? props.preset);
  }
  return localPreset.value;
});

const safeScreenW = computed(() => Math.max(800, props.screenW || 2560));
const safeScreenH = computed(() => Math.max(600, props.screenH || 1440));
const safeWorkArea = computed<Rect>(() =>
  props.workArea && props.workArea.w > 0 && props.workArea.h > 0
    ? props.workArea
    : { x: 0, y: 0, w: safeScreenW.value, h: safeScreenH.value - 48 },
);

/** 画布自适应尺寸：把真实桌面完整居中摆进中央区域 */
const canvasScale = computed(() => {
  const padW = 36;
  const padH = 36;
  const availW = Math.max(240, stageBounds.value.w - padW);
  const availH = Math.max(180, stageBounds.value.h - padH);
  return Math.min(availW / safeScreenW.value, availH / safeScreenH.value);
});

const canvasBoxStyle = computed(() => ({
  width: `${Math.round(safeScreenW.value * canvasScale.value)}px`,
  height: `${Math.round(safeScreenH.value * canvasScale.value)}px`,
}));

const workAreaStyle = computed(() => {
  const wa = safeWorkArea.value;
  return {
    left: `${(wa.x / safeScreenW.value) * 100}%`,
    top: `${(wa.y / safeScreenH.value) * 100}%`,
    width: `${(wa.w / safeScreenW.value) * 100}%`,
    height: `${(wa.h / safeScreenH.value) * 100}%`,
  };
});

function measureStage() {
  if (!stageRef.value) return;
  const r = stageRef.value.getBoundingClientRect();
  if (r.width > 0 && r.height > 0) {
    stageBounds.value = { w: r.width, h: r.height };
  }
}

function cloneDocks(list: DockContainerConfig[]): DockContainerConfig[] {
  return JSON.parse(JSON.stringify(list || []));
}

/** 弹窗打开时从 props 初始化工作副本 */
function initFromProps() {
  localPreset.value = normalizePresetId(props.preset);
  localTplId.value = props.templateId || "";
  localDsl.value = props.composeDsl || DEFAULT_COMPACT_TPL.dsl;
  localCols.value = props.cols || 0;
  localRows.value = props.rows || 0;
  localAspect.value = props.aspect || "16:9";
  localPrimaryAspect.value = props.primaryAspect || "16:9";
  localAuxAspect.value = props.auxAspect || "fill";
  localPrimary.value = [...(props.primaryKeys || [])];
  localDocks.value = cloneDocks(props.docks);

  const allHave =
    props.accounts.length > 0 &&
    props.accounts.every((a) => a.hasRect && a.w > 0 && a.h > 0);
  if (allHave) {
    manualEdited.value = true;
    localSplitters.value = [];
    localRects.value = props.accounts.map((a, i) => ({
      accountKey: a.accountKey,
      name: a.name,
      x: Math.round(a.x),
      y: Math.round(a.y),
      w: Math.round(a.w),
      h: Math.round(a.h),
      zOrder: a.zOrder || i + 1,
    }));
  } else {
    solveIndependentAuto();
  }
  selectedWinKey.value = localRects.value[0]?.accountKey ?? "";
  selectedDockId.value = localDocks.value[0]?.id ?? "";
  setTimeout(measureStage, 20);
}

watch(
  () => props.open,
  (v) => {
    if (v) initFromProps();
  },
  { immediate: true },
);

watch(
  () => props.accounts,
  () => {
    if (!props.open) return;
    // 外部「记住当前窗口位置」回填时刷新本地坐标
    const allHave =
      props.accounts.length > 0 &&
      props.accounts.every((a) => a.hasRect && a.w > 0 && a.h > 0);
    if (allHave) {
      localRects.value = props.accounts.map((a, i) => ({
        accountKey: a.accountKey,
        name: a.name,
        x: Math.round(a.x),
        y: Math.round(a.y),
        w: Math.round(a.w),
        h: Math.round(a.h),
        zOrder: a.zOrder || i + 1,
      }));
    }
  },
  { deep: true },
);

/** 根据当前 Compose DSL 重新计算独立小窗布局（仅 custom 预设） */
function solveIndependentFromDsl() {
  const solved = solveComposeLayout({
    dsl: localDsl.value,
    accounts: props.accounts.map((a) => ({ accountKey: a.accountKey, name: a.name })),
    primaryKeys: localPrimary.value,
    workArea: safeWorkArea.value,
    colsOverride: localCols.value,
    rowsOverride: localRows.value,
    primaryAspect: localPrimaryAspect.value,
    auxAspect: localAuxAspect.value,
  });
  manualEdited.value = false;
  localSplitters.value = solved.splitters;
  const byKey = new Map(props.accounts.map((a) => [a.accountKey, a]));
  localRects.value = solved.windows.map((w, i) => ({
    accountKey: w.accountKey,
    name: byKey.get(w.accountKey)?.name || w.accountKey,
    x: Math.round(w.outerX),
    y: Math.round(w.outerY),
    w: Math.round(w.outerW),
    h: Math.round(w.outerH),
    zOrder: i + 1,
  }));
}

/**
 * 内置预设的独立小窗求解：与启动后的预设几何一致
 * （工作区大小 + FREE_CHROME，主位取 primaryKeys[0] / 第一个成员）。
 */
function solveIndependentFromPreset() {
  const p = localPreset.value;
  if (p === "custom") return;
  const keys = props.accounts.map((a) => a.accountKey);
  const area = safeWorkArea.value;
  const items = presetRects(p, keys, area.w, area.h, FREE_CHROME, localPrimary.value);
  manualEdited.value = false;
  localSplitters.value = [];
  const byKey = new Map(props.accounts.map((a) => [a.accountKey, a]));
  localRects.value = items.map((it, i) => ({
    accountKey: it.key,
    name: byKey.get(it.key)?.name || it.key,
    x: Math.round(area.x + it.rect.x),
    y: Math.round(area.y + it.rect.y),
    w: Math.round(it.rect.w),
    h: Math.round(it.rect.h),
    zOrder: i + 1,
  }));
}

/** 按当前预设重排独立小窗：custom 走 Compose，内置预设走预设几何 */
function solveIndependentAuto() {
  if (localPreset.value === "custom") solveIndependentFromDsl();
  else solveIndependentFromPreset();
}

const EDITOR_PRIMARY_ASPECTS = [
  { v: "16:9", label: "16:9" },
  { v: "16:10", label: "16:10" },
  { v: "4:3", label: "4:3" },
  { v: "1:1", label: "1:1" },
  { v: "fill", label: "铺满" },
];
const EDITOR_AUX_ASPECTS = [
  { v: "fill", label: "铺满容器" },
  { v: "auto", label: "按数量适配" },
  { v: "1:1", label: "1:1" },
  { v: "4:3", label: "4:3" },
  { v: "16:9", label: "16:9" },
];

function setEditorPrimaryAspect(v: string) {
  localPrimaryAspect.value = v;
  if (props.containerMode === "dock" && selDock.value) {
    selDock.value.primaryAspect = v;
  } else if (localPreset.value === "custom") {
    solveIndependentFromDsl();
  }
}

function setEditorAuxAspect(v: string) {
  localAuxAspect.value = v;
  if (props.containerMode === "dock" && selDock.value) {
    selDock.value.auxAspect = v;
  } else if (localPreset.value === "custom") {
    solveIndependentFromDsl();
  }
}

const activeEditorSplitId = ref("");
function startEditorSplitDrag(sp: LayoutSplitter, e: PointerEvent) {
  const screenEl = (e.currentTarget as HTMLElement).parentElement;
  if (!screenEl) return;
  const box = screenEl.getBoundingClientRect();
  if (box.width <= 0 || box.height <= 0) return;
  const startCoord = sp.axis === "vertical" ? e.clientX : e.clientY;
  const scale = sp.axis === "vertical" ? safeScreenW.value / box.width : safeScreenH.value / box.height;
  const totalPx = Math.max(1, sp.leftPx + sp.rightPx);
  const totalW = Math.max(0.5, sp.leftWeight + sp.rightWeight);
  const baseDsl = localDsl.value;
  activeEditorSplitId.value = sp.id;

  const onMove = (ev: PointerEvent) => {
    const curCoord = sp.axis === "vertical" ? ev.clientX : ev.clientY;
    const deltaPx = (curCoord - startCoord) * scale;
    const minPx = Math.min(100, totalPx * 0.25);
    const nextLeftPx = Math.max(minPx, Math.min(totalPx - minPx, sp.leftPx + deltaPx));
    const ratio = nextLeftPx / totalPx;
    localDsl.value = updateComposeSplitWeight(
      baseDsl,
      sp.parentPath,
      sp.leftIdx,
      sp.rightIdx,
      totalW * ratio,
      totalW * (1 - ratio),
    );
    solveIndependentFromDsl();
  };
  const onUp = () => {
    window.removeEventListener("pointermove", onMove);
    window.removeEventListener("pointerup", onUp);
    window.removeEventListener("pointercancel", onUp);
    activeEditorSplitId.value = "";
  };
  window.addEventListener("pointermove", onMove);
  window.addEventListener("pointerup", onUp, { once: true });
  window.addEventListener("pointercancel", onUp, { once: true });
}

/**
 * 聚合容器实时求解视图：外壳摆放走 solveDocksLayout，
 * 内部窗口按各容器自己的预设求解（内置预设 → presetRects；
 * custom + layoutJson → workspaceRects；其余 → Compose）。
 * 可排区域口径与后端一致：容器 (w−2, h−36) + DOCK_CHROME。
 */
const solvedDocks = computed<SolvedDock[]>(() => {
  const accounts = props.accounts.map((a) => ({ accountKey: a.accountKey, name: a.name }));
  return solveDocksLayout(localDocks.value, accounts, safeWorkArea.value).map((sd) => {
    // sd.dock 是 Compose 的基础类型；传进来的对象其实带着 preset / layoutJson
    const d = sd.dock as DockContainerConfig;
    const preset = normalizePresetId(d.preset);
    if (preset === "custom" && !d.layoutJson) return sd;
    const content: Rect = {
      x: d.x + 1,
      y: d.y + 36,
      w: Math.max(1, d.w - 2),
      h: Math.max(1, d.h - 36),
    };
    const keys = (d.accountKeys ?? []).filter((k) =>
      accounts.some((a) => a.accountKey === k),
    );
    const pk = d.primaryKeys ?? [];
    let rects: Map<string, Rect>;
    if (preset === "custom") {
      rects = new Map();
      try {
        const ws = JSON.parse(d.layoutJson ?? "") as Parameters<typeof workspaceRects>[0];
        const solved = workspaceRects(ws, content.w, content.h, DOCK_CHROME);
        for (const k of keys) if (solved[k]) rects.set(k, solved[k]);
      } catch {
        return sd; // layoutJson 损坏时退回 Compose 求解
      }
    } else {
      rects = new Map(
        presetRects(preset, keys, content.w, content.h, DOCK_CHROME, pk).map((it) => [
          it.key,
          it.rect,
        ]),
      );
    }
    return {
      dock: d,
      outerRect: sd.outerRect,
      contentRect: content,
      windows: keys
        .filter((k) => rects.has(k))
        .map((k, i) => {
          const r = rects.get(k)!;
          return {
            accountKey: k,
            index: i,
            x: content.x + r.x,
            y: content.y + r.y,
            w: r.w,
            h: r.h,
            outerX: content.x + r.x,
            outerY: content.y + r.y,
            outerW: r.w,
            outerH: r.h,
            isPrimary: pk.includes(k) || (!pk.length && i === 0),
            slotLabel: `位置 ${i + 1}`,
          };
        }),
    };
  });
});

/** 代码区变化时，独立小窗立即重算预览；容器模式则更新当前选中容器的 DSL */
function onDslChange(code: string) {
  localDsl.value = code;
  if (props.containerMode === "dock") {
    const d = localDocks.value.find((x) => x.id === selectedDockId.value);
    if (d) {
      d.composeDsl = code;
      d.templateId = "";
    }
    return;
  }
  localTplId.value = "";
  solveIndependentFromDsl();
}

/** 选预设：容器写到当前容器，独立小窗直接重排本地画布 */
function pickPreset(p: PresetId) {
  if (props.containerMode === "dock") {
    const d = localDocks.value.find((x) => x.id === selectedDockId.value);
    if (d) {
      d.preset = p;
      if (p !== "custom") {
        d.layoutJson = undefined;
        d.templateId = "";
        d.composeDsl = "";
      }
    }
    return;
  }
  localPreset.value = p;
  if (p === "custom") {
    if (!localDsl.value) localDsl.value = props.composeDsl || DEFAULT_COMPACT_TPL.dsl;
    solveIndependentFromDsl();
  } else {
    localTplId.value = "";
    localDsl.value = "";
    solveIndependentFromPreset();
  }
}

function onSavedTemplate(tpl: ComposeTemplate) {
  extraTemplates.value.push(tpl);
  localTplId.value = tpl.id;
  // 保存自定义模板意味着进入 custom 预设
  if (props.containerMode === "dock") {
    const d = localDocks.value.find((x) => x.id === selectedDockId.value);
    if (d) d.preset = "custom";
  } else {
    localPreset.value = "custom";
  }
}

function onImportedTemplate(tpl: { name: string; tagline: string; dsl: string }) {
  localDsl.value = tpl.dsl;
  if (props.containerMode === "dock") {
    const d = localDocks.value.find((x) => x.id === selectedDockId.value);
    if (d) {
      d.composeDsl = tpl.dsl;
      d.templateId = "";
    }
  } else {
    localTplId.value = "";
    solveIndependentFromDsl();
  }
}

function togglePrimary(key: string) {
  if (props.containerMode === "dock") {
    const d = localDocks.value.find((x) => x.id === selectedDockId.value);
    if (!d) return;
    const list = d.primaryKeys ?? [];
    const idx = list.indexOf(key);
    if (idx >= 0) list.splice(idx, 1);
    else list.push(key);
    d.primaryKeys = list;
    return;
  }
  const idx = localPrimary.value.indexOf(key);
  if (idx >= 0) localPrimary.value.splice(idx, 1);
  else localPrimary.value.push(key);
  solveIndependentAuto();
}

function isPrimaryKey(key: string): boolean {
  if (props.containerMode === "dock") {
    const d = localDocks.value.find((x) => x.id === selectedDockId.value);
    return !!d?.primaryKeys?.includes(key);
  }
  return localPrimary.value.includes(key);
}

/* ---- 拖拽与 8 向缩放 + 磁吸对齐 ---- */
const guides = ref<{ x?: number; y?: number }[]>([]);
let activeDrag: {
  kind: "win" | "dock";
  mode: "move" | "resize";
  id: string;
  dir?: ResizeDir;
  startX: number;
  startY: number;
  base: Rect;
} | null = null;

function otherRectsFor(kind: "win" | "dock", id: string): Rect[] {
  if (kind === "win") {
    return localRects.value
      .filter((r) => r.accountKey !== id)
      .map((r) => ({ x: r.x, y: r.y, w: r.w, h: r.h }));
  }
  return localDocks.value
    .filter((d) => d.id !== id)
    .map((d) => ({ x: d.x, y: d.y, w: d.w, h: d.h }));
}

function snapValue(val: number, candidates: number[]): { v: number; hit?: number } {
  if (!snapEnabled.value) return { v: val };
  let best = val;
  let bestDist = SNAP_TOL + 1;
  let hit: number | undefined;
  for (const c of candidates) {
    const d = Math.abs(val - c);
    if (d <= SNAP_TOL && d < bestDist) {
      bestDist = d;
      best = c;
      hit = c;
    }
  }
  return { v: best, hit };
}

function xEdges(others: Rect[]): number[] {
  const wa = safeWorkArea.value;
  const xs = [0, wa.x, wa.x + wa.w, safeScreenW.value];
  for (const r of others) xs.push(r.x, r.x + r.w);
  return xs;
}

function yEdges(others: Rect[]): number[] {
  const wa = safeWorkArea.value;
  const ys = [0, wa.y, wa.y + wa.h, safeScreenH.value];
  for (const r of others) ys.push(r.y, r.y + r.h);
  return ys;
}

function startMove(e: PointerEvent, kind: "win" | "dock", id: string, base: Rect) {
  if (e.button !== 0) return;
  if (kind === "win") {
    selectedWinKey.value = id;
    manualEdited.value = true;
  } else {
    selectedDockId.value = id;
    const d = localDocks.value.find((x) => x.id === id);
    if (d?.composeDsl) localDsl.value = d.composeDsl;
  }
  activeDrag = {
    kind,
    mode: "move",
    id,
    startX: e.clientX,
    startY: e.clientY,
    base: { ...base },
  };
  bindPointer();
}

function startResize(
  e: PointerEvent,
  kind: "win" | "dock",
  id: string,
  dir: ResizeDir,
  base: Rect,
) {
  if (e.button !== 0) return;
  if (kind === "win") selectedWinKey.value = id;
  else selectedDockId.value = id;
  activeDrag = {
    kind,
    mode: "resize",
    id,
    dir,
    startX: e.clientX,
    startY: e.clientY,
    base: { ...base },
  };
  bindPointer();
}

function bindPointer() {
  window.addEventListener("pointermove", onPointerMove);
  window.addEventListener("pointerup", onPointerUp);
  window.addEventListener("pointercancel", onPointerUp);
}

function unbindPointer() {
  window.removeEventListener("pointermove", onPointerMove);
  window.removeEventListener("pointerup", onPointerUp);
  window.removeEventListener("pointercancel", onPointerUp);
}

function applyRectToTarget(kind: "win" | "dock", id: string, r: Rect) {
  if (kind === "win") {
    const t = localRects.value.find((w) => w.accountKey === id);
    if (t) {
      t.x = Math.round(r.x);
      t.y = Math.round(r.y);
      t.w = Math.round(r.w);
      t.h = Math.round(r.h);
    }
  } else {
    const d = localDocks.value.find((x) => x.id === id);
    if (d) {
      d.x = Math.round(r.x);
      d.y = Math.round(r.y);
      d.w = Math.round(r.w);
      d.h = Math.round(r.h);
    }
  }
}

function onPointerMove(e: PointerEvent) {
  if (!activeDrag) return;
  const s = canvasScale.value || 1;
  const dx = (e.clientX - activeDrag.startX) / s;
  const dy = (e.clientY - activeDrag.startY) / s;
  const b = activeDrag.base;
  const others = otherRectsFor(activeDrag.kind, activeDrag.id);
  const xs = xEdges(others);
  const ys = yEdges(others);
  const newGuides: { x?: number; y?: number }[] = [];

  if (activeDrag.mode === "move") {
    let nx = Math.max(0, Math.min(safeScreenW.value - b.w, b.x + dx));
    let ny = Math.max(0, Math.min(safeScreenH.value - b.h, b.y + dy));
    // 尝试吸附左边或右边
    const sxL = snapValue(nx, xs);
    const sxR = snapValue(nx + b.w, xs);
    if (sxL.hit !== undefined) {
      nx = sxL.v;
      newGuides.push({ x: sxL.hit });
    } else if (sxR.hit !== undefined) {
      nx = sxR.v - b.w;
      newGuides.push({ x: sxR.hit });
    }
    const syT = snapValue(ny, ys);
    const syB = snapValue(ny + b.h, ys);
    if (syT.hit !== undefined) {
      ny = syT.v;
      newGuides.push({ y: syT.hit });
    } else if (syB.hit !== undefined) {
      ny = syB.v - b.h;
      newGuides.push({ y: syB.hit });
    }
    guides.value = newGuides;
    applyRectToTarget(activeDrag.kind, activeDrag.id, { x: nx, y: ny, w: b.w, h: b.h });
    return;
  }

  const dir = activeDrag.dir!;
  const minW = activeDrag.kind === "dock" ? MIN_DOCK_W : MIN_WIN_W;
  const minH = activeDrag.kind === "dock" ? MIN_DOCK_H : MIN_WIN_H;
  let left = b.x;
  let right = b.x + b.w;
  let top = b.y;
  let bottom = b.y + b.h;

  if (dir.includes("e")) {
    const raw = Math.min(safeScreenW.value, Math.max(left + minW, right + dx));
    const sn = snapValue(raw, xs);
    right = Math.max(left + minW, sn.v);
    if (sn.hit !== undefined) newGuides.push({ x: sn.hit });
  }
  if (dir.includes("w")) {
    const raw = Math.max(0, Math.min(right - minW, left + dx));
    const sn = snapValue(raw, xs);
    left = Math.min(right - minW, sn.v);
    if (sn.hit !== undefined) newGuides.push({ x: sn.hit });
  }
  if (dir.includes("s")) {
    const raw = Math.min(safeScreenH.value, Math.max(top + minH, bottom + dy));
    const sn = snapValue(raw, ys);
    bottom = Math.max(top + minH, sn.v);
    if (sn.hit !== undefined) newGuides.push({ y: sn.hit });
  }
  if (dir.includes("n")) {
    const raw = Math.max(0, Math.min(bottom - minH, top + dy));
    const sn = snapValue(raw, ys);
    top = Math.min(bottom - minH, sn.v);
    if (sn.hit !== undefined) newGuides.push({ y: sn.hit });
  }

  // 若开启锁定 16:9，则保持比例
  if (lock169.value && activeDrag.kind === "win") {
    const w = right - left;
    const targetH = Math.max(minH, Math.round((w * 9) / 16));
    if (dir.includes("n") && !dir.includes("s")) {
      top = Math.max(0, bottom - targetH);
    } else {
      bottom = Math.min(safeScreenH.value, top + targetH);
    }
  }

  guides.value = newGuides;
  applyRectToTarget(activeDrag.kind, activeDrag.id, {
    x: left,
    y: top,
    w: right - left,
    h: bottom - top,
  });
}

function onPointerUp() {
  activeDrag = null;
  guides.value = [];
  unbindPointer();
}

/* ---- 右侧检查器操作 ---- */
const selWin = computed(() =>
  localRects.value.find((r) => r.accountKey === selectedWinKey.value) ?? null,
);
const selDock = computed(() =>
  localDocks.value.find((d) => d.id === selectedDockId.value) ?? null,
);

function setAspectRatioForSelected(ratioW: number, ratioH: number) {
  if (props.containerMode === "dock" && selDock.value) {
    selDock.value.h = Math.max(MIN_DOCK_H, Math.round((selDock.value.w * ratioH) / ratioW));
    return;
  }
  if (selWin.value) {
    selWin.value.h = Math.max(MIN_WIN_H, Math.round((selWin.value.w * ratioH) / ratioW));
  }
}

function setLayer(front: boolean) {
  if (!selWin.value || localRects.value.length < 2) return;
  const maxZ = Math.max(...localRects.value.map((r) => r.zOrder));
  const minZ = Math.min(...localRects.value.map((r) => r.zOrder));
  selWin.value.zOrder = front ? maxZ + 1 : Math.max(1, minZ - 1);
  // 归一化 zOrder 1..N
  const sorted = [...localRects.value].sort((a, b) => a.zOrder - b.zOrder);
  sorted.forEach((r, idx) => {
    r.zOrder = idx + 1;
  });
}

function toggleDockAccount(accKey: string) {
  if (!selDock.value) return;
  const list = selDock.value.accountKeys;
  const idx = list.indexOf(accKey);
  if (idx >= 0) {
    list.splice(idx, 1);
  } else {
    // 从其他容器中移出，保持一个账号只归属一个容器
    for (const d of localDocks.value) {
      const i = d.accountKeys.indexOf(accKey);
      if (i >= 0) d.accountKeys.splice(i, 1);
    }
    list.push(accKey);
  }
}

function commitApply() {
  emit("apply", {
    preset: activePreset.value,
    templateId: localTplId.value,
    composeDsl: localDsl.value,
    primaryKeys: [...localPrimary.value],
    rects: localRects.value.map((r) => ({
      accountKey: r.accountKey,
      x: r.x,
      y: r.y,
      w: r.w,
      h: r.h,
      zOrder: r.zOrder,
    })),
    docks: cloneDocks(localDocks.value),
    cols: localCols.value,
    rows: localRows.value,
    aspect: localAspect.value,
    primaryAspect: localPrimaryAspect.value,
    auxAspect: localAuxAspect.value,
  });
}

function onKeyDown(e: KeyboardEvent) {
  if (props.open && e.key === "Escape") {
    emit("close");
  }
}

onMounted(() => {
  window.addEventListener("resize", measureStage);
  window.addEventListener("keydown", onKeyDown);
});
onBeforeUnmount(() => {
  unbindPointer();
  window.removeEventListener("resize", measureStage);
  window.removeEventListener("keydown", onKeyDown);
});

watch(isFullscreen, () => setTimeout(measureStage, 30));
watch(showCode, () => setTimeout(measureStage, 30));
</script>

<template>
  <Teleport to="body">
    <div v-if="open" class="le-backdrop" @click.self="emit('close')">
      <section class="le-modal" :class="{ full: isFullscreen }" role="dialog" aria-modal="true" aria-label="精细布局画布">
        <!-- 顶栏 -->
        <header class="le-head">
          <div class="le-title">
            <h3>精细布局画布</h3>
            <span class="le-badge">{{ groupName || "未命名" }}</span>
            <span class="le-sub">{{
              containerMode === "dock" ? "聚合容器模式 · 整箱拖动与缩放" : "自由小窗模式 · 不限尺寸自由摆放"
            }}</span>
          </div>
          <div class="le-tools">
            <button
              type="button"
              class="tbtn"
              :class="{ on: snapEnabled }"
              title="靠近屏幕边或其他窗口边时自动磁吸"
              @click="snapEnabled = !snapEnabled"
            >
              <Magnet />磁吸对齐
            </button>
            <button
              v-if="containerMode === 'independent'"
              type="button"
              class="tbtn"
              :class="{ on: lock169 }"
              title="缩放时保持 16:9 画面比例"
              @click="lock169 = !lock169"
            >
              <Lock />锁定 16:9
            </button>
            <button
              v-if="containerMode === 'independent'"
              type="button"
              class="tbtn"
              title="按当前预设重新计算位置"
              @click="solveIndependentAuto"
            >
              <RotateCcw />按模板重置
            </button>
            <button
              type="button"
              class="tbtn"
              title="读取屏幕上当前运行中游戏窗口的实际坐标"
              @click="emit('capture')"
            >
              <Crosshair />记住当前位置
            </button>
            <button
              v-if="activePreset === 'custom'"
              type="button"
              class="tbtn"
              :class="{ on: showCode }"
              @click="showCode = !showCode"
            >
              <Code2 />Compose 代码
            </button>
            <button
              type="button"
              class="tbtn icon"
              :title="isFullscreen ? '还原弹窗尺寸' : '铺满全屏'"
              @click="isFullscreen = !isFullscreen"
            >
              <Minimize2 v-if="isFullscreen" />
              <Maximize2 v-else />
            </button>
            <button type="button" class="btn" @click="emit('close')">取消</button>
            <button type="button" class="btn primary" @click="commitApply">完成应用</button>
            <button type="button" class="tbtn icon" aria-label="关闭" @click="emit('close')">
              <X />
            </button>
          </div>
        </header>

        <!-- 主体 -->
        <div class="le-body">
          <!-- 中央超大画布 -->
          <div ref="stageRef" class="le-stage">
            <div class="le-screen" :style="canvasBoxStyle">
              <div class="le-workarea" :style="workAreaStyle" title="可用工作区（不含任务栏）" />

              <!-- 对齐辅助线 -->
              <template v-for="(g, idx) in guides" :key="idx">
                <div
                  v-if="g.x !== undefined"
                  class="le-guide-v"
                  :style="{ left: `${(g.x / safeScreenW) * 100}%` }"
                />
                <div
                  v-if="g.y !== undefined"
                  class="le-guide-h"
                  :style="{ top: `${(g.y / safeScreenH) * 100}%` }"
                />
              </template>

              <!-- 独立小窗模式 -->
              <template v-if="containerMode === 'independent'">
                <div
                  v-for="(r, i) in localRects"
                  :key="r.accountKey"
                  class="le-block"
                  :class="{
                    on: selectedWinKey === r.accountKey,
                    primary: isPrimaryKey(r.accountKey),
                  }"
                  :style="{
                    left: `${(r.x / safeScreenW) * 100}%`,
                    top: `${(r.y / safeScreenH) * 100}%`,
                    width: `${(r.w / safeScreenW) * 100}%`,
                    height: `${(r.h / safeScreenH) * 100}%`,
                    zIndex: r.zOrder + (selectedWinKey === r.accountKey ? 100 : 0),
                  }"
                  @pointerdown.stop.prevent="startMove($event, 'win', r.accountKey, r)"
                >
                  <div class="le-block-bar">
                    <span class="le-idx">#{{ i + 1 }}</span>
                    <span class="le-name">{{ r.name }}</span>
                    <button
                      type="button"
                      class="le-star"
                      :class="{ active: isPrimaryKey(r.accountKey) }"
                      title="切换主位星标"
                      @pointerdown.stop
                      @click.stop="togglePrimary(r.accountKey)"
                    >
                      <Star />
                    </button>
                  </div>
                  <div class="le-block-foot">
                    <span>{{ r.w }}×{{ r.h }}</span>
                  </div>
                  <span
                    v-for="dir in DIRS"
                    :key="dir"
                    class="le-handle"
                    :class="`h-${dir}`"
                    @pointerdown.stop.prevent="manualEdited = true; startResize($event, 'win', r.accountKey, dir, r)"
                  />
                </div>
                <div
                  v-for="sp in manualEdited ? [] : localSplitters"
                  :key="sp.id"
                  class="le-splitter"
                  :class="[sp.axis, { dragging: activeEditorSplitId === sp.id }]"
                  :style="{
                    left: `${(sp.x / safeScreenW) * 100}%`,
                    top: `${(sp.y / safeScreenH) * 100}%`,
                    width: sp.axis === 'vertical' ? '10px' : `${(sp.w / safeScreenW) * 100}%`,
                    height: sp.axis === 'horizontal' ? '10px' : `${(sp.h / safeScreenH) * 100}%`,
                    transform: sp.axis === 'vertical' ? 'translateX(-2px)' : 'translateY(-2px)',
                  }"
                  title="拖动分割线调整相邻区域大小比例"
                  @pointerdown.stop.prevent="startEditorSplitDrag(sp, $event)"
                />
              </template>

              <!-- 聚合容器模式 -->
              <template v-else>
                <div
                  v-for="sd in solvedDocks"
                  :key="sd.dock.id"
                  class="le-dock"
                  :class="{ on: selectedDockId === sd.dock.id }"
                  :style="{
                    left: `${(sd.outerRect.x / safeScreenW) * 100}%`,
                    top: `${(sd.outerRect.y / safeScreenH) * 100}%`,
                    width: `${(sd.outerRect.w / safeScreenW) * 100}%`,
                    height: `${(sd.outerRect.h / safeScreenH) * 100}%`,
                    zIndex: selectedDockId === sd.dock.id ? 50 : 10,
                  }"
                  @pointerdown.stop.prevent="startMove($event, 'dock', sd.dock.id, sd.outerRect)"
                >
                  <div class="le-dock-head">
                    <b>{{ sd.dock.name }}</b>
                    <span>{{ sd.dock.monitor === "secondary" ? "副屏" : sd.dock.monitor === "custom" ? "自定义" : "主屏" }} · {{ sd.windows.length }} 窗</span>
                    <small>{{ sd.outerRect.w }}×{{ sd.outerRect.h }}</small>
                  </div>
                  <div class="le-dock-inner">
                    <div
                      v-for="(w, wi) in sd.windows"
                      :key="w.accountKey"
                      class="le-dock-cell"
                      :class="{ primary: w.isPrimary }"
                      :style="{
                        left: `${((w.outerX - sd.outerRect.x) / Math.max(1, sd.outerRect.w)) * 100}%`,
                        top: `${((w.outerY - sd.outerRect.y) / Math.max(1, sd.outerRect.h)) * 100}%`,
                        width: `${(w.outerW / Math.max(1, sd.outerRect.w)) * 100}%`,
                        height: `${(w.outerH / Math.max(1, sd.outerRect.h)) * 100}%`,
                      }"
                    >
                      <span>{{ wi + 1 }} · {{ w.slotLabel }}</span>
                    </div>
                  </div>
                  <span
                    v-for="dir in DIRS"
                    :key="dir"
                    class="le-handle"
                    :class="`h-${dir}`"
                    @pointerdown.stop.prevent="startResize($event, 'dock', sd.dock.id, dir, sd.outerRect)"
                  />
                </div>
              </template>
            </div>
            <p class="le-stage-tip">
              屏幕基准 {{ safeScreenW }}×{{ safeScreenH }} · 拖动移动 · 四边与四角自由缩放 · {{ snapEnabled ? "已开启磁吸对齐" : "自由像素对齐" }}
            </p>
          </div>

          <!-- 右侧检查器 -->
          <aside class="le-side">
            <section class="le-sec">
              <h4>布局预设</h4>
              <PresetPicker
                :model-value="activePreset"
                :count="pickerArea.count"
                :chrome="pickerArea.chrome"
                :area-w="pickerArea.w"
                :area-h="pickerArea.h"
                :primary-keys="pickerArea.primaryKeys"
                @update:model-value="pickPreset"
              />
              <div class="le-aspect-box">
                <div class="le-aspect-row">
                  <span>主窗</span>
                  <div class="le-pills">
                    <button
                      v-for="a in EDITOR_PRIMARY_ASPECTS"
                      :key="a.v"
                      type="button"
                      :class="{ on: localPrimaryAspect === a.v }"
                      @click="setEditorPrimaryAspect(a.v)"
                    >
                      {{ a.label }}
                    </button>
                  </div>
                </div>
                <div class="le-aspect-row">
                  <span>辅窗</span>
                  <div class="le-pills">
                    <button
                      v-for="a in EDITOR_AUX_ASPECTS"
                      :key="a.v"
                      type="button"
                      :class="{ on: localAuxAspect === a.v }"
                      @click="setEditorAuxAspect(a.v)"
                    >
                      {{ a.label }}
                    </button>
                  </div>
                </div>
              </div>
            </section>

            <!-- 独立小窗选中属性 -->
            <section v-if="containerMode === 'independent' && selWin" class="le-sec">
              <div class="le-sec-head">
                <h4>{{ selWin.name }}</h4>
                <button
                  type="button"
                  class="le-chip"
                  :class="{ on: isPrimaryKey(selWin.accountKey) }"
                  @click="togglePrimary(selWin.accountKey)"
                >
                  <Star />{{ isPrimaryKey(selWin.accountKey) ? "已设为主位" : "设为主位" }}
                </button>
              </div>
              <div class="le-grid4">
                <label>X<input v-model.number="selWin.x" type="number" min="0" :max="safeScreenW" /></label>
                <label>Y<input v-model.number="selWin.y" type="number" min="0" :max="safeScreenH" /></label>
                <label>宽<input v-model.number="selWin.w" type="number" :min="MIN_WIN_W" :max="safeScreenW" /></label>
                <label>高<input v-model.number="selWin.h" type="number" :min="MIN_WIN_H" :max="safeScreenH" /></label>
              </div>
              <div class="le-row-btns">
                <button type="button" class="sbtn" @click="setAspectRatioForSelected(16, 9)">16:9</button>
                <button type="button" class="sbtn" @click="setAspectRatioForSelected(16, 10)">16:10</button>
                <button type="button" class="sbtn" @click="setAspectRatioForSelected(4, 3)">4:3</button>
                <button type="button" class="sbtn" @click="setLayer(true)">置前</button>
                <button type="button" class="sbtn" @click="setLayer(false)">置后</button>
              </div>
            </section>

            <!-- 聚合容器选中属性 -->
            <section v-else-if="containerMode === 'dock' && selDock" class="le-sec">
              <div class="le-sec-head">
                <h4>容器属性</h4>
                <select v-model="selDock.monitor" class="le-sel">
                  <option value="primary">主屏幕</option>
                  <option value="secondary">副屏幕</option>
                  <option value="custom">自定义位置</option>
                </select>
              </div>
              <label class="le-field">名称<input v-model="selDock.name" type="text" /></label>
              <div class="le-grid4">
                <label>X<input v-model.number="selDock.x" type="number" /></label>
                <label>Y<input v-model.number="selDock.y" type="number" /></label>
                <label>宽<input v-model.number="selDock.w" type="number" :min="MIN_DOCK_W" /></label>
                <label>高<input v-model.number="selDock.h" type="number" :min="MIN_DOCK_H" /></label>
              </div>
              <div class="le-dock-accounts">
                <span class="le-label">容器内账号（点击勾选/切换主位）</span>
                <div v-for="a in accounts" :key="a.accountKey" class="le-acc-row">
                  <label>
                    <input
                      type="checkbox"
                      :checked="selDock.accountKeys.includes(a.accountKey)"
                      @change="toggleDockAccount(a.accountKey)"
                    />
                    <span>{{ a.name }}</span>
                  </label>
                  <button
                    v-if="selDock.accountKeys.includes(a.accountKey)"
                    type="button"
                    class="le-star-mini"
                    :class="{ on: isPrimaryKey(a.accountKey) }"
                    title="设为主位"
                    @click="togglePrimary(a.accountKey)"
                  >
                    <Star />
                  </button>
                </div>
              </div>
            </section>

            <!-- 内嵌 Compose 代码抽屉（仅 custom 预设） -->
            <section v-if="showCode && activePreset === 'custom'" class="le-sec">
              <h4>Compose 声明代码</h4>
              <ComposeCodeDrawer
                :model-value="localDsl"
                :account-count="containerMode === 'dock' ? selDock?.accountKeys.length || 0 : accounts.length"
                @update:model-value="onDslChange"
                @saved-template="onSavedTemplate"
                @imported-template="onImportedTemplate"
              />
            </section>
          </aside>
        </div>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.le-backdrop {
  position: fixed;
  inset: 0;
  z-index: 120;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(0, 0, 0, 0.72);
  backdrop-filter: blur(4px);
}
.le-modal {
  width: min(96vw, 1380px);
  height: min(92vh, 860px);
  display: flex;
  flex-direction: column;
  background: #0d0d0f;
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 10px;
  color: #f4f2ef;
  box-shadow: 0 24px 64px rgba(0, 0, 0, 0.75);
  overflow: hidden;
}
.le-modal.full {
  width: 100vw;
  height: 100vh;
  border-radius: 0;
  border: none;
}
.le-head {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 14px;
  background: #121215;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}
.le-title {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.le-title h3 {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}
.le-badge {
  padding: 2px 8px;
  border-radius: 4px;
  background: rgba(216, 180, 124, 0.14);
  color: #d8b47c;
  font-size: 12px;
}
.le-sub {
  font-size: 12px;
  color: #8b8781;
  white-space: nowrap;
}
.le-tools {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.tbtn,
.btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: #17171b;
  color: #cfccc6;
  font-size: 12px;
  cursor: pointer;
}
.tbtn svg,
.btn svg {
  width: 13px;
  height: 13px;
}
.tbtn:hover,
.btn:hover {
  border-color: rgba(255, 255, 255, 0.28);
  color: #f4f2ef;
}
.tbtn.on {
  border-color: #d8b47c;
  color: #d8b47c;
  background: rgba(216, 180, 124, 0.12);
}
.tbtn.icon {
  width: 28px;
  padding: 0;
  justify-content: center;
}
.btn.primary {
  border-color: #d8b47c;
  background: #d8b47c;
  color: #141210;
  font-weight: 600;
}
.btn.primary:hover {
  filter: brightness(1.06);
}
.le-body {
  flex: 1;
  min-height: 0;
  display: flex;
}
.le-stage {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 12px 16px;
  background: radial-gradient(circle at center, #141418 0%, #09090b 100%);
  user-select: none;
}
.le-screen {
  position: relative;
  background: #0a0a0c;
  border: 1px solid rgba(255, 255, 255, 0.16);
  border-radius: 4px;
  box-shadow: 0 10px 32px rgba(0, 0, 0, 0.6);
  overflow: hidden;
}
.le-workarea {
  position: absolute;
  border: 1px dashed rgba(255, 255, 255, 0.12);
  pointer-events: none;
}
.le-guide-v {
  position: absolute;
  top: 0;
  bottom: 0;
  width: 1px;
  background: #d8b47c;
  z-index: 200;
  pointer-events: none;
}
.le-guide-h {
  position: absolute;
  left: 0;
  right: 0;
  height: 1px;
  background: #d8b47c;
  z-index: 200;
  pointer-events: none;
}
.le-block {
  position: absolute;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  background: rgba(34, 35, 42, 0.9);
  border: 1px solid rgba(255, 255, 255, 0.22);
  border-radius: 4px;
  cursor: move;
  overflow: hidden;
  transition: border-color 0.1s;
}
.le-block.primary {
  background: rgba(54, 45, 32, 0.88);
  border-color: rgba(216, 180, 124, 0.65);
}
.le-block.on {
  border-color: #d8b47c;
  box-shadow: 0 0 0 1px #d8b47c;
}
.le-block-bar {
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 2px 5px;
  background: rgba(0, 0, 0, 0.36);
  font-size: 11px;
  line-height: 1.3;
}
.le-idx {
  color: #d8b47c;
  font-weight: 600;
  flex: none;
}
.le-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: #f4f2ef;
}
.le-star {
  flex: none;
  display: inline-flex;
  padding: 1px;
  border: none;
  background: transparent;
  color: #77736d;
  cursor: pointer;
}
.le-star svg {
  width: 11px;
  height: 11px;
}
.le-star.active {
  color: #d8b47c;
}
.le-star.active svg {
  fill: #d8b47c;
}
.le-block-foot {
  padding: 2px 5px;
  text-align: right;
  font-size: 10px;
  color: #a5a29c;
}
.le-dock {
  position: absolute;
  display: flex;
  flex-direction: column;
  background: rgba(22, 23, 28, 0.92);
  border: 1.5px solid rgba(216, 180, 124, 0.45);
  border-radius: 6px;
  cursor: move;
  overflow: hidden;
}
.le-dock.on {
  border-color: #d8b47c;
  box-shadow: 0 0 0 1px #d8b47c;
}
.le-dock-head {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 4px 8px;
  background: rgba(216, 180, 124, 0.12);
  border-bottom: 1px solid rgba(216, 180, 124, 0.25);
  font-size: 11px;
}
.le-dock-head b {
  color: #f4f2ef;
}
.le-dock-head span {
  color: #d8b47c;
}
.le-dock-head small {
  margin-left: auto;
  color: #a5a29c;
}
.le-dock-inner {
  position: relative;
  flex: 1;
}
.le-dock-cell {
  position: absolute;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(255, 255, 255, 0.06);
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 3px;
  font-size: 10px;
  color: #cfccc6;
  overflow: hidden;
}
.le-dock-cell.primary {
  background: rgba(216, 180, 124, 0.16);
  border-color: rgba(216, 180, 124, 0.6);
  color: #f4f2ef;
}
.le-handle {
  position: absolute;
  z-index: 5;
}
.h-n { top: 0; left: 6px; right: 6px; height: 5px; cursor: ns-resize; }
.h-s { bottom: 0; left: 6px; right: 6px; height: 5px; cursor: ns-resize; }
.h-w { left: 0; top: 6px; bottom: 6px; width: 5px; cursor: ew-resize; }
.h-e { right: 0; top: 6px; bottom: 6px; width: 5px; cursor: ew-resize; }
.h-nw { top: 0; left: 0; width: 8px; height: 8px; cursor: nwse-resize; }
.h-ne { top: 0; right: 0; width: 8px; height: 8px; cursor: nesw-resize; }
.h-sw { bottom: 0; left: 0; width: 8px; height: 8px; cursor: nesw-resize; }
.h-se { bottom: 0; right: 0; width: 8px; height: 8px; cursor: nwse-resize; }
.le-stage-tip {
  margin: 8px 0 0;
  font-size: 11px;
  color: #8b8781;
}
.le-side {
  width: 316px;
  flex: none;
  border-left: 1px solid rgba(255, 255, 255, 0.08);
  background: #111114;
  padding: 12px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.le-sec {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-bottom: 12px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.07);
}
.le-sec:last-child {
  border-bottom: none;
}
.le-sec h4 {
  margin: 0;
  font-size: 12px;
  font-weight: 600;
  color: #d8b47c;
}
.le-sec-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.le-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 3px 8px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.16);
  background: transparent;
  color: #a5a29c;
  font-size: 11px;
  cursor: pointer;
}
.le-chip svg {
  width: 11px;
  height: 11px;
}
.le-chip.on {
  border-color: #d8b47c;
  color: #d8b47c;
  background: rgba(216, 180, 124, 0.12);
}
.le-grid4 {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px;
}
.le-grid4 label,
.le-field {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: 11px;
  color: #a5a29c;
}
.le-grid4 input,
.le-field input,
.le-sel {
  width: 78px;
  height: 26px;
  padding: 0 6px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: #0a0a0c;
  color: #f4f2ef;
  font-size: 12px;
}
.le-field input {
  flex: 1;
}
.le-sel {
  width: auto;
}
.le-row-btns {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.sbtn {
  height: 24px;
  padding: 0 8px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: #17171b;
  color: #cfccc6;
  font-size: 11px;
  cursor: pointer;
}
.sbtn:hover {
  border-color: #d8b47c;
  color: #f4f2ef;
}
.le-dock-accounts {
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: 180px;
  overflow-y: auto;
}
.le-label {
  font-size: 11px;
  color: #8b8781;
}
.le-acc-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 3px 6px;
  border-radius: 4px;
  background: rgba(255, 255, 255, 0.03);
  font-size: 12px;
}
.le-acc-row label {
  display: flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
}
.le-star-mini {
  border: none;
  background: transparent;
  color: #77736d;
  cursor: pointer;
  padding: 2px;
}
.le-star-mini svg {
  width: 12px;
  height: 12px;
}
.le-star-mini.on {
  color: #d8b47c;
}
.le-star-mini.on svg {
  fill: #d8b47c;
}
.le-splitter {
  position: absolute;
  z-index: 95;
}
.le-splitter.vertical {
  cursor: col-resize;
}
.le-splitter.horizontal {
  cursor: row-resize;
}
.le-splitter::after {
  content: "";
  position: absolute;
  inset: 0;
  margin: auto;
  border-radius: 999px;
  background: rgba(227, 194, 138, 0.28);
  transition: background 0.12s;
}
.le-splitter.vertical::after {
  width: 3px;
  height: 44px;
}
.le-splitter.horizontal::after {
  height: 3px;
  width: 44px;
}
.le-splitter:hover::after,
.le-splitter.dragging::after {
  background: rgba(227, 194, 138, 0.98);
  box-shadow: 0 0 10px rgba(227, 194, 138, 0.6);
}
.le-aspect-box {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 4px;
  padding-top: 8px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
}
.le-aspect-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.le-aspect-row > span {
  flex: none;
  width: 28px;
  font-size: 11px;
  color: #8f8a80;
}
.le-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.le-pills button {
  padding: 2px 7px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #16161a;
  color: #a5a29c;
  font-size: 10px;
  cursor: pointer;
}
.le-pills button.on {
  border-color: #d8b47c;
  background: rgba(216, 180, 124, 0.16);
  color: #d8b47c;
}
</style>
