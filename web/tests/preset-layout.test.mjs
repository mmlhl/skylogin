import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DOCK_CHROME,
  FREE_CHROME,
  DEFAULT_TARGET,
  MAIN_KEEP,
  PRESET_META,
  planAuto,
  solvePreset,
  presetRects,
  buildPresetWorkspace,
  workspaceRects,
  normalizePresetId,
} from '../src/dock/presetLayout.ts';
import {
  DEFAULT_SIDEBAR_SIZE,
  buildInitialWorkspace,
  moveSlotToZone,
  resizeSidebar,
  toggleSidebarCollapse,
} from '../src/dock/dockState.ts';

const BUILTIN_PRESETS = ['auto', 'top', 'right', 'dual', 'grid'];
const keysOf = (n) => Array.from({ length: n }, (_, i) => `a${i + 1}`);

function approx(a, b, eps = 1e-9) {
  return Math.abs(a - b) < eps;
}

function assertRectIn(rect, x, y, w, h, eps = 1e-9, msg = '') {
  assert.ok(approx(rect.x, x, eps), `${msg} x=${rect.x} 期望 ${x}`);
  assert.ok(approx(rect.y, y, eps), `${msg} y=${rect.y} 期望 ${y}`);
  assert.ok(approx(rect.w, w, eps), `${msg} w=${rect.w} 期望 ${w}`);
  assert.ok(approx(rect.h, h, eps), `${msg} h=${rect.h} 期望 ${h}`);
}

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

/** FREE_CHROME 下的画面（真正显示游戏区域）面积与宽高比 */
function freeView(rect) {
  return {
    vw: rect.w - FREE_CHROME.slotBX,
    vh: rect.h - FREE_CHROME.bar - FREE_CHROME.slotBY,
  };
}

test('normalizePresetId 合法 id 原样返回、空值回 auto、其它回 custom', () => {
  assert.equal(normalizePresetId('auto'), 'auto');
  assert.equal(normalizePresetId('top'), 'top');
  assert.equal(normalizePresetId('right'), 'right');
  assert.equal(normalizePresetId('dual'), 'dual');
  assert.equal(normalizePresetId('grid'), 'grid');
  assert.equal(normalizePresetId('custom'), 'custom');
  assert.equal(normalizePresetId(undefined), 'auto');
  assert.equal(normalizePresetId(null), 'auto');
  assert.equal(normalizePresetId(''), 'auto');
  assert.equal(normalizePresetId('nope'), 'custom');
  assert.equal(normalizePresetId('AUTO'), 'custom');
  assert.equal(normalizePresetId(42), 'custom');
  assert.equal(normalizePresetId({}), 'custom');
  assert.equal(normalizePresetId(true), 'custom');
});

test('PRESET_META 覆盖全部 6 个预设', () => {
  assert.deepEqual(Object.keys(PRESET_META).sort(), ['auto', 'custom', 'dual', 'grid', 'right', 'top']);
  assert.equal(PRESET_META.auto.label, '智能排列');
  assert.equal(PRESET_META.custom.label, '自定义');
});

test('planAuto 单窗口与零窗口直接返回零方案', () => {
  assert.deepEqual(planAuto(0, 1266, 784, DOCK_CHROME), { k: 0, m: 0, top: 0, right: 0 });
  assert.deepEqual(planAuto(1, 1266, 784, DOCK_CHROME), { k: 0, m: 0, top: 0, right: 0 });
});

test('不变量：5 个内置预设 × n=1..12 × 3 种可排区域（FREE_CHROME）', () => {
  const areas = [
    [1266, 784],
    [2532, 1310],
    [2560, 1360],
  ];
  for (const [w, h] of areas) {
    for (const preset of BUILTIN_PRESETS) {
      for (let n = 1; n <= 12; n++) {
        const keys = keysOf(n);
        const primaryVariants = n >= 3 ? [[], ['a3']] : [[]];
        for (const primaryKeys of primaryVariants) {
          const label = `${preset} n=${n} (${w},${h}) primary=[${primaryKeys}]`;
          const res = solvePreset(preset, keys, w, h, FREE_CHROME, primaryKeys);

          // items 顺序 = keys 顺序
          assert.deepEqual(
            res.items.map((it) => it.key),
            keys,
            label,
          );

          // 主位（primary[0] 或 keys[0]）在 auto/top/right 里一定 center 且画面面积最大
          const main = primaryKeys.length > 0 ? primaryKeys[0] : keys[0];
          const mainItem = res.items.find((it) => it.key === main);
          assert.ok(mainItem, label);
          if (preset === 'auto' || preset === 'top' || preset === 'right') {
            assert.equal(mainItem.zone, 'center', label);
            const mainArea = freeView(mainItem.rect);
            const area = mainArea.vw * mainArea.vh;
            for (const it of res.items) {
              const v = freeView(it.rect);
              assert.ok(area >= v.vw * v.vh - 1e-9, `${label} 主位画面面积应最大`);
            }
          }

          // n ≥ 3 时 auto/top/right 的小窗画面宽高比都 ≥ 1.3（横屏）
          if (n >= 3 && (preset === 'auto' || preset === 'top' || preset === 'right')) {
            for (const it of res.items) {
              if (it.zone === 'center') continue;
              const v = freeView(it.rect);
              assert.ok(v.vw / v.vh >= 1.3, `${label} 小窗 ${it.key} 宽高比 ${(v.vw / v.vh).toFixed(3)} < 1.3`);
            }
          }

          // 所有矩形落在 [0,W]×[0,H] 内且宽高 > 0
          for (const it of res.items) {
            const r = it.rect;
            assert.ok(
              r.x >= -1e-9 && r.y >= -1e-9 &&
              r.x + r.w <= w + 1e-9 && r.y + r.h <= h + 1e-9 &&
              r.w > 0 && r.h > 0,
              `${label} 矩形越界 ${JSON.stringify(r)}`,
            );
          }

          // top / right 与各栏窗口数一致：top>0 ⟺ 顶栏有窗，right>0 ⟺ 右栏有窗
          const topCount = res.items.filter((it) => it.zone === 'top').length;
          const rightCount = res.items.filter((it) => it.zone === 'right').length;
          assert.equal(topCount > 0, res.top > 0, label);
          assert.equal(rightCount > 0, res.right > 0, label);
        }
      }
    }
  }
});

test('auto 在 (1266,784)+DOCK_CHROME 下的 (k, m)', () => {
  // 主会话原型算出的表；n=3 / n=4 一开始实现成右侧一列（主位被挤成近正方形），
  // 给「主位比目标窄」加 3 倍罚分后与表一致。
  const expect = {
    2: [1, 0],
    3: [2, 0], // 小容器里主位要保持宽屏：辅窗放顶部一排
    4: [3, 0],
    5: [4, 0],
    6: [3, 2],
    7: [4, 2],
    8: [4, 3],
  };
  for (const [n, [k, m]] of Object.entries(expect)) {
    const plan = planAuto(Number(n), 1266, 784, DOCK_CHROME);
    assert.equal(plan.k, k, `n=${n} 的 k`);
    assert.equal(plan.m, m, `n=${n} 的 m`);
  }
});

test('dual 主区恰好 2 个且第一个是主位（n ≥ 2），单窗口退化 1 列', () => {
  // 无 ★：主位 = keys[0]
  for (let n = 2; n <= 8; n++) {
    const keys = keysOf(n);
    const res = solvePreset('dual', keys, 1266, 784, DOCK_CHROME);
    const centerKeys = res.items.filter((it) => it.zone === 'center').map((it) => it.key);
    assert.deepEqual(centerKeys, ['a1', 'a2'], `n=${n}`);
    assert.equal(res.centerCols, 2, `n=${n}`);
  }
  // ★ a3：主位 = primary[0] = a3，c2 = 第一个不是 a3 的 = a1。
  // items 顺序与 keys 一致；主位占主区第 0 个槽位（双列时在左格，rect.x 更小）。
  const marked = solvePreset('dual', keysOf(5), 1266, 784, DOCK_CHROME, ['a3']);
  const markedCenter = marked.items.filter((it) => it.zone === 'center');
  assert.deepEqual(
    markedCenter.map((it) => it.key).sort(),
    ['a1', 'a3'],
  );
  assert.equal(marked.centerCols, 2);
  const a3Item = markedCenter.find((it) => it.key === 'a3');
  const a1Item = markedCenter.find((it) => it.key === 'a1');
  assert.ok(a3Item.rect.x < a1Item.rect.x, '主位应占主区左侧槽位');
  // 传入 2 个 primaryKeys（且第 2 个不是列表首元素 a1）：应分别落到双主位左右两侧
  const dualPrimary = solvePreset('dual', keysOf(5), 1266, 784, DOCK_CHROME, ['missing', 'a4', 'a3', 'a1']);
  const dualCenter = dualPrimary.items.filter((it) => it.zone === 'center');
  assert.deepEqual(
    dualCenter.map((it) => it.key).sort(),
    ['a3', 'a4'],
  );
  assert.equal(dualPrimary.centerCols, 2);
  const dpMain = dualCenter.find((it) => it.key === 'a4');
  const dpSecond = dualCenter.find((it) => it.key === 'a3');
  assert.ok(dpMain.rect.x < dpSecond.rect.x, '第一主位 a4 应在第二主位 a3 左侧');
  // n=1：退化 1 列
  const single = solvePreset('dual', ['a1'], 1266, 784, DOCK_CHROME);
  assert.deepEqual(single.items.map((it) => it.zone), ['center']);
  assert.equal(single.centerCols, 1);
  assert.equal(single.top, 0);
  assert.equal(single.right, 0);
});

test('grid 全部在 center，宽屏区域 n=4 → 2 列、n=6 → 3 列', () => {
  const areas = [
    [1266, 784],
    [2532, 1310],
    [2560, 1360],
  ];
  for (const [w, h] of areas) {
    for (let n = 1; n <= 12; n++) {
      const res = solvePreset('grid', keysOf(n), w, h, FREE_CHROME);
      assert.deepEqual(
        res.items.map((it) => it.zone),
        Array.from({ length: n }, () => 'center'),
        `n=${n} (${w},${h})`,
      );
      assert.equal(res.top, 0);
      assert.equal(res.right, 0);
    }
    assert.equal(solvePreset('grid', keysOf(4), w, h, FREE_CHROME).centerCols, 2, `n=4 (${w},${h})`);
    assert.equal(solvePreset('grid', keysOf(6), w, h, FREE_CHROME).centerCols, 3, `n=6 (${w},${h})`);
  }
});

test('手算精确断言：top 预设 @ FREE_CHROME 3440×1400（未触上限 588）', () => {
  // 规格公式：top = 34 + 6 + ((3440 − 4·6)/5 − 12) / (16/9)，即顶栏 5 个槽位 → 共 6 个窗口（keys a…f）
  const W = 3440;
  const H = 1400;
  const keys = ['a', 'b', 'c', 'd', 'e', 'f'];
  const res = solvePreset('top', keys, W, H, FREE_CHROME, [], DEFAULT_TARGET);

  const expectedTop = 34 + 6 + ((3440 - 4 * 6) / 5 - 12) / (16 / 9);
  assert.ok(approx(res.top, expectedTop), `top=${res.top} 期望 ${expectedTop}`);
  assert.ok(res.top < MAIN_KEEP ? true : res.top < (1 - MAIN_KEEP) * H + 1e-9, '不应触上限 588');
  assert.equal(res.right, 0);

  const tw = (3440 - 24) / 5;
  const topItems = res.items.filter((it) => it.zone === 'top');
  assert.equal(topItems.length, 5);
  topItems.forEach((it, i) => {
    assertRectIn(it.rect, i * (tw + 6), 0, tw, res.top, 1e-9, `顶栏第 ${i} 个：`);
  });

  const mainItem = res.items.find((it) => it.key === 'a');
  assert.equal(mainItem.zone, 'center');
  assertRectIn(mainItem.rect, 0, res.top + 6, W, H - res.top - 6, 1e-9, '主位：');

  // presetRects 与 solvePreset.items 一致
  assert.deepEqual(presetRects('top', keys, W, H, FREE_CHROME), res.items);
});

test('buildPresetWorkspace：8 槽位主位是第 3 个，顶栏 4 个右栏 3 个', () => {
  const slots = makeSlots(8, [2]); // 第 3 个（acc-3）标 ★
  const ws = buildPresetWorkspace('auto', slots, 'dock-1', '测试组', true, 1266, 784);

  assert.equal(ws.dockId, 'dock-1');
  assert.equal(ws.name, '测试组');
  assert.equal(ws.autoSwap, true);
  assert.deepEqual(
    ws.centerSlots.map((s) => s.accountKey),
    ['acc-3'],
  );
  assert.deepEqual(
    ws.sidebars.top.slots.map((s) => s.accountKey),
    ['acc-1', 'acc-2', 'acc-4', 'acc-5'],
  );
  assert.deepEqual(
    ws.sidebars.right.slots.map((s) => s.accountKey),
    ['acc-6', 'acc-7', 'acc-8'],
  );
  assert.ok(ws.sidebars.top.sizePx > 0);
  assert.ok(ws.sidebars.right.sizePx > 0);
  assert.equal(ws.sidebars.top.title, '顶部栏');
  assert.equal(ws.sidebars.right.title, '右侧边栏');
  assert.equal(ws.sidebars.top.collapsed, false);
  // weights 全等
  assert.ok(ws.sidebars.top.weights.every((x) => approx(x, 0.25)));
  assert.ok(ws.sidebars.right.weights.every((x) => approx(x, 1 / 3)));
  assert.equal(ws.centerCols, 1);
  assert.deepEqual(ws.centerWeights, [1]);

  // 槽位对象原样带入（pid / hwnd / label / isPrimary / alive 不改）
  const byKey = new Map(slots.map((s) => [s.accountKey, s]));
  for (const s of [...ws.centerSlots, ...ws.sidebars.top.slots, ...ws.sidebars.right.slots]) {
    const origin = byKey.get(s.accountKey);
    assert.deepEqual(s, origin);
    assert.equal(s.pid, origin.pid);
    assert.equal(s.hwnd, origin.hwnd);
    assert.equal(s.isPrimary, origin.isPrimary);
    assert.equal(s.alive, origin.alive);
  }

  // solvePreset 对账 + workspaceRects 还原一致（等权 → 与预设几何公式同矩形）
  const res = solvePreset('auto', slots.map((s) => s.accountKey), 1266, 784, DOCK_CHROME, ['acc-3']);
  assert.equal(ws.sidebars.top.sizePx, res.top);
  assert.equal(ws.sidebars.right.sizePx, res.right);
  const rects = workspaceRects(ws, 1266, 784, DOCK_CHROME);
  for (const it of res.items) {
    const r = rects[it.key];
    assertRectIn(r, it.rect.x, it.rect.y, it.rect.w, it.rect.h, 1e-9, `workspaceRects ${it.key}：`);
  }
});

test('workspaceRects 支持左 / 底 / 折叠侧边栏与 centerCols 回退', () => {
  // 6 槽 grid → 四个方向各挪 1 个，左栏改 200、右栏折叠
  let ws = buildInitialWorkspace('grid', makeSlots(6), 'd1', '组', false);
  ws = moveSlotToZone(ws, 1001, 'top');
  ws = moveSlotToZone(ws, 1002, 'left');
  ws = moveSlotToZone(ws, 1003, 'bottom');
  ws = moveSlotToZone(ws, 1004, 'right');
  ws = resizeSidebar(ws, 'left', 200);
  ws = toggleSidebarCollapse(ws, 'right');

  const rects = workspaceRects(ws, 1000, 800, DOCK_CHROME);

  // 折叠的右栏画轨不画槽位
  assert.equal(rects['acc-4'], undefined);

  // 外层竖向：top 180 + split 5 → 中部行 y ∈ [185, 615]（bottom 180 + split 5）
  // 顶栏槽位：标题行 26 + 内边距 4，横向均分
  assertRectIn(rects['acc-1'], 4, 30, 992, 146, 1e-9, '顶栏：');
  // 底栏槽位：y 从 h − 180 + 26 + 4 起
  assertRectIn(rects['acc-3'], 4, 650, 992, 146, 1e-9, '底栏：');
  // 左栏槽位：x 内边距 4，宽 200 − 8，y 从中部行顶 + 标题行 + 内边距起
  assertRectIn(rects['acc-2'], 4, 215, 192, 396, 1e-9, '左栏：');

  // 主区：x ∈ [205, 967]（左 200 + split、右折叠轨 28 + split），y ∈ [185, 615]，2 列均分
  assertRectIn(rects['acc-5'], 210, 190, 373.5, 420, 1e-9, '主区第 1 个：');
  assertRectIn(rects['acc-6'], 588.5, 190, 373.5, 420, 1e-9, '主区第 2 个：');

  // 所有矩形在界内
  for (const [key, r] of Object.entries(rects)) {
    assert.ok(
      r.x >= -1e-9 && r.y >= -1e-9 && r.x + r.w <= 1000 + 1e-9 && r.y + r.h <= 800 + 1e-9 && r.w > 0 && r.h > 0,
      `${key} 越界 ${JSON.stringify(r)}`,
    );
  }

  // centerCols = 0 时按槽数回退（2 → 2 列）
  const bare = {
    dockId: 'd',
    name: 'n',
    autoSwap: false,
    centerSlots: makeSlots(2),
    centerWeights: [1, 1],
    centerCols: 0,
    sidebars: {},
  };
  const bareRects = workspaceRects(bare, 800, 600, FREE_CHROME);
  assertRectIn(bareRects['acc-1'], 0, 0, 397, 600, 1e-9, '回退 2 列左格：');
  assertRectIn(bareRects['acc-2'], 403, 0, 397, 600, 1e-9, '回退 2 列右格：');

  // 侧边栏权重不均时按归一化权重切分
  const weighted = {
    dockId: 'd',
    name: 'n',
    autoSwap: false,
    centerSlots: [makeSlot(1)],
    centerWeights: [1],
    centerCols: 1,
    sidebars: {
      right: {
        side: 'right',
        title: '右侧边栏',
        collapsed: false,
        sizePx: DEFAULT_SIDEBAR_SIZE.right,
        slots: [makeSlot(2), makeSlot(3)],
        weights: [1, 3],
      },
    },
  };
  const wRects = workspaceRects(weighted, 1000, 800, DOCK_CHROME);
  // 右栏 260：x ∈ [1000−260+4, 1000−4]，y ∈ [0+26+4, 800−4]，可分高 (766 − 5) 按 1:3 切
  assertRectIn(wRects['acc-2'], 744, 30, 252, 190.25, 1e-9, '右栏权重 1：');
  assertRectIn(wRects['acc-3'], 744, 225.25, 252, 570.75, 1e-9, '右栏权重 3：');
});
