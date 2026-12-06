/**
 * 声明式规则树布局引擎（纯 TypeScript，无 DOM 依赖，支持 Node v24 原生直接导入测试）。
 *
 * 设计目标：
 *   1. 与 Android Compose / Component Tree 理念一致：用 Row / Column / Zone 树表达任意层级组合；
 *   2. 支持每个区域配置容量范围（minSlots ~ maxSlots）、方向（row / column / grid）、
 *      单窗拉伸模型（fit 比例范围 / fill 填满 / lock 锁定比例）与空缺策略（自动拉伸 / 虚线留位）；
 *   3. 整棵规则树与单个子组件均可序列化为 JSON 导出/导入，并在 LaunchGroups、LayoutEditorModal、
 *      DockContainerApp 三处完全同源求解，做到 100% 所见即所得。
 */
import type { DockSlotItem, DockWorkspaceState } from './dockState.ts';
import type { Rect } from './presetLayout.ts';

export interface RuleChrome {
  slotBarH?: number;
  gap?: number;
}

export type RuleSplitKind = 'row' | 'column';
export type RuleZoneDirection = 'row' | 'column' | 'grid';
export type RuleStretchMode = 'fit' | 'fill' | 'lock';
export type RuleZoneRole = 'primary' | 'aux' | 'any';

export interface RuleSplitNode {
  id: string;
  kind: RuleSplitKind;
  name: string;
  weight: number;
  gap: number;
  children: RuleNode[];
}

export interface RuleZoneNode {
  id: string;
  kind: 'zone';
  name: string;
  weight: number;
  role: RuleZoneRole;
  direction: RuleZoneDirection;
  gridCols?: number;
  minSlots: number;
  maxSlots: number; // <= 0 表示不限上限
  stretchMode: RuleStretchMode;
  aspectMin: number;
  aspectMax: number;
  lockedAspect?: number;
  autoStretch: boolean;
  placeholderCount?: number;
}

export type RuleNode = RuleSplitNode | RuleZoneNode;

export interface RuleTreeTemplate {
  version: 1;
  kind: 'layout' | 'component';
  id: string;
  name: string;
  desc: string;
  root: RuleNode;
}

export interface SolvedRuleSlot {
  zoneId: string;
  zoneName: string;
  slotIndex: number;
  empty: boolean;
  pid?: number;
  accountKey?: string;
  label?: string;
  isPrimary?: boolean;
  rect: Rect;
  viewportRect: Rect;
  viewAspect: number;
}

export interface RuleSplitter {
  id: string;
  parentId: string;
  index: number;
  axis: 'vertical' | 'horizontal';
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface SolvedRuleTree {
  slots: SolvedRuleSlot[];
  splitters: RuleSplitter[];
  primaryAspect: number;
  zoneRects: Record<string, Rect>;
}

const RULE_STORAGE_KEY = 'skylogin.ruleTreeTemplates.v1';

let seqCounter = 1;
export function nextRuleNodeId(prefix = 'node'): string {
  seqCounter += 1;
  return `${prefix}-${Date.now().toString(36)}-${seqCounter}`;
}

export function cloneRuleNode<T extends RuleNode>(node: T): T {
  return JSON.parse(JSON.stringify(node)) as T;
}

export function createZoneNode(partial?: Partial<RuleZoneNode>): RuleZoneNode {
  return {
    id: partial?.id || nextRuleNodeId('zone'),
    kind: 'zone',
    name: partial?.name || '账号槽区',
    weight: partial?.weight ?? 1,
    role: partial?.role ?? 'any',
    direction: partial?.direction ?? 'grid',
    gridCols: partial?.gridCols,
    minSlots: partial?.minSlots ?? 0,
    maxSlots: partial?.maxSlots ?? 0,
    stretchMode: partial?.stretchMode ?? 'fit',
    aspectMin: partial?.aspectMin ?? 1.45,
    aspectMax: partial?.aspectMax ?? 2.05,
    lockedAspect: partial?.lockedAspect ?? 16 / 9,
    autoStretch: partial?.autoStretch ?? true,
    placeholderCount: partial?.placeholderCount ?? 0,
  };
}

export function createSplitNode(
  kind: RuleSplitKind,
  children: RuleNode[] = [],
  partial?: Partial<RuleSplitNode>,
): RuleSplitNode {
  return {
    id: partial?.id || nextRuleNodeId(kind),
    kind,
    name: partial?.name || (kind === 'row' ? '横向容器 Row' : '纵向容器 Column'),
    weight: partial?.weight ?? 1,
    gap: partial?.gap ?? 4,
    children,
  };
}

function collectZones(node: RuleNode, out: RuleZoneNode[] = []): RuleZoneNode[] {
  if (node.kind === 'zone') {
    out.push(node);
    return out;
  }
  for (const c of node.children) {
    collectZones(c, out);
  }
  return out;
}

function allocateSlotsToZones(
  zones: RuleZoneNode[],
  slots: readonly DockSlotItem[],
): Map<string, DockSlotItem[]> {
  const result = new Map<string, DockSlotItem[]>();
  for (const z of zones) {
    result.set(z.id, []);
  }
  if (zones.length === 0 || slots.length === 0) {
    return result;
  }

  const hasExplicitPrimary = slots.some((s) => s.isPrimary);
  const primaryPool = slots.filter((s, idx) => (hasExplicitPrimary ? s.isPrimary : idx === 0));
  const auxPool = slots.filter((s, idx) => (hasExplicitPrimary ? !s.isPrimary : idx !== 0));

  const takeForRole = (role: RuleZoneRole): DockSlotItem | undefined => {
    if (role === 'primary') {
      return primaryPool.shift() ?? auxPool.shift();
    }
    if (role === 'aux') {
      return auxPool.shift() ?? primaryPool.shift();
    }
    return primaryPool.shift() ?? auxPool.shift();
  };

  const capOf = (z: RuleZoneNode) => (z.maxSlots > 0 ? z.maxSlots : Number.POSITIVE_INFINITY);

  // 第一轮：满足各区 minSlots
  for (const z of zones) {
    const arr = result.get(z.id)!;
    const target = Math.min(Math.max(0, z.minSlots), capOf(z));
    while (arr.length < target) {
      const item = takeForRole(z.role);
      if (!item) break;
      arr.push(item);
    }
  }

  // 第二轮：优先把剩余主号填进 primary 区
  for (const z of zones) {
    if (z.role !== 'primary') continue;
    const arr = result.get(z.id)!;
    const cap = capOf(z);
    while (primaryPool.length > 0 && arr.length < cap) {
      const item = primaryPool.shift();
      if (item) arr.push(item);
    }
  }

  // 第三轮：把剩余账号依次填进 any / aux 区
  for (const z of zones) {
    const arr = result.get(z.id)!;
    const cap = capOf(z);
    while (arr.length < cap && (auxPool.length > 0 || primaryPool.length > 0)) {
      const item = takeForRole(z.role);
      if (!item) break;
      arr.push(item);
    }
  }

  // 第四轮：若所有区都设了上限且仍有剩余账号，追加到最后一个区避免丢窗口
  const leftover = [...primaryPool, ...auxPool];
  if (leftover.length > 0) {
    const fallbackZone = zones.find((z) => z.role === 'any' || z.role === 'aux') ?? zones[zones.length - 1];
    result.get(fallbackZone.id)!.push(...leftover);
  }

  return result;
}

function zoneCellCount(zone: RuleZoneNode, assignedLen: number): number {
  if (!zone.autoStretch) {
    const explicitCap = zone.placeholderCount && zone.placeholderCount > 0 ? zone.placeholderCount : 0;
    const target = Math.max(assignedLen, zone.minSlots, explicitCap);
    return Math.max(1, target);
  }
  return assignedLen;
}

function hasVisibleContent(node: RuleNode, alloc: Map<string, DockSlotItem[]>): boolean {
  if (node.kind === 'zone') {
    const assigned = alloc.get(node.id)?.length ?? 0;
    return zoneCellCount(node, assigned) > 0;
  }
  return node.children.some((c) => hasVisibleContent(c, alloc));
}

function fitAspectCentered(rect: Rect, aspect: number): Rect {
  if (rect.w <= 0 || rect.h <= 0 || !Number.isFinite(aspect) || aspect <= 0) {
    return { ...rect };
  }
  const cur = rect.w / rect.h;
  if (Math.abs(cur - aspect) < 0.01) {
    return { ...rect };
  }
  if (cur > aspect) {
    const nw = Math.max(1, Math.round(rect.h * aspect));
    return {
      x: rect.x + Math.round((rect.w - nw) / 2),
      y: rect.y,
      w: nw,
      h: rect.h,
    };
  }
  const nh = Math.max(1, Math.round(rect.w / aspect));
  return {
    x: rect.x,
    y: rect.y + Math.round((rect.h - nh) / 2),
    w: rect.w,
    h: nh,
  };
}

function computeZoneViewport(cellRect: Rect, zone: RuleZoneNode, slotBarH: number): Rect {
  const inner: Rect = {
    x: cellRect.x + 1,
    y: cellRect.y + slotBarH,
    w: Math.max(1, cellRect.w - 2),
    h: Math.max(1, cellRect.h - slotBarH - 1),
  };
  if (zone.stretchMode === 'fill') {
    return inner;
  }
  if (zone.stretchMode === 'lock') {
    return fitAspectCentered(inner, zone.lockedAspect && zone.lockedAspect > 0 ? zone.lockedAspect : 16 / 9);
  }
  const rawAspect = inner.w / Math.max(1, inner.h);
  const lo = Math.min(zone.aspectMin || 1.45, zone.aspectMax || 2.05);
  const hi = Math.max(zone.aspectMin || 1.45, zone.aspectMax || 2.05);
  if (rawAspect < lo) {
    return fitAspectCentered(inner, lo);
  }
  if (rawAspect > hi) {
    return fitAspectCentered(inner, hi);
  }
  return inner;
}

function layoutZoneSlots(
  zone: RuleZoneNode,
  zoneRect: Rect,
  assigned: DockSlotItem[],
  slotBarH: number,
  cellGap: number,
): SolvedRuleSlot[] {
  const total = zoneCellCount(zone, assigned.length);
  if (total <= 0) return [];

  let cols = 1;
  let rows = 1;
  if (zone.direction === 'row') {
    cols = total;
    rows = 1;
  } else if (zone.direction === 'column') {
    cols = 1;
    rows = total;
  } else {
    cols =
      zone.gridCols && zone.gridCols > 0
        ? Math.min(zone.gridCols, total)
        : Math.max(1, Math.ceil(Math.sqrt(total)));
    rows = Math.max(1, Math.ceil(total / cols));
  }

  const availW = Math.max(1, zoneRect.w - cellGap * (cols - 1));
  const availH = Math.max(1, zoneRect.h - cellGap * (rows - 1));
  const cellW = Math.floor(availW / cols);
  const cellH = Math.floor(availH / rows);

  const out: SolvedRuleSlot[] = [];
  for (let i = 0; i < total; i++) {
    const r = Math.floor(i / cols);
    const c = i % cols;
    const x = zoneRect.x + c * (cellW + cellGap);
    const y = zoneRect.y + r * (cellH + cellGap);
    const w = c === cols - 1 ? zoneRect.x + zoneRect.w - x : cellW;
    const h = r === rows - 1 ? zoneRect.y + zoneRect.h - y : cellH;
    const rect: Rect = { x, y, w: Math.max(1, w), h: Math.max(1, h) };
    const viewportRect = computeZoneViewport(rect, zone, slotBarH);
    const viewAspect = Number((viewportRect.w / Math.max(1, viewportRect.h)).toFixed(2));
    const item = assigned[i];
    out.push({
      zoneId: zone.id,
      zoneName: zone.name,
      slotIndex: i,
      empty: !item,
      pid: item?.pid,
      accountKey: item?.accountKey,
      label: item?.label,
      isPrimary: item?.isPrimary,
      rect,
      viewportRect,
      viewAspect,
    });
  }
  return out;
}

export function solveRuleTree(
  root: RuleNode,
  slots: readonly DockSlotItem[],
  areaW: number,
  areaH: number,
  chrome?: RuleChrome,
): SolvedRuleTree {
  const safeW = Math.max(120, Math.round(areaW));
  const safeH = Math.max(120, Math.round(areaH));
  const slotBarH = chrome?.slotBarH ?? 20;
  const cellGap = chrome?.gap ?? 3;

  const zones = collectZones(root);
  const alloc = allocateSlotsToZones(zones, slots);
  const solvedSlots: SolvedRuleSlot[] = [];
  const splitters: RuleSplitter[] = [];
  const zoneRects: Record<string, Rect> = {};

  const walk = (node: RuleNode, rect: Rect) => {
    if (node.kind === 'zone') {
      zoneRects[node.id] = rect;
      const assigned = alloc.get(node.id) ?? [];
      solvedSlots.push(...layoutZoneSlots(node, rect, assigned, slotBarH, cellGap));
      return;
    }
    const activeChildren = node.children.filter((c) => hasVisibleContent(c, alloc));
    if (activeChildren.length === 0) return;

    const gap = Math.max(0, node.gap ?? 4);
    const totalWeight = activeChildren.reduce((s, c) => s + Math.max(0.05, c.weight || 1), 0);
    const totalGap = gap * (activeChildren.length - 1);
    const isRow = node.kind === 'row';
    const span = Math.max(1, (isRow ? rect.w : rect.h) - totalGap);

    let cursor = isRow ? rect.x : rect.y;
    for (let i = 0; i < activeChildren.length; i++) {
      const child = activeChildren[i];
      const frac = Math.max(0.05, child.weight || 1) / totalWeight;
      const isLast = i === activeChildren.length - 1;
      const childSpan = isLast
        ? (isRow ? rect.x + rect.w : rect.y + rect.h) - cursor
        : Math.max(40, Math.round(span * frac));
      const childRect: Rect = isRow
        ? { x: cursor, y: rect.y, w: Math.max(1, childSpan), h: rect.h }
        : { x: rect.x, y: cursor, w: rect.w, h: Math.max(1, childSpan) };
      walk(child, childRect);

      if (!isLast) {
        const splitCoord = cursor + childSpan;
        splitters.push({
          id: `${node.id}-sp-${i}`,
          parentId: node.id,
          index: i,
          axis: isRow ? 'vertical' : 'horizontal',
          x: isRow ? splitCoord : rect.x,
          y: isRow ? rect.y : splitCoord,
          w: isRow ? Math.max(4, gap) : rect.w,
          h: isRow ? rect.h : Math.max(4, gap),
        });
      }
      cursor += childSpan + gap;
    }
  };

  walk(root, { x: 0, y: 0, w: safeW, h: safeH });

  const primarySlot = solvedSlots.find((s) => !s.empty && s.isPrimary) ?? solvedSlots.find((s) => !s.empty);
  const primaryAspect = primarySlot ? primarySlot.viewAspect : 1.78;

  return {
    slots: solvedSlots,
    splitters,
    primaryAspect,
    zoneRects,
  };
}

export function recommendRuleTrees(
  accountCount: number,
  _areaW: number,
  _areaH: number,
): RuleTreeTemplate[] {
  const n = Math.max(1, accountCount);
  const templates: RuleTreeTemplate[] = [];

  templates.push({
    version: 1,
    kind: 'layout',
    id: 'rule-hero-right',
    name: n <= 1 ? '单主沉浸（16:9）' : '主屏 + 右侧挂机列',
    desc: n <= 1 ? '单账号保持 16:9 正常比例' : '主账号大视口居中偏左，其余账号竖排右侧',
    root: createSplitNode(
      'row',
      [
        createZoneNode({
          id: 'z-primary',
          name: '主号视口',
          weight: n <= 4 ? 3.2 : 2.6,
          role: 'primary',
          direction: 'row',
          minSlots: 1,
          maxSlots: 1,
          stretchMode: 'fit',
          aspectMin: 1.45,
          aspectMax: 2.05,
          autoStretch: true,
        }),
        createZoneNode({
          id: 'z-right',
          name: '右侧辅号列',
          weight: 1,
          role: 'aux',
          direction: n >= 6 ? 'grid' : 'column',
          gridCols: n >= 6 ? 2 : undefined,
          minSlots: 0,
          maxSlots: 0,
          stretchMode: 'fit',
          aspectMin: 1.25,
          aspectMax: 2.1,
          autoStretch: true,
        }),
      ],
      { id: 'root-hero-right', name: '主副分栏', gap: 4 },
    ),
  });

  if (n >= 2) {
    templates.push({
      version: 1,
      kind: 'layout',
      id: 'rule-hero-bottom',
      name: '主屏 + 底部横排条',
      desc: '主号维持宽屏比例，辅号横排在底部',
      root: createSplitNode(
        'column',
        [
          createZoneNode({
            id: 'z-primary',
            name: '主号视口',
            weight: 3,
            role: 'primary',
            direction: 'row',
            minSlots: 1,
            maxSlots: 1,
            stretchMode: 'fit',
            aspectMin: 1.45,
            aspectMax: 2.05,
            autoStretch: true,
          }),
          createZoneNode({
            id: 'z-bottom',
            name: '底部辅号条',
            weight: 1,
            role: 'aux',
            direction: 'row',
            minSlots: 0,
            maxSlots: 0,
            stretchMode: 'fit',
            aspectMin: 1.3,
            aspectMax: 2.1,
            autoStretch: true,
          }),
        ],
        { id: 'root-hero-bottom', name: '上下分栏', gap: 4 },
      ),
    });

    templates.push({
      version: 1,
      kind: 'layout',
      id: 'rule-dual-l',
      name: '双主并排 + 辅号区',
      desc: '最多 2 个主号并排，其余自动流入辅号网格',
      root: createSplitNode(
        'column',
        [
          createZoneNode({
            id: 'z-dual',
            name: '双主视口区',
            weight: 2.8,
            role: 'primary',
            direction: 'row',
            minSlots: 1,
            maxSlots: 2,
            stretchMode: 'fit',
            aspectMin: 1.45,
            aspectMax: 2.05,
            autoStretch: true,
          }),
          createZoneNode({
            id: 'z-aux',
            name: '辅号网格',
            weight: 1.1,
            role: 'aux',
            direction: 'grid',
            minSlots: 0,
            maxSlots: 0,
            stretchMode: 'fit',
            aspectMin: 1.3,
            aspectMax: 2.1,
            autoStretch: true,
          }),
        ],
        { id: 'root-dual-l', name: '双主联动', gap: 4 },
      ),
    });
  }

  templates.push({
    version: 1,
    kind: 'layout',
    id: 'rule-grid',
    name: '自适应网格平铺',
    desc: '所有账号按比例自适应等分网格',
    root: createZoneNode({
      id: 'z-grid',
      name: '网格主区',
      weight: 1,
      role: 'any',
      direction: 'grid',
      minSlots: 1,
      maxSlots: 0,
      stretchMode: 'fit',
      aspectMin: 1.45,
      aspectMax: 2.05,
      autoStretch: true,
    }),
  });

  return templates;
}

export function workspaceToRuleTree(ws: DockWorkspaceState): RuleNode {
  if (ws.ruleTree) {
    return cloneRuleNode(ws.ruleTree);
  }
  const centerZone = createZoneNode({
    id: 'z-center',
    name: '主视口区',
    weight: 3,
    role: 'primary',
    direction: ws.centerCols > 1 ? 'grid' : 'row',
    gridCols: ws.centerCols > 0 ? ws.centerCols : undefined,
    minSlots: Math.max(1, ws.centerSlots.length),
    maxSlots: Math.max(1, ws.centerSlots.length),
    stretchMode: ws.centerAspectPolicy === 'free' ? 'fill' : 'fit',
    aspectMin: 1.45,
    aspectMax: 2.05,
    autoStretch: ws.centerVacancyMode !== 'placeholder',
    placeholderCount: ws.centerCapacity,
  });

  const makeSideZone = (side: 'left' | 'right' | 'top' | 'bottom'): RuleZoneNode | null => {
    const sb = ws.sidebars[side];
    if (!sb) return null;
    const isH = side === 'top' || side === 'bottom';
    return createZoneNode({
      id: `z-${side}`,
      name: side === 'left' ? '左侧栏' : side === 'right' ? '右侧栏' : side === 'top' ? '顶部栏' : '底部栏',
      weight: 1,
      role: 'aux',
      direction: isH ? 'row' : 'column',
      minSlots: sb.vacancyMode === 'placeholder' ? Math.max(sb.slots.length, sb.capacity ?? 1) : 0,
      maxSlots: sb.slots.length > 0 ? sb.slots.length : 0,
      stretchMode: 'fit',
      aspectMin: 1.25,
      aspectMax: 2.1,
      autoStretch: sb.vacancyMode !== 'placeholder',
      placeholderCount: sb.capacity,
    });
  };

  const leftZ = makeSideZone('left');
  const rightZ = makeSideZone('right');
  const topZ = makeSideZone('top');
  const bottomZ = makeSideZone('bottom');

  const midChildren: RuleNode[] = [];
  if (leftZ) midChildren.push(leftZ);
  midChildren.push(centerZone);
  if (rightZ) midChildren.push(rightZ);
  const midNode: RuleNode =
    midChildren.length === 1 ? midChildren[0] : createSplitNode('row', midChildren, { id: 'split-mid', name: '中部横排' });

  const vChildren: RuleNode[] = [];
  if (topZ) vChildren.push(topZ);
  vChildren.push(midNode);
  if (bottomZ) vChildren.push(bottomZ);
  return vChildren.length === 1 ? vChildren[0] : createSplitNode('column', vChildren, { id: 'split-root', name: '全局纵向' });
}

/* ────────────────────────────── 不可变树操作 ────────────────────────────── */

export function findRuleNode(root: RuleNode, id: string): RuleNode | null {
  if (root.id === id) return root;
  if (root.kind === 'zone') return null;
  for (const c of root.children) {
    const hit = findRuleNode(c, id);
    if (hit) return hit;
  }
  return null;
}

export function updateRuleNode(
  root: RuleNode,
  id: string,
  updater: (node: RuleNode) => RuleNode,
): RuleNode {
  if (root.id === id) {
    return updater(cloneRuleNode(root));
  }
  if (root.kind === 'zone') return root;
  let changed = false;
  const nextChildren = root.children.map((c) => {
    const nc = updateRuleNode(c, id, updater);
    if (nc !== c) changed = true;
    return nc;
  });
  return changed ? { ...root, children: nextChildren } : root;
}

export function addChildRuleNode(root: RuleNode, parentId: string, child: RuleNode): RuleNode {
  if (root.kind === 'zone') return root;
  if (root.id === parentId) {
    return { ...root, children: [...root.children, child] };
  }
  return {
    ...root,
    children: root.children.map((c) => addChildRuleNode(c, parentId, child)),
  };
}

export function removeRuleNode(root: RuleNode, id: string): RuleNode {
  if (root.id === id || root.kind === 'zone') return root;
  const nextChildren: RuleNode[] = [];
  for (const c of root.children) {
    if (c.id === id) continue;
    nextChildren.push(removeRuleNode(c, id));
  }
  return { ...root, children: nextChildren };
}

export function duplicateRuleNode(root: RuleNode, id: string): RuleNode {
  const reId = (n: RuleNode): RuleNode => {
    const copy = cloneRuleNode(n);
    copy.id = nextRuleNodeId(copy.kind);
    copy.name = `${copy.name} 副本`;
    if (copy.kind !== 'zone') {
      copy.children = copy.children.map(reId);
    }
    return copy;
  };
  if (root.kind === 'zone') return root;
  const nextChildren: RuleNode[] = [];
  for (const c of root.children) {
    nextChildren.push(c.kind === 'zone' ? c : duplicateRuleNode(c, id));
    if (c.id === id) {
      nextChildren.push(reId(c));
    }
  }
  return { ...root, children: nextChildren };
}

function isDescendant(root: RuleNode, ancestorId: string, maybeChildId: string): boolean {
  const anc = findRuleNode(root, ancestorId);
  if (!anc) return false;
  return Boolean(findRuleNode(anc, maybeChildId));
}

export function moveRuleNode(
  root: RuleNode,
  sourceId: string,
  targetId: string,
  position: 'before' | 'inside' | 'after',
): RuleNode {
  if (sourceId === targetId || sourceId === root.id) return root;
  if (isDescendant(root, sourceId, targetId)) return root;
  const source = findRuleNode(root, sourceId);
  if (!source) return root;
  const stripped = removeRuleNode(root, sourceId);
  const cloned = cloneRuleNode(source);

  if (position === 'inside') {
    const target = findRuleNode(stripped, targetId);
    if (target && target.kind !== 'zone') {
      return addChildRuleNode(stripped, targetId, cloned);
    }
  }

  const insertSibling = (node: RuleNode): RuleNode => {
    if (node.kind === 'zone') return node;
    const out: RuleNode[] = [];
    for (const c of node.children) {
      if (c.id === targetId) {
        if (position === 'before') {
          out.push(cloned, c);
        } else {
          out.push(c, cloned);
        }
      } else {
        out.push(insertSibling(c));
      }
    }
    return { ...node, children: out };
  };
  return insertSibling(stripped);
}

export function dragRuleSplitter(
  root: RuleNode,
  parentId: string,
  index: number,
  deltaFrac: number,
): RuleNode {
  return updateRuleNode(root, parentId, (node) => {
    if (node.kind === 'zone') return node;
    if (index < 0 || index >= node.children.length - 1) return node;
    const a = node.children[index];
    const b = node.children[index + 1];
    const wa = Math.max(0.1, a.weight || 1);
    const wb = Math.max(0.1, b.weight || 1);
    const sum = wa + wb;
    const deltaW = deltaFrac * sum;
    const minW = Math.max(0.15, sum * 0.12);
    const nextA = Math.min(sum - minW, Math.max(minW, wa + deltaW));
    const nextB = sum - nextA;
    const nextChildren = node.children.map((c, idx) =>
      idx === index ? { ...c, weight: Number(nextA.toFixed(3)) } : idx === index + 1 ? { ...c, weight: Number(nextB.toFixed(3)) } : c,
    );
    return { ...node, children: nextChildren };
  });
}

/* ────────────────────────────── JSON 导出 / 导入 ────────────────────────────── */

function isValidRuleNode(v: unknown): v is RuleNode {
  if (!v || typeof v !== 'object') return false;
  const o = v as Record<string, unknown>;
  if (o.kind === 'zone') {
    return typeof o.id === 'string' && typeof o.name === 'string';
  }
  if (o.kind === 'row' || o.kind === 'column') {
    return typeof o.id === 'string' && Array.isArray(o.children) && o.children.every(isValidRuleNode);
  }
  return false;
}

export function exportRuleTreeJSON(root: RuleNode, name = '自定义规则布局', desc = ''): string {
  const payload: RuleTreeTemplate = {
    version: 1,
    kind: 'layout',
    id: nextRuleNodeId('tpl'),
    name,
    desc,
    root: cloneRuleNode(root),
  };
  return JSON.stringify(payload, null, 2);
}

export function exportNodeSubtreeJSON(node: RuleNode, name?: string): string {
  const payload: RuleTreeTemplate = {
    version: 1,
    kind: 'component',
    id: nextRuleNodeId('comp'),
    name: name || node.name,
    desc: '可复用规则子组件',
    root: cloneRuleNode(node),
  };
  return JSON.stringify(payload, null, 2);
}

export function importRuleTreeJSON(raw: string): { ok: true; template: RuleTreeTemplate } | { ok: false; error: string } {
  try {
    const parsed = JSON.parse(raw) as Partial<RuleTreeTemplate> & { kind?: unknown };
    if (!parsed || typeof parsed !== 'object') {
      return { ok: false, error: 'JSON 根节点必须是对象' };
    }
    if (parsed.root && isValidRuleNode(parsed.root)) {
      return {
        ok: true,
        template: {
          version: 1,
          kind: parsed.kind === 'component' ? 'component' : 'layout',
          id: typeof parsed.id === 'string' && parsed.id ? parsed.id : nextRuleNodeId('tpl'),
          name: typeof parsed.name === 'string' && parsed.name ? parsed.name : '导入规则',
          desc: typeof parsed.desc === 'string' ? parsed.desc : '',
          root: parsed.root,
        },
      };
    }
    const unknownObj = parsed as unknown;
    if (isValidRuleNode(unknownObj)) {
      return {
        ok: true,
        template: {
          version: 1,
          kind: 'component',
          id: nextRuleNodeId('comp'),
          name: unknownObj.name || '导入组件',
          desc: '',
          root: unknownObj,
        },
      };
    }
    return { ok: false, error: '未识别的规则树结构（缺少合法 root 或 kind/children）' };
  } catch (e) {
    return { ok: false, error: e instanceof Error ? e.message : 'JSON 解析失败' };
  }
}

export function loadSavedRuleTemplates(): RuleTreeTemplate[] {
  try {
    if (typeof localStorage === 'undefined') return [];
    const raw = localStorage.getItem(RULE_STORAGE_KEY);
    if (!raw) return [];
    const arr = JSON.parse(raw);
    if (!Array.isArray(arr)) return [];
    return arr.filter((t) => t && typeof t === 'object' && isValidRuleNode(t.root));
  } catch {
    return [];
  }
}

export function saveRuleTemplate(tpl: RuleTreeTemplate): RuleTreeTemplate[] {
  const list = loadSavedRuleTemplates().filter((x) => x.id !== tpl.id);
  const next = [tpl, ...list];
  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(RULE_STORAGE_KEY, JSON.stringify(next));
    }
  } catch {
    // 忽略存储配额错误
  }
  return next;
}

export function deleteRuleTemplate(id: string): RuleTreeTemplate[] {
  const next = loadSavedRuleTemplates().filter((x) => x.id !== id);
  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(RULE_STORAGE_KEY, JSON.stringify(next));
    }
  } catch {
    // 忽略
  }
  return next;
}
