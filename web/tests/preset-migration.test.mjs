/**
 * 旧模板 → 预设迁移单测。
 *
 * 15 套内置模板精简为 5 套预设 + 自定义后，旧启动组里存的 templateId /
 * composeDsl 要能推断出新预设（不丢排列语义）。
 * Node v24 原生直接 import .ts：node --test tests/preset-migration.test.mjs
 */
import test from "node:test";
import assert from "node:assert/strict";
import { migrateTemplateToPreset } from "../src/components/presetMigration.ts";

test("平铺网格类旧模板（compact-grid / strip-2row）迁移为 grid", () => {
  assert.equal(migrateTemplateToPreset("compact-grid"), "grid");
  assert.equal(migrateTemplateToPreset("strip-2row"), "grid");
});

test("自定义模板前缀（custom-）迁移为 custom", () => {
  assert.equal(migrateTemplateToPreset("custom-m5x2g1"), "custom");
  assert.equal(migrateTemplateToPreset("custom-abc"), "custom");
});

test("其余内置模板（L形 / 单主 / 多主等）迁移为 auto", () => {
  assert.equal(migrateTemplateToPreset("focus-left"), "auto");
  assert.equal(migrateTemplateToPreset("l-top-right"), "auto");
  assert.equal(migrateTemplateToPreset("dual-focus"), "auto");
  assert.equal(migrateTemplateToPreset("center-flank"), "auto");
});

test("空 / 未知输入回退 auto；只有 DSL 没有模板 id 时按 custom 处理", () => {
  assert.equal(migrateTemplateToPreset(undefined), "auto");
  assert.equal(migrateTemplateToPreset(""), "auto");
  assert.equal(migrateTemplateToPreset(null), "auto");
  assert.equal(migrateTemplateToPreset("totally-unknown-tpl"), "auto");
  // 旧「Compose 代码」内联编辑路径只写 DSL、templateId 留空 → 自定义
  assert.equal(migrateTemplateToPreset("", 'Column { Slot(primary = true) }'), "custom");
  assert.equal(migrateTemplateToPreset(null, "Row {}"), "custom");
  // 空 DSL 不算自定义
  assert.equal(migrateTemplateToPreset("", "   "), "auto");
});
