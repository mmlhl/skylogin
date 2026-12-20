<script setup lang="ts">
/**
 * 壳 01 · 账号库：暗色展馆卡片网格，类游戏平台。
 * 每张卡是一座独立展台，集中呈现身份、登录方式、凭证状态与快捷操作。
 */
import { onMounted, onUnmounted, ref } from "vue";
import {
  Square,
  Layers,
  Plus,
  Eye,
  EyeOff,
  Settings,
  MoreHorizontal,
  Play,
  RefreshCw,
  LayoutDashboard,
  ArrowUp,
  ArrowDown,
  Users,
  CopyPlus,
  SlidersHorizontal,
  Pencil,
  ExternalLink,
  Trash2,
  AlertCircle,
  Clock,
  KeyRound,
} from "lucide-vue-next";
import { channelLabel, fmtRun, type Account, type LauncherStore } from "../contract";
import { demoUi } from "../ui";
import { useAccountBrowser } from "../useAccountBrowser";
import AccountBrowserBar from "../AccountBrowserBar.vue";
import AccountSectionHeader from "../AccountSectionHeader.vue";
import AccountTags from "../AccountTags.vue";

const props = defineProps<{ store: LauncherStore }>();
const store = props.store;
const browser = useAccountBrowser(store);

const menuFor = ref("");
function menuOf(sectionKey: string, a: Account) {
  return menuFor.value === `${sectionKey}:${a.id}`;
}
function closeMenu() {
  menuFor.value = "";
}
function onKeyDown(e: KeyboardEvent) {
  if (e.key === "Escape" && menuFor.value) closeMenu();
}
onMounted(() => window.addEventListener("keydown", onKeyDown));
onUnmounted(() => window.removeEventListener("keydown", onKeyDown));

/** 卡片角标用的紧凑登录方式标签 */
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

/** 鼠标悬停在方式徽章上时显示更完整的登录来源说明 */
function loginHint(a: Account): string {
  if (a.hasPassword) return "已保存账号密码，凭证过期时可静默自动重登";
  switch (a.loginMethod) {
    case "qrcode":
      return "通过手机扫码登录";
    case "channelscan":
      return "通过渠道服游戏内扫码登录";
    case "sms":
      return "通过手机号验证码登录";
    case "password":
      return a.source === "mpaydll" ? "通过官方登录窗账号密码登录" : "通过账号密码登录";
  }
  switch (a.source) {
    case "weblogin":
      return "通过渠道网页授权登录";
    case "channel":
      return "通过渠道纯协议登录";
    case "mpaydll":
      return "通过官方登录窗登录";
  }
  return "登录方式未知";
}

function credSummary(a: Account): string {
  if (a.cred === "expired") return a.hasPassword ? "待自动重登" : "需重新登录";
  if (a.tokenSaLabel) return a.tokenSaLabel;
  if (a.hosted) return "寄宿槽位";
  return "启动自动刷新";
}
</script>

<template>
  <div class="win">
    <div class="toolbar">
      <div class="title-wrap">
        <h2>账号库<span class="count mono">{{ store.accounts.length }}</span></h2>
        <span v-if="store.runningAccounts.length" class="live-chip">
          <em class="dot ok live" />{{ store.runningAccounts.length }} 运行中
        </span>
      </div>
      <div class="tools">
        <button class="btn groups-entry" @click="demoUi.openGroups()"><Layers />启动组</button>
        <button class="btn" @click="demoUi.openMulti()"><Layers />多开</button>
        <button class="btn soft" @click="store.addAccount()"><Plus />添加账号</button>
        <span class="tsep" />
        <button class="ico" :title="store.maskAll ? '显示完整信息' : '打码'" @click="store.toggleMask()">
          <EyeOff v-if="store.maskAll" /><Eye v-else />
        </button>
        <button class="ico" title="监控墙（实时小窗）" @click="store.toggleWall()"><LayoutDashboard /></button>
        <button class="ico" title="设置" @click="store.openSettings()"><Settings /></button>
      </div>
    </div>

    <AccountBrowserBar class="browserbar" :browser="browser" :store="store" />

    <div class="account-sections">
      <div v-if="!browser.visibleCount.value" class="empty-box">
        <p class="empty">{{ store.accounts.length ? "没有匹配的账号，试试其他搜索条件" : "展馆还是空的，添加第一个账号开始吧" }}</p>
        <button v-if="!store.accounts.length" class="btn soft" @click="store.addAccount()"><Plus />添加账号</button>
      </div>
      <section v-for="sec in browser.sections.value" :key="sec.key" class="account-section">
        <AccountSectionHeader v-if="browser.view.value !== 'flat'" :browser="browser" :section="sec" />
        <div v-if="!browser.isCollapsed(sec)" class="grid">
          <div
            v-for="(a, index) in sec.rows"
            :key="a.id"
            class="gcard"
            :class="{
              on: a.current,
              picked: store.selectedIds.includes(a.id),
              run: a.running,
              bad: a.cred === 'expired',
              'menu-open': menuOf(sec.key, a),
            }"
            tabindex="0"
            :aria-label="'选择账号：' + browser.displayName(a)"
            @keydown.enter.self.prevent="store.select(a.id)"
            @keydown.space.self.prevent="store.select(a.id)"
            @click="store.select(a.id)"
          >
            <div class="gtop">
              <input
                type="checkbox"
                class="sel"
                :checked="store.selectedIds.includes(a.id)"
                title="选中该账号"
                @click.stop
                @change="store.toggleSelect(a.id)"
              />
              <span class="gava" :class="{ on: a.current, run: a.running, bad: a.cred === 'expired' }">
                {{ browser.displayName(a).slice(0, 1) }}
              </span>
              <div class="gbadges">
                <span class="pill ch">{{ channelLabel(a.channel) }}</span>
                <span v-if="a.copyKey" class="pill copy" title="账号副本：与原件共享登录凭证">副本</span>
                <span v-else-if="a.regionLabel" class="pill reg">{{ a.regionLabel }}</span>
                <span v-if="a.current" class="pill cur">当前</span>
              </div>
              <button
                class="ico gmore"
                title="更多操作"
                aria-haspopup="menu"
                :aria-expanded="menuOf(sec.key, a)"
                @click.stop="menuFor = menuOf(sec.key, a) ? '' : sec.key + ':' + a.id"
              >
                <MoreHorizontal />
              </button>
              <template v-if="menuOf(sec.key, a)">
                <div class="menubg" @click.stop="closeMenu()" />
                <div class="menu" role="menu" @click.stop>
                  <button role="menuitem" @click="store.refreshCred(a.id); closeMenu()"><RefreshCw />刷新凭证</button>
                  <button v-if="a.canSubAccounts" role="menuitem" @click="demoUi.openSubAccounts(a.id); closeMenu()"><Users />小号管理</button>
                  <button role="menuitem" @click="demoUi.openDuplicate(a.id); closeMenu()"><CopyPlus />创建副本</button>
                  <button role="menuitem" @click="demoUi.openQuality(a.id); closeMenu()"><SlidersHorizontal />游戏设置</button>
                  <button role="menuitem" @click="demoUi.openRename(a.id); closeMenu()"><Pencil />修改别名</button>
                  <button role="menuitem" @click="store.createAccountShortcut?.(a.id); closeMenu()"><ExternalLink />发送到桌面</button>
                  <div class="menu-sep" />
                  <button class="del" role="menuitem" @click="store.remove(a.id); closeMenu()"><Trash2 />删除账号</button>
                </div>
              </template>
            </div>

            <div class="gidentity">
              <p class="gname" :title="browser.displayName(a)">{{ browser.displayName(a) }}</p>
              <p class="gid mono" :title="browser.displayId(a)">
                {{ browser.displayId(a) }}<template v-if="a.level"> · 等级 {{ a.level }}</template>
              </p>
            </div>

            <div class="card-tags" @click.stop><AccountTags :store="store" :account="a" editable /></div>

            <div class="gmeta-strip">
              <div class="gmeta-info">
                <span v-if="loginBadge(a)" class="mbadge" :class="{ pwd: a.hasPassword }" :title="loginHint(a)">
                  <KeyRound v-if="a.hasPassword" />{{ loginBadge(a) }}
                </span>
                <span class="mcred" :title="credSummary(a)">{{ credSummary(a) }}</span>
                <span class="mlogin mono" :title="a.lastLogin ? '最近登录：' + a.lastLogin : '尚未登录过'">
                  <Clock />{{ a.lastLogin || "暂未登录" }}
                </span>
              </div>
              <div v-if="sec.draggable" class="account-order">
                <button class="ico sm" title="上移账号" :disabled="browser.busy.value || index === 0" @click.stop="browser.moveAccount(sec, a.id, -1)"><ArrowUp /></button>
                <button class="ico sm" title="下移账号" :disabled="browser.busy.value || index === sec.rows.length - 1" @click.stop="browser.moveAccount(sec, a.id, 1)"><ArrowDown /></button>
              </div>
            </div>

            <div v-if="a.cred === 'expired' && a.lastError" class="gerr" :title="a.lastError">
              <AlertCircle /><span>{{ a.lastError }}</span>
            </div>

            <div class="gfoot">
              <span v-if="a.running" class="gstate live"><em class="dot ok live" />运行中 · {{ fmtRun(a.runSeconds) }}</span>
              <span v-else-if="a.cred === 'expired'" class="gstate exp" :title="a.lastError || '登录凭证已过期，请刷新凭证'">
                <em class="dot bad" />凭证过期
              </span>
              <span v-else class="gstate"><em class="dot ok" />就绪</span>
              <button v-if="a.running" class="btn sm stop" @click.stop="store.stop(a.id)"><Square />停止</button>
              <button v-else-if="a.cred === 'expired'" class="btn sm danger" @click.stop="store.refreshCred(a.id)"><RefreshCw />刷新凭证</button>
              <button v-else class="btn sm primary" :disabled="!!store.launchingId" @click.stop="store.launch(a.id)">
                <Play />{{ store.launchingId === a.id ? "启动中…" : "启动" }}
              </button>
            </div>
          </div>
        </div>
      </section>
    </div>

    <div class="sbar">
      <span>
        <em class="dot ok" :class="{ live: store.runningAccounts.length }" />
        {{ store.runningAccounts.length ? store.runningAccounts.length + " 个客户端正在运行" : "没有客户端在运行" }}
      </span>
      <span class="mono sbar-right">
        共 {{ store.accounts.length }} 个账号<template v-if="store.selectedIds.length"> · 已选 {{ store.selectedIds.length }}</template>
      </span>
    </div>
  </div>
</template>

<style scoped>
.win {
  --bg: #0c0d11;
  --s1: #13151b;
  --s2: #191c24;
  --s3: #20242f;
  --tx: #f0eee8;
  --dim: #9aa0ac;
  --faint: #6f7785;
  --line: rgba(255, 255, 255, 0.07);
  --line2: rgba(255, 255, 255, 0.13);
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
  background: radial-gradient(900px 380px at 14% -8%, rgba(216, 180, 124, 0.06), transparent 60%), var(--bg);
  color: var(--tx);
}

.toolbar {
  display: flex;
  align-items: center;
  flex: none;
  padding: 18px 28px 14px;
}
.title-wrap {
  display: flex;
  align-items: center;
  gap: 12px;
}
.toolbar h2 {
  margin: 0;
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 19px;
  font-weight: 600;
  letter-spacing: -0.015em;
}
.count {
  display: inline-grid;
  place-items: center;
  min-width: 22px;
  height: 20px;
  padding: 0 6px;
  border-radius: 6px;
  background: color-mix(in srgb, var(--tx) 8%, transparent);
  font-size: 11px;
  color: var(--dim);
}
.live-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 22px;
  padding: 0 9px;
  border-radius: 999px;
  background: var(--okbg);
  border: 1px solid color-mix(in srgb, var(--ok) 28%, transparent);
  color: var(--ok);
  font-size: 11.5px;
}
.tools {
  margin-left: auto;
  display: flex;
  align-items: center;
  gap: 8px;
}
.tsep {
  width: 1px;
  height: 18px;
  margin: 0 4px;
  background: var(--line2);
}

.empty-box {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 12px;
  min-height: 240px;
}
.empty {
  margin: 0;
  font-size: 13px;
  color: var(--faint);
}
.win .browserbar {
  padding: 0 28px 14px;
}
.account-sections {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 4px 28px 24px;
}
.account-section + .account-section {
  margin-top: 20px;
}
.grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(308px, 100%), 1fr));
  gap: 14px;
  align-content: start;
}

.gcard {
  position: relative;
  min-width: 0;
  display: flex;
  flex-direction: column;
  padding: 15px 16px 14px;
  border: 1px solid var(--line);
  border-radius: 15px;
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.025) 0%, rgba(255, 255, 255, 0) 42%), var(--s1);
  box-shadow: 0 1px 0 rgba(255, 255, 255, 0.03) inset, 0 8px 24px -16px rgba(0, 0, 0, 0.65);
  cursor: pointer;
  transition:
    transform 0.18s cubic-bezier(0.22, 1, 0.36, 1),
    border-color 0.18s ease-out,
    background-color 0.18s ease-out,
    box-shadow 0.18s ease-out;
}
.gcard:hover {
  transform: translateY(-2px);
  border-color: color-mix(in srgb, var(--acc) 36%, var(--line2));
  background: linear-gradient(180deg, rgba(216, 180, 124, 0.05) 0%, rgba(255, 255, 255, 0) 48%), var(--s2);
  box-shadow:
    0 1px 0 rgba(255, 255, 255, 0.05) inset,
    0 16px 32px -18px rgba(0, 0, 0, 0.78),
    0 0 0 1px color-mix(in srgb, var(--acc) 18%, transparent);
}
.gcard.menu-open {
  z-index: 15;
}
.gcard.on {
  border-color: color-mix(in srgb, var(--acc) 55%, transparent);
  background:
    radial-gradient(240px 110px at 100% 0%, rgba(216, 180, 124, 0.11), transparent 70%),
    var(--s1);
  box-shadow:
    inset 0 1px 0 rgba(230, 200, 143, 0.16),
    inset 0 0 0 1px color-mix(in srgb, var(--acc) 22%, transparent),
    0 12px 28px -18px rgba(216, 180, 124, 0.25);
}
.gcard.run {
  border-color: color-mix(in srgb, var(--ok) 38%, transparent);
  background:
    radial-gradient(220px 100px at 100% 0%, rgba(127, 206, 159, 0.08), transparent 70%),
    var(--s1);
}
.gcard.on.run {
  border-color: color-mix(in srgb, var(--ok) 48%, var(--acc));
}
.gcard.bad {
  border-color: color-mix(in srgb, var(--bad) 36%, transparent);
  background:
    radial-gradient(220px 100px at 100% 0%, rgba(224, 141, 124, 0.07), transparent 70%),
    var(--s1);
}
.gcard.picked {
  background: color-mix(in srgb, var(--acc) 8%, var(--s1));
  border-color: color-mix(in srgb, var(--acc) 45%, transparent);
}

.gtop {
  position: relative;
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.sel {
  flex: none;
  width: 15px;
  height: 15px;
  margin: 0;
  accent-color: var(--acc);
  cursor: pointer;
  opacity: 0;
  transition: opacity 0.15s ease-out;
}
.gcard:hover .sel,
.sel:checked,
.gcard:focus-within .sel {
  opacity: 1;
}
.gava {
  flex: none;
  display: grid;
  place-items: center;
  width: 34px;
  height: 34px;
  border-radius: 10px;
  border: 1px solid var(--line);
  background: color-mix(in srgb, var(--tx) 6%, transparent);
  font-size: 13px;
  font-weight: 600;
  color: var(--dim);
}
.gava.on {
  border-color: color-mix(in srgb, var(--acc) 45%, transparent);
  background: color-mix(in srgb, var(--acc) 16%, transparent);
  color: var(--acc-text);
}
.gava.run {
  border-color: color-mix(in srgb, var(--ok) 40%, transparent);
  background: var(--okbg);
  color: var(--ok);
}
.gava.bad {
  border-color: color-mix(in srgb, var(--bad) 36%, transparent);
  background: var(--badbg);
  color: var(--bad);
}

.gbadges {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  min-width: 0;
  flex: 1;
}
.gbadges .pill {
  height: 21px;
  padding: 0 8px;
  font-size: 11px;
}
.pill.ch {
  background: rgba(255, 255, 255, 0.03);
}
.pill.copy {
  color: var(--acc-text);
  border-color: color-mix(in srgb, var(--acc) 30%, transparent);
  background: color-mix(in srgb, var(--acc) 10%, transparent);
}
.pill.reg {
  color: var(--dim);
  background: rgba(255, 255, 255, 0.02);
}
.pill.cur {
  color: var(--on);
  font-weight: 600;
  border-color: transparent;
  background: var(--acc);
}

.gmore {
  flex: none;
  margin-left: auto;
}
.menubg {
  position: fixed;
  inset: 0;
  z-index: 9;
}
.menu {
  position: absolute;
  top: 36px;
  right: 0;
  z-index: 16;
  min-width: 148px;
  padding: 5px;
  border: 1px solid var(--line2);
  border-radius: 11px;
  background: var(--s3);
  box-shadow: 0 18px 44px rgba(0, 0, 0, 0.65);
}
.menu button {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 7px 10px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--dim);
  font-family: inherit;
  font-size: 12.5px;
  text-align: left;
  cursor: pointer;
}
.menu button svg {
  width: 13.5px;
  height: 13.5px;
  flex: none;
  opacity: 0.85;
}
.menu button:hover {
  background: color-mix(in srgb, var(--tx) 7%, transparent);
  color: var(--tx);
}
.menu-sep {
  height: 1px;
  margin: 4px 6px;
  background: var(--line);
}
.menu button.del:hover {
  background: var(--badbg);
  color: var(--bad);
}

.gidentity {
  margin-top: 12px;
  min-width: 0;
}
.gname {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  margin: 0;
  font-size: 16.5px;
  font-weight: 600;
  letter-spacing: -0.01em;
  color: var(--tx);
}
.gid {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  margin: 3px 0 0;
  color: var(--faint);
}
.card-tags {
  margin-top: 4px;
  min-width: 0;
}

.gmeta-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: auto;
  padding: 9px 10px;
  border-radius: 9px;
  border: 1px solid var(--line);
  background: rgba(0, 0, 0, 0.22);
}
.gmeta-info {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px 8px;
  min-width: 0;
  font-size: 11px;
  color: var(--dim);
}
.mbadge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 1px 6px;
  border-radius: 5px;
  border: 1px solid var(--line2);
  background: rgba(255, 255, 255, 0.04);
  color: var(--tx);
  font-size: 10.5px;
  white-space: nowrap;
}
.mbadge svg {
  width: 10.5px;
  height: 10.5px;
}
.mbadge.pwd {
  border-color: color-mix(in srgb, var(--acc) 35%, transparent);
  background: color-mix(in srgb, var(--acc) 11%, transparent);
  color: var(--acc-text);
}
.mcred {
  color: var(--dim);
  white-space: nowrap;
}
.mlogin {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--faint);
  font-size: 10.5px;
  white-space: nowrap;
}
.mlogin svg {
  width: 10.5px;
  height: 10.5px;
}

.account-order {
  display: flex;
  flex: none;
  gap: 2px;
}
.ico.sm {
  width: 24px;
  height: 24px;
  border-radius: 6px;
}
.ico.sm svg {
  width: 13px;
  height: 13px;
}
.account-order button:disabled {
  opacity: 0.3;
  cursor: not-allowed;
}

.gerr {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-top: 8px;
  padding: 6px 9px;
  border-radius: 8px;
  background: var(--badbg);
  border: 1px solid color-mix(in srgb, var(--bad) 26%, transparent);
  color: var(--bad);
  font-size: 11.5px;
}
.gerr svg {
  width: 13px;
  height: 13px;
  flex: none;
}
.gerr span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.gfoot {
  gap: 8px;
  flex-wrap: wrap;
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-top: 10px;
  padding-top: 11px;
  border-top: 1px solid var(--line);
}
.gstate {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  font-size: 12px;
  color: var(--dim);
}
.gstate.live {
  color: var(--ok);
}
.gstate.exp {
  color: var(--bad);
}
.btn.sm.stop {
  color: var(--tx);
  border-color: var(--line2);
}

.sbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex: none;
  height: 38px;
  padding: 0 28px;
  border-top: 1px solid var(--line);
  font-size: 12px;
  color: var(--faint);
}
.sbar > span {
  display: inline-flex;
  align-items: center;
  gap: 7px;
}
.sbar-right {
  color: var(--faint);
}
.btn.primary:disabled {
  opacity: 0.65;
  cursor: wait;
}
.gcard:focus-visible,
.gcard button:focus-visible {
  outline: 2px solid var(--acc);
  outline-offset: 2px;
}
</style>
