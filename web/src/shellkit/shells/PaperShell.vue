<script setup lang="ts">
/**
 * 壳 04 · 晨白：明快纸质编辑手风琴风格。
 * 暖白纸面搭配高对比深棕墨色与赤金点缀，展开单行即可纵览渠道详情与全部操作。
 */
import { ref, watch } from "vue";
import {
  Square,
  Layers,
  Plus,
  Eye,
  EyeOff,
  Settings,
  Pencil,
  Play,
  RefreshCw,
  ChevronDown,
  LayoutDashboard,
  SlidersHorizontal,
  ArrowUp,
  ArrowDown,
  ExternalLink,
  CopyPlus,
  Users,
  Trash2,
  AlertCircle,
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

const openId = ref(store.current?.id ?? "");
watch(
  () => store.current?.id,
  (id) => {
    if (id) openId.value = id;
  }
);
function toggle(a: Account) {
  if (openId.value === a.id) openId.value = "";
  else {
    openId.value = a.id;
    store.select(a.id);
  }
}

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
  return "未记录";
}

function regionDetail(a: Account): string {
  if (a.hosted) return "寄宿槽位（继承宿主区服与凭证）";
  if (a.regionLabel) return a.regionLabel;
  return a.channel === "netease" ? "未指定区服（启动时询问）" : "渠道默认区服";
}

function credDetail(a: Account): string {
  if (a.cred === "expired") {
    return a.hasPassword ? "凭证已过期（支持静默重登）" : "凭证已过期，需重新刷新";
  }
  const base = a.hasPassword ? "正常 · 已存密自动重登" : "正常 · 启动时自动刷新";
  return a.tokenSaLabel ? `${base}（${a.tokenSaLabel}）` : base;
}

function formatCheckTime(ts?: number): string {
  if (!ts) return "";
  const d = new Date(ts * 1000);
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getMonth() + 1}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}
</script>

<template>
  <div class="win">
    <div class="toolbar">
      <div class="title-wrap">
        <h2>账号</h2>
        <span class="count mono">{{ store.accounts.length }}</span>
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

    <div class="deck">
      <p v-if="!browser.visibleCount.value" class="empty">
        {{ store.accounts.length ? "没有匹配的账号，试试其他搜索条件" : "还没有账号，添加一个开始吧" }}
      </p>
      <section v-for="sec in browser.sections.value" :key="sec.key" class="account-section">
        <AccountSectionHeader v-if="browser.view.value !== 'flat'" :browser="browser" :section="sec" />
        <div v-if="!browser.isCollapsed(sec)" class="section-banners">
          <div
            v-for="(a, index) in sec.rows"
            :key="a.id"
            class="banner"
            :class="{
              open: openId === a.id,
              current: a.current,
              picked: store.selectedIds.includes(a.id),
              run: a.running,
              bad: a.cred === 'expired',
            }"
          >
            <div
              class="brow"
              tabindex="0"
              :aria-label="'展开账号：' + browser.displayName(a)"
              :aria-expanded="openId === a.id"
              @keydown.enter.self.prevent="toggle(a)"
              @keydown.space.self.prevent="toggle(a)"
              @click="toggle(a)"
            >
              <input
                type="checkbox"
                class="sel"
                :checked="store.selectedIds.includes(a.id)"
                title="选中该账号"
                @click.stop
                @change="store.toggleSelect(a.id)"
              />
              <span class="bava" :class="{ current: a.current, run: a.running, bad: a.cred === 'expired' }">
                {{ browser.displayName(a).slice(0, 1) }}
              </span>
              <div class="btxt">
                <div class="btitle-row">
                  <b :title="browser.displayName(a)">{{ browser.displayName(a) }}</b>
                  <span v-if="a.current" class="ed-tag cur">当前</span>
                  <span v-if="a.copyKey" class="ed-tag copy">副本</span>
                  <span v-if="loginBadge(a)" class="ed-tag">{{ loginBadge(a) }}</span>
                </div>
                <i :title="browser.displayId(a)">
                  {{ channelLabel(a.channel) }} · <span class="mono">{{ browser.displayId(a) }}</span>
                  <template v-if="a.level"> · 等级 {{ a.level }}</template>
                </i>
                <div v-if="openId !== a.id && a.tags.length" class="collapsed-tags" @click.stop>
                  <AccountTags :store="store" :account="a" />
                </div>
              </div>
              <span v-if="sec.draggable" class="account-order">
                <button class="ico" title="上移账号" :disabled="browser.busy.value || index === 0" @click.stop="browser.moveAccount(sec, a.id, -1)"><ArrowUp /></button>
                <button class="ico" title="下移账号" :disabled="browser.busy.value || index === sec.rows.length - 1" @click.stop="browser.moveAccount(sec, a.id, 1)"><ArrowDown /></button>
              </span>
              <span v-if="a.running" class="bpill live"><em class="dot ok live" />运行中 · {{ fmtRun(a.runSeconds) }}</span>
              <span v-else-if="a.cred === 'expired'" class="bpill exp"><em class="dot bad" />凭证过期</span>
              <span v-else class="bpill ok"><em class="dot ok" />就绪</span>
              <button v-if="a.running" class="btn sm stop-inline" @click.stop="store.stop(a.id)"><Square />停止</button>
              <button v-else-if="a.cred === 'expired'" class="btn sm danger" @click.stop="store.refreshCred(a.id)"><RefreshCw />刷新凭证</button>
              <ChevronDown class="bchev" :class="{ open: openId === a.id }" />
            </div>

            <div v-if="openId === a.id" class="bbody">
              <div class="body-tags" @click.stop><AccountTags :store="store" :account="a" editable /></div>

              <div v-if="a.lastError || a.regionBlocked" class="balert" role="alert">
                <AlertCircle />
                <span>{{ a.lastError || a.regionBlocked }}</span>
              </div>

              <div class="bgrid">
                <div class="bcell">
                  <span class="blabel">渠道与区服</span>
                  <b class="bval">{{ channelLabel(a.channel) }} · {{ regionDetail(a) }}</b>
                </div>
                <div class="bcell">
                  <span class="blabel">登录方式</span>
                  <b class="bval">{{ loginDetail(a) }}</b>
                </div>
                <div class="bcell">
                  <span class="blabel">凭证与自动续期</span>
                  <b class="bval" :class="{ bad: a.cred === 'expired' }">{{ credDetail(a) }}</b>
                </div>
                <div class="bcell">
                  <span class="blabel">最近登录</span>
                  <b class="bval mono">{{ a.lastLogin || "暂无记录" }}</b>
                </div>
                <div v-if="a.created" class="bcell">
                  <span class="blabel">添加时间</span>
                  <b class="bval mono">{{ a.created }}</b>
                </div>
                <div v-if="a.level || formatCheckTime(a.lastCheck)" class="bcell">
                  <span class="blabel">{{ a.level && formatCheckTime(a.lastCheck) ? "等级 / 上次验证" : a.level ? "光翼等级" : "上次验证" }}</span>
                  <b class="bval mono">
                    <template v-if="a.level">等级 {{ a.level }}</template>
                    <template v-if="a.level && formatCheckTime(a.lastCheck)"> · </template>
                    <template v-if="formatCheckTime(a.lastCheck)">{{ formatCheckTime(a.lastCheck) }}</template>
                  </b>
                </div>
              </div>

              <div class="bacts">
                <button v-if="a.running" class="btn primary stop" @click="store.stop(a.id)"><Square />停止运行</button>
                <button v-else class="btn primary" :disabled="!!store.launchingId" @click="store.launch(a.id)">
                  <Play />{{ store.launchingId === a.id ? "启动中…" : "启动光遇" }}
                </button>
                <button class="btn" @click="store.refreshCred(a.id)"><RefreshCw />刷新凭证</button>
                <button v-if="a.canSubAccounts" class="btn" @click="demoUi.openSubAccounts(a.id)"><Users />小号管理</button>
                <button class="btn" @click="demoUi.openDuplicate(a.id)"><CopyPlus />创建副本</button>
                <button class="btn" @click="demoUi.openMulti()"><Layers />多开</button>
                <button class="btn" @click="demoUi.openQuality(a.id)"><SlidersHorizontal />游戏设置</button>
                <button class="btn" @click="demoUi.openRename(a.id)"><Pencil />改名</button>
                <button class="btn" title="发送桌面快捷方式（管理员启动）" @click="store.createAccountShortcut?.(a.id)"><ExternalLink />桌面快捷方式</button>
                <button class="btn danger delbtn" title="删除此账号记录" @click="store.remove(a.id)"><Trash2 />删除</button>
              </div>
            </div>
          </div>
        </div>
      </section>
      <button class="addcard" @click="store.addAccount()"><Plus />添加账号</button>
    </div>
  </div>
</template>

<style scoped>
.win {
  --bg: #f6f3ec;
  --s1: #fffdf8;
  --s2: #efeae0;
  --s3: #e7e0d2;
  --tx: #231d15;
  --dim: #5a5245;
  --faint: #756c5d;
  --line: rgba(35, 29, 21, 0.12);
  --line2: rgba(35, 29, 21, 0.22);
  --acc: #966519;
  --acc-text: #7b5010;
  --on: #ffffff;
  --ok: #29784e;
  --okbg: rgba(41, 120, 78, 0.11);
  --bad: #b5422d;
  --badbg: rgba(181, 66, 45, 0.1);
  display: flex;
  flex-direction: column;
  height: 100%;
  background: var(--bg);
  color: var(--tx);
}

.toolbar {
  display: flex;
  align-items: center;
  flex: none;
  padding: 18px 36px 14px;
}
.title-wrap {
  display: flex;
  align-items: center;
  gap: 9px;
}
.toolbar h2 {
  margin: 0;
  font-size: 19px;
  font-weight: 600;
  letter-spacing: -0.015em;
  color: var(--tx);
}
.count {
  display: inline-grid;
  place-items: center;
  min-width: 22px;
  height: 20px;
  padding: 0 6px;
  border-radius: 6px;
  background: var(--s2);
  border: 1px solid var(--line);
  font-size: 11px;
  color: var(--dim);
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

/* 提高浅色纸面上的按钮与标签对比度 */
.win :deep(.btn) {
  color: var(--dim);
  border-color: var(--line2);
  background: rgba(255, 255, 255, 0.55);
}
.win :deep(.btn:hover) {
  background: var(--s2);
  color: var(--tx);
  border-color: rgba(35, 29, 21, 0.3);
}
.win :deep(.btn.soft) {
  background: rgba(150, 101, 25, 0.13);
  border-color: rgba(150, 101, 25, 0.25);
  color: var(--acc-text);
  font-weight: 600;
}
.win :deep(.btn.soft:hover) {
  background: rgba(150, 101, 25, 0.2);
}
.win :deep(.btn.primary) {
  background: var(--acc);
  border-color: transparent;
  color: var(--on);
}
.win :deep(.btn.danger) {
  color: var(--bad);
  border-color: color-mix(in srgb, var(--bad) 36%, transparent);
  background: var(--badbg);
}
.win :deep(.btn.danger:hover) {
  background: color-mix(in srgb, var(--bad) 16%, transparent);
  color: var(--bad);
}

.win .browserbar {
  padding: 0 36px 14px;
}
.empty {
  margin: 12px 0;
  color: var(--faint);
  font-size: 13px;
}
.account-section {
  min-width: 0;
}
.section-banners {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.account-order {
  display: flex;
  flex: none;
  gap: 2px;
}
.account-order button:disabled {
  opacity: 0.3;
  cursor: not-allowed;
}
.collapsed-tags {
  min-width: 0;
  margin-top: 3px;
}
.body-tags {
  margin-top: 10px;
}
.deck {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 4px 36px 28px;
}

.banner {
  min-width: 0;
  flex: none;
  border: 1px solid var(--line);
  border-radius: 14px;
  background: var(--s1);
  cursor: pointer;
  transition: border-color 0.16s ease-out, box-shadow 0.16s ease-out, background-color 0.16s ease-out;
}
.banner:hover {
  border-color: var(--line2);
}
.banner.open {
  cursor: default;
  border-color: rgba(150, 101, 25, 0.3);
  box-shadow: 0 14px 34px -22px rgba(45, 34, 18, 0.34);
}
.banner.current {
  box-shadow: inset 3px 0 0 var(--acc);
}
.banner.open.current {
  box-shadow: inset 3px 0 0 var(--acc), 0 14px 34px -22px rgba(45, 34, 18, 0.34);
}
.banner.run {
  border-color: color-mix(in srgb, var(--ok) 42%, transparent);
}
.banner.bad {
  border-color: color-mix(in srgb, var(--bad) 38%, transparent);
}
.banner.picked {
  background: color-mix(in srgb, var(--acc) 5%, var(--s1));
}

.brow {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 13px 16px;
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
.banner:hover .sel,
.sel:checked,
.banner.open .sel,
.banner:focus-within .sel {
  opacity: 1;
}

.bava {
  display: grid;
  place-items: center;
  flex: none;
  width: 36px;
  height: 36px;
  border-radius: 10px;
  border: 1px solid var(--line);
  background: var(--s2);
  font-size: 13px;
  font-weight: 600;
  color: var(--dim);
}
.bava.current {
  background: rgba(150, 101, 25, 0.13);
  border-color: rgba(150, 101, 25, 0.28);
  color: var(--acc-text);
}
.bava.run {
  background: var(--okbg);
  border-color: color-mix(in srgb, var(--ok) 36%, transparent);
  color: var(--ok);
}
.bava.bad {
  background: var(--badbg);
  border-color: color-mix(in srgb, var(--bad) 34%, transparent);
  color: var(--bad);
}

.btxt {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.btitle-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  min-width: 0;
}
.btitle-row b {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 14.5px;
  font-weight: 600;
  letter-spacing: -0.01em;
  color: var(--tx);
}
.ed-tag {
  display: inline-flex;
  align-items: center;
  height: 18px;
  padding: 0 6px;
  border-radius: 5px;
  border: 1px solid var(--line);
  background: var(--s2);
  font-size: 10.5px;
  font-weight: 500;
  color: var(--dim);
  white-space: nowrap;
}
.ed-tag.cur {
  background: var(--acc);
  border-color: transparent;
  color: var(--on);
}
.ed-tag.copy {
  background: rgba(150, 101, 25, 0.12);
  border-color: rgba(150, 101, 25, 0.26);
  color: var(--acc-text);
}
.btxt i {
  font-style: normal;
  font-size: 12px;
  color: var(--faint);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.bpill {
  flex: none;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 23px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--line);
  font-size: 11.5px;
  font-weight: 500;
  color: var(--dim);
  white-space: nowrap;
}
.bpill.ok,
.bpill.live {
  color: var(--ok);
  border-color: color-mix(in srgb, var(--ok) 38%, transparent);
  background: var(--okbg);
}
.bpill.exp {
  color: var(--bad);
  border-color: color-mix(in srgb, var(--bad) 38%, transparent);
  background: var(--badbg);
}
.stop-inline {
  color: var(--tx) !important;
}
.bchev {
  flex: none;
  width: 16px;
  height: 16px;
  color: var(--faint);
  transition: transform 0.18s ease-out;
}
.bchev.open {
  transform: rotate(180deg);
  color: var(--acc-text);
}

.bbody {
  padding: 4px 16px 16px;
  border-top: 1px solid var(--line);
  background: linear-gradient(180deg, rgba(239, 234, 224, 0.35) 0%, transparent 40px);
}

.balert {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  margin-top: 10px;
  padding: 9px 12px;
  border-radius: 9px;
  border: 1px solid color-mix(in srgb, var(--bad) 34%, transparent);
  background: var(--badbg);
  color: var(--bad);
  font-size: 12.5px;
  font-weight: 500;
  line-height: 1.45;
}
.balert svg {
  width: 15px;
  height: 15px;
  flex: none;
  margin-top: 2px;
}

.bgrid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px 16px;
  margin-top: 12px;
  padding: 12px 14px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: rgba(239, 234, 224, 0.45);
}
.bcell {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.blabel {
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.02em;
  color: var(--faint);
}
.bval {
  font-size: 12.5px;
  font-weight: 500;
  color: var(--tx);
  overflow-wrap: anywhere;
}
.bval.bad {
  color: var(--bad);
}

.bacts {
  flex-wrap: wrap;
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 14px;
}
.btn.primary.stop {
  background: var(--tx);
  color: var(--on);
}
.delbtn {
  margin-left: auto;
}

.addcard {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  height: 50px;
  flex: none;
  border: 1px dashed var(--line2);
  border-radius: 14px;
  background: rgba(255, 255, 255, 0.4);
  font-family: inherit;
  font-size: 13px;
  font-weight: 500;
  color: var(--dim);
  cursor: pointer;
  transition: color 0.15s ease-out, border-color 0.15s ease-out, background-color 0.15s ease-out;
}
.addcard svg {
  width: 15px;
  height: 15px;
}
.addcard:hover {
  color: var(--acc-text);
  border-color: rgba(150, 101, 25, 0.45);
  background: rgba(150, 101, 25, 0.06);
}
.btn.primary:disabled {
  opacity: 0.65;
  cursor: wait;
}
.brow:focus-visible,
.banner button:focus-visible {
  outline: 2px solid var(--acc);
  outline-offset: 2px;
  border-radius: 8px;
}

@media (max-width: 720px) {
  .toolbar,
  .win .browserbar,
  .deck {
    padding-left: 16px;
    padding-right: 16px;
  }
  .brow {
    flex-wrap: wrap;
    gap: 8px;
  }
  .btxt {
    flex-basis: calc(100% - 80px);
  }
  .account-order {
    margin-left: auto;
  }
  .bgrid {
    grid-template-columns: 1fr;
  }
  .delbtn {
    margin-left: 0;
  }
}
</style>
