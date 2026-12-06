<script setup lang="ts">
import { onBeforeUnmount, onMounted } from "vue";

const props = withDefaults(
  defineProps<{
    show: boolean;
    mandatory?: boolean;
    busy?: boolean;
  }>(),
  {
    mandatory: false,
    busy: false,
  },
);

const emit = defineEmits<{
  (e: "accept"): void;
  (e: "decline"): void;
  (e: "close"): void;
}>();

function onKeyDown(e: KeyboardEvent) {
  if (!props.show || props.mandatory) return;
  if (e.key === "Escape") emit("close");
}

onMounted(() => window.addEventListener("keydown", onKeyDown));
onBeforeUnmount(() => window.removeEventListener("keydown", onKeyDown));
</script>

<template>
  <div
    v-if="show"
    class="ua-mask"
    role="dialog"
    aria-modal="true"
    aria-labelledby="ua-title"
    @click.self="!mandatory && emit('close')"
  >
    <div class="ua-modal">
      <div class="ua-head">
        <h2 id="ua-title">用户协议与免责声明</h2>
        <span class="ua-badge">{{ mandatory ? "首次使用请先阅读" : "协议条款" }}</span>
      </div>

      <div class="ua-body">
        <section>
          <h3>1. 开源与运行原理</h3>
          <p>
            本工具开源并完全可审计：不注入、不代理、不修改内存，仅在游戏登录时返回一张临时票证，以及利用标准 Windows API 进行窗口大小与位置设置。
          </p>
        </section>

        <section>
          <h3>2. 风险提示与使用环境</h3>
          <p>
            有极个别用户反馈存在使用工具期间封号的现象，怀疑与 DLSS 5 等工具注入了游戏进程，或本机安装/运行有内存修改器（即使未修改《光遇》也被识别）有关。<strong>请在游戏期间不要打开任何注入工具、内存修改器及其他风险工具。</strong>
          </p>
        </section>

        <section>
          <h3>3. 解释权与责任声明</h3>
          <p>
            封号一切解释权归网易所有，网易有权认为本工具属于第三方。继续使用即表示您已充分知悉上述风险并自愿承担相应后果。
          </p>
        </section>

        <section>
          <h3>4. 彻底卸载与清理</h3>
          <p>
            如果您被封号并且怀疑与本工具有关，请先在本工具设置中清除缓存后再删除本工具，不会有任何游戏文件被修改或工具文件残留。
          </p>
        </section>
      </div>

      <div class="ua-foot">
        <template v-if="mandatory">
          <button
            type="button"
            class="ua-btn ghost"
            :disabled="busy"
            @click="emit('decline')"
          >
            不同意并退出
          </button>
          <button
            type="button"
            class="ua-btn primary"
            :disabled="busy"
            @click="emit('accept')"
          >
            {{ busy ? "正在进入…" : "我已阅读并同意" }}
          </button>
        </template>
        <button
          v-else
          type="button"
          class="ua-btn primary"
          @click="emit('close')"
        >
          我知道了
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.ua-mask {
  position: fixed;
  inset: 0;
  z-index: 9000;
  display: grid;
  place-items: center;
  padding: 20px;
  background: rgba(8, 9, 12, 0.78);
  backdrop-filter: blur(8px);
}
.ua-modal {
  width: min(560px, 100%);
  max-height: min(86vh, 640px);
  display: flex;
  flex-direction: column;
  border-radius: 16px;
  background: #17171b;
  border: 1px solid rgba(255, 255, 255, 0.14);
  box-shadow: 0 24px 64px rgba(0, 0, 0, 0.55);
  color: #f4f2ef;
}
.ua-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 18px 22px 14px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}
.ua-head h2 {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
}
.ua-badge {
  font-size: 11.5px;
  padding: 3px 9px;
  border-radius: 999px;
  background: rgba(216, 180, 124, 0.14);
  color: #e6c88f;
}
.ua-body {
  overflow-y: auto;
  padding: 16px 22px;
  display: flex;
  flex-direction: column;
  gap: 14px;
  font-size: 13px;
  line-height: 1.7;
  color: #d6d3cd;
}
.ua-body section h3 {
  margin: 0 0 4px;
  font-size: 13.5px;
  font-weight: 600;
  color: #f4f2ef;
}
.ua-body section p {
  margin: 0;
}
.ua-body strong {
  color: #f3c687;
  font-weight: 600;
}
.ua-foot {
  display: flex;
  justify-content: flex-end;
  gap: 10px;
  padding: 14px 22px 18px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
}
.ua-btn {
  padding: 8px 16px;
  border-radius: 10px;
  font-size: 13px;
  font-weight: 600;
  font-family: inherit;
  cursor: pointer;
  border: 1px solid transparent;
}
.ua-btn:disabled {
  opacity: 0.55;
  cursor: not-allowed;
}
.ua-btn.ghost {
  background: rgba(255, 255, 255, 0.06);
  border-color: rgba(255, 255, 255, 0.12);
  color: #c9c6c0;
}
.ua-btn.ghost:hover:not(:disabled) {
  background: rgba(255, 255, 255, 0.1);
}
.ua-btn.primary {
  background: #d8b47c;
  color: #161619;
}
.ua-btn.primary:hover:not(:disabled) {
  background: #e6c88f;
}
</style>
