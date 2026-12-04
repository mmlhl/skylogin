import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_SIDEBAR_SIZE,
  SIDE_LABEL,
  normalizeWeights,
  buildInitialWorkspace,
  addSidebar,
  removeSidebar,
  toggleSidebarCollapse,
  resizeSidebar,
  moveSidebarToSide,
  moveSlotToZone,
  swapSlotWithPrimary,
  reconcileRemoteSlots,
} from '../src/dock/dockState.ts';

function makeSlot(idx, overrides = {}) {
  return {
    pid: 1000 + idx,
    hwnd: 2000 + idx,
    accountKey: `acc-${idx}`,
    label: `账号 ${idx}`,
    isPrimary: false,
    alive: true,
    ...overrides,
  };
}

function makeSlots(count, primaryIndices = []) {
  const primarySet = new Set(primaryIndices);
  return Array.from({ length: count }, (_, i) =>
    makeSlot(i + 1, { isPrimary: primarySet.has(i) }),
  );
}

test('normalizeWeights 处理空数组、缺失、错配、非法值及正权重归一化', () => {
  assert.deepEqual(normalizeWeights(0), []);
  assert.deepEqual(normalizeWeights(-2, [1, 2]), []);
  assert.deepEqual(normalizeWeights(3), [1 / 3, 1 / 3, 1 / 3]);
  assert.deepEqual(normalizeWeights(3, [1, 2]), [1 / 3, 1 / 3, 1 / 3]);
  assert.deepEqual(normalizeWeights(2, [0, 3]), [0.5, 0.5]);
  assert.deepEqual(normalizeWeights(2, [-1, 3]), [0.5, 0.5]);
  assert.deepEqual(normalizeWeights(2, [NaN, 2]), [0.5, 0.5]);

  const norm = normalizeWeights(3, [1, 2, 1]);
  assert.equal(norm.length, 3);
  assert.ok(Math.abs(norm[0] - 0.25) < 1e-9);
  assert.ok(Math.abs(norm[1] - 0.5) < 1e-9);
  assert.ok(Math.abs(norm[2] - 0.25) < 1e-9);
});

test('buildInitialWorkspace 支持各方向侧边栏模板与空/未知模板默认右侧边栏', () => {
  const sRight = buildInitialWorkspace('main_right', makeSlots(4), 'd1', '主组', true);
  assert.equal(sRight.centerSlots.length, 1);
  assert.equal(sRight.centerSlots[0].pid, 1001);
  assert.equal(sRight.sidebars.right?.slots.length, 3);
  assert.equal(sRight.sidebars.right?.sizePx, DEFAULT_SIDEBAR_SIZE.right);
  assert.equal(sRight.sidebars.right?.title, SIDE_LABEL.right);
  assert.equal(sRight.sidebars.left, undefined);

  const sFocusRight = buildInitialWorkspace('focus-right', makeSlots(3), 'd1', '组', false);
  assert.equal(sFocusRight.sidebars.right?.slots.length, 2);

  const sLeft = buildInitialWorkspace('dock_left', makeSlots(3), 'd1', '组', false);
  assert.equal(sLeft.sidebars.left?.slots.length, 2);

  const sBottom = buildInitialWorkspace('dual_top_bottom', makeSlots(3), 'd1', '组', false);
  assert.equal(sBottom.sidebars.bottom?.slots.length, 2);

  const sTop = buildInitialWorkspace('top_strip', makeSlots(3), 'd1', '组', false);
  assert.equal(sTop.sidebars.top?.slots.length, 2);

  const sUnknown = buildInitialWorkspace('', makeSlots(4), 'd1', '组', false);
  assert.equal(sUnknown.centerSlots.length, 1);
  assert.equal(sUnknown.sidebars.right?.slots.length, 3);

  const sSingleUnknown = buildInitialWorkspace('', makeSlots(1), 'd1', '组', false);
  assert.equal(sSingleUnknown.centerSlots.length, 1);
  assert.deepEqual(sSingleUnknown.sidebars, {});
});

test('buildInitialWorkspace 支持 l_top_right、u_surround、多主位与 grid 列数计算', () => {
  // l_top_right: 顶部最多 3 个辅窗，其余进右侧
  const sL = buildInitialWorkspace('l_top_right', makeSlots(6), 'd1', 'L型', true);
  assert.equal(sL.centerSlots.length, 1);
  assert.equal(sL.sidebars.top?.slots.length, 3);
  assert.equal(sL.sidebars.right?.slots.length, 2);

  // u_surround: 辅窗轮询分配到 left / right / bottom
  const sU = buildInitialWorkspace('u_surround', makeSlots(6), 'd1', 'U型', true);
  assert.equal(sU.centerSlots.length, 1);
  assert.deepEqual(
    sU.sidebars.left?.slots.map((s) => s.pid),
    [1002, 1005],
  );
  assert.deepEqual(
    sU.sidebars.right?.slots.map((s) => s.pid),
    [1003, 1006],
  );
  assert.deepEqual(
    sU.sidebars.bottom?.slots.map((s) => s.pid),
    [1004],
  );

  // 多主位标记
  const sMultiPrimary = buildInitialWorkspace(
    'main_right',
    makeSlots(4, [1, 3]),
    'd1',
    '双主',
    false,
  );
  assert.deepEqual(
    sMultiPrimary.centerSlots.map((s) => s.pid),
    [1002, 1004],
  );
  assert.deepEqual(
    sMultiPrimary.sidebars.right?.slots.map((s) => s.pid),
    [1001, 1003],
  );

  // grid / equal 列数规则：2-4 -> 2列，5-6 -> 3列，7+ -> 4列
  assert.equal(buildInitialWorkspace('grid', makeSlots(4), 'd1', 'G', false).centerCols, 2);
  assert.equal(buildInitialWorkspace('equal', makeSlots(6), 'd1', 'G', false).centerCols, 3);
  assert.equal(buildInitialWorkspace('grid', makeSlots(8), 'd1', 'G', false).centerCols, 4);
  assert.deepEqual(buildInitialWorkspace('grid', makeSlots(5), 'd1', 'G', false).sidebars, {});
});

test('addSidebar 与 toggleSidebarCollapse 行为正确且不可变', () => {
  const s0 = buildInitialWorkspace('grid', makeSlots(2), 'd1', '测试', false);
  const s1 = addSidebar(s0, 'left');
  assert.equal(s0.sidebars.left, undefined);
  assert.equal(s1.sidebars.left?.collapsed, false);
  assert.equal(s1.sidebars.left?.sizePx, DEFAULT_SIDEBAR_SIZE.left);
  assert.deepEqual(s1.sidebars.left?.slots, []);

  const s2 = toggleSidebarCollapse(s1, 'left');
  assert.equal(s1.sidebars.left?.collapsed, false);
  assert.equal(s2.sidebars.left?.collapsed, true);

  // 对已折叠的侧边栏调用 addSidebar 应将其展开
  const s3 = addSidebar(s2, 'left');
  assert.equal(s3.sidebars.left?.collapsed, false);

  // 对不存在的侧边栏 toggle 为空操作
  assert.equal(toggleSidebarCollapse(s3, 'bottom'), s3);
});

test('removeSidebar 移除侧边栏并将槽位安全移回中心区', () => {
  const s0 = buildInitialWorkspace('main_right', makeSlots(4), 'd1', '测试', true);
  assert.equal(s0.centerSlots.length, 1);
  assert.equal(s0.sidebars.right?.slots.length, 3);

  const s1 = removeSidebar(s0, 'right');
  assert.equal(s1.sidebars.right, undefined);
  assert.equal(s1.centerSlots.length, 4);
  assert.equal(s1.centerWeights.length, 4);
  assert.equal(s1.centerCols, 2);
  const sum = s1.centerWeights.reduce((a, b) => a + b, 0);
  assert.ok(Math.abs(sum - 1) < 1e-9);
  // 原状态未被修改
  assert.equal(s0.sidebars.right?.slots.length, 3);
  assert.equal(s0.centerSlots.length, 1);
});

test('resizeSidebar 将尺寸钳制在 [140, 720]', () => {
  const s0 = buildInitialWorkspace('main_right', makeSlots(2), 'd1', '测试', false);
  const sSmall = resizeSidebar(s0, 'right', 50);
  assert.equal(sSmall.sidebars.right?.sizePx, 140);

  const sLarge = resizeSidebar(s0, 'right', 1200);
  assert.equal(sLarge.sidebars.right?.sizePx, 720);

  const sMid = resizeSidebar(s0, 'right', 320);
  assert.equal(sMid.sidebars.right?.sizePx, 320);
  assert.equal(s0.sidebars.right?.sizePx, DEFAULT_SIDEBAR_SIZE.right);
});

test('moveSidebarToSide 支持空目标迁移与已有侧边栏合并', () => {
  const s0 = buildInitialWorkspace('l_top_right', makeSlots(6), 'd1', 'L型', true);
  // noop
  assert.equal(moveSidebarToSide(s0, 'top', 'top'), s0);

  // 迁移到空侧边栏 bottom（top->bottom 同轴保留尺寸）
  const sTopResized = resizeSidebar(s0, 'top', 210);
  const sMovedToBottom = moveSidebarToSide(sTopResized, 'top', 'bottom');
  assert.equal(sMovedToBottom.sidebars.top, undefined);
  assert.equal(sMovedToBottom.sidebars.bottom?.slots.length, 3);
  assert.equal(sMovedToBottom.sidebars.bottom?.sizePx, 210);

  // 合并 right (2 slots) 到 bottom (3 slots)
  const sMerged = moveSidebarToSide(sMovedToBottom, 'right', 'bottom');
  assert.equal(sMerged.sidebars.right, undefined);
  assert.equal(sMerged.sidebars.bottom?.slots.length, 5);
  assert.equal(sMerged.sidebars.bottom?.weights.length, 5);
  const weightSum = sMerged.sidebars.bottom.weights.reduce((a, b) => a + b, 0);
  assert.ok(Math.abs(weightSum - 1) < 1e-9);
});

test('moveSlotToZone 支持跨区移动、自动创建与展开目标侧边栏', () => {
  const s0 = buildInitialWorkspace('main_right', makeSlots(3), 'd1', '测试', true);
  // 从 right 移到尚不存在的 left（自动创建）
  const s1 = moveSlotToZone(s0, 1002, 'left');
  assert.deepEqual(
    s1.sidebars.right?.slots.map((s) => s.pid),
    [1003],
  );
  assert.deepEqual(
    s1.sidebars.left?.slots.map((s) => s.pid),
    [1002],
  );
  assert.equal(s1.sidebars.left?.collapsed, false);

  // 折叠 left 后再把 1003 移入 left，应自动展开
  const s2 = toggleSidebarCollapse(s1, 'left');
  assert.equal(s2.sidebars.left?.collapsed, true);
  const s3 = moveSlotToZone(s2, 1003, 'left');
  assert.equal(s3.sidebars.left?.collapsed, false);
  assert.deepEqual(
    s3.sidebars.left?.slots.map((s) => s.pid),
    [1002, 1003],
  );
  // right 变空后权重也应清空为 []
  assert.deepEqual(s3.sidebars.right?.slots, []);
  assert.deepEqual(s3.sidebars.right?.weights, []);

  // 从 left 移回 center
  const s4 = moveSlotToZone(s3, 1002, 'center');
  assert.deepEqual(
    s4.centerSlots.map((s) => s.pid),
    [1001, 1002],
  );
  assert.equal(s4.centerCols, 2);
  assert.deepEqual(
    s4.sidebars.left?.slots.map((s) => s.pid),
    [1003],
  );

  // 不存在的 pid 返回原状态
  assert.equal(moveSlotToZone(s4, 9999, 'bottom'), s4);
});

test('swapSlotWithPrimary 支持跨区原位互换并同步 isPrimary 标记', () => {
  const slots = makeSlots(3, [0]);
  const s0 = buildInitialWorkspace('main_right', slots, 'd1', '测试', true);
  assert.equal(s0.centerSlots[0].pid, 1001);
  assert.equal(s0.centerSlots[0].isPrimary, true);
  assert.equal(s0.sidebars.right?.slots[1].pid, 1003);
  assert.equal(s0.sidebars.right?.slots[1].isPrimary, false);

  const s1 = swapSlotWithPrimary(s0, 1003);
  assert.equal(s1.centerSlots[0].pid, 1003);
  assert.equal(s1.centerSlots[0].isPrimary, true);
  assert.equal(s1.sidebars.right?.slots[1].pid, 1001);
  assert.equal(s1.sidebars.right?.slots[1].isPrimary, false);
  // 原位其他槽位不动
  assert.equal(s1.sidebars.right?.slots[0].pid, 1002);

  // 中心区内多槽位互换
  const sCenter2 = moveSlotToZone(s1, 1002, 'center');
  const s2 = swapSlotWithPrimary(sCenter2, 1002);
  assert.equal(s2.centerSlots[0].pid, 1002);
  assert.equal(s2.centerSlots[0].isPrimary, true);
  assert.equal(s2.centerSlots[1].pid, 1003);
  assert.equal(s2.centerSlots[1].isPrimary, false);
});

test('reconcileRemoteSlots 保留侧边栏折叠/尺寸与区域归属，同时增删改槽位', () => {
  const s0 = buildInitialWorkspace('main_right', makeSlots(4, [0]), 'd1', '测试', true);
  const sCustom = toggleSidebarCollapse(resizeSidebar(s0, 'right', 340), 'right');
  // 把 1004 挪到 left
  const sWithLeft = resizeSidebar(moveSlotToZone(sCustom, 1004, 'left'), 'left', 220);

  // 远端变化：
  // - 1001（center）更新 hwnd 与 label
  // - 1002（right）退出移除
  // - 1003（right）alive 变为 false
  // - 1004（left）保留更新
  // - 1005（新增）进入 centerSlots
  const incoming = [
    makeSlot(1, { hwnd: 9001, label: '主号更新', isPrimary: true, alive: true }),
    makeSlot(3, { hwnd: 9003, label: '小号3', isPrimary: false, alive: false }),
    makeSlot(4, { hwnd: 9004, label: '小号4', isPrimary: false, alive: true }),
    makeSlot(5, { hwnd: 9005, label: '新小号5', isPrimary: false, alive: true }),
  ];

  const sNext = reconcileRemoteSlots(sWithLeft, incoming);

  // 侧边栏折叠状态、尺寸与区域归属完整保留
  assert.equal(sNext.sidebars.right?.collapsed, true);
  assert.equal(sNext.sidebars.right?.sizePx, 340);
  assert.deepEqual(
    sNext.sidebars.right?.slots.map((s) => ({ pid: s.pid, alive: s.alive, hwnd: s.hwnd })),
    [{ pid: 1003, alive: false, hwnd: 9003 }],
  );

  assert.equal(sNext.sidebars.left?.collapsed, false);
  assert.equal(sNext.sidebars.left?.sizePx, 220);
  assert.deepEqual(
    sNext.sidebars.left?.slots.map((s) => s.pid),
    [1004],
  );

  // centerSlots 保留 1001 并追加新槽位 1005
  assert.deepEqual(
    sNext.centerSlots.map((s) => ({ pid: s.pid, label: s.label, hwnd: s.hwnd })),
    [
      { pid: 1001, label: '主号更新', hwnd: 9001 },
      { pid: 1005, label: '新小号5', hwnd: 9005 },
    ],
  );
  assert.equal(sNext.centerCols, 2);
  assert.equal(sNext.centerWeights.length, 2);
});
