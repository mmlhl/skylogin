<script setup lang="ts">
/**
 * 登录入口选择弹窗（与 SettingsPanel 一致的黑金毛玻璃风格）。
 *
 * 列表由后端 `/api/state` 的 `loginChannels.entries` 驱动，
 * 同时兼容后端可选扩展字段 `category` / `badges` / `summary`，
 * 并按渠道 ID / Action 提供完善的中文分组、能力标签与详情说明兜底。
 *
 * mode:
 *   add    —— 添加账号，展示单栏分组卡片（Level 1）与二级方式详情（Level 2）
 *   其它值 —— 给指定渠道刷新凭证，直接展示该渠道说明与全部登录方式
 */
import { computed, ref, watch } from "vue";
import { ChevronLeft, ChevronRight, Info, ShieldCheck, X } from "lucide-vue-next";
import ChannelIcon from "./ChannelIcon.vue";
import type { LoginEntryView, LoginMethodView } from "../api/types";

type ExtendedLoginEntry = LoginEntryView & {
  category?: string;
  badges?: string[];
  summary?: string;
};

type CategoryName = "官方服" | "主流渠道服" | "其他与扫码入口" | string;
type ToneKind = "gold" | "blue" | "teal";

interface ChannelMeta {
  category: CategoryName;
  badges: string[];
  summary: string;
}

interface MethodBadge {
  text: string;
  variant: "rec" | "proto" | "muted";
}

interface Level1Card {
  entry: ExtendedLoginEntry;
  cleanLabel: string;
  tone: ToneKind;
  badges: string[];
  hint: string;
  isGroup: boolean;
}

interface Level2Method {
  key: string;
  action: string;
  label: string;
  hint: string;
  kind: string;
  method: string;
  badges: MethodBadge[];
}

const props = defineProps<{
  show: boolean;
  mode: string;
  entries: LoginEntryView[];
}>();

const emit = defineEmits<{
  (e: "update:show", v: boolean): void;
  (e: "pick", v: { action: string; kind: string; method: string }): void;
}>();

/** 二级分组 id（仅弹窗内部维护） */
const groupId = ref<string | null>(null);

watch(
  () => [props.show, props.mode] as const,
  ([visible]) => {
    if (!visible) groupId.value = null;
  }
);

watch(
  () => props.mode,
  () => {
    groupId.value = null;
  }
);

/** 内置渠道元数据兜底表（后端未下发 category / badges / summary 时使用） */
const CHANNEL_DEFAULTS: Record<string, ChannelMeta> = {
  netease: {
    category: "官方服",
    badges: ["免选区", "自动续期", "宿主槽"],
    summary:
      "官方直连入口，支持纯 Go 扫码、无头账密与手机验证码。使用账密登录后可自动续期，并可作为扫码号寄宿宿主。",
  },
  huawei: {
    category: "主流渠道服",
    badges: ["扫码"],
    summary: "使用华为手机或华为游戏中心扫码授权登录，流程稳定快速，适合华为渠道账号快速接入。",
  },
  vivo: {
    category: "主流渠道服",
    badges: ["纯协议", "支持小号", "自动续期"],
    summary:
      "推荐纯协议账密登录，支持小号管理与主会话自动续期；新设备首次验证需手动点击发送短信验证码。",
  },
  uc_platform: {
    category: "主流渠道服",
    badges: ["纯协议", "支持小号", "12h 续期"],
    summary:
      "账密支持 12 小时自动续期与多小号管理；另保留游戏内扫码作为备选方式。",
  },
  m4399: {
    category: "主流渠道服",
    badges: ["纯协议", "自动重登", "HTTP 扫码"],
    summary:
      "账密支持凭证过期自动重登；微信 / QQ 支持纯 HTTP 手机扫码，无需在电脑安装客户端。",
  },
  bilibili: {
    category: "主流渠道服",
    badges: ["网页登录"],
    summary: "通过内置 B站网页授权完成登录，完成后自动提取并保存游戏凭证。",
  },
  myapp: {
    category: "其他与扫码入口",
    badges: ["纯协议", "HTTP 扫码"],
    summary:
      "微信与 QQ 均采用纯 HTTP 手机扫码，无需打开浏览器。微信支持持久续期；QQ 约 60 天到期需重新扫码。",
  },
  "netease-channel": {
    category: "其他与扫码入口",
    badges: ["官方窗", "多渠道"],
    summary:
      "唤起官方登录窗口供渠道端扫码（如小米、OPPO 等），扫码后自动识别渠道并存入对应账号槽位。",
  },
};

function cleanName(label: string): string {
  return label.replace(/账号$/, "");
}

function normalizeCategory(raw: string | undefined, entry: ExtendedLoginEntry): CategoryName {
  const trimmed = raw?.trim();
  if (trimmed) {
    if (trimmed === "official" || trimmed === "官方服") return "官方服";
    if (trimmed === "major" || trimmed === "主流渠道服") return "主流渠道服";
    if (trimmed === "other" || trimmed === "其他与扫码入口") return "其他与扫码入口";
    return trimmed;
  }
  const byId = CHANNEL_DEFAULTS[entry.id];
  if (byId) return byId.category;
  const byAction = CHANNEL_DEFAULTS[entry.action];
  if (byAction && entry.id !== "netease-channel") return byAction.category;
  return "其他与扫码入口";
}

function resolveMeta(entry: ExtendedLoginEntry): {
  category: CategoryName;
  badges: string[];
  summary: string;
  tone: ToneKind;
} {
  const def =
    CHANNEL_DEFAULTS[entry.id] ||
    (entry.id !== "netease-channel" ? CHANNEL_DEFAULTS[entry.action] : undefined);
  const category = normalizeCategory(entry.category, entry);
  const badges =
    Array.isArray(entry.badges) && entry.badges.length > 0
      ? entry.badges
      : def?.badges ?? (entry.methods[0]?.kind === "qr" ? ["扫码"] : ["渠道登录"]);
  const summary = entry.summary?.trim() || def?.summary || entry.hint;
  const tone: ToneKind =
    category === "官方服" ? "gold" : category === "主流渠道服" ? "blue" : "teal";
  return { category, badges, summary, tone };
}

/** 当前是否处于二级方式详情页（钻取进分组，或刷新凭证模式） */
const activeEntry = computed<ExtendedLoginEntry | null>(() => {
  const list = (props.entries ?? []) as ExtendedLoginEntry[];
  if (props.mode !== "add") {
    return list.find((e) => e.action === props.mode) || null;
  }
  if (groupId.value) {
    return list.find((e) => e.id === groupId.value) || null;
  }
  return null;
});

/** Level 1 分组列表 */
const sections = computed<{ name: CategoryName; cards: Level1Card[] }[]>(() => {
  if (props.mode !== "add" || groupId.value) return [];
  const list = ((props.entries ?? []) as ExtendedLoginEntry[]).filter((e) => !e.onlyRefresh);
  const buckets = new Map<CategoryName, Level1Card[]>();

  for (const entry of list) {
    const meta = resolveMeta(entry);
    const card: Level1Card = {
      entry,
      cleanLabel: entry.label,
      tone: meta.tone,
      badges: meta.badges,
      hint: entry.hint || entry.methods[0]?.hint || "",
      isGroup: !!entry.group,
    };
    const arr = buckets.get(meta.category);
    if (arr) arr.push(card);
    else buckets.set(meta.category, [card]);
  }

  const orderedNames: CategoryName[] = ["官方服", "主流渠道服", "其他与扫码入口"];
  const result: { name: CategoryName; cards: Level1Card[] }[] = [];
  for (const name of orderedNames) {
    const cards = buckets.get(name);
    if (cards && cards.length > 0) {
      result.push({ name, cards });
      buckets.delete(name);
    }
  }
  for (const [name, cards] of buckets.entries()) {
    if (cards.length > 0) result.push({ name, cards });
  }
  return result;
});

/** Level 2 顶部渠道说明信息 */
const activeBanner = computed(() => {
  const entry = activeEntry.value;
  if (!entry) return null;
  const meta = resolveMeta(entry);
  return {
    id: entry.id,
    initial: entry.initial,
    label: entry.label,
    tone: meta.tone,
    badges: meta.badges,
    summary: meta.summary,
  };
});

function buildMethodBadges(
  entry: ExtendedLoginEntry,
  m: LoginMethodView,
  index: number,
  total: number
): MethodBadge[] {
  const out: MethodBadge[] = [];
  const isPureHttpQr = entry.id === "myapp" || entry.id === "m4399";
  const isRecommended =
    index === 0 && (total > 1 || m.kind === "password" || m.kind === "scan");

  if (isRecommended) {
    out.push({ text: "推荐", variant: "rec" });
  }

  switch (m.kind) {
    case "password":
      out.push({ text: "纯协议", variant: "proto" });
      break;
    case "scan":
      out.push({ text: "纯协议", variant: "proto" });
      out.push({ text: "扫码", variant: "muted" });
      break;
    case "sms":
      out.push({ text: "短信", variant: "muted" });
      break;
    case "qr":
      if (isPureHttpQr) out.push({ text: "纯协议", variant: "proto" });
      out.push({ text: "扫码", variant: "muted" });
      break;
    case "channelscan":
      out.push({ text: "扫码", variant: "muted" });
      break;
    case "web":
      out.push({ text: "网页", variant: "muted" });
      if (index > 0) out.push({ text: "备用", variant: "muted" });
      break;
    case "package":
      out.push({ text: "扫码", variant: "muted" });
      if (index > 0) out.push({ text: "备用", variant: "muted" });
      break;
    default:
      if (m.kind) out.push({ text: m.kind, variant: "muted" });
      break;
  }
  return out;
}

/** Level 2 登录方式卡片列表 */
const level2Methods = computed<Level2Method[]>(() => {
  const list = (props.entries ?? []) as ExtendedLoginEntry[];
  const targetEntries =
    props.mode !== "add"
      ? list.filter((e) => e.action === props.mode)
      : activeEntry.value
        ? [activeEntry.value]
        : [];

  const out: Level2Method[] = [];
  for (const entry of targetEntries) {
    const total = entry.methods.length;
    entry.methods.forEach((m, index) => {
      const methodVal = m.method || m.label;
      out.push({
        key: `${entry.id}:${m.kind}:${methodVal}`,
        action: entry.action,
        label: m.label,
        hint: m.hint,
        kind: m.kind,
        method: methodVal,
        badges: buildMethodBadges(entry, m, index, total),
      });
    });
  }
  return out;
});

const headerTitle = computed(() => {
  if (props.mode === "add") {
    return activeEntry.value ? `添加账号 · ${cleanName(activeEntry.value.label)}` : "添加账号";
  }
  return activeEntry.value ? `刷新凭证 · ${cleanName(activeEntry.value.label)}` : "刷新凭证";
});

const headerSub = computed(() => {
  if (props.mode !== "add") return "重新验证并更新登录态";
  return activeEntry.value ? "选择适合的登录方式" : "按服区与渠道选择接入方式";
});

const footerTip = computed(() => {
  if (props.mode !== "add") {
    return "请使用与原账号一致的账号信息登录，系统会自动校验身份并刷新本地凭证。";
  }
  if (activeEntry.value) {
    return "优先选用标有「推荐」的纯协议方式，可获得更稳定的自动续期与多号管理体验。";
  }
  return "支持纯协议的渠道可自动续期或静默重登；右侧带 › 的入口内含多种登录方式。";
});

function onPickLevel1(card: Level1Card) {
  if (card.isGroup) {
    groupId.value = card.entry.id;
    return;
  }
  const first = card.entry.methods[0];
  emit("pick", {
    action: card.entry.action,
    kind: first?.kind ?? "",
    method: first?.method || first?.label || "",
  });
}

function onPickLevel2(m: Level2Method) {
  emit("pick", { action: m.action, kind: m.kind, method: m.method });
}

function close() {
  emit("update:show", false);
}
</script>

<template>
  <div v-if="props.show" class="mask" role="dialog" aria-modal="true" @click.self="close">
    <div class="modal">
      <header class="mhead">
        <div class="mhead-left">
          <button
            v-if="props.mode === 'add' && groupId"
            type="button"
            class="mback"
            title="返回渠道列表"
            @click="groupId = null"
          >
            <ChevronLeft :size="15" />
          </button>
          <div class="mhead-title">
            <b>{{ headerTitle }}</b>
            <span class="mhead-sub">{{ headerSub }}</span>
          </div>
        </div>
        <button type="button" class="mclose" title="关闭" @click="close">
          <X :size="15" />
        </button>
      </header>

      <div class="mbody">
        <!-- Level 1：单栏分组卡片 -->
        <template v-if="props.mode === 'add' && !groupId">
          <section v-for="sec in sections" :key="sec.name" class="card-group">
            <h3 class="card-title">{{ sec.name }}</h3>
            <div class="card-list">
              <button
                v-for="card in sec.cards"
                :key="card.entry.id"
                type="button"
                class="entry"
                @click="onPickLevel1(card)"
              >
                <span class="entry-ico" :class="`tone-${card.tone}`">
                  <ChannelIcon :channel="card.entry.id" :size="20" tinted />
                </span>
                <span class="entry-main">
                  <span class="entry-top">
                    <b class="entry-name">{{ card.cleanLabel }}</b>
                    <span class="badge-row">
                      <span
                        v-for="b in card.badges"
                        :key="b"
                        class="cap-badge"
                        :class="{ 'cap-gold': b === '纯协议' || b === '免选区' || b === '自动续期' }"
                      >
                        {{ b }}
                      </span>
                    </span>
                  </span>
                  <small class="entry-hint">{{ card.hint }}</small>
                </span>
                <ChevronRight v-if="card.isGroup" :size="15" class="entry-arrow" />
              </button>
            </div>
          </section>
        </template>

        <!-- Level 2：渠道详情说明 + 登录方式列表 -->
        <template v-else>
          <div v-if="activeBanner" class="info-banner">
            <div class="banner-top">
              <span class="entry-ico sm" :class="`tone-${activeBanner.tone}`">
                <ChannelIcon :channel="activeBanner.id" :size="17" tinted />
              </span>
              <div class="banner-head">
                <div class="banner-title">
                  <b>{{ activeBanner.label }}</b>
                  <span class="badge-row">
                    <span
                      v-for="b in activeBanner.badges"
                      :key="b"
                      class="cap-badge"
                      :class="{ 'cap-gold': b === '纯协议' || b === '免选区' || b === '自动续期' }"
                    >
                      {{ b }}
                    </span>
                  </span>
                </div>
              </div>
              <ShieldCheck :size="16" class="banner-shield" />
            </div>
            <p class="banner-summary">{{ activeBanner.summary }}</p>
          </div>

          <section class="card-group">
            <h3 class="card-title">可用登录方式</h3>
            <div class="card-list">
              <button
                v-for="m in level2Methods"
                :key="m.key"
                type="button"
                class="method-card"
                @click="onPickLevel2(m)"
              >
                <div class="method-main">
                  <div class="method-top">
                    <b class="entry-name">{{ m.label }}</b>
                    <span class="badge-row">
                      <span
                        v-for="mb in m.badges"
                        :key="mb.text"
                        class="method-badge"
                        :class="`mb-${mb.variant}`"
                      >
                        {{ mb.text }}
                      </span>
                    </span>
                  </div>
                  <small class="method-hint">{{ m.hint }}</small>
                </div>
                <ChevronRight :size="15" class="entry-arrow" />
              </button>
            </div>
          </section>
        </template>
      </div>

      <footer class="mfoot">
        <Info :size="13" class="mfoot-ico" />
        <span>{{ footerTip }}</span>
      </footer>
    </div>
  </div>
</template>

<style scoped>
.mask {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: grid;
  place-items: center;
  padding: 16px;
  background: rgba(8, 9, 12, 0.68);
  backdrop-filter: blur(8px);
}

.modal {
  --acc: #d8b47c;
  --acc-text: #e6c88f;
  --on: #17110a;
  --tx: #f0eee8;
  --dim: #9aa0ac;
  --faint: #6f7785;
  --line: rgba(255, 255, 255, 0.08);
  --line2: rgba(255, 255, 255, 0.14);
  width: 480px;
  max-width: calc(100vw - 32px);
  max-height: min(640px, calc(100vh - 48px));
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border: 1px solid rgba(255, 255, 255, 0.09);
  border-radius: 16px;
  background: #141418;
  color: var(--tx);
  box-shadow: 0 24px 64px rgba(0, 0, 0, 0.55);
}

/* 顶栏 */
.mhead {
  height: 52px;
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 0 16px 0 20px;
  border-bottom: 1px solid var(--line);
}

.mhead-left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.mhead-title {
  display: flex;
  align-items: baseline;
  gap: 10px;
  min-width: 0;
}

.mhead-title b {
  font-size: 15.5px;
  font-weight: 600;
  letter-spacing: 0.01em;
  color: var(--tx);
  white-space: nowrap;
}

.mhead-sub {
  font-size: 12px;
  color: var(--faint);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.mback,
.mclose {
  flex: none;
  display: grid;
  place-items: center;
  width: 30px;
  height: 30px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--dim);
  cursor: pointer;
  transition: background-color 0.15s ease-out, color 0.15s ease-out;
}

.mback {
  margin-left: -6px;
}

.mback:hover,
.mclose:hover {
  background: rgba(255, 255, 255, 0.08);
  color: var(--tx);
}

/* 内容区 */
.mbody {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 16px 20px 18px;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.mbody::-webkit-scrollbar {
  width: 6px;
}

.mbody::-webkit-scrollbar-track {
  background: transparent;
}

.mbody::-webkit-scrollbar-thumb {
  border-radius: 99px;
  background: rgba(255, 255, 255, 0.12);
}

.mbody::-webkit-scrollbar-thumb:hover {
  background: rgba(255, 255, 255, 0.22);
}

/* 分组标题（对齐 SettingsPanel .card-title） */
.card-group {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.card-title {
  margin: 0;
  padding-left: 2px;
  font-size: 12px;
  font-weight: 500;
  letter-spacing: 0.04em;
  color: var(--faint);
}

.card-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

/* 渠道卡片 */
.entry,
.method-card {
  display: flex;
  align-items: center;
  gap: 12px;
  width: 100%;
  padding: 12px 14px;
  border: 1px solid var(--line);
  border-radius: 12px;
  background: rgba(255, 255, 255, 0.028);
  color: var(--tx);
  font-family: inherit;
  text-align: left;
  cursor: pointer;
  transition:
    transform 0.15s ease-out,
    background-color 0.15s ease-out,
    border-color 0.15s ease-out;
}

.entry:hover,
.method-card:hover {
  transform: translateY(-1px);
  background: rgba(255, 255, 255, 0.055);
  border-color: rgba(216, 180, 124, 0.36);
}

.entry-ico {
  flex: none;
  display: grid;
  place-items: center;
  width: 36px;
  height: 36px;
  border-radius: 10px;
  font-size: 13.5px;
  font-weight: 700;
  border: 1px solid transparent;
}

.entry-ico.sm {
  width: 30px;
  height: 30px;
  border-radius: 8px;
  font-size: 12px;
}

.tone-gold {
  background: rgba(216, 180, 124, 0.16);
  border-color: rgba(216, 180, 124, 0.32);
  color: var(--acc-text);
}

.tone-blue {
  background: rgba(122, 162, 232, 0.14);
  border-color: rgba(122, 162, 232, 0.28);
  color: #a5c4f7;
}

.tone-teal {
  background: rgba(116, 198, 166, 0.13);
  border-color: rgba(116, 198, 166, 0.28);
  color: #93d8bc;
}

.entry-main,
.method-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.entry-top,
.method-top {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 7px;
}

.entry-name {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--tx);
  line-height: 1.3;
}

.badge-row {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
}

.cap-badge {
  padding: 1px 6px;
  border-radius: 99px;
  background: rgba(255, 255, 255, 0.05);
  border: 1px solid var(--line);
  font-size: 10.5px;
  font-weight: 500;
  color: var(--dim);
  line-height: 1.45;
  white-space: nowrap;
}

.cap-badge.cap-gold {
  background: rgba(216, 180, 124, 0.13);
  border-color: rgba(216, 180, 124, 0.28);
  color: var(--acc-text);
}

.entry-hint {
  font-size: 12px;
  color: var(--dim);
  line-height: 1.4;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.entry-arrow {
  flex: none;
  color: var(--faint);
  transition: transform 0.15s ease-out, color 0.15s ease-out;
}

.entry:hover .entry-arrow,
.method-card:hover .entry-arrow {
  transform: translateX(2px);
  color: var(--acc-text);
}

/* 二级渠道详情横幅 */
.info-banner {
  display: flex;
  flex-direction: column;
  gap: 9px;
  padding: 13px 15px;
  border-radius: 12px;
  border: 1px solid rgba(216, 180, 124, 0.24);
  background: linear-gradient(
    135deg,
    rgba(216, 180, 124, 0.1) 0%,
    rgba(255, 255, 255, 0.025) 70%
  );
}

.banner-top {
  display: flex;
  align-items: center;
  gap: 10px;
}

.banner-head {
  flex: 1;
  min-width: 0;
}

.banner-title {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 7px;
}

.banner-title b {
  font-size: 14px;
  font-weight: 600;
  color: var(--tx);
}

.banner-shield {
  flex: none;
  color: var(--acc);
  opacity: 0.85;
}

.banner-summary {
  margin: 0;
  font-size: 12px;
  line-height: 1.6;
  color: var(--dim);
}

/* 二级方式徽标 */
.method-badge {
  padding: 1px 7px;
  border-radius: 99px;
  font-size: 10.5px;
  font-weight: 500;
  line-height: 1.45;
  white-space: nowrap;
}

.method-badge.mb-rec {
  background: rgba(216, 180, 124, 0.18);
  border: 1px solid rgba(216, 180, 124, 0.36);
  color: var(--acc-text);
  font-weight: 600;
}

.method-badge.mb-proto {
  background: rgba(255, 255, 255, 0.06);
  border: 1px solid var(--line2);
  color: var(--tx);
}

.method-badge.mb-muted {
  background: rgba(255, 255, 255, 0.035);
  border: 1px solid var(--line);
  color: var(--dim);
}

.method-hint {
  font-size: 12px;
  color: var(--dim);
  line-height: 1.5;
}

/* 底部提示栏 */
.mfoot {
  flex: none;
  display: flex;
  align-items: flex-start;
  gap: 7px;
  padding: 11px 20px;
  border-top: 1px solid var(--line);
  background: rgba(255, 255, 255, 0.018);
  font-size: 11.5px;
  line-height: 1.55;
  color: var(--dim);
}

.mfoot-ico {
  flex: none;
  margin-top: 2px;
  color: var(--acc);
  opacity: 0.85;
}

@media (max-width: 520px) {
  .mhead-sub {
    display: none;
  }
}
</style>
