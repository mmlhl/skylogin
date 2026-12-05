/**
 * 预设布局黄金样本生成 / 校验脚本。
 *
 * 只依赖 web/src/dock/presetLayout.ts（Node v24 原生 import .ts，无编译步骤）。
 * 样本由前端 solvePreset 求解产出，提交到 internal/win/testdata/preset_golden.json，
 * Go 侧按同一份规格 W1 实现后读它逐条对账，保证两端的求解逐位一致。
 *
 * 生成是纯函数：--check 与生成走同一段 buildCases()，
 * 保证「提交的文件」和「重新生成的内容」逐字节一致。
 *
 * 用法：
 *   node web/tests/preset-golden.mjs              # 生成 internal/win/testdata/preset_golden.json
 *   node web/tests/preset-golden.mjs --out <路径>  # 写到指定路径
 *   node web/tests/preset-golden.mjs --check      # 重新计算并与现有文件比较，不一致退出码 1
 */
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { DOCK_CHROME, FREE_CHROME, solvePreset } from "../src/dock/presetLayout.ts";

/** 提交到仓库里的黄金样本路径（相对本脚本） */
const CANONICAL_PATH = resolve(
  dirname(fileURLToPath(import.meta.url)),
  "../../internal/win/testdata/preset_golden.json",
);

const PRESETS = ["auto", "top", "right", "dual", "grid"];

/** 可排区域配置：[chrome 代号, w, h] */
const CONFIGS = [
  ["dock", 1266, 784],
  ["dock", 2532, 1310],
  ["free", 2560, 1360],
  ["free", 1920, 1040],
  ["free", 3440, 1400],
  ["free", 1100, 1300],
];

/** 数值四舍五入到小数点后 4 位（-0 归成 0） */
function q(v) {
  const r = Math.round(v * 1e4) / 1e4;
  return r === 0 ? 0 : r;
}

/**
 * 构造全部用例（确定性：同版本代码 → 同一份输出）。
 * preset × n=1..12 × 配置 × primaryKeys（n ≥ 3 才加第二组 ["a3"]）。
 */
function buildCases() {
  const cases = [];
  for (const preset of PRESETS) {
    for (let n = 1; n <= 12; n++) {
      const keys = Array.from({ length: n }, (_, i) => `a${i + 1}`);
      const primaryVariants = n >= 3 ? [[], ["a3"]] : [[]];
      for (const [chromeName, w, h] of CONFIGS) {
        for (const primaryKeys of primaryVariants) {
          const chrome = chromeName === "dock" ? DOCK_CHROME : FREE_CHROME;
          const res = solvePreset(preset, keys, w, h, chrome, primaryKeys);
          cases.push({
            preset,
            chrome: chromeName,
            w,
            h,
            keys: [...keys],
            primaryKeys: [...primaryKeys],
            top: q(res.top),
            right: q(res.right),
            centerCols: res.centerCols,
            items: res.items.map((it) => ({
              key: it.key,
              zone: it.zone,
              x: q(it.rect.x),
              y: q(it.rect.y),
              w: q(it.rect.w),
              h: q(it.rect.h),
            })),
          });
        }
      }
    }
  }
  return cases;
}

/** 渲染成提交格式的文本：2 空格缩进 + 末尾换行 */
function renderJSON() {
  return JSON.stringify({ version: 1, cases: buildCases() }, null, 2) + "\n";
}

/* ─────────────── 命令行入口 ─────────────── */

function main() {
  const args = process.argv.slice(2);
  if (args.includes("--check")) {
    if (!existsSync(CANONICAL_PATH)) {
      console.error(`[preset-golden] 找不到 ${CANONICAL_PATH}，先不带参数运行一次生成`);
      process.exit(1);
    }
    const want = renderJSON();
    // 仓库开了换行自动转换，Windows 上检出后是 CRLF；比较前统一成 LF，
    // 否则换台机器 --check 就会误报"不一致"。
    const have = readFileSync(CANONICAL_PATH, "utf8").replace(/\r\n/g, "\n");
    if (have !== want) {
      console.error(`[preset-golden] ${CANONICAL_PATH} 与当前生成结果不一致（前端引擎或样本规则变了）`);
      process.exit(1);
    }
    console.log(`[preset-golden] ${CANONICAL_PATH} 校验通过`);
    return;
  }
  const outIdx = args.indexOf("--out");
  const path = outIdx >= 0 ? resolve(args[outIdx + 1]) : CANONICAL_PATH;
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, renderJSON(), "utf8");
  const count = buildCases().length;
  console.log(`[preset-golden] 已写出 ${path}（${count} 条用例）`);
}

main();
