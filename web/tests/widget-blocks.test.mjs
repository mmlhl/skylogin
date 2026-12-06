import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildInitialWorkspace,
  reorderZoneSlot,
  setZoneVacancyMode,
  swapSlotsInWorkspace,
} from '../src/dock/dockState.ts';
import { DOCK_CHROME } from '../src/dock/presetLayout.ts';
import {
  NORMAL_ASPECT_MAX,
  NORMAL_ASPECT_MIN,
  applyWidgetComposition,
  recommendWidgetCompositions,
  solveWidgetWorkspaceRects,
  suggestContainerSplit,
} from '../src/dock/widgetBlocks.ts';

function makeSlots(n) {
  return Array.from({ length: n }, (_, i) => ({
    pid: 100 + i,
    hwnd: 2000 + i,
    accountKey: `acc-${i + 1}`,
    label: `账号 ${i + 1}`,
    isPrimary: i === 0,
    alive: true,
  }));
}

test('recommendWidgetCompositions 对 1~16 窗均产出正常比例主视口', () => {
  for (const count of [1, 2, 4, 6, 8, 12, 16]) {
    const comps = recommendWidgetCompositions(count, 1920, 1080);
    assert.ok(comps.length >= 1, `count=${count} 应至少返回 1 个推荐组合`);
    const first = comps[0];
    const ws = applyWidgetComposition(
      buildInitialWorkspace('auto', makeSlots(count), 'd1', '测试', false),
      first,
      makeSlots(count),
    );
    const solved = solveWidgetWorkspaceRects(ws, 1920, 1040, DOCK_CHROME);
    assert.equal(solved.slots.length, count);
    assert.ok(
      solved.primaryAspect >= NORMAL_ASPECT_MIN && solved.primaryAspect <= NORMAL_ASPECT_MAX,
      `count=${count} 主视口比例 ${solved.primaryAspect} 应在 [${NORMAL_ASPECT_MIN}, ${NORMAL_ASPECT_MAX}] 内`,
    );
  }
});

test('vacancyMode=placeholder 保留虚线空位且已有槽位矩形不变', () => {
  const slots4 = makeSlots(4);
  const comps = recommendWidgetCompositions(4, 1600, 900);
  let ws = applyWidgetComposition(
    buildInitialWorkspace('auto', slots4, 'd1', '留位测试', false),
    comps[0],
    slots4,
  );
  // 右侧边栏原本 3 个槽位，开启虚线留位并模拟减少 1 个槽位
  ws = setZoneVacancyMode(ws, 'right', 'placeholder', 3);
  const before = solveWidgetWorkspaceRects(ws, 1600, 900, DOCK_CHROME);
  const rightBefore = before.slots.filter((s) => s.zone === 'right');
  assert.equal(rightBefore.length, 3);

  const shrunk = {
    ...ws,
    sidebars: {
      ...ws.sidebars,
      right: {
        ...ws.sidebars.right,
        slots: ws.sidebars.right.slots.slice(0, 2),
      },
    },
  };
  const after = solveWidgetWorkspaceRects(shrunk, 1600, 900, DOCK_CHROME);
  const rightAfter = after.slots.filter((s) => s.zone === 'right');
  assert.equal(rightAfter.length, 3);
  assert.equal(rightAfter[0].empty, false);
  assert.equal(rightAfter[1].empty, false);
  assert.equal(rightAfter[2].empty, true);
  assert.deepEqual(rightAfter[0].rect, rightBefore[0].rect);
  assert.deepEqual(rightAfter[1].rect, rightBefore[1].rect);
});

test('swapSlotsInWorkspace 与 reorderZoneSlot 正确互换和重排', () => {
  const slots = makeSlots(4);
  const ws0 = buildInitialWorkspace('right', slots, 'd1', '测试', false);
  const ws1 = swapSlotsInWorkspace(ws0, 100, 102);
  assert.equal(ws1.centerSlots[0].pid, 102);
  assert.equal(ws1.sidebars.right.slots[1].pid, 100);

  const ws2 = reorderZoneSlot(ws1, 'right', 0, 2);
  assert.deepEqual(
    ws2.sidebars.right.slots.map((s) => s.pid),
    [100, 103, 101],
  );
});

test('suggestContainerSplit 按标签与容量拆分 14 个账号', () => {
  const keys = Array.from({ length: 14 }, (_, i) => `k${i + 1}`);
  const tags = {
    k1: ['日常'],
    k2: ['日常'],
    k3: ['日常'],
    k4: ['挂机'],
    k5: ['挂机'],
    k6: ['挂机'],
    k7: ['挂机'],
  };
  const buckets = suggestContainerSplit(keys, tags, ['k1', 'k4'], 6);
  assert.ok(buckets.length >= 3);
  const total = buckets.reduce((acc, b) => acc + b.accountKeys.length, 0);
  assert.equal(total, 14);
  assert.ok(buckets.every((b) => b.primaryKeys.length >= 1));
});
