/**
 * 旧模板数据 → 预设（PresetId）迁移。
 *
 * 纯函数、不依赖 Vue，Node 原生可直接跑单测
 * （见 web/tests/preset-migration.test.mjs）。
 *
 * 背景：启动组编辑器原来有 15 套内置模板，现精简为 5 套预设（auto/top/
 * right/dual/grid）+ 自定义。旧数据里存的是 templateId / composeDsl，
 * 这里负责把旧 templateId 推断成等价的新预设：
 *   - compact-grid / strip-2row（平铺网格类）→ "grid"
 *   - 自定义模板 id（`custom-` 前缀，见 ComposeCodeDrawer 保存逻辑）→ "custom"
 *   - 只写了 DSL 没写 templateId（旧内联代码编辑路径）→ "custom"
 *   - 其余（L形 / 单主 / 多主等）→ "auto"（预设引擎按数量自动给出合理排法）
 */
import type { PresetId } from "../dock/presetLayout";

/** 平铺网格类旧模板 id：迁移到 grid 预设后排法基本一致 */
const GRID_TEMPLATE_IDS = new Set(["compact-grid", "strip-2row"]);

/** 自定义模板 id 前缀（composeLayout.saveCustomTemplate / ComposeCodeDrawer 生成） */
const CUSTOM_TEMPLATE_PREFIX = "custom-";

/**
 * 按旧 templateId（可选参考 composeDsl）推断新预设。
 * 任何输入都不抛错：认不出的 id 一律回 "auto"。
 */
export function migrateTemplateToPreset(
  templateId?: string | null,
  composeDsl?: string | null,
): PresetId {
  const id = (templateId ?? "").trim();
  if (GRID_TEMPLATE_IDS.has(id)) return "grid";
  if (id.startsWith(CUSTOM_TEMPLATE_PREFIX)) return "custom";
  // 旧「Compose 代码」内联编辑路径只写 DSL、templateId 留空 —— 当作自定义
  if (!id && composeDsl && composeDsl.trim()) return "custom";
  return "auto";
}
