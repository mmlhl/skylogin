/**
 * 界面层的本地状态：弹层开关。
 * 壳组件只调 open*()，弹层本体由 Overlays.vue 统一渲染——
 * 这样四种壳共享同一套「添加 / 多开 / 改名」交互，不必各写一遍。
 */
import { reactive } from "vue";
import type { LaunchGroup } from "./contract";

export const demoUi = reactive({
  addOpen: false,
  multiOpen: false,
  renameId: "",
  dupId: "",
  subAccountsId: "",
  qualityId: "",
  /** 启动组（运行配置）弹层：整屏，左组右成员 */
  groupsOpen: false,
  /** 内联壳（如 ConsoleShell）当前是否正处于启动组视图 */
  groupsActive: false,
  /** 待打开的组草稿：多开弹窗「按这套配置保存」等入口带过来，组页打开后消费并清掉 */
  pendingGroupDraft: null as LaunchGroup | null,
  /** 组页导航随机数：draft 变化时让组页重新读取草稿 */
  groupsNavNonce: 0,
  /** 多开弹层要预选的账号；空数组 = 用默认预选逻辑 */
  multiPreset: [] as string[],
  openAdd() {
    this.multiOpen = false;
    this.addOpen = true;
  },
  openMulti(preset: string[] = []) {
    this.addOpen = false;
    this.multiPreset = preset;
    this.multiOpen = true;
  },
  openGroups() {
    this.addOpen = false;
    this.multiOpen = false;
    this.groupsOpen = true;
  },
  /** 带着一份组草稿打开组页（多开弹窗「保存为配置」等入口用） */
  openGroupsWithDraft(draft: LaunchGroup) {
    this.addOpen = false;
    this.multiOpen = false;
    this.pendingGroupDraft = draft;
    this.groupsNavNonce++;
    this.groupsOpen = true;
  },
  closeGroups() {
    this.groupsOpen = false;
  },
  openRename(id: string) {
    this.renameId = id;
  },
  openDuplicate(id: string) {
    this.dupId = id;
  },
  openSubAccounts(id: string) {
    this.subAccountsId = id;
  },
  openQuality(id: string) {
    this.qualityId = id;
  },
  closeAll() {
    this.addOpen = false;
    this.multiOpen = false;
    this.renameId = "";
    this.dupId = "";
    this.subAccountsId = "";
    this.qualityId = "";
  },
});
