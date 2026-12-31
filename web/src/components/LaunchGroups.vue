<script lang="ts">
// 切回账号页时保留编辑副本；只缓存草稿，已保存数据仍以后端为准。
const draftSessions = new WeakMap<
  object,
  { selected: string; drafts: Map<string, { value: string; baseline: string }> }
>();
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useDialog } from "naive-ui";
import {
  Play,
  Plus,
  Save,
  Trash2,
  Copy,
  X,
  Search,
  Crosshair,
  Grid2x2,
  ChevronUp,
  ChevronDown,
  Settings2,
  Monitor,
  Code2,
  Maximize2,
  Star,
  Box,
  Sparkles,
  Layers,
  SlidersHorizontal,
  ExternalLink,
} from "lucide-vue-next";
import type {
  Account,
  DockContainerConfig,
  LaunchGroup,
  LaunchSlot,
  LauncherStore,
} from "../shellkit/contract";
import {
  channelLabel,
  canonicalLayout,
  layoutLabel,
} from "../shellkit/contract";
import { demoUi } from "../shellkit/ui";
import { refresh } from "../composables/useAppState";
import { useLayoutPlan } from "../composables/useLayoutPlan";
import { maskName } from "../composables/useMask";
import {
  BUILTIN_TEMPLATES,
  loadCustomTemplates,
  deleteCustomTemplate,
  solveComposeLayout,
  solveDocksLayout,
  updateComposeSplitWeight,
  type ComposeTemplate,
  type LayoutSplitter,
  type SolvedDock,
} from "../layout/composeLayout";
import {
  DOCK_CHROME,
  FREE_CHROME,
  PRESET_META,
  normalizePresetId,
  presetRects,
  workspaceRects,
  type PresetId,
} from "../dock/presetLayout";
import {
  SIDE_LABEL,
  addSidebar,
  buildInitialWorkspace,
  removeSidebar,
  setZoneVacancyMode,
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
  suggestContainerSplit,
  type SolvedWidgetWorkspace,
  type WidgetComposition,
} from "../dock/widgetBlocks";
import {
  loadSavedRuleTemplates,
  recommendRuleTrees,
  solveRuleTree,
  workspaceToRuleTree,
  type RuleTreeTemplate,
  type SolvedRuleTree,
} from "../dock/ruleTree";
import { migrateTemplateToPreset } from "./presetMigration";
import LayoutMiniThumb from "./LayoutMiniThumb.vue";
import ComposeCodeDrawer from "./ComposeCodeDrawer.vue";
import LayoutEditorModal from "./LayoutEditorModal.vue";
import PresetPicker from "./PresetPicker.vue";

const props = defineProps<{ store: LauncherStore; embedded?: boolean }>();
const emit = defineEmits<{ close: [] }>();
const store = props.store;
const dialog = useDialog();
const session = draftSessions.get(store) ?? { selected: "", drafts: new Map() };
draftSessions.set(store, session);
const clone = <T,>(v: T): T => JSON.parse(JSON.stringify(v));
const q = ref("");
const gid = ref(session.selected);
const draft = ref<LaunchGroup | null>(null);
const baseline = ref("");
const slotKey = ref("");
const showSettings = ref(false);
const showAdd = ref(false);
const addQuery = ref("");
const addTag = ref("");
const note = ref("");
const error = ref("");
const layoutNotice = ref("");
const busy = ref<"" | "save" | "launch" | "capture" | "create" | "delete">("");
const pending = ref<
  | null
  | { kind: "switch"; id: string }
  | { kind: "new" }
  | { kind: "close" }
  | { kind: "delete" }
>(null);
const physical = ref<{
  w: number;
  h: number;
  workArea?: { x: number; y: number; w: number; h: number };
}>({ w: 0, h: 0 });
const dirty = computed(
  () => !!draft.value && JSON.stringify(draft.value) !== baseline.value,
);
const tempDraft = ref<LaunchGroup | null>(null);
const customTemplates = ref<ComposeTemplate[]>(loadCustomTemplates());
const showCodeDrawer = ref(false);
const showEditorModal = ref(false);
const activeDockId = ref("");
const showSmartSplit = ref(false);
const showBlockAttrs = ref(false);

/** 内置模板兜底（custom 预设下没有任何模板/DSL 时的 Compose 回退） */
const FALLBACK_TPL = BUILTIN_TEMPLATES[0];

/**
 * 全部可用模板（15 套内置 + 用户自定义），仅供 custom 预设下按 id 反查
 * 模板名 / DSL 用；内置模板的界面入口已换成 PresetPicker 的 5 套预设。
 */
const allTemplates = computed<ComposeTemplate[]>(() => [
  ...BUILTIN_TEMPLATES,
  ...customTemplates.value.map((t) => ({ ...t, category: "custom" as const })),
]);

/** 当前生效的预设：容器模式取当前容器，独立小窗取组本身；缺省 = auto */
const currentPreset = computed<PresetId>(() => {
  if (containerMode.value === "dock" && currentDock.value)
    return normalizePresetId(currentDock.value.preset);
  return normalizePresetId(draft.value?.preset);
});

/** 摘要里的自由小窗方案名：预设名 / 自定义模板名 / 多容器 */
const freeModeLabel = computed(() => {
  if (containerMode.value === "dock") return "多容器";
  if (currentPreset.value === "custom") return activeTemplateName.value;
  return PRESET_META[currentPreset.value].label;
});

/** 自动进入游戏总开关（undefined 当 true） */
const autoEnterMaster = computed({
  get: () => draft.value?.autoEnter !== false,
  set: (v: boolean) => {
    if (draft.value) draft.value.autoEnter = v;
  },
});

const list = computed(() => {
  const base = tempDraft.value ? [tempDraft.value, ...store.groups] : store.groups;
  return base.filter(
    (g) => !q.value || g.name.toLowerCase().includes(q.value.toLowerCase()),
  );
});

const windowMode = computed<"free" | "native" | "fullscreen">(() => {
  const g = draft.value;
  if (!g) return "native";
  if (g.windowMode) return g.windowMode;
  if (g.layout === "fullscreen") return "fullscreen";
  return g.smallWindow ? "free" : "native";
});

const containerMode = computed<"independent" | "dock">(() =>
  draft.value?.containerMode === "dock" ? "dock" : "independent",
);

const activeTemplate = computed<ComposeTemplate>(() => {
  const id = draft.value?.templateId;
  return allTemplates.value.find((t) => t.id === id) ?? FALLBACK_TPL;
});

const activeTemplateName = computed(() => {
  if (!draft.value?.templateId) return "自定义模板";
  return activeTemplate.value.name;
});

const activeDsl = computed(
  () => draft.value?.composeDsl || activeTemplate.value.dsl,
);

const currentDock = computed<DockContainerConfig | null>(() => {
  const docks = draft.value?.docks ?? [];
  return docks.find((d) => d.id === activeDockId.value) ?? docks[0] ?? null;
});
const slots = computed(() => draft.value?.slots ?? []);
const accOf = (key: string) => store.accounts.find((a) => a.id === key);
const accountName = (a: Account) => (store.maskAll ? a.maskedName : a.name);
const slotName = (s: LaunchSlot) => {
  const a = accOf(s.accountKey);
  return a ? accountName(a) : store.maskAll ? "已删除的账号" : s.name;
};
// 后端错误也可能包含账号名；只转换展示文本，不修改草稿或真实账号。
const privateText = (text: string) => {
  if (!store.maskAll) return text;
  for (const a of [...store.accounts].sort(
    (a, b) => b.name.length - a.name.length,
  ))
    if (a.name) text = text.split(a.name).join(a.maskedName);
  for (const s of slots.value)
    if (!accOf(s.accountKey) && s.name)
      text = text.split(s.name).join("已删除的账号");
  return maskName(text);
};
const isMissing = (s: LaunchSlot) => !accOf(s.accountKey);
const enabled = computed(() => slots.value.filter((s) => !s.disabled));
const validEnabled = computed(() => enabled.value.filter((s) => !isMissing(s)));
const issues = computed(() =>
  enabled.value.filter(
    (s) =>
      isMissing(s) ||
      accOf(s.accountKey)?.cred === "expired" ||
      accOf(s.accountKey)?.regionBlocked,
  ),
);
const finalDisplay = (s: LaunchSlot) =>
  s.display ||
  draft.value?.defDisplay ||
  (draft.value?.layout === "fullscreen"
    ? "fullscreen"
    : accOf(s.accountKey)?.displayMode || "windowed");
const windows = computed(() =>
  validEnabled.value.filter((s) => finalDisplay(s) !== "fullscreen"),
);
const showWindowPositions = ref(false);
const showPositionControls = computed(
  () => draft.value?.layout !== "fullscreen" || (windows.value.length > 0 && showWindowPositions.value),
);
const layoutRequest = computed(() => ({
  count: windows.value.length,
  mode:
    draft.value?.layout === "fullscreen" && windows.value.length
      ? ""
      : draft.value?.layout || "",
  cols: draft.value?.cols || 0,
  rows: draft.value?.rows || 0,
  aspect: draft.value?.aspect || "",
  smallWindow: !!draft.value?.smallWindow,
}));
const planner = useLayoutPlan(store, layoutRequest);
const layoutPlan = planner.result;
const planLoading = planner.loading;
const planError = planner.error;
// 全屏组仍需按全部成员评估可切换的窗口方案，不能拿空窗口子集禁用菜单。
const optionPlanner = useLayoutPlan(
  store,
  computed(() => ({
    count:
      draft.value?.layout === "fullscreen"
        ? validEnabled.value.length
        : windows.value.length,
    mode: draft.value?.layout || "",
    cols: draft.value?.cols || 0,
    rows: draft.value?.rows || 0,
    aspect: draft.value?.aspect || "",
    smallWindow: !!draft.value?.smallWindow,
  })),
);
const modeOptions = computed(
  () => optionPlanner.result.value?.options ?? layoutPlan.value?.options ?? [],
);
// 全屏是整组的显示选择；显式窗口成员的子集规划不能覆盖它的选中态。
const effectiveMode = computed(() =>
  draft.value?.layout === "fullscreen"
    ? "fullscreen"
    : layoutPlan.value?.mode ?? canonicalLayout(draft.value?.layout || "tile"),
);
watch(layoutPlan, (p) => {
  if (p) physical.value = { w: p.screenW, h: p.screenH, workArea: p.workArea };
});
function chooseLayout(mode: string) {
  if (!draft.value || busy.value) return;
  draft.value.layout = canonicalLayout(mode);
  showWindowPositions.value = false;
  draft.value.defDisplay = mode === "fullscreen" ? "fullscreen" : "windowed";
  layoutNotice.value = "排列方案已更改，保存后生效；已记住的手动位置保持不变。";
}
const curSlot = computed(
  () =>
    slots.value.find((s) => s.accountKey === slotKey.value) ??
    slots.value[0] ??
    null,
);
const manual = computed(() => windows.value.some((s) => s.hasRect));
const savedRectsUsable = computed(
  () =>
    manual.value &&
    windows.value.every((s) => s.hasRect && s.w > 0 && s.h > 0) &&
    !!draft.value?.screenW &&
    (!physical.value.w ||
      (draft.value.screenW === physical.value.w &&
        draft.value.screenH === physical.value.h)),
);
const W = computed(() =>
  savedRectsUsable.value
    ? draft.value!.screenW
    : layoutPlan.value?.screenW || physical.value.w || 1920,
);
const H = computed(() =>
  savedRectsUsable.value
    ? draft.value!.screenH
    : layoutPlan.value?.screenH || physical.value.h || 1080,
);
const launchCapacityBad = computed(() => false);
const incomplete = computed(
  () =>
    manual.value &&
    windows.value.some((s) => !s.hasRect || s.w <= 0 || s.h <= 0),
);
const screenChanged = computed(
  () =>
    manual.value &&
    !!physical.value.w &&
    (draft.value?.screenW !== physical.value.w ||
      draft.value?.screenH !== physical.value.h),
);
const posWarning = computed(() =>
  screenChanged.value
    ? `屏幕尺寸与记录时不同，启动时将按“${layoutLabel(effectiveMode.value)}”重新排列。`
    : incomplete.value
      ? `部分启用窗口未记录位置，启动时将按“${layoutLabel(effectiveMode.value)}”重新排列。`
      : "",
);
const available = computed(() =>
  store.accounts.filter((a) => !slots.value.some((s) => s.accountKey === a.id)),
);
const tagPicks = computed(() => [
  ...new Set(available.value.flatMap((a) => a.tags)),
]);
const filteredAvailable = computed(() =>
  available.value.filter(
    (a) =>
      (!addQuery.value ||
        `${accountName(a)} ${channelLabel(a.channel)} ${a.tags.join(" ")}`
          .toLowerCase()
          .includes(addQuery.value.toLowerCase())) &&
      (!addTag.value || a.tags.includes(addTag.value)),
  ),
);
const QUALITIES = [
  { v: "", label: "跟随账号" },
  { v: "LowPower", label: "低功耗" },
  { v: "Default", label: "默认" },
  { v: "HighQuality", label: "高画质" },
  { v: "Presentation", label: "极致" },
];
const DISPLAYS = [
  { v: "", label: "跟随账号" },
  { v: "windowed", label: "窗口" },
  { v: "fullscreen", label: "全屏" },
];
const ASPECTS = [
  { v: "16:9", label: "16:9" },
  { v: "16:10", label: "16:10" },
  { v: "4:3", label: "4:3" },
  { v: "auto", label: "智能贴合" },
];
const PRIMARY_ASPECTS = [
  { v: "16:9", label: "16:9" },
  { v: "16:10", label: "16:10" },
  { v: "4:3", label: "4:3" },
  { v: "1:1", label: "1:1" },
  { v: "fill", label: "铺满" },
];
const AUX_ASPECTS = [
  { v: "fill", label: "铺满容器" },
  { v: "auto", label: "按数量适配" },
  { v: "1:1", label: "1:1" },
  { v: "4:3", label: "4:3" },
  { v: "16:9", label: "16:9" },
];
const GRID_COLS = 8;
const GRID_ROWS = 6;
const gridPickerOpen = ref(false);
const gridHover = ref<{ r: number; c: number } | null>(null);
const gridPickerEl = ref<HTMLElement | null>(null);
const showAspectControl = computed(
  () =>
    canonicalLayout(draft.value?.layout || "") === "tile" ||
    effectiveMode.value === "tile" ||
    !!draft.value?.smallWindow,
);
const gridBadgeLabel = computed(() =>
  draft.value?.cols && draft.value?.rows
    ? `${draft.value.cols}×${draft.value.rows} 网格`
    : "自动行列",
);
const gridHoverText = computed(() => {
  if (gridHover.value) {
    const { c, r } = gridHover.value;
    return `${c} 列 × ${r} 行（共 ${c * r} 格）`;
  }
  if (draft.value?.cols && draft.value?.rows) {
    return `${draft.value.cols} 列 × ${draft.value.rows} 行（共 ${draft.value.cols * draft.value.rows} 格）`;
  }
  return "自动行列（智能分配）";
});
function isCellActive(r: number, c: number) {
  if (gridHover.value) return c <= gridHover.value.c && r <= gridHover.value.r;
  return (
    !!draft.value?.cols &&
    !!draft.value?.rows &&
    c <= draft.value.cols &&
    r <= draft.value.rows
  );
}
function pickGrid(r: number, c: number) {
  if (!draft.value || busy.value) return;
  draft.value.cols = c;
  draft.value.rows = r;
  draft.value.layout = "tile";
  draft.value.defDisplay = "windowed";
  showWindowPositions.value = false;
  gridPickerOpen.value = false;
  gridHover.value = null;
}
function resetGrid() {
  if (!draft.value || busy.value) return;
  draft.value.cols = 0;
  draft.value.rows = 0;
  gridPickerOpen.value = false;
  gridHover.value = null;
}
const qualityLabel = (v: string) =>
  QUALITIES.find((x) => x.v === v)?.label || "跟随账号";

function remember() {
  session.selected = gid.value;
  if (draft.value && dirty.value)
    session.drafts.set(gid.value, {
      value: JSON.stringify(draft.value),
      baseline: baseline.value,
    });
  else if (draft.value) session.drafts.delete(gid.value);
}
/**
 * 旧数据归一化：缺 windowMode 时按 layout/smallWindow 推；
 * 缺 preset 时按旧 templateId 迁移（15 套模板 → 5 套预设 + 自定义，见
 * presetMigration.ts）；缺 autoEnter 当开；容器缺 preset 补 auto。
 * 不再把「没有模板」的组强行补 compact-grid —— 预设模式下没有模板也成立。
 */
function normalizeGroup(g: LaunchGroup | null): LaunchGroup | null {
  if (!g) return null;
  if (!g.windowMode) {
    g.windowMode =
      g.layout === "fullscreen"
        ? "fullscreen"
        : g.smallWindow
          ? "free"
          : "native";
  }
  if (!g.preset) g.preset = migrateTemplateToPreset(g.templateId, g.composeDsl);
  if (g.autoEnter === undefined) g.autoEnter = true;
  if (g.docks) for (const d of g.docks) if (!d.preset) d.preset = "auto";
  return g;
}

function loadGroup(id: string) {
  showWindowPositions.value = false;
  gridPickerOpen.value = false;
  gridHover.value = null;
  showCodeDrawer.value = false;
  remember();
  gid.value = id;
  const saved =
    tempDraft.value && tempDraft.value.id === id
      ? tempDraft.value
      : store.groups.find((g) => g.id === id);
  const cached = session.drafts.get(id);
  layoutNotice.value = "";
  const baseObj = saved ? normalizeGroup(clone(saved)) : null;
  draft.value = cached ? normalizeGroup(JSON.parse(cached.value)) : baseObj ? clone(baseObj) : null;
  activeDockId.value = draft.value?.docks?.[0]?.id ?? "";
  baseline.value =
    tempDraft.value && tempDraft.value.id === id
      ? ""
      : cached?.baseline ?? JSON.stringify(baseObj ?? null);
  slotKey.value = draft.value?.slots[0]?.accountKey ?? "";
  note.value = cached ? "已恢复未保存的修改" : "";
  error.value = "";
  showAdd.value = false;
  session.selected = id;
}
function requestAction(action: NonNullable<typeof pending.value>) {
  if (busy.value) return;
  if (action.kind === "delete" || dirty.value) pending.value = action;
  else void perform(action);
}
async function perform(action: NonNullable<typeof pending.value>) {
  pending.value = null;
  if (action.kind === "switch") loadGroup(action.id);
  else if (action.kind === "new") await createGroup();
  else if (action.kind === "close") emit("close");
  else await removeGroup();
}
async function resolvePending(save: boolean) {
  const action = pending.value;
  if (!action || busy.value) return;
  if (save && !(await commit())) return;
  if (!save && draft.value) {
    session.drafts.delete(gid.value);
    const saved = store.groups.find((g) => g.id === gid.value);
    draft.value = saved ? clone(saved) : null;
    baseline.value = JSON.stringify(draft.value);
  }
  await perform(action);
}
watch(
  () => demoUi.pendingGroupDraft,
  (pendingDraft) => {
    if (!pendingDraft) return;
    tempDraft.value = clone(pendingDraft);
    demoUi.pendingGroupDraft = null;
    loadGroup(tempDraft.value.id);
    note.value = "已从多开带入临时配置，可直接启动或存为启动组";
  },
  { immediate: true },
);

watch(
  () => store.groups,
  () => {
    if (busy.value || dirty.value || tempDraft.value) return;
    const id = store.groups.some((g) => g.id === gid.value)
      ? gid.value
      : (store.groups[0]?.id ?? "");
    // 轮询拿到相同配置时保留成员选择、添加面板和操作反馈。
    // 两侧都过 normalizeGroup 再比：旧数据缺 preset/autoEnter 时
    // 归一化结果不变，不会每秒触发一次无意义的重载。
    const saved = store.groups.find((g) => g.id === id);
    if (
      draft.value &&
      id === gid.value &&
      JSON.stringify(saved ? normalizeGroup(clone(saved)) : null) ===
        baseline.value
    )
      return;
    loadGroup(id);
  },
  { immediate: true, deep: true },
);
watch([draft, baseline], remember, { deep: true });
function beforeUnload(e: BeforeUnloadEvent) {
  if (dirty.value || session.drafts.size) {
    e.preventDefault();
    e.returnValue = "";
  }
}
function onDocPointerDown(e: PointerEvent) {
  if (
    gridPickerOpen.value &&
    gridPickerEl.value &&
    !gridPickerEl.value.contains(e.target as Node)
  ) {
    gridPickerOpen.value = false;
    gridHover.value = null;
  }
}
function onDocKeyDown(e: KeyboardEvent) {
  if (e.key === "Escape" && gridPickerOpen.value) {
    gridPickerOpen.value = false;
    gridHover.value = null;
  }
}
/** 页面重新获得焦点或切回前台时，自动刷新启动组列表以同步容器回写的新布局 */
function syncGroupsOnFocus() {
  if (document.visibilityState === "hidden") return;
  if (dirty.value || busy.value === "save" || !!busy.value) return;
  void refresh();
}
onMounted(() => {
  window.addEventListener("beforeunload", beforeUnload);
  window.addEventListener("pointerdown", onDocPointerDown);
  window.addEventListener("keydown", onDocKeyDown);
  window.addEventListener("focus", syncGroupsOnFocus);
  document.addEventListener("visibilitychange", syncGroupsOnFocus);
  void store
    .captureRects()
    .then((r) => {
      physical.value = { w: r.screenW, h: r.screenH, workArea: r.workArea };
    })
    .catch(() => {});
});
onBeforeUnmount(() => {
  remember();
  window.removeEventListener("beforeunload", beforeUnload);
  window.removeEventListener("pointerdown", onDocPointerDown);
  window.removeEventListener("keydown", onDocKeyDown);
  window.removeEventListener("focus", syncGroupsOnFocus);
  document.removeEventListener("visibilitychange", syncGroupsOnFocus);
  onBlockUp();
});
function failure(e: unknown) {
  error.value = e instanceof Error ? e.message : "操作未完成，请重试";
}
function validate() {
  if (!draft.value?.name.trim()) throw new Error("请先给这套启动组起个名字");
  for (const s of slots.value) {
    if (
      s.hasRect &&
      (![s.x, s.y, s.w, s.h].every(Number.isFinite) || s.w <= 0 || s.h <= 0)
    )
      throw new Error(`「${slotName(s)}」的窗口宽高必须大于 0`);
  }
}
async function saveDraft() {
  validate();
  const plan = await planner.ensure();
  if (draft.value && draft.value.layout !== "fullscreen")
    draft.value.layout = plan.mode;
  const value = clone(draft.value!);
  const wasTemp = !!value.isTemp;
  if (wasTemp) {
    value.id = "";
    delete value.isTemp;
  }
  value.name = value.name.trim();
  value.gapSec = 0;
  const saved = await store.saveGroup(value);
  session.drafts.delete(gid.value);
  if (wasTemp) tempDraft.value = null;
  baseline.value = JSON.stringify(saved);
  gid.value = saved.id;
  draft.value = clone(saved);
  session.selected = saved.id;
  return saved;
}
function discardTemp() {
  if (tempDraft.value) {
    session.drafts.delete(tempDraft.value.id);
    tempDraft.value = null;
  }
  loadGroup(store.groups[0]?.id ?? "");
}
async function commit() {
  if (!draft.value || busy.value) return false;
  busy.value = "save";
  error.value = "";
  note.value = "";
  try {
    await saveDraft();
    note.value = "已保存";
    return true;
  } catch (e) {
    failure(e);
    return false;
  } finally {
    busy.value = "";
  }
}
async function createGroup() {
  busy.value = "create";
  error.value = "";
  try {
    const saved = await store.saveGroup({
      id: "",
      name: `新启动组 ${store.groups.length + 1}`,
      layout: "tile",
      cols: 0,
      rows: 0,
      aspect: "",
      defMode: "",
      defFps: 0,
      defDisplay: "",
      stopFirst: true,
      autoWall: true,
      smallWindow: false,
      preset: "auto",
      autoEnter: true,
      gapSec: 0,
      screenW: 0,
      screenH: 0,
      slots: [],
    });
    q.value = "";
    loadGroup(saved.id);
    showSettings.value = true;
    showAdd.value = true;
  } catch (e) {
    failure(e);
  } finally {
    busy.value = "";
  }
}
async function sendGroupShortcut() {
  if (!draft.value || draft.value.isTemp || busy.value) return;
  if (dirty.value) {
    const ok = await commit();
    if (!ok) return;
  }
  await store.createGroupShortcut?.(draft.value.id);
}

async function copyGroup() {
  if (!draft.value || busy.value) return;
  busy.value = "create";
  error.value = "";
  try {
    validate();
    const saved = await store.saveGroup({
      ...clone(draft.value),
      id: "",
      name: `${draft.value.name} 副本`,
      gapSec: 0,
    });
    q.value = "";
    loadGroup(saved.id);
    note.value = "已复制当前配置，原组草稿已保留";
  } catch (e) {
    failure(e);
  } finally {
    busy.value = "";
  }
}
async function removeGroup() {
  if (!draft.value) return;
  busy.value = "delete";
  error.value = "";
  try {
    await store.deleteGroup(draft.value.id);
    session.drafts.delete(gid.value);
    draft.value = null;
    baseline.value = "null";
    loadGroup(store.groups[0]?.id ?? "");
  } catch (e) {
    failure(e);
  } finally {
    busy.value = "";
  }
}
async function launch() {
  if (!draft.value || busy.value || !validEnabled.value.length) return;
  busy.value = "launch";
  error.value = "";
  note.value = "正在保存并检查账号…";
  try {
    const saved = await saveDraft();
    note.value = "正在检查账号并启动，请稍候…";
    let result = await store.launchGroup(saved.id, false);
    if (!result.ok && result.needConfirm) {
      const failedList = result.failed?.length ? result.failed.join("、") : "未知账号";
      const confirmed = await new Promise<boolean>((resolve) => {
        let settled = false;
        const finish = (v: boolean) => {
          if (settled) return;
          settled = true;
          resolve(v);
        };
        dialog.warning({
          title: "部分账号凭证异常",
          content: `${result.message ? `${result.message}\n` : ""}异常账号：${failedList}\n是否跳过异常账号，继续启动其余 ${result.validCount ?? 0} 个账号？`,
          positiveText: "继续启动",
          negativeText: "取消",
          onPositiveClick: () => finish(true),
          onNegativeClick: () => finish(false),
          onClose: () => finish(false),
          onMaskClick: () => finish(false),
        });
      });
      if (!confirmed) {
        note.value = "";
        return;
      }
      note.value = "正在使用已签票据启动其余账号…";
      result = await store.launchGroup(saved.id, true);
    }
    if (!result.ok) throw new Error(result.message || "启动失败");
    note.value = result.message || "启动请求已完成";
  } catch (e) {
    note.value = "";
    failure(e);
  } finally {
    busy.value = "";
  }
}
function addSlot(a: Account) {
  if (!draft.value || slots.value.some((s) => s.accountKey === a.id)) return;
  draft.value.slots.push({
    accountKey: a.id,
    name: a.name,
    mode: "",
    fps: 0,
    display: "",
    disabled: false,
    x: 0,
    y: 0,
    w: 0,
    h: 0,
    hasRect: false,
    zOrder: slots.value.length + 1,
  });
  slotKey.value = a.id;
}
function addFiltered() {
  for (const a of [...filteredAvailable.value]) addSlot(a);
}
function removeSlot(i: number) {
  draft.value?.slots.splice(i, 1);
}
function move(i: number, dir: number) {
  const target = i + dir;
  if (!draft.value || target < 0 || target >= slots.value.length) return;
  draft.value.slots.splice(target, 0, draft.value.slots.splice(i, 1)[0]);
}
function setAuto() {
  for (const s of slots.value) s.hasRect = false;
  note.value = "已改为自动排列，保存后生效";
}
function autoRect(s: LaunchSlot) {
  const index = windows.value.indexOf(s);
  return (
    layoutPlan.value?.rects[index] ?? {
      x: 0,
      y: 0,
      w: 0,
      h: 0,
      zOrder: index + 1,
    }
  );
}
function rect(s: LaunchSlot) {
  return savedRectsUsable.value && s.hasRect
    ? { x: s.x, y: s.y, w: s.w, h: s.h }
    : autoRect(s);
}
const orderedLayers = computed(() =>
  slots.value
    .map((s, i) => ({ s, i, z: s.zOrder && s.zOrder > 0 ? s.zOrder : i + 1 }))
    .sort((a, b) => a.z - b.z || a.i - b.i)
    .map((x) => x.s),
);
const layerRank = (s: LaunchSlot) => orderedLayers.value.indexOf(s) + 1;
const layerText = (s: LaunchSlot) =>
  `层级 ${layerRank(s)}${layerRank(s) === slots.value.length ? " · 最前" : layerRank(s) === 1 ? " · 最后" : ""}`;
function blockStyle(s: LaunchSlot) {
  const r = rect(s);
  return {
    left: `${(r.x / W.value) * 100}%`,
    top: `${(r.y / H.value) * 100}%`,
    width: `${(r.w / W.value) * 100}%`,
    height: `${(r.h / H.value) * 100}%`,
    zIndex: layerRank(s),
    visibility:
      r.w > 0 && (!planLoading.value || s.hasRect)
        ? ("visible" as const)
        : ("hidden" as const),
  };
}
function materializePlan(
  plan: NonNullable<typeof layoutPlan.value>,
  replace = false,
) {
  if (!draft.value) return;
  const changed =
    draft.value.screenW !== plan.screenW ||
    draft.value.screenH !== plan.screenH;
  if (changed) for (const s of slots.value) s.hasRect = false;
  draft.value.screenW = plan.screenW;
  draft.value.screenH = plan.screenH;
  for (const [i, member] of windows.value.entries()) {
    const target = plan.rects[i];
    if (!target || target.w <= 0 || target.h <= 0)
      throw new Error("规划没有返回完整窗口位置，请重试");
    if (replace || !member.hasRect)
      Object.assign(member, target, {
        zOrder: member.zOrder || target.zOrder || i + 1,
        hasRect: true,
      });
  }
}
async function setManual() {
  if (busy.value || !windows.value.length) return;
  busy.value = "capture";
  error.value = "";
  try {
    const plan = await planner.ensure();
    materializePlan(plan);
    note.value =
      "已采用当前方案的实际尺寸和位置，可拖动微调；显示层级会一并保存。";
  } catch (e) {
    failure(e);
  } finally {
    busy.value = "";
  }
}
async function fillGrid() {
  if (!draft.value || busy.value || !windows.value.length) return;
  busy.value = "capture";
  error.value = "";
  try {
    const plan = await planner.ensure();
    materializePlan(plan, true);
    if (draft.value.layout !== "fullscreen") draft.value.layout = plan.mode;
    note.value = `已按“${layoutLabel(plan.mode)}”重新生成位置，记得保存。`;
  } catch (e) {
    failure(e);
  } finally {
    busy.value = "";
  }
}
async function setLayer(front: boolean) {
  if (!curSlot.value || busy.value) return;
  const selected = curSlot.value;
  if (windows.value.length && !manual.value) await setManual();
  if (error.value) return;
  const ordered = orderedLayers.value.filter((s) => s !== selected);
  front ? ordered.push(selected) : ordered.unshift(selected);
  ordered.forEach((s, i) => (s.zOrder = i + 1));
  note.value = "显示层级已调整，启动顺序不变；保存后还原。";
}
async function capture() {
  if (!draft.value || busy.value) return;
  busy.value = "capture";
  error.value = "";
  try {
    const r = await store.captureRects();
    const matched = r.rects.filter((x) =>
      windows.value.some((s) => s.accountKey === x.id),
    );
    if (!matched.length)
      throw new Error(
        "没有可记录的启用窗口。请先运行组内账号，摆好窗口后再试。",
      );
    if (!r.screenW || !r.screenH)
      throw new Error("未读到屏幕尺寸，本次没有修改位置");
    if (draft.value.screenW !== r.screenW || draft.value.screenH !== r.screenH)
      for (const s of slots.value) s.hasRect = false;
    draft.value.screenW = r.screenW;
    draft.value.screenH = r.screenH;
    physical.value = { w: r.screenW, h: r.screenH, workArea: r.workArea };
    for (const x of matched)
      Object.assign(slots.value.find((s) => s.accountKey === x.id)!, {
        x: x.x,
        y: x.y,
        w: x.w,
        h: x.h,
        hasRect: !x.fullscreen,
        zOrder: x.zOrder,
      });
    note.value = `已记录 ${matched.length} 个窗口，记得保存${matched.some((x) => x.fullscreen) ? "；全屏窗口记录为整屏大小" : ""}`;
  } catch (e) {
    failure(e);
  } finally {
    busy.value = "";
  }
}
function coordMin(key: "x" | "y" | "w" | "h") {
  if (key === "w")
    return draft.value?.smallWindow ? 320 : layoutPlan.value?.minW || 1024;
  if (key === "h")
    return draft.value?.smallWindow ? 180 : layoutPlan.value?.minH || 720;
  return undefined;
}
function updateCoord(s: LaunchSlot, key: "x" | "y" | "w" | "h", e: Event) {
  const value = Number((e.target as HTMLInputElement).value);
  if (!Number.isFinite(value)) return;
  const minVal = coordMin(key);
  s[key] =
    minVal !== undefined
      ? Math.max(minVal, Math.round(value))
      : Math.round(value);
  s.hasRect = true;
}
const dragInfo = ref<{
  key: string;
  startX: number;
  startY: number;
  x: number;
  y: number;
  width: number;
  height: number;
} | null>(null);
async function onBlockDown(e: PointerEvent, s: LaunchSlot) {
  if (busy.value || e.button !== 0) return;
  slotKey.value = s.accountKey;
  if (!draft.value) return;
  if (planLoading.value || !layoutPlan.value) {
    await setManual();
    return;
  }
  const box = (
    e.currentTarget as HTMLElement
  ).parentElement!.getBoundingClientRect();
  materializePlan(layoutPlan.value);
  dragInfo.value = {
    key: s.accountKey,
    startX: e.clientX,
    startY: e.clientY,
    x: s.x,
    y: s.y,
    width: box.width,
    height: box.height,
  };
  window.addEventListener("pointermove", onBlockMove);
  window.addEventListener("pointerup", onBlockUp, { once: true });
  window.addEventListener("pointercancel", onBlockUp, { once: true });
}
function onBlockMove(e: PointerEvent) {
  const d = dragInfo.value;
  const s = slots.value.find((s) => s.accountKey === d?.key);
  if (!d || !s) return;
  s.x = Math.max(
    0,
    Math.min(
      Math.max(0, W.value - s.w),
      Math.round(d.x + ((e.clientX - d.startX) / d.width) * W.value),
    ),
  );
  s.y = Math.max(
    0,
    Math.min(
      Math.max(0, H.value - s.h),
      Math.round(d.y + ((e.clientY - d.startY) / d.height) * H.value),
    ),
  );
}
function onBlockUp() {
  window.removeEventListener("pointermove", onBlockMove);
  window.removeEventListener("pointerup", onBlockUp);
  window.removeEventListener("pointercancel", onBlockUp);
  dragInfo.value = null;
}

/* ---- 自由小窗 + Compose 模板 + 聚合容器 + 自动进入全选 ---- */
const freeWorkArea = computed(() =>
  layoutPlan.value?.workArea && layoutPlan.value.workArea.w > 0
    ? layoutPlan.value.workArea
    : physical.value.workArea && physical.value.workArea.w > 0
      ? physical.value.workArea
      : { x: 0, y: 0, w: W.value, h: H.value - 48 },
);

/**
 * 内置预设的独立小窗求解：编辑器里看到的就是启动后的样子。
 * rect 是槽位外框、坐标相对可排区域左上角，画的时候加回工作区偏移。
 * custom 预设不走这里（沿用 freeSolved 的 Compose 求解）。
 */
const freePresetSolved = computed(() => {
  const p = currentPreset.value;
  if (p === "custom") return null;
  const keys = windows.value.map((s) => s.accountKey);
  const items = presetRects(
    p,
    keys,
    freeWorkArea.value.w,
    freeWorkArea.value.h,
    FREE_CHROME,
    draft.value?.primaryKeys ?? [],
  );
  return new Map(items.map((it) => [it.key, it.rect]));
});

/** custom 预设（或旧数据）的 Compose 求解，只在预设为 custom 时参与预览 */
const freeSolved = computed(() =>
  solveComposeLayout({
    dsl: activeDsl.value,
    accounts: windows.value.map((s) => ({ accountKey: s.accountKey, name: slotName(s) })),
    primaryKeys: draft.value?.primaryKeys ?? [],
    workArea: freeWorkArea.value,
    colsOverride: activeTemplate.value.supportsGridOverride ? draft.value?.cols || 0 : 0,
    rowsOverride: activeTemplate.value.supportsGridOverride ? draft.value?.rows || 0 : 0,
    primaryAspect: draft.value?.primaryAspect || "16:9",
    auxAspect: draft.value?.auxAspect || "fill",
  }),
);

const curPrimaryAspect = computed(() =>
  containerMode.value === "dock" && currentDock.value
    ? currentDock.value.primaryAspect || "16:9"
    : draft.value?.primaryAspect || "16:9",
);
const curAuxAspect = computed(() =>
  containerMode.value === "dock" && currentDock.value
    ? currentDock.value.auxAspect || "fill"
    : draft.value?.auxAspect || "fill",
);

function setPrimaryAspect(v: string) {
  if (!draft.value) return;
  if (containerMode.value === "dock" && currentDock.value) {
    currentDock.value.primaryAspect = v;
    return;
  }
  draft.value.primaryAspect = v;
  for (const s of slots.value) s.hasRect = false;
}

function setAuxAspect(v: string) {
  if (!draft.value) return;
  if (containerMode.value === "dock" && currentDock.value) {
    currentDock.value.auxAspect = v;
    return;
  }
  draft.value.auxAspect = v;
  for (const s of slots.value) s.hasRect = false;
}

const freeCanvasEl = ref<HTMLElement | null>(null);
const activeSplitId = ref("");
const suppressCanvasClick = ref(false);

function onCanvasClick() {
  if (suppressCanvasClick.value) {
    suppressCanvasClick.value = false;
    return;
  }
  showEditorModal.value = true;
}

function startSplitDrag(sp: LayoutSplitter, e: PointerEvent) {
  if (!draft.value || e.button !== 0) return;
  e.stopPropagation();
  e.preventDefault();
  const box = freeCanvasEl.value?.getBoundingClientRect();
  if (!box || box.width <= 0 || box.height <= 0) return;
  const startCoord = sp.axis === "vertical" ? e.clientX : e.clientY;
  const scale = sp.axis === "vertical" ? W.value / box.width : H.value / box.height;
  const totalPx = Math.max(1, sp.leftPx + sp.rightPx);
  const totalW = Math.max(0.5, sp.leftWeight + sp.rightWeight);
  const baseDsl = activeDsl.value;
  activeSplitId.value = sp.id;
  suppressCanvasClick.value = true;

  const onMove = (ev: PointerEvent) => {
    if (!draft.value) return;
    const curCoord = sp.axis === "vertical" ? ev.clientX : ev.clientY;
    const deltaPx = (curCoord - startCoord) * scale;
    const minPx = Math.min(80, totalPx * 0.25);
    const nextLeftPx = Math.max(minPx, Math.min(totalPx - minPx, sp.leftPx + deltaPx));
    const ratio = nextLeftPx / totalPx;
    const nextDsl = updateComposeSplitWeight(
      baseDsl,
      sp.parentPath,
      sp.leftIdx,
      sp.rightIdx,
      totalW * ratio,
      totalW * (1 - ratio),
    );
    draft.value.composeDsl = nextDsl;
    for (const s of slots.value) s.hasRect = false;
  };
  const onUp = () => {
    window.removeEventListener("pointermove", onMove);
    window.removeEventListener("pointerup", onUp);
    window.removeEventListener("pointercancel", onUp);
    activeSplitId.value = "";
    setTimeout(() => {
      suppressCanvasClick.value = false;
    }, 60);
  };
  window.addEventListener("pointermove", onMove);
  window.addEventListener("pointerup", onUp, { once: true });
  window.addEventListener("pointercancel", onUp, { once: true });
}

/**
 * 聚合容器预览：外壳摆放（哪块屏、多大）仍由 solveDocksLayout 给出，
 * 内部窗口改按每个容器自己的预设求解——
 *   - 内置预设：presetRects(容器自身 (w−2, h−36) + DOCK_CHROME + dock.primaryKeys)
 *   - custom + layoutJson：workspaceRects 还原手动排列
 *   - 其余（custom 未记排列 / 旧数据）：沿用 Compose 求解
 */
const dockAccounts = computed(() =>
  windows.value.map((s) => ({ accountKey: s.accountKey, name: slotName(s) })),
);

const freeDocksSolved = computed<SolvedDock[]>(() => {
  const docks = draft.value?.docks ?? [];
  return solveDocksLayout(docks, dockAccounts.value, freeWorkArea.value).map((sd) => {
    // sd.dock 是 Compose 的基础类型；传进来的对象其实带着 preset / layoutJson
    const d = sd.dock as DockContainerConfig;
    const preset = normalizePresetId(d.preset);
    if (preset === "custom" && !d.layoutJson) return sd;
    const content: { x: number; y: number; w: number; h: number } = {
      x: d.x + 1,
      y: d.y + 36,
      w: Math.max(1, d.w - 2),
      h: Math.max(1, d.h - 36),
    };
    const keys = (d.accountKeys ?? []).filter((k) =>
      dockAccounts.value.some((a) => a.accountKey === k),
    );
    const pk = d.primaryKeys ?? [];
    let rects: Map<string, { x: number; y: number; w: number; h: number }>;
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

/** 聚合容器预览视口：自动包住主屏与副屏上的所有容器 */
const dockViewport = computed(() => {
  const docks = freeDocksSolved.value;
  if (!docks.length) return { x: 0, y: 0, w: W.value, h: H.value };
  let minX = 0;
  let minY = 0;
  let maxX = W.value;
  let maxY = H.value;
  for (const d of docks) {
    minX = Math.min(minX, d.outerRect.x);
    minY = Math.min(minY, d.outerRect.y);
    maxX = Math.max(maxX, d.outerRect.x + d.outerRect.w);
    maxY = Math.max(maxY, d.outerRect.y + d.outerRect.h);
  }
  return { x: minX, y: minY, w: Math.max(1, maxX - minX), h: Math.max(1, maxY - minY) };
});

function buildDockWorkspaceFor(d: DockContainerConfig): DockWorkspaceState {
  const keys = (d.accountKeys ?? []).filter((k) =>
    dockAccounts.value.some((a) => a.accountKey === k),
  );
  const pk = d.primaryKeys ?? [];
  const items: DockSlotItem[] = keys.map((k, idx) => ({
    pid: idx + 1,
    hwnd: idx + 1,
    accountKey: k,
    label: accOf(k)?.name || k,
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
      // 回退默认推荐结构
    }
  }
  const tpl = normalizePresetId(d.preset);
  return buildInitialWorkspace(tpl, items, d.id, d.name, Boolean(d.autoSwapFocus));
}

const currentDockWorkspace = computed<DockWorkspaceState | null>(() => {
  if (!currentDock.value) return null;
  return buildDockWorkspaceFor(currentDock.value);
});

const dockRecommendations = computed<WidgetComposition[]>(() => {
  const d = currentDock.value;
  if (!d) return [];
  const cnt = Math.max(1, d.accountKeys?.length ?? 0);
  const aw = Math.max(480, (d.w || freeWorkArea.value.w) - 2);
  const ah = Math.max(320, (d.h || freeWorkArea.value.h) - 36);
  return recommendWidgetCompositions(cnt, aw, ah);
});

const savedRuleTemplates = ref<RuleTreeTemplate[]>(loadSavedRuleTemplates());
function refreshSavedRuleTemplates() {
  savedRuleTemplates.value = loadSavedRuleTemplates();
}

const dockRuleRecommendations = computed<RuleTreeTemplate[]>(() => {
  const d = currentDock.value;
  if (!d) return [];
  const cnt = Math.max(1, d.accountKeys?.length ?? 0);
  const aw = Math.max(480, (d.w || freeWorkArea.value.w) - 2);
  const ah = Math.max(320, (d.h || freeWorkArea.value.h) - 36);
  return recommendRuleTrees(cnt, aw, ah);
});

const showOccupiedAccounts = ref(false);

const currentDockAssignedSlots = computed(() => {
  const keys = currentDock.value?.accountKeys ?? [];
  return keys
    .map((k) => windows.value.find((s) => s.accountKey === k))
    .filter((s): s is LaunchSlot => Boolean(s));
});

const unassignedDockSlots = computed(() =>
  windows.value.filter((s) => !dockIdOfSlot(s.accountKey)),
);

const otherDockOccupiedSlots = computed(() => {
  const curId = currentDock.value?.id;
  return windows.value
    .map((s) => {
      const ownerId = dockIdOfSlot(s.accountKey);
      if (!ownerId || ownerId === curId) return null;
      const ownerName = draft.value?.docks?.find((d) => d.id === ownerId)?.name || "其他容器";
      return { slot: s, ownerName };
    })
    .filter((x): x is { slot: LaunchSlot; ownerName: string } => Boolean(x));
});

const unassignedAccountKeys = computed<string[]>(() =>
  unassignedDockSlots.value.map((s) => s.accountKey),
);

function toggleSlotInCurrentDock(accKey: string) {
  if (!currentDock.value) return;
  const list = [...(currentDock.value.accountKeys ?? [])];
  const idx = list.indexOf(accKey);
  if (idx >= 0) {
    list.splice(idx, 1);
  } else {
    for (const d of draft.value?.docks ?? []) {
      if (d.id !== currentDock.value.id) {
        d.accountKeys = (d.accountKeys ?? []).filter((k) => k !== accKey);
      }
    }
    list.push(accKey);
  }
  currentDock.value.accountKeys = list;
}

function fillUnassignedIntoCurrentDock() {
  if (!currentDock.value || !unassignedAccountKeys.value.length) return;
  currentDock.value.accountKeys = [
    ...(currentDock.value.accountKeys ?? []),
    ...unassignedAccountKeys.value,
  ];
}

function applyDockRuleTemplate(tpl: RuleTreeTemplate) {
  if (!currentDock.value || !currentDockWorkspace.value) return;
  updateCurrentDockWorkspace({
    ...currentDockWorkspace.value,
    ruleTree: JSON.parse(JSON.stringify(tpl.root)),
  });
}

const dockRuleSolvedById = computed<Record<string, SolvedRuleTree>>(() => {
  const out: Record<string, SolvedRuleTree> = {};
  for (const d of draft.value?.docks ?? []) {
    const ws = buildDockWorkspaceFor(d);
    const tree = workspaceToRuleTree(ws);
    const keys = (d.accountKeys ?? []).filter((k) =>
      dockAccounts.value.some((a) => a.accountKey === k),
    );
    const pk = d.primaryKeys ?? [];
    const items: DockSlotItem[] = keys.map((k, idx) => ({
      pid: idx + 1,
      hwnd: idx + 1,
      accountKey: k,
      label: accOf(k)?.name || k,
      isPrimary: pk.includes(k) || (!pk.length && idx === 0),
      alive: true,
    }));
    const aw = Math.max(200, (d.w || freeWorkArea.value.w) - 2);
    const ah = Math.max(150, (d.h || freeWorkArea.value.h) - 36);
    out[d.id] = solveRuleTree(tree, items, aw, ah, { slotBarH: 0, gap: 3 });
  }
  return out;
});

const dockEmptySlotsById = computed<Record<string, SolvedWidgetWorkspace>>(() => {
  const out: Record<string, SolvedWidgetWorkspace> = {};
  for (const d of draft.value?.docks ?? []) {
    if (!d.layoutJson) continue;
    const ws = buildDockWorkspaceFor(d);
    const aw = Math.max(200, (d.w || freeWorkArea.value.w) - 2);
    const ah = Math.max(150, (d.h || freeWorkArea.value.h) - 36);
    out[d.id] = solveWidgetWorkspaceRects(ws, aw, ah, DOCK_CHROME);
  }
  return out;
});

function updateCurrentDockWorkspace(ws: DockWorkspaceState) {
  if (!currentDock.value) return;
  currentDock.value.preset = "custom";
  currentDock.value.layoutJson = JSON.stringify(ws);
}

function applyDockComposition(comp: WidgetComposition) {
  if (!currentDock.value || !currentDockWorkspace.value) return;
  const d = currentDock.value;
  const keys = (d.accountKeys ?? []).filter((k) =>
    dockAccounts.value.some((a) => a.accountKey === k),
  );
  const pk = d.primaryKeys ?? [];
  const items: DockSlotItem[] = keys.map((k, idx) => ({
    pid: idx + 1,
    hwnd: idx + 1,
    accountKey: k,
    label: accOf(k)?.name || k,
    isPrimary: pk.includes(k) || (!pk.length && idx === 0),
    alive: true,
  }));
  const next = applyWidgetComposition(currentDockWorkspace.value, comp, items);
  updateCurrentDockWorkspace(next);
}

function toggleDockSidebarZone(side: DockSide) {
  if (!currentDockWorkspace.value) return;
  const exists = Boolean(currentDockWorkspace.value.sidebars[side]);
  const next = exists
    ? removeSidebar(currentDockWorkspace.value, side)
    : addSidebar(currentDockWorkspace.value, side);
  updateCurrentDockWorkspace({ ...next, ruleTree: undefined });
}

function setDockZoneVacancy(zone: DockZoneId, mode: DockVacancyMode, capacity?: number) {
  if (!currentDockWorkspace.value) return;
  updateCurrentDockWorkspace({
    ...setZoneVacancyMode(currentDockWorkspace.value, zone, mode, capacity),
    ruleTree: undefined,
  });
}

function toggleCenterNormalAspect() {
  if (!currentDockWorkspace.value) return;
  const cur = currentDockWorkspace.value.centerAspectPolicy ?? "normal";
  updateCurrentDockWorkspace({
    ...currentDockWorkspace.value,
    centerAspectPolicy: cur === "normal" ? "free" : "normal",
    ruleTree: undefined,
  });
}

function applySmartSplit(mode: "tags" | "split6" | "single") {
  if (!draft.value) return;
  showSmartSplit.value = false;
  const keys = windows.value.map((s) => s.accountKey);
  if (!keys.length) return;
  const wa = freeWorkArea.value;

  if (mode === "single") {
    const first = draft.value.docks?.[0];
    draft.value.docks = [
      {
        id: first?.id || `dock-${Date.now()}`,
        name: first?.name || "容器 1（主屏）",
        monitor: "primary",
        x: Math.round(wa.x + 20),
        y: Math.round(wa.y + 20),
        w: Math.round(Math.max(960, wa.w - 40)),
        h: Math.round(Math.max(600, wa.h - 40)),
        preset: "auto",
        autoSwapFocus: true,
        primaryKeys: first?.primaryKeys?.length ? first.primaryKeys : keys[0] ? [keys[0]] : [],
        accountKeys: keys,
      },
    ];
    activeDockId.value = draft.value.docks[0].id;
    return;
  }

  const tagsByKey: Record<string, string[]> = {};
  for (const k of keys) {
    tagsByKey[k] = accOf(k)?.tags ?? [];
  }
  const pKeys = draft.value.primaryKeys ?? [];
  const buckets =
    mode === "tags"
      ? suggestContainerSplit(keys, tagsByKey, pKeys, 8)
      : suggestContainerSplit(keys, {}, pKeys, 6);
  const gap = 16;
  const cols = buckets.length > 1 ? 2 : 1;
  const cellW = Math.max(640, Math.floor((wa.w - 40 - gap * (cols - 1)) / cols));
  const cellH = Math.max(480, wa.h - 40);

  const nextDocks: DockContainerConfig[] = buckets.map((b, idx) => ({
    id: `dock-${Date.now()}-${idx + 1}`,
    name: b.name,
    monitor: idx === 1 ? "secondary" : "primary",
    x: idx === 1 ? W.value + 20 : Math.round(wa.x + 20 + (idx % cols) * (cellW + gap)),
    y: Math.round(wa.y + 20),
    w: cellW,
    h: cellH,
    preset: "auto",
    autoSwapFocus: idx === 0,
    primaryKeys: b.primaryKeys,
    accountKeys: b.accountKeys,
  }));
  draft.value.docks = nextDocks;
  activeDockId.value = nextDocks[0]?.id ?? "";
  note.value = `已智能拆分为 ${nextDocks.length} 个容器`;
}

function setWindowMode(m: "free" | "native" | "fullscreen") {
  if (!draft.value || busy.value) return;
  const wasDock = draft.value.windowMode === "free" && draft.value.containerMode === "dock";
  draft.value.windowMode = m;
  draft.value.smallWindow = m === "free";
  if (m === "fullscreen") {
    draft.value.layout = "fullscreen";
    draft.value.defDisplay = "fullscreen";
  } else {
    draft.value.layout = "tile";
    draft.value.defDisplay = "windowed";
    // 自由小窗不再默认写模板：只保证 preset 有值（缺省 auto，旧模板字段保留给 custom）
    if (m === "free" && !draft.value.preset) draft.value.preset = "auto";
  }
  if (m !== "free" && wasDock) {
    draft.value.autoWall = true;
  }
}

function setContainerMode(c: "independent" | "dock") {
  if (!draft.value || busy.value) return;
  const prev = draft.value.containerMode;
  draft.value.containerMode = c;
  if (c === "dock" && prev !== "dock") {
    // 容器模式默认不拉起监控墙，需用户显式开启组开关
    draft.value.autoWall = false;
  } else if (c === "independent" && prev === "dock") {
    draft.value.autoWall = true;
  }
  if (c === "dock" && (!draft.value.docks || !draft.value.docks.length)) {
    const wa = freeWorkArea.value;
    const keys = windows.value.map((s) => s.accountKey);
    const id = `dock-${Date.now()}`;
    draft.value.docks = [
      {
        id,
        name: "容器 1（主屏）",
        monitor: "primary",
        x: Math.round(wa.x + 20),
        y: Math.round(wa.y + 20),
        w: Math.round(Math.max(960, wa.w - 40)),
        h: Math.round(Math.max(600, wa.h - 40)),
        preset: "auto",
        autoSwapFocus: true,
        primaryKeys: keys[0] ? [keys[0]] : [],
        accountKeys: keys,
      },
    ];
    activeDockId.value = id;
  }
}

/** 选预设：容器模式写到当前容器（清模板字段与手动排列），独立小窗写到组 */
function pickPreset(p: PresetId) {
  if (!draft.value || busy.value) return;
  if (containerMode.value === "dock" && currentDock.value) {
    const d = currentDock.value;
    if (normalizePresetId(d.preset) === p) return;
    d.preset = p;
    d.layoutJson = undefined;
    d.templateId = "";
    d.composeDsl = "";
    const dockId = d.id;
    for (const s of slots.value) {
      if (dockIdOfSlot(s.accountKey) === dockId) s.hasRect = false;
    }
    return;
  }
  if (currentPreset.value === p) return;
  draft.value.preset = p;
  // 选内置预设就不再挂模板；custom 保留 templateId/composeDsl 供 Compose 求解
  if (p !== "custom") {
    draft.value.templateId = "";
    draft.value.composeDsl = "";
  }
  for (const s of slots.value) s.hasRect = false;
}

/** custom 预设下选用一个自定义模板（照旧写 templateId / composeDsl） */
function pickFreeTemplate(t: ComposeTemplate) {
  if (!draft.value) return;
  if (containerMode.value === "dock" && currentDock.value) {
    currentDock.value.templateId = t.id;
    currentDock.value.composeDsl = t.dsl;
    return;
  }
  draft.value.preset = "custom";
  draft.value.templateId = t.id;
  draft.value.composeDsl = t.dsl;
  if (!t.supportsGridOverride) {
    draft.value.cols = 0;
    draft.value.rows = 0;
  }
  for (const s of slots.value) s.hasRect = false;
}

function onInlineDslChange(code: string) {
  if (!draft.value) return;
  if (containerMode.value === "dock" && currentDock.value) {
    currentDock.value.composeDsl = code;
    currentDock.value.templateId = "";
    return;
  }
  draft.value.composeDsl = code;
  draft.value.templateId = "";
  for (const s of slots.value) s.hasRect = false;
}

function onSavedCustomTpl(tpl: ComposeTemplate) {
  customTemplates.value = loadCustomTemplates();
  if (draft.value) {
    draft.value.preset = "custom";
    draft.value.templateId = tpl.id;
  }
  note.value = `已保存自定义模板「${tpl.name}」`;
}

function onImportedCustomTpl(tpl: { name: string; tagline: string; dsl: string }) {
  onInlineDslChange(tpl.dsl);
  note.value = `已导入模板代码「${tpl.name}」`;
}

function removeCustomTpl(id: string) {
  deleteCustomTemplate(id);
  customTemplates.value = loadCustomTemplates();
}

function isPrimarySlot(key: string): boolean {
  if (containerMode.value === "dock" && currentDock.value) {
    if (currentDock.value.primaryKeys?.includes(key)) return true;
    const dockSolved = freeDocksSolved.value.find((d) => d.dock.id === currentDock.value?.id);
    return !!dockSolved?.windows.find((w) => w.accountKey === key)?.isPrimary;
  }
  const pk = draft.value?.primaryKeys ?? [];
  if (pk.includes(key)) return true;
  // 内置预设：主位 = primaryKeys[0]，没有则第一个窗口成员
  if (currentPreset.value !== "custom") {
    const keys = windows.value.map((s) => s.accountKey);
    return keys.length > 0 && key === (pk[0] ?? keys[0]);
  }
  return !!freeSolved.value.windows.find((w) => w.accountKey === key)?.isPrimary;
}

function togglePrimarySlot(key: string) {
  if (!draft.value) return;
  if (containerMode.value === "dock" && currentDock.value) {
    const list = currentDock.value.primaryKeys ?? [];
    const idx = list.indexOf(key);
    if (idx >= 0) list.splice(idx, 1);
    else list.push(key);
    currentDock.value.primaryKeys = list;
    return;
  }
  const list = draft.value.primaryKeys ?? [];
  const idx = list.indexOf(key);
  if (idx >= 0) list.splice(idx, 1);
  else list.push(key);
  draft.value.primaryKeys = list;
}

function addDock() {
  if (!draft.value) return;
  const docks = draft.value.docks ?? [];
  const idx = docks.length + 1;
  const id = `dock-${Date.now()}-${idx}`;
  const wa = freeWorkArea.value;
  const w = Math.min(960, Math.max(480, Math.round(wa.w * 0.52)));
  const h = Math.min(600, Math.max(360, Math.round(wa.h * 0.62)));
  const offset = ((idx - 1) % 5) * 36;
  const x = Math.max(wa.x, Math.min(wa.x + wa.w - w, wa.x + 24 + offset));
  const y = Math.max(wa.y, Math.min(wa.y + wa.h - h, wa.y + 24 + offset));
  docks.push({
    id,
    name: `容器 ${idx}`,
    monitor: "primary",
    x,
    y,
    w,
    h,
    preset: "auto",
    autoSwapFocus: false,
    primaryKeys: [],
    accountKeys: [],
  });
  draft.value.docks = docks;
  activeDockId.value = id;
}

function removeDock(id: string) {
  if (!draft.value?.docks || draft.value.docks.length <= 1) return;
  draft.value.docks = draft.value.docks.filter((d) => d.id !== id);
  activeDockId.value = draft.value.docks[0]?.id ?? "";
}

function dockIdOfSlot(accKey: string): string {
  for (const d of draft.value?.docks ?? []) {
    if (d.accountKeys.includes(accKey)) return d.id;
  }
  return "";
}

function assignSlotToDock(accKey: string, targetDockId: string) {
  for (const d of draft.value?.docks ?? []) {
    const i = d.accountKeys.indexOf(accKey);
    if (i >= 0) d.accountKeys.splice(i, 1);
    if (d.id === targetDockId && !d.accountKeys.includes(accKey)) {
      d.accountKeys.push(accKey);
    }
  }
}

const allAutoEnterChecked = computed(
  () => slots.value.length > 0 && slots.value.every((s) => s.autoEnter !== false),
);

function toggleAllAutoEnter(checked: boolean) {
  for (const s of slots.value) {
    s.autoEnter = checked;
  }
}

function freeBlockStyle(s: LaunchSlot, i: number) {
  if (savedRectsUsable.value && s.hasRect) {
    return blockStyle(s);
  }
  // 内置预设：按预设几何画（坐标 = 可排区域原点 + 槽位矩形）
  const presetRect = freePresetSolved.value?.get(s.accountKey);
  if (presetRect) {
    return {
      left: `${((freeWorkArea.value.x + presetRect.x) / W.value) * 100}%`,
      top: `${((freeWorkArea.value.y + presetRect.y) / H.value) * 100}%`,
      width: `${(presetRect.w / W.value) * 100}%`,
      height: `${(presetRect.h / H.value) * 100}%`,
      zIndex: i + 1,
    };
  }
  const w = freeSolved.value.windows.find((x) => x.accountKey === s.accountKey);
  if (!w) return { display: "none" };
  return {
    left: `${(w.outerX / W.value) * 100}%`,
    top: `${(w.outerY / H.value) * 100}%`,
    width: `${(w.outerW / W.value) * 100}%`,
    height: `${(w.outerH / H.value) * 100}%`,
    zIndex: i + 1,
  };
}

function freeBlockDim(s: LaunchSlot) {
  if (savedRectsUsable.value && s.hasRect) return `${s.w}×${s.h}`;
  const presetRect = freePresetSolved.value?.get(s.accountKey);
  if (presetRect) return `${Math.round(presetRect.w)}×${Math.round(presetRect.h)}`;
  const w = freeSolved.value.windows.find((x) => x.accountKey === s.accountKey);
  return w ? `${Math.round(w.w)}×${Math.round(w.h)}` : "";
}

const editorAccounts = computed(() =>
  windows.value.map((s) => {
    const r = rect(s);
    return {
      accountKey: s.accountKey,
      name: slotName(s),
      hasRect: s.hasRect,
      x: r.x,
      y: r.y,
      w: r.w,
      h: r.h,
      zOrder: s.zOrder,
    };
  }),
);

function applyEditorResult(payload: {
  preset: PresetId;
  templateId: string;
  composeDsl: string;
  primaryKeys: string[];
  rects: { accountKey: string; x: number; y: number; w: number; h: number; zOrder: number }[];
  docks: DockContainerConfig[];
  cols: number;
  rows: number;
  aspect: string;
  primaryAspect?: string;
  auxAspect?: string;
}) {
  if (!draft.value) return;
  draft.value.preset = payload.preset;
  if (payload.preset === "custom") {
    draft.value.templateId = payload.templateId;
    draft.value.composeDsl = payload.composeDsl;
  } else {
    // 内置预设不挂模板字段
    draft.value.templateId = "";
    draft.value.composeDsl = "";
  }
  draft.value.primaryKeys = payload.primaryKeys;
  draft.value.cols = payload.cols;
  draft.value.rows = payload.rows;
  draft.value.aspect = payload.aspect;
  if (payload.primaryAspect) draft.value.primaryAspect = payload.primaryAspect;
  if (payload.auxAspect) draft.value.auxAspect = payload.auxAspect;
  draft.value.docks = payload.docks;
  draft.value.screenW = W.value;
  draft.value.screenH = H.value;
  for (const r of payload.rects) {
    const s = slots.value.find((x) => x.accountKey === r.accountKey);
    if (s) {
      s.x = r.x;
      s.y = r.y;
      s.w = r.w;
      s.h = r.h;
      s.zOrder = r.zOrder;
      s.hasRect = true;
    }
  }
  showEditorModal.value = false;
  note.value = "已应用精细画布坐标与配置，记得保存";
}
</script>

<template>
  <div class="sheet" :class="{ embedded }" :aria-busy="!!busy">
    <header class="top">
      <Monitor />
      <h2>启动组</h2>
      <span>保存常用组合，下次一键启动</span
      ><button
        v-if="!embedded"
        class="icon close"
        aria-label="关闭"
        @click="requestAction({ kind: 'close' })"
      >
        <X />
      </button>
    </header>
    <div class="body">
      <aside class="nav">
        <div class="nsearch">
          <Search /><input
            v-model="q"
            aria-label="搜索启动组"
            placeholder="搜索启动组"
          />
        </div>
        <div class="nlist">
          <button
            v-for="g in list"
            :key="g.id"
            class="nitem"
            :class="{ on: gid === g.id }"
            :disabled="!!busy"
            @click="g.id !== gid && requestAction({ kind: 'switch', id: g.id })"
          >
            <b>{{ g.name }}</b>
            <span
              >{{ g.slots.filter((s) => !s.disabled).length }} /
              {{ g.slots.length }} 个启用 ·
              {{
                g.isTemp
                  ? "临时草稿"
                  : g.windowMode === "free" || g.smallWindow
                    ? g.containerMode === "dock"
                      ? "自由小窗 · 多容器"
                      : "自由小窗"
                    : layoutLabel(g.layout)
              }}<em v-if="!g.isTemp && (session.drafts.has(g.id) || (g.id === gid && dirty))">
                · 未保存</em
              ></span
            >
          </button>
          <p v-if="!list.length" class="muted navempty">
            {{ q ? "没有匹配的组" : "还没有启动组" }}
          </p>
        </div>
        <button
          class="newgroup"
          :disabled="!!busy"
          @click="requestAction({ kind: 'new' })"
        >
          <Plus />新建启动组
        </button>
        <p class="navhint">切回账号页时，未保存的修改会暂时保留。</p>
      </aside>
      <section v-if="draft" class="detail">
        <div class="dhead">
          <input
            v-model="draft.name"
            class="namein"
            aria-label="启动组名称"
            :disabled="!!busy"
          /><span class="save-state" :class="{ temp: draft.isTemp }">{{
            draft.isTemp ? "临时草稿 · 未保存" : dirty ? "未保存" : "已保存"
          }}</span>
          <div class="dacts">
            <template v-if="draft.isTemp">
              <button class="btn" :disabled="!!busy" @click="discardTemp">
                <X />放弃
              </button>
              <button class="btn" :disabled="!!busy" @click="commit">
                <Save />{{ busy === "save" ? "保存中…" : "存为启动组" }}
              </button>
            </template>
            <template v-else>
              <button
                class="icon"
                title="发送到桌面快捷方式（管理员启动）"
                aria-label="发送到桌面快捷方式"
                :disabled="!!busy"
                @click="sendGroupShortcut"
              >
                <ExternalLink /></button
              ><button
                class="icon"
                title="复制当前配置"
                aria-label="复制当前配置"
                :disabled="!!busy"
                @click="copyGroup"
              >
                <Copy /></button
              ><button
                class="icon"
                title="删除启动组"
                aria-label="删除启动组"
                :disabled="!!busy"
                @click="requestAction({ kind: 'delete' })"
              >
                <Trash2 /></button
              ><button class="btn" :disabled="!!busy || !dirty" @click="commit">
                <Save />{{ busy === "save" ? "保存中…" : "保存" }}
              </button>
            </template>
            <button
              class="btn primary"
              :disabled="!!busy || !validEnabled.length || launchCapacityBad"
              @click="launch"
            >
              <Play />{{
                busy === "launch"
                  ? "启动中…"
                  : `启动 ${validEnabled.length} 个账号`
              }}
            </button>
          </div>
        </div>
        <div class="overview">
          <strong
            >{{ enabled.length }} 个启用<span>
              / {{ slots.length }} 个成员</span
            ></strong
          ><span v-if="issues.length" class="warning"
            >{{ issues.length }} 个账号需检查</span
          ><button class="textbtn" @click="showSettings = !showSettings">
            <Settings2 />组设置<ChevronDown
              :class="{ open: showSettings }"
            /></button
          ><span class="summary"
            >{{
              windowMode === "free"
                ? `自由小窗 · ${freeModeLabel}`
                : layoutLabel(draft.layout)
            }} · {{ qualityLabel(draft.defMode)
            }}{{ draft.defFps ? ` · ${draft.defFps} 帧` : "" }}</span
          >
        </div>
        <p class="launchhint">
          {{
            draft.stopFirst
              ? "启动前会停掉所有现有游戏实例（包括组外账号），再启动这组。"
              : "未开启先停后启：保留已在运行的其他游戏实例，直接追加启动这组（已在运行的组员会自动跳过）。"
          }}
        </p>
        <div
          v-if="error || note"
          class="feedback"
          :class="{ warning: error }"
          role="status"
        >
          {{ privateText(error || note) }}
        </div>
        <p v-if="layoutNotice" class="warning layout-notice" role="status">
          {{ layoutNotice }}
        </p>
        <div class="detail-scroll">
          <fieldset :disabled="!!busy" class="editor">
            <div v-if="showSettings" class="settings">
              <label
                >默认画质<select v-model="draft.defMode">
                  <option v-for="x in QUALITIES" :key="x.v" :value="x.v">
                    {{ x.label }}
                  </option>
                </select></label
              >
              <label
                >默认帧率<select v-model.number="draft.defFps">
                  <option v-for="n in [0, 30, 60, 120]" :key="n" :value="n">
                    {{ n ? `${n} 帧` : "跟随账号" }}
                  </option>
                </select></label
              >
              <label
                >默认显示<select v-model="draft.defDisplay">
                  <option v-for="x in DISPLAYS" :key="x.v" :value="x.v">
                    {{ x.label }}
                  </option>
                </select></label
              >
              <div class="checks">
                <label
                  ><input
                    v-model="draft.stopFirst"
                    type="checkbox"
                  />启动前停止全部实例</label
                ><label
                  ><input
                    v-model="draft.autoWall"
                    type="checkbox"
                  />启动后打开监控墙</label
                ><label
                  title="总开关关闭后，成员表里的「自动进」全部失效；打开后按每行的勾选执行"
                  ><input v-model="autoEnterMaster" type="checkbox" />自动进入游戏（总开关）</label
                >
              </div>
              <p class="settinghint">
                成员单独设置优先；选择“跟随组”时使用组默认，再跟随账号设置。多开账号会自动平滑错峰启动，并实时保护窗口标题防互拦。
              </p>
            </div>
            <section class="position">
              <!-- 第一行：三档窗口模式 + 通用开关 -->
              <div class="mode-bar">
                <div class="mode-segs" role="group" aria-label="窗口模式">
                  <button
                    type="button"
                    :class="{ active: windowMode === 'free' }"
                    @click="setWindowMode('free')"
                  >
                    <Sparkles />自由小窗
                  </button>
                  <button
                    type="button"
                    :class="{ active: windowMode === 'native' }"
                    @click="setWindowMode('native')"
                  >
                    <Grid2x2 />原生窗口（传统）
                  </button>
                  <button
                    type="button"
                    :class="{ active: windowMode === 'fullscreen' }"
                    @click="setWindowMode('fullscreen')"
                  >
                    <Monitor />专注全屏
                  </button>
                </div>

                <div v-if="windowMode === 'free'" class="carrier-segs" role="group" aria-label="承载方式">
                  <button
                    type="button"
                    :class="{ active: containerMode === 'independent' }"
                    @click="setContainerMode('independent')"
                  >
                    独立小窗
                  </button>
                  <button
                    type="button"
                    :class="{ active: containerMode === 'dock' }"
                    @click="setContainerMode('dock')"
                  >
                    <Box />聚合容器（多容器）
                  </button>
                </div>

                <button
                  v-if="windowMode !== 'fullscreen'"
                  type="button"
                  class="btn small expand-editor-btn"
                  @click="showEditorModal = true"
                >
                  <Maximize2 />全屏精细编辑
                </button>
              </div>

              <!-- 自由小窗模式 -->
              <template v-if="windowMode === 'free'">
                <!-- 聚合容器标签栏 + 智能分组 -->
                <div v-if="containerMode === 'dock'" class="dock-tabs">
                  <button
                    v-for="d in draft.docks || []"
                    :key="d.id"
                    type="button"
                    class="dock-tab"
                    :class="{ active: currentDock?.id === d.id }"
                    @click="activeDockId = d.id"
                  >
                    <Box />
                    <span>{{ d.name }}</span>
                    <small>{{ d.accountKeys.length }} 窗</small>
                    <em
                      v-if="(draft.docks || []).length > 1"
                      title="删除此容器"
                      @click.stop="removeDock(d.id)"
                    >×</em>
                  </button>
                  <button type="button" class="dock-add" @click="addDock">
                    <Plus />追加容器
                  </button>
                  <span class="dock-alloc-pill" :class="{ warn: unassignedAccountKeys.length > 0 }">
                    {{
                      unassignedAccountKeys.length === 0
                        ? `已全部分配 ${windows.length}/${windows.length}`
                        : `剩余 ${unassignedAccountKeys.length} 未分配`
                    }}
                  </span>
                  <button
                    v-if="unassignedAccountKeys.length > 0 && currentDock"
                    type="button"
                    class="dock-add"
                    @click="fillUnassignedIntoCurrentDock"
                  >
                    填入当前容器
                  </button>
                  <div class="smart-split-wrap">
                    <button
                      type="button"
                      class="dock-add"
                      :class="{ active: showSmartSplit }"
                      @click="showSmartSplit = !showSmartSplit"
                    >
                      <Layers />智能分组
                    </button>
                    <div v-if="showSmartSplit" class="smart-split-menu">
                      <button type="button" @click="applySmartSplit('tags')">按账号标签分进多容器</button>
                      <button type="button" @click="applySmartSplit('split6')">按每箱 ≤6 窗均衡拆分</button>
                      <button type="button" @click="applySmartSplit('single')">合并为单容器</button>
                    </div>
                  </div>
                  <div v-if="currentDock" class="dock-meta">
                    <input
                      v-model="currentDock.name"
                      class="dock-name-inp"
                      aria-label="容器名称"
                    />
                    <select v-model="currentDock.monitor" aria-label="目标屏幕">
                      <option value="primary">主屏幕</option>
                      <option value="secondary">副屏幕</option>
                      <option value="custom">自定义位置</option>
                    </select>
                  </div>
                </div>

                <!-- 聚合容器：逐步装入账号（区分已选 / 未分配 / 已被占用） -->
                <template v-if="containerMode === 'dock' && currentDock">
                  <div v-if="windows.length" class="dock-acc-picker">
                    <div class="dap-group">
                      <span class="dap-label">当前「{{ currentDock.name }}」已选 ({{ currentDockAssignedSlots.length }})：</span>
                      <div class="dap-pills">
                        <button
                          v-for="s in currentDockAssignedSlots"
                          :key="s.accountKey"
                          type="button"
                          class="dap-pill in"
                          title="点击移出当前容器"
                          @click="toggleSlotInCurrentDock(s.accountKey)"
                        >
                          <span>{{ slotName(s) }}</span>
                          <em>×</em>
                        </button>
                        <span v-if="!currentDockAssignedSlots.length" class="dap-empty">暂未选择，请从下方未分配账号加入</span>
                      </div>
                    </div>

                    <div class="dap-group">
                      <div class="dap-group-head">
                        <span class="dap-label">未分配账号 ({{ unassignedDockSlots.length }})：</span>
                        <button
                          v-if="unassignedDockSlots.length"
                          type="button"
                          class="dap-mini-btn"
                          @click="fillUnassignedIntoCurrentDock"
                        >
                          全部加入
                        </button>
                      </div>
                      <div class="dap-pills">
                        <button
                          v-for="s in unassignedDockSlots"
                          :key="s.accountKey"
                          type="button"
                          class="dap-pill"
                          title="点击加入当前容器"
                          @click="toggleSlotInCurrentDock(s.accountKey)"
                        >
                          <span>+ {{ slotName(s) }}</span>
                        </button>
                        <span v-if="!unassignedDockSlots.length" class="dap-empty">全部账号均已分配</span>
                      </div>
                    </div>

                    <div v-if="otherDockOccupiedSlots.length" class="dap-group">
                      <button
                        type="button"
                        class="dap-toggle-occupied"
                        @click="showOccupiedAccounts = !showOccupiedAccounts"
                      >
                        {{ showOccupiedAccounts ? "▾" : "▸" }} 已被其他容器占用 ({{ otherDockOccupiedSlots.length }})
                      </button>
                      <div v-if="showOccupiedAccounts" class="dap-pills">
                        <button
                          v-for="item in otherDockOccupiedSlots"
                          :key="item.slot.accountKey"
                          type="button"
                          class="dap-pill other"
                          :title="`当前在「${item.ownerName}」，点击可调入当前容器`"
                          @click="toggleSlotInCurrentDock(item.slot.accountKey)"
                        >
                          <span>{{ slotName(item.slot) }}</span>
                          <small>在 {{ item.ownerName }}</small>
                        </button>
                      </div>
                    </div>
                  </div>
                  <div class="widget-rec-strip">
                    <div class="widget-rec-head">
                      <span>按当前 {{ currentDock.accountKeys.length || 0 }} 窗推荐正常比例组合</span>
                      <div class="wrc-head-actions">
                        <button
                          type="button"
                          class="btn small"
                          @click="showEditorModal = true"
                        >
                          <SlidersHorizontal />多屏精细 / 规则树 DIY
                        </button>
                        <button
                          type="button"
                          class="btn small"
                          :class="{ primary: showBlockAttrs }"
                          @click="showBlockAttrs = !showBlockAttrs"
                        >
                          积木与空缺属性
                        </button>
                      </div>
                    </div>
                    <div class="widget-rec-cards">
                      <button
                        v-for="tpl in dockRuleRecommendations"
                        :key="tpl.id"
                        type="button"
                        class="widget-rec-card"
                        :class="{ active: currentDockWorkspace?.ruleTree?.id === tpl.root.id }"
                        @click="applyDockRuleTemplate(tpl)"
                      >
                        <div class="wrc-top">
                          <b>{{ tpl.name }}</b>
                        </div>
                        <small>{{ tpl.desc }}</small>
                      </button>
                      <button
                        v-for="tpl in savedRuleTemplates"
                        :key="tpl.id"
                        type="button"
                        class="widget-rec-card"
                        @click="applyDockRuleTemplate(tpl)"
                      >
                        <div class="wrc-top">
                          <b>★ {{ tpl.name }}</b>
                        </div>
                        <small>{{ tpl.desc || "已保存的自定义规则" }}</small>
                      </button>
                      <button
                        v-for="comp in dockRecommendations"
                        :key="comp.id"
                        type="button"
                        class="widget-rec-card"
                        :class="{
                          active:
                            !currentDockWorkspace?.ruleTree &&
                            currentDockWorkspace?.centerBlockKind === comp.centerBlockKind &&
                            Object.keys(currentDockWorkspace?.sidebars || {}).length === comp.sidebars.length,
                        }"
                        @click="applyDockComposition(comp)"
                      >
                        <div class="wrc-top">
                          <b>{{ comp.label }}</b>
                          <span class="wrc-ratio">主 {{ comp.primaryAspectPreview.toFixed(2) }}</span>
                        </div>
                        <small>{{ comp.desc }}</small>
                      </button>
                    </div>
                  </div>

                  <!-- 可展开：积木区块开关 + 拉伸填满 / 虚线留位属性 -->
                  <div v-if="showBlockAttrs && currentDockWorkspace" class="block-attrs-panel">
                    <div class="block-attr-row">
                      <span class="ba-label">主视口</span>
                      <label class="ba-check">
                        <input
                          type="checkbox"
                          :checked="(currentDockWorkspace.centerAspectPolicy ?? 'normal') === 'normal'"
                          @change="toggleCenterNormalAspect"
                        />
                        <span>锁定正常比例</span>
                      </label>
                      <div class="ba-seg">
                        <button
                          type="button"
                          :class="{ active: (currentDockWorkspace.centerVacancyMode ?? 'stretch') === 'stretch' }"
                          @click="setDockZoneVacancy('center', 'stretch')"
                        >
                          拉伸填满
                        </button>
                        <button
                          type="button"
                          :class="{ active: currentDockWorkspace.centerVacancyMode === 'placeholder' }"
                          @click="setDockZoneVacancy('center', 'placeholder', currentDockWorkspace.centerCapacity ?? Math.max(1, currentDockWorkspace.centerSlots.length))"
                        >
                          虚线留位
                        </button>
                      </div>
                      <label v-if="currentDockWorkspace.centerVacancyMode === 'placeholder'" class="ba-cap">
                        格数
                        <input
                          type="number"
                          min="1"
                          max="16"
                          :value="currentDockWorkspace.centerCapacity ?? Math.max(1, currentDockWorkspace.centerSlots.length)"
                          @change="setDockZoneVacancy('center', 'placeholder', Number(($event.target as HTMLInputElement).value))"
                        />
                      </label>
                    </div>

                    <div v-for="side in (['top', 'right', 'left', 'bottom'] as const)" :key="side" class="block-attr-row">
                      <label class="ba-check ba-side-toggle">
                        <input
                          type="checkbox"
                          :checked="Boolean(currentDockWorkspace.sidebars[side])"
                          @change="toggleDockSidebarZone(side)"
                        />
                        <span>{{ SIDE_LABEL[side] }}</span>
                      </label>
                      <template v-if="currentDockWorkspace.sidebars[side]">
                        <span class="ba-count">{{ currentDockWorkspace.sidebars[side]!.slots.length }} 窗</span>
                        <div class="ba-seg">
                          <button
                            type="button"
                            :class="{ active: (currentDockWorkspace.sidebars[side]!.vacancyMode ?? 'stretch') === 'stretch' }"
                            @click="setDockZoneVacancy(side, 'stretch')"
                          >
                            拉伸填满
                          </button>
                          <button
                            type="button"
                            :class="{ active: currentDockWorkspace.sidebars[side]!.vacancyMode === 'placeholder' }"
                            @click="setDockZoneVacancy(side, 'placeholder', currentDockWorkspace.sidebars[side]!.capacity ?? Math.max(1, currentDockWorkspace.sidebars[side]!.slots.length))"
                          >
                            虚线留位
                          </button>
                        </div>
                        <label v-if="currentDockWorkspace.sidebars[side]!.vacancyMode === 'placeholder'" class="ba-cap">
                          格数
                          <input
                            type="number"
                            min="1"
                            max="8"
                            :value="currentDockWorkspace.sidebars[side]!.capacity ?? Math.max(1, currentDockWorkspace.sidebars[side]!.slots.length)"
                            @change="setDockZoneVacancy(side, 'placeholder', Number(($event.target as HTMLInputElement).value))"
                          />
                        </label>
                      </template>
                      <span v-else class="ba-off">未启用</span>
                    </div>
                  </div>
                </template>

                <!-- 独立小窗：沿用紧凑预设选择器 -->
                <PresetPicker
                  v-else-if="containerMode === 'independent'"
                  :model-value="currentPreset"
                  :count="windows.length"
                  chrome="free"
                  :area-w="Math.max(1, freeWorkArea.w)"
                  :area-h="Math.max(1, freeWorkArea.h)"
                  :primary-keys="draft.primaryKeys || []"
                  @update:model-value="pickPreset"
                />

                <!-- 自定义（独立小窗）：用户自定义模板 + Compose 代码入口 -->
                <template v-if="containerMode === 'independent' && currentPreset === 'custom'">
                  <div v-if="customTemplates.length" class="tpl-strip">
                    <button
                      v-for="t in customTemplates"
                      :key="t.id"
                      type="button"
                      class="tpl-card"
                      :class="{ active: draft.templateId === t.id }"
                      @click="pickFreeTemplate(t)"
                    >
                      <LayoutMiniThumb
                        :dsl="t.dsl"
                        :count="Math.max(windows.length || 0, 8)"
                        :primary-aspect="curPrimaryAspect"
                        :aux-aspect="curAuxAspect"
                      />
                      <div class="tpl-info">
                        <b>{{ t.name }}</b>
                        <span>{{ t.tagline }}</span>
                      </div>
                      <span
                        class="tpl-del"
                        title="删除自定义模板"
                        @click.stop="removeCustomTpl(t.id)"
                      >×</span>
                    </button>
                  </div>
                  <p v-else class="muted tpl-empty-hint">
                    还没有自定义模板；点右侧「Compose 代码」即可新建、编辑或导入。
                  </p>
                </template>

                <!-- 简洁上下文工具条 -->
                <div class="layout-toolbar">
                  <template v-if="containerMode === 'independent' && currentPreset === 'grid'">
                    <div ref="gridPickerEl" class="toolbar-group grid-picker-wrap">
                      <span class="toolbar-label">行列</span>
                      <button
                        type="button"
                        class="grid-trigger"
                        :class="{ active: !!(draft.cols && draft.rows), open: gridPickerOpen }"
                        @click="gridPickerOpen = !gridPickerOpen"
                      >
                        <Grid2x2 />
                        <span>{{ gridBadgeLabel }}</span>
                        <ChevronDown class="chev" :class="{ open: gridPickerOpen }" />
                      </button>
                      <button v-if="draft.cols || draft.rows" type="button" class="grid-reset-chip" @click="resetGrid">
                        自动
                      </button>
                      <div
                        v-if="gridPickerOpen"
                        class="grid-popover"
                        role="dialog"
                        aria-label="选择行列网格"
                        @mouseleave="gridHover = null"
                      >
                        <div class="grid-popover-head">
                          <span class="grid-readout">{{ gridHoverText }}</span>
                          <button type="button" class="grid-auto-btn" :class="{ active: !draft.cols && !draft.rows }" @click="resetGrid">
                            自动行列
                          </button>
                        </div>
                        <div class="grid-matrix" role="grid">
                          <div v-for="r in GRID_ROWS" :key="r" class="grid-row" role="row">
                            <button
                              v-for="c in GRID_COLS"
                              :key="c"
                              type="button"
                              class="grid-cell"
                              :class="{ active: isCellActive(r, c), selected: !gridHover && draft.cols === c && draft.rows === r }"
                              @mouseenter="gridHover = { r, c }"
                              @click="pickGrid(r, c)"
                            />
                          </div>
                        </div>
                      </div>
                    </div>
                  </template>

                  <label
                    class="autoswap-check"
                    title="开启后，激活或点击某个辅位小窗时，带短防抖平滑放大换入主位"
                  >
                    <input
                      v-if="containerMode === 'dock' && currentDock"
                      v-model="currentDock.autoSwapFocus"
                      type="checkbox"
                    />
                    <input v-else v-model="draft.autoSwapFocus" type="checkbox" />
                    <span>点击小窗自动切主位</span>
                  </label>

                  <div class="toolbar-right">
                    <button
                      v-if="containerMode === 'independent' && currentPreset === 'custom'"
                      type="button"
                      class="btn small"
                      :class="{ primary: showCodeDrawer }"
                      @click="showCodeDrawer = !showCodeDrawer"
                    >
                      <Code2 />Compose 代码
                    </button>
                    <button
                      v-if="containerMode === 'independent'"
                      type="button"
                      class="btn small"
                      @click="capture"
                    >
                      <Crosshair />记住当前位置
                    </button>
                  </div>
                </div>

                <!-- 折叠 Compose 代码编辑器（仅独立小窗 custom 预设） -->
                <div
                  v-if="showCodeDrawer && containerMode === 'independent' && currentPreset === 'custom'"
                  class="inline-code-wrap"
                >
                  <ComposeCodeDrawer
                    :model-value="activeDsl"
                    :account-count="windows.length"
                    :template-name="activeTemplateName"
                    @update:model-value="onInlineDslChange"
                    @saved-template="onSavedCustomTpl"
                    @imported-template="onImportedCustomTpl"
                  />
                </div>

                <!-- 自由小窗预览画布 -->
                <div class="free-preview-wrap">
                  <div
                    ref="freeCanvasEl"
                    class="free-canvas"
                    :style="{
                      aspectRatio:
                        containerMode === 'dock'
                          ? `${dockViewport.w}/${dockViewport.h}`
                          : `${W}/${H}`,
                    }"
                    title="拖动区域分割线可实时调大小，点击空白处进入全屏精细编辑"
                    @click="onCanvasClick"
                  >
                    <template v-if="containerMode === 'independent'">
                      <div
                        v-for="(s, i) in windows"
                        :key="s.accountKey"
                        class="free-block"
                        :class="{ on: curSlot?.accountKey === s.accountKey, primary: isPrimarySlot(s.accountKey) }"
                        :style="freeBlockStyle(s, i)"
                      >
                        <div class="free-block-head">
                          <b>{{ i + 1 }}</b>
                          <span>{{ slotName(s) }}</span>
                          <Star v-if="isPrimarySlot(s.accountKey)" class="fstar" />
                        </div>
                        <small>{{ freeBlockDim(s) }}</small>
                      </div>
                      <div
                        v-for="sp in !savedRectsUsable && !freePresetSolved ? freeSolved.splitters : []"
                        :key="sp.id"
                        class="split-handle"
                        :class="[sp.axis, { dragging: activeSplitId === sp.id }]"
                        :style="{
                          left: `${(sp.x / W) * 100}%`,
                          top: `${(sp.y / H) * 100}%`,
                          width: sp.axis === 'vertical' ? '10px' : `${(sp.w / W) * 100}%`,
                          height: sp.axis === 'horizontal' ? '10px' : `${(sp.h / H) * 100}%`,
                          transform: sp.axis === 'vertical' ? 'translateX(-2px)' : 'translateY(-2px)',
                        }"
                        title="拖动调整相邻区域大小比例"
                        @click.stop
                        @pointerdown="startSplitDrag(sp, $event)"
                      />
                    </template>
                    <template v-else>
                      <div
                        v-for="sd in freeDocksSolved"
                        :key="sd.dock.id"
                        class="dock-preview-box"
                        :class="{ on: currentDock?.id === sd.dock.id }"
                        :style="{
                          left: `${((sd.outerRect.x - dockViewport.x) / dockViewport.w) * 100}%`,
                          top: `${((sd.outerRect.y - dockViewport.y) / dockViewport.h) * 100}%`,
                          width: `${(sd.outerRect.w / dockViewport.w) * 100}%`,
                          height: `${(sd.outerRect.h / dockViewport.h) * 100}%`,
                        }"
                      >
                        <div class="dock-preview-title">
                          <b>{{ sd.dock.name }}</b>
                          <span>{{ sd.windows.length }} 窗</span>
                        </div>
                        <div class="dock-preview-inner">
                          <template v-if="dockRuleSolvedById[sd.dock.id]">
                            <div
                              v-for="(sl, si) in dockRuleSolvedById[sd.dock.id].slots"
                              :key="`${sl.zoneId}-${sl.slotIndex}`"
                              class="dock-preview-cell"
                              :class="{ primary: sl.isPrimary, vacant: sl.empty }"
                              :title="sl.empty ? '虚线留位' : sl.label || `窗口 ${si + 1}`"
                              :style="{
                                left: `${(sl.viewportRect.x / Math.max(1, (sd.dock.w || freeWorkArea.w) - 2)) * 100}%`,
                                top: `${(sl.viewportRect.y / Math.max(1, (sd.dock.h || freeWorkArea.h) - 36)) * 100}%`,
                                width: `${(sl.viewportRect.w / Math.max(1, (sd.dock.w || freeWorkArea.w) - 2)) * 100}%`,
                                height: `${(sl.viewportRect.h / Math.max(1, (sd.dock.h || freeWorkArea.h) - 36)) * 100}%`,
                              }"
                            >
                              <span>{{ sl.empty ? "空" : sl.isPrimary ? "主" : si + 1 }}</span>
                            </div>
                          </template>
                          <template v-else-if="dockEmptySlotsById[sd.dock.id]">
                            <div
                              v-for="(sl, si) in dockEmptySlotsById[sd.dock.id].slots"
                              :key="`${sl.zone}-${sl.slotIndex}`"
                              class="dock-preview-cell"
                              :class="{ primary: sl.isPrimary, vacant: sl.empty }"
                              :style="{
                                left: `${(sl.rect.x / Math.max(1, sd.contentRect.w)) * 100}%`,
                                top: `${(sl.rect.y / Math.max(1, sd.contentRect.h)) * 100}%`,
                                width: `${(sl.rect.w / Math.max(1, sd.contentRect.w)) * 100}%`,
                                height: `${(sl.rect.h / Math.max(1, sd.contentRect.h)) * 100}%`,
                              }"
                            >
                              <span>{{ sl.empty ? "空" : sl.isPrimary ? "主" : si + 1 }}</span>
                            </div>
                          </template>
                          <template v-else>
                            <div
                              v-for="(w, wi) in sd.windows"
                              :key="w.accountKey"
                              class="dock-preview-cell"
                              :class="{ primary: w.isPrimary }"
                              :style="{
                                left: `${((w.outerX - sd.contentRect.x) / Math.max(1, sd.contentRect.w)) * 100}%`,
                                top: `${((w.outerY - sd.contentRect.y) / Math.max(1, sd.contentRect.h)) * 100}%`,
                                width: `${(w.outerW / Math.max(1, sd.contentRect.w)) * 100}%`,
                                height: `${(w.outerH / Math.max(1, sd.contentRect.h)) * 100}%`,
                              }"
                            >
                              <span>{{ w.isPrimary ? "主" : wi + 1 }}</span>
                            </div>
                          </template>
                        </div>
                      </div>
                    </template>
                    <span class="canvas-zoom-hint"><Maximize2 />点击进入全屏精细编辑</span>
                  </div>
                </div>
              </template>

              <!-- 原生窗口（传统）模式：完整保留原有排列方案 -->
              <template v-else-if="windowMode === 'native'">
                <div class="layout-options" aria-label="窗口排列方案">
                  <button
                    v-for="option in modeOptions.filter((o) => o.id !== 'fullscreen')"
                    :key="option.id"
                    type="button"
                    :class="{ active: effectiveMode === option.id }"
                    :aria-pressed="effectiveMode === option.id"
                    :disabled="!option.enabled || !!busy"
                    :title="option.reason || option.description"
                    @click="chooseLayout(option.id)"
                  >
                    <b>{{ option.label }}</b>
                    <span>{{ option.description }}</span>
                    <small v-if="!option.enabled">{{ option.reason }}</small>
                    <small v-else-if="layoutPlan?.recommendedMode === option.id">按当前数量推荐</small>
                  </button>
                </div>
                <p v-if="layoutPlan" class="screenhint plan-environment">
                  可用桌面 {{ layoutPlan.workArea.w }}×{{ layoutPlan.workArea.h }}
                  · 最小窗口 {{ layoutPlan.minW }}×{{ layoutPlan.minH }}
                  <template v-if="layoutPlan.cols && layoutPlan.rows"> · 布局 {{ layoutPlan.cols }}×{{ layoutPlan.rows }}</template>
                </p>
                <div class="sectionhead">
                  <h3>窗口位置</h3>
                  <div class="position-mode">
                    <button type="button" :class="{ active: !manual }" @click="setAuto">自动排列</button>
                    <button type="button" :class="{ active: manual }" :disabled="!windows.length || !!planError" @click="setManual">手动位置</button>
                  </div>
                </div>
                <div class="layoutbar">
                  <div class="canvas" :style="{ aspectRatio: `${W}/${H}` }">
                    <button
                      v-for="s in windows"
                      :key="s.accountKey"
                      class="wblock"
                      :class="{ on: curSlot?.accountKey === s.accountKey }"
                      :style="blockStyle(s)"
                      @pointerdown="onBlockDown($event, s)"
                      @click="slotKey = s.accountKey"
                    >
                      <b>{{ slots.indexOf(s) + 1 }} <small>{{ layerRank(s) === slots.length ? "前" : "" }}</small></b>
                    </button>
                    <p v-if="!windows.length" class="cempty">暂无启用的窗口成员</p>
                  </div>
                  <div class="position-info">
                    <div class="position-actions">
                      <button class="btn small" :disabled="!windows.length || !!planError" @click="fillGrid">
                        <Grid2x2 />按当前方案重排
                      </button>
                      <button class="btn small" @click="capture">
                        <Crosshair />记住当前位置
                      </button>
                    </div>
                    <span class="screenhint">{{
                      draft.screenW ? `记录屏幕 ${W}×${H}` : `当前屏幕 ${W}×${H}`
                    }}</span>
                  </div>
                </div>
              </template>

              <!-- 专注全屏模式 -->
              <div v-else class="fullscreen-summary">
                <p class="screenhint fullscreenhint">全屏成员无需设置窗口位置，通过监控墙或 Alt+Tab 切换。</p>
                <div v-if="curSlot" class="layer-actions">
                  <span>{{ slotName(curSlot) }} · {{ layerText(curSlot) }}</span>
                  <button class="btn small" @click="setLayer(true)">移到最前</button>
                  <button class="btn small" @click="setLayer(false)">移到最后</button>
                </div>
              </div>
            </section>
            <section class="members">
              <div class="sectionhead">
                <h3>组内成员</h3>
                <span class="muted">按顺序记录成员，单独设置只对这组生效</span
                ><button class="btn small" @click="showAdd = !showAdd">
                  <Plus />添加成员
                </button>
              </div>
              <div v-if="showAdd" class="addpanel">
                <div class="addtools">
                  <input
                    v-model="addQuery"
                    aria-label="搜索可加入的账号"
                    placeholder="搜索账号、渠道或标签"
                  /><select v-model="addTag" aria-label="按标签筛选">
                    <option value="">全部标签</option>
                    <option v-for="t in tagPicks" :key="t" :value="t">
                      {{ t }}
                    </option></select
                  ><button
                    class="btn small"
                    :disabled="!filteredAvailable.length"
                    @click="addFiltered"
                  >
                    加入筛选结果（{{ filteredAvailable.length }}）</button
                  ><button
                    class="icon"
                    aria-label="收起添加成员"
                    @click="showAdd = false"
                  >
                    <X />
                  </button>
                </div>
                <div class="addlist">
                  <button
                    v-for="a in filteredAvailable"
                    :key="a.id"
                    class="addaccount"
                    @click="addSlot(a)"
                  >
                    <Plus /><span>{{ accountName(a) }}</span
                    ><small>{{ channelLabel(a.channel) }}</small>
                  </button>
                  <p v-if="!filteredAvailable.length" class="muted">
                    {{
                      available.length ? "没有匹配的账号" : "全部账号都已加入"
                    }}
                  </p>
                </div>
              </div>
              <div v-if="slots.length" class="member-table">
                <div class="thead">
                  <span>#</span>
                  <span>账号 / 渠道</span>
                  <span>{{
                    windowMode === "free"
                      ? containerMode === "dock"
                        ? "归属容器 / 主位"
                        : "主位 / 尺寸"
                      : windows.length
                        ? "位置"
                        : "层级"
                  }}</span>
                  <span>画质</span>
                  <span>帧率</span>
                  <span>显示</span>
                  <label
                    class="th-check"
                    :title="autoEnterMaster ? '全选 / 取消全选自动进入游戏' : '总开关已关闭'"
                  >
                    <input
                      v-if="autoEnterMaster"
                      type="checkbox"
                      :checked="allAutoEnterChecked"
                      @change="toggleAllAutoEnter(($event.target as HTMLInputElement).checked)"
                    />
                    <span>{{ autoEnterMaster ? "自动进" : "总开关已关" }}</span>
                  </label>
                  <span>启用</span>
                  <span>顺序 / 移出</span>
                </div>
                <div
                  v-for="(s, i) in slots"
                  :key="s.accountKey"
                  class="trow"
                  :class="{
                    on: curSlot?.accountKey === s.accountKey,
                    off: s.disabled,
                  }"
                  @click="slotKey = s.accountKey"
                >
                  <span class="idx">{{ i + 1 }}</span>
                  <div class="account">
                    <b :title="slotName(s)">{{ slotName(s) }}</b
                    ><span
                      >{{
                        accOf(s.accountKey)
                          ? channelLabel(accOf(s.accountKey)!.channel)
                          : "账号已删除"
                      }}<em v-if="accOf(s.accountKey)?.cred === 'expired'">
                        · 凭证过期</em
                      ><em v-else-if="accOf(s.accountKey)?.regionBlocked">
                        · 需检查渠道</em
                      ></span
                    >
                  </div>
                  <div class="pos">
                    <template v-if="windowMode === 'free' && containerMode === 'dock'">
                      <div class="slot-dock-row" @click.stop>
                        <select
                          :value="dockIdOfSlot(s.accountKey)"
                          class="dock-assign-sel"
                          @change="assignSlotToDock(s.accountKey, ($event.target as HTMLSelectElement).value)"
                        >
                          <option value="">未分配</option>
                          <option v-for="d in draft.docks || []" :key="d.id" :value="d.id">
                            {{ d.name }}
                          </option>
                        </select>
                        <button
                          type="button"
                          class="slot-star-btn"
                          :class="{ on: isPrimarySlot(s.accountKey) }"
                          title="设为主位（大窗）"
                          @click="togglePrimarySlot(s.accountKey)"
                        >
                          <Star />
                        </button>
                      </div>
                    </template>
                    <template v-else-if="windowMode === 'free'">
                      <div class="slot-dock-row" @click.stop>
                        <button
                          type="button"
                          class="slot-star-btn"
                          :class="{ on: isPrimarySlot(s.accountKey) }"
                          title="设为主位（大窗）"
                          @click="togglePrimarySlot(s.accountKey)"
                        >
                          <Star />
                          <span>{{ isPrimarySlot(s.accountKey) ? "主位" : "辅位" }}</span>
                        </button>
                        <small class="layer-hint">{{ freeBlockDim(s) || "自动" }}</small>
                      </div>
                    </template>
                    <template v-else>
                      <span>{{
                        finalDisplay(s) === "fullscreen"
                          ? "全屏"
                          : s.disabled
                            ? "本次跳过"
                            : s.hasRect
                              ? `${s.x},${s.y} · ${s.w}×${s.h}`
                              : "自动"
                      }}</span>
                      <small class="layer-hint">{{ layerText(s) }}</small>
                    </template>
                  </div><select
                    v-model="s.mode"
                    :aria-label="`${slotName(s)}画质`"
                    @click.stop
                  >
                    <option v-for="x in QUALITIES" :key="x.v" :value="x.v">
                      {{ x.v ? x.label : "跟随组" }}
                    </option></select
                  ><select
                    v-model.number="s.fps"
                    :aria-label="`${slotName(s)}帧率`"
                    @click.stop
                  >
                    <option v-for="n in [0, 30, 60, 120]" :key="n" :value="n">
                      {{ n || "跟随组" }}
                    </option></select
                  ><select
                    v-model="s.display"
                    :aria-label="`${slotName(s)}显示方式`"
                    @click.stop
                  >
                    <option v-for="x in DISPLAYS" :key="x.v" :value="x.v">
                      {{ x.v ? x.label : "跟随组" }}
                    </option></select
                  ><label
                    class="enabled"
                    :title="
                      autoEnterMaster
                        ? `${slotName(s)}自动进入：勾上就点`
                        : '总开关已关闭'
                    "
                    ><input
                      type="checkbox"
                      :disabled="!autoEnterMaster"
                      :checked="s.autoEnter !== false"
                      :aria-label="`${slotName(s)}自动进入`"
                      @click.stop
                      @change="
                        s.autoEnter = ($event.target as HTMLInputElement)
                          .checked
                      " /></label
                  ><label class="enabled"
                    ><input
                      :checked="!s.disabled"
                      type="checkbox"
                      :aria-label="`启用${slotName(s)}`"
                      @click.stop
                      @change="
                        s.disabled = !($event.target as HTMLInputElement)
                          .checked
                      "
                  /></label>
                  <div class="ops">
                    <button
                      class="icon"
                      title="上移"
                      aria-label="上移"
                      :disabled="i === 0"
                      @click.stop="move(i, -1)"
                    >
                      <ChevronUp /></button
                    ><button
                      class="icon"
                      title="下移"
                      aria-label="下移"
                      :disabled="i === slots.length - 1"
                      @click.stop="move(i, 1)"
                    >
                      <ChevronDown /></button
                    ><button
                      class="icon"
                      title="移出组"
                      aria-label="移出组"
                      @click.stop="removeSlot(i)"
                    >
                      <X />
                    </button>
                  </div>
                </div>
              </div>
              <div v-else class="member-empty">
                <p>还没有成员</p>
                <span>加入经常一起启动的账号，保存后即可反复使用。</span
                ><button class="btn" @click="showAdd = true">
                  <Plus />选择账号
                </button>
              </div>
            </section>
          </fieldset>
        </div>
        <footer class="footerhint">
          {{
            dirty
              ? "修改尚未保存。点击启动时会先保存，保存失败不会继续启动。"
              : "这套配置已保存，可直接启动；账号副本可作为独立成员加入。"
          }}
        </footer>
      </section>
      <section v-else class="empty">
        <Monitor />
        <h3>把常用账号存成启动组</h3>
        <p>选好成员、画质和窗口位置，下次一键启动。</p>
        <button
          class="btn primary"
          :disabled="!!busy"
          @click="requestAction({ kind: 'new' })"
        >
          <Plus />{{ busy === "create" ? "创建中…" : "新建启动组" }}
        </button>
        <p v-if="error" class="warning" role="alert">
          {{ privateText(error) }}
        </p>
      </section>
    </div>
    <div
      v-if="pending"
      class="dialog-backdrop"
      @click.self="!busy && (pending = null)"
    >
      <section
        class="dialog"
        role="dialog"
        aria-modal="true"
        :aria-label="pending.kind === 'delete' ? '删除启动组' : '未保存的修改'"
      >
        <h3>
          {{
            pending.kind === "delete"
              ? "删除这套启动组？"
              : "要保存当前修改吗？"
          }}
        </h3>
        <p>
          {{
            privateText(
              pending.kind === "delete"
                ? `将删除「${draft?.name}」及组内配置，账号本身会保留。此操作无法撤销。`
                : `「${draft?.name}」有未保存的修改。保存后再继续，或放弃这次修改。`,
            )
          }}
        </p>
        <p v-if="error" class="warning" role="alert">
          {{ privateText(error) }}
        </p>
        <div class="dialog-actions">
          <button class="btn" :disabled="!!busy" @click="pending = null">
            取消</button
          ><template v-if="pending.kind !== 'delete'"
            ><button
              class="btn"
              :disabled="!!busy"
              @click="resolvePending(false)"
            >
              放弃修改</button
            ><button
              class="btn primary"
              :disabled="!!busy"
              @click="resolvePending(true)"
            >
              {{ busy === "save" ? "保存中…" : "保存并继续" }}
            </button></template
          ><button
            v-else
            class="btn danger"
            :disabled="!!busy"
            @click="perform(pending)"
          >
            确认删除
          </button>
        </div>
      </section>
    </div>
    <!-- 超大 / 全屏精细布局画布 -->
    <LayoutEditorModal
      v-if="draft"
      :open="showEditorModal"
      :group-name="draft.name"
      :window-mode="windowMode === 'free' ? 'free' : 'native'"
      :container-mode="containerMode"
      :screen-w="W"
      :screen-h="H"
      :work-area="freeWorkArea"
      :monitors="store.monitors"
      :accounts="editorAccounts"
      :primary-keys="draft.primaryKeys || []"
      :preset="currentPreset"
      :template-id="draft.templateId || ''"
      :compose-dsl="activeDsl"
      :cols="draft.cols || 0"
      :rows="draft.rows || 0"
      :aspect="draft.aspect || '16:9'"
      :primary-aspect="draft.primaryAspect || '16:9'"
      :aux-aspect="draft.auxAspect || 'fill'"
      :docks="draft.docks || []"
      :custom-templates="customTemplates"
      @close="showEditorModal = false; refreshSavedRuleTemplates()"
      @apply="applyEditorResult($event); refreshSavedRuleTemplates()"
      @capture="capture"
    />
  </div>
</template>

<style scoped>
.layout-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 14px;
  padding: 8px 12px;
  margin-bottom: 10px;
  background: var(--s1);
  border: 1px solid var(--line);
  border-radius: 6px;
}
.toolbar-toggle {
  position: relative;
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  color: var(--dim);
  cursor: pointer;
  user-select: none;
}
.toolbar-toggle input {
  position: absolute;
  opacity: 0;
  width: 0;
  height: 0;
  pointer-events: none;
}
.toolbar-toggle:has(input:focus-visible) .toggle-track {
  outline: 2px solid var(--acc);
  outline-offset: 2px;
}
.toggle-track {
  width: 30px;
  height: 16px;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.14);
  border: 1px solid var(--line2);
  padding: 1px;
  display: inline-flex;
  align-items: center;
  transition: background 0.15s ease, border-color 0.15s ease;
}
.toggle-thumb {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  background: var(--dim);
  transition: transform 0.15s ease, background 0.15s ease;
}
.toolbar-toggle.on .toggle-track {
  background: rgba(216, 180, 124, 0.28);
  border-color: var(--acc);
}
.toolbar-toggle.on .toggle-thumb {
  transform: translateX(14px);
  background: var(--acc);
}
.toolbar-toggle.on .toggle-text {
  color: var(--tx);
  font-weight: 500;
}
.toolbar-group {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.toolbar-label {
  font-size: 12px;
  color: var(--faint);
  white-space: nowrap;
}
.segmented {
  display: inline-flex;
  flex-wrap: wrap;
  gap: 2px;
  padding: 2px;
  background: var(--s0);
  border: 1px solid var(--line);
  border-radius: 5px;
}
.segmented button {
  height: 24px;
  padding: 0 8px;
  border: 0;
  border-radius: 3px;
  background: transparent;
  color: var(--dim);
  font-size: 12px;
  white-space: nowrap;
}
.segmented button:hover {
  color: var(--tx);
}
.segmented button.active {
  background: rgba(216, 180, 124, 0.16);
  color: var(--acc);
  font-weight: 500;
}
.grid-picker-wrap {
  position: relative;
}
.grid-trigger {
  height: 28px;
  padding: 0 9px;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  border: 1px solid var(--line2);
  border-radius: 5px;
  background: var(--s0);
  color: var(--dim);
  font-size: 12px;
  white-space: nowrap;
}
.grid-trigger:hover,
.grid-trigger.open {
  color: var(--tx);
  border-color: rgba(255, 255, 255, 0.24);
}
.grid-trigger.active {
  border-color: var(--acc);
  background: rgba(216, 180, 124, 0.1);
  color: var(--acc);
}
.grid-trigger .chev {
  width: 14px;
  height: 14px;
  transition: transform 0.15s ease;
}
.grid-trigger .chev.open {
  transform: rotate(180deg);
}
.grid-reset-chip {
  height: 24px;
  padding: 0 7px;
  border: 1px solid var(--line);
  border-radius: 4px;
  background: transparent;
  color: var(--dim);
  font-size: 11px;
  white-space: nowrap;
}
.grid-reset-chip:hover {
  color: var(--tx);
  border-color: var(--line2);
}
.grid-popover {
  position: absolute;
  top: calc(100% + 6px);
  right: 0;
  z-index: 30;
  padding: 10px;
  background: var(--s2);
  border: 1px solid var(--line2);
  border-radius: 8px;
  box-shadow: 0 14px 36px rgba(0, 0, 0, 0.55);
}
.grid-popover-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 8px;
}
.grid-readout {
  font-size: 12px;
  color: var(--tx);
  font-weight: 500;
  white-space: nowrap;
}
.grid-auto-btn {
  height: 22px;
  padding: 0 7px;
  border: 1px solid var(--line2);
  border-radius: 4px;
  background: transparent;
  color: var(--dim);
  font-size: 11px;
  white-space: nowrap;
}
.grid-auto-btn:hover {
  color: var(--tx);
}
.grid-auto-btn.active {
  border-color: var(--acc);
  color: var(--acc);
  background: rgba(216, 180, 124, 0.1);
}
.grid-matrix {
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.grid-row {
  display: flex;
  gap: 3px;
}
.grid-cell {
  width: 22px;
  height: 18px;
  padding: 0;
  border: 1px solid var(--line2);
  border-radius: 3px;
  background: var(--s1);
  transition: background 0.08s ease, border-color 0.08s ease;
}
.grid-cell.active {
  border-color: var(--acc);
  background: rgba(216, 180, 124, 0.24);
}
.grid-cell.selected {
  background: rgba(216, 180, 124, 0.42);
}
.layout-options {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
  margin: 0 0 12px;
}
.layout-options button {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 12px;
  text-align: left;
  border: 1px solid var(--line2);
  border-radius: 6px;
  color: var(--dim);
  background: transparent;
}
.layout-options button.active {
  border-color: var(--acc);
  background: rgba(216, 180, 124, 0.06);
}
.layout-options b {
  color: var(--tx);
  font-size: 13px;
  font-weight: 600;
}
.layout-options span,
.layout-options small {
  font-size: 12px;
  line-height: 1.5;
}
.layout-options small {
  color: var(--faint);
}
.plan-environment,
.plan-reason {
  margin: 8px 0;
}
.fullscreen-summary { margin-top: 12px; }
.fullscreenhint { margin: 0 0 10px; }
.layer-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  align-items: center;
  font-size: 12px;
  color: var(--dim);
}
.layer-hint {
  display: block;
  font-size: 11px;
  color: var(--faint);
}

.sheet {
  --s0: #09090a;
  --s1: #101012;
  --s2: #161619;
  --line: rgba(255, 255, 255, 0.08);
  --line2: rgba(255, 255, 255, 0.14);
  --tx: #f4f2ef;
  --dim: #a5a29c;
  --faint: #8b8781;
  --acc: #d8b47c;
  --bad: #d49788;
  position: fixed;
  inset: 0;
  z-index: 60;
  display: flex;
  flex-direction: column;
  background: var(--s0);
  color: var(--tx);
  font-size: 14px;
  line-height: 1.5;
  min-width: 0;
  min-height: 0;
}
.sheet.embedded {
  position: relative;
  inset: auto;
  flex: 1;
  height: 100%;
  background: transparent;
  z-index: auto;
}
.sheet * {
  box-sizing: border-box;
}
.sheet button,
.sheet input,
.sheet select {
  font: inherit;
}
.sheet button {
  cursor: pointer;
}
.sheet button:disabled {
  opacity: 0.42;
  cursor: default;
}
.sheet button:focus-visible,
.sheet input:focus-visible,
.sheet select:focus-visible {
  outline: 2px solid var(--acc);
  outline-offset: 2px;
}
.sheet svg {
  width: 16px;
  height: 16px;
  flex: none;
  stroke-width: 1.5;
}
.top {
  height: 52px;
  flex: none;
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 0 20px;
  border-bottom: 1px solid var(--line);
}
.top h2 {
  font-size: 16px;
  margin: 0;
  font-weight: 600;
}
.top > span {
  font-size: 13px;
  color: var(--dim);
}
.close {
  margin-left: auto;
}
.body {
  display: flex;
  min-height: 0;
  flex: 1;
}
.nav {
  width: 220px;
  flex: none;
  background: var(--s1);
  border-right: 1px solid var(--line);
  display: flex;
  flex-direction: column;
  min-height: 0;
}
.nsearch {
  padding: 16px 12px;
  display: flex;
  align-items: center;
  gap: 8px;
}
.nsearch svg {
  color: var(--faint);
}
input,
select {
  min-width: 0;
  background: var(--s1);
  color: var(--tx);
  border: 1px solid var(--line2);
  border-radius: 5px;
  height: 36px;
  padding: 0 8px;
  color-scheme: dark;
}
.nsearch input {
  width: 100%;
  height: 36px;
  font-size: 13px;
}
.nlist {
  flex: 1;
  overflow: auto;
}
.nitem {
  width: 100%;
  padding: 12px 16px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  border: 0;
  border-left: 2px solid transparent;
  background: transparent;
  color: var(--tx);
  text-align: left;
}
.nitem:hover {
  background: rgba(255, 255, 255, 0.03);
}
.nitem.on {
  border-left-color: var(--acc);
  background: var(--s2);
}
.nitem b {
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 14px;
  font-weight: 600;
}
.nitem > span {
  color: var(--dim);
  font-size: 12px;
}
.nitem em {
  font-style: normal;
}
.newgroup {
  margin: 12px 12px 0;
  padding: 0 12px;
  height: 36px;
  display: flex;
  align-items: center;
  gap: 8px;
  border: 1px dashed var(--line2);
  border-radius: 5px;
  background: transparent;
  color: var(--dim);
}
.navhint {
  font-size: 12px;
  color: var(--faint);
  margin: 12px 16px 16px;
}
.navempty {
  padding: 8px 16px;
}
.detail {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 20px 24px 0;
}
.dhead {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.namein {
  flex: 1;
  min-width: 120px;
  width: 160px;
  height: 40px;
  padding: 0 8px;
  font-size: 24px !important;
  line-height: 1.3;
  font-weight: 600 !important;
  letter-spacing: -0.02em;
  background: transparent;
  border-color: transparent;
}
.namein:hover,
.namein:focus {
  border-color: var(--line2);
}
.save-state {
  color: var(--dim);
  font-size: 12px;
  white-space: nowrap;
}
.dacts {
  display: flex;
  gap: 8px;
  align-items: center;
}
.icon {
  height: 28px;
  width: 28px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 0;
  border: 0;
  background: transparent;
  border-radius: 4px;
  color: var(--dim);
  flex: none;
}
.icon:hover {
  background: rgba(255, 255, 255, 0.06);
  color: var(--tx);
}
.btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  height: 36px;
  padding: 0 12px;
  border: 1px solid var(--line2);
  border-radius: 5px;
  background: transparent;
  color: var(--tx);
  white-space: nowrap;
  font-size: 13px !important;
}
.btn:hover {
  background: rgba(255, 255, 255, 0.05);
}
.btn.primary {
  background: var(--acc);
  border-color: transparent;
  color: #14120c;
  font-weight: 600;
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.18);
}
.btn.small {
  height: 32px;
  font-size: 12px !important;
}
.overview {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  margin-top: 12px;
  font-size: 13px;
}
.overview strong {
  font-weight: 600;
}
.overview strong span {
  font-weight: 400;
  color: var(--dim);
}
.textbtn {
  border: 0;
  background: transparent;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--dim);
  padding: 0;
  height: 28px;
  font-size: 13px !important;
}
.textbtn .open {
  transform: rotate(180deg);
}
.summary {
  color: var(--dim);
}
.launchhint {
  color: var(--dim);
  margin: 4px 0 12px;
  font-size: 13px;
}
.warning {
  color: var(--bad) !important;
}
.feedback {
  border-left: 2px solid var(--line2);
  padding: 8px 12px;
  background: rgba(255, 255, 255, 0.025);
  font-size: 13px;
  color: var(--dim);
  margin-bottom: 12px;
  max-height: 96px;
  overflow: auto;
  flex: none;
}
.feedback.warning {
  border-left-color: var(--bad);
}
.detail-scroll {
  flex: 1;
  min-height: 0;
  overflow: auto;
  scrollbar-gutter: stable;
  /* 滚动容器会裁切外置焦点环，两侧留出完整的 4px 绘制空间。 */
  padding: 4px;
}
.layout-notice {
  margin: 0 0 8px;
  font-size: 13px;
}
.editor {
  border: 0;
  margin: 0;
  padding: 0;
  min-width: 0;
}
.settings {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px 16px;
  padding: 16px 0;
  border-top: 1px solid var(--line);
}
.settings > label {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--dim);
}
.settings select {
  width: 100%;
  font-size: 13px;
}
.checks {
  display: flex;
  gap: 8px;
  flex-direction: column;
  justify-content: center;
  font-size: 13px;
  color: var(--dim);
}
.checks label {
  display: flex;
  align-items: center;
  gap: 8px;
}
.checks input,
.enabled input {
  width: 16px;
  height: 16px;
  margin: 0;
  padding: 0;
  accent-color: var(--acc);
}
.settinghint {
  grid-column: 1/-1;
  font-size: 12px;
  color: var(--dim);
  margin: 0;
}
.sectionhead {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  min-height: 40px;
}
.sectionhead h3 {
  font-size: 16px;
  line-height: 1.3;
  letter-spacing: -0.01em;
  margin: 0;
  font-weight: 600;
}
.sectionhead > .btn {
  margin-left: auto;
}
.muted {
  color: var(--dim);
  font-size: 13px;
  margin: 0;
}
.sectionhead > .muted {
  font-size: 12px;
}
.position {
  border-top: 1px solid var(--line);
  padding: 12px 0 16px;
}
.position-mode {
  display: flex;
  padding: 2px;
  border: 1px solid var(--line);
  border-radius: 5px;
}
.position-mode button {
  border: 0;
  background: transparent;
  color: var(--dim);
  height: 28px;
  padding: 0 8px;
  font-size: 12px;
}
.position-mode .active {
  background: rgba(255, 255, 255, 0.08);
  color: var(--tx);
  border-radius: 3px;
}
.layoutbar {
  display: flex;
  align-items: flex-start;
  gap: 16px;
  margin-top: 8px;
}
.canvas {
  position: relative;
  flex: none;
  width: 240px;
  max-height: 180px;
  border: 1px solid var(--line2);
  background: #101012;
  overflow: hidden;
  border-radius: 4px;
}
.wblock {
  position: absolute;
  padding: 0;
  min-width: 0;
  min-height: 0;
  border: 1px solid rgba(165, 162, 156, 0.5);
  background: rgba(165, 162, 156, 0.09);
  color: var(--dim);
  border-radius: 2px;
  text-align: left;
  cursor: grab !important;
  touch-action: none;
}
.wblock.on {
  border-color: var(--acc);
  background: rgba(216, 180, 124, 0.16);
  color: var(--acc);
  z-index: 1;
}
.wblock b {
  position: absolute;
  left: 4px;
  top: 0;
  font-size: 11px;
  font-weight: 600;
}
.cempty {
  position: absolute;
  inset: 0;
  display: grid;
  place-content: center;
  font-size: 12px;
  margin: 0;
  color: var(--dim);
  padding: 8px;
}
.position-info {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.position-info > .muted {
  font-size: 12px;
}
.coords {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.coordname {
  font-size: 12px;
  color: var(--dim);
  max-width: 100%;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
  width: 100%;
}
.coords label {
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
  color: var(--dim);
}
.coords input {
  width: 64px;
  height: 28px;
  font-family: Consolas, monospace;
  font-size: 12px;
  padding: 0 4px;
}
.coords input:disabled {
  opacity: 0.5;
}
.position-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}
.screenhint {
  font-size: 12px;
  color: var(--faint);
}
.position-warning {
  font-size: 12px;
  margin: 8px 0 0;
}
.members {
  border-top: 1px solid var(--line);
  padding-top: 12px;
  padding-bottom: 16px;
}
.member-table {
  width: 100%;
  margin-top: 8px;
}
.thead,
.trow {
  display: grid;
  grid-template-columns:
    24px minmax(110px, 1fr) minmax(110px, 152px)
    88px 72px 80px 64px 40px 84px;
  gap: 8px;
  align-items: center;
}
.thead {
  height: 36px;
  color: var(--dim);
  font-size: 12px;
  border-bottom: 1px solid var(--line);
}
.trow {
  min-height: 64px;
  border-bottom: 1px solid var(--line);
  padding: 8px 0;
}
.trow.on {
  background: rgba(255, 255, 255, 0.035);
}
.trow.off .account,
.trow.off .pos,
.trow.off .idx {
  opacity: 0.5;
}
.idx {
  font-size: 12px;
  color: var(--dim);
  padding-left: 4px;
}
.account {
  display: flex;
  flex-direction: column;
  min-width: 0;
  gap: 4px;
}
.account b {
  font-size: 14px;
  font-weight: 500;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.account > span {
  font-size: 12px;
  color: var(--dim);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.account em {
  font-style: normal;
  color: var(--bad);
}
.pos {
  color: var(--dim);
  font-size: 11px;
  white-space: nowrap;
  text-overflow: ellipsis;
  overflow: hidden;
  font-variant-numeric: tabular-nums;
}
.trow select {
  width: 100%;
  height: 32px;
  font-size: 12px;
  padding: 0 4px;
}
.enabled {
  display: flex;
  justify-content: center;
}
.ops {
  display: flex;
  gap: 0;
}
.ops .icon {
  width: 28px;
  height: 28px;
}
.addpanel {
  margin: 8px 0 16px;
  border: 1px solid var(--line2);
  border-radius: 5px;
  padding: 12px;
  background: var(--s1);
}
.addtools {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
}
.addtools > input {
  flex: 1;
  min-width: 160px;
  font-size: 13px;
  height: 32px;
}
.addtools > select {
  height: 32px;
  max-width: 160px;
  font-size: 12px;
}
.addlist {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
  max-height: 196px;
  overflow: auto;
  margin-top: 8px;
}
.addaccount {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  height: 40px;
  background: transparent;
  color: var(--tx);
  border: 0;
  border-bottom: 1px solid var(--line);
  text-align: left;
}
.addaccount > span {
  font-size: 13px;
  min-width: 0;
  white-space: nowrap;
  text-overflow: ellipsis;
  overflow: hidden;
}
.addaccount small {
  margin-left: auto;
  white-space: nowrap;
  font-size: 12px;
  color: var(--dim);
}
.addaccount svg {
  width: 14px;
  height: 14px;
}
.addaccount:hover {
  background: rgba(255, 255, 255, 0.04);
}
.member-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding: 32px 16px;
  color: var(--dim);
  font-size: 13px;
}
.member-empty p {
  margin: 0;
  color: var(--tx);
  font-size: 16px;
}
.member-empty .btn {
  margin-top: 8px;
}
.footerhint {
  flex: none;
  padding: 12px 0;
  border-top: 1px solid var(--line);
  color: var(--dim);
  font-size: 12px;
}
.empty {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 24px;
  text-align: center;
  gap: 12px;
}
.empty > svg {
  width: 32px;
  height: 32px;
  color: var(--dim);
}
.empty h3 {
  margin: 0;
  font-size: 20px;
  letter-spacing: -0.02em;
  font-weight: 600;
}
.empty p {
  margin: 0 0 8px;
  color: var(--dim);
  font-size: 13px;
}
.dialog-backdrop {
  position: fixed;
  inset: 0;
  z-index: 100;
  display: grid;
  place-items: center;
  background: rgba(0, 0, 0, 0.55);
  padding: 24px;
}
.dialog {
  width: 420px;
  max-width: 100%;
  padding: 24px;
  background: var(--s2);
  border: 1px solid var(--line2);
  border-radius: 8px;
  box-shadow: 0 24px 64px rgba(0, 0, 0, 0.55);
}
.dialog h3 {
  font-size: 16px;
  margin: 0 0 12px;
  font-weight: 600;
}
.dialog p {
  font-size: 13px;
  color: var(--dim);
  margin: 0 0 24px;
}
.dialog-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
.danger {
  color: var(--bad);
  border-color: var(--bad);
}
@media (max-width: 1200px) {
  .nav {
    width: 180px;
  }
  .detail {
    padding: 16px 16px 0;
  }
  .dhead {
    gap: 4px;
  }
  .dacts {
    gap: 4px;
  }
  .dacts .btn {
    padding: 0 8px;
  }
  .namein {
    font-size: 20px !important;
    min-width: 120px;
  }
  .canvas {
    width: 200px;
  }
  .thead,
  .trow {
    grid-template-columns: 20px minmax(96px, 1fr) 110px 76px 64px 72px 58px 34px 72px;
    gap: 4px;
  }
  .ops .icon {
    width: 24px;
  }
  .summary {
    display: none;
  }
  .coords input {
    width: 56px;
  }
  .position-actions {
    gap: 4px;
  }
  .position-actions .btn {
    padding: 0 8px;
  }
  .top {
    padding: 0 16px;
  }
  .trow {
    min-height: 64px;
  }
  .sectionhead {
    gap: 8px;
  }
}
@media (max-width: 980px) {
  .nav {
    width: 156px;
  }
  .top > span {
    display: none;
  }
  .dacts {
    margin-left: auto;
  }
  .save-state {
    margin-left: auto;
  }
  .dhead .namein {
    flex-basis: 65%;
  }
  .dhead .dacts {
    width: 100%;
    justify-content: flex-end;
    margin-top: 4px;
  }
  .layoutbar {
    gap: 12px;
  }
  .canvas {
    width: 180px;
  }
  .settings {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .thead,
  .trow {
    grid-template-columns: 20px minmax(96px, 1fr) 76px 64px 72px 56px 34px 72px;
    gap: 4px;
  }
  .thead > span:nth-child(3),
  .trow > .pos {
    display: none;
  }
  .sectionhead > .muted {
    display: none;
  }
  .detail {
    padding-left: 12px;
    padding-right: 12px;
  }
  .overview {
    gap: 8px;
  }
  .addlist {
    grid-template-columns: 1fr;
  }
  .grid-popover {
    left: 0;
    right: auto;
  }
}

/* 自由小窗 + 多容器 + Compose 布局新增样式 */
.save-state.temp {
  border-color: rgba(216, 180, 124, 0.55);
  color: var(--acc);
  background: rgba(216, 180, 124, 0.12);
}
.mode-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px;
  margin-bottom: 12px;
}
.mode-segs,
.carrier-segs {
  display: inline-flex;
  padding: 2px;
  border: 1px solid var(--line2);
  border-radius: 7px;
  background: var(--s1);
  gap: 2px;
}
.mode-segs button,
.carrier-segs button {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--dim);
  font-size: 12px;
  cursor: pointer;
}
.mode-segs button svg,
.carrier-segs button svg {
  width: 13px;
  height: 13px;
}
.mode-segs button.active,
.carrier-segs button.active {
  background: rgba(216, 180, 124, 0.16);
  color: var(--acc);
  font-weight: 600;
}
.expand-editor-btn {
  margin-left: auto;
  border-color: rgba(216, 180, 124, 0.45);
  color: var(--acc);
}
.dock-tabs {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 10px;
  padding: 8px 10px;
  border: 1px solid var(--line);
  border-radius: 7px;
  background: var(--s1);
}
.dock-tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 28px;
  padding: 0 10px;
  border: 1px solid var(--line2);
  border-radius: 6px;
  background: var(--s2);
  color: var(--dim);
  font-size: 12px;
  cursor: pointer;
}
.dock-tab svg {
  width: 12px;
  height: 12px;
}
.dock-tab.active {
  border-color: var(--acc);
  color: var(--tx);
  background: rgba(216, 180, 124, 0.12);
}
.dock-tab small {
  color: var(--faint);
}
.dock-tab em {
  font-style: normal;
  margin-left: 2px;
  color: var(--faint);
}
.dock-tab em:hover {
  color: var(--bad);
}
.dock-add {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 28px;
  padding: 0 10px;
  border: 1px dashed var(--line2);
  border-radius: 6px;
  background: transparent;
  color: var(--dim);
  font-size: 12px;
  cursor: pointer;
}
.dock-add svg {
  width: 12px;
  height: 12px;
}
.dock-meta {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
}
.dock-name-inp {
  width: 132px;
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--line2);
  border-radius: 5px;
  background: var(--s0);
  color: var(--tx);
  font-size: 12px;
}
.dock-meta select {
  height: 26px;
  padding: 0 6px;
  border: 1px solid var(--line2);
  border-radius: 5px;
  background: var(--s0);
  color: var(--tx);
  font-size: 12px;
}
.tpl-empty-hint {
  margin: 0 0 10px;
  font-size: 12px;
  color: var(--faint);
}
.tpl-strip {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(146px, 1fr));
  gap: 8px;
  max-height: 230px;
  overflow-y: auto;
  padding-right: 4px;
  margin-bottom: 10px;
}
.tpl-card {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px;
  border: 1px solid var(--line2);
  border-radius: 7px;
  background: var(--s1);
  color: var(--dim);
  text-align: left;
  cursor: pointer;
}
.tpl-card.active {
  border-color: var(--acc);
  background: rgba(216, 180, 124, 0.09);
}
.tpl-info {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.tpl-info b {
  font-size: 12px;
  color: var(--tx);
}
.tpl-info span {
  font-size: 11px;
  color: var(--faint);
  line-height: 1.3;
}
.tpl-del {
  position: absolute;
  top: 4px;
  right: 6px;
  font-size: 13px;
  color: var(--faint);
}
.tpl-del:hover {
  color: var(--bad);
}
.autoswap-check {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--tx);
  cursor: pointer;
}
.autoswap-check input {
  accent-color: var(--acc);
}
.toolbar-right {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
}
.inline-code-wrap {
  margin-bottom: 12px;
}
.free-preview-wrap {
  display: flex;
  justify-content: center;
}
.free-canvas {
  position: relative;
  width: 100%;
  max-width: 560px;
  cursor: pointer;
  overflow: hidden;
  border-radius: 6px;
  border: 1px solid var(--line2);
  background: #0a0a0c;
  box-sizing: border-box;
}
.free-block {
  position: absolute;
  box-sizing: border-box;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  padding: 3px 5px;
  background: rgba(34, 36, 44, 0.92);
  border: 1px solid rgba(255, 255, 255, 0.2);
  border-radius: 3px;
  overflow: hidden;
}
.free-block.primary {
  background: rgba(54, 45, 32, 0.92);
  border-color: rgba(216, 180, 124, 0.72);
}
.free-block-head {
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  min-width: 0;
}
.free-block-head b {
  color: var(--acc);
  flex: none;
}
.free-block-head span {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--tx);
}
.free-block small {
  font-size: 10px;
  color: var(--faint);
  text-align: right;
}
.fstar {
  width: 10px;
  height: 10px;
  color: var(--acc);
  fill: var(--acc);
  flex: none;
}
.dock-preview-box {
  position: absolute;
  display: flex;
  flex-direction: column;
  border: 1.5px solid rgba(216, 180, 124, 0.55);
  border-radius: 5px;
  background: rgba(20, 22, 28, 0.92);
  overflow: hidden;
}
.dock-preview-box.on {
  border-color: var(--acc);
}
.dock-preview-title {
  position: absolute;
  top: 2px;
  left: 4px;
  right: 4px;
  z-index: 6;
  pointer-events: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 1px 5px;
  font-size: 9px;
  border-radius: 3px;
  background: rgba(16, 16, 18, 0.8);
  color: var(--tx);
}
.dock-preview-inner {
  position: absolute;
  inset: 2px;
}
.dock-preview-cell {
  position: absolute;
  display: grid;
  place-items: center;
  border: 1px solid rgba(255, 255, 255, 0.16);
  background: rgba(255, 255, 255, 0.06);
  font-size: 10px;
  color: var(--dim);
}
.dock-preview-cell.primary {
  border-color: rgba(216, 180, 124, 0.6);
  background: rgba(216, 180, 124, 0.16);
  color: var(--acc);
}
.canvas-zoom-hint {
  position: absolute;
  right: 8px;
  bottom: 8px;
  z-index: 20;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 3px 8px;
  border-radius: 999px;
  background: rgba(9, 9, 10, 0.92);
  border: 1px solid rgba(216, 180, 124, 0.45);
  color: var(--acc);
  font-size: 11px;
  pointer-events: none;
}
.canvas-zoom-hint svg {
  width: 11px;
  height: 11px;
}
.th-check {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  cursor: pointer;
}
.th-check input {
  accent-color: var(--acc);
}
.slot-dock-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.dock-assign-sel {
  flex: 1;
  min-width: 0;
  height: 26px;
  padding: 0 4px;
  border: 1px solid var(--line2);
  border-radius: 4px;
  background: var(--s1);
  color: var(--tx);
  font-size: 11px;
}
.slot-star-btn {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  height: 24px;
  padding: 0 7px;
  border: 1px solid var(--line2);
  border-radius: 4px;
  background: transparent;
  color: var(--faint);
  font-size: 11px;
  cursor: pointer;
}
.slot-star-btn svg {
  width: 11px;
  height: 11px;
}
.slot-star-btn.on {
  border-color: var(--acc);
  color: var(--acc);
  background: rgba(216, 180, 124, 0.12);
}
.slot-star-btn.on svg {
  fill: var(--acc);
}
.split-handle {
  position: absolute;
  z-index: 18;
  transition: background 0.12s;
}
.split-handle.vertical {
  cursor: col-resize;
}
.split-handle.horizontal {
  cursor: row-resize;
}
.split-handle::after {
  content: "";
  position: absolute;
  inset: 0;
  margin: auto;
  border-radius: 999px;
  background: rgba(227, 194, 138, 0.22);
  transition: background 0.12s;
}
.split-handle.vertical::after {
  width: 3px;
  height: 36px;
}
.split-handle.horizontal::after {
  height: 3px;
  width: 36px;
}
.split-handle:hover::after,
.split-handle.dragging::after {
  background: rgba(227, 194, 138, 0.95);
  box-shadow: 0 0 8px rgba(227, 194, 138, 0.55);
}

.smart-split-wrap {
  position: relative;
}
.smart-split-menu {
  position: absolute;
  top: 100%;
  left: 0;
  z-index: 40;
  margin-top: 4px;
  min-width: 196px;
  padding: 4px;
  background: #161619;
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 6px;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.55);
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.smart-split-menu button {
  text-align: left;
  padding: 6px 10px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: #f4f2ef;
  font-size: 12px;
  cursor: pointer;
}
.smart-split-menu button:hover {
  background: rgba(216, 180, 124, 0.14);
  color: #d8b47c;
}

.widget-rec-strip {
  margin-bottom: 10px;
}
.widget-rec-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
  font-size: 12px;
  color: #a5a29c;
}
.widget-rec-cards {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 8px;
}
.widget-rec-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 10px 12px;
  border: 1px solid rgba(255, 255, 255, 0.08);
  border-radius: 6px;
  background: #101012;
  color: #f4f2ef;
  text-align: left;
  cursor: pointer;
  transition: border-color 0.14s, background 0.14s;
}
.widget-rec-card:hover {
  border-color: rgba(255, 255, 255, 0.2);
  background: #161619;
}
.widget-rec-card.active {
  border-color: #d8b47c;
  background: rgba(216, 180, 124, 0.08);
}
.wrc-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: 13px;
}
.wrc-ratio {
  font-size: 11px;
  font-family: Consolas, monospace;
  font-variant-numeric: tabular-nums;
  padding: 1px 6px;
  border-radius: 4px;
  background: rgba(216, 180, 124, 0.14);
  color: #d8b47c;
}
.widget-rec-card small {
  font-size: 11px;
  color: #a5a29c;
  line-height: 1.4;
}

.block-attrs-panel {
  margin-bottom: 10px;
  padding: 8px 12px;
  border: 1px solid rgba(255, 255, 255, 0.08);
  border-radius: 6px;
  background: #101012;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.block-attr-row {
  display: flex;
  align-items: center;
  gap: 10px;
  min-height: 28px;
  font-size: 12px;
  color: #f4f2ef;
}
.ba-label,
.ba-side-toggle {
  min-width: 88px;
  font-weight: 500;
}
.ba-check {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  color: #a5a29c;
}
.ba-check input {
  accent-color: #d8b47c;
}
.ba-count,
.ba-off {
  font-size: 11px;
  color: #6d6a65;
  min-width: 36px;
}
.ba-seg {
  display: inline-flex;
  border: 1px solid rgba(255, 255, 255, 0.1);
  border-radius: 4px;
  overflow: hidden;
}
.ba-seg button {
  height: 22px;
  padding: 0 8px;
  border: none;
  background: transparent;
  color: #a5a29c;
  font-size: 11px;
  cursor: pointer;
}
.ba-seg button.active {
  background: rgba(216, 180, 124, 0.18);
  color: #d8b47c;
}
.ba-cap {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  color: #a5a29c;
}
.ba-cap input {
  width: 44px;
  height: 22px;
  padding: 0 4px;
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 4px;
  background: #161619;
  color: #f4f2ef;
  font-size: 11px;
}

.dock-preview-cell.vacant {
  background: transparent;
  border: 1px dashed rgba(216, 180, 124, 0.4);
  color: #a5a29c;
}
.dock-alloc-pill {
  font-size: 11px;
  padding: 2px 8px;
  border-radius: 4px;
  background: rgba(83, 184, 136, 0.14);
  color: #7dd3a0;
  border: 1px solid rgba(83, 184, 136, 0.28);
}
.dock-alloc-pill.warn {
  background: rgba(216, 180, 124, 0.14);
  color: #d8b47c;
  border-color: rgba(216, 180, 124, 0.35);
}
.dock-acc-picker {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  margin-bottom: 10px;
  background: #101012;
  border: 1px solid rgba(255, 255, 255, 0.08);
  border-radius: 6px;
}
.dap-label {
  font-size: 11px;
  color: #a5a29c;
}
.dap-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.dap-pill {
  height: 24px;
  padding: 0 9px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #161619;
  color: #a5a29c;
  font-size: 11px;
  cursor: pointer;
}
.dap-pill.in {
  border-color: #d8b47c;
  background: rgba(216, 180, 124, 0.16);
  color: #f4f2ef;
}
.dap-pill.other {
  opacity: 0.72;
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
.dap-pill.other small {
  font-size: 10px;
  color: #d8b47c;
}
.dap-pill em {
  margin-left: 5px;
  font-style: normal;
  opacity: 0.75;
}
.dap-group {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.dap-group-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.dap-mini-btn,
.dap-toggle-occupied {
  align-self: flex-start;
  border: none;
  background: transparent;
  color: #d8b47c;
  font-size: 11px;
  cursor: pointer;
  padding: 0;
}
.dap-empty {
  font-size: 11px;
  color: #77736d;
}
.wrc-head-actions {
  display: flex;
  align-items: center;
  gap: 6px;
}
</style>
