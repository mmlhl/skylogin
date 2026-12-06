/**
 * 积木小组件布局引擎（纯 TypeScript，无 DOM 依赖，支持 Node v24 原生直接导入测试）。
 *
 * 目标：
 *   1. 默认先提供游戏正常比例（16:9 附近 [1.45, 2.05]），起码主账号保持正常比例；
 *   2. 不同数量的窗口由不同小组件拼合，避免单侧栏塞入过多窗口被压扁；
 *   3. 每个区域支持空缺策略（stretch = 拉伸填满 / placeholder = 虚线留位）；
 *   4. 十几个账号时支持按标签或均分拆箱进多个容器。
 */
import type {
  DockAspectPolicy,
  DockBlockKind,
  DockSide,
  DockSidebarPane,
  DockSlotItem,
  DockVacancyMode,
  DockWorkspaceState,
  DockZoneId,
} from './dockState.ts';
import type { Chrome, Rect } from './presetLayout.ts';

export const NORMAL_ASPECT_MIN = 1.45;
export const NORMAL_ASPECT_IDEAL = 16 / 9;
export const NORMAL_ASPECT_MAX = 2.05;

export interface WidgetBlockMeta {
  id: DockBlockKind;
  label: string;
  desc: string;
  minSlots: number;
  maxSlots: number;
  defaultAspectPolicy: DockAspectPolicy;
  defaultVacancyMode: DockVacancyMode;
}

export const WIDGET_BLOCKS: readonly WidgetBlockMeta[] = [
  {
    id: 'hero-1',
    label: '单主视口',
    desc: '主号保持正常 16:9 比例，适合专注游玩',
    minSlots: 1,
    maxSlots: 1,
    defaultAspectPolicy: 'normal',
    defaultVacancyMode: 'stretch',
  },
  {
    id: 'hero-2',
    label: '双主并排',
    desc: '两个主账号左右并排，均维持舒适比例',
    minSlots: 2,
    maxSlots: 2,
    defaultAspectPolicy: 'normal',
    defaultVacancyMode: 'stretch',
  },
  {
    id: 'strip-row',
    label: '横排挂机条',
    desc: '适合 1~5 个辅号横排置于顶部或底部',
    minSlots: 1,
    maxSlots: 5,
    defaultAspectPolicy: 'compact',
    defaultVacancyMode: 'stretch',
  },
  {
    id: 'strip-col',
    label: '竖列挂机条',
    desc: '适合 1~4 个辅号竖排置于左侧或右侧',
    minSlots: 1,
    maxSlots: 4,
    defaultAspectPolicy: 'compact',
    defaultVacancyMode: 'stretch',
  },
  {
    id: 'grid-compact',
    label: '自适应宫格',
    desc: '多窗等比例网格排布，保持接近 16:9 画面',
    minSlots: 2,
    maxSlots: 16,
    defaultAspectPolicy: 'normal',
    defaultVacancyMode: 'stretch',
  },
];

export interface WidgetSidebarSpec {
  side: DockSide;
  blockKind: DockBlockKind;
  sizePx: number;
  count: number;
  vacancyMode: DockVacancyMode;
  aspectPolicy: DockAspectPolicy;
}

export interface WidgetComposition {
  id: string;
  label: string;
  desc: string;
  centerBlockKind: DockBlockKind;
  centerAspectPolicy: DockAspectPolicy;
  centerCount: number;
  sidebars: WidgetSidebarSpec[];
  primaryAspectPreview: number;
}

export interface SolvedWidgetSlot {
  zone: DockZoneId;
  slotIndex: number;
  empty: boolean;
  pid?: number;
  accountKey?: string;
  label?: string;
  isPrimary?: boolean;
  rect: Rect;
  viewAspect: number;
}

export interface SolvedWidgetWorkspace {
  centerRect: Rect;
  slots: SolvedWidgetSlot[];
  primaryAspect: number;
}

const ALL_SIDES: readonly DockSide[] = ['top', 'bottom', 'left', 'right'];

function clamp(v: number, lo: number, hi: number): number {
  return Math.max(lo, Math.min(hi, v));
}

function normWeights(len: number, prev?: readonly number[]): number[] {
  if (len <= 0) return [];
  if (prev && prev.length === len && prev.every((w) => Number.isFinite(w) && w > 0)) {
    const sum = prev.reduce((a, b) => a + b, 0);
    if (sum > 0) return prev.map((w) => w / sum);
  }
  const eq = 1 / len;
  return Array.from({ length: len }, () => eq);
}

/** 计算给定总格位数时的紧凑网格列数，优先让每格接近 16:9 正常比例 */
export function pickNormalGridCols(count: number, availW: number, availH: number): number {
  if (count <= 1) return 1;
  let bestCols = 1;
  let bestScore = -1;
  const maxC = Math.min(count, 6);
  for (let c = 1; c <= maxC; c++) {
    const r = Math.ceil(count / c);
    const cellW = availW / c;
    const cellH = availH / r;
    const ratio = cellW / Math.max(1, cellH);
    const penalty = Math.abs(Math.log(ratio / NORMAL_ASPECT_IDEAL));
    const emptyWaste = (c * r - count) * 0.08;
    const score = 10 - penalty * 3 - emptyWaste;
    if (score > bestScore) {
      bestScore = score;
      bestCols = c;
    }
  }
  return bestCols;
}

/** 根据账号数量和容器画布宽高，生成 3~4 套主号正常比例的推荐拼装组合 */
export function recommendWidgetCompositions(
  rawCount: number,
  areaW: number,
  areaH: number,
): WidgetComposition[] {
  const count = Math.max(1, Math.floor(rawCount || 1));
  const w = Math.max(480, areaW || 1280);
  const h = Math.max(320, areaH || 760);

  // 预留最大侧边栏厚度，确保主区宽度/高度能维持 16:9 正常比例
  const safeRightPx = clamp(Math.round(w * 0.24), 170, 340);
  const safeTopPx = clamp(Math.round(h * 0.24), 130, 220);

  const previewAspect = (cw: number, ch: number, cCols = 1, cRows = 1): number => {
    const cellW = Math.max(120, cw / Math.max(1, cCols) - 12);
    const cellH = Math.max(68, ch / Math.max(1, cRows) - 34);
    return Number((cellW / cellH).toFixed(2));
  };

  if (count === 1) {
    return [
      {
        id: 'hero-1-full',
        label: '单主专注',
        desc: '1 窗完整展开，保持原比例',
        centerBlockKind: 'hero-1',
        centerAspectPolicy: 'normal',
        centerCount: 1,
        sidebars: [],
        primaryAspectPreview: previewAspect(w, h),
      },
    ];
  }

  if (count <= 4) {
    const aux = count - 1;
    return [
      {
        id: 'hero-right',
        label: '主号 + 右竖列',
        desc: `主号正常比例，${aux} 辅号竖列右侧`,
        centerBlockKind: 'hero-1',
        centerAspectPolicy: 'normal',
        centerCount: 1,
        sidebars: [
          {
            side: 'right',
            blockKind: 'strip-col',
            sizePx: safeRightPx,
            count: aux,
            vacancyMode: 'stretch',
            aspectPolicy: 'compact',
          },
        ],
        primaryAspectPreview: previewAspect(w - safeRightPx, h),
      },
      {
        id: 'hero-top',
        label: '主号 + 顶横条',
        desc: `主号正常比例，${aux} 辅号横排顶部`,
        centerBlockKind: 'hero-1',
        centerAspectPolicy: 'normal',
        centerCount: 1,
        sidebars: [
          {
            side: 'top',
            blockKind: 'strip-row',
            sizePx: safeTopPx,
            count: aux,
            vacancyMode: 'stretch',
            aspectPolicy: 'compact',
          },
        ],
        primaryAspectPreview: previewAspect(w, h - safeTopPx),
      },
      {
        id: 'dual-or-grid',
        label: count === 2 ? '双主并排' : '正常比例宫格',
        desc: count === 2 ? '左右双主号均衡对称' : `${count} 窗等大正常比例网格`,
        centerBlockKind: count === 2 ? 'hero-2' : 'grid-compact',
        centerAspectPolicy: 'normal',
        centerCount: count,
        sidebars: [],
        primaryAspectPreview: previewAspect(w, h, 2, count <= 2 ? 1 : 2),
      },
    ];
  }

  if (count <= 9) {
    const aux = count - 1;
    const topN = Math.min(4, Math.ceil(aux / 2));
    const rightN = aux - topN;
    const lMainW = w - safeRightPx;
    const lMainH = h - safeTopPx;
    const gridCols = pickNormalGridCols(count, w, h);
    const gridRows = Math.ceil(count / gridCols);

    const list: WidgetComposition[] = [
      {
        id: 'l-normal-console',
        label: 'L型主控台',
        desc: `主号正常比例，顶 ${topN} + 右 ${rightN} 均衡不压扁`,
        centerBlockKind: 'hero-1',
        centerAspectPolicy: 'normal',
        centerCount: 1,
        sidebars: [
          {
            side: 'top',
            blockKind: 'strip-row',
            sizePx: safeTopPx,
            count: topN,
            vacancyMode: 'stretch',
            aspectPolicy: 'compact',
          },
          ...(rightN > 0
            ? [
                {
                  side: 'right' as DockSide,
                  blockKind: 'strip-col' as DockBlockKind,
                  sizePx: safeRightPx,
                  count: rightN,
                  vacancyMode: 'stretch' as DockVacancyMode,
                  aspectPolicy: 'compact' as DockAspectPolicy,
                },
              ]
            : []),
        ],
        primaryAspectPreview: previewAspect(lMainW, lMainH),
      },
      {
        id: 'u-surround-normal',
        label: '三边环绕主号',
        desc: '主号居中正常比例，左/顶/右分担挂机窗',
        centerBlockKind: 'hero-1',
        centerAspectPolicy: 'normal',
        centerCount: 1,
        sidebars: [
          {
            side: 'top',
            blockKind: 'strip-row',
            sizePx: clamp(Math.round(h * 0.2), 120, 190),
            count: Math.max(1, Math.ceil(aux / 3)),
            vacancyMode: 'stretch',
            aspectPolicy: 'compact',
          },
          {
            side: 'left',
            blockKind: 'strip-col',
            sizePx: clamp(Math.round(w * 0.18), 150, 260),
            count: Math.max(1, Math.floor(aux / 3)),
            vacancyMode: 'stretch',
            aspectPolicy: 'compact',
          },
          {
            side: 'right',
            blockKind: 'strip-col',
            sizePx: clamp(Math.round(w * 0.18), 150, 260),
            count: Math.max(1, aux - Math.ceil(aux / 3) - Math.floor(aux / 3)),
            vacancyMode: 'stretch',
            aspectPolicy: 'compact',
          },
        ],
        primaryAspectPreview: previewAspect(w * 0.64, h * 0.78),
      },
      {
        id: 'grid-normal',
        label: `${gridCols}×${gridRows} 均分宫格`,
        desc: '全部窗口等比排布，视角一致',
        centerBlockKind: 'grid-compact',
        centerAspectPolicy: 'normal',
        centerCount: count,
        sidebars: [],
        primaryAspectPreview: previewAspect(w, h, gridCols, gridRows),
      },
    ];
    return list;
  }

  // 10~16+ 窗：环绕组合 + 高密度正常比例宫格
  const aux = count - 1;
  const topN = Math.min(5, Math.ceil(aux * 0.35));
  const bottomN = Math.min(5, Math.floor(aux * 0.25));
  const sideRem = aux - topN - bottomN;
  const leftN = Math.floor(sideRem / 2);
  const rightN = sideRem - leftN;
  const gridCols = pickNormalGridCols(count, w, h);
  const gridRows = Math.ceil(count / gridCols);
  const tbSize = clamp(Math.round(h * 0.19), 115, 175);
  const lrSize = clamp(Math.round(w * 0.17), 150, 240);

  return [
    {
      id: 'surround-16',
      label: '四向主控环绕',
      desc: '主号居中正常比例，四向侧栏分担其余挂机号',
      centerBlockKind: 'hero-1',
      centerAspectPolicy: 'normal',
      centerCount: 1,
      sidebars: [
        { side: 'top', blockKind: 'strip-row', sizePx: tbSize, count: topN, vacancyMode: 'stretch', aspectPolicy: 'compact' },
        ...(bottomN > 0
          ? [{ side: 'bottom' as DockSide, blockKind: 'strip-row' as DockBlockKind, sizePx: tbSize, count: bottomN, vacancyMode: 'stretch' as DockVacancyMode, aspectPolicy: 'compact' as DockAspectPolicy }]
          : []),
        ...(leftN > 0
          ? [{ side: 'left' as DockSide, blockKind: 'strip-col' as DockBlockKind, sizePx: lrSize, count: leftN, vacancyMode: 'stretch' as DockVacancyMode, aspectPolicy: 'compact' as DockAspectPolicy }]
          : []),
        ...(rightN > 0
          ? [{ side: 'right' as DockSide, blockKind: 'strip-col' as DockBlockKind, sizePx: lrSize, count: rightN, vacancyMode: 'stretch' as DockVacancyMode, aspectPolicy: 'compact' as DockAspectPolicy }]
          : []),
      ],
      primaryAspectPreview: previewAspect(w - lrSize * 2, h - tbSize * 2),
    },
    {
      id: 'grid-dense',
      label: `${gridCols}×${gridRows} 高密度宫格`,
      desc: '全部等比网格铺满（建议十几个号可分 2 个容器）',
      centerBlockKind: 'grid-compact',
      centerAspectPolicy: 'normal',
      centerCount: count,
      sidebars: [],
      primaryAspectPreview: previewAspect(w, h, gridCols, gridRows),
    },
    {
      id: 'dual-hero-top-right',
      label: '双主 + L 型挂机',
      desc: '2 个主号并排居中，其余分布顶部与右侧',
      centerBlockKind: 'hero-2',
      centerAspectPolicy: 'normal',
      centerCount: 2,
      sidebars: [
        { side: 'top', blockKind: 'strip-row', sizePx: safeTopPx, count: Math.ceil((count - 2) / 2), vacancyMode: 'stretch', aspectPolicy: 'compact' },
        { side: 'right', blockKind: 'strip-col', sizePx: safeRightPx, count: Math.floor((count - 2) / 2), vacancyMode: 'stretch', aspectPolicy: 'compact' },
      ],
      primaryAspectPreview: previewAspect(w - safeRightPx, h - safeTopPx, 2, 1),
    },
  ];
}

/** 将推荐积木组合应用到工作区状态（保留现有全部槽位对象，按顺序分配到中心区和侧边栏） */
export function applyWidgetComposition(
  state: DockWorkspaceState,
  comp: WidgetComposition,
  allSlots: DockSlotItem[],
): DockWorkspaceState {
  const ordered = [...allSlots];
  const centerTake = Math.min(ordered.length, Math.max(1, comp.centerCount));
  const centerSlots = ordered.slice(0, centerTake).map((s, idx) => ({
    ...s,
    isPrimary: idx === 0 || (comp.centerBlockKind === 'hero-2' && idx < 2),
  }));
  let cursor = centerTake;

  const sidebars: Partial<Record<DockSide, DockSidebarPane>> = {};
  for (let i = 0; i < comp.sidebars.length; i++) {
    const spec = comp.sidebars[i];
    const isLast = i === comp.sidebars.length - 1;
    const take = isLast ? ordered.length - cursor : Math.max(0, Math.min(spec.count, ordered.length - cursor));
    const sbSlots = ordered.slice(cursor, cursor + take).map((s) => ({ ...s, isPrimary: false }));
    cursor += take;
    sidebars[spec.side] = {
      side: spec.side,
      title: spec.side === 'top' ? '顶部栏' : spec.side === 'bottom' ? '底部栏' : spec.side === 'left' ? '左侧边栏' : '右侧边栏',
      collapsed: false,
      sizePx: spec.sizePx,
      slots: sbSlots,
      weights: normWeights(sbSlots.length),
      weightMode: 'even',
      blockKind: spec.blockKind,
      vacancyMode: spec.vacancyMode,
      capacity: spec.vacancyMode === 'placeholder' ? Math.max(spec.count, sbSlots.length) : undefined,
      aspectPolicy: spec.aspectPolicy,
    };
  }

  return {
    ...state,
    centerSlots,
    centerWeights: normWeights(centerSlots.length),
    centerCols: comp.centerBlockKind === 'hero-1' ? 1 : comp.centerBlockKind === 'hero-2' ? 2 : pickNormalGridCols(centerSlots.length, 1200, 720),
    centerBlockKind: comp.centerBlockKind,
    centerAspectPolicy: comp.centerAspectPolicy,
    centerVacancyMode: 'stretch',
    sidebars,
    ruleTree: undefined,
  };
}

/** 计算工作区内所有真实槽位和虚线留位空槽的几何矩形，并在 normal 策略下护航主视口正常比例 */
export function solveWidgetWorkspaceRects(
  ws: DockWorkspaceState,
  areaW: number,
  areaH: number,
  chrome: Chrome,
): SolvedWidgetWorkspace {
  const w = Math.max(200, areaW);
  const h = Math.max(150, areaH);

  // 计算四向展开侧边栏厚度，若 centerAspectPolicy === 'normal' 则限幅防止挤压主区
  const activeSide = (s: DockSide): DockSidebarPane | null => {
    const p = ws.sidebars[s];
    return p && !p.collapsed ? p : null;
  };
  let topH = activeSide('top')?.sizePx ?? 0;
  let botH = activeSide('bottom')?.sizePx ?? 0;
  let leftW = activeSide('left')?.sizePx ?? 0;
  let rightW = activeSide('right')?.sizePx ?? 0;

  const split = chrome.split || 5;
  const topSpace = topH > 0 ? topH + split : 0;
  const botSpace = botH > 0 ? botH + split : 0;
  const leftSpace = leftW > 0 ? leftW + split : 0;
  const rightSpace = rightW > 0 ? rightW + split : 0;

  // 若主区开启正常比例保护，收敛过大侧边栏，并微调横竖侧边栏厚度以保持主视口在 [1.45, 2.05] 之间
  if ((ws.centerAspectPolicy ?? 'normal') === 'normal') {
    const minCenterW = Math.round(w * 0.42);
    const minCenterH = Math.round(h * 0.42);
    if (leftW + rightW > w - minCenterW && leftW + rightW > 0) {
      const ratio = (w - minCenterW) / (leftW + rightW);
      leftW = Math.floor(leftW * ratio);
      rightW = Math.floor(rightW * ratio);
    }
    if (topH + botH > h - minCenterH && topH + botH > 0) {
      const ratio = (h - minCenterH) / (topH + botH);
      topH = Math.floor(topH * ratio);
      botH = Math.floor(botH * ratio);
    }

    const cCols =
      ws.centerBlockKind === 'hero-1'
        ? 1
        : ws.centerBlockKind === 'hero-2'
          ? Math.min(2, Math.max(1, ws.centerSlots.length))
          : 1;
    if (ws.centerBlockKind === 'hero-1' || (ws.centerSlots.length <= 1 && !ws.centerBlockKind)) {
      const curCW = Math.max(120, w - (leftW > 0 ? leftW + split : 0) - (rightW > 0 ? rightW + split : 0));
      const curCH = Math.max(80, h - (topH > 0 ? topH + split : 0) - (botH > 0 ? botH + split : 0));
      const viewW = Math.max(1, curCW - (chrome.centerPad || 0) * 2 - (chrome.slotBX || 0));
      const viewH = Math.max(1, curCH - (chrome.centerPad || 0) * 2 - (chrome.bar || 0) - (chrome.slotBY || 0));
      const ratio = viewW / viewH;
      if (ratio > NORMAL_ASPECT_MAX && topH + botH > 0) {
        // 主视口过宽（上下栏太厚）：按比例减小上下栏厚度
        const wantViewH = viewW / NORMAL_ASPECT_MAX;
        const deltaH = Math.ceil(wantViewH - viewH);
        const sumTB = topH + botH;
        const nextSumTB = Math.max(Math.round(sumTB * 0.45), sumTB - deltaH);
        const scaleTB = nextSumTB / sumTB;
        topH = Math.floor(topH * scaleTB);
        botH = Math.floor(botH * scaleTB);
      } else if (ratio < NORMAL_ASPECT_MIN && leftW + rightW > 0) {
        // 主视口过窄（左右栏太厚）：按比例减小左右栏厚度
        const wantViewW = viewH * NORMAL_ASPECT_MIN;
        const deltaW = Math.ceil(wantViewW - viewW);
        const sumLR = leftW + rightW;
        const nextSumLR = Math.max(Math.round(sumLR * 0.45), sumLR - deltaW);
        const scaleLR = nextSumLR / sumLR;
        leftW = Math.floor(leftW * scaleLR);
        rightW = Math.floor(rightW * scaleLR);
      }
    }
    void cCols;
  }

  const midY = topH > 0 ? topH + split : 0;
  const midH = Math.max(80, h - (topH > 0 ? topH + split : 0) - (botH > 0 ? botH + split : 0));
  const centerX = leftW > 0 ? leftW + split : 0;
  const centerW = Math.max(120, w - (leftW > 0 ? leftW + split : 0) - (rightW > 0 ? rightW + split : 0));
  const centerRect: Rect = { x: centerX, y: midY, w: centerW, h: midH };

  const outSlots: SolvedWidgetSlot[] = [];

  const pushStripSlots = (
    zone: DockSide,
    pane: DockSidebarPane,
    box: Rect,
    horizontal: boolean,
  ) => {
    const totalCount =
      pane.vacancyMode === 'placeholder'
        ? Math.max(pane.slots.length, pane.capacity ?? pane.slots.length)
        : pane.slots.length;
    if (totalCount <= 0) return;

    const head = chrome.stripHead || 0;
    const pad = chrome.stripPad || 0;
    const gap = chrome.slotGap || 0;
    const innerX = box.x + pad;
    const innerY = box.y + head + pad;
    const innerW = Math.max(40, box.w - pad * 2);
    const innerH = Math.max(40, box.h - head - pad * 2);

    const wts =
      pane.vacancyMode === 'placeholder' && totalCount > pane.slots.length
        ? normWeights(totalCount)
        : normWeights(totalCount, pane.weights);

    const totalGaps = Math.max(0, totalCount - 1) * gap;
    const usable = Math.max(20, (horizontal ? innerW : innerH) - totalGaps);
    let offset = 0;

    for (let i = 0; i < totalCount; i++) {
      const span = wts[i] * usable;
      const r: Rect = horizontal
        ? { x: innerX + offset, y: innerY, w: span, h: innerH }
        : { x: innerX, y: innerY + offset, w: innerW, h: span };
      offset += span + gap;
      const sl = pane.slots[i];
      const viewW = Math.max(1, r.w - (chrome.slotBX || 0));
      const viewH = Math.max(1, r.h - (chrome.bar || 0) - (chrome.slotBY || 0));
      outSlots.push({
        zone,
        slotIndex: i,
        empty: !sl,
        pid: sl?.pid,
        accountKey: sl?.accountKey,
        label: sl?.label,
        isPrimary: sl?.isPrimary,
        rect: r,
        viewAspect: Number((viewW / viewH).toFixed(2)),
      });
    }
  };

  if (topH > 0 && activeSide('top')) {
    pushStripSlots('top', activeSide('top')!, { x: 0, y: 0, w, h: topH }, true);
  }
  if (botH > 0 && activeSide('bottom')) {
    pushStripSlots('bottom', activeSide('bottom')!, { x: 0, y: h - botH, w, h: botH }, true);
  }
  if (leftW > 0 && activeSide('left')) {
    pushStripSlots('left', activeSide('left')!, { x: 0, y: midY, w: leftW, h: midH }, false);
  }
  if (rightW > 0 && activeSide('right')) {
    pushStripSlots('right', activeSide('right')!, { x: w - rightW, y: midY, w: rightW, h: midH }, false);
  }

  // 中心区求解（支持虚线留位）
  const cPad = chrome.centerPad || 0;
  const cGap = chrome.slotGap || 0;
  const cTotal =
    ws.centerVacancyMode === 'placeholder'
      ? Math.max(ws.centerSlots.length, ws.centerCapacity ?? ws.centerSlots.length)
      : ws.centerSlots.length;
  let primaryAspect = NORMAL_ASPECT_IDEAL;

  if (cTotal > 0) {
    const innerX = centerRect.x + cPad;
    const innerY = centerRect.y + cPad;
    const innerW = Math.max(40, centerRect.w - cPad * 2);
    const innerH = Math.max(40, centerRect.h - cPad * 2);

    const cols =
      ws.centerBlockKind === 'hero-1'
        ? 1
        : ws.centerBlockKind === 'hero-2'
          ? Math.min(2, cTotal)
          : pickNormalGridCols(cTotal, innerW, innerH);
    const rows = Math.max(1, Math.ceil(cTotal / cols));
    const cellW = Math.max(20, (innerW - (cols - 1) * cGap) / cols);
    const cellH = Math.max(20, (innerH - (rows - 1) * cGap) / rows);

    for (let i = 0; i < cTotal; i++) {
      const col = i % cols;
      const row = Math.floor(i / cols);
      const r: Rect = {
        x: innerX + col * (cellW + cGap),
        y: innerY + row * (cellH + cGap),
        w: cellW,
        h: cellH,
      };
      const sl = ws.centerSlots[i];
      const viewW = Math.max(1, r.w - (chrome.slotBX || 0));
      const viewH = Math.max(1, r.h - (chrome.bar || 0) - (chrome.slotBY || 0));
      const aspect = Number((viewW / viewH).toFixed(2));
      if (i === 0) primaryAspect = aspect;
      outSlots.push({
        zone: 'center',
        slotIndex: i,
        empty: !sl,
        pid: sl?.pid,
        accountKey: sl?.accountKey,
        label: sl?.label,
        isPrimary: sl?.isPrimary,
        rect: r,
        viewAspect: aspect,
      });
    }
  }

  void (topSpace + botSpace + leftSpace + rightSpace);
  return { centerRect, slots: outSlots, primaryAspect };
}

export interface ContainerSplitBucket {
  name: string;
  accountKeys: string[];
  primaryKeys: string[];
}

/**
 * 为十几个账号推荐多容器分组方案：
 * 优先按账号首标签归组；若某标签超过 maxPerDock 则切分，无标签账号合并均衡分箱。
 */
export function suggestContainerSplit(
  accountKeys: string[],
  tagsByKey: Record<string, string[] | undefined>,
  primaryKeys: string[] = [],
  maxPerDock = 8,
): ContainerSplitBucket[] {
  const cap = clamp(Math.floor(maxPerDock || 8), 2, 16);
  const pSet = new Set(primaryKeys);

  const byTag = new Map<string, string[]>();
  const untagged: string[] = [];
  for (const key of accountKeys) {
    const firstTag = (tagsByKey[key]?.[0] ?? '').trim();
    if (firstTag) {
      if (!byTag.has(firstTag)) byTag.set(firstTag, []);
      byTag.get(firstTag)!.push(key);
    } else {
      untagged.push(key);
    }
  }

  const buckets: ContainerSplitBucket[] = [];
  const pushChunked = (baseName: string, keys: string[]) => {
    if (keys.length === 0) return;
    if (keys.length <= cap) {
      const pks = keys.filter((k) => pSet.has(k));
      buckets.push({
        name: baseName,
        accountKeys: keys,
        primaryKeys: pks.length > 0 ? pks : [keys[0]],
      });
      return;
    }
    const parts = Math.ceil(keys.length / cap);
    const perPart = Math.ceil(keys.length / parts);
    for (let i = 0; i < parts; i++) {
      const slice = keys.slice(i * perPart, (i + 1) * perPart);
      if (slice.length === 0) continue;
      const pks = slice.filter((k) => pSet.has(k));
      buckets.push({
        name: `${baseName} ${i + 1}`,
        accountKeys: slice,
        primaryKeys: pks.length > 0 ? pks : [slice[0]],
      });
    }
  };

  if (byTag.size >= 2 || (byTag.size === 1 && untagged.length > 0)) {
    for (const [tag, keys] of byTag.entries()) {
      pushChunked(`容器 · ${tag}`, keys);
    }
    pushChunked('容器 · 其它', untagged);
  } else {
    pushChunked('容器', accountKeys);
  }

  // 如果只有 1 个分组但原本有多个账号且调用方明确要求拆箱，保持单箱或由调用方传更小 maxPerDock
  for (const b of buckets) {
    const pks = b.accountKeys.filter((k) => pSet.has(k));
    b.primaryKeys = pks.length > 0 ? pks : [b.accountKeys[0]];
  }
  return buckets;
}

export function allZoneIds(): readonly DockZoneId[] {
  return ['center', ...ALL_SIDES];
}
