import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildInitialWorkspace,
  dragWeightPair,
  reconcileRemoteSlots,
  remapSavedLayoutSlots,
  resizeSidebar,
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

// 上次保存的排列：1 主位 + 3 个窗口在顶部栏，手动拖过比例、改过栏厚
function makeSavedLayout() {
  let s = buildInitialWorkspace('top_strip', [1, 2, 3, 4].map((i) => makeSlot(i)), 'd1', '组', true);
  const uneven = dragWeightPair(s.sidebars.top.weights, 0, 0.15, 0.1);
  s = {
    ...s,
    sidebars: { ...s.sidebars, top: { ...s.sidebars.top, weights: uneven, weightMode: 'manual' } },
  };
  return resizeSidebar(s, 'top', 310);
}

test('恢复已保存的排列：pid 每次启动都会变，按账号键换成这次的槽位，区域、顺序、比例原样保留', () => {
  const saved = makeSavedLayout();
  // 这次启动：同样的账号，进程号全变了（主位换成了账号 3）
  const order = [1, 3, 2, 4];
  const remote = order.map((i, n) => ({ ...makeSlot(i), pid: 5000 + n, hwnd: 6000 + n, isPrimary: i === 3 }));

  const restored = reconcileRemoteSlots(remapSavedLayoutSlots(saved, remote), remote);
  assert.deepEqual(restored.centerSlots.map((x) => x.pid), [5000]);
  assert.deepEqual(
    restored.sidebars.top.slots.map((x) => x.pid),
    [5002, 5001, 5003],
    '顶部栏的顺序应按账号对应过来',
  );
  // 对账时权重会重新归一，尾数会有浮点误差，比到千分位即可
  const gotW = restored.sidebars.top.weights;
  saved.sidebars.top.weights.forEach((w, i) => {
    assert.ok(Math.abs(gotW[i] - w) < 1e-3, `手动拖出的比例应保留：${gotW[i]} vs ${w}`);
  });
  assert.equal(weightModeOf(restored.sidebars.top), 'manual');
  assert.equal(restored.sidebars.top.sizePx, saved.sidebars.top.sizePx, '栏厚应保留');
  assert.equal(restored.sidebars.top.slots[1].isPrimary, true, '主位以这次的槽位为准');
  assert.equal(restored.sidebars.top.slots[0].hwnd, 6002, '句柄换成这次的');
});

test('不先换 pid 直接对账（旧行为）：一个都匹配不上，全部被扔进主区', () => {
  const saved = makeSavedLayout();
  const remote = [1, 2, 3, 4].map((i, n) => ({ ...makeSlot(i), pid: 5000 + n }));
  const broken = reconcileRemoteSlots(saved, remote);
  assert.equal(broken.sidebars.top.slots.length, 0);
  assert.equal(broken.centerSlots.length, 4);
});

test('恢复时账号有增减：对不上的旧槽位移除，新账号追加到主区', () => {
  const saved = makeSavedLayout();
  // 账号 2、4 这次没启动，多了一个账号 9
  const remote = [1, 3, 9].map((i, n) => ({ ...makeSlot(i), pid: 5000 + n }));
  const restored = reconcileRemoteSlots(remapSavedLayoutSlots(saved, remote), remote);
  assert.deepEqual(restored.centerSlots.map((x) => x.accountKey), ['acc-1', 'acc-9']);
  assert.deepEqual(
    restored.sidebars.top.slots.map((x) => x.accountKey),
    ['acc-3'],
  );
});

test('不改动传入的排列', () => {
  const saved = makeSavedLayout();
  const before = JSON.stringify(saved);
  const remote = [{ ...makeSlot(1), pid: 7777 }];
  remapSavedLayoutSlots(saved, remote);
  assert.equal(JSON.stringify(saved), before);
});
