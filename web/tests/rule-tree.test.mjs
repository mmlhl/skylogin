import test from 'node:test';
import assert from 'node:assert/strict';
import {
  addChildRuleNode,
  createSplitNode,
  createZoneNode,
  dragRuleSplitter,
  exportNodeSubtreeJSON,
  exportRuleTreeJSON,
  importRuleTreeJSON,
  moveRuleNode,
  recommendRuleTrees,
  solveRuleTree,
  workspaceToRuleTree,
} from '../src/dock/ruleTree.ts';
import { buildInitialWorkspace } from '../src/dock/dockState.ts';
import { applyWidgetComposition, recommendWidgetCompositions } from '../src/dock/widgetBlocks.ts';

function makeSlots(n) {
  return Array.from({ length: n }, (_, i) => ({
    pid: 100 + i,
    hwnd: 100 + i,
    accountKey: `acc-${i + 1}`,
    label: `账号 ${i + 1}`,
    isPrimary: i === 0,
    alive: true,
  }));
}

test('solveRuleTree 按容量范围与自适应拉伸分配不同数量账号', () => {
  const tree = createSplitNode('row', [
    createZoneNode({
      id: 'z-main',
      name: '主区',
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
      id: 'z-side',
      name: '辅区',
      weight: 1,
      role: 'aux',
      direction: 'column',
      minSlots: 0,
      maxSlots: 0,
      stretchMode: 'fit',
      aspectMin: 1.25,
      aspectMax: 2.1,
      autoStretch: true,
    }),
  ]);

  // 1 个账号时：辅区 autoStretch=true 且 minSlots=0，主区自动占满全宽
  const one = solveRuleTree(tree, makeSlots(1), 1200, 700);
  assert.equal(one.slots.length, 1);
  assert.equal(one.zoneRects['z-main'].w, 1200);

  // 5 个账号时：主区 1 个、辅区 4 个，主区比例保持在正常范围
  const five = solveRuleTree(tree, makeSlots(5), 1200, 700);
  assert.equal(five.slots.length, 5);
  assert.ok(five.primaryAspect >= 1.45 && five.primaryAspect <= 2.05, `主窗比例=${five.primaryAspect}`);
  assert.equal(five.splitters.length, 1);
});

test('solveRuleTree autoStretch=false 保留虚线留位且不破坏已有窗口', () => {
  const zone = createZoneNode({
    id: 'z-hold',
    name: '留位区',
    direction: 'row',
    minSlots: 1,
    maxSlots: 4,
    autoStretch: false,
    placeholderCount: 3,
  });
  const solved = solveRuleTree(zone, makeSlots(1), 900, 300);
  assert.equal(solved.slots.length, 3);
  assert.equal(solved.slots[0].empty, false);
  assert.equal(solved.slots[1].empty, true);
  assert.equal(solved.slots[2].empty, true);
});

test('树节点拖拽移动、权重拖动与 JSON 导出导入闭环', () => {
  const z1 = createZoneNode({ id: 'z1', name: '区一', weight: 1 });
  const z2 = createZoneNode({ id: 'z2', name: '区二', weight: 1 });
  const sub = createSplitNode('column', [z2], { id: 'sub', name: '子列', weight: 1 });
  const root = createSplitNode('row', [z1, sub], { id: 'root', name: '根' });

  const added = addChildRuleNode(root, 'sub', createZoneNode({ id: 'z3', name: '区三' }));
  const moved = moveRuleNode(added, 'z3', 'z1', 'before');
  assert.equal(moved.children[0].id, 'z3');

  const resized = dragRuleSplitter(moved, 'root', 0, 0.2);
  assert.ok(resized.children[0].weight > 1);

  const layoutJson = exportRuleTreeJSON(resized, '我的双拼布局');
  const importedLayout = importRuleTreeJSON(layoutJson);
  assert.equal(importedLayout.ok, true);
  if (importedLayout.ok) {
    assert.equal(importedLayout.template.kind, 'layout');
    assert.equal(importedLayout.template.name, '我的双拼布局');
  }

  const subJson = exportNodeSubtreeJSON(sub, '子列组件');
  const importedSub = importRuleTreeJSON(subJson);
  assert.equal(importedSub.ok, true);
  if (importedSub.ok) {
    assert.equal(importedSub.template.kind, 'component');
  }
});

test('recommendRuleTrees 对 1..16 窗均产出生效模板且主窗比例正常', () => {
  for (const n of [1, 2, 4, 8, 12, 16]) {
    const list = recommendRuleTrees(n, 1600, 900);
    assert.ok(list.length >= 2);
    const solved = solveRuleTree(list[0].root, makeSlots(n), 1600, 900);
    assert.equal(solved.slots.length, n);
    assert.ok(solved.primaryAspect >= 1.45 && solved.primaryAspect <= 2.05, `n=${n}, aspect=${solved.primaryAspect}`);
  }
});

test('先选 ruleTree 模板后再切回 L 形主控台积木组合应清除旧 ruleTree 并立即生效', () => {
  const slots = makeSlots(8);
  const ws = buildInitialWorkspace('auto', slots, 'd1', '容器1', true);
  const ruleTpl = recommendRuleTrees(8, 1600, 900)[0];
  const withRule = { ...ws, ruleTree: ruleTpl.root };
  const lComp = recommendWidgetCompositions(8, 1600, 900).find((c) => c.sidebars.length >= 2);
  assert.ok(lComp, '8 账号应有 L 形积木组合');
  const next = applyWidgetComposition(withRule, lComp, slots);
  assert.equal(next.ruleTree, undefined);
  const solved = solveRuleTree(workspaceToRuleTree(next), slots, 1600, 900);
  assert.equal(solved.slots.length, 8);
});
