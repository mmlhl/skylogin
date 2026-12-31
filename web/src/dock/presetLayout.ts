/**
 * 预设布局引擎：按窗口数量自动排列（规格 W1，纯函数、不依赖浏览器 API）。
 *
 * 同一套公式由 Go 侧（internal/win）按规格再实现一遍，两端用黄金样本
 * internal/win/testdata/preset_golden.json（由 web/tests/preset-golden.mjs 生成）逐位对账，
 * 因此本文件的公式不要"优化"，改动必须同步规格与两端实现。
 *
 * 使用可擦除 TypeScript 语法（无 enum / 参数属性 / namespace），
 * 支持 Node v24 原生直接导入进行单元测试。
 */
import type {
  DockSidebarPane,
  DockSide,
  DockSlotItem,
  DockWorkspaceState,
} from './dockState.ts';

/** 预设 id；custom 表示沿用记住的排列，不是本引擎可求解的预设 */
export type PresetId = 'auto' | 'top' | 'right' | 'dual' | 'grid' | 'custom';
export type BuiltinPreset = Exclude<PresetId, 'custom'>;

/** 槽位外框矩形，坐标相对可排区域左上角 */
export interface Rect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** 槽位 / 侧边栏 / 分隔条等"非画面"厚度的集合（下文记 c = chrome） */
export interface Chrome {
  /** 每个槽位顶部不显示游戏画面的高度（标题条） */
  bar: number;
  /** 每个槽位左右边框合计（不显示画面） */
  slotBX: number;
  /** 每个槽位上下边框合计（不含标题条） */
  slotBY: number;
  /** 同一侧边栏 / 同一网格里相邻槽位的间隔 */
  slotGap: number;
  /** 侧边栏内边距（四周） */
  stripPad: number;
  /** 侧边栏自身标题行高度 */
  stripHead: number;
  /** 侧边栏与主区之间分隔条的厚度 */
  split: number;
  /** 主区内边距 */
  centerPad: number;
}

/** 容器页内嵌工作区的 chrome（标题条 24、细边框、侧边栏带标题行） */
export const DOCK_CHROME: Chrome = {
  bar: 24,
  slotBX: 2,
  slotBY: 2,
  slotGap: 5,
  stripPad: 4,
  stripHead: 26,
  split: 5,
  centerPad: 5,
};

/** 独立小窗工作区的 chrome（系统标题条、粗边框、无侧边栏装饰） */
export const FREE_CHROME: Chrome = {
  bar: 34,
  slotBX: 12,
  slotBY: 6,
  slotGap: 6,
  stripPad: 0,
  stripHead: 0,
  split: 6,
  centerPad: 0,
};

/** 小窗目标宽高比 */
export const DEFAULT_TARGET = 16 / 9;
/** 主位在宽、高两个方向上至少保留的比例（单条栏的厚度上限 = (1-MAIN_KEEP)×边长） */
export const MAIN_KEEP = 0.58;

/** 预设选择器的文案 */
export const PRESET_META: Record<PresetId, { label: string; tagline: string }> = {
  auto: { label: '智能排列', tagline: '主位 + 顶栏 + 右栏，按窗口数量自动分配' },
  top: { label: '主位+顶部一排', tagline: '其余窗口横排在顶部栏' },
  right: { label: '主位+右侧一列', tagline: '其余窗口竖排在右侧栏' },
  dual: { label: '双主位', tagline: '两个主位并排，其余按数量自动分配' },
  grid: { label: '等分网格', tagline: '全部等大铺满，行列按数量和宽高比自动定' },
  custom: { label: '自定义', tagline: '沿用记住的排列 / 自定义模板' },
};

/** planAuto 的输出：k 顶栏窗口数，m 右栏窗口数，top/right 是两条栏的厚度（外框） */
export interface LPlan {
  k: number;
  m: number;
  top: number;
  right: number;
}

/** 一个槽位的落位 */
export interface PresetItem {
  key: string;
  zone: 'center' | 'top' | 'right';
  rect: Rect;
}

/** solvePreset 的输出：items 顺序与 keys 一致，top/right 供页面设 sizePx */
export interface PresetResult {
  preset: BuiltinPreset;
  items: PresetItem[];
  top: number;
  right: number;
  centerCols: number;
}

/* ─────────────── 内部几何工具（公式与规格逐字一致，供 TS / Go 两端对账） ─────────────── */

/** 折叠侧边栏在预览里画一条 28px 的轨 */
const COLLAPSED_TRACK = 28;
/** planAuto 可行性判定：画面最小宽 / 最小高 */
const MIN_VIEW_W = 120;
const MIN_VIEW_H = 68;

/**
 * 侧边栏标题，与 dockState 的 SIDE_LABEL.top / SIDE_LABEL.right 一致。
 * 不直接 value import：tsconfig 未开 allowImportingTsExtensions，
 * 带 .ts 扩展名的 value import 会挂 vue-tsc（type import 不受影响）。
 */
const TOP_SIDEBAR_TITLE = '顶部栏';
const RIGHT_SIDEBAR_TITLE = '右侧边栏';

/** 权重归一化：长度匹配且全为正数时按比例归一，否则回退均分（与 dockState.normalizeWeights 同规则） */
function normWeights(len: number, prev?: readonly number[]): number[] {
  if (len <= 0) return [];
  if (prev && prev.length === len && prev.every((wgt) => Number.isFinite(wgt) && wgt > 0)) {
    const sum = prev.reduce((acc, wgt) => acc + wgt, 0);
    if (sum > 0) return prev.map((wgt) => wgt / sum);
  }
  const equal = 1 / len;
  return Array.from({ length: len }, () => equal);
}

/** 画面（真正显示游戏的区域）：外框扣掉标题条与边框 */
function viewportOf(r: Rect, c: Chrome): { vw: number; vh: number } {
  return { vw: r.w - c.slotBX, vh: r.h - c.bar - c.slotBY };
}

/** 中部行顶边：顶栏存在时夹一条分隔条 */
function midTopY(top: number, c: Chrome): number {
  return top > 0 ? top + c.split : 0;
}

/** 顶栏「刚好 16:9」的厚度 */
function exactTopThickness(k: number, w: number, c: Chrome, target: number): number {
  return (
    c.stripHead + 2 * c.stripPad + c.bar + c.slotBY +
    ((w - 2 * c.stripPad - (k - 1) * c.slotGap) / k - c.slotBX) / target
  );
}

/** 右栏「刚好 16:9」的厚度（依赖 Hmid，即依赖 top，所以先算 top 再算 right） */
function exactRightThickness(m: number, hmid: number, c: Chrome, target: number): number {
  return (
    2 * c.stripPad + c.slotBX +
    target * ((hmid - c.stripHead - 2 * c.stripPad - (m - 1) * c.slotGap) / m - c.bar - c.slotBY)
  );
}

/** 主区槽位外框：区域 (x0,y0)-(x1,y1) 向内缩 c.centerPad，cols × rows 行优先均分 */
function centerRects(
  x0: number,
  y0: number,
  x1: number,
  y1: number,
  n: number,
  cols: number,
  c: Chrome,
): Rect[] {
  const sx0 = x0 + c.centerPad;
  const sy0 = y0 + c.centerPad;
  const sx1 = x1 - c.centerPad;
  const sy1 = y1 - c.centerPad;
  const rows = Math.ceil(n / cols);
  const cw = (sx1 - sx0 - (cols - 1) * c.slotGap) / cols;
  const ch = (sy1 - sy0 - (rows - 1) * c.slotGap) / rows;
  const rects: Rect[] = [];
  for (let i = 0; i < n; i++) {
    rects.push({
      x: sx0 + (i % cols) * (cw + c.slotGap),
      y: sy0 + Math.floor(i / cols) * (ch + c.slotGap),
      w: cw,
      h: ch,
    });
  }
  return rects;
}

/** 顶栏槽位外框（k ≥ 1，厚度 top） */
function topStripRects(w: number, k: number, top: number, c: Chrome): Rect[] {
  const tw = (w - 2 * c.stripPad - (k - 1) * c.slotGap) / k;
  const th = top - c.stripHead - 2 * c.stripPad;
  const y = c.stripHead + c.stripPad;
  const rects: Rect[] = [];
  for (let i = 0; i < k; i++) {
    rects.push({ x: c.stripPad + i * (tw + c.slotGap), y, w: tw, h: th });
  }
  return rects;
}

/** 右栏槽位外框（m ≥ 1，厚度 right）；midY = 中部行顶边，槽位区高 = Hmid − stripHead − 2·stripPad */
function rightStripRects(
  w: number,
  h: number,
  midY: number,
  m: number,
  right: number,
  c: Chrome,
): Rect[] {
  const hmid = h - midY;
  const rw = right - 2 * c.stripPad;
  const rh = (hmid - c.stripHead - 2 * c.stripPad - (m - 1) * c.slotGap) / m;
  const x = w - right + c.stripPad;
  const y0 = midY + c.stripHead + c.stripPad;
  const rects: Rect[] = [];
  for (let j = 0; j < m; j++) {
    rects.push({ x, y: y0 + j * (rh + c.slotGap), w: rw, h: rh });
  }
  return rects;
}

/* ─────────────── planAuto ─────────────── */

/**
 * 择优用的「严格更大」：带相对容差，近平手按平手处理（取 k 小的）。
 * Go 侧按同一规格实现，math.Log / Math.log 的末位差异不能让平手翻边。
 */
function strictlyBetter(score: number, best: number): boolean {
  if (best === Number.NEGATIVE_INFINITY) return score !== Number.NEGATIVE_INFINITY;
  return score - best > 1e-9 * Math.max(1, Math.abs(best));
}

/**
 * 按窗口数量自动分配「主位 + 顶栏 k 个 + 右栏 m 个」。
 * 遍历 k = 0…n-1（m = n-1-k），先算 top 再算 right，按 cost / feasible / score 择优；
 * 平手取 k 小的（遍历顺序 + 严格更大才替换）。
 */
export function planAuto(
  n: number,
  w: number,
  h: number,
  chrome: Chrome,
  target: number = DEFAULT_TARGET,
  centerCols: 1 | 2 = 1,
): LPlan {
  const a = n - 1;
  if (n <= 1) return { k: 0, m: 0, top: 0, right: 0 };
  const c = chrome;

  let bestFeasible: LPlan | null = null;
  let bestFeasibleScore = Number.NEGATIVE_INFINITY;
  let bestAny: LPlan | null = null;
  let bestAnyScore = Number.NEGATIVE_INFINITY;

  for (let k = 0; k <= a; k++) {
    const m = a - k;
    // 先算 top，再算 right（right 依赖 Hmid，Hmid 依赖 top）
    const top = k > 0 ? Math.min((1 - MAIN_KEEP) * h, exactTopThickness(k, w, c, target)) : 0;
    const hmid = h - top - (k > 0 ? c.split : 0);
    const right =
      m > 0 ? Math.max(0, Math.min((1 - MAIN_KEEP) * w, exactRightThickness(m, hmid, c, target))) : 0;

    // 所有槽位外框 → 画面
    const midY = midTopY(top, c);
    const centerRs = centerRects(0, midY, w - right - (m > 0 ? c.split : 0), h, centerCols, centerCols, c);
    const topRs = k > 0 ? topStripRects(w, k, top, c) : [];
    const rightRs = m > 0 ? rightStripRects(w, h, midY, m, right, c) : [];
    const mains = centerRs.map((r) => viewportOf(r, c));
    const smalls = [...topRs, ...rightRs].map((r) => viewportOf(r, c));

    // cost = Σ(小窗) ln(aspect/target)² × (aspect < 1 ? 4 : 1) + ln(主位 aspect/target)² × (主位比目标窄 ? 3 : 1)
    let cost = 0;
    let maxSmallArea = 0;
    let minSmallArea = Number.POSITIVE_INFINITY;
    let allBig = true;
    for (const v of smalls) {
      const area = v.vw * v.vh;
      if (area < minSmallArea) minSmallArea = area;
      if (area > maxSmallArea) maxSmallArea = area;
      if (v.vw < MIN_VIEW_W || v.vh < MIN_VIEW_H) allBig = false;
      const aspect = v.vw / v.vh;
      const d = Math.log(aspect / target);
      cost += d * d * (aspect < 1 ? 4 : 1);
    }
    const main = mains[0];
    for (const v of mains) {
      if (v.vw < MIN_VIEW_W || v.vh < MIN_VIEW_H) allBig = false;
    }
    const mainArea = main.vw * main.vh;
    const mainAspect = main.vw / main.vh;
    const dm = Math.log(mainAspect / target);
    // 主位也要宽屏：比目标更窄（偏方 / 偏竖）的小窗化主位，罚分是不窄时的 3 倍
    cost += dm * dm * (mainAspect < target ? 3 : 1);

    const feasible = mainArea > 0 && mainArea >= 2 * maxSmallArea && allBig;
    const rawScore = Math.sqrt(minSmallArea * mainArea) * Math.exp(-cost);
    const score = Number.isFinite(rawScore) ? rawScore : Number.NEGATIVE_INFINITY;

    const plan: LPlan = { k, m, top, right };
    if (strictlyBetter(score, bestAnyScore)) {
      bestAny = plan;
      bestAnyScore = score;
    }
    if (feasible && strictlyBetter(score, bestFeasibleScore)) {
      bestFeasible = plan;
      bestFeasibleScore = score;
    }
  }

  return bestFeasible ?? bestAny!;
}

/* ─────────────── solvePreset / presetRects ─────────────── */

/** grid 的列数：在 1…n 里取「一个格子画面宽高比」最接近 target 的；平手优先整除，再取列数小的 */
function pickGridCols(n: number, w: number, h: number, c: Chrome, target: number): number {
  let bestCols = 1;
  let bestDev = Number.POSITIVE_INFINITY;
  let bestDiv = false;
  for (let cols = 1; cols <= n; cols++) {
    const rows = Math.ceil(n / cols);
    const cw = (w - 2 * c.centerPad - (cols - 1) * c.slotGap) / cols - c.slotBX;
    const ch = (h - 2 * c.centerPad - (rows - 1) * c.slotGap) / rows - c.bar - c.slotBY;
    const dev = Math.abs(Math.log(cw / ch / target));
    const div = n % cols === 0;
    const strictlyCloser = bestDev === Number.POSITIVE_INFINITY || bestDev - dev > 1e-9 * Math.max(1, bestDev);
    if (strictlyCloser || (!strictlyCloser && !(dev - bestDev > 1e-9 * Math.max(1, dev)) && div && !bestDiv)) {
      bestCols = cols;
      bestDev = dev;
      bestDiv = div;
    }
  }
  return bestCols;
}

/**
 * 按预设求解每个启动槽位的落位。
 * keys 是启动槽位顺序；primaryKeys 是主位偏好列表（主位 = 第一个命中 primaryKeys 的，没有则 keys[0]）。
 * 返回的 items 顺序与 keys 一致；top / right 是两条栏的厚度（供页面设 sizePx，无栏为 0）。
 */
export function solvePreset(
  preset: BuiltinPreset,
  keys: readonly string[],
  w: number,
  h: number,
  chrome: Chrome,
  primaryKeys: readonly string[] = [],
  target: number = DEFAULT_TARGET,
): PresetResult {
  const keyList = [...keys];
  const n = keyList.length;
  const c = chrome;
  if (n === 0) return { preset, items: [], top: 0, right: 0, centerCols: 1 };

  const keySet = new Set(keyList);
  const main = primaryKeys.find((k) => keySet.has(k)) ?? keyList[0];

  let centerList: string[];
  let topList: string[];
  let rightList: string[];
  let cols: number;
  let topT: number;
  let rightT: number;

  if (preset === 'grid') {
    // 全部进主区，top = right = 0
    centerList = keyList;
    topList = [];
    rightList = [];
    topT = 0;
    rightT = 0;
    cols = pickGridCols(n, w, h, c, target);
  } else if (preset === 'dual') {
    // 两个主位并排；辅窗按 planAuto(centerCols=2) 分给顶栏 / 右栏
    const second =
      primaryKeys.find((k) => k !== main && keySet.has(k)) ??
      keyList.find((k) => k !== main);
    centerList = second === undefined ? [main] : [main, second];
    const aux = keyList.filter((k) => k !== main && k !== second);
    // 辅窗只有 n-2 个：按「1 个占位主位 + 辅窗」的数量去算 k / m，主区再左右均分成两个主位
    const plan = planAuto(Math.max(1, n - 1), w, h, c, target, 2);
    topList = aux.slice(0, plan.k);
    rightList = aux.slice(plan.k);
    cols = centerList.length >= 2 ? 2 : 1;
    topT = topList.length > 0 ? plan.top : 0;
    rightT = rightList.length > 0 ? plan.right : 0;
  } else if (preset === 'top') {
    // 主位 + 顶部一排（k = n-1，m = 0）
    const k = n - 1;
    centerList = [main];
    topList = keyList.filter((k2) => k2 !== main);
    rightList = [];
    topT = k > 0 ? Math.min((1 - MAIN_KEEP) * h, exactTopThickness(k, w, c, target)) : 0;
    rightT = 0;
    cols = 1;
  } else if (preset === 'right') {
    // 主位 + 右侧一列（k = 0，m = n-1；无顶栏时 Hmid = h）
    const m = n - 1;
    centerList = [main];
    topList = [];
    rightList = keyList.filter((k2) => k2 !== main);
    topT = 0;
    rightT =
      m > 0 ? Math.max(0, Math.min((1 - MAIN_KEEP) * w, exactRightThickness(m, h, c, target))) : 0;
    cols = 1;
  } else {
    // auto：planAuto(centerCols=1)，其余前 k 个进顶栏、剩下的进右栏
    const plan = planAuto(n, w, h, c, target, 1);
    centerList = [main];
    const others = keyList.filter((k2) => k2 !== main);
    topList = others.slice(0, plan.k);
    rightList = others.slice(plan.k);
    topT = plan.top;
    rightT = plan.right;
    cols = 1;
  }

  // 几何：按实际分到各区的窗口数切矩形
  const k = topList.length;
  const m = rightList.length;
  const midY = midTopY(topT, c);
  const centerRs = centerRects(0, midY, w - rightT - (m > 0 ? c.split : 0), h, centerList.length, cols, c);
  const topRs = k > 0 ? topStripRects(w, k, topT, c) : [];
  const rightRs = m > 0 ? rightStripRects(w, h, midY, m, rightT, c) : [];

  const place = new Map<string, { zone: PresetItem['zone']; rect: Rect }>();
  centerList.forEach((key, i) => place.set(key, { zone: 'center', rect: centerRs[i] }));
  topList.forEach((key, i) => place.set(key, { zone: 'top', rect: topRs[i] }));
  rightList.forEach((key, i) => place.set(key, { zone: 'right', rect: rightRs[i] }));

  const items: PresetItem[] = keyList.map((key) => {
    const p = place.get(key)!;
    return { key, zone: p.zone, rect: { ...p.rect } };
  });
  return { preset, items, top: topT, right: rightT, centerCols: cols };
}

/** 只取落位列表 */
export function presetRects(
  preset: BuiltinPreset,
  keys: readonly string[],
  w: number,
  h: number,
  chrome: Chrome,
  primaryKeys: readonly string[] = [],
  target: number = DEFAULT_TARGET,
): PresetItem[] {
  return solvePreset(preset, keys, w, h, chrome, primaryKeys, target).items;
}

/* ─────────────── buildPresetWorkspace ─────────────── */

/**
 * 用预设直接建出容器页的工作区（w/h = 可排区域，配 DOCK_CHROME）。
 * 槽位对象原样带入（pid / hwnd / label / isPrimary / alive 都不改）；
 * 侧边栏直接构造，不走会裁剪 sizePx 的私有函数。
 */
export function buildPresetWorkspace(
  preset: BuiltinPreset,
  slots: DockSlotItem[],
  dockId: string,
  name: string,
  autoSwap: boolean,
  w: number,
  h: number,
): DockWorkspaceState {
  const keys = slots.map((s) => s.accountKey);
  const primaryKeys = slots.filter((s) => s.isPrimary).map((s) => s.accountKey);
  const result = solvePreset(preset, keys, w, h, DOCK_CHROME, primaryKeys);

  const byKey = new Map(slots.map((s) => [s.accountKey, s] as const));
  const pick = (zone: PresetItem['zone']): DockSlotItem[] =>
    result.items
      .filter((it) => it.zone === zone)
      .map((it) => byKey.get(it.key))
      .filter((s): s is DockSlotItem => s !== undefined);

  const centerSlots = pick('center');
  // 主位排第一：容器页把 centerSlots[0] 当主位，dual 时 ★ 账号未必是第一个键
  const mainIdx = centerSlots.findIndex((s) => s.isPrimary);
  if (mainIdx > 0) centerSlots.unshift(...centerSlots.splice(mainIdx, 1));
  const topSlots = pick('top');
  const rightSlots = pick('right');

  const sidebars: Partial<Record<DockSide, DockSidebarPane>> = {};
  if (topSlots.length > 0) {
    sidebars.top = {
      side: 'top',
      title: TOP_SIDEBAR_TITLE,
      collapsed: false,
      sizePx: result.top,
      slots: topSlots,
      weights: normWeights(topSlots.length),
    };
  }
  if (rightSlots.length > 0) {
    sidebars.right = {
      side: 'right',
      title: RIGHT_SIDEBAR_TITLE,
      collapsed: false,
      sizePx: result.right,
      slots: rightSlots,
      weights: normWeights(rightSlots.length),
    };
  }

  return {
    dockId,
    name,
    autoSwap,
    centerSlots,
    centerWeights: normWeights(centerSlots.length),
    centerCols: result.centerCols,
    sidebars,
  };
}

/* ─────────────── workspaceRects ─────────────── */

/** 侧边栏内切槽位区：沿栏长按 weights 归一化 + slotGap 间隔切分（横向，顶 / 底栏用） */
function fillStripH(
  out: Record<string, Rect>,
  pane: DockSidebarPane,
  ax0: number,
  ax1: number,
  ay0: number,
  ay1: number,
  c: Chrome,
): void {
  const n = pane.slots.length;
  if (n <= 0) return;
  const weights = normWeights(n, pane.weights);
  const avail = ax1 - ax0 - (n - 1) * c.slotGap;
  const th = ay1 - ay0;
  let x = ax0;
  for (let i = 0; i < n; i++) {
    const tw = avail * weights[i];
    out[pane.slots[i].accountKey] = { x, y: ay0, w: tw, h: th };
    x += tw + c.slotGap;
  }
}

/** 侧边栏内切槽位区：竖向切分（左 / 右栏用） */
function fillStripV(
  out: Record<string, Rect>,
  pane: DockSidebarPane,
  ax0: number,
  ax1: number,
  ay0: number,
  ay1: number,
  c: Chrome,
): void {
  const n = pane.slots.length;
  if (n <= 0) return;
  const weights = normWeights(n, pane.weights);
  const avail = ay1 - ay0 - (n - 1) * c.slotGap;
  const tw = ax1 - ax0;
  let y = ay0;
  for (let i = 0; i < n; i++) {
    const th = avail * weights[i];
    out[pane.slots[i].accountKey] = { x: ax0, y, w: tw, h: th };
    y += th + c.slotGap;
  }
}

/** ws.centerCols 缺失时按槽数推导（与 dockState 的 computeCenterCols 同规则） */
function fallbackCenterCols(n: number): number {
  if (n <= 1) return 1;
  if (n <= 4) return 2;
  if (n <= 6) return 3;
  return 4;
}

/**
 * 任意工作区（含左 / 底侧边栏、折叠、自定义权重）→ 每个槽位的外框矩形，按 accountKey 索引。
 * 嵌套顺序与页面一致：外层竖向 [顶栏?][中部行][底栏?]，中部行横向 [左栏?][主区][右栏?]，
 * 相邻区域之间夹 c.split 厚的分隔条；折叠的侧边栏按 28px 轨参与占位但不画槽位。
 */
export function workspaceRects(
  ws: DockWorkspaceState,
  w: number,
  h: number,
  chrome: Chrome,
): Record<string, Rect> {
  const c = chrome;
  const out: Record<string, Rect> = {};
  const top = ws.sidebars.top;
  const bottom = ws.sidebars.bottom;
  const left = ws.sidebars.left;
  const right = ws.sidebars.right;

  const topSize = top ? (top.collapsed ? COLLAPSED_TRACK : top.sizePx) : 0;
  const bottomSize = bottom ? (bottom.collapsed ? COLLAPSED_TRACK : bottom.sizePx) : 0;
  const leftSize = left ? (left.collapsed ? COLLAPSED_TRACK : left.sizePx) : 0;
  const rightSize = right ? (right.collapsed ? COLLAPSED_TRACK : right.sizePx) : 0;

  // 外层竖向一列
  const midY0 = top ? topSize + c.split : 0;
  const midY1 = h - (bottom ? bottomSize + c.split : 0);
  // 中部行横向
  const midX0 = left ? leftSize + c.split : 0;
  const midX1 = w - (right ? rightSize + c.split : 0);

  // 侧边栏（折叠的不画槽位；内部按几何公式同样的扣法：标题行 + 内边距）
  if (top && !top.collapsed) {
    fillStripH(out, top, c.stripPad, w - c.stripPad, c.stripHead + c.stripPad, topSize - c.stripPad, c);
  }
  if (bottom && !bottom.collapsed) {
    fillStripH(
      out,
      bottom,
      c.stripPad,
      w - c.stripPad,
      h - bottomSize + c.stripHead + c.stripPad,
      h - c.stripPad,
      c,
    );
  }
  if (left && !left.collapsed) {
    fillStripV(out, left, c.stripPad, leftSize - c.stripPad, midY0 + c.stripHead + c.stripPad, midY1 - c.stripPad, c);
  }
  if (right && !right.collapsed) {
    fillStripV(
      out,
      right,
      w - rightSize + c.stripPad,
      w - c.stripPad,
      midY0 + c.stripHead + c.stripPad,
      midY1 - c.stripPad,
      c,
    );
  }

  // 主区：centerCols × rows 均分
  const list = ws.centerSlots;
  if (list.length > 0) {
    const cols = ws.centerCols > 0 ? ws.centerCols : fallbackCenterCols(list.length);
    const rects = centerRects(midX0, midY0, midX1, midY1, list.length, cols, c);
    list.forEach((s, i) => {
      out[s.accountKey] = rects[i];
    });
  }
  return out;
}

/* ─────────────── normalizePresetId ─────────────── */

/** 合法 id 原样返回；undefined / null / "" → "auto"；其它 → "custom" */
export function normalizePresetId(v: unknown): PresetId {
  if (
    v === 'auto' ||
    v === 'top' ||
    v === 'right' ||
    v === 'dual' ||
    v === 'grid' ||
    v === 'custom'
  ) {
    return v;
  }
  if (v === undefined || v === null || v === '') return 'auto';
  return 'custom';
}
