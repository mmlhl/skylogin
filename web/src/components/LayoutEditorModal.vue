<script setup lang="ts">
/**
 * 超大 / 全屏精细布局画布弹窗：
 *   - 独立小窗模式：拖拽移动、8 向自由缩放（不设 1024×720/320×180 硬限制）、磁吸对齐参考线、主位星标切换
 *   - 聚合容器模式：直接拖动与缩放多个容器大窗，右侧可切屏幕与分配成员、切换容器内部模板
 *   - 支持内嵌 Compose 代码抽屉，改代码毫秒级驱动中央画布预览
 */
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import {
  ArrowDown,
  ArrowUp,
  Code2,
  Crosshair,
  Lock,
  Magnet,
  Maximize2,
  Minimize2,
  Plus,
  RotateCcw,
  Star,
  Trash2,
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
import {
  SIDE_LABEL,
  addSidebar,
  buildInitialWorkspace,
  moveSlotToZone,
  removeSidebar,
  setZoneVacancyMode,
  swapSlotsInWorkspace,
  type DockSide,
  type DockSlotItem,
  type DockVacancyMode,
  type DockWorkspaceState,
  type DockZoneId,
} from "../dock/dockState";
import {
  applyWidgetComposition,
  recommendWidgetCompositions,
  solveWidgetWorkspaceRects,
  type SolvedWidgetWorkspace,
  type WidgetComposition,
} from "../dock/widgetBlocks";
import {
  solveRuleTree,
  workspaceToRuleTree,
  type RuleNode,
} from "../dock/ruleTree";
import ComposeCodeDrawer from "./ComposeCodeDrawer.vue";
import PresetPicker from "./PresetPicker.vue";
import RuleTreeEditor from "./RuleTreeEditor.vue";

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
  monitors?: { x: number; y: number; w: number; h: number }[];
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

/** 容器模式顶部视角：desktop = 多容器桌面排布；inside = 当前容器内部窗口/积木编排 */
const dockEditorView = ref<"desktop" | "inside">("desktop");
const dragSourceKey = ref("");

/** IDE 式屏幕与规则树切换页签：all = 全部屏幕总览；screen:<id> = 单屏沉浸编辑；tree = 规则树 DIY */
const editorTab = ref<string>("all");
const showAddScreen = ref(false);
const customScreenW = ref(1920);
const customScreenH = ref(1080);
const customScreenSide = ref<"right" | "left" | "top" | "bottom">("right");

interface VirtualScreen {
  id: string;
  name: string;
  x: number;
  y: number;
  w: number;
  h: number;
  connected: boolean;
}

const VIRTUAL_SCREEN_STORAGE = "skylogin.virtualScreens.v1";
const virtualPresets = ref<VirtualScreen[]>(loadVirtualPresets());

function loadVirtualPresets(): VirtualScreen[] {
  try {
    const raw = localStorage.getItem(VIRTUAL_SCREEN_STORAGE);
    if (!raw) return [];
    const arr = JSON.parse(raw);
    return Array.isArray(arr) ? arr : [];
  } catch {
    return [];
  }
}

function saveVirtualPresets() {
  try {
    localStorage.setItem(VIRTUAL_SCREEN_STORAGE, JSON.stringify(virtualPresets.value));
  } catch {
    // ignore
  }
}

const screens = computed<VirtualScreen[]>(() => {
  const real = props.monitors && props.monitors.length > 0
    ? props.monitors.map((m, i) => ({
        id: `real-${i}`,
        name: i === 0 ? "主屏" : `副屏 ${i}`,
        x: m.x,
        y: m.y,
        w: m.w,
        h: m.h,
        connected: true,
      }))
    : [
        {
          id: "real-0",
          name: "主屏",
          x: 0,
          y: 0,
          w: safeScreenW.value,
          h: safeScreenH.value,
          connected: true,
        },
      ];
  const out = [...real];
  for (const vp of virtualPresets.value) {
    const overlaps = real.some(
      (r) =>
        Math.min(r.x + r.w, vp.x + vp.w) - Math.max(r.x, vp.x) > 80 &&
        Math.min(r.y + r.h, vp.y + vp.h) - Math.max(r.y, vp.y) > 80,
    );
    if (!overlaps) {
      out.push({ ...vp, connected: false });
    }
  }
  return out;
});

const activeScreen = computed<VirtualScreen | null>(() => {
  if (!editorTab.value.startsWith("screen:")) return null;
  const id = editorTab.value.slice(7);
  return screens.value.find((s) => s.id === id) ?? null;
});

function addVirtualScreenPreset(w: number, h: number, side: "right" | "left" | "top" | "bottom") {
  const all = screens.value;
  const primary = all[0] ?? { x: 0, y: 0, w: safeScreenW.value, h: safeScreenH.value };
  let x = Math.max(...all.map((s) => s.x + s.w));
  let y = primary.y;
  if (side === "left") {
    x = Math.min(...all.map((s) => s.x)) - w;
  } else if (side === "top") {
    x = primary.x;
    y = Math.min(...all.map((s) => s.y)) - h;
  } else if (side === "bottom") {
    x = primary.x;
    y = Math.max(...all.map((s) => s.y + s.h));
  }
  const idx = virtualPresets.value.length + 1;
  const scr: VirtualScreen = {
    id: `virt-${Date.now().toString(36)}`,
    name: `预设副屏 ${idx}`,
    x,
    y,
    w,
    h,
    connected: false,
  };
  virtualPresets.value = [...virtualPresets.value, scr];
  saveVirtualPresets();
  showAddScreen.value = false;
  editorTab.value = `screen:${scr.id}`;
}

function removeVirtualScreen(id: string) {
  virtualPresets.value = virtualPresets.value.filter((s) => s.id !== id);
  saveVirtualPresets();
  if (editorTab.value === `screen:${id}`) {
    editorTab.value = "all";
  }
}

/** 跨屏桌面包围盒（单屏模式只显示当前屏，总览模式包住所有已连接屏与预设屏） */
const dockDesktopBounds = computed<Rect>(() => {
  if (props.containerMode !== "dock") {
    return { x: 0, y: 0, w: safeScreenW.value, h: safeScreenH.value };
  }
  if (activeScreen.value) {
    return {
      x: activeScreen.value.x,
      y: activeScreen.value.y,
      w: activeScreen.value.w,
      h: activeScreen.value.h,
    };
  }
  let minX = Number.POSITIVE_INFINITY;
  let minY = Number.POSITIVE_INFINITY;
  let maxX = Number.NEGATIVE_INFINITY;
  let maxY = Number.NEGATIVE_INFINITY;
  for (const s of screens.value) {
    minX = Math.min(minX, s.x);
    minY = Math.min(minY, s.y);
    maxX = Math.max(maxX, s.x + s.w);
    maxY = Math.max(maxY, s.y + s.h);
  }
  for (const d of localDocks.value) {
    minX = Math.min(minX, d.x);
    minY = Math.min(minY, d.y);
    maxX = Math.max(maxX, d.x + Math.max(MIN_DOCK_W, d.w));
    maxY = Math.max(maxY, d.y + Math.max(MIN_DOCK_H, d.h));
  }
  if (!Number.isFinite(minX)) {
    return { x: 0, y: 0, w: safeScreenW.value, h: safeScreenH.value };
  }
  return { x: minX, y: minY, w: Math.max(safeScreenW.value, maxX - minX), h: Math.max(safeScreenH.value, maxY - minY) };
});

/** 画布自适应尺寸：独立模式按单屏，容器模式按跨屏包围盒 */
const canvasScale = computed(() => {
  const padW = 36;
  const padH = 36;
  const availW = Math.max(240, stageBounds.value.w - padW);
  const availH = Math.max(180, stageBounds.value.h - padH);
  const bw = props.containerMode === "dock" ? dockDesktopBounds.value.w : safeScreenW.value;
  const bh = props.containerMode === "dock" ? dockDesktopBounds.value.h : safeScreenH.value;
  return Math.min(availW / bw, availH / bh);
});

const canvasBoxStyle = computed(() => {
  const bw = props.containerMode === "dock" ? dockDesktopBounds.value.w : safeScreenW.value;
  const bh = props.containerMode === "dock" ? dockDesktopBounds.value.h : safeScreenH.value;
  return {
    width: `${Math.round(bw * canvasScale.value)}px`,
    height: `${Math.round(bh * canvasScale.value)}px`,
  };
});

const workAreaStyle = computed(() => {
  const wa = safeWorkArea.value;
  const bounds = props.containerMode === "dock" ? dockDesktopBounds.value : { x: 0, y: 0, w: safeScreenW.value, h: safeScreenH.value };
  return {
    left: `${((wa.x - bounds.x) / bounds.w) * 100}%`,
    top: `${((wa.y - bounds.y) / bounds.h) * 100}%`,
    width: `${(wa.w / bounds.w) * 100}%`,
    height: `${(wa.h / bounds.h) * 100}%`,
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
  () => props.docks,
  (next) => {
    if (!props.open || props.containerMode !== "dock") return;
    localDocks.value = cloneDocks(next);
    if (!localDocks.value.some((d) => d.id === selectedDockId.value)) {
      selectedDockId.value = localDocks.value[0]?.id ?? "";
    }
  },
  { deep: true },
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
    const d = sd.dock as DockContainerConfig;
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
    const items: DockSlotItem[] = keys.map((k, idx) => ({
      pid: idx + 1,
      hwnd: idx + 1,
      accountKey: k,
      label: accounts.find((a) => a.accountKey === k)?.name || k,
      isPrimary: pk.includes(k) || (!pk.length && idx === 0),
      alive: true,
    }));
    const ws = buildSelDockWorkspace(d);
    const tree = workspaceToRuleTree(ws);
    const solved = solveRuleTree(tree, items, content.w, content.h, { slotBarH: 20, gap: 3 });
    return {
      dock: d,
      outerRect: sd.outerRect,
      contentRect: content,
      windows: solved.slots
        .filter((sl) => !sl.empty && sl.accountKey)
        .map((sl, i) => ({
          accountKey: sl.accountKey!,
          index: i,
          x: Math.round(content.x + sl.viewportRect.x),
          y: Math.round(content.y + sl.viewportRect.y),
          w: Math.round(sl.viewportRect.w),
          h: Math.round(sl.viewportRect.h),
          outerX: Math.round(content.x + sl.rect.x),
          outerY: Math.round(content.y + sl.rect.y),
          outerW: Math.round(sl.rect.w),
          outerH: Math.round(sl.rect.h),
          isPrimary: Boolean(sl.isPrimary),
          slotLabel: sl.label || sl.accountKey!,
        })),
    };
  });
});

const selDockRuleTree = computed<RuleNode>(() => {
  if (!selDockWorkspace.value) {
    return workspaceToRuleTree(buildInitialWorkspace("auto", [], "dock-main", "容器", false));
  }
  return workspaceToRuleTree(selDockWorkspace.value);
});

const selDockRuleAccounts = computed(() => {
  if (!selDock.value) return [];
  const pk = selDock.value.primaryKeys ?? [];
  const byKey = new Map(props.accounts.map((a) => [a.accountKey, a]));
  return selDock.value.accountKeys
    .filter((k) => byKey.has(k))
    .map((k, idx) => ({
      accountKey: k,
      name: byKey.get(k)!.name,
      isPrimary: pk.includes(k) || (!pk.length && idx === 0),
    }));
});

function onUpdateSelDockRuleTree(nextTree: RuleNode) {
  if (!selDockWorkspace.value) return;
  saveSelDockWorkspace({ ...selDockWorkspace.value, ruleTree: nextTree });
}

function clampRectToScreen(r: Rect, scr: VirtualScreen): Rect {
  const w = Math.max(MIN_DOCK_W, Math.min(scr.w, Math.round(r.w)));
  const h = Math.max(MIN_DOCK_H, Math.min(scr.h, Math.round(r.h)));
  const x = Math.max(scr.x, Math.min(scr.x + scr.w - w, Math.round(r.x)));
  const y = Math.max(scr.y, Math.min(scr.y + scr.h - h, Math.round(r.y)));
  return { x, y, w, h };
}

function pickTargetScreenForRect(r: Rect): VirtualScreen {
  if (activeScreen.value) return activeScreen.value;
  const cx = r.x + r.w / 2;
  const cy = r.y + r.h / 2;
  for (const s of screens.value) {
    if (cx >= s.x && cx <= s.x + s.w && cy >= s.y && cy <= s.y + s.h) {
      return s;
    }
  }
  let best = screens.value[0];
  let bestDist = Number.POSITIVE_INFINITY;
  for (const s of screens.value) {
    const sx = Math.max(s.x, Math.min(s.x + s.w, cx));
    const sy = Math.max(s.y, Math.min(s.y + s.h, cy));
    const dist = (cx - sx) ** 2 + (cy - sy) ** 2;
    if (dist < bestDist) {
      bestDist = dist;
      best = s;
    }
  }
  return best;
}

function moveDockToScreen(scr: VirtualScreen) {
  if (!selDock.value) return;
  const clamped = clampRectToScreen(
    { x: scr.x + 24, y: scr.y + 24, w: Math.min(selDock.value.w, scr.w - 48), h: Math.min(selDock.value.h, scr.h - 48) },
    scr,
  );
  selDock.value.x = clamped.x;
  selDock.value.y = clamped.y;
  selDock.value.w = clamped.w;
  selDock.value.h = clamped.h;
  selDock.value.monitor = scr.id === screens.value[0]?.id ? "primary" : "secondary";
}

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
    if (activeDrag.kind === "dock") {
      const raw: Rect = { x: b.x + dx, y: b.y + dy, w: b.w, h: b.h };
      const targetScr = pickTargetScreenForRect(raw);
      const clamped = clampRectToScreen(raw, targetScr);
      const d = localDocks.value.find((x) => x.id === activeDrag!.id);
      if (d) {
        d.monitor = targetScr.id === screens.value[0]?.id ? "primary" : "secondary";
      }
      guides.value = [];
      applyRectToTarget("dock", activeDrag.id, clamped);
      return;
    }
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

  const targetScr = activeDrag.kind === "dock" ? pickTargetScreenForRect(b) : null;
  const maxBoundE = targetScr ? targetScr.x + targetScr.w : safeScreenW.value;
  const minBoundW = targetScr ? targetScr.x : 0;
  const maxBoundS = targetScr ? targetScr.y + targetScr.h : safeScreenH.value;
  const minBoundN = targetScr ? targetScr.y : 0;
  if (dir.includes("e")) {
    const raw = Math.min(maxBoundE, Math.max(left + minW, right + dx));
    const sn = snapValue(raw, xs);
    right = Math.min(maxBoundE, Math.max(left + minW, sn.v));
    if (sn.hit !== undefined) newGuides.push({ x: sn.hit });
  }
  if (dir.includes("w")) {
    const raw = Math.max(minBoundW, Math.min(right - minW, left + dx));
    const sn = snapValue(raw, xs);
    left = Math.max(minBoundW, Math.min(right - minW, sn.v));
    if (sn.hit !== undefined) newGuides.push({ x: sn.hit });
  }
  if (dir.includes("s")) {
    const raw = Math.min(maxBoundS, Math.max(top + minH, bottom + dy));
    const sn = snapValue(raw, ys);
    bottom = Math.min(maxBoundS, Math.max(top + minH, sn.v));
    if (sn.hit !== undefined) newGuides.push({ y: sn.hit });
  }
  if (dir.includes("n")) {
    const raw = Math.max(minBoundN, Math.min(bottom - minH, top + dy));
    const sn = snapValue(raw, ys);
    top = Math.max(minBoundN, Math.min(bottom - minH, sn.v));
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
  if (selDock.value.layoutJson) {
    // 同步清理或重建内部工作区
    syncDockWorkspaceWithAccounts(selDock.value);
  }
}

function addDockInModal() {
  const idx = localDocks.value.length + 1;
  const id = `dock-${Date.now()}-${idx}`;
  const targetScr = activeScreen.value ?? screens.value[0];
  const w = Math.min(960, Math.max(MIN_DOCK_W, Math.round(targetScr.w * 0.52)));
  const h = Math.min(640, Math.max(MIN_DOCK_H, Math.round(targetScr.h * 0.62)));
  const offset = ((idx - 1) % 5) * 36;
  const clamped = clampRectToScreen(
    { x: targetScr.x + 24 + offset, y: targetScr.y + 24 + offset, w, h },
    targetScr,
  );
  const next: DockContainerConfig = {
    id,
    name: `容器 ${idx}`,
    monitor: targetScr.id === screens.value[0]?.id ? "primary" : "secondary",
    x: clamped.x,
    y: clamped.y,
    w: clamped.w,
    h: clamped.h,
    preset: "auto",
    autoSwapFocus: false,
    primaryKeys: [],
    accountKeys: [],
  };
  localDocks.value.push(next);
  selectedDockId.value = id;
}

function ownerDockNameFor(accKey: string, excludeDockId?: string): string {
  const owner = localDocks.value.find((d) => d.id !== excludeDockId && d.accountKeys.includes(accKey));
  return owner?.name || "";
}

function removeDockInModal(id: string) {
  if (localDocks.value.length <= 1) return;
  localDocks.value = localDocks.value.filter((d) => d.id !== id);
  if (selectedDockId.value === id) {
    selectedDockId.value = localDocks.value[0]?.id ?? "";
  }
}

function moveDockAccountOrder(accKey: string, delta: -1 | 1) {
  if (!selDock.value) return;
  const list = selDock.value.accountKeys;
  const idx = list.indexOf(accKey);
  const nextIdx = idx + delta;
  if (idx < 0 || nextIdx < 0 || nextIdx >= list.length) return;
  const [item] = list.splice(idx, 1);
  list.splice(nextIdx, 0, item);
  if (selDock.value.layoutJson) {
    selDock.value.layoutJson = undefined;
  }
}

function buildSelDockWorkspace(d: DockContainerConfig): DockWorkspaceState {
  const accMap = new Map(props.accounts.map((a) => [a.accountKey, a]));
  const pk = d.primaryKeys ?? [];
  const items: DockSlotItem[] = (d.accountKeys ?? [])
    .filter((k) => accMap.has(k))
    .map((k, idx) => ({
      pid: idx + 1,
      hwnd: idx + 1,
      accountKey: k,
      label: accMap.get(k)?.name || k,
      isPrimary: pk.includes(k) || (!pk.length && idx === 0),
      alive: true,
    }));
  if (d.layoutJson) {
    try {
      const parsed = JSON.parse(d.layoutJson) as DockWorkspaceState;
      if (parsed && typeof parsed === "object" && Array.isArray(parsed.centerSlots)) {
        return parsed;
      }
    } catch {
      // 回退默认构建
    }
  }
  return buildInitialWorkspace(normalizePresetId(d.preset), items, d.id, d.name, Boolean(d.autoSwapFocus));
}

function syncDockWorkspaceWithAccounts(d: DockContainerConfig) {
  const ws = buildSelDockWorkspace(d);
  const accMap = new Map(props.accounts.map((a) => [a.accountKey, a]));
  const pk = d.primaryKeys ?? [];
  const items: DockSlotItem[] = (d.accountKeys ?? [])
    .filter((k) => accMap.has(k))
    .map((k, idx) => ({
      pid: idx + 1,
      hwnd: idx + 1,
      accountKey: k,
      label: accMap.get(k)?.name || k,
      isPrimary: pk.includes(k) || (!pk.length && idx === 0),
      alive: true,
    }));
  const comp = recommendWidgetCompositions(Math.max(1, items.length), Math.max(480, d.w - 2), Math.max(320, d.h - 36))[0];
  if (comp) {
    d.preset = "custom";
    d.layoutJson = JSON.stringify(applyWidgetComposition(ws, comp, items));
  }
}

const selDockWorkspace = computed<DockWorkspaceState | null>(() => {
  if (!selDock.value) return null;
  return buildSelDockWorkspace(selDock.value);
});

const selDockRecommendations = computed<WidgetComposition[]>(() => {
  if (!selDock.value) return [];
  return recommendWidgetCompositions(
    Math.max(1, selDock.value.accountKeys.length),
    Math.max(480, selDock.value.w - 2),
    Math.max(320, selDock.value.h - 36),
  );
});

const selDockInsideSolved = computed<SolvedWidgetWorkspace | null>(() => {
  if (!selDock.value || !selDockWorkspace.value) return null;
  return solveWidgetWorkspaceRects(
    selDockWorkspace.value,
    Math.max(480, selDock.value.w - 2),
    Math.max(320, selDock.value.h - 36),
    DOCK_CHROME,
  );
});

function saveSelDockWorkspace(ws: DockWorkspaceState) {
  if (!selDock.value) return;
  selDock.value.preset = "custom";
  selDock.value.layoutJson = JSON.stringify(ws);
}

function applySelDockComposition(comp: WidgetComposition) {
  if (!selDock.value || !selDockWorkspace.value) return;
  const accMap = new Map(props.accounts.map((a) => [a.accountKey, a]));
  const pk = selDock.value.primaryKeys ?? [];
  const items: DockSlotItem[] = selDock.value.accountKeys
    .filter((k) => accMap.has(k))
    .map((k, idx) => ({
      pid: idx + 1,
      hwnd: idx + 1,
      accountKey: k,
      label: accMap.get(k)?.name || k,
      isPrimary: pk.includes(k) || (!pk.length && idx === 0),
      alive: true,
    }));
  saveSelDockWorkspace(applyWidgetComposition(selDockWorkspace.value, comp, items));
}

function toggleSelDockSidebar(side: DockSide) {
  if (!selDockWorkspace.value) return;
  const ws = selDockWorkspace.value;
  const next = ws.sidebars[side] ? removeSidebar(ws, side) : addSidebar(ws, side);
  saveSelDockWorkspace({ ...next, ruleTree: undefined });
}

function setSelDockVacancy(zone: DockZoneId, mode: DockVacancyMode, cap?: number) {
  if (!selDockWorkspace.value) return;
  saveSelDockWorkspace({
    ...setZoneVacancyMode(selDockWorkspace.value, zone, mode, cap),
    ruleTree: undefined,
  });
}

function onInsideSlotDrop(targetKey: string) {
  const srcKey = dragSourceKey.value;
  dragSourceKey.value = "";
  if (!srcKey || srcKey === targetKey || !selDockWorkspace.value) return;
  const ws = selDockWorkspace.value;
  const findPid = (k: string): number => {
    const c = ws.centerSlots.find((s) => s.accountKey === k);
    if (c) return c.pid;
    for (const side of ["top", "right", "left", "bottom"] as const) {
      const s = ws.sidebars[side]?.slots.find((x) => x.accountKey === k);
      if (s) return s.pid;
    }
    return 0;
  };
  const pA = findPid(srcKey);
  const pB = findPid(targetKey);
  if (pA && pB) {
    saveSelDockWorkspace({ ...swapSlotsInWorkspace(ws, pA, pB), ruleTree: undefined });
  }
}

function moveSelDockKeyToZone(accKey: string, zone: DockZoneId) {
  if (!selDockWorkspace.value) return;
  const ws = selDockWorkspace.value;
  const all = [
    ...ws.centerSlots,
    ...(["top", "right", "left", "bottom"] as const).flatMap((s) => ws.sidebars[s]?.slots ?? []),
  ];
  const slot = all.find((x) => x.accountKey === accKey);
  if (!slot) return;
  saveSelDockWorkspace({ ...moveSlotToZone(ws, slot.pid, zone), ruleTree: undefined });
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
            <div v-if="containerMode === 'dock'" class="le-seg" role="tablist" aria-label="画布视图">
              <button
                type="button"
                class="le-seg-btn"
                :class="{ on: dockEditorView === 'desktop' }"
                @click="dockEditorView = 'desktop'"
              >
                桌面排布
              </button>
              <button
                type="button"
                class="le-seg-btn"
                :class="{ on: dockEditorView === 'inside' }"
                @click="dockEditorView = 'inside'"
              >
                容器内编排
              </button>
            </div>
            <button
              v-if="containerMode === 'dock'"
              type="button"
              class="tbtn"
              title="新增一个聚合容器"
              @click="addDockInModal"
            >
              + 新建容器
            </button>
            <button
              v-if="containerMode === 'dock' && selDock"
              type="button"
              class="tbtn"
              :disabled="localDocks.length <= 1"
              title="删除当前选中的容器"
              @click="removeDockInModal(selDock.id)"
            >
              删除容器
            </button>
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
              v-if="containerMode === 'independent'"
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

        <!-- IDE 式屏幕与规则树页签栏（仅聚合容器模式） -->
        <div v-if="containerMode === 'dock'" class="le-ide-tabs">
          <button
            type="button"
            class="le-ide-tab"
            :class="{ on: editorTab === 'all' }"
            @click="editorTab = 'all'; dockEditorView = 'desktop'"
          >
            全部屏幕总览
          </button>
          <div v-for="scr in screens" :key="scr.id" class="le-ide-tab-wrap">
            <button
              type="button"
              class="le-ide-tab"
              :class="{ on: editorTab === `screen:${scr.id}`, virtual: !scr.connected }"
              @click="editorTab = `screen:${scr.id}`; dockEditorView = 'desktop'"
            >
              <span>{{ scr.name }} ({{ scr.w }}×{{ scr.h }})</span>
              <em v-if="!scr.connected">未连接</em>
            </button>
            <button
              v-if="!scr.connected"
              type="button"
              class="le-ide-tab-del"
              title="移除预设副屏"
              @click.stop="removeVirtualScreen(scr.id)"
            >
              ×
            </button>
          </div>
          <div class="le-add-scr-wrap">
            <button type="button" class="le-ide-tab add" @click="showAddScreen = !showAddScreen">
              + 预设副屏
            </button>
            <div v-if="showAddScreen" class="le-add-scr-pop">
              <div class="le-pop-row">
                <span>位置</span>
                <select v-model="customScreenSide">
                  <option value="right">主屏右侧</option>
                  <option value="left">主屏左侧</option>
                  <option value="top">主屏上方</option>
                  <option value="bottom">主屏下方</option>
                </select>
              </div>
              <div class="le-pop-presets">
                <button type="button" @click="addVirtualScreenPreset(1920, 1080, customScreenSide)">1920×1080</button>
                <button type="button" @click="addVirtualScreenPreset(2560, 1440, customScreenSide)">2560×1440</button>
                <button type="button" @click="addVirtualScreenPreset(3840, 2160, customScreenSide)">4K 3840×2160</button>
                <button type="button" @click="addVirtualScreenPreset(2560, 1080, customScreenSide)">带鱼屏 2560×1080</button>
                <button type="button" @click="addVirtualScreenPreset(1440, 2560, customScreenSide)">竖屏 1440×2560</button>
              </div>
              <div class="le-pop-custom">
                <input v-model.number="customScreenW" type="number" min="800" max="7680" />
                <span>×</span>
                <input v-model.number="customScreenH" type="number" min="600" max="4320" />
                <button type="button" class="sbtn on" @click="addVirtualScreenPreset(customScreenW, customScreenH, customScreenSide)">添加</button>
              </div>
            </div>
          </div>
          <button
            type="button"
            class="le-ide-tab tree"
            :class="{ on: editorTab === 'tree' }"
            @click="editorTab = 'tree'"
          >
            规则树 DIY（高级）
          </button>
        </div>

        <!-- 主体 -->
        <div v-if="containerMode === 'dock' && editorTab === 'tree' && selDock" class="le-body le-tree-body">
          <RuleTreeEditor
            :model-value="selDockRuleTree"
            :accounts="selDockRuleAccounts"
            :container-w="selDock.w"
            :container-h="selDock.h"
            @update:model-value="onUpdateSelDockRuleTree"
          />
        </div>
        <div v-else class="le-body">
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
              <template v-else-if="dockEditorView === 'desktop'">
                <div
                  v-for="scr in screens"
                  :key="scr.id"
                  class="le-screen-box"
                  :class="{ virtual: !scr.connected, active: activeScreen?.id === scr.id }"
                  :style="{
                    left: `${((scr.x - dockDesktopBounds.x) / Math.max(1, dockDesktopBounds.w)) * 100}%`,
                    top: `${((scr.y - dockDesktopBounds.y) / Math.max(1, dockDesktopBounds.h)) * 100}%`,
                    width: `${(scr.w / Math.max(1, dockDesktopBounds.w)) * 100}%`,
                    height: `${(scr.h / Math.max(1, dockDesktopBounds.h)) * 100}%`,
                  }"
                >
                  <button
                    type="button"
                    class="le-screen-badge"
                    title="点击切换到此屏幕沉浸编辑"
                    @click.stop="editorTab = `screen:${scr.id}`"
                  >
                    {{ scr.name }} {{ scr.w }}×{{ scr.h }}{{ scr.connected ? "" : "（预设）" }}
                  </button>
                </div>
                <div
                  v-for="sd in activeScreen ? solvedDocks.filter((x) => {
                    const cx = x.outerRect.x + x.outerRect.w / 2;
                    const cy = x.outerRect.y + x.outerRect.h / 2;
                    return cx >= activeScreen!.x && cx <= activeScreen!.x + activeScreen!.w && cy >= activeScreen!.y && cy <= activeScreen!.y + activeScreen!.h;
                  }) : solvedDocks"
                  :key="sd.dock.id"
                  class="le-dock"
                  :class="{ on: selectedDockId === sd.dock.id }"
                  :style="{
                    left: `${((sd.outerRect.x - dockDesktopBounds.x) / Math.max(1, dockDesktopBounds.w)) * 100}%`,
                    top: `${((sd.outerRect.y - dockDesktopBounds.y) / Math.max(1, dockDesktopBounds.h)) * 100}%`,
                    width: `${(sd.outerRect.w / Math.max(1, dockDesktopBounds.w)) * 100}%`,
                    height: `${(sd.outerRect.h / Math.max(1, dockDesktopBounds.h)) * 100}%`,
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

              <!-- 聚合容器内部编排视图 -->
              <template v-else>
                <div v-if="selDock && selDockInsideSolved" class="le-inside-wrap">
                  <div class="le-inside-head">
                    <b>{{ selDock.name }}</b>
                    <span>{{ selDock.w }}×{{ selDock.h }} · 主窗比例 {{ selDockInsideSolved.primaryAspect.toFixed(2) }} · 拖拽槽位可互换位置</span>
                  </div>
                  <div class="le-inside-box">
                    <div
                      v-for="(sl, idx) in selDockInsideSolved.slots"
                      :key="`${sl.zone}-${sl.slotIndex}-${sl.accountKey || 'empty'}`"
                      class="le-inside-slot"
                      :class="{ empty: sl.empty, primary: sl.isPrimary }"
                      :draggable="!sl.empty"
                      :style="{
                        left: `${(sl.rect.x / Math.max(1, selDock.w - 2)) * 100}%`,
                        top: `${(sl.rect.y / Math.max(1, selDock.h - 36)) * 100}%`,
                        width: `${(sl.rect.w / Math.max(1, selDock.w - 2)) * 100}%`,
                        height: `${(sl.rect.h / Math.max(1, selDock.h - 36)) * 100}%`,
                      }"
                      @dragstart="sl.accountKey && (dragSourceKey = sl.accountKey)"
                      @dragover.prevent
                      @drop="sl.accountKey && onInsideSlotDrop(sl.accountKey)"
                    >
                      <template v-if="!sl.empty">
                        <div class="le-inside-slot-top">
                          <span v-if="sl.isPrimary" class="le-tag-primary">主</span>
                          <b>{{ sl.label || sl.accountKey }}</b>
                        </div>
                        <small>{{ sl.zone }} · {{ sl.rect.w }}×{{ sl.rect.h }} ({{ sl.viewAspect.toFixed(2) }})</small>
                      </template>
                      <template v-else>
                        <small class="le-empty-label">虚线留位 #{{ idx + 1 }}</small>
                      </template>
                    </div>
                  </div>
                </div>
              </template>
            </div>
            <p class="le-stage-tip">
              屏幕基准 {{ safeScreenW }}×{{ safeScreenH }} · 拖动移动 · 四边与四角自由缩放 · {{ snapEnabled ? "已开启磁吸对齐" : "自由像素对齐" }}
            </p>
          </div>

          <!-- 右侧检查器 -->
          <aside class="le-side">
            <section v-if="containerMode === 'independent'" class="le-sec">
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
              <div v-if="localDocks.length > 1" class="le-dock-tabs">
                <button
                  v-for="d in localDocks"
                  :key="d.id"
                  type="button"
                  class="le-dock-tab"
                  :class="{ on: selectedDockId === d.id }"
                  @click="selectedDockId = d.id"
                >
                  {{ d.name }} ({{ d.accountKeys.length }})
                </button>
              </div>
              <div class="le-sec-head">
                <h4>容器属性</h4>
                <select v-model="selDock.monitor" class="le-sel">
                  <option value="primary">主屏幕</option>
                  <option value="secondary">副屏幕</option>
                  <option value="custom">自定义位置</option>
                </select>
              </div>
              <label class="le-field">名称<input v-model="selDock.name" type="text" /></label>
              <div class="le-scr-pills">
                <span class="le-label">快速归位屏幕：</span>
                <button
                  v-for="scr in screens"
                  :key="scr.id"
                  type="button"
                  class="sbtn"
                  @click="moveDockToScreen(scr)"
                >
                  {{ scr.name }}
                </button>
              </div>
              <div class="le-grid4">
                <label>X<input v-model.number="selDock.x" type="number" /></label>
                <label>Y<input v-model.number="selDock.y" type="number" /></label>
                <label>宽<input v-model.number="selDock.w" type="number" :min="MIN_DOCK_W" /></label>
                <label>高<input v-model.number="selDock.h" type="number" :min="MIN_DOCK_H" /></label>
              </div>

              <div class="le-subblock">
                <span class="le-label">小组件拼合方案（保持主号正常比例）</span>
                <div class="le-comp-list">
                  <button
                    v-for="comp in selDockRecommendations"
                    :key="comp.id"
                    type="button"
                    class="le-comp-btn"
                    @click="applySelDockComposition(comp)"
                  >
                    <b>{{ comp.label }}</b>
                    <small>{{ comp.desc }}</small>
                  </button>
                </div>
              </div>

              <div v-if="selDockWorkspace" class="le-subblock">
                <span class="le-label">侧栏与空缺策略（拉伸 / 虚线留位）</span>
                <div class="le-zone-bar">
                  <button
                    v-for="s in (['top', 'right', 'bottom', 'left'] as const)"
                    :key="s"
                    type="button"
                    class="sbtn"
                    :class="{ on: Boolean(selDockWorkspace.sidebars[s]) }"
                    @click="toggleSelDockSidebar(s)"
                  >
                    {{ s === 'top' ? '顶栏' : s === 'right' ? '右栏' : s === 'bottom' ? '底栏' : '左栏' }}
                  </button>
                </div>
                <div v-for="s in (['top', 'right', 'bottom', 'left'] as const)" :key="`vac-${s}`">
                  <div v-if="selDockWorkspace.sidebars[s]" class="le-zone-row">
                    <span>{{ s === 'top' ? '顶栏' : s === 'right' ? '右栏' : s === 'bottom' ? '底栏' : '左栏' }}</span>
                    <div class="le-pills">
                      <button
                        type="button"
                        :class="{ on: (selDockWorkspace.sidebars[s]?.vacancyMode || 'stretch') === 'stretch' }"
                        @click="setSelDockVacancy(s, 'stretch')"
                      >
                        拉伸填满
                      </button>
                      <button
                        type="button"
                        :class="{ on: selDockWorkspace.sidebars[s]?.vacancyMode === 'placeholder' }"
                        @click="setSelDockVacancy(s, 'placeholder', Math.max(selDockWorkspace.sidebars[s]?.capacity ?? 0, selDockWorkspace.sidebars[s]?.slots.length ?? 1, 2))"
                      >
                        虚线留位
                      </button>
                    </div>
                  </div>
                </div>
              </div>

              <div class="le-dock-accounts">
                <span class="le-label">当前容器已选（{{ selDock.accountKeys.length }}）</span>
                <div
                  v-for="a in accounts.filter((x) => selDock!.accountKeys.includes(x.accountKey))"
                  :key="a.accountKey"
                  class="le-acc-row"
                >
                  <label>
                    <input type="checkbox" checked @change="toggleDockAccount(a.accountKey)" />
                    <span>{{ a.name }}</span>
                  </label>
                  <div class="le-acc-tools">
                    <select
                      class="le-zone-sel"
                      title="分配到容器内区域"
                      @change="moveSelDockKeyToZone(a.accountKey, ($event.target as HTMLSelectElement).value as any)"
                    >
                      <option value="center">主区</option>
                      <option v-if="selDockWorkspace?.sidebars.top" value="top">顶栏</option>
                      <option v-if="selDockWorkspace?.sidebars.right" value="right">右栏</option>
                      <option v-if="selDockWorkspace?.sidebars.bottom" value="bottom">底栏</option>
                      <option v-if="selDockWorkspace?.sidebars.left" value="left">左栏</option>
                    </select>
                    <button type="button" class="le-ord-btn" title="上移" @click="moveDockAccountOrder(a.accountKey, -1)">↑</button>
                    <button type="button" class="le-ord-btn" title="下移" @click="moveDockAccountOrder(a.accountKey, 1)">↓</button>
                    <button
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

                <span class="le-label" style="margin-top: 6px;">未分配账号</span>
                <div
                  v-for="a in accounts.filter((x) => !selDock!.accountKeys.includes(x.accountKey) && !ownerDockNameFor(x.accountKey, selDock!.id))"
                  :key="`free-${a.accountKey}`"
                  class="le-acc-row"
                >
                  <label>
                    <input type="checkbox" :checked="false" @change="toggleDockAccount(a.accountKey)" />
                    <span>{{ a.name }}</span>
                  </label>
                </div>

                <template v-if="accounts.some((x) => ownerDockNameFor(x.accountKey, selDock!.id))">
                  <span class="le-label" style="margin-top: 6px;">已被其他容器占用</span>
                  <div
                    v-for="a in accounts.filter((x) => ownerDockNameFor(x.accountKey, selDock!.id))"
                    :key="`occ-${a.accountKey}`"
                    class="le-acc-row occupied"
                  >
                    <label>
                      <input type="checkbox" :checked="false" @change="toggleDockAccount(a.accountKey)" />
                      <span>{{ a.name }}</span>
                    </label>
                    <small class="le-occ-tag">在 {{ ownerDockNameFor(a.accountKey, selDock!.id) }}</small>
                  </div>
                </template>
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
.le-seg {
  display: inline-flex;
  background: #101012;
  border: 1px solid rgba(255, 255, 255, 0.1);
  border-radius: 6px;
  padding: 2px;
  gap: 2px;
}
.le-seg-btn {
  height: 22px;
  padding: 0 9px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: #a5a29c;
  font-size: 11px;
  cursor: pointer;
}
.le-seg-btn.on {
  background: #d8b47c;
  color: #141210;
  font-weight: 600;
}
.le-primary-screen-box {
  position: absolute;
  border: 1px dashed rgba(216, 180, 124, 0.35);
  background: rgba(216, 180, 124, 0.03);
  pointer-events: none;
  z-index: 2;
}
.le-primary-screen-box > span {
  position: absolute;
  left: 6px;
  top: 4px;
  font-size: 10px;
  color: rgba(216, 180, 124, 0.72);
}
.le-inside-wrap {
  position: absolute;
  inset: 14px;
  display: flex;
  flex-direction: column;
  background: #101012;
  border: 1px solid rgba(216, 180, 124, 0.35);
  border-radius: 8px;
  overflow: hidden;
}
.le-inside-head {
  height: 30px;
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 10px;
  background: #161619;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
  font-size: 12px;
  color: #f4f2ef;
}
.le-inside-head span {
  font-size: 11px;
  color: #a5a29c;
}
.le-inside-box {
  position: relative;
  flex: 1;
  margin: 6px;
}
.le-inside-slot {
  position: absolute;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: #18181c;
  border-radius: 4px;
  padding: 6px 8px;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  cursor: grab;
  overflow: hidden;
}
.le-inside-slot.primary {
  border-color: rgba(216, 180, 124, 0.7);
  background: rgba(216, 180, 124, 0.08);
}
.le-inside-slot.empty {
  border: 1px dashed rgba(255, 255, 255, 0.22);
  background: rgba(255, 255, 255, 0.02);
  cursor: default;
  align-items: center;
  justify-content: center;
}
.le-inside-slot-top {
  display: flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
  color: #f4f2ef;
}
.le-inside-slot small {
  font-size: 10px;
  color: #a5a29c;
}
.le-tag-primary {
  padding: 0 4px;
  border-radius: 3px;
  background: #d8b47c;
  color: #141210;
  font-size: 10px;
  font-weight: 600;
}
.le-empty-label {
  color: #77736d;
  font-size: 11px;
}
.le-dock-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin-bottom: 6px;
}
.le-dock-tab {
  padding: 3px 8px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #161619;
  color: #a5a29c;
  font-size: 11px;
  cursor: pointer;
}
.le-dock-tab.on {
  border-color: #d8b47c;
  color: #d8b47c;
  background: rgba(216, 180, 124, 0.12);
}
.le-subblock {
  display: flex;
  flex-direction: column;
  gap: 5px;
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
}
.le-comp-list {
  display: grid;
  grid-template-columns: 1fr;
  gap: 4px;
}
.le-comp-btn {
  text-align: left;
  padding: 5px 8px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.1);
  background: #161619;
  color: #f4f2ef;
  cursor: pointer;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.le-comp-btn:hover {
  border-color: #d8b47c;
}
.le-comp-btn b {
  font-size: 11px;
}
.le-comp-btn small {
  font-size: 10px;
  color: #a5a29c;
}
.le-zone-bar {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.sbtn.on {
  border-color: #d8b47c;
  color: #d8b47c;
  background: rgba(216, 180, 124, 0.12);
}
.le-zone-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 11px;
  color: #a5a29c;
  padding: 2px 0;
}
.le-acc-tools {
  display: flex;
  align-items: center;
  gap: 3px;
}
.le-zone-sel {
  height: 20px;
  padding: 0 4px;
  border-radius: 3px;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: #101012;
  color: #cfccc6;
  font-size: 10px;
}
.le-ord-btn {
  width: 18px;
  height: 18px;
  border-radius: 3px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #161619;
  color: #a5a29c;
  font-size: 10px;
  cursor: pointer;
  padding: 0;
}
.le-ord-btn:hover {
  border-color: #d8b47c;
  color: #f4f2ef;
}
.le-ide-tabs {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  padding: 6px 14px;
  background: #101012;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}
.le-ide-tab-wrap {
  display: inline-flex;
  align-items: center;
}
.le-ide-tab {
  height: 26px;
  padding: 0 10px;
  border-radius: 5px;
  border: 1px solid rgba(255, 255, 255, 0.1);
  background: #161619;
  color: #a5a29c;
  font-size: 11px;
  cursor: pointer;
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
.le-ide-tab.on {
  border-color: #d8b47c;
  background: rgba(216, 180, 124, 0.16);
  color: #d8b47c;
  font-weight: 600;
}
.le-ide-tab.virtual em {
  font-style: normal;
  font-size: 10px;
  padding: 0 4px;
  border-radius: 3px;
  background: rgba(255, 255, 255, 0.08);
}
.le-ide-tab.tree {
  margin-left: auto;
}
.le-ide-tab-del {
  margin-left: -4px;
  height: 26px;
  width: 20px;
  border: 1px solid rgba(255, 255, 255, 0.1);
  border-left: none;
  border-radius: 0 5px 5px 0;
  background: #161619;
  color: #a5a29c;
  cursor: pointer;
}
.le-add-scr-wrap {
  position: relative;
}
.le-add-scr-pop {
  position: absolute;
  top: 32px;
  left: 0;
  width: 250px;
  padding: 10px;
  background: #161619;
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 6px;
  z-index: 200;
  display: flex;
  flex-direction: column;
  gap: 8px;
  box-shadow: 0 14px 30px rgba(0, 0, 0, 0.65);
}
.le-pop-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 11px;
  color: #a5a29c;
}
.le-pop-row select {
  height: 24px;
  background: #09090a;
  color: #f4f2ef;
  border: 1px solid rgba(255, 255, 255, 0.12);
  border-radius: 4px;
}
.le-pop-presets {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.le-pop-presets button {
  padding: 3px 6px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #101012;
  color: #cfccc6;
  font-size: 10px;
  cursor: pointer;
}
.le-pop-presets button:hover {
  border-color: #d8b47c;
  color: #d8b47c;
}
.le-pop-custom {
  display: flex;
  align-items: center;
  gap: 4px;
}
.le-pop-custom input {
  width: 64px;
  height: 24px;
  padding: 0 5px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #09090a;
  color: #f4f2ef;
  font-size: 11px;
}
.le-tree-body {
  padding: 12px;
  flex: 1;
  min-height: 0;
}
.le-screen-box {
  position: absolute;
  border: 1px dashed rgba(216, 180, 124, 0.4);
  background: rgba(216, 180, 124, 0.03);
  z-index: 2;
}
.le-screen-box.virtual {
  border-color: rgba(255, 255, 255, 0.22);
  background: rgba(255, 255, 255, 0.02);
}
.le-screen-badge {
  position: absolute;
  left: 6px;
  top: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: rgba(16, 16, 18, 0.85);
  color: #d8b47c;
  font-size: 10px;
  padding: 1px 6px;
  border-radius: 3px;
  cursor: pointer;
}
.le-scr-pills {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px;
  margin-top: 4px;
}
.le-acc-row.occupied {
  opacity: 0.68;
}
.le-occ-tag {
  font-size: 10px;
  color: #d8b47c;
}
</style>
