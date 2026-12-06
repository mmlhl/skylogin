<script setup lang="ts">
import { computed, ref, watch } from "vue";
import {
  addChildRuleNode,
  createSplitNode,
  createZoneNode,
  dragRuleSplitter,
  duplicateRuleNode,
  exportNodeSubtreeJSON,
  exportRuleTreeJSON,
  findRuleNode,
  importRuleTreeJSON,
  moveRuleNode,
  removeRuleNode,
  saveRuleTemplate,
  solveRuleTree,
  updateRuleNode,
  type RuleNode,
  type RuleSplitNode,
  type RuleSplitter,
  type RuleZoneNode,
} from "../dock/ruleTree";
import type { DockSlotItem } from "../dock/dockState";

const props = defineProps<{
  modelValue: RuleNode;
  accounts: { accountKey: string; name: string; isPrimary: boolean }[];
  containerW: number;
  containerH: number;
}>();

const emit = defineEmits<{
  (e: "update:modelValue", v: RuleNode): void;
  (e: "saved-template"): void;
}>();

const selectedId = ref<string>(props.modelValue.id);
const simCount = ref<number>(0); // 0 = 使用当前真实账号数
const dragNodeId = ref<string>("");
const ioModalOpen = ref(false);
const ioMode = ref<"export" | "import">("export");
const ioText = ref("");
const ioError = ref("");
const tplNameInput = ref("");
const toastMsg = ref("");

watch(
  () => props.modelValue.id,
  (id) => {
    if (!findRuleNode(props.modelValue, selectedId.value)) {
      selectedId.value = id;
    }
  },
);

function showToast(msg: string) {
  toastMsg.value = msg;
  window.setTimeout(() => {
    if (toastMsg.value === msg) toastMsg.value = "";
  }, 1800);
}

interface FlatTreeItem {
  node: RuleNode;
  depth: number;
  parentId: string | null;
}

const flatTree = computed<FlatTreeItem[]>(() => {
  const out: FlatTreeItem[] = [];
  const walk = (n: RuleNode, depth: number, parentId: string | null) => {
    out.push({ node: n, depth, parentId });
    if (n.kind !== "zone") {
      for (const c of n.children) {
        walk(c, depth + 1, n.id);
      }
    }
  };
  walk(props.modelValue, 0, null);
  return out;
});

const selectedNode = computed<RuleNode>(() => {
  return findRuleNode(props.modelValue, selectedId.value) ?? props.modelValue;
});

const selectedSplit = computed<RuleSplitNode | null>(() =>
  selectedNode.value.kind !== "zone" ? selectedNode.value : null,
);

const selectedZone = computed<RuleZoneNode | null>(() =>
  selectedNode.value.kind === "zone" ? selectedNode.value : null,
);

const previewSlots = computed<DockSlotItem[]>(() => {
  if (simCount.value > 0) {
    return Array.from({ length: simCount.value }, (_, i) => ({
      pid: 100 + i,
      hwnd: 100 + i,
      accountKey: `sim-${i + 1}`,
      label: i === 0 ? "主号 · 模拟" : `辅号 ${i + 1}`,
      isPrimary: i === 0,
      alive: true,
    }));
  }
  return props.accounts.map((a, i) => ({
    pid: 100 + i,
    hwnd: 100 + i,
    accountKey: a.accountKey,
    label: a.name,
    isPrimary: a.isPrimary,
    alive: true,
  }));
});

const safeW = computed(() => Math.max(480, props.containerW - 2));
const safeH = computed(() => Math.max(320, props.containerH - 36));

const solved = computed(() =>
  solveRuleTree(props.modelValue, previewSlots.value, safeW.value, safeH.value, {
    slotBarH: 20,
    gap: 3,
  }),
);

function commitTree(next: RuleNode) {
  emit("update:modelValue", next);
}

function addChild(kind: "row" | "column" | "zone") {
  const target = selectedNode.value;
  const parent = target.kind !== "zone" ? target : props.modelValue;
  if (parent.kind === "zone") {
    // 根节点是 zone 时先包一层 row
    const newChild = kind === "zone" ? createZoneNode() : createSplitNode(kind, [createZoneNode()]);
    const wrapped = createSplitNode("row", [parent, newChild], { name: "根容器" });
    commitTree(wrapped);
    selectedId.value = newChild.id;
    return;
  }
  const child =
    kind === "zone"
      ? createZoneNode({ name: `槽区 ${parent.children.length + 1}` })
      : createSplitNode(kind, [createZoneNode({ name: "子槽区" })]);
  commitTree(addChildRuleNode(props.modelValue, parent.id, child));
  selectedId.value = child.id;
}

function onDuplicateSelected() {
  if (selectedNode.value.id === props.modelValue.id) return;
  commitTree(duplicateRuleNode(props.modelValue, selectedNode.value.id));
}

function onDeleteSelected() {
  if (selectedNode.value.id === props.modelValue.id) return;
  const next = removeRuleNode(props.modelValue, selectedNode.value.id);
  selectedId.value = next.id;
  commitTree(next);
}

function onDropOnItem(target: RuleNode, ev: DragEvent) {
  const srcId = dragNodeId.value;
  dragNodeId.value = "";
  if (!srcId || srcId === target.id) return;
  const el = ev.currentTarget as HTMLElement | null;
  let pos: "before" | "inside" | "after" = "after";
  if (el) {
    const r = el.getBoundingClientRect();
    const yRatio = (ev.clientY - r.top) / Math.max(1, r.height);
    if (yRatio < 0.28) pos = "before";
    else if (target.kind !== "zone" && yRatio < 0.72) pos = "inside";
    else pos = "after";
  }
  commitTree(moveRuleNode(props.modelValue, srcId, target.id, pos));
}

function updateSelected(patch: Partial<RuleSplitNode> | Partial<RuleZoneNode>) {
  commitTree(
    updateRuleNode(props.modelValue, selectedNode.value.id, (n) => ({
      ...n,
      ...patch,
    }) as RuleNode),
  );
}

function openExport(subtree: boolean) {
  ioMode.value = "export";
  ioError.value = "";
  ioText.value = subtree
    ? exportNodeSubtreeJSON(selectedNode.value, selectedNode.value.name)
    : exportRuleTreeJSON(props.modelValue, props.modelValue.name || "自定义规则树");
  ioModalOpen.value = true;
}

function openImport() {
  ioMode.value = "import";
  ioError.value = "";
  ioText.value = "";
  ioModalOpen.value = true;
}

function confirmImport() {
  const res = importRuleTreeJSON(ioText.value);
  if (!res.ok) {
    ioError.value = res.error;
    return;
  }
  const tpl = res.template;
  if (tpl.kind === "component" && selectedNode.value.kind !== "zone") {
    commitTree(addChildRuleNode(props.modelValue, selectedNode.value.id, tpl.root));
    selectedId.value = tpl.root.id;
  } else {
    commitTree(tpl.root);
    selectedId.value = tpl.root.id;
  }
  ioModalOpen.value = false;
  showToast(`已导入「${tpl.name}」`);
}

function saveAsTemplate() {
  const name = tplNameInput.value.trim() || props.modelValue.name || "自定义规则模板";
  saveRuleTemplate({
    version: 1,
    kind: "layout",
    id: `tpl-${Date.now().toString(36)}`,
    name,
    desc: "规则树 DIY 导出模板",
    root: JSON.parse(JSON.stringify(props.modelValue)) as RuleNode,
  });
  tplNameInput.value = "";
  emit("saved-template");
  showToast(`已保存模板「${name}」`);
}

const canvasEl = ref<HTMLElement | null>(null);
function startSplitterDrag(sp: RuleSplitter, ev: PointerEvent) {
  ev.preventDefault();
  const box = canvasEl.value?.getBoundingClientRect();
  if (!box) return;
  const startCoord = sp.axis === "vertical" ? ev.clientX : ev.clientY;
  const totalPx = Math.max(120, sp.axis === "vertical" ? box.width : box.height);
  const baseTree = props.modelValue;

  const onMove = (e: PointerEvent) => {
    const delta = (sp.axis === "vertical" ? e.clientX : e.clientY) - startCoord;
    commitTree(dragRuleSplitter(baseTree, sp.parentId, sp.index, delta / totalPx));
  };
  const onUp = () => {
    window.removeEventListener("pointermove", onMove);
    window.removeEventListener("pointerup", onUp);
  };
  window.addEventListener("pointermove", onMove);
  window.addEventListener("pointerup", onUp);
}

function kindBadge(n: RuleNode): string {
  if (n.kind === "row") return "Row ↔";
  if (n.kind === "column") return "Col ↕";
  return "Zone";
}
</script>

<template>
  <div class="rte-root">
    <!-- 左栏：Android 式组件树抽屉 -->
    <aside class="rte-tree-pane">
      <div class="rte-pane-head">
        <b>组件树层级</b>
        <div class="rte-add-btns">
          <button type="button" class="rte-sbtn" title="添加横向容器 Row" @click="addChild('row')">+Row</button>
          <button type="button" class="rte-sbtn" title="添加纵向容器 Column" @click="addChild('column')">+Col</button>
          <button type="button" class="rte-sbtn" title="添加账号槽区 Zone" @click="addChild('zone')">+Zone</button>
        </div>
      </div>

      <div class="rte-tree-list">
        <div
          v-for="item in flatTree"
          :key="item.node.id"
          class="rte-tree-item"
          :class="{ on: selectedNode.id === item.node.id, root: item.depth === 0 }"
          :style="{ paddingLeft: `${8 + item.depth * 14}px` }"
          :draggable="item.depth > 0"
          @click="selectedId = item.node.id"
          @dragstart="dragNodeId = item.node.id"
          @dragover.prevent
          @drop="onDropOnItem(item.node, $event)"
        >
          <span class="rte-kind-tag" :class="item.node.kind">{{ kindBadge(item.node) }}</span>
          <span class="rte-node-name">{{ item.node.name }}</span>
          <small v-if="item.node.kind === 'zone'" class="rte-node-meta">
            {{ item.node.minSlots }}~{{ item.node.maxSlots > 0 ? item.node.maxSlots : "∞" }}
          </small>
        </div>
      </div>

      <div class="rte-tree-foot">
        <div class="rte-foot-row">
          <button type="button" class="rte-sbtn" :disabled="selectedNode.id === modelValue.id" @click="onDuplicateSelected">复制节点</button>
          <button type="button" class="rte-sbtn danger" :disabled="selectedNode.id === modelValue.id" @click="onDeleteSelected">删除节点</button>
        </div>
        <div class="rte-foot-row">
          <button type="button" class="rte-sbtn" @click="openExport(false)">导出整套</button>
          <button type="button" class="rte-sbtn" @click="openExport(true)">导出组件</button>
          <button type="button" class="rte-sbtn" @click="openImport">导入 JSON</button>
        </div>
        <div class="rte-tpl-save">
          <input v-model="tplNameInput" type="text" placeholder="模板名称..." />
          <button type="button" class="rte-sbtn accent" @click="saveAsTemplate">存为模板</button>
        </div>
        <span v-if="toastMsg" class="rte-toast">{{ toastMsg }}</span>
      </div>
    </aside>

    <!-- 中栏：自适应实时预览画布 -->
    <main class="rte-stage">
      <div class="rte-stage-bar">
        <span class="rte-stage-label">模拟账号数量自适应效果：</span>
        <div class="rte-sim-pills">
          <button type="button" :class="{ on: simCount === 0 }" @click="simCount = 0">
            真实 ({{ accounts.length }})
          </button>
          <button v-for="c in [2, 4, 6, 8, 12, 16]" :key="c" type="button" :class="{ on: simCount === c }" @click="simCount = c">
            {{ c }} 窗
          </button>
        </div>
        <span class="rte-aspect-readout">主窗比例 {{ solved.primaryAspect.toFixed(2) }}</span>
      </div>

      <div class="rte-canvas-wrap">
        <div ref="canvasEl" class="rte-canvas" :style="{ aspectRatio: `${safeW}/${safeH}` }">
          <div
            v-for="(sl, idx) in solved.slots"
            :key="`${sl.zoneId}-${sl.slotIndex}`"
            class="rte-slot"
            :class="{
              empty: sl.empty,
              primary: sl.isPrimary,
              selected: selectedNode.id === sl.zoneId,
            }"
            :style="{
              left: `${(sl.rect.x / safeW) * 100}%`,
              top: `${(sl.rect.y / safeH) * 100}%`,
              width: `${(sl.rect.w / safeW) * 100}%`,
              height: `${(sl.rect.h / safeH) * 100}%`,
            }"
            @click="selectedId = sl.zoneId"
          >
            <template v-if="!sl.empty">
              <div class="rte-slot-bar">
                <span>{{ sl.label }}</span>
                <small>{{ sl.viewAspect.toFixed(2) }}</small>
              </div>
              <div class="rte-slot-body">
                <span>{{ sl.zoneName }}</span>
              </div>
            </template>
            <template v-else>
              <span class="rte-empty-tag">虚线留位 #{{ idx + 1 }}</span>
            </template>
          </div>

          <div
            v-for="sp in solved.splitters"
            :key="sp.id"
            class="rte-splitter"
            :class="sp.axis"
            :style="{
              left: `${(sp.x / safeW) * 100}%`,
              top: `${(sp.y / safeH) * 100}%`,
              width: sp.axis === 'vertical' ? '8px' : `${(sp.w / safeW) * 100}%`,
              height: sp.axis === 'horizontal' ? '8px' : `${(sp.h / safeH) * 100}%`,
            }"
            title="拖动调整相邻组件比例"
            @pointerdown.stop="startSplitterDrag(sp, $event)"
          />
        </div>
      </div>
    </main>

    <!-- 右栏：属性检查器 -->
    <aside class="rte-prop-pane">
      <div class="rte-pane-head">
        <b>属性面板</b>
        <span class="rte-kind-tag" :class="selectedNode.kind">{{ kindBadge(selectedNode) }}</span>
      </div>

      <div class="rte-prop-body">
        <label class="rte-field">
          <span>名称</span>
          <input :value="selectedNode.name" type="text" @input="updateSelected({ name: ($event.target as HTMLInputElement).value })" />
        </label>

        <label class="rte-field">
          <span>权重（比例份额）</span>
          <input
            :value="selectedNode.weight"
            type="number"
            min="0.2"
            max="10"
            step="0.2"
            @input="updateSelected({ weight: Number(($event.target as HTMLInputElement).value) || 1 })"
          />
        </label>

        <!-- Row / Column 属性 -->
        <template v-if="selectedSplit">
          <label class="rte-field">
            <span>容器排列方向</span>
            <select :value="selectedSplit.kind" @change="updateSelected({ kind: ($event.target as HTMLSelectElement).value as 'row' | 'column' })">
              <option value="row">横向并排（Row）</option>
              <option value="column">纵向堆叠（Column）</option>
            </select>
          </label>
          <label class="rte-field">
            <span>子项间距（px）</span>
            <input
              :value="selectedSplit.gap"
              type="number"
              min="0"
              max="24"
              @input="updateSelected({ gap: Math.max(0, Number(($event.target as HTMLInputElement).value) || 0) })"
            />
          </label>
        </template>

        <!-- Zone 属性 -->
        <template v-else-if="selectedZone">
          <label class="rte-field">
            <span>槽区角色</span>
            <select :value="selectedZone.role" @change="updateSelected({ role: ($event.target as HTMLSelectElement).value as any })">
              <option value="primary">主号优先（Primary）</option>
              <option value="aux">辅号优先（Aux）</option>
              <option value="any">不限（Any）</option>
            </select>
          </label>

          <label class="rte-field">
            <span>区内账号排布方向</span>
            <select :value="selectedZone.direction" @change="updateSelected({ direction: ($event.target as HTMLSelectElement).value as any })">
              <option value="row">横向排开（Row）</option>
              <option value="column">纵向排开（Column）</option>
              <option value="grid">自适应网格（Grid）</option>
            </select>
          </label>

          <label v-if="selectedZone.direction === 'grid'" class="rte-field">
            <span>固定列数（0 = 自动）</span>
            <input
              :value="selectedZone.gridCols ?? 0"
              type="number"
              min="0"
              max="8"
              @input="updateSelected({ gridCols: Number(($event.target as HTMLInputElement).value) || 0 })"
            />
          </label>

          <div class="rte-grid2">
            <label class="rte-field">
              <span>最少装入</span>
              <input
                :value="selectedZone.minSlots"
                type="number"
                min="0"
                max="16"
                @input="updateSelected({ minSlots: Math.max(0, Number(($event.target as HTMLInputElement).value) || 0) })"
              />
            </label>
            <label class="rte-field">
              <span>最多装入（0=不限）</span>
              <input
                :value="selectedZone.maxSlots"
                type="number"
                min="0"
                max="16"
                @input="updateSelected({ maxSlots: Math.max(0, Number(($event.target as HTMLInputElement).value) || 0) })"
              />
            </label>
          </div>

          <label class="rte-field">
            <span>单窗拉伸模型</span>
            <select :value="selectedZone.stretchMode" @change="updateSelected({ stretchMode: ($event.target as HTMLSelectElement).value as any })">
              <option value="fit">保持比例范围（fit）</option>
              <option value="fill">自由拉伸填满（fill）</option>
              <option value="lock">锁定固定比例（lock）</option>
            </select>
          </label>

          <div v-if="selectedZone.stretchMode === 'fit'" class="rte-grid2">
            <label class="rte-field">
              <span>最小宽高比</span>
              <input
                :value="selectedZone.aspectMin"
                type="number"
                min="0.5"
                max="3"
                step="0.05"
                @input="updateSelected({ aspectMin: Number(($event.target as HTMLInputElement).value) || 1.45 })"
              />
            </label>
            <label class="rte-field">
              <span>最大宽高比</span>
              <input
                :value="selectedZone.aspectMax"
                type="number"
                min="0.5"
                max="3.5"
                step="0.05"
                @input="updateSelected({ aspectMax: Number(($event.target as HTMLInputElement).value) || 2.05 })"
              />
            </label>
          </div>

          <label v-if="selectedZone.stretchMode === 'lock'" class="rte-field">
            <span>锁定比例（如 1.78 = 16:9）</span>
            <input
              :value="selectedZone.lockedAspect ?? 1.78"
              type="number"
              min="0.5"
              max="3.5"
              step="0.05"
              @input="updateSelected({ lockedAspect: Number(($event.target as HTMLInputElement).value) || 1.78 })"
            />
          </label>

          <label class="rte-field">
            <span>空缺策略</span>
            <select
              :value="selectedZone.autoStretch ? 'stretch' : 'placeholder'"
              @change="updateSelected({ autoStretch: ($event.target as HTMLSelectElement).value === 'stretch' })"
            >
              <option value="stretch">自动拉伸填满（无空位）</option>
              <option value="placeholder">不拉伸，虚线留出空位</option>
            </select>
          </label>

          <label v-if="!selectedZone.autoStretch" class="rte-field">
            <span>留位目标格数</span>
            <input
              :value="selectedZone.placeholderCount ?? 2"
              type="number"
              min="1"
              max="16"
              @input="updateSelected({ placeholderCount: Math.max(1, Number(($event.target as HTMLInputElement).value) || 1) })"
            />
          </label>
        </template>
      </div>
    </aside>

    <!-- 导出 / 导入 JSON 弹窗 -->
    <div v-if="ioModalOpen" class="rte-modal-mask" @click.self="ioModalOpen = false">
      <div class="rte-modal-card">
        <h4>{{ ioMode === "export" ? "导出规则 JSON（可直接分享或复用到其它容器）" : "导入规则 JSON（支持整套布局或单个组件）" }}</h4>
        <textarea v-model="ioText" rows="12" :readonly="ioMode === 'export'" placeholder="粘贴规则 JSON..." />
        <p v-if="ioError" class="rte-io-err">{{ ioError }}</p>
        <div class="rte-modal-actions">
          <button v-if="ioMode === 'import'" type="button" class="rte-sbtn accent" @click="confirmImport">确认导入</button>
          <button type="button" class="rte-sbtn" @click="ioModalOpen = false">关闭</button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.rte-root {
  display: grid;
  grid-template-columns: 240px 1fr 250px;
  gap: 10px;
  width: 100%;
  height: 100%;
  min-height: 0;
  color: #f4f2ef;
}
.rte-tree-pane,
.rte-prop-pane {
  display: flex;
  flex-direction: column;
  background: #101012;
  border: 1px solid rgba(255, 255, 255, 0.08);
  border-radius: 6px;
  min-height: 0;
  overflow: hidden;
}
.rte-pane-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 8px 10px;
  background: #161619;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
  font-size: 12px;
}
.rte-add-btns {
  display: flex;
  gap: 4px;
}
.rte-sbtn {
  height: 22px;
  padding: 0 7px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #161619;
  color: #cfccc6;
  font-size: 11px;
  cursor: pointer;
}
.rte-sbtn:hover:not(:disabled) {
  border-color: #d8b47c;
  color: #f4f2ef;
}
.rte-sbtn:disabled {
  opacity: 0.4;
  cursor: default;
}
.rte-sbtn.accent {
  background: #d8b47c;
  border-color: #d8b47c;
  color: #141210;
  font-weight: 600;
}
.rte-sbtn.danger:hover:not(:disabled) {
  border-color: #e06c75;
  color: #e06c75;
}
.rte-tree-list {
  flex: 1;
  overflow-y: auto;
  padding: 6px 4px;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.rte-tree-item {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 5px 8px;
  border-radius: 4px;
  font-size: 12px;
  cursor: pointer;
  border: 1px solid transparent;
}
.rte-tree-item:hover {
  background: rgba(255, 255, 255, 0.04);
}
.rte-tree-item.on {
  background: rgba(216, 180, 124, 0.12);
  border-color: rgba(216, 180, 124, 0.45);
}
.rte-kind-tag {
  font-size: 10px;
  padding: 1px 5px;
  border-radius: 3px;
  background: #1e1e24;
  color: #a5a29c;
  flex-shrink: 0;
}
.rte-kind-tag.zone {
  color: #d8b47c;
  background: rgba(216, 180, 124, 0.12);
}
.rte-node-name {
  flex: 1;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.rte-node-meta {
  font-size: 10px;
  color: #77736d;
}
.rte-tree-foot {
  padding: 8px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.rte-foot-row {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}
.rte-tpl-save {
  display: flex;
  gap: 4px;
}
.rte-tpl-save input {
  flex: 1;
  min-width: 0;
  height: 22px;
  padding: 0 6px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #09090a;
  color: #f4f2ef;
  font-size: 11px;
}
.rte-toast {
  font-size: 11px;
  color: #d8b47c;
}
.rte-stage {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  background: #09090a;
  border: 1px solid rgba(255, 255, 255, 0.08);
  border-radius: 6px;
  padding: 8px;
  gap: 8px;
}
.rte-stage-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 11px;
}
.rte-stage-label {
  color: #a5a29c;
}
.rte-sim-pills {
  display: flex;
  gap: 4px;
}
.rte-sim-pills button {
  height: 22px;
  padding: 0 8px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.1);
  background: #161619;
  color: #a5a29c;
  font-size: 11px;
  cursor: pointer;
}
.rte-sim-pills button.on {
  border-color: #d8b47c;
  color: #d8b47c;
  background: rgba(216, 180, 124, 0.14);
}
.rte-aspect-readout {
  margin-left: auto;
  color: #d8b47c;
}
.rte-canvas-wrap {
  flex: 1;
  min-height: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: hidden;
}
.rte-canvas {
  position: relative;
  width: 100%;
  max-height: 100%;
  background: #101012;
  border: 1px solid rgba(255, 255, 255, 0.12);
  border-radius: 4px;
  overflow: hidden;
}
.rte-slot {
  position: absolute;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #161619;
  border-radius: 3px;
  display: flex;
  flex-direction: column;
  overflow: hidden;
  cursor: pointer;
}
.rte-slot.primary {
  border-color: rgba(216, 180, 124, 0.55);
}
.rte-slot.selected {
  box-shadow: inset 0 0 0 1px #d8b47c;
}
.rte-slot.empty {
  border: 1px dashed rgba(255, 255, 255, 0.22);
  background: rgba(255, 255, 255, 0.02);
  align-items: center;
  justify-content: center;
}
.rte-slot-bar {
  height: 18px;
  padding: 0 6px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  background: rgba(255, 255, 255, 0.04);
  font-size: 10px;
  color: #f4f2ef;
}
.rte-slot-bar small {
  color: #a5a29c;
}
.rte-slot-body {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 11px;
  color: #77736d;
}
.rte-empty-tag {
  font-size: 10px;
  color: #77736d;
}
.rte-splitter {
  position: absolute;
  z-index: 20;
  background: rgba(216, 180, 124, 0.35);
}
.rte-splitter.vertical {
  cursor: col-resize;
  transform: translateX(-2px);
}
.rte-splitter.horizontal {
  cursor: row-resize;
  transform: translateY(-2px);
}
.rte-prop-body {
  flex: 1;
  overflow-y: auto;
  padding: 10px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.rte-field {
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 11px;
  color: #a5a29c;
}
.rte-field input,
.rte-field select {
  height: 26px;
  padding: 0 7px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #09090a;
  color: #f4f2ef;
  font-size: 12px;
}
.rte-grid2 {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px;
}
.rte-modal-mask {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.65);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 2000;
}
.rte-modal-card {
  width: 520px;
  max-width: 92vw;
  background: #161619;
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 8px;
  padding: 14px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.rte-modal-card h4 {
  margin: 0;
  font-size: 13px;
}
.rte-modal-card textarea {
  width: 100%;
  background: #09090a;
  color: #f4f2ef;
  border: 1px solid rgba(255, 255, 255, 0.12);
  border-radius: 4px;
  padding: 8px;
  font-family: Consolas, monospace;
  font-size: 11px;
}
.rte-io-err {
  margin: 0;
  font-size: 11px;
  color: #e06c75;
}
.rte-modal-actions {
  display: flex;
  justify-content: flex-end;
  gap: 6px;
}
</style>
