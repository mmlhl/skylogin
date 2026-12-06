/**
 * IDEA 风格主-侧边栏停靠工作区（DockWorkspaceState）纯状态与不可变更新函数。
 *
 * 使用可擦除 TypeScript 语法，支持 Node v24 原生直接导入进行单元测试。
 */
import type { RuleNode } from './ruleTree.ts';

export type DockSide = 'left' | 'right' | 'top' | 'bottom';
export type DockZoneId = 'center' | DockSide;

export type DockSlotItem = {
  pid: number;
  hwnd: number;
  accountKey: string;
  label: string;
  isPrimary: boolean;
  alive: boolean;
};

/**
 * 侧边栏里的分配方式：
 *   even   = 平均分配——窗口增减后重新平分（新拖进来一个，其它窗口跟着让位）
 *   manual = 全手动——保持手动拖出来的比例，窗口增减只动被增减的那一格
 */
export type DockWeightMode = 'even' | 'manual';

/** 出现空缺时的处理策略：stretch = 拉伸填满；placeholder = 虚线留位 */
export type DockVacancyMode = 'stretch' | 'placeholder';

/** 积木组件类型 */
export type DockBlockKind = 'hero-1' | 'hero-2' | 'strip-row' | 'strip-col' | 'grid-compact';

/** 比例策略：normal = 保持正常游戏比例 [1.45, 2.05]；compact = 紧凑；free = 自适应拉伸 */
export type DockAspectPolicy = 'normal' | 'compact' | 'free';

export type DockSidebarPane = {
  side: DockSide;
  title: string;
  collapsed: boolean;
  sizePx: number;
  slots: DockSlotItem[];
  weights: number[];
  /** 缺省（旧排列里没记）按现有权重推断：全相等 = even */
  weightMode?: DockWeightMode;
  blockKind?: DockBlockKind;
  vacancyMode?: DockVacancyMode;
  capacity?: number;
  aspectPolicy?: DockAspectPolicy;
};

export type DockWorkspaceState = {
  dockId: string;
  name: string;
  autoSwap: boolean;
  centerSlots: DockSlotItem[];
  centerWeights: number[];
  centerCols: number;
  sidebars: Partial<Record<DockSide, DockSidebarPane>>;
  centerBlockKind?: DockBlockKind;
  centerVacancyMode?: DockVacancyMode;
  centerCapacity?: number;
  centerAspectPolicy?: DockAspectPolicy;
  /** 可选声明式规则树（存在时作为 LaunchGroups / LayoutEditor / DockContainerApp 统一渲染来源） */
  ruleTree?: RuleNode;
};

export const DEFAULT_SIDEBAR_SIZE: Record<DockSide, number> = {
  left: 260,
  right: 260,
  top: 180,
  bottom: 180,
};

export const SIDE_LABEL: Record<DockSide, string> = {
  left: '左侧边栏',
  right: '右侧边栏',
  top: '顶部栏',
  bottom: '底部栏',
};

const ALL_SIDES: readonly DockSide[] = ['left', 'right', 'top', 'bottom'];
const MIN_SIDEBAR_PX = 140;
const MAX_SIDEBAR_PX = 720;

/** 根据中心区槽位数量计算默认列数 */
function computeCenterCols(count: number): number {
  if (count <= 1) return 1;
  if (count <= 4) return 2;
  if (count <= 6) return 3;
  return 4;
}

/** 归一化权重数组：长度不匹配或含非正数时回退到均分权重 */
export function normalizeWeights(len: number, prev?: number[]): number[] {
  if (len <= 0) return [];
  if (prev && prev.length === len && prev.every((w) => Number.isFinite(w) && w > 0)) {
    const sum = prev.reduce((acc, w) => acc + w, 0);
    if (sum > 0) {
      return prev.map((w) => w / sum);
    }
  }
  const equal = 1 / len;
  return Array.from({ length: len }, () => equal);
}

function makeSidebarPane(
  side: DockSide,
  slots: DockSlotItem[],
  overrides?: Partial<DockSidebarPane>,
): DockSidebarPane {
  return {
    side,
    title: overrides?.title ?? SIDE_LABEL[side],
    collapsed: overrides?.collapsed ?? false,
    sizePx: overrides?.sizePx ?? DEFAULT_SIDEBAR_SIZE[side],
    slots,
    weights: normalizeWeights(slots.length, overrides?.weights),
    weightMode: overrides?.weightMode ?? 'even',
  };
}

/** 侧边栏的分配方式；没记过的按现有权重推断（全相等 = 平均分配） */
export function weightModeOf(pane: DockSidebarPane): DockWeightMode {
  if (pane.weightMode === 'manual' || pane.weightMode === 'even') {
    return pane.weightMode;
  }
  const equal = normalizeWeights(pane.slots.length);
  const isEven =
    pane.weights.length === equal.length &&
    equal.every((w, i) => Math.abs(w - pane.weights[i]) < 1e-6);
  return isEven ? 'even' : 'manual';
}

/** 按分配方式收拾权重：平均分配的一律均分；手动的保留现有比例（长度不对才均分） */
function applyWeightMode(pane: DockSidebarPane): DockSidebarPane {
  const mode = weightModeOf(pane);
  return {
    ...pane,
    weightMode: mode,
    weights: mode === 'even' ? normalizeWeights(pane.slots.length) : normalizeWeights(pane.slots.length, pane.weights),
  };
}

/** 切换侧边栏分配方式：切到平均分配立刻均分，切到手动保留当前比例 */
export function setSidebarWeightMode(
  state: DockWorkspaceState,
  side: DockSide,
  mode: DockWeightMode,
): DockWorkspaceState {
  const pane = state.sidebars[side];
  if (!pane) return state;
  const nextSidebars = cloneSidebars(state.sidebars);
  nextSidebars[side] = applyWeightMode({ ...pane, weightMode: mode });
  return { ...state, sidebars: nextSidebars };
}

/**
 * 拖两个相邻槽位之间的分隔条：只在这两格之间重新分配，两格之和与其它格都不动。
 * minW 是每格的最小份额（权重单位），前一格被钳在 [minW, 两格之和 − minW]——
 * 所以 minW 要按像素换算（每格至少 120px），不能写死成某个权重值：权重是归一化的，
 * 4 个窗口每格正好 0.25，写死 0.25 就成了一格死区。
 */
export function dragWeightPair(weights: number[], index: number, deltaW: number, minW: number): number[] {
  const nextW = [...weights];
  if (index < 0 || index >= nextW.length - 1) return nextW;
  const pairSum = nextW[index] + nextW[index + 1];
  const a = Math.max(minW, Math.min(pairSum - minW, nextW[index] + deltaW));
  nextW[index] = Number(a.toFixed(4));
  nextW[index + 1] = Number((pairSum - a).toFixed(4));
  return nextW;
}

function cloneSidebars(
  sidebars: Partial<Record<DockSide, DockSidebarPane>>,
): Partial<Record<DockSide, DockSidebarPane>> {
  const next: Partial<Record<DockSide, DockSidebarPane>> = {};
  for (const side of ALL_SIDES) {
    const pane = sidebars[side];
    if (pane) {
      next[side] = {
        ...pane,
        slots: [...pane.slots],
        weights: [...pane.weights],
      };
    }
  }
  return next;
}

/** 按既有与新增区域的槽位规模合并权重，保持原有各槽位相对比例 */
function mergeSlotListsWithWeights(
  baseSlots: DockSlotItem[],
  baseWeights: number[],
  addedSlots: DockSlotItem[],
  addedWeights?: number[],
): { slots: DockSlotItem[]; weights: number[] } {
  const slots = [...baseSlots, ...addedSlots];
  if (slots.length === 0) {
    return { slots: [], weights: [] };
  }
  if (baseSlots.length === 0) {
    return { slots, weights: normalizeWeights(slots.length, addedWeights) };
  }
  if (addedSlots.length === 0) {
    return { slots, weights: normalizeWeights(slots.length, baseWeights) };
  }
  const normBase = normalizeWeights(baseSlots.length, baseWeights).map(
    (w) => w * baseSlots.length,
  );
  const normAdded = normalizeWeights(addedSlots.length, addedWeights).map(
    (w) => w * addedSlots.length,
  );
  return {
    slots,
    weights: normalizeWeights(slots.length, [...normBase, ...normAdded]),
  };
}

function removeSlotAt(
  slots: DockSlotItem[],
  weights: number[],
  index: number,
): { slots: DockSlotItem[]; weights: number[] } {
  const nextSlots = slots.filter((_, i) => i !== index);
  const rawWeights = weights.length === slots.length ? weights.filter((_, i) => i !== index) : undefined;
  return {
    slots: nextSlots,
    weights: normalizeWeights(nextSlots.length, rawWeights),
  };
}

/** 根据模板 ID 与初始槽位构建 DockWorkspaceState */
export function buildInitialWorkspace(
  templateId: string,
  slots: DockSlotItem[],
  dockId: string,
  name: string,
  autoSwap: boolean,
): DockWorkspaceState {
  const cloned = slots.map((s) => ({ ...s }));
  const tpl = (templateId || '').trim().toLowerCase().replace(/-/g, '_');

  if (tpl === 'grid' || tpl === 'equal' || tpl === 'compact_grid' || tpl === 'strip_2row') {
    return {
      dockId,
      name,
      autoSwap,
      centerSlots: cloned,
      centerWeights: normalizeWeights(cloned.length),
      centerCols: computeCenterCols(cloned.length),
      sidebars: {},
    };
  }

  const markedPrimaries = cloned.filter((s) => s.isPrimary);
  const centerSlots =
    markedPrimaries.length > 0 ? markedPrimaries : cloned.length > 0 ? [cloned[0]] : [];
  const aux =
    markedPrimaries.length > 0 ? cloned.filter((s) => !s.isPrimary) : cloned.slice(1);

  const buckets: Partial<Record<DockSide, DockSlotItem[]>> = {};
  const pushTo = (side: DockSide, item: DockSlotItem) => {
    if (!buckets[side]) buckets[side] = [];
    buckets[side]!.push(item);
  };

  if (aux.length > 0) {
    if (tpl === 'main_right' || tpl === 'focus_right' || tpl === 'dock_right') {
      aux.forEach((s) => pushTo('right', s));
    } else if (tpl === 'main_left' || tpl === 'dock_left') {
      aux.forEach((s) => pushTo('left', s));
    } else if (tpl === 'main_bottom' || tpl === 'dual_top_bottom' || tpl === 'dock_bottom') {
      aux.forEach((s) => pushTo('bottom', s));
    } else if (tpl === 'top_strip' || tpl === 'dock_top') {
      aux.forEach((s) => pushTo('top', s));
    } else if (tpl === 'l_top_right') {
      aux.slice(0, 3).forEach((s) => pushTo('top', s));
      aux.slice(3).forEach((s) => pushTo('right', s));
    } else if (tpl === 'u_surround') {
      const order: DockSide[] = ['left', 'right', 'bottom'];
      aux.forEach((s, idx) => pushTo(order[idx % order.length], s));
    } else {
      // 未知或空模板在多槽位时默认将辅槽位放入右侧边栏，突出 IDEA 侧边栏体验
      aux.forEach((s) => pushTo('right', s));
    }
  }

  const sidebars: Partial<Record<DockSide, DockSidebarPane>> = {};
  for (const side of ALL_SIDES) {
    const list = buckets[side];
    if (list && list.length > 0) {
      sidebars[side] = makeSidebarPane(side, list);
    }
  }

  return {
    dockId,
    name,
    autoSwap,
    centerSlots,
    centerWeights: normalizeWeights(centerSlots.length),
    centerCols: computeCenterCols(centerSlots.length),
    sidebars,
  };
}

/** 添加指定方向侧边栏；若已存在且折叠则展开 */
export function addSidebar(state: DockWorkspaceState, side: DockSide): DockWorkspaceState {
  const existing = state.sidebars[side];
  if (existing && !existing.collapsed) {
    return state;
  }
  const nextSidebars = cloneSidebars(state.sidebars);
  nextSidebars[side] = existing
    ? { ...existing, collapsed: false }
    : makeSidebarPane(side, []);
  return {
    ...state,
    sidebars: nextSidebars,
  };
}

/** 移除指定侧边栏，并将其中的槽位安全移回中心区 */
export function removeSidebar(state: DockWorkspaceState, side: DockSide): DockWorkspaceState {
  const pane = state.sidebars[side];
  if (!pane) return state;

  const nextSidebars = cloneSidebars(state.sidebars);
  delete nextSidebars[side];

  const merged = mergeSlotListsWithWeights(
    state.centerSlots,
    state.centerWeights,
    pane.slots,
    pane.weights,
  );

  return {
    ...state,
    centerSlots: merged.slots,
    centerWeights: merged.weights,
    centerCols: computeCenterCols(merged.slots.length),
    sidebars: nextSidebars,
  };
}

/** 切换侧边栏折叠状态 */
export function toggleSidebarCollapse(
  state: DockWorkspaceState,
  side: DockSide,
): DockWorkspaceState {
  const pane = state.sidebars[side];
  if (!pane) return state;

  const nextSidebars = cloneSidebars(state.sidebars);
  nextSidebars[side] = {
    ...pane,
    slots: [...pane.slots],
    weights: [...pane.weights],
    collapsed: !pane.collapsed,
  };
  return {
    ...state,
    sidebars: nextSidebars,
  };
}

/** 调整侧边栏像素尺寸，限制在 [140, 720] */
export function resizeSidebar(
  state: DockWorkspaceState,
  side: DockSide,
  nextSizePx: number,
): DockWorkspaceState {
  const pane = state.sidebars[side];
  if (!pane || !Number.isFinite(nextSizePx)) return state;

  const clamped = Math.min(MAX_SIDEBAR_PX, Math.max(MIN_SIDEBAR_PX, nextSizePx));
  if (clamped === pane.sizePx) return state;

  const nextSidebars = cloneSidebars(state.sidebars);
  nextSidebars[side] = {
    ...pane,
    slots: [...pane.slots],
    weights: [...pane.weights],
    sizePx: clamped,
  };
  return {
    ...state,
    sidebars: nextSidebars,
  };
}

/** 将侧边栏整体移动到另一侧；若目标侧已存在则合并槽位与权重 */
export function moveSidebarToSide(
  state: DockWorkspaceState,
  fromSide: DockSide,
  toSide: DockSide,
): DockWorkspaceState {
  if (fromSide === toSide) return state;
  const fromPane = state.sidebars[fromSide];
  if (!fromPane) return state;

  const nextSidebars = cloneSidebars(state.sidebars);
  delete nextSidebars[fromSide];

  const existingTo = state.sidebars[toSide];
  if (existingTo) {
    const merged = mergeSlotListsWithWeights(
      existingTo.slots,
      existingTo.weights,
      fromPane.slots,
      fromPane.weights,
    );
    nextSidebars[toSide] = applyWeightMode(
      makeSidebarPane(toSide, merged.slots, {
        title: existingTo.title || SIDE_LABEL[toSide],
        collapsed: existingTo.collapsed && fromPane.collapsed,
        sizePx: existingTo.sizePx,
        weights: merged.weights,
        weightMode: weightModeOf(existingTo),
      }),
    );
  } else {
    const sameAxis =
      (fromSide === 'left' || fromSide === 'right') ===
      (toSide === 'left' || toSide === 'right');
    nextSidebars[toSide] = makeSidebarPane(toSide, [...fromPane.slots], {
      collapsed: fromPane.collapsed,
      sizePx: sameAxis ? fromPane.sizePx : DEFAULT_SIDEBAR_SIZE[toSide],
      weights: fromPane.weights,
      weightMode: weightModeOf(fromPane),
    });
  }

  return {
    ...state,
    sidebars: nextSidebars,
  };
}

/** 将指定 pid 的槽位移动到目标区域（center 或某侧边栏） */
export function moveSlotToZone(
  state: DockWorkspaceState,
  pid: number,
  targetZone: DockZoneId,
): DockWorkspaceState {
  let sourceZone: DockZoneId | null = null;
  let sourceIndex = -1;
  let targetSlot: DockSlotItem | null = null;

  const centerIdx = state.centerSlots.findIndex((s) => s.pid === pid);
  if (centerIdx !== -1) {
    sourceZone = 'center';
    sourceIndex = centerIdx;
    targetSlot = state.centerSlots[centerIdx];
  } else {
    for (const side of ALL_SIDES) {
      const pane = state.sidebars[side];
      if (!pane) continue;
      const idx = pane.slots.findIndex((s) => s.pid === pid);
      if (idx !== -1) {
        sourceZone = side;
        sourceIndex = idx;
        targetSlot = pane.slots[idx];
        break;
      }
    }
  }

  if (!sourceZone || !targetSlot) return state;

  if (sourceZone === targetZone) {
    if (targetZone !== 'center' && state.sidebars[targetZone]?.collapsed) {
      return addSidebar(state, targetZone);
    }
    return state;
  }

  let nextCenterSlots = [...state.centerSlots];
  let nextCenterWeights = [...state.centerWeights];
  const nextSidebars = cloneSidebars(state.sidebars);

  // 从源区域移除
  if (sourceZone === 'center') {
    const removed = removeSlotAt(nextCenterSlots, nextCenterWeights, sourceIndex);
    nextCenterSlots = removed.slots;
    nextCenterWeights = removed.weights;
  } else {
    const srcPane = nextSidebars[sourceZone]!;
    const removed = removeSlotAt(srcPane.slots, srcPane.weights, sourceIndex);
    nextSidebars[sourceZone] = applyWeightMode({
      ...srcPane,
      slots: removed.slots,
      weights: removed.weights,
    });
  }

  // 加入目标区域
  if (targetZone === 'center') {
    const merged = mergeSlotListsWithWeights(nextCenterSlots, nextCenterWeights, [targetSlot]);
    nextCenterSlots = merged.slots;
    nextCenterWeights = merged.weights;
  } else {
    const destPane = nextSidebars[targetZone] ?? makeSidebarPane(targetZone, []);
    const merged = mergeSlotListsWithWeights(destPane.slots, destPane.weights, [targetSlot]);
    nextSidebars[targetZone] = applyWeightMode({
      ...destPane,
      collapsed: false,
      slots: merged.slots,
      weights: merged.weights,
    });
  }

  return {
    ...state,
    centerSlots: nextCenterSlots,
    centerWeights: nextCenterWeights,
    centerCols: computeCenterCols(nextCenterSlots.length),
    sidebars: nextSidebars,
  };
}

/** 将指定 pid 的槽位与主位 centerSlots[0] 原位互换并更新 isPrimary 标记 */
export function swapSlotWithPrimary(state: DockWorkspaceState, pid: number): DockWorkspaceState {
  if (state.centerSlots.length === 0) return state;
  const primary = state.centerSlots[0];

  if (primary.pid === pid) {
    if (primary.isPrimary) return state;
    const nextCenterSlots = state.centerSlots.map((s, idx) =>
      idx === 0 ? { ...s, isPrimary: true } : s,
    );
    return {
      ...state,
      centerSlots: nextCenterSlots,
    };
  }

  const centerIdx = state.centerSlots.findIndex((s) => s.pid === pid);
  if (centerIdx > 0) {
    const target = state.centerSlots[centerIdx];
    const nextCenterSlots = [...state.centerSlots];
    nextCenterSlots[0] = { ...target, isPrimary: true };
    nextCenterSlots[centerIdx] = { ...primary, isPrimary: false };
    return {
      ...state,
      centerSlots: nextCenterSlots,
    };
  }

  for (const side of ALL_SIDES) {
    const pane = state.sidebars[side];
    if (!pane) continue;
    const idx = pane.slots.findIndex((s) => s.pid === pid);
    if (idx !== -1) {
      const target = pane.slots[idx];
      const nextCenterSlots = [...state.centerSlots];
      nextCenterSlots[0] = { ...target, isPrimary: true };

      const nextSidebars = cloneSidebars(state.sidebars);
      const nextPane = nextSidebars[side]!;
      nextPane.slots[idx] = { ...primary, isPrimary: false };

      return {
        ...state,
        centerSlots: nextCenterSlots,
        sidebars: nextSidebars,
      };
    }
  }

  return state;
}

/**
 * 已保存的排列里记的是上次那批进程的 pid，而 pid 每次启动都会变。按账号键把槽位换成
 * 这次的（所在区域、顺序、权重、折叠、栏厚都原样保留），再交给 reconcileRemoteSlots
 * 对账——直接对账的话一个 pid 都对不上，会被全部当成新窗口扔进主区。
 * 账号键对不上的槽位原样保留，由对账按「已退出」移除。
 */
export function remapSavedLayoutSlots(
  state: DockWorkspaceState,
  remoteSlots: DockSlotItem[],
): DockWorkspaceState {
  const byKey = new Map<string, DockSlotItem>();
  for (const slot of remoteSlots) {
    if (slot.accountKey) {
      byKey.set(slot.accountKey, slot);
    }
  }
  const remap = (slots: DockSlotItem[]): DockSlotItem[] =>
    slots.map((slot) => {
      const latest = byKey.get(slot.accountKey);
      if (!latest) return slot;
      return {
        ...slot,
        pid: latest.pid,
        hwnd: latest.hwnd,
        label: latest.label,
        isPrimary: latest.isPrimary,
        alive: latest.alive,
      };
    });

  const nextSidebars = cloneSidebars(state.sidebars);
  for (const side of ALL_SIDES) {
    const pane = nextSidebars[side];
    if (pane) {
      nextSidebars[side] = { ...pane, slots: remap(pane.slots) };
    }
  }
  return { ...state, centerSlots: remap(state.centerSlots), sidebars: nextSidebars };
}

/** 与远端最新槽位列表对账：更新已有槽位、移除已退出槽位、追加新槽位到 centerSlots，同时保留用户侧边栏位置/折叠/尺寸 */
export function reconcileRemoteSlots(
  state: DockWorkspaceState,
  incomingSlots: DockSlotItem[],
): DockWorkspaceState {
  const incomingByPid = new Map<number, DockSlotItem>();
  for (const slot of incomingSlots) {
    incomingByPid.set(slot.pid, slot);
  }

  const seenPids = new Set<number>();

  const filterAndUpdate = (
    slots: DockSlotItem[],
    weights: number[],
  ): { slots: DockSlotItem[]; weights: number[] } => {
    const keptSlots: DockSlotItem[] = [];
    const keptWeights: number[] = [];
    const hasValidWeights = weights.length === slots.length;
    slots.forEach((slot, idx) => {
      const latest = incomingByPid.get(slot.pid);
      if (!latest) return;
      seenPids.add(slot.pid);
      keptSlots.push({
        ...slot,
        hwnd: latest.hwnd,
        accountKey: latest.accountKey,
        label: latest.label,
        isPrimary: latest.isPrimary,
        alive: latest.alive,
      });
      if (hasValidWeights) {
        keptWeights.push(weights[idx]);
      }
    });
    return {
      slots: keptSlots,
      weights: normalizeWeights(keptSlots.length, hasValidWeights ? keptWeights : undefined),
    };
  };

  const updatedCenter = filterAndUpdate(state.centerSlots, state.centerWeights);
  const nextSidebars: Partial<Record<DockSide, DockSidebarPane>> = {};
  for (const side of ALL_SIDES) {
    const pane = state.sidebars[side];
    if (!pane) continue;
    const updatedPane = filterAndUpdate(pane.slots, pane.weights);
    nextSidebars[side] = applyWeightMode({
      ...pane,
      slots: updatedPane.slots,
      weights: updatedPane.weights,
    });
  }

  const newSlots = incomingSlots
    .filter((s) => !seenPids.has(s.pid))
    .map((s) => ({ ...s }));

  const mergedCenter = mergeSlotListsWithWeights(
    updatedCenter.slots,
    updatedCenter.weights,
    newSlots,
  );

  return {
    ...state,
    centerSlots: mergedCenter.slots,
    centerWeights: mergedCenter.weights,
    centerCols: computeCenterCols(mergedCenter.slots.length),
    sidebars: nextSidebars,
  };
}

/** 设置指定区域（center 或四向侧边栏）的空缺策略（拉伸填满 / 虚线留位）与留位格数 */
export function setZoneVacancyMode(
  state: DockWorkspaceState,
  zone: DockZoneId,
  mode: DockVacancyMode,
  capacity?: number,
): DockWorkspaceState {
  if (zone === 'center') {
    const cap =
      mode === 'placeholder'
        ? Math.max(1, capacity ?? state.centerCapacity ?? Math.max(1, state.centerSlots.length))
        : undefined;
    return {
      ...state,
      centerVacancyMode: mode,
      centerCapacity: cap,
    };
  }
  const pane = state.sidebars[zone];
  if (!pane) return state;
  const nextSidebars = cloneSidebars(state.sidebars);
  const cap =
    mode === 'placeholder'
      ? Math.max(1, capacity ?? pane.capacity ?? Math.max(1, pane.slots.length))
      : undefined;
  nextSidebars[zone] = {
    ...pane,
    vacancyMode: mode,
    capacity: cap,
  };
  return { ...state, sidebars: nextSidebars };
}

/** 设置指定区域的积木块类型与比例策略 */
export function setZoneBlockKind(
  state: DockWorkspaceState,
  zone: DockZoneId,
  kind: DockBlockKind,
  aspectPolicy?: DockAspectPolicy,
): DockWorkspaceState {
  if (zone === 'center') {
    return {
      ...state,
      centerBlockKind: kind,
      ...(aspectPolicy ? { centerAspectPolicy: aspectPolicy } : {}),
    };
  }
  const pane = state.sidebars[zone];
  if (!pane) return state;
  const nextSidebars = cloneSidebars(state.sidebars);
  nextSidebars[zone] = {
    ...pane,
    blockKind: kind,
    ...(aspectPolicy ? { aspectPolicy } : {}),
  };
  return { ...state, sidebars: nextSidebars };
}

/** 原地互换工作区内任意两个 pid 的槽位（跨区或同区，不强制修改主位标记） */
export function swapSlotsInWorkspace(
  state: DockWorkspaceState,
  pidA: number,
  pidB: number,
): DockWorkspaceState {
  if (!pidA || !pidB || pidA === pidB) return state;
  type Loc = { zone: DockZoneId; idx: number; item: DockSlotItem };
  const findLoc = (pid: number): Loc | null => {
    const ci = state.centerSlots.findIndex((s) => s.pid === pid);
    if (ci >= 0) return { zone: 'center', idx: ci, item: state.centerSlots[ci] };
    for (const side of ALL_SIDES) {
      const pane = state.sidebars[side];
      if (!pane) continue;
      const si = pane.slots.findIndex((s) => s.pid === pid);
      if (si >= 0) return { zone: side, idx: si, item: pane.slots[si] };
    }
    return null;
  };
  const a = findLoc(pidA);
  const b = findLoc(pidB);
  if (!a || !b) return state;

  const nextCenter = [...state.centerSlots];
  const nextSidebars = cloneSidebars(state.sidebars);
  const write = (loc: Loc, item: DockSlotItem) => {
    if (loc.zone === 'center') {
      nextCenter[loc.idx] = item;
    } else {
      nextSidebars[loc.zone]!.slots[loc.idx] = item;
    }
  };
  write(a, { ...b.item, isPrimary: a.item.isPrimary });
  write(b, { ...a.item, isPrimary: b.item.isPrimary });
  return { ...state, centerSlots: nextCenter, sidebars: nextSidebars };
}

/** 在同一个区域内调整槽位排列顺序 */
export function reorderZoneSlot(
  state: DockWorkspaceState,
  zone: DockZoneId,
  fromIdx: number,
  toIdx: number,
): DockWorkspaceState {
  const moveArr = <T,>(arr: T[]): T[] => {
    const next = [...arr];
    const [picked] = next.splice(fromIdx, 1);
    next.splice(toIdx, 0, picked);
    return next;
  };
  if (zone === 'center') {
    if (
      fromIdx < 0 ||
      toIdx < 0 ||
      fromIdx >= state.centerSlots.length ||
      toIdx >= state.centerSlots.length ||
      fromIdx === toIdx
    ) {
      return state;
    }
    return {
      ...state,
      centerSlots: moveArr(state.centerSlots),
      centerWeights:
        state.centerWeights.length === state.centerSlots.length
          ? moveArr(state.centerWeights)
          : state.centerWeights,
    };
  }
  const pane = state.sidebars[zone];
  if (
    !pane ||
    fromIdx < 0 ||
    toIdx < 0 ||
    fromIdx >= pane.slots.length ||
    toIdx >= pane.slots.length ||
    fromIdx === toIdx
  ) {
    return state;
  }
  const nextSidebars = cloneSidebars(state.sidebars);
  nextSidebars[zone] = {
    ...pane,
    slots: moveArr(pane.slots),
    weights:
      pane.weights.length === pane.slots.length ? moveArr(pane.weights) : pane.weights,
  };
  return { ...state, sidebars: nextSidebars };
}
