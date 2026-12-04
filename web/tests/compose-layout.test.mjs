/**
 * Compose 布局引擎单测。
 *
 * Node v24 可原生直接 import .ts 文件，因此这里不需要任何编译步骤：
 *   node tests/compose-layout.test.mjs
 */
import test from "node:test";
import assert from "node:assert/strict";
import {
  BUILTIN_TEMPLATES,
  parseComposeDSL,
  formatComposeDSL,
  solveComposeLayout,
  solveDocksLayout,
  encodeTemplateShare,
  decodeTemplateShare,
  updateComposeSplitWeight,
} from "../src/layout/composeLayout.ts";

/** 造 N 个测试账号 */
const accounts = (n) =>
  Array.from({ length: n }, (_, i) => ({ accountKey: `acc${i + 1}`, name: `号${i + 1}` }));

/** 1080p 工作区 */
const WORK = { x: 0, y: 0, w: 1920, h: 1040 };

/** 判断两组矩形是否重叠（外框口径） */
function overlap(a, b) {
  return (
    a.outerX < b.outerX + b.outerW &&
    b.outerX < a.outerX + a.outerW &&
    a.outerY < b.outerY + b.outerH &&
    b.outerY < a.outerY + a.outerH
  );
}

/** 通用校验：无重叠、不越界 */
function assertSane(windows, work = WORK) {
  for (let i = 0; i < windows.length; i++) {
    const w = windows[i];
    assert.ok(w.outerW > 0 && w.outerH > 0, `窗口 ${w.accountKey} 尺寸必须为正`);
    assert.ok(w.outerX >= work.x - 0.5, `窗口 ${w.accountKey} 越左界`);
    assert.ok(w.outerY >= work.y - 0.5, `窗口 ${w.accountKey} 越上界`);
    assert.ok(
      w.outerX + w.outerW <= work.x + work.w + 0.5,
      `窗口 ${w.accountKey} 越右界：${w.outerX + w.outerW} > ${work.x + work.w}`,
    );
    assert.ok(
      w.outerY + w.outerH <= work.y + work.h + 0.5,
      `窗口 ${w.accountKey} 越下界：${w.outerY + w.outerH} > ${work.y + work.h}`,
    );
    for (let j = i + 1; j < windows.length; j++) {
      assert.ok(!overlap(w, windows[j]), `窗口 ${w.accountKey} 与 ${windows[j].accountKey} 重叠`);
    }
  }
}

/* ─────────────── 内置模板 × 各种账号数 ─────────────── */

for (const tpl of BUILTIN_TEMPLATES) {
  for (const n of [1, 2, 3, 4, 6, 8, 9]) {
    test(`内置模板 ${tpl.id} 在 ${n} 个账号下求解合理`, () => {
      const r = solveComposeLayout({ dsl: tpl.dsl, accounts: accounts(n), workArea: WORK });
      assert.equal(r.windows.length, n, "每个账号都应分到一个窗口");
      assertSane(r.windows);
    });
  }
}

test("focus-left：2 个账号时 Slot 与 Grid 紧贴无大黑缝", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "focus-left").dsl,
    accounts: accounts(2),
    workArea: WORK,
  });
  assert.equal(r.windows.length, 2);
  assertSane(r.windows);
  const slot = r.windows.find((w) => w.isPrimary);
  const other = r.windows.find((w) => !w.isPrimary);
  assert.ok(slot, "主位窗口应存在");
  // 主位在左、辅位紧贴其右：水平间距 = 辅位外框左缘 - 主位外框右缘，应 ≤ gap+2
  const hDist = other.outerX - (slot.outerX + slot.outerW);
  assert.ok(
    hDist >= -2 && hDist <= 8,
    `Slot 与 Grid 间距应紧贴（实测 ${hDist}px）`,
  );
});

test("dual-focus：2 个账号时 Grid(rest) 折叠不占空间", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "dual-focus").dsl,
    accounts: accounts(2),
    workArea: WORK,
  });
  assert.equal(r.windows.length, 2);
  // 两个窗口都应该在双主位（isPrimary）
  assert.ok(r.windows.every((w) => w.isPrimary), "两个账号都应绑定主位 Slot");
  // 双主位应铺满工作区高度（Grid 折叠后主位区域吃满）
  const maxH = Math.max(...r.windows.map((w) => w.outerH));
  assert.ok(
    maxH > WORK.h * 0.9,
    `主位应占据工作区绝大部分高度（实测最大外框高 ${maxH} / ${WORK.h}）`,
  );
});

test("主位优先绑定 primaryKeys 里的账号", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "focus-top").dsl,
    accounts: accounts(3),
    primaryKeys: ["acc2"],
    workArea: WORK,
  });
  const primary = r.windows.find((w) => w.isPrimary);
  assert.ok(primary, "应有主位窗口");
  assert.equal(primary.accountKey, "acc2", "acc2 应占据主位");
});

test("primaryKeys 里不存在的键会被忽略，由前排账号补位", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "focus-top").dsl,
    accounts: accounts(3),
    primaryKeys: ["ghost"],
    workArea: WORK,
  });
  assert.equal(r.windows.length, 3);
  assert.ok(r.windows.some((w) => w.accountKey === "acc1" && w.isPrimary), "acc1 应补到主位");
});

/* ─────────────── DSL 解析 ─────────────── */

test("parseComposeDSL 正常解析嵌套树", () => {
  const r = parseComposeDSL(BUILTIN_TEMPLATES.find((t) => t.id === "dual-focus").dsl);
  assert.equal(r.ok, true);
  if (r.ok) {
    assert.equal(r.root.kind, "Column");
    assert.equal(r.root.children.length, 2);
    assert.equal(r.root.children[0].kind, "Row");
    assert.equal(r.root.children[0].children.length, 2);
  }
});

test("parseComposeDSL 支持 // 与 # 注释", () => {
  const code = [
    "// 顶层注释",
    "Row(gap = 6) { # 行内注释",
    "  Slot(primary = true) // 叶子注释",
    "}",
  ].join("\n");
  const r = parseComposeDSL(code);
  assert.equal(r.ok, true);
});

test("parseComposeDSL 对未知节点报错并给出精确行号", () => {
  const r = parseComposeDSL('Row() {\n  Slot()\n  Stack()\n}');
  assert.equal(r.ok, false);
  if (!r.ok) {
    assert.equal(r.line, 3);
    assert.match(r.error, /Stack/);
  }
});

test("parseComposeDSL 对缺少闭合 } 报错", () => {
  const r = parseComposeDSL("Row() {\n  Slot()");
  assert.equal(r.ok, false);
  if (!r.ok) assert.ok(r.line >= 2, "应指向末尾附近的行");
});

test("parseComposeDSL 拒绝多个根节点", () => {
  const r = parseComposeDSL("Slot()\nSlot()");
  assert.equal(r.ok, false);
});

test("formatComposeDSL 往返：格式化后可再次解析", () => {
  const p1 = parseComposeDSL(BUILTIN_TEMPLATES[2].dsl);
  assert.equal(p1.ok, true);
  if (p1.ok) {
    const code = formatComposeDSL(p1.root);
    const p2 = parseComposeDSL(code);
    assert.equal(p2.ok, true, `格式化产物应能再解析：${code}`);
  }
});

/* ─────────────── 分享码 ─────────────── */

test("encodeTemplateShare / decodeTemplateShare 往返", () => {
  const share = encodeTemplateShare({
    name: "我的摆法",
    tagline: "自定义",
    dsl: 'Column(gap = 4) {\n  Slot(primary = true)\n}',
  });
  assert.ok(share.startsWith("SKY-TPL:"));
  const r = decodeTemplateShare(share);
  assert.equal(r.ok, true);
  if (r.ok) {
    assert.equal(r.template.name, "我的摆法");
    assert.equal(r.template.dsl.includes("Column"), true);
  }
});

test("decodeTemplateShare 兼容直接粘贴原始代码", () => {
  const r = decodeTemplateShare('Grid(gap = 6, slots = "all")');
  assert.equal(r.ok, true);
  if (r.ok) assert.equal(r.template.dsl, 'Grid(gap = 6, slots = "all")');
});

test("decodeTemplateShare 拒绝坏分享码", () => {
  assert.equal(decodeTemplateShare("SKY-TPL:!!!!").ok, false);
  assert.equal(decodeTemplateShare("").ok, false);
});

/* ─────────────── 多容器 ─────────────── */

test("solveDocksLayout 多容器求解不越界", () => {
  const docks = [
    {
      id: "d1",
      name: "主屏",
      monitor: "primary",
      x: 0,
      y: 0,
      w: 1920,
      h: 1080,
      templateId: "focus-left",
      accountKeys: ["acc1", "acc2"],
    },
    {
      id: "d2",
      name: "副屏",
      monitor: "secondary",
      x: 1920,
      y: 0,
      w: 1920,
      h: 1080,
      templateId: "compact-grid",
      accountKeys: ["acc3", "acc4", "acc5", "acc6"],
    },
  ];
  const all = accounts(6);
  const solved = solveDocksLayout(docks, all, { x: 0, y: 0, w: 3840, h: 1080 });
  assert.equal(solved.length, 2);
  assert.equal(solved[0].windows.length, 2);
  assert.equal(solved[1].windows.length, 4);
  solved.forEach((d, i) => {
    assert.equal(d.windows.length, docks[i].accountKeys.length);
    assertSane(
      d.windows,
      d.contentRect,
    );
    // 顶栏 34px + 内边距 8px 预留：窗口不得进入顶栏
    for (const w of d.windows) {
      assert.ok(w.outerY >= d.dock.y + 34, `${d.dock.name} 的窗口侵入顶栏`);
    }
  });
});

/* ─────────────── 反黑缝：Slot 富余让渡给 Grid ─────────────── */

test("Slot 比例富余时同级 Grid 吸收空间（focus-left 2 开紧贴）", () => {
  // 故意给一个很宽的工作区，Slot 按 16:9 吃不满宽度
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "focus-left").dsl,
    accounts: accounts(2),
    workArea: { x: 0, y: 0, w: 2560, h: 900 },
  });
  assertSane(r.windows, { x: 0, y: 0, w: 2560, h: 900 });
  const slot = r.windows.find((w) => w.isPrimary);
  const grid = r.windows.find((w) => !w.isPrimary);
  const hDist = grid.outerX - (slot.outerX + slot.outerW);
  assert.ok(hDist >= -2 && hDist <= 8, `富余应让渡给 Grid，间距实测 ${hDist}px`);
});

test("focus-left 6 开在 2560×1392 下主窗与右列紧贴无大黑缝", () => {
  const work = { x: 0, y: 0, w: 2560, h: 1392 };
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "focus-left").dsl,
    accounts: accounts(6),
    workArea: work,
  });
  assertSane(r.windows, work);
  const slot = r.windows.find((w) => w.isPrimary);
  const rightCol = r.windows.filter((w) => !w.isPrimary);
  const minRightX = Math.min(...rightCol.map((w) => w.outerX));
  const hDist = minRightX - (slot.outerX + slot.outerW);
  assert.ok(hDist >= -2 && hDist <= 8, `focus-left 6 开主窗与右列应紧贴（实测 ${hDist}px）`);
});

test("l-top-right 在 6 开与 8 开下按 share 3:2 分配且主窗与右列紧贴", () => {
  const tpl = BUILTIN_TEMPLATES.find((t) => t.id === "l-top-right").dsl;
  const r6 = solveComposeLayout({ dsl: tpl, accounts: accounts(6), workArea: WORK });
  assertSane(r6.windows);
  const slot6 = r6.windows.find((w) => w.isPrimary);
  const topRow6 = r6.windows.filter((w) => !w.isPrimary && w.outerY < slot6.outerY);
  const rightCol6 = r6.windows.filter((w) => !w.isPrimary && w.outerY >= slot6.outerY - 1);
  assert.equal(topRow6.length, 3, "6 开时顶排应分到 3 个辅窗");
  assert.equal(rightCol6.length, 2, "6 开时右列应分到 2 个辅窗");
  const hDist6 = Math.min(...rightCol6.map((w) => w.outerX)) - (slot6.outerX + slot6.outerW);
  assert.ok(hDist6 >= -2 && hDist6 <= 8, `L形 6 开主窗与右列应紧贴（实测 ${hDist6}px）`);

  const r8 = solveComposeLayout({ dsl: tpl, accounts: accounts(8), workArea: WORK });
  assertSane(r8.windows);
  const slot8 = r8.windows.find((w) => w.isPrimary);
  const topRow8 = r8.windows.filter((w) => !w.isPrimary && w.outerY < slot8.outerY);
  const rightCol8 = r8.windows.filter((w) => !w.isPrimary && w.outerY >= slot8.outerY - 1);
  assert.equal(topRow8.length, 4, "8 开时顶排应分到 4 个辅窗");
  assert.equal(rightCol8.length, 3, "8 开时右列应分到 3 个辅窗");
});

test("center-flank 7 开左右对称 3+1+3", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "center-flank").dsl,
    accounts: accounts(7),
    workArea: WORK,
  });
  assertSane(r.windows);
  const slot = r.windows.find((w) => w.isPrimary);
  const left = r.windows.filter((w) => !w.isPrimary && w.outerX < slot.outerX);
  const right = r.windows.filter((w) => !w.isPrimary && w.outerX > slot.outerX);
  assert.equal(left.length, 3, "左侧翼应有 3 个辅窗");
  assert.equal(right.length, 3, "右侧翼应有 3 个辅窗");
});

test("u-surround 8 开顶排 3 + 左翼 2 + 右翼 2 + 中主 1", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "u-surround").dsl,
    accounts: accounts(8),
    workArea: WORK,
  });
  assertSane(r.windows);
  const slot = r.windows.find((w) => w.isPrimary);
  const top = r.windows.filter((w) => !w.isPrimary && w.outerY < slot.outerY);
  const left = r.windows.filter((w) => !w.isPrimary && w.outerY >= slot.outerY - 1 && w.outerX < slot.outerX);
  const right = r.windows.filter((w) => !w.isPrimary && w.outerY >= slot.outerY - 1 && w.outerX > slot.outerX);
  assert.equal(top.length, 3, "顶排应有 3 个辅窗");
  assert.equal(left.length, 2, "左翼应有 2 个辅窗");
  assert.equal(right.length, 2, "右翼应有 2 个辅窗");
});

/* ─────────────── 铺满容器 / 主辅独立比例 / 拖拽分割线 ─────────────── */

for (const tpl of BUILTIN_TEMPLATES) {
  for (const n of [6, 8]) {
    test(`铺满模式 fill：${tpl.id} 在 ${n} 开下占满工作区 (>=98%)`, () => {
      const r = solveComposeLayout({
        dsl: tpl.dsl,
        accounts: accounts(n),
        workArea: WORK,
        primaryAspect: "16:9",
        auxAspect: "fill",
      });
      assertSane(r.windows);
      const minX = Math.min(...r.windows.map((w) => w.outerX));
      const minY = Math.min(...r.windows.map((w) => w.outerY));
      const maxX = Math.max(...r.windows.map((w) => w.outerX + w.outerW));
      const maxY = Math.max(...r.windows.map((w) => w.outerY + w.outerH));
      assert.ok(maxX - minX >= WORK.w * 0.98, `${tpl.id} ${n}开宽度未铺满`);
      assert.ok(maxY - minY >= WORK.h * 0.98, `${tpl.id} ${n}开高度未铺满`);
    });
  }
}

test("主 16:9 + 辅 1:1 独立比例求解：辅窗为正方形", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "focus-left").dsl,
    accounts: accounts(5),
    workArea: WORK,
    primaryAspect: "16:9",
    auxAspect: "1:1",
    frameInsets: { left: 0, top: 0, right: 0, bottom: 0 },
  });
  assertSane(r.windows);
  const aux = r.windows.filter((w) => !w.isPrimary);
  assert.equal(aux.length, 4);
  for (const w of aux) {
    const ratio = w.w / w.h;
    assert.ok(ratio >= 0.95 && ratio <= 1.05, `辅窗应为 1:1，实测 ${ratio.toFixed(3)}`);
  }
});

test("按数量适配 auxAspect = auto 在 8 开自由网格下占满工作区", () => {
  const r = solveComposeLayout({
    dsl: BUILTIN_TEMPLATES.find((t) => t.id === "compact-grid").dsl,
    accounts: accounts(8),
    workArea: WORK,
    auxAspect: "auto",
  });
  assert.equal(r.windows.length, 8);
  assertSane(r.windows);
  const maxX = Math.max(...r.windows.map((w) => w.outerX + w.outerW));
  const maxY = Math.max(...r.windows.map((w) => w.outerY + w.outerH));
  assert.ok(maxX >= WORK.w * 0.98 && maxY >= WORK.h * 0.98, "8 开 auto 网格应占满工作区");
});

test("splitters 生成与 updateComposeSplitWeight 拖动改权重生效", () => {
  const baseDsl = BUILTIN_TEMPLATES.find((t) => t.id === "l-top-right").dsl;
  const r1 = solveComposeLayout({
    dsl: baseDsl,
    accounts: accounts(8),
    workArea: WORK,
    primaryAspect: "16:9",
    auxAspect: "fill",
  });
  assert.ok(r1.splitters.length >= 2, "L形布局应生成至少 2 条分割线");
  const topSplit = r1.splitters.find((s) => s.axis === "horizontal");
  assert.ok(topSplit, "应有上下分割线");
  const topHBefore = r1.windows[1].outerH;

  const updated = updateComposeSplitWeight(
    baseDsl,
    topSplit.parentPath,
    topSplit.leftIdx,
    topSplit.rightIdx,
    topSplit.leftWeight * 1.6,
    topSplit.rightWeight * 0.7,
  );
  const r2 = solveComposeLayout({
    dsl: updated,
    accounts: accounts(8),
    workArea: WORK,
    primaryAspect: "16:9",
    auxAspect: "fill",
  });
  assert.ok(r2.windows[1].outerH > topHBefore + 20, "拉大顶排权重后顶排应明显变高");
});
