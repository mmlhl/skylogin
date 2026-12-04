/**
 * Compose 式声明布局引擎。
 *
 * 目标：用一小段 DSL（Row/Column/Slot/Grid）描述「启动组怎么摆窗口」，
 * 再由求解器把账号绑到槽位、在给定工作区内算出每个窗口的精确矩形。
 *
 * 核心设计是「反黑缝」：窗口之间永远只留 gap 像素，绝不出现
 * 「巨大单元格里孤零零居中、四周全是黑底」的观感——
 * 带 aspect 的 Slot 若占不满权重分到的空间，富余部分让渡给同级 Grid 吸收。
 *
 * 本文件不依赖浏览器 API（localStorage 做了安全降级），
 * 因此可以被 Node 原生直接 import 跑单测（tests/compose-layout.test.mjs）。
 */

/** 一个矩形区域（客户区坐标） */
export interface Rect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** 节点属性值：只允许这三种标量 */
export type ComposeProps = Record<string, string | number | boolean>;

/** DSL 解析出的一个节点树 */
export interface ComposeNode {
  kind: "Row" | "Column" | "Slot" | "Grid";
  props: ComposeProps;
  children: ComposeNode[];
  /** 该节点在源码里的 1-based 行号（报错与调试用） */
  line: number;
}

export type ParseResult =
  | { ok: true; root: ComposeNode }
  | { ok: false; error: string; line: number };

/** 模板分类 */
export type TemplateCategoryId = "all" | "cctv" | "single" | "multi" | "grid" | "custom";

export const TEMPLATE_CATEGORIES: { id: TemplateCategoryId; label: string; shortLabel: string }[] = [
  { id: "all", label: "全部", shortLabel: "全部" },
  { id: "cctv", label: "L形 / 监控墙", shortLabel: "L形监控" },
  { id: "single", label: "单主环绕", shortLabel: "单主" },
  { id: "multi", label: "多主联动", shortLabel: "多主" },
  { id: "grid", label: "平铺网格", shortLabel: "平铺" },
  { id: "custom", label: "自定义", shortLabel: "自定义" },
];

/** 一套布局模板：内置或用户自定义 */
export interface ComposeTemplate {
  id: string;
  name: string;
  tagline: string;
  category?: Exclude<TemplateCategoryId, "all">;
  dsl: string;
  supportsAutoSwap: boolean;
  supportsGridOverride: boolean;
  builtin?: boolean;
}

  /** 多容器模式里的一个容器（一块屏幕区域 + 一套模板 + 一批账号） */
export interface DockContainerConfig {
  id: string;
  name: string;
  monitor: "primary" | "secondary" | "custom";
  x: number;
  y: number;
  w: number;
  h: number;
  templateId?: string;
  composeDsl?: string;
  autoSwapFocus?: boolean;
  primaryAspect?: string;
  auxAspect?: string;
  primaryKeys?: string[];
  /** 分给这个容器的账号键；空 = 不排 */
  accountKeys: string[];
}

/** 区域分割线（用于画布上直接拖拽调整相邻区域权重） */
export interface LayoutSplitter {
  id: string;
  axis: "vertical" | "horizontal";
  x: number;
  y: number;
  w: number;
  h: number;
  parentPath: number[];
  leftIdx: number;
  rightIdx: number;
  leftWeight: number;
  rightWeight: number;
  leftPx: number;
  rightPx: number;
}

/** 求解出的单个窗口矩形：客户区 + 含边框的外框 */
export interface SolvedWindowRect {
  accountKey: string;
  index: number;
  x: number;
  y: number;
  w: number;
  h: number;
  outerX: number;
  outerY: number;
  outerW: number;
  outerH: number;
  isPrimary: boolean;
  slotLabel: string;
}

/** 一个容器求解后的完整结果 */
export interface SolvedDock {
  dock: DockContainerConfig;
  /** 容器整体外框 */
  outerRect: Rect;
  /** 扣掉顶栏与内边距后真正摆窗口的区域 */
  contentRect: Rect;
  windows: SolvedWindowRect[];
}

/** 求解入参 */
export interface SolveComposeOptions {
  dsl: string;
  accounts: { accountKey: string; name?: string }[];
  primaryKeys?: string[];
  workArea: Rect;
  colsOverride?: number;
  rowsOverride?: number;
  aspectOverride?: string;
  /** 主位 Slot 比例："16:9" | "16:10" | "4:3" | "1:1" | "fill" */
  primaryAspect?: string;
  /** 辅位 Grid 比例："fill" | "auto" | "1:1" | "4:3" | "16:9" | "16:10" */
  auxAspect?: string;
  /** 窗口外框比客户区多出来的尺寸（标题栏等），默认 { 4, 28, 4, 4 } */
  frameInsets?: { left: number; top: number; right: number; bottom: number };
}
export interface SolveComposeResult {
  windows: SolvedWindowRect[];
  splitters: LayoutSplitter[];
  /** 解析失败回退内置模板时会带上原因 */
  error?: string;
}

/** 默认外框：标题栏在顶上 28px，四周留 4px 边 */
export const DEFAULT_FRAME_INSETS = {
  left: 4,
  top: 28,
  right: 4,
  bottom: 4,
} as const;

/** 允许的节点名（其它一律语法错误） */
const NODE_KINDS = ["Row", "Column", "Slot", "Grid"] as const;
type NodeKind = (typeof NODE_KINDS)[number];

/* ────────────────────────────── 内置模板（15 套） ────────────────────────────── */

/** 多开弹窗快捷精选 ID（6 套高频代表） */
export const QUICK_MULTI_TEMPLATE_IDS = [
  "compact-grid",
  "focus-left",
  "focus-bottom",
  "l-top-right",
  "center-flank",
  "dual-focus",
] as const;

/** 内置 15 套精选模板，覆盖 L形监控墙 / 单主环绕 / 多主联动 / 平铺网格 */
export const BUILTIN_TEMPLATES: ComposeTemplate[] = [
  /* ── L形 / 监控墙 (cctv) ── */
  {
    id: "l-top-right",
    name: "L形 · 上排右列",
    tagline: "顶排横铺小窗 + 右侧竖列辅窗，左下主位大屏",
    category: "cctv",
    dsl: `Column(gap = 6) {
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
  Row(weight = 2.6, gap = 6) {
    Slot(primary = true, weight = 2.5, aspect = "16:9")
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
  }
}`,
    supportsAutoSwap: true,
    supportsGridOverride: false,
    builtin: true,
  },
  {
    id: "l-right-bottom",
    name: "L形 · 右列下排",
    tagline: "左上主位大屏 + 右侧竖列 + 底部横排监控带",
    category: "cctv",
    dsl: `Column(gap = 6) {
  Row(weight = 2.6, gap = 6) {
    Slot(primary = true, weight = 2.5, aspect = "16:9")
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
  }
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: false,
    builtin: true,
  },
  {
    id: "l-top-left",
    name: "L形 · 上排左列",
    tagline: "顶排横铺 + 左侧竖列辅窗，右下主位大屏",
    category: "cctv",
    dsl: `Column(gap = 6) {
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
  Row(weight = 2.6, gap = 6) {
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
    Slot(primary = true, weight = 2.5, aspect = "16:9")
  }
}`,
    supportsAutoSwap: true,
    supportsGridOverride: false,
    builtin: true,
  },
  {
    id: "center-flank",
    name: "中主双翼",
    tagline: "居中大主窗，左右对称各挂一列监控辅窗",
    category: "cctv",
    dsl: `Row(gap = 6) {
  Grid(weight = 1, cols = 1, share = 1, aspect = "fill", slots = "rest")
  Slot(primary = true, weight = 2.6, aspect = "16:9")
  Grid(weight = 1, cols = 1, share = 1, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: false,
    builtin: true,
  },
  {
    id: "u-surround",
    name: "U形 · 顶排双翼",
    tagline: "顶排横带 + 左右双翼环绕中间主位大窗",
    category: "cctv",
    dsl: `Column(gap = 6) {
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
  Row(weight = 2.6, gap = 6) {
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
    Slot(primary = true, weight = 2.5, aspect = "16:9")
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
  }
}`,
    supportsAutoSwap: true,
    supportsGridOverride: false,
    builtin: true,
  },

  /* ── 单主环绕 (single) ── */
  {
    id: "focus-left",
    name: "左主右列",
    tagline: "左侧大主窗带小号，右侧紧凑辅窗列",
    category: "single",
    dsl: `Row(gap = 6) {
  Slot(primary = true, weight = 2.5, aspect = "16:9")
  Grid(weight = 1, cols = 1, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: true,
    builtin: true,
  },
  {
    id: "focus-right",
    name: "右主左列",
    tagline: "左侧紧凑辅窗列，右侧大主窗带小号",
    category: "single",
    dsl: `Row(gap = 6) {
  Grid(weight = 1, cols = 1, aspect = "fill", slots = "rest")
  Slot(primary = true, weight = 2.5, aspect = "16:9")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: true,
    builtin: true,
  },
  {
    id: "focus-top",
    name: "上主下排",
    tagline: "上方宽主窗带小号，下方一行辅窗横铺",
    category: "single",
    dsl: `Column(gap = 6) {
  Slot(primary = true, weight = 2.6, aspect = "16:9")
  Grid(weight = 1, rows = 1, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: true,
    builtin: true,
  },
  {
    id: "focus-bottom",
    name: "上排下主",
    tagline: "顶部一排小窗监控，下方主位大窗游玩",
    category: "single",
    dsl: `Column(gap = 6) {
  Grid(weight = 1, rows = 1, aspect = "fill", slots = "rest")
  Slot(primary = true, weight = 2.6, aspect = "16:9")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: true,
    builtin: true,
  },
  {
    id: "focus-left-2col",
    name: "左主右双列",
    tagline: "左侧大主窗，右侧双列矩阵适合 6~9 开",
    category: "single",
    dsl: `Row(gap = 6) {
  Slot(primary = true, weight = 1.9, aspect = "16:9")
  Grid(weight = 1, cols = 2, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: true,
    builtin: true,
  },

  /* ── 多主联动 (multi) ── */
  {
    id: "dual-focus",
    name: "双主下排",
    tagline: "上方双大主窗联动两个大号，下方辅窗横排",
    category: "multi",
    dsl: `Column(gap = 6) {
  Row(weight = 2, gap = 6) {
    Slot(primary = true, weight = 1, aspect = "16:9")
    Slot(primary = true, weight = 1, aspect = "16:9")
  }
  Grid(weight = 1, rows = 1, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: true,
    builtin: true,
  },
  {
    id: "dual-left-stack",
    name: "左双主右辅",
    tagline: "左侧上下双主窗，右侧紧凑辅窗区域",
    category: "multi",
    dsl: `Row(gap = 6) {
  Column(weight = 1.6, gap = 6) {
    Slot(primary = true, weight = 1, aspect = "16:9")
    Slot(primary = true, weight = 1, aspect = "16:9")
  }
  Grid(weight = 1, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: true,
    builtin: true,
  },
  {
    id: "triple-focus",
    name: "三主监控",
    tagline: "左大主窗 + 中双主窗 + 右侧辅窗竖列",
    category: "multi",
    dsl: `Row(gap = 6) {
  Slot(primary = true, weight = 2.1, aspect = "16:9")
  Column(weight = 1.2, gap = 6) {
    Slot(primary = true, weight = 1, aspect = "16:9")
    Slot(primary = true, weight = 1, aspect = "16:9")
  }
  Grid(weight = 1, cols = 1, aspect = "fill", slots = "rest")
}`,
    supportsAutoSwap: true,
    supportsGridOverride: false,
    builtin: true,
  },

  /* ── 平铺网格 (grid) ── */
  {
    id: "compact-grid",
    name: "紧凑平铺",
    tagline: "全员等大紧贴铺满，支持行列与比例调节",
    category: "grid",
    dsl: `Grid(gap = 6, cols = 0, rows = 0, aspect = "fill", slots = "all")`,
    supportsAutoSwap: false,
    supportsGridOverride: true,
    builtin: true,
  },
  {
    id: "strip-2row",
    name: "双排监控带",
    tagline: "固定两排等大横向平铺，适合 4~10 开值守",
    category: "grid",
    dsl: `Grid(gap = 6, rows = 2, aspect = "fill", slots = "all")`,
    supportsAutoSwap: false,
    supportsGridOverride: true,
    builtin: true,
  },
];

/* ────────────────────────────── DSL 解析 ────────────────────────────── */

/** 去掉一行里的注释（// 或 #，字符串字面量里的不算） */
function stripComment(line: string): string {
  let inStr = false;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (ch === '"' || ch === "'") {
      // 两个连续引号是转义引号，跳过
      if (inStr && line[i + 1] === ch) i++;
      else inStr = !inStr;
    } else if (!inStr && ch === "/" && line[i + 1] === "/") {
      return line.slice(0, i);
    } else if (!inStr && ch === "#") {
      return line.slice(0, i);
    }
  }
  return line;
}

/** 解析属性串：key = value 用逗号分隔；value 支持数字 / 布尔 / 引号字符串 / 裸标识 */
function parseProps(src: string, lineNo: number): { props: ComposeProps; error: string | null } {
  const props: ComposeProps = {};
  if (!src.trim()) return { props, error: null };
  // 按逗号切（属性值里不允许出现逗号，简单可靠）
  const parts = src.split(",");
  for (const part of parts) {
    const seg = part.trim();
    if (!seg) continue;
    const eq = seg.indexOf("=");
    if (eq < 0)
      return { props, error: `第 ${lineNo} 行：属性「${seg}」缺少 = 号` };
    const key = seg.slice(0, eq).trim();
    let raw = seg.slice(eq + 1).trim();
    if (!key || /[^A-Za-z0-9_]/.test(key))
      return { props, error: `第 ${lineNo} 行：属性名「${key}」不合法` };
    if (!raw) return { props, error: `第 ${lineNo} 行：属性「${key}」缺少值` };
    let value: string | number | boolean;
    if (
      (raw.startsWith('"') && raw.endsWith('"') && raw.length >= 2) ||
      (raw.startsWith("'") && raw.endsWith("'") && raw.length >= 2)
    ) {
      value = raw.slice(1, -1);
    } else if (raw === "true" || raw === "false") {
      value = raw === "true";
    } else if (/^-?\d+(\.\d+)?$/.test(raw)) {
      value = Number(raw);
    } else if (/^[A-Za-z][A-Za-z0-9_:\-]*$/.test(raw)) {
      // 裸标识（如 aspect = auto）按字符串收
      value = raw;
    } else {
      return { props, error: `第 ${lineNo} 行：属性「${key}」的值「${raw}」不合法` };
    }
    props[key] = value;
  }
  return { props, error: null };
}

/**
 * 解析 Compose DSL。
 * 语法：`节点名(key = value, ...) { 子节点 }`，叶子节点可省略大括号；
 * 支持 // 与 # 单行注释。出错时返回中文提示与精确 1-based 行号。
 */
export function parseComposeDSL(code: string): ParseResult {
  const lines = code.split(/\r?\n/);
  // 解析栈：每层是「已打开、等待子节点的节点」
  const stack: ComposeNode[] = [];
  let root: ComposeNode | null = null;

  for (let i = 0; i < lines.length; i++) {
    const lineNo = i + 1;
    const line = stripComment(lines[i]).trim();
    if (!line) continue;

    if (line === "}") {
      if (!stack.length)
        return { ok: false, error: `第 ${lineNo} 行：多余的 }（没有未闭合的节点）`, line: lineNo };
      stack.pop();
      continue;
    }

    // 匹配 `Name(props)` 或 `Name(props) {`
    const m = /^([A-Za-z][A-Za-z0-9_]*)\s*\(([\s\S]*)\)\s*(\{)?\s*$/.exec(line);
    if (!m)
      return {
        ok: false,
        error: `第 ${lineNo} 行：无法识别的语法「${line}」`,
        line: lineNo,
      };
    const name = m[1];
    if (!(NODE_KINDS as readonly string[]).includes(name))
      return {
        ok: false,
        error: `第 ${lineNo} 行：未知节点「${name}」（只允许 Row / Column / Slot / Grid）`,
        line: lineNo,
      };
    const { props, error } = parseProps(m[2], lineNo);
    if (error) return { ok: false, error, line: lineNo };
    const hasBlock = !!m[3];
    // 容器节点必须有块；Slot / Grid 一般是叶子，但写成带空块也允许
    if (!hasBlock && (name === "Row" || name === "Column"))
      return {
        ok: false,
        error: `第 ${lineNo} 行：${name} 是容器节点，必须带 { ... } 块`,
        line: lineNo,
      };
    const node: ComposeNode = { kind: name as NodeKind, props, children: [], line: lineNo };
    if (stack.length) stack[stack.length - 1].children.push(node);
    else if (root)
      return {
        ok: false,
        error: `第 ${lineNo} 行：只允许一个根节点`,
        line: lineNo,
      };
    else root = node;
    if (hasBlock) stack.push(node);
  }

  if (stack.length) {
    const open = stack[stack.length - 1];
    return {
      ok: false,
      error: `第 ${lines.length} 行：节点 ${open.kind}（第 ${open.line} 行）缺少闭合 }`,
      line: lines.length,
    };
  }
  if (!root) return { ok: false, error: "内容为空：至少需要一个节点", line: 1 };
  return { ok: true, root };
}

/** 把节点树格式化回 DSL 源码（属性按 key 排序，保证输出稳定） */
export function formatComposeDSL(node: ComposeNode): string {
  const render = (n: ComposeNode, indent: string): string => {
    const keys = Object.keys(n.props);
    const props = keys
      .map((k) => {
        const v = n.props[k];
        return typeof v === "string" ? `${k} = "${v}"` : `${k} = ${v}`;
      })
      .join(", ");
    const head = `${n.kind}(${props})`;
    if (!n.children.length) return `${indent}${head}`;
    const inner = n.children.map((c) => render(c, indent + "  ")).join("\n");
    return `${indent}${head} {\n${inner}\n${indent}}`;
  };
  return render(node, "");
}

/* ────────────────────────────── 求解器 ────────────────────────────── */

interface AssignedSlot {
  node: ComposeNode;
  /** 该节点收到的账号（Grid 可能多个） */
  accounts: { accountKey: string }[];
}

/** 深度优先收集节点及绑定账号 */
function collectAssignments(
  node: ComposeNode,
  accounts: { accountKey: string }[],
  primaryKeys: string[],
): AssignedSlot[] {
  const out: AssignedSlot[] = [];
  const used = new Set<string>();

  // 1) 先收集所有 Slot 节点
  const slots: ComposeNode[] = [];
  const walk = (n: ComposeNode) => {
    if (n.kind === "Slot") slots.push(n);
    n.children.forEach(walk);
  };
  walk(node);

  // 2) 主位账号：primaryKeys 里真实存在的按顺序进主位 Slot
  const primary = primaryKeys
    .filter((k) => accounts.some((a) => a.accountKey === k))
    .map((k) => ({ accountKey: k }));
  const bindList: { node: ComposeNode; account: { accountKey: string } | null }[] =
    slots.map((node) => ({ node, account: null as { accountKey: string } | null }));
  let pi = 0;
  for (const b of bindList) {
    if (b.node.props.primary === true && pi < primary.length) {
      b.account = primary[pi++];
      used.add(b.account.accountKey);
    }
  }
  // 3) 不足的由剩余前排账号补齐
  let ai = 0;
  for (const b of bindList) {
    if (b.account) continue;
    while (ai < accounts.length && used.has(accounts[ai].accountKey)) ai++;
    if (ai < accounts.length) {
      b.account = accounts[ai++];
      used.add(b.account.accountKey);
    }
  }
  for (const b of bindList)
    if (b.account) out.push({ node: b.node, accounts: [b.account] });

  // 4) 剩余账号按序分给 Grid（slots = "all" 的 Grid 在没有任何 Slot 绑定时拿全部账号）
  const rest = accounts.filter((a) => !used.has(a.accountKey));
  const grids: ComposeNode[] = [];
  const walkGrid = (n: ComposeNode) => {
    if (n.kind === "Grid") grids.push(n);
    n.children.forEach(walkGrid);
  };
  walkGrid(node);
  if (grids.length) {
    // 每个 Grid 按 share 比例分配剩余账号；"all" 且无 Slot 绑定时拿全部
    const allMode = grids.some((g) => g.props.slots === "all") && out.length === 0;
    const pool = allMode ? accounts : rest;
    if (pool.length > 0) {
      const shares = grids.map((g) =>
        typeof g.props.share === "number" && g.props.share > 0 ? g.props.share : 1,
      );
      const alloc = new Array<number>(grids.length).fill(0);
      if (pool.length < grids.length) {
        // 账号数少于 Grid 数：优先分给 share 更高的 Grid（同分按文档顺序）
        const order = grids
          .map((_, idx) => idx)
          .sort((a, b) => shares[b] - shares[a] || a - b);
        for (let k = 0; k < pool.length; k++) alloc[order[k]] = 1;
      } else {
        // 最大余数法按 share 比例分配，保证每个 Grid 至少 1 个且总数精确相等
        const sumShare = shares.reduce((s, v) => s + v, 0);
        const ideals = shares.map((s) => (pool.length * s) / sumShare);
        const rems = ideals.map((v) => v - Math.floor(v));
        for (let i = 0; i < grids.length; i++) alloc[i] = Math.max(1, Math.floor(ideals[i]));
        let total = alloc.reduce((s, v) => s + v, 0);
        while (total < pool.length) {
          let best = 0;
          for (let i = 1; i < grids.length; i++) if (rems[i] > rems[best]) best = i;
          alloc[best]++;
          rems[best] = -1;
          total++;
        }
        while (total > pool.length) {
          let worst = -1;
          for (let i = 0; i < grids.length; i++) {
            if (alloc[i] > 1 && (worst === -1 || rems[i] < rems[worst])) worst = i;
          }
          if (worst === -1) break;
          alloc[worst]--;
          total--;
        }
      }
      let offset = 0;
      grids.forEach((g, i) => {
        const take = alloc[i];
        if (take > 0) {
          const slice = pool.slice(offset, offset + take);
          offset += slice.length;
          if (slice.length) out.push({ node: g, accounts: slice });
        }
      });
    }
  }
  return out;
}

/** 解析 "16:9" / "auto" 比例串为宽高比（宽 / 高） */
function aspectRatio(raw: unknown): number {
  const s = typeof raw === "string" ? raw : raw == null ? "" : String(raw);
  if (!s || s === "auto") return 16 / 9; // auto 时求解器另行钳制
  const m = /^(\d+(?:\.\d+)?)\s*[:xX]\s*(\d+(?:\.\d+)?)$/.exec(s);
  if (m && Number(m[2]) > 0) return Number(m[1]) / Number(m[2]);
  const n = Number(s);
  return n > 0 ? n : 16 / 9;
}

interface GridParams {
  gap: number;
  cols: number;
  rows: number;
  aspect: string;
  weight: number;
}

function gridParams(node: ComposeNode, opts: SolveComposeOptions): GridParams {
  const num = (v: unknown, d: number) => (typeof v === "number" && v >= 0 ? v : d);
  const aspect =
    typeof opts.auxAspect === "string" && opts.auxAspect
      ? opts.auxAspect
      : typeof opts.aspectOverride === "string" && opts.aspectOverride
        ? opts.aspectOverride
        : typeof node.props.aspect === "string" && node.props.aspect
          ? node.props.aspect
          : "fill";
  return {
    gap: num(node.props.gap, 6),
    cols: typeof opts.colsOverride === "number" && opts.colsOverride > 0 ? opts.colsOverride : num(node.props.cols, 0),
    rows: typeof opts.rowsOverride === "number" && opts.rowsOverride > 0 ? opts.rowsOverride : num(node.props.rows, 0),
    aspect,
    weight: num(node.props.weight, 1),
  };
}

/** 根据拖拽分割线更新 Compose DSL 中对应父容器下两个相邻子节点的 weight */
export function updateComposeSplitWeight(
  dsl: string,
  parentPath: number[],
  leftIdx: number,
  rightIdx: number,
  newLeftWeight: number,
  newRightWeight: number,
): string {
  const parsed = parseComposeDSL(dsl);
  if (!parsed.ok) return dsl;
  let target: ComposeNode | undefined = parsed.root;
  for (const idx of parentPath) {
    target = target?.children[idx];
    if (!target) return dsl;
  }
  const left = target.children[leftIdx];
  const right = target.children[rightIdx];
  if (!left || !right) return dsl;
  const round2 = (v: number) => Math.round(Math.max(0.25, v) * 100) / 100;
  left.props.weight = round2(newLeftWeight);
  right.props.weight = round2(newRightWeight);
  return formatComposeDSL(parsed.root);
}

/** 构造把 n 个窗口均分到 r 行的每行数量数组 */
function buildEvenRowCounts(n: number, r: number): number[] {
  const rows = Math.max(1, Math.min(r, n));
  const base = Math.floor(n / rows);
  const rem = n % rows;
  return Array.from({ length: rows }, (_, i) => (i < rem ? base + 1 : base));
}

/** Grid 求解：fill/auto 模式下 100% 占满容器（尾行自动拉满），固定比例下紧贴矩阵 */
function solveGrid(
  node: ComposeNode,
  region: Rect,
  bound: { accountKey: string }[],
  opts: SolveComposeOptions,
  insets: { left: number; top: number; right: number; bottom: number },
  labelStart: number,
): { windows: SolvedWindowRect[]; packedW: number; packedH: number } {
  const p = gridParams(node, opts);
  const n = bound.length;
  if (n <= 0 || region.w <= 0 || region.h <= 0) return { windows: [], packedW: 0, packedH: 0 };

  const insW = insets.left + insets.right;
  const insH = insets.top + insets.bottom;
  const effAspect = p.aspect || "fill";

  /* ── 占满容器模式（fill / auto）：零黑边、尾行铺满 ── */
  if (effAspect === "fill" || effAspect === "auto") {
    let rowCounts: number[] = [];
    if (p.rows > 0 && p.cols <= 0) {
      rowCounts = buildEvenRowCounts(n, p.rows);
    } else if (p.cols > 0) {
      const rows = Math.ceil(n / p.cols);
      let left = n;
      for (let ri = 0; ri < rows; ri++) {
        const take = Math.min(p.cols, left);
        rowCounts.push(take);
        left -= take;
      }
    } else {
      // 自由网格：按账号数量选择目标单格比例（9+ 偏近 1:1，6~8 偏 4:3，≤5 偏 16:9）
      const targetRatio =
        effAspect === "auto"
          ? n >= 9
            ? 1.15
            : n >= 6
              ? 4 / 3
              : 16 / 9
          : 16 / 9;
      let bestCounts = [n];
      let bestErr = Infinity;
      for (let r = 1; r <= n; r++) {
        const counts = buildEvenRowCounts(n, r);
        const oh = (region.h - (counts.length - 1) * p.gap) / counts.length;
        const maxCols = Math.max(...counts);
        const ow = (region.w - (maxCols - 1) * p.gap) / maxCols;
        if (oh <= insH + 4 || ow <= insW + 4) continue;
        const cellRatio = Math.max(0.1, (ow - insW) / Math.max(1, oh - insH));
        const err = Math.abs(Math.log(cellRatio / targetRatio));
        if (err < bestErr) {
          bestErr = err;
          bestCounts = counts;
        }
      }
      rowCounts = bestCounts;
    }

    const r = rowCounts.length;
    const oh = (region.h - (r - 1) * p.gap) / r;
    const windows: SolvedWindowRect[] = [];
    let idx = 0;
    for (let ri = 0; ri < r; ri++) {
      const rowN = rowCounts[ri];
      const ow = (region.w - (rowN - 1) * p.gap) / rowN;
      const outerY = region.y + ri * (oh + p.gap);
      for (let ci = 0; ci < rowN && idx < n; ci++) {
        const acc = bound[idx];
        const outerX = region.x + ci * (ow + p.gap);
        windows.push({
          accountKey: acc.accountKey,
          index: labelStart + idx,
          x: outerX + insets.left,
          y: outerY + insets.top,
          w: Math.max(1, ow - insW),
          h: Math.max(1, oh - insH),
          outerX,
          outerY,
          outerW: ow,
          outerH: oh,
          isPrimary: false,
          slotLabel: String(labelStart + idx + 1),
        });
        idx++;
      }
    }
    return { windows, packedW: region.w, packedH: region.h };
  }

  /* ── 固定比例模式（1:1 / 4:3 / 16:9 / 16:10） ── */
  const ratio = aspectRatio(effAspect);
  const count = p.cols > 0 && p.rows > 0 ? p.cols * p.rows : n;

  // 候选 (c, r)：cols/rows 都指定时唯一；否则枚举 1..n
  const candidates: { c: number; r: number }[] = [];
  if (p.cols > 0 && p.rows > 0) candidates.push({ c: p.cols, r: p.rows });
  else if (p.cols > 0) {
    const r = Math.ceil(n / p.cols);
    for (let rr = Math.max(1, r - 1); rr <= r + 1; rr++) candidates.push({ c: p.cols, r: rr });
  } else if (p.rows > 0) {
    const c = Math.ceil(n / p.rows);
    for (let cc = Math.max(1, c - 1); cc <= c + 1; cc++) candidates.push({ c: cc, r: p.rows });
  } else {
    for (let c = 1; c <= n; c++) for (let r = 1; r <= n; r++) if (c * r >= n) candidates.push({ c, r });
  }

  // 对每个候选算单窗尺寸，最大化总有效画面面积；面积相近（差 < 0.1%）时
  // 优先空位少、再优先比例更贴近目标
  let best: { c: number; r: number; ow: number; oh: number } | null = null;
  let bestScore = -1;
  let bestEmpty = Infinity;
  let bestRatioDiff = Infinity;
  for (const { c, r } of candidates) {
    if (c * r < count) continue;
    // 每列 / 每行都要各自扣掉一份外框：总宽 = c*ow + (c-1)*gap 才不越界
    const availW = (region.w - (c - 1) * p.gap) / c - insW;
    const availH = (region.h - (r - 1) * p.gap) / r - insH;
    if (availW <= 0 || availH <= 0) continue;
    // 先按高度摊：每行高 = 可用高，再按比例推宽
    let ih = availH;
    let iw = ih * ratio;
    // 宽度放不下就按宽度钳
    const maxIw = availW;
    if (iw > maxIw) {
      iw = maxIw;
      ih = iw / ratio;
    }
    if (iw <= 0 || ih <= 0) continue;
    const score = n * iw * ih;
    const empty = c * r - n;
    const ratioDiff = Math.abs(iw / ih - ratio);
    const better =
      score > bestScore * 1.001 ||
      (score > bestScore * 0.999 && empty < bestEmpty) ||
      (score > bestScore * 0.999 && empty === bestEmpty && ratioDiff < bestRatioDiff);
    if (better) {
      best = { c, r, ow: iw + insW, oh: ih + insH };
      bestScore = score;
      bestEmpty = empty;
      bestRatioDiff = ratioDiff;
    }
  }
  if (!best) return { windows: [], packedW: 0, packedH: 0 };
  const { c, r, ow, oh } = best;

  // 紧密拼装：整个矩阵居中于区域，相邻窗口之间只有 gap
  const totalW = c * ow + (c - 1) * p.gap;
  const totalH = r * oh + (r - 1) * p.gap;
  const originX = region.x + Math.max(0, (region.w - totalW) / 2);
  const originY = region.y + Math.max(0, (region.h - totalH) / 2);

  const windows: SolvedWindowRect[] = [];
  bound.forEach((acc, i) => {
    const col = i % c;
    const row = Math.floor(i / c);
    const outerX = originX + col * (ow + p.gap);
    const outerY = originY + row * (oh + p.gap);
    windows.push({
      accountKey: acc.accountKey,
      index: labelStart + i,
      x: outerX + insets.left,
      y: outerY + insets.top,
      w: ow - insW,
      h: oh - insH,
      outerX,
      outerY,
      outerW: ow,
      outerH: oh,
      isPrimary: false,
      slotLabel: String(labelStart + i + 1),
    });
  });
  return { windows, packedW: totalW, packedH: totalH };
}

interface SolveCtx {
  opts: SolveComposeOptions;
  insets: { left: number; top: number; right: number; bottom: number };
  assign: Map<ComposeNode, { accountKey: string }[]>;
  primaryKeys: Set<string>;
  labelSeq: number;
  splitters: LayoutSplitter[];
}

/**
 * 递归求解一颗节点树在 region 内的摆法。
 * 返回窗口列表；Row/Column 内部做「固定需求 + 权重分剩余」的紧贴拼装，并记录可拖拽分割线。
 */
function solveNode(
  node: ComposeNode,
  region: Rect,
  ctx: SolveCtx,
  path: number[] = [],
): SolvedWindowRect[] {
  const bound = ctx.assign.get(node) ?? [];

  if (node.kind === "Slot") {
    if (!bound.length) return []; // 多余 Slot 不占空间
    const acc = bound[0];
    const i = ctx.labelSeq++;
    const isPrimary =
      node.props.primary === true || ctx.primaryKeys.has(acc.accountKey);
    // Slot 窗口填满分到的区域（外框 = 区域，客户区扣掉 insets）：
    // 比例只参与空间分配，不在这里留黑缝
    return [
      {
        accountKey: acc.accountKey,
        index: i,
        x: region.x + ctx.insets.left,
        y: region.y + ctx.insets.top,
        w: Math.max(1, region.w - ctx.insets.left - ctx.insets.right),
        h: Math.max(1, region.h - ctx.insets.top - ctx.insets.bottom),
        outerX: region.x,
        outerY: region.y,
        outerW: region.w,
        outerH: region.h,
        isPrimary,
        slotLabel: String(i + 1),
      },
    ];
  }

  if (node.kind === "Grid") {
    const res = solveGrid(node, region, bound, ctx.opts, ctx.insets, ctx.labelSeq);
    ctx.labelSeq += res.windows.length;
    return res.windows;
  }

  // Row / Column：主轴分别是 x / y
  const main = node.kind === "Row" ? "x" : "y";
  const gap = typeof node.props.gap === "number" && node.props.gap >= 0 ? node.props.gap : 6;
  const regionMain = main === "x" ? region.w : region.h;
  const regionCross = main === "x" ? region.h : region.w;

  // 每个子节点是否活跃（自己或后代绑到账号）；算出固定需求（Slot 带 aspect 的主轴尺寸）
  type ChildPlan = {
    node: ComposeNode;
    origIdx: number;
    bound: { accountKey: string }[];
    active: boolean;
    flexible: boolean;
    demand: number; // 固定需求（主轴 px），flexible 时为 0
    naturalDemand: number; // Slot 的未钳制自然比例需求
    weight: number;
  };
  /** 节点自身或任意后代是否绑到了账号（决定容器要不要折叠） */
  const hasBound = (n: ComposeNode): boolean =>
    (ctx.assign.get(n)?.length ?? 0) > 0 || n.children.some(hasBound);

  const num = (v: unknown) => (typeof v === "number" && v > 0 ? v : 1);
  const plans: ChildPlan[] = node.children.map((child, origIdx) => {
    const cb = ctx.assign.get(child) ?? [];
    const active = hasBound(child);
    // Slot 有效比例：优先用 opts.primaryAspect / opts.aspectOverride，再回退节点 props.aspect
    const slotAspect =
      child.kind === "Slot"
        ? (ctx.opts.primaryAspect ??
          ctx.opts.aspectOverride ??
          (typeof child.props.aspect === "string" ? child.props.aspect : "16:9"))
        : "";
    // Slot 带非 fill 的比例且活跃 → 固定需求；fill 或 Grid / 容器一律权重弹性分配
    const isFixedSlot =
      child.kind === "Slot" &&
      active &&
      !!slotAspect &&
      slotAspect !== "fill";
    let demand = 0;
    if (isFixedSlot) {
      const auto = slotAspect === "auto";
      let ratio = aspectRatio(slotAspect);
      if (auto) ratio = Math.min(21 / 9, Math.max(4 / 3, ratio));
      const insW = ctx.insets.left + ctx.insets.right;
      const insH = ctx.insets.top + ctx.insets.bottom;
      // 交叉轴贴满、主轴按比例推出来的自然需求
      demand =
        main === "x"
          ? (regionCross - insH) * ratio + insW
          : (regionCross - insW) / ratio + insH;
    }
    return {
      node: child,
      origIdx,
      bound: cb,
      active,
      flexible: !isFixedSlot,
      demand,
      naturalDemand: demand,
      weight: num(child.props.weight),
    };
  });

  const actives = plans.filter((p) => p.active);
  if (!actives.length) return [];
  const gaps = (actives.length - 1) * gap;
  const availMain = Math.max(0, regionMain - gaps);
  const shareBase = actives.reduce((s, p) => s + p.weight, 0);

  // 权重份额上限：Slot 的比例需求超过自己的份额时被钳回，
  // 保证弹性兄弟（Grid）保住自己的空间；低于份额时富余自然让渡给 Grid
  for (const p of actives) {
    const share = (p.weight / shareBase) * availMain;
    if (!p.flexible) p.demand = Math.min(p.demand, share);
    else p.demand = 0;
  }

  const fixedDemand = actives.reduce((s, p) => s + p.demand, 0);
  const remaining = Math.max(0, availMain - fixedDemand);
  const flexWeightSum = actives
    .filter((p) => p.flexible)
    .reduce((s, p) => s + p.weight, 0);

  // 第一遍：初始主轴尺寸
  const sizes = actives.map((p) =>
    p.flexible
      ? flexWeightSum > 0
        ? (p.weight / flexWeightSum) * remaining
        : p.demand
      : p.demand,
  );

  // 第二遍紧贴回补：若既有 Grid 又有非 Grid 兄弟（Slot / 嵌套容器），
  // Grid 实际摆完若没撑满自己分到的主轴宽度/高度，把富余回补给非 Grid 兄弟，消除主辅间大黑缝
  const hasGrid = actives.some((p) => p.node.kind === "Grid");
  const hasNonGrid = actives.some((p) => p.node.kind !== "Grid");
  if (hasGrid && hasNonGrid) {
    let surplus = 0;
    actives.forEach((p, idx) => {
      if (p.node.kind !== "Grid") return;
      const sub: Rect =
        main === "x"
          ? { x: 0, y: region.y, w: sizes[idx], h: region.h }
          : { x: region.x, y: 0, w: region.w, h: sizes[idx] };
      const res = solveGrid(p.node, sub, p.bound, ctx.opts, ctx.insets, ctx.labelSeq);
      const packedMain = Math.ceil(main === "x" ? res.packedW : res.packedH);
      if (packedMain > 0 && packedMain < sizes[idx] - 1) {
        surplus += sizes[idx] - packedMain;
        sizes[idx] = packedMain;
      }
    });

    if (surplus > 0.5) {
      const caps = actives.map((p, idx) =>
        p.node.kind === "Slot" && p.naturalDemand > 0
          ? Math.max(sizes[idx], p.naturalDemand)
          : Infinity,
      );
      let left = surplus;
      for (let round = 0; round < actives.length && left > 0.01; round++) {
        const receivers = actives
          .map((p, idx) => ({ p, idx }))
          .filter(({ p, idx }) => p.node.kind !== "Grid" && sizes[idx] < caps[idx] - 0.01);
        if (!receivers.length) break;
        const wSum = receivers.reduce((s, r) => s + r.p.weight, 0);
        if (wSum <= 0) break;
        let nextLeft = 0;
        for (const { p, idx } of receivers) {
          const add = (p.weight / wSum) * left;
          const room = caps[idx] - sizes[idx];
          if (add > room) {
            sizes[idx] = caps[idx];
            nextLeft += add - room;
          } else {
            sizes[idx] += add;
          }
        }
        left = nextLeft;
      }
    }
  }

  // 依次贴着摆；总占用小于区域时整块居中（消除单边大黑缝）
  const packed = gaps + sizes.reduce((s, v) => s + v, 0);
  let cursor =
    packed < regionMain - 0.5
      ? main === "x"
        ? region.x + Math.max(0, (region.w - packed) / 2)
        : region.y + Math.max(0, (region.h - packed) / 2)
      : main === "x"
        ? region.x
        : region.y;

  const out: SolvedWindowRect[] = [];
  const starts: number[] = [];
  actives.forEach((p, idx) => {
    const size = sizes[idx];
    starts.push(cursor);
    const sub: Rect =
      main === "x"
        ? { x: cursor, y: region.y, w: size, h: region.h }
        : { x: region.x, y: cursor, w: region.w, h: size };
    if (size > 0) out.push(...solveNode(p.node, sub, ctx, [...path, p.origIdx]));
    cursor += size + gap;
  });

  // 在相邻活跃子项之间生成可拖拽分割线
  for (let i = 0; i + 1 < actives.length; i++) {
    const left = actives[i];
    const right = actives[i + 1];
    const splitPos = starts[i] + sizes[i];
    const bar = Math.max(6, gap);
    ctx.splitters.push({
      id: `${path.join("-") || "root"}:${left.origIdx}-${right.origIdx}`,
      axis: main === "x" ? "vertical" : "horizontal",
      x: main === "x" ? splitPos - (bar - gap) / 2 : region.x,
      y: main === "x" ? region.y : splitPos - (bar - gap) / 2,
      w: main === "x" ? bar : region.w,
      h: main === "x" ? region.h : bar,
      parentPath: path,
      leftIdx: left.origIdx,
      rightIdx: right.origIdx,
      leftWeight: left.weight,
      rightWeight: right.weight,
      leftPx: sizes[i],
      rightPx: sizes[i + 1],
    });
  }
  return out;
}

/** 是否在浏览器环境（决定模板持久化走 localStorage 还是内存） */
function hasStorage(): boolean {
  return typeof window !== "undefined" && !!window.localStorage;
}

const TPL_KEY = "skylogin.compose.templates.v1";
/** Node 环境下的内存降级存储 */
const memTemplates: ComposeTemplate[] = [];

function readStore(): ComposeTemplate[] {
  if (!hasStorage()) return memTemplates;
  try {
    const raw = window.localStorage.getItem(TPL_KEY);
    if (!raw) return [];
    const arr = JSON.parse(raw);
    return Array.isArray(arr) ? (arr as ComposeTemplate[]) : [];
  } catch {
    return [];
  }
}

function writeStore(list: ComposeTemplate[]) {
  if (!hasStorage()) {
    // 内存模式：整体替换，保持与 localStorage 同语义
    memTemplates.length = 0;
    memTemplates.push(...list);
    return;
  }
  try {
    window.localStorage.setItem(TPL_KEY, JSON.stringify(list));
  } catch {
    /* 存满 / 隐私模式：静默失败，模板丢失可接受 */
  }
}

/** 读全部自定义模板 */
export function loadCustomTemplates(): ComposeTemplate[] {
  return readStore();
}

/** 保存 / 覆盖一个自定义模板 */
export function saveCustomTemplate(tpl: ComposeTemplate) {
  const list = readStore();
  const at = list.findIndex((t) => t.id === tpl.id);
  if (at >= 0) list[at] = tpl;
  else list.push(tpl);
  writeStore(list);
}

/** 按 id 删除一个自定义模板 */
export function deleteCustomTemplate(id: string) {
  writeStore(readStore().filter((t) => t.id !== id));
}

/** Node 的 Buffer 最小面（只声明用到的方法，避免引入 @types/node） */
interface NodeBufferCtor {
  from(text: string, enc: string): { toString(enc: string): string };
}
function nodeBuffer(): NodeBufferCtor | null {
  const g = globalThis as unknown as { Buffer?: NodeBufferCtor };
  return typeof g.Buffer === "function" ? g.Buffer : null;
}

/** UTF-8 安全的 Base64 编码（浏览器 btoa / Node Buffer 双轨） */
function b64encode(text: string): string {
  const buf = nodeBuffer();
  if (typeof btoa === "function") {
    const bytes = new TextEncoder().encode(text);
    let bin = "";
    bytes.forEach((b) => (bin += String.fromCharCode(b)));
    return btoa(bin);
  }
  if (buf) return buf.from(text, "utf-8").toString("base64");
  throw new Error("当前环境既没有 btoa 也没有 Buffer，无法编码");
}

/** UTF-8 安全的 Base64 解码，失败返回 null */
function b64decode(b64: string): string | null {
  const buf = nodeBuffer();
  try {
    if (typeof atob === "function") {
      const bin = atob(b64);
      const bytes = Uint8Array.from(bin, (ch) => ch.charCodeAt(0));
      return new TextDecoder().decode(bytes);
    }
    if (buf) return buf.from(b64, "base64").toString("utf-8");
    return null;
  } catch {
    return null;
  }
}

export type TemplateShareInput = { name: string; tagline?: string; dsl: string };

/** 生成 `SKY-TPL:` + UTF-8 Base64 的分享码 */
export function encodeTemplateShare(tpl: TemplateShareInput): string {
  const payload = JSON.stringify({ name: tpl.name, tagline: tpl.tagline ?? "", dsl: tpl.dsl });
  return "SKY-TPL:" + b64encode(payload);
}

export type DecodeShareResult =
  | { ok: true; template: { name: string; tagline: string; dsl: string } }
  | { ok: false; error: string };

/**
 * 解析分享码；同时兼容直接粘贴原始 Compose 代码——
 * 不是 SKY-TPL: 前缀就当源码收，能被解析器读明白即可。
 */
export function decodeTemplateShare(text: string): DecodeShareResult {
  const raw = text.trim();
  if (!raw) return { ok: false, error: "内容为空" };
  if (raw.startsWith("SKY-TPL:")) {
    const json = b64decode(raw.slice(8).trim());
    if (json == null) return { ok: false, error: "分享码不是合法的 Base64" };
    try {
      const obj = JSON.parse(json) as { name?: string; tagline?: string; dsl?: string };
      if (!obj.dsl || typeof obj.dsl !== "string")
        return { ok: false, error: "分享码里没有布局代码" };
      return {
        ok: true,
        template: {
          name: obj.name || "导入的模板",
          tagline: obj.tagline || "",
          dsl: obj.dsl,
        },
      };
    } catch {
      return { ok: false, error: "分享码内容损坏（JSON 解析失败）" };
    }
  }
  // 直接粘贴的原始代码
  const check = parseComposeDSL(raw);
  if (!check.ok) return { ok: false, error: check.error };
  return { ok: true, template: { name: "导入的模板", tagline: "", dsl: raw } };
}

/**
 * 核心求解：DSL + 账号列表 + 工作区 → 每个窗口的精确矩形。
 * DSL 解析失败时回退内置第一套模板（紧凑平铺），并带 error 说明。
 */
export function solveComposeLayout(opts: SolveComposeOptions): SolveComposeResult {
  const insets = opts.frameInsets ?? {
    left: DEFAULT_FRAME_INSETS.left,
    top: DEFAULT_FRAME_INSETS.top,
    right: DEFAULT_FRAME_INSETS.right,
    bottom: DEFAULT_FRAME_INSETS.bottom,
  };
  let parsed = parseComposeDSL(opts.dsl);
  let error: string | undefined;
  if (!parsed.ok) {
    error = `布局代码解析失败已回退内置模板：${parsed.error}`;
    parsed = parseComposeDSL(BUILTIN_TEMPLATES[0].dsl);
    if (!parsed.ok) return { windows: [], splitters: [], error: "内置模板损坏" };
  }

  const pk = opts.primaryKeys ?? [];
  const assignList = collectAssignments(parsed.root, opts.accounts, pk);
  const ctx: SolveCtx = {
    opts,
    insets,
    assign: new Map(assignList.map((a) => [a.node, a.accounts])),
    primaryKeys: new Set(pk),
    labelSeq: 0,
    splitters: [],
  };
  const windows = solveNode(parsed.root, { ...opts.workArea }, ctx, []);
  return { windows, splitters: ctx.splitters, error };
}

/**
 * 多容器求解：每个容器预留顶栏 34px、内边距 8px，
 * 在各自 contentRect 里独立求解分配给它的账号。
 */
export function solveDocksLayout(
  docks: DockContainerConfig[],
  accounts: { accountKey: string; name?: string }[],
  workArea: Rect,
): SolvedDock[] {
  const byKey = new Map(accounts.map((a) => [a.accountKey, a]));
  return docks.map((dock) => {
    const pad = 8;
    const topBar = 34;
    const outerRect: Rect = { x: dock.x, y: dock.y, w: dock.w, h: dock.h };
    const contentRect: Rect = {
      x: dock.x + pad,
      y: dock.y + topBar + pad,
      w: Math.max(0, dock.w - pad * 2),
      h: Math.max(0, dock.h - topBar - pad * 2),
    };
    const bound = (dock.accountKeys ?? [])
      .map((k) => byKey.get(k))
      .filter((a): a is { accountKey: string; name?: string } => !!a);
    const tpl =
      (dock.composeDsl
        ? undefined
        : BUILTIN_TEMPLATES.find((t) => t.id === dock.templateId)?.dsl) ??
      dock.composeDsl ??
      BUILTIN_TEMPLATES[0].dsl;
    const solved = solveComposeLayout({
      dsl: tpl,
      accounts: bound,
      primaryKeys: dock.primaryKeys ?? [],
      primaryAspect: dock.primaryAspect,
      auxAspect: dock.auxAspect,
      workArea: contentRect,
    });
    return {
      dock,
      outerRect,
      contentRect,
      windows: solved.windows,
    };
  });
}
