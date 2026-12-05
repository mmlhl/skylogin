/**
 * 容器页（DockContainerApp.vue）用的三段纯逻辑（规格 W2 第 8 节）：
 * 恢复判定 / 视觉顺序 / 按预设重排。不依赖浏览器 API，
 * import 带 .ts 扩展名，Node v24 原生直跑单测。
 */
import { buildPresetWorkspace, type BuiltinPreset } from './presetLayout.ts';
import type { DockSide, DockSlotItem, DockWorkspaceState } from './dockState.ts';

/** buildPresetWorkspace 会用到的侧边栏，按视觉顺序（主区 → 顶 → 右 → 左 → 底） */
const VISUAL_SIDES: readonly DockSide[] = ['top', 'right', 'left', 'bottom'];

/**
 * 第 1 节的恢复条件：preset 为 custom、layoutJson 能解析成 DockWorkspaceState、
 * 且里面槽位的 accountKey 集合与 remoteKeys 的集合完全相同。
 * 任一不满足返回 false；坏 JSON 不抛异常。
 */
export function shouldRestoreLayout(
  preset: string | undefined,
  layoutJson: string | undefined,
  remoteKeys: string[],
): boolean {
  if (preset !== 'custom' || !layoutJson) return false;
  let parsed: unknown;
  try {
    parsed = JSON.parse(layoutJson);
  } catch {
    return false;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return false;
  const state = parsed as Partial<DockWorkspaceState>;
  if (!state || !Array.isArray(state.centerSlots)) return false;

  const keys: string[] = [];
  const collect = (slots: unknown): boolean => {
    if (!Array.isArray(slots)) return false;
    for (const slot of slots) {
      const item = slot as Partial<DockSlotItem> | null;
      if (!item || typeof item.accountKey !== 'string') return false;
      keys.push(item.accountKey);
    }
    return true;
  };
  if (!collect(state.centerSlots)) return false;
  const sidebars = state.sidebars;
  if (sidebars !== undefined && (typeof sidebars !== 'object' || sidebars === null)) return false;
  for (const side of VISUAL_SIDES) {
    const pane = sidebars?.[side];
    if (pane === undefined) continue;
    if (!pane || !collect(pane.slots)) return false;
  }

  const remoteSet = new Set(remoteKeys);
  const savedSet = new Set(keys);
  if (remoteSet.size !== savedSet.size) return false;
  for (const key of savedSet) {
    if (!remoteSet.has(key)) return false;
  }
  return true;
}

/** 当前视觉顺序的槽位：主区 → 顶栏 → 右栏 → 左栏 → 底栏 */
export function visualOrderSlots(state: DockWorkspaceState): DockSlotItem[] {
  const out: DockSlotItem[] = [...state.centerSlots];
  for (const side of VISUAL_SIDES) {
    const pane = state.sidebars[side];
    if (pane) out.push(...pane.slots);
  }
  return out;
}

/**
 * 用「视觉顺序 + 当前主位」按预设重建工作区（容器拉伸重排 / 外部改预设共用）。
 * 主位取当前 centerSlots[0]，没有就取 isPrimary 的那个；重建后 centerSlots[0] 仍是它，
 * 每个槽位的「主区 / 侧边栏」角色不变，侧边栏厚度按新尺寸（w/h = 可排区域）重算。
 * 注意 auto / dual 的顶栏右栏分配随长宽比重算（planAuto 行为）；
 * top / right / grid 的区域归属完全不变。
 */
export function refitWorkspace(
  current: DockWorkspaceState,
  preset: BuiltinPreset,
  w: number,
  h: number,
): DockWorkspaceState {
  const slots = visualOrderSlots(current);
  const main =
    current.centerSlots[0] ?? slots.find((slot) => slot.isPrimary) ?? slots[0];
  const normalized = slots.map((slot) => ({
    ...slot,
    isPrimary: main !== undefined && slot.pid === main.pid,
  }));
  return buildPresetWorkspace(
    preset,
    normalized,
    current.dockId,
    current.name,
    current.autoSwap,
    w,
    h,
  );
}
