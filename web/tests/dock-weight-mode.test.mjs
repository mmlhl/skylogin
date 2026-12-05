import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildInitialWorkspace,
  dragWeightPair,
  moveSlotToZone,
  normalizeWeights,
  reconcileRemoteSlots,
  setSidebarWeightMode,
  weightModeOf,
} from '../src/dock/dockState.ts';

function makeSlot(idx) {
  return {
    pid: 1000 + idx,
    hwnd: 2000 + idx,
    accountKey: `acc-${idx}`,
    label: `账号 ${idx}`,
    isPrimary: idx === 1,
    alive: true,
  };
}

// 1 主位 + 4 个窗口在顶部栏
function makeTopStrip(count = 4) {
  const slots = Array.from({ length: count + 1 }, (_, i) => makeSlot(i + 1));
  return buildInitialWorkspace('top_strip', slots, 'd1', '组', false);
}

const near = (a, b) => Math.abs(a - b) < 1e-6;

test('weightModeOf：没记过的按权重推断，全相等 = 平均分配', () => {
  const s = makeTopStrip(3);
  const pane = s.sidebars.top;
  assert.equal(pane.weightMode, 'even');
  assert.equal(weightModeOf(pane), 'even');
  // 旧排列里没有这个字段：权重不等就算手动
  const legacy = { ...pane, weightMode: undefined };
  assert.equal(weightModeOf(legacy), 'even');
  assert.equal(weightModeOf({ ...legacy, weights: [0.5, 0.25, 0.25] }), 'manual');
  assert.equal(weightModeOf({ ...legacy, weights: [0.2, 0.8] }), 'manual');
});

test('dragWeightPair：只动相邻两格，总和不变，每格不小于最小份额', () => {
  // 4 个窗口每格 0.25：以前写死 0.25 时这里是死区
  const w = normalizeWeights(4);
  const next = dragWeightPair(w, 0, 0.1, 0.1);
  assert.ok(near(next[0], 0.35));
  assert.ok(near(next[1], 0.15));
  assert.equal(next[2], w[2]);
  assert.equal(next[3], w[3]);
  assert.ok(near(next.reduce((a, b) => a + b, 0), 1));

  // 钳到最小份额：前一格不会被拖没，后一格也不会
  assert.deepEqual(dragWeightPair(w, 0, -10, 0.1).slice(0, 2), [0.1, 0.4]);
  assert.deepEqual(dragWeightPair(w, 0, 10, 0.1).slice(0, 2), [0.4, 0.1]);

  // 下标越界原样返回
  assert.deepEqual(dragWeightPair(w, 3, 0.1, 0.1), w);
  assert.deepEqual(dragWeightPair(w, -1, 0.1, 0.1), w);
});

test('平均分配：往侧边栏里挪窗口、移走窗口后都重新平分', () => {
  // 先手动拖出不等的比例，再切回平均分配
  let s = makeTopStrip(2);
  const uneven = dragWeightPair(normalizeWeights(2), 0, 0.3, 0.1);
  s = {
    ...s,
    sidebars: { ...s.sidebars, top: { ...s.sidebars.top, weights: uneven, weightMode: 'manual' } },
  };
  s = setSidebarWeightMode(s, 'top', 'even');
  assert.deepEqual(s.sidebars.top.weights, normalizeWeights(2));

  // 从主区挪进来一个：三格平分
  const s2 = moveSlotToZone(s, 1001, 'top');
  assert.equal(s2.sidebars.top.slots.length, 3);
  assert.deepEqual(s2.sidebars.top.weights, normalizeWeights(3));
  assert.equal(weightModeOf(s2.sidebars.top), 'even');

  // 挪走一个：剩下两格平分
  const s3 = moveSlotToZone(s2, 1002, 'center');
  assert.equal(s3.sidebars.top.slots.length, 2);
  assert.deepEqual(s3.sidebars.top.weights, normalizeWeights(2));
});

test('全手动：窗口增减时保留拖出来的比例', () => {
  // 三格：先拖第一组分隔条，再拖第二组，得到不等的比例
  let w = dragWeightPair(normalizeWeights(3), 0, 0.15, 0.1); // [0.4833, 0.0167→钳到 0.1, 0.4167]
  w = dragWeightPair(w, 1, 0.05, 0.1);
  let s = makeTopStrip(3);
  s = {
    ...s,
    sidebars: { ...s.sidebars, top: { ...s.sidebars.top, weights: w, weightMode: 'manual' } },
  };
  const before = s.sidebars.top.weights;
  // 移走中间那格：剩下两格保持原比例（0.5 : 0.3），而不是被平分成 0.5 : 0.5
  const s2 = moveSlotToZone(s, 1003, 'center');
  assert.equal(s2.sidebars.top.slots.length, 2);
  assert.equal(weightModeOf(s2.sidebars.top), 'manual');
  const [a, b] = s2.sidebars.top.weights;
  assert.ok(near(a / b, before[0] / before[2]), `剩下两格应保持原比例，实际 ${a} : ${b}`);

  // 再挪回来（排在末尾）：原来两格之间的比例不变（新来的那格拿走平均份额）
  const s3 = moveSlotToZone(s2, 1003, 'top');
  assert.equal(weightModeOf(s3.sidebars.top), 'manual');
  assert.deepEqual(s3.sidebars.top.slots.map((x) => x.pid), [1002, 1004, 1003]);
  const [x, y] = s3.sidebars.top.weights;
  assert.ok(near(x / y, a / b), `挪回来后原两格比例应不变，实际 ${x} : ${y}`);
});

test('reconcileRemoteSlots：平均分配下窗口退出后重新平分，手动下保持比例', () => {
  const base = makeTopStrip(3);
  const manualWeights = dragWeightPair(normalizeWeights(3), 0, 0.15, 0.1);
  const manual = {
    ...base,
    sidebars: { ...base.sidebars, top: { ...base.sidebars.top, weights: manualWeights, weightMode: 'manual' } },
  };
  // 顶部栏第三个窗口退出了
  const alive = [...base.centerSlots, ...base.sidebars.top.slots].filter((x) => x.pid !== 1004);
  const evenNext = reconcileRemoteSlots(base, alive);
  assert.equal(evenNext.sidebars.top.slots.length, 2);
  assert.deepEqual(evenNext.sidebars.top.weights, normalizeWeights(2));

  const manualNext = reconcileRemoteSlots(manual, alive);
  const kept = manualWeights.slice(0, 2);
  const keptSum = kept[0] + kept[1];
  assert.ok(near(manualNext.sidebars.top.weights[0], kept[0] / keptSum), '剩下两格保持原比例');
  assert.ok(near(manualNext.sidebars.top.weights[1], kept[1] / keptSum));
});
