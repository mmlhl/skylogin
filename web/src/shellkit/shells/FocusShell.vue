<script setup lang="ts">
/**
 * 壳 02 · 此刻：极简暗色专注中心舞台 + 底部账号切换队列。
 * 一屏聚焦当前账号的暗色毛玻璃主台，常用动作与详情收放自如。
 */
import { computed, ref } from "vue";
import {
  Square,
  Layers,
  Eye,
  EyeOff,
  Settings,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  LayoutDashboard,
  SlidersHorizontal,
  ArrowUp,
  ArrowDown,
  ExternalLink,
  CopyPlus,
  Users,
  ChevronDown,
  AlertCircle,
} from "lucide-vue-next";
import { useAccountBrowser } from "../useAccountBrowser";
import AccountBrowserBar from "../AccountBrowserBar.vue";
import AccountSectionHeader from "../AccountSectionHeader.vue";
import AccountTags from "../AccountTags.vue";
import { channelLabel, fmtRun, type Account, type LauncherStore } from "../contract";
import { demoUi } from "../ui";

const props = defineProps<{ store: LauncherStore }>();
const store = props.store;

const browser = useAccountBrowser(store);
const cur = computed(() => store.current);
const runningSelf = computed(() => !!cur.value?.running);
const expired = computed(() => cur.value?.cred === "expired");
const detailOpen = ref(false);

function loginBadge(a: Account): string {
  if (a.hasPassword) return "已存密";
  switch (a.loginMethod) {
    case "qrcode":
      return "扫码";
    case "channelscan":
      return "游戏内扫码";
    case "sms":
      return "短信";
    case "password":
      return a.source === "mpaydll" ? "官窗密码" : "账号密码";
  }
  switch (a.source) {
    case "weblogin":
      return "网页登录";
    case "channel":
      return "纯协议";
    case "mpaydll":
      return "官窗密码";
  }
  return "";
}

function loginDetail(a: Account): string {
  if (a.hasPassword) return "账号密码（已存密，过期可静默重登）";
  switch (a.loginMethod) {
    case "qrcode":
      return "手机扫码登录";
    case "channelscan":
      return "渠道服游戏内扫码";
    case "sms":
      return "手机验证码登录";
    case "password":
      return a.source === "mpaydll" ? "账号密码（官方登录窗）" : "账号密码";
  }
  switch (a.source) {
    case "weblogin":
      return "渠道网页登录";
    case "channel":
      return "渠道纯协议登录";
    case "mpaydll":
      return "账号密码（官方登录窗）";
  }
  return "—";
}

function credDetail(a: Account): string {
  if (a.cred === "expired") {
    return a.hasPassword ? "已过期（支持静默重登）" : "已过期，需要刷新凭证";
  }
  if (a.hasPassword) {
    return a.tokenSaLabel ? `${a.tokenSaLabel} · 已存密自动重登` : "正常 · 已存密自动重登";
  }
  return a.tokenSaLabel ? `${a.tokenSaLabel} · 启动自动刷新` : "正常 · 启动时自动刷新";
}

function regionDetail(a: Account): string {
  if (a.hosted) return "寄宿槽位（随宿主凭证）";
  if (a.regionLabel) return a.regionLabel;
  return a.channel === "netease" ? "未指定（启动时询问）" : "默认区服";
}

const lastCheckText = computed(() => {
  const t = cur.value?.lastCheck;
  if (!t) return "";
  const d = new Date(t * 1000);
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getMonth() + 1}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
});
</script>

<template>
  <div class="win">
    <div class="stage">
      <div class="top-actions">
        <button class="btn groups-entry" @click="demoUi.openGroups()"><Layers />启动组</button>
        <button class="ico" title="监控墙（实时小窗）" @click="store.toggleWall()"><LayoutDashboard /></button>
        <button class="ico" title="设置" @click="store.openSettings()"><Settings /></button>
        <button class="ico" :title="store.maskAll ? '显示完整信息' : '打码'" @click="store.toggleMask()">
          <EyeOff v-if="store.maskAll" /><Eye v-else />
        </button>
      </div>

      <div
        v-if="cur"
        class="focus-card"
        :class="{ live: runningSelf, bad: expired }"
      >
        <div class="feyebrow">
          <span class="pill">{{ channelLabel(cur.channel) }}</span>
          <span v-if="runningSelf" class="pill live"><em class="dot ok live" />运行中 · {{ fmtRun(cur.runSeconds) }}</span>
          <span v-else-if="expired" class="pill exp"><em class="dot bad" />凭证过期</span>
          <span v-else class="pill ok"><em class="dot ok" />就绪</span>
          <span v-if="cur.copyKey" class="pill copy">副本</span>
          <span v-else-if="cur.regionLabel" class="pill">{{ cur.regionLabel }}</span>
          <span v-if="loginBadge(cur)" class="pill method" :class="{ pwd: cur.hasPassword }">{{ loginBadge(cur) }}</span>
        </div>

        <div class="ftitle">
          <h1 :title="store.maskAll ? cur.maskedName : cur.name">{{ store.maskAll ? cur.maskedName : cur.name }}</h1>
        </div>

        <p class="fmeta mono">
          <span>{{ store.maskAll ? cur.maskedId : cur.fullId }}</span>
          <template v-if="cur.level"> · 等级 {{ cur.level }}</template>
          <template v-if="cur.lastLogin"> · 最近登录 {{ cur.lastLogin }}</template>
        </p>

        <div class="ftags">
          <AccountTags :store="store" :account="cur" editable />
        </div>

        <div v-if="expired" class="fnotice bad">
          <AlertCircle />
          <span>{{ cur.lastError || "登录凭证已过期，刷新凭证后即可继续启动" }}</span>
        </div>
        <p v-else-if="runningSelf" class="fstatus ok">客户端正在运行中，已持续 {{ fmtRun(cur.runSeconds) }}</p>
        <p v-else class="fstatus">
          {{ cur.hasPassword ? "已存账号密码，凭证失效时支持静默自动重登" : "凭证状态正常，启动光遇时会自动校验与续期" }}
        </p>

        <div class="facts">
          <button v-if="runningSelf" class="big ghost" @click="store.stop(cur.id)"><Square />停止运行</button>
          <button
            v-else
            class="big"
            :class="{ warn: expired }"
            :disabled="!expired && !!store.launchingId"
            @click="expired ? store.refreshCred(cur.id) : store.launch(cur.id)"
          >
            <RefreshCw v-if="expired" /><Play v-else />
            {{ expired ? "刷新凭证" : store.launchingId === cur.id ? "启动中…" : "启动光遇" }}
          </button>
        </div>

        <div class="sec-pills">
          <button class="spill" @click="store.refreshCred(cur.id)"><RefreshCw />刷新凭证</button>
          <button v-if="cur.canSubAccounts" class="spill" @click="demoUi.openSubAccounts(cur.id)"><Users />小号管理</button>
          <button class="spill" @click="demoUi.openDuplicate(cur.id)"><CopyPlus />创建副本</button>
          <button class="spill" @click="demoUi.openQuality(cur.id)"><SlidersHorizontal />游戏设置</button>
          <button class="spill" @click="demoUi.openRename(cur.id)"><Pencil />修改别名</button>
          <button class="spill" @click="demoUi.openMulti()"><Layers />多开</button>
          <button class="spill" title="发送桌面快捷方式（管理员启动）" @click="store.createAccountShortcut?.(cur.id)"><ExternalLink />桌面快捷方式</button>
        </div>

        <div class="detail-box">
          <button class="detail-toggle" type="button" :aria-expanded="detailOpen" @click="detailOpen = !detailOpen">
            <span>详细信息</span>
            <span class="detail-hint">
              <template v-if="cur.lastError && !detailOpen">含异常说明 · </template>
              {{ detailOpen ? "收起" : "展开查看" }}
              <ChevronDown class="chev" :class="{ open: detailOpen }" />
            </span>
          </button>

          <div v-if="detailOpen" class="detail-drawer">
            <div class="dcell">
              <span>登录方式</span>
              <b>{{ loginDetail(cur) }}</b>
            </div>
            <div class="dcell">
              <span>凭证与续期</span>
              <b :class="{ bad: expired }">{{ credDetail(cur) }}</b>
            </div>
            <div class="dcell">
              <span>区服 / 槽位</span>
              <b>{{ regionDetail(cur) }}</b>
            </div>
            <div class="dcell">
              <span>最近登录</span>
              <b class="mono">{{ cur.lastLogin || "暂无记录" }}</b>
            </div>
            <div v-if="cur.created" class="dcell">
              <span>添加时间</span>
              <b class="mono">{{ cur.created }}</b>
            </div>
            <div v-if="lastCheckText" class="dcell">
              <span>上次验证</span>
              <b class="mono">{{ lastCheckText }}</b>
            </div>
            <div v-if="cur.lastError" class="dcell full bad-cell">
              <span>异常原因</span>
              <b class="bad">{{ cur.lastError }}</b>
            </div>
          </div>
        </div>
      </div>

      <div v-else class="focus-card empty-card">
        <div class="ftitle"><h1>还没有账号</h1></div>
        <p class="fstatus">登录一次即可纳入管理，之后在这里一键专注启动</p>
        <div class="facts"><button class="big" @click="store.addAccount()"><Plus />添加账号</button></div>
      </div>
    </div>

    <div class="queue">
      <div class="queue-head">
        <span class="qlabel">切换账号 · {{ store.accounts.length }}</span>
        <button class="ico" title="添加账号" @click="store.addAccount()"><Plus /></button>
      </div>
      <AccountBrowserBar :browser="browser" :store="store" />
      <div class="queue-sections">
        <section v-for="sec in browser.sections.value" :key="sec.key" class="queue-section">
          <AccountSectionHeader v-if="browser.view.value !== 'flat'" :browser="browser" :section="sec" />
          <div v-if="!browser.isCollapsed(sec)" class="qchips">
            <div v-for="(a, index) in sec.rows" :key="a.id" class="queue-item" :data-account-id="a.id">
              <input
                type="checkbox"
                :checked="store.selectedIds.includes(a.id)"
                :aria-label="'勾选：' + browser.displayName(a)"
                @change="store.toggleSelect(a.id)"
              />
              <button
                class="qchip"
                :class="{ on: a.current, live: a.running, warn: a.cred === 'expired' }"
                :aria-pressed="a.current"
                :title="browser.displayName(a) + ' · ' + channelLabel(a.channel) + (a.tags.length ? ' · ' + a.tags.join('、') : '')"
                @click="store.select(a.id)"
              >
                <i>{{ browser.displayName(a).slice(0, 1) }}</i>
                <span class="qname">{{ browser.displayName(a) }}</span>
                <em v-if="a.running" class="dot ok live qstatus" title="运行中" />
                <em v-else-if="a.cred === 'expired'" class="dot bad qstatus" title="凭证过期" />
                <em v-else class="dot ok qstatus" title="就绪" />
              </button>
              <div v-if="sec.draggable" class="queue-moves">
                <button title="账号上移" :disabled="browser.busy.value || index === 0" @click="browser.moveAccount(sec, a.id, -1)"><ArrowUp /></button>
                <button title="账号下移" :disabled="browser.busy.value || index === sec.rows.length - 1" @click="browser.moveAccount(sec, a.id, 1)"><ArrowDown /></button>
              </div>
            </div>
          </div>
        </section>
        <p v-if="!browser.visibleCount.value" class="queue-empty">
          {{ store.accounts.length ? "没有找到匹配账号，试试其他关键词" : "还没有账号，点击上方加号添加" }}
        </p>
      </div>
    </div>
  </div>
</template>

<style scoped>
.win {
  --bg: #090a0e;
  --s1: #12141b;
  --s2: #181b24;
  --tx: #f0eee8;
  --dim: #9aa0ac;
  --faint: #6f7785;
  --line: rgba(255, 255, 255, 0.08);
  --line2: rgba(255, 255, 255, 0.14);
  --acc: #d8b47c;
  --acc-text: #e6c88f;
  --on: #17110a;
  --ok: #7fce9f;
  --okbg: rgba(127, 206, 159, 0.1);
  --bad: #e08d7c;
  --badbg: rgba(224, 141, 124, 0.1);
  display: flex;
  flex-direction: column;
  height: 100%;
  background:
    radial-gradient(640px 360px at 50% 28%, rgba(216, 180, 124, 0.08), transparent 72%),
    var(--bg);
  color: var(--tx);
}

.stage {
  position: relative;
  flex: 1;
  min-height: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: auto;
  padding: 58px 36px 28px;
}

.top-actions {
  position: absolute;
  top: 12px;
  right: 16px;
  z-index: 4;
  display: flex;
  align-items: center;
  gap: 8px;
}

.focus-card {
  width: 100%;
  max-width: 640px;
  min-width: 0;
  margin: auto 0;
  padding: 28px 32px 24px;
  border-radius: 22px;
  border: 1px solid var(--line2);
  background:
    linear-gradient(165deg, rgba(255, 255, 255, 0.045) 0%, rgba(255, 255, 255, 0.01) 52%),
    rgba(17, 19, 25, 0.8);
  backdrop-filter: blur(22px);
  box-shadow:
    inset 0 1px 0 rgba(255, 255, 255, 0.07),
    0 28px 64px -24px rgba(0, 0, 0, 0.78);
  transition: border-color 0.2s ease-out, box-shadow 0.2s ease-out;
}
.focus-card.live {
  border-color: color-mix(in srgb, var(--ok) 36%, var(--line2));
  box-shadow:
    inset 0 1px 0 rgba(127, 206, 159, 0.14),
    0 28px 64px -24px rgba(0, 0, 0, 0.78),
    0 0 42px -22px rgba(127, 206, 159, 0.22);
}
.focus-card.bad {
  border-color: color-mix(in srgb, var(--bad) 36%, var(--line2));
  box-shadow:
    inset 0 1px 0 rgba(224, 141, 124, 0.12),
    0 28px 64px -24px rgba(0, 0, 0, 0.78);
}
.empty-card {
  text-align: center;
  padding: 40px 32px;
}
.empty-card .facts {
  justify-content: center;
}

.feyebrow {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 7px;
  margin: 0;
}
.pill.copy {
  color: var(--acc-text);
  border-color: color-mix(in srgb, var(--acc) 35%, transparent);
  background: color-mix(in srgb, var(--acc) 10%, transparent);
}
.pill.method.pwd {
  color: var(--acc-text);
  border-color: color-mix(in srgb, var(--acc) 32%, transparent);
  background: color-mix(in srgb, var(--acc) 9%, transparent);
}

.ftitle {
  display: flex;
  align-items: center;
  gap: 12px;
  min-width: 0;
  margin-top: 16px;
}
.ftitle h1 {
  margin: 0;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: clamp(26px, 3.8vw, 40px);
  font-weight: 700;
  letter-spacing: -0.025em;
  line-height: 1.12;
  color: var(--tx);
}

.fmeta {
  margin: 8px 0 0;
  color: var(--dim);
  overflow-wrap: anywhere;
}
.ftags {
  margin-top: 10px;
}

.fnotice.bad {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  margin-top: 14px;
  padding: 9px 12px;
  border-radius: 10px;
  border: 1px solid color-mix(in srgb, var(--bad) 28%, transparent);
  background: var(--badbg);
  color: var(--bad);
  font-size: 12.5px;
  line-height: 1.45;
}
.fnotice.bad svg {
  width: 15px;
  height: 15px;
  flex: none;
  margin-top: 2px;
}
.fstatus {
  margin: 14px 0 0;
  font-size: 13px;
  color: var(--dim);
}
.fstatus.ok {
  color: var(--ok);
}

.facts {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 22px;
}
.big {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 9px;
  height: 48px;
  padding: 0 36px;
  border: 0;
  border-radius: 24px;
  background: var(--acc);
  color: var(--on);
  font-family: inherit;
  font-size: 15px;
  font-weight: 600;
  letter-spacing: -0.01em;
  cursor: pointer;
  box-shadow:
    inset 0 1px 0 rgba(255, 255, 255, 0.25),
    0 10px 26px -12px rgba(216, 180, 124, 0.55);
  transition: filter 0.16s ease-out, transform 0.16s ease-out;
}
.big svg {
  width: 16px;
  height: 16px;
}
.big:hover:not(:disabled) {
  filter: brightness(1.06);
  transform: translateY(-1px);
}
.big:disabled {
  opacity: 0.65;
  cursor: wait;
}
.big.warn {
  background: color-mix(in srgb, var(--bad) 84%, #000);
  color: #fff;
  box-shadow: 0 10px 26px -12px rgba(224, 141, 124, 0.45);
}
.big.ghost {
  background: color-mix(in srgb, var(--tx) 9%, transparent);
  color: var(--tx);
  border: 1px solid var(--line2);
  box-shadow: none;
}

.sec-pills {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 7px;
  margin-top: 16px;
}
.spill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 30px;
  padding: 0 12px;
  border: 1px solid var(--line);
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.025);
  color: var(--dim);
  font-family: inherit;
  font-size: 12px;
  cursor: pointer;
  transition: background-color 0.15s ease-out, color 0.15s ease-out, border-color 0.15s ease-out;
}
.spill svg {
  width: 13px;
  height: 13px;
}
.spill:hover {
  border-color: color-mix(in srgb, var(--acc) 36%, var(--line2));
  background: color-mix(in srgb, var(--acc) 9%, transparent);
  color: var(--tx);
}

.detail-box {
  margin-top: 18px;
  padding-top: 14px;
  border-top: 1px solid var(--line);
}
.detail-toggle {
  display: flex;
  align-items: center;
  justify-content: space-between;
  width: 100%;
  padding: 4px 2px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--dim);
  font-family: inherit;
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
  transition: color 0.15s ease-out;
}
.detail-toggle:hover {
  color: var(--acc-text);
}
.detail-hint {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  color: var(--faint);
}
.chev {
  width: 15px;
  height: 15px;
  transition: transform 0.18s ease-out;
}
.chev.open {
  transform: rotate(180deg);
}

.detail-drawer {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px 16px;
  margin-top: 12px;
  padding: 13px 14px;
  border-radius: 12px;
  border: 1px solid var(--line);
  background: rgba(0, 0, 0, 0.28);
}
.dcell {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}
.dcell.full {
  grid-column: 1 / -1;
}
.dcell span {
  font-size: 11px;
  color: var(--faint);
}
.dcell b {
  font-size: 12.5px;
  font-weight: 500;
  color: var(--tx);
  overflow-wrap: anywhere;
}
.dcell b.bad {
  color: var(--bad);
}

.queue {
  flex: none;
  display: flex;
  flex-direction: column;
  align-items: stretch;
  gap: 0;
  max-height: 40%;
  min-height: 164px;
  padding: 10px 24px 14px;
  border-top: 1px solid var(--line);
  background: rgba(12, 13, 18, 0.9);
}
.queue-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 4px;
}
.qlabel {
  font-size: 11.5px;
  letter-spacing: 0.04em;
  color: var(--faint);
  flex: none;
}
.queue :deep(.account-browser-bar) {
  padding: 0 0 7px;
}
.queue-sections {
  min-height: 0;
  overflow: auto;
}
.queue-section {
  min-width: 0;
}
.qchips {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  padding: 3px 0 8px;
}
.queue-item {
  display: flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  max-width: 100%;
}
.queue-item > input {
  flex: none;
  width: 13px;
  height: 13px;
  margin: 0;
  accent-color: var(--acc);
  cursor: pointer;
}
.qchip {
  position: relative;
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  max-width: 260px;
  height: 36px;
  padding: 0 12px 0 6px;
  border: 1px solid var(--line);
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.02);
  color: var(--dim);
  font-family: inherit;
  font-size: 13px;
  cursor: pointer;
  transition: border-color 0.15s ease-out, background-color 0.15s ease-out, color 0.15s ease-out;
}
.qchip:hover {
  border-color: var(--line2);
  color: var(--tx);
}
.qchip i {
  flex: none;
  display: grid;
  place-items: center;
  width: 24px;
  height: 24px;
  border-radius: 50%;
  background: color-mix(in srgb, var(--tx) 9%, transparent);
  font-style: normal;
  font-size: 11px;
  font-weight: 600;
}
.qchip.on {
  border-color: color-mix(in srgb, var(--acc) 55%, transparent);
  color: var(--tx);
  background: color-mix(in srgb, var(--acc) 11%, transparent);
}
.qchip.on i {
  background: var(--acc);
  color: var(--on);
}
.qchip.live {
  border-color: color-mix(in srgb, var(--ok) 35%, transparent);
}
.qchip.warn {
  border-color: color-mix(in srgb, var(--bad) 32%, transparent);
}
.qchip.warn i {
  background: var(--badbg);
  color: var(--bad);
}
.qname {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.qstatus {
  flex: none;
  margin-left: 1px;
}
.queue-moves {
  display: flex;
  flex-direction: column;
  flex: none;
}
.queue-moves button {
  display: grid;
  place-items: center;
  padding: 0;
  width: 18px;
  height: 18px;
  background: transparent;
  border: 0;
  color: var(--dim);
  cursor: pointer;
}
.queue-moves svg {
  width: 12px;
  height: 12px;
}
.queue-moves button:disabled {
  opacity: 0.25;
  cursor: default;
}
.queue-empty {
  color: var(--dim);
  font-size: 12px;
}
.focus-card button:focus-visible,
.queue button:focus-visible,
.queue input:focus-visible {
  outline: 2px solid var(--acc);
  outline-offset: 2px;
}
@media (max-width: 700px) {
  .stage {
    padding: 56px 16px 20px;
  }
  .focus-card {
    padding: 22px 18px 18px;
  }
  .detail-drawer {
    grid-template-columns: 1fr;
  }
  .queue {
    padding-left: 16px;
    padding-right: 16px;
  }
  .qchip {
    max-width: min(260px, calc(100vw - 85px));
  }
}
</style>
