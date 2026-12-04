<script setup lang="ts">
/**
 * Compose 代码抽屉：手写 / 粘贴声明式布局代码，边打字边校验边预览。
 *
 * 为什么语法错误时也把内容 emit 出去：用户往往改到一半就想看画布长什么样。
 * 这里只负责「把文本交出去 + 把错误说清楚」，画布那边解析失败自然保持上一
 * 帧，不至于让输入框一卡一卡。
 */
import { computed, nextTick, ref, watch } from "vue";
import type { Component } from "vue";
import {
  Braces,
  Check,
  ClipboardCopy,
  Columns3,
  Grid3x3,
  Rows3,
  Star,
  Upload,
} from "lucide-vue-next";
import {
  decodeTemplateShare,
  encodeTemplateShare,
  formatComposeDSL,
  parseComposeDSL,
  saveCustomTemplate,
  type ComposeTemplate,
} from "../layout/composeLayout";

const props = defineProps<{
  modelValue: string;
  accountCount: number;
  templateName?: string;
}>();

const emit = defineEmits<{
  "update:modelValue": [code: string];
  savedTemplate: [tpl: ComposeTemplate];
  importedTemplate: [tpl: { name: string; tagline: string; dsl: string }];
}>();

/** 本地文本：输入框的唯一真相，改动立即同步给父组件 */
const code = ref(props.modelValue);

// 父组件（模板快选、导入分享码）改了值要能反映到输入框；相等时不回灌，避免来回抖动。
watch(
  () => props.modelValue,
  (v) => {
    if (v !== code.value) code.value = v;
  },
);

// 每次输入都交给父组件：即使暂时语法有错也保留输入，错误只体现在状态条上。
watch(code, (v) => emit("update:modelValue", v));

/** 实时语法校验结果 */
const parsed = computed(() => parseComposeDSL(code.value));

/**
 * 状态条要的三样东西打包成一个对象。
 * 单独取三个 computed 会因为「联合类型收窄」在两次 .value 读取之间失效，
 * 这里一次读完再拆，类型和运行时都不会错位。
 */
const st = computed(() => {
  const r = parsed.value;
  return r.ok
    ? { ok: true as const, line: 0, error: "" }
    : { ok: false as const, line: r.line, error: r.error };
});
const valid = computed(() => st.value.ok);
/** 错误行号与提示（仅在无效时有值） */
const errorLine = computed(() => st.value.line);
const errorText = computed(() => st.value.error);

const ta = ref<HTMLTextAreaElement | null>(null);

/** 光标处插入片段；插在行中间时补换行，免得把用户的代码拼坏 */
function insert(snippet: string) {
  const el = ta.value;
  const start = el?.selectionStart ?? code.value.length;
  const end = el?.selectionEnd ?? start;
  const before = code.value.slice(0, start);
  const after = code.value.slice(end);
  const head = before && !before.endsWith("\n") ? "\n" : "";
  const tail = after && !after.startsWith("\n") ? "\n" : "";
  code.value = before + head + snippet + tail + after;
  void nextTick(() => {
    if (!el) return;
    el.focus();
    const pos = (before + head + snippet).length;
    el.setSelectionRange(pos, pos);
  });
}

/** Tab 键缩进两格：Compose 代码缩进只是为了可读，两格足够 */
function onTab(e: KeyboardEvent) {
  e.preventDefault();
  insert("  ");
}

/** 片段：都是能直接跑通的合法结构，不会插进去就报错 */
const SNIPPETS: { label: string; icon: Component; code: string }[] = [
  {
    label: "+ Row",
    icon: Rows3,
    code: 'Row(gap = 6) {\n  Slot(weight = 1, aspect = "16:9")\n  Grid(weight = 1, aspect = "16:9", slots = "rest")\n}',
  },
  {
    label: "+ Column",
    icon: Columns3,
    code: 'Column(gap = 6) {\n  Slot(weight = 1, aspect = "16:9")\n  Grid(weight = 1, aspect = "16:9", slots = "rest")\n}',
  },
  { label: "+ 主位 Slot", icon: Star, code: 'Slot(primary = true, weight = 2.2, aspect = "16:9")' },
  {
    label: "+ Grid",
    icon: Grid3x3,
    code: 'Grid(gap = 6, cols = 0, rows = 0, aspect = "16:9", slots = "all")',
  },
];

/** 格式化：解析失败就保持原文——不能把用户写错的内容悄悄改写掉 */
function doFormat() {
  const res = parsed.value;
  if (!res.ok) return;
  code.value = formatComposeDSL(res.root);
}

/* ---------------- 存为模板（内联弹出条） ---------------- */
const tplOpen = ref(false);
const tplName = ref(props.templateName || "");
const tplDone = ref("");

function openSaveTemplate() {
  tplDone.value = "";
  tplName.value = props.templateName || "";
  importOpen.value = false;
  tplOpen.value = true;
}

function confirmSaveTemplate() {
  const name = tplName.value.trim() || "我的布局";
  const draft: ComposeTemplate = {
    // 时间戳生成 id：本地模板不需要跨设备一致，够唯一即可
    id: `custom-${Date.now().toString(36)}`,
    name,
    tagline: `${Math.max(1, props.accountCount)} 个窗口 · 手写代码`,
    dsl: code.value,
    // 这两个开关是给 UI 决定"能不能自动切主位 / 能不能调行列"用的
    supportsAutoSwap: /primary\s*=\s*true/.test(code.value),
    supportsGridOverride: /Grid\s*\(/.test(code.value),
    builtin: false,
  };
  // 存储层可能补字段（例如落盘时间），拿得到就用它的版本，拿不到用自己这份
  const saved = saveCustomTemplate(draft) as unknown as ComposeTemplate | undefined;
  const tpl = saved && saved.id ? saved : draft;
  emit("savedTemplate", tpl);
  tplOpen.value = false;
  tplDone.value = name;
  window.setTimeout(() => {
    if (tplDone.value === name) tplDone.value = "";
  }, 2600);
}

/* ---------------- 复制分享码 ---------------- */
const copied = ref("");

function currentShareMeta() {
  return {
    name: props.templateName || tplName.value.trim() || "自定义布局",
    tagline: `${Math.max(1, props.accountCount)} 个窗口`,
    dsl: code.value,
  };
}

async function copyShare() {
  const text = encodeTemplateShare(currentShareMeta());
  let ok = false;
  try {
    await navigator.clipboard.writeText(text);
    ok = true;
  } catch {
    // WebView2 里剪贴板权限可能被拒；退回到隐藏 textarea + execCommand 这条老路
    try {
      const box = document.createElement("textarea");
      box.value = text;
      box.style.position = "fixed";
      box.style.opacity = "0";
      document.body.appendChild(box);
      box.select();
      ok = document.execCommand("copy");
      document.body.removeChild(box);
    } catch {
      ok = false;
    }
  }
  copied.value = ok ? "分享码已复制到剪贴板" : text;
  if (!ok) importOpen.value = true;
  window.setTimeout(() => {
    if (ok) copied.value = "";
  }, 2600);
}

/* ---------------- 导入代码 / 分享码（内联弹出框） ---------------- */
const importOpen = ref(false);
const importText = ref("");
const importError = ref("");

function openImport() {
  importError.value = "";
  importText.value = "";
  tplOpen.value = false;
  importOpen.value = true;
}

function confirmImport() {
  const res = decodeTemplateShare(importText.value);
  if (!res.ok) {
    importError.value = res.error || "无法识别这段内容";
    return;
  }
  code.value = res.template.dsl;
  emit("importedTemplate", {
    name: res.template.name,
    tagline: res.template.tagline,
    dsl: res.template.dsl,
  });
  importOpen.value = false;
  importText.value = "";
}

/** 点编辑区或按 Esc 收起内联弹出层（不遮挡工具条，免得为了关弹层先点两下） */
function closePopovers() {
  tplOpen.value = false;
  importOpen.value = false;
}

/** 状态条右侧的临时提示：复制成功 / 已存为模板 */
const notice = computed(() =>
  copied.value || (tplDone.value ? `已存为模板：${tplDone.value}` : ""),
);
</script>

<template>
  <div class="drawer">
    <!-- 工具条 -->
    <div class="bar">
      <span class="bar-title">
        <Braces :size="13" :stroke-width="2" />
        Compose 代码
        <em v-if="props.templateName">{{ props.templateName }}</em>
      </span>

      <div class="tools">
        <button
          v-for="s in SNIPPETS"
          :key="s.label"
          class="chip"
          type="button"
          @click="insert(s.code)"
        >
          <component :is="s.icon" :size="12" :stroke-width="2" />
          {{ s.label }}
        </button>
        <button class="chip" type="button" :disabled="!valid" @click="doFormat">
          格式化
        </button>
        <button class="chip" type="button" @click="openSaveTemplate">
          <Check :size="12" :stroke-width="2" />
          存为模板
        </button>
        <button class="chip" type="button" @click="copyShare">
          <ClipboardCopy :size="12" :stroke-width="2" />
          复制分享码
        </button>
        <button class="chip" type="button" @click="openImport">
          <Upload :size="12" :stroke-width="2" />
          导入代码/分享码
        </button>
      </div>
    </div>

    <!-- 编辑区 -->
    <div class="editor" @pointerdown="closePopovers">
      <span class="gutter" aria-hidden="true">
        <i v-for="n in code.split('\n').length" :key="n">{{ n }}</i>
      </span>
      <textarea
        ref="ta"
        v-model="code"
        class="code"
        spellcheck="false"
        autocapitalize="off"
        autocomplete="off"
        placeholder='例如：Column(gap = 6) { Slot(primary = true)  Grid(slots = "rest") }'
        @keydown.tab.prevent="onTab"
      />
    </div>

    <!-- 状态条：绿色=可实时预览，暖红=第几行错了 -->
    <div class="status" :class="valid ? 'ok' : 'bad'">
      <i class="dot" />
      <span v-if="valid">
        语法有效 · 当前 {{ Math.max(0, props.accountCount) }} 个窗口可实时预览
      </span>
      <span v-else>第 {{ errorLine }} 行：{{ errorText }}</span>
      <em v-if="notice" class="copied">{{ notice }}</em>
    </div>

    <!-- 存为模板：内联弹出条 -->
    <div v-if="tplOpen" class="pop" @keydown.esc="closePopovers">
      <label class="pop-label">模板名称</label>
      <div class="pop-row">
        <input
          v-model="tplName"
          class="pop-input"
          maxlength="24"
          placeholder="例如：三号位挂机"
          @keyup.enter="confirmSaveTemplate"
        />
        <button class="pop-primary" type="button" @click="confirmSaveTemplate">
          保存
        </button>
        <button class="pop-ghost" type="button" @click="tplOpen = false">
          取消
        </button>
      </div>
      <p class="pop-hint">保存后出现在右侧「我的模板」，可以反复给别的启动组用。</p>
    </div>

    <!-- 导入：内联弹出框 -->
    <div v-if="importOpen" class="pop" @keydown.esc="closePopovers">
      <label class="pop-label">粘贴 SKY-TPL: 分享码，或整段 Compose 代码</label>
      <textarea
        v-model="importText"
        class="pop-area"
        spellcheck="false"
        placeholder="SKY-TPL:eyJuYW1lIjoi..."
      />
      <p v-if="importError" class="pop-error">{{ importError }}</p>
      <div class="pop-row">
        <button class="pop-primary" type="button" @click="confirmImport">
          解析并写入
        </button>
        <button class="pop-ghost" type="button" @click="importOpen = false">
          关闭
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.drawer {
  position: relative;
  display: flex;
  flex-direction: column;
  min-height: 0;
  border: 1px solid var(--line, rgba(255, 255, 255, 0.08));
  border-radius: 10px;
  background: var(--s1, #101012);
  overflow: hidden;
}

/* ---------- 工具条 ---------- */
.bar {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 10px 8px;
  border-bottom: 1px solid var(--line, rgba(255, 255, 255, 0.08));
}

.bar-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--tx, #f4f2ef);
  letter-spacing: 0.02em;
}

.bar-title em {
  font-style: normal;
  font-size: 11px;
  color: var(--acc, #d8b47c);
}

.tools {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
}

.chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 8px;
  border-radius: 6px;
  border: 1px solid var(--line2, rgba(255, 255, 255, 0.14));
  background: rgba(255, 255, 255, 0.04);
  color: var(--dim, #a5a29c);
  font-size: 11.5px;
  cursor: pointer;
  transition: color 0.14s, border-color 0.14s, background 0.14s;
}

.chip:hover:not(:disabled) {
  color: var(--tx, #f4f2ef);
  border-color: rgba(216, 180, 124, 0.45);
  background: rgba(216, 180, 124, 0.1);
}

.chip:disabled {
  opacity: 0.42;
  cursor: not-allowed;
}

/* ---------- 编辑区 ---------- */
.editor {
  display: flex;
  flex: 1;
  min-height: 0;
  background: #0b0b0e;
}

/* 行号列：只是视觉参考，不参与交互 */
.gutter {
  display: flex;
  flex-direction: column;
  padding: 10px 6px 10px 10px;
  border-right: 1px solid rgba(255, 255, 255, 0.05);
  color: rgba(255, 255, 255, 0.18);
  font-family: Consolas, "Cascadia Mono", monospace;
  font-size: 12px;
  line-height: 1.55;
  text-align: right;
  user-select: none;
  overflow: hidden;
}

.gutter i {
  font-style: normal;
  height: 1.55em;
}

.code {
  flex: 1;
  min-height: 200px;
  padding: 10px 12px;
  border: 0;
  outline: none;
  resize: none;
  background: transparent;
  color: #e8e4dc;
  font-family: Consolas, "Cascadia Mono", monospace;
  font-size: 12px;
  line-height: 1.55;
  tab-size: 2;
  white-space: pre;
  overflow: auto;
}

.code::placeholder {
  color: rgba(255, 255, 255, 0.22);
}

/* ---------- 状态条 ---------- */
.status {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  border-top: 1px solid var(--line, rgba(255, 255, 255, 0.08));
  font-size: 11.5px;
  background: rgba(255, 255, 255, 0.02);
}

.status.ok {
  color: #8fc99a;
}

.status.bad {
  color: #e0928a;
}

.dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
  flex: 0 0 auto;
}

.copied {
  margin-left: auto;
  font-style: normal;
  color: var(--acc, #d8b47c);
  max-width: 60%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* ---------- 内联弹出层 ---------- */
.pop {
  position: absolute;
  left: 10px;
  right: 10px;
  bottom: 40px;
  z-index: 3;
  padding: 10px;
  border-radius: 9px;
  border: 1px solid rgba(216, 180, 124, 0.35);
  background: #14131a;
  box-shadow: 0 16px 40px rgba(0, 0, 0, 0.55);
}

.pop-label {
  display: block;
  margin-bottom: 7px;
  font-size: 11.5px;
  color: var(--dim, #a5a29c);
}

.pop-row {
  display: flex;
  gap: 6px;
  align-items: center;
}

.pop-input,
.pop-area {
  flex: 1;
  min-width: 0;
  padding: 6px 8px;
  border-radius: 6px;
  border: 1px solid var(--line2, rgba(255, 255, 255, 0.14));
  background: #0b0b0e;
  color: var(--tx, #f4f2ef);
  font-size: 12px;
  outline: none;
}

.pop-area {
  width: 100%;
  height: 84px;
  margin-bottom: 8px;
  resize: none;
  font-family: Consolas, "Cascadia Mono", monospace;
  font-size: 11.5px;
  line-height: 1.5;
}

.pop-input:focus,
.pop-area:focus {
  border-color: rgba(216, 180, 124, 0.55);
}

.pop-primary,
.pop-ghost {
  padding: 6px 12px;
  border-radius: 6px;
  font-size: 11.5px;
  cursor: pointer;
  white-space: nowrap;
}

.pop-primary {
  border: 1px solid transparent;
  background: var(--acc, #d8b47c);
  color: #1a1305;
  font-weight: 600;
}

.pop-ghost {
  border: 1px solid var(--line2, rgba(255, 255, 255, 0.14));
  background: transparent;
  color: var(--dim, #a5a29c);
}

.pop-ghost:hover {
  color: var(--tx, #f4f2ef);
}

.pop-hint {
  margin: 8px 0 0;
  font-size: 10.5px;
  color: var(--faint, #8b8781);
  line-height: 1.5;
}

.pop-error {
  margin: 0 0 8px;
  font-size: 11.5px;
  color: #e0928a;
}
</style>
