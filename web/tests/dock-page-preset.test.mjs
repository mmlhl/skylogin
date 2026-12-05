import test from 'node:test';
import assert from 'node:assert/strict';
import {
  shouldRestoreLayout,
  visualOrderSlots,
  refitWorkspace,
} from '../src/dock/dockPresetApply.ts';
import { buildPresetWorkspace } from '../src/dock/presetLayout.ts';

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

function makeSlots(count, primaryIdx = 0) {
  return Array.from({ length: count }, (_, i) => makeSlot(i, { isPrimary: i === primaryIdx }));
}

const BUILTIN_PRESETS = ['auto', 'top', 'right', 'dual', 'grid'];

/** 槽位所在区域类型：center / top / right / left / bottom */
function zoneOf(state, accountKey) {
  if (state.centerSlots.some((s) => s.accountKey === accountKey)) return 'center';
  for (const side of ['top', 'right', 'left', 'bottom']) {
    if (state.sidebars[side]?.slots.some((s) => s.accountKey === accountKey)) return side;
  }
  return null;
}

function assertSameZones(before, after, msg = '', exactSide = true) {
  const keys = before.centerSlots.map((s) => s.accountKey);
  for (const side of ['top', 'right', 'left', 'bottom']) {
    for (const s of before.sidebars[side]?.slots ?? []) keys.push(s.accountKey);
  }
  const roleOf = (state, key) => {
    const zone = zoneOf(state, key);
    return zone === 'center' ? 'center' : 'sidebar';
  };
  for (const key of keys) {
    assert.equal(roleOf(after, key), roleOf(before, key), `${msg} 槽位 ${key} 主区/侧边栏角色改变`);
    if (exactSide) {
      assert.equal(zoneOf(after, key), zoneOf(before, key), `${msg} 槽位 ${key} 区域类型改变`);
    }
  }
}

/* ─────────────── shouldRestoreLayout ─────────────── */

test('shouldRestoreLayout：custom + 可解析 + accountKey 集合相同 → true', () => {
  const slots = makeSlots(3);
  const ws = buildPresetWorkspace('auto', slots, 'dock-1', '容器', true, 1280, 720);
  const saved = JSON.stringify(ws);
  const remoteKeys = slots.map((s) => s.accountKey);
  assert.equal(shouldRestoreLayout('custom', saved, remoteKeys), true);
});

test('shouldRestoreLayout：集合乱序 / 分区不同但集合相同 → true', () => {
  const slots = makeSlots(4);
  const ws = buildPresetWorkspace('auto', slots, 'dock-1', '容器', true, 1600, 900);
  // 人为把主区与顶栏槽位对调（集合不变、结构变了也照样恢复）
  const shuffled = JSON.parse(JSON.stringify(ws));
  shuffled.centerSlots.reverse();
  const saved = JSON.stringify(shuffled);
  const remoteKeys = [...slots.map((s) => s.accountKey)].reverse();
  assert.equal(shouldRestoreLayout('custom', saved, remoteKeys), true);
});

test('shouldRestoreLayout：preset 不是 custom / 缺失 → false', () => {
  const slots = makeSlots(2);
  const ws = buildPresetWorkspace('auto', slots, 'dock-1', '容器', true, 1280, 720);
  const saved = JSON.stringify(ws);
  const remoteKeys = slots.map((s) => s.accountKey);
  for (const preset of ['auto', 'top', 'right', 'dual', 'grid', '', undefined]) {
    assert.equal(shouldRestoreLayout(preset, saved, remoteKeys), false, `preset=${preset}`);
  }
});

test('shouldRestoreLayout：坏 JSON 返回 false 且不抛异常', () => {
  assert.equal(shouldRestoreLayout('custom', '{not-json', ['a']), false);
  assert.equal(shouldRestoreLayout('custom', '', ['a']), false);
  assert.equal(shouldRestoreLayout('custom', undefined, ['a']), false);
  assert.equal(shouldRestoreLayout('custom', '   ', ['a']), false);
});

test('shouldRestoreLayout：accountKey 集合不同（多 / 少 / 换号）→ false', () => {
  const slots = makeSlots(3);
  const ws = buildPresetWorkspace('auto', slots, 'dock-1', '容器', true, 1280, 720);
  const saved = JSON.stringify(ws);
  assert.deepEqual([...ws.centerSlots, ...Object.values(ws.sidebars).flatMap((p) => p.slots)].map((s) => s.accountKey).sort(), ['acc-0', 'acc-1', 'acc-2']);
  assert.equal(shouldRestoreLayout('custom', saved, ['acc-0', 'acc-1']), false);
  assert.equal(shouldRestoreLayout('custom', saved, ['acc-0', 'acc-1', 'acc-2', 'acc-3']), false);
  assert.equal(shouldRestoreLayout('custom', saved, ['acc-0', 'acc-1', 'acc-9']), false);
});

test('shouldRestoreLayout：JSON 不是工作区形状 → false', () => {
  assert.equal(shouldRestoreLayout('custom', '123', ['a']), false);
  assert.equal(shouldRestoreLayout('custom', '"text"', ['a']), false);
  assert.equal(shouldRestoreLayout('custom', '[1,2]', ['a']), false);
  assert.equal(shouldRestoreLayout('custom', '{"foo":1}', ['a']), false);
  assert.equal(shouldRestoreLayout('custom', '{"centerSlots":"x"}', []), false);
});

/* ─────────────── visualOrderSlots ─────────────── */

test('visualOrderSlots：主区 → 顶栏 → 右栏 → 左栏 → 底栏', () => {
  const mk = (key, pid) => ({ pid, hwnd: pid, accountKey: key, label: key, isPrimary: false, alive: true });
  const ws = buildPresetWorkspace('auto', makeSlots(6), 'dock-1', '容器', true, 1600, 900);
  ws.sidebars.left = {
    side: 'left', title: '左侧栏', collapsed: false, sizePx: 200, weights: [1],
    slots: [mk('L1', 71)],
  };
  ws.sidebars.bottom = {
    side: 'bottom', title: '底部栏', collapsed: false, sizePx: 160, weights: [1],
    slots: [mk('B1', 72)],
  };
  const order = visualOrderSlots(ws).map((s) => s.accountKey);
  const centerKeys = ws.centerSlots.map((s) => s.accountKey);
  const topKeys = ws.sidebars.top?.slots.map((s) => s.accountKey) ?? [];
  const rightKeys = ws.sidebars.right?.slots.map((s) => s.accountKey) ?? [];
  assert.deepEqual(order, [...centerKeys, ...topKeys, ...rightKeys, 'L1', 'B1']);
});

test('visualOrderSlots：空侧边栏 / 只有主区', () => {
  const ws = buildPresetWorkspace('grid', makeSlots(3), 'dock-1', '容器', true, 1280, 720);
  assert.equal(ws.sidebars.top, undefined);
  assert.equal(ws.sidebars.right, undefined);
  assert.deepEqual(visualOrderSlots(ws).map((s) => s.accountKey), ['acc-0', 'acc-1', 'acc-2']);
});

/* ─────────────── refitWorkspace ─────────────── */

test('refitWorkspace：重建后 centerSlots[0] 不变、主区/侧栏角色不变（8 槽位 × 5 预设）', () => {
  for (const preset of BUILTIN_PRESETS) {
    const slots = makeSlots(8);
    const before = buildPresetWorkspace(preset, slots, 'dock-1', '容器', true, 1600, 900);
    assert.ok(before.centerSlots.length > 0, `${preset} 主区为空`);
    const after = refitWorkspace(before, preset, 1920, 620);
    assert.equal(
      after.centerSlots[0].accountKey,
      before.centerSlots[0].accountKey,
      `${preset} 主位改变`,
    );
    // 结构固定的预设（top/right/grid）顶右归属不变；
    // auto / dual 的顶右分配按新长宽比重算（引擎行为），只断言主区/侧栏角色
    const exactSide = preset === 'top' || preset === 'right' || preset === 'grid';
    assertSameZones(before, after, `[${preset}]`, exactSide);
    assert.equal(after.dockId, before.dockId);
    assert.equal(after.name, before.name);
    assert.equal(after.autoSwap, before.autoSwap);
    const allKeys = visualOrderSlots(after).map((s) => s.accountKey).sort();
    assert.deepEqual(allKeys, ['acc-0', 'acc-1', 'acc-2', 'acc-3', 'acc-4', 'acc-5', 'acc-6', 'acc-7']);
  }
});

test('refitWorkspace：auto / dual 等比拉伸时顶右归属不变', () => {
  for (const preset of ['auto', 'dual']) {
    const slots = makeSlots(8);
    const before = buildPresetWorkspace(preset, slots, 'dock-1', '容器', true, 1600, 900);
    const after = refitWorkspace(before, preset, 1760, 990);
    assert.equal(after.centerSlots[0].accountKey, before.centerSlots[0].accountKey);
    assertSameZones(before, after, `[${preset} 等比]`, true);
  }
});

test('refitWorkspace：8 槽位 top 预设，sidebars.top.sizePx 随 h 增大而增大', () => {
  const slots = makeSlots(8);
  const small = buildPresetWorkspace('top', slots, 'dock-1', '容器', true, 2560, 500);
  assert.ok(small.sidebars.top, '顶栏应存在');
  // w=2560、7 个顶栏窗的 16:9 精确厚度 ≈ 261.5px；h=500 时被 (1-MAIN_KEEP)·h=210 截住
  assert.ok(Math.abs(small.sidebars.top.sizePx - 210) < 1e-6, `top.sizePx=${small.sidebars.top.sizePx} 应为 210（被上限截住）`);
  const big = refitWorkspace(small, 'top', 2560, 900);
  assert.ok(big.sidebars.top, '重排后顶栏应存在');
  assert.ok(
    big.sidebars.top.sizePx > small.sidebars.top.sizePx,
    `top.sizePx 未随 h 增大：${big.sidebars.top.sizePx} <= ${small.sidebars.top.sizePx}`,
  );
  assertSameZones(small, big, '[top refit]');
  assert.equal(big.centerSlots[0].accountKey, small.centerSlots[0].accountKey);
});

test('refitWorkspace：自动换位后的主位（非 isPrimary 原号）在重排后保持', () => {
  const slots = makeSlots(8);
  const ws = buildPresetWorkspace('dual', slots, 'dock-1', '容器', true, 1600, 900);
  assert.ok(ws.centerSlots.length >= 2, 'dual 预设应有两个主位');
  const [formerMain, newMain] = ws.centerSlots;
  // 模拟自动切主位后的状态：newMain 排第一且 isPrimary
  const swapped = {
    ...ws,
    centerSlots: [
      { ...newMain, isPrimary: true },
      { ...formerMain, isPrimary: false },
      ...ws.centerSlots.slice(2),
    ],
  };
  const after = refitWorkspace(swapped, 'dual', 1920, 760);
  assert.equal(after.centerSlots[0].accountKey, newMain.accountKey);
  assert.equal(after.centerSlots[0].isPrimary, true);
  assert.equal(after.centerSlots.find((s) => s.accountKey === formerMain.accountKey)?.isPrimary, false);
  assertSameZones(swapped, after, '[dual swap refit]');
});

test('refitWorkspace：空工作区重建不抛异常', () => {
  const empty = buildPresetWorkspace('auto', [], 'dock-1', '容器', true, 1280, 720);
  const after = refitWorkspace(empty, 'auto', 1280, 720);
  assert.equal(after.centerSlots.length, 0);
  assert.equal(after.dockId, 'dock-1');
});
