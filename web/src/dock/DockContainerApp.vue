<template>
  <div class="dock-shell" :class="{ 'play-mode': !editMode }" @click="closeMenus">
    <!-- 顶部容器标题栏（34px） -->
    <header class="dock-titlebar" @mousedown="onTitleMouseDown" @dblclick="controlWindow('max')">
      <div class="dock-title-left">
        <AppLogo class="dock-brand-logo" :size="14" variant="mark" />
        <span class="dock-status-dot" :class="{ motion: inMotion }" :title="inMotion ? '调整布局中' : '已吸附贴合'"></span>
        <span class="dock-origin-badge" :class="{ detached: !isOrigin }">
          {{ isOrigin ? "原" : originName ? `分窗 · ${originName}` : "分窗" }}
        </span>
        <input
          v-if="editingName"
          ref="nameInputRef"
          v-model="draftName"
          class="dock-name-input"
          maxlength="32"
          @mousedown.stop
          @click.stop
          @keydown.enter.prevent="commitRename"
          @keydown.esc.prevent="cancelRename"
          @blur="commitRename"
        />
        <span
          v-else
          class="dock-name"
          :title="editMode ? '双击重命名容器' : ws.name || '游戏容器'"
          @dblclick.stop="startRename"
        >
          {{ ws.name || "游戏容器" }}
        </span>
        <button
          v-if="editMode && !editingName"
          class="dock-rename-btn"
          title="重命名容器"
          data-testid="btn-rename-dock"
          @mousedown.stop
          @click.stop="startRename"
        >
          ✎
        </button>
        <span class="dock-count-badge">{{ totalSlotCount }} 窗</span>
        <span v-if="inMotion" class="dock-motion-pill">调整布局中</span>
      </div>

      <div class="dock-title-actions" @mousedown.stop>
        <template v-if="editMode">
          <!-- + 添加侧边栏 -->
          <div class="dock-menu-wrap">
            <button
              class="dock-tool-btn"
              :class="{ active: openMenu === 'addSidebar' }"
              data-testid="btn-add-sidebar"
              @click.stop="toggleMenu('addSidebar')"
            >
              + 添加侧边栏
            </button>
            <div v-if="openMenu === 'addSidebar'" class="dock-dropdown" @click.stop>
              <div class="dock-dropdown-title">选择或展开侧边栏方位</div>
              <button
                v-for="side in allSides"
                :key="side"
                class="dock-dropdown-item"
                :data-testid="`add-side-${side}`"
                @click="onAddSidebar(side)"
              >
                <span>{{ sideIcon(side) }} {{ SIDE_LABEL[side] }}</span>
                <span class="dock-dropdown-meta">
                  {{ ws.sidebars[side] ? (ws.sidebars[side]?.collapsed ? "已收起·点击展开" : "已打开") : "新建" }}
                </span>
              </button>
            </div>
          </div>

          <!-- 合并回已有容器（仅存在其它容器时显示，打开时冻结列表防止刷新跳动） -->
          <div v-if="otherDocks.length > 0" class="dock-menu-wrap">
            <button
              class="dock-tool-btn accent"
              :class="{ active: openMenu === 'mergeDock' }"
              data-testid="btn-merge-dock"
              @click.stop="toggleMenu('mergeDock')"
            >
              ↙ 合并回容器
            </button>
            <div v-if="openMenu === 'mergeDock'" class="dock-dropdown wide" @click.stop>
              <div class="dock-dropdown-head">
                <span class="dock-dropdown-title">合并到目标容器（列表已锁定）</span>
                <button class="dock-refresh-btn" title="手动刷新容器列表" @click="snapshotPeers">刷新</button>
              </div>
              <div v-for="peer in frozenPeers" :key="peer.id" class="dock-merge-group">
                <div class="dock-merge-peer">
                  <span class="dock-origin-badge mini" :class="{ detached: peer.isOrigin === false }">
                    {{ peer.isOrigin === false ? "分窗" : "原" }}
                  </span>
                  <span>{{ peer.name }}（{{ peer.count }} 窗）</span>
                </div>
                <div class="dock-merge-targets">
                  <button @click="onMergeToPeer(peer.id, 'center')">主区</button>
                  <button @click="onMergeToPeer(peer.id, 'left')">左侧</button>
                  <button @click="onMergeToPeer(peer.id, 'right')">右侧</button>
                  <button @click="onMergeToPeer(peer.id, 'top')">顶部</button>
                  <button @click="onMergeToPeer(peer.id, 'bottom')">底部</button>
                </div>
              </div>
            </div>
          </div>

          <!-- 自动切主位开关 -->
          <button
            class="dock-tool-btn"
            :class="{ active: ws.autoSwap }"
            title="激活辅号时自动与主号换位"
            @click="toggleAutoSwap"
          >
            {{ ws.autoSwap ? "★ 自动切主位" : "☆ 手动主位" }}
          </button>

          <!-- 重置 -->
          <button
            class="dock-tool-btn"
            data-testid="btn-reset-layout"
            title="放弃本次的手动调整，回到启动时（或上次保存）的排列"
            :disabled="!dirty"
            @click="resetLayout"
          >
            重置
          </button>
        </template>

        <!-- 游玩 / 编辑模式切换 -->
        <button
          class="dock-tool-btn"
          data-testid="btn-edit-mode"
          :class="{ active: editMode }"
          :title="editMode ? '返回清爽游玩模式（隐藏复杂占位与编辑按钮）' : '进入编辑布局模式（显示侧边栏与槽位控制）'"
          @click="toggleEditMode"
        >
          {{ editMode ? "完成编辑" : "编辑布局" }}
        </button>

        <!-- 保存：编辑模式常显，游玩模式仅在未保存时显示 -->
        <button
          v-if="editMode || dirty"
          class="dock-tool-btn"
          data-testid="btn-save-layout"
          :class="{ active: dirty }"
          :title="dirty ? '有未保存的调整：写回启动组' : '排列已保存'"
          @click="onClickSave"
        >
          保存{{ dirty ? " ●" : "" }}
        </button>
        <span v-if="toastMsg" class="dock-toast">{{ toastMsg }}</span>

        <!-- 窗口控制按钮 -->
        <div class="dock-win-btns">
          <button class="dock-win-btn" title="最小化" @click="controlWindow('min')">—</button>
          <button class="dock-win-btn" title="最大化/还原" @click="controlWindow('max')">□</button>
          <button class="dock-win-btn close" title="关闭容器" @click="onCloseContainer">✕</button>
        </div>
      </div>
    </header>

    <!-- 主体区域：存在声明式规则树时按规则树统一求解渲染，否则沿用经典侧边栏模式 -->
    <div ref="bodyEl" class="dock-body">
      <template v-if="ruleTreeSolved">
        <div class="dock-ruletree-stage">
          <div
            v-for="sl in ruleTreeSolved.slots"
            :key="`${sl.zoneId}-${sl.slotIndex}-${sl.pid || 'empty'}`"
            class="dock-slot dock-rt-slot"
            :class="{
              'vacant-slot': sl.empty,
              primary: !sl.empty && sl.isPrimary,
              focused: !sl.empty && focusedPid === sl.pid,
            }"
            :style="{
              left: `${sl.rect.x}px`,
              top: `${sl.rect.y}px`,
              width: `${sl.rect.w}px`,
              height: `${sl.rect.h}px`,
            }"
          >
            <template v-if="!sl.empty && sl.pid">
              <div class="slot-bar" @mousedown.prevent="focusGame(sl.pid)" @click="focusGame(sl.pid)">
                <span class="slot-title">{{ editMode ? `#${sl.slotIndex + 1} · ${sl.label}` : sl.label }}</span>
                <div class="slot-btns" @mousedown.stop @click.stop>
                  <template v-if="editMode">
                    <button
                      class="slot-star"
                      :class="{ primary: sl.isPrimary }"
                      title="置主换位"
                      @click="onSwapPrimary(sl.pid)"
                    >{{ sl.isPrimary ? '★' : '☆' }}</button>
                    <button
                      title="脱离为独立窗"
                      @click="onDetachSlot({ pid: sl.pid, hwnd: sl.pid, accountKey: sl.accountKey || '', label: sl.label || '', isPrimary: Boolean(sl.isPrimary), alive: true })"
                    >↗</button>
                  </template>
                  <button
                    class="danger"
                    title="关闭该游戏"
                    @click="onCloseGame({ pid: sl.pid, hwnd: sl.pid, accountKey: sl.accountKey || '', label: sl.label || '', isPrimary: Boolean(sl.isPrimary), alive: true })"
                  >✕</button>
                </div>
              </div>
              <div class="slot-viewport-wrap">
                <div
                  class="slot-viewport"
                  :data-slot-pid="sl.pid"
                  :style="{
                    left: `${Math.max(0, sl.viewportRect.x - sl.rect.x)}px`,
                    top: `${Math.max(0, sl.viewportRect.y - sl.rect.y - (editMode ? 24 : 20))}px`,
                    width: `${Math.max(20, sl.viewportRect.w)}px`,
                    height: `${Math.max(20, sl.viewportRect.h)}px`,
                  }"
                >
                  <div v-if="showSnapshots && slotSnapshots[sl.pid]" class="slot-frozen-wrap">
                    <img class="slot-frozen-img" :src="slotSnapshots[sl.pid]" draggable="false" alt="" />
                    <span class="slot-frozen-badge">调整中 · 松手贴合</span>
                  </div>
                  <div v-else-if="inMotion" class="slot-placeholder">
                    <div class="ph-badge" :class="{ primary: sl.isPrimary }">{{ sl.zoneName }}</div>
                    <div class="ph-name">{{ sl.label }}</div>
                    <div class="ph-size">{{ slotSizeLabel(sl.pid) }}</div>
                  </div>
                </div>
              </div>
            </template>
            <template v-else>
              <span>虚线留位</span>
            </template>
          </div>
          <template v-if="editMode">
            <div
              v-for="sp in ruleTreeSolved.splitters"
              :key="sp.id"
              class="dock-rt-splitter"
              :class="sp.axis"
              :style="{
                left: `${sp.x}px`,
                top: `${sp.y}px`,
                width: `${sp.axis === 'vertical' ? Math.max(5, sp.w) : sp.w}px`,
                height: `${sp.axis === 'horizontal' ? Math.max(5, sp.h) : sp.h}px`,
              }"
              @pointerdown="startRuleTreeSplitterDrag(sp, $event)"
            ></div>
          </template>
        </div>
      </template>
      <template v-else>
      <!-- 顶部 IDEA 边缘停靠轨（仅折叠时显示，展开时省出空间） -->
      <div
        v-if="ws.sidebars.top && ws.sidebars.top.collapsed && (editMode || ws.sidebars.top.slots.length > 0)"
        class="dock-rail horizontal top"
        data-testid="rail-top"
      >
        <button
          class="dock-rail-chip"
          :class="{ active: !ws.sidebars.top.collapsed }"
          @click="onToggleSidebar('top')"
        >
          <span class="rail-dot"></span>
          <span>顶部栏 ({{ ws.sidebars.top.slots.length }})</span>
          <span class="rail-state">{{ ws.sidebars.top.collapsed ? '展开' : '收起' }}</span>
        </button>
      </div>

      <!-- 顶部展开的侧边栏 -->
      <template v-if="shouldShowSidebar('top') && ws.sidebars.top && !ws.sidebars.top.collapsed">
        <section
          class="dock-sidebar horizontal"
          :style="{ height: ws.sidebars.top.sizePx + 'px' }"
          data-testid="sidebar-top"
        >
          <div v-if="editMode" class="sidebar-header">
            <span class="sidebar-title">顶部栏 · {{ ws.sidebars.top.slots.length }} 窗</span>
            <div class="sidebar-tools">
              <button
                class="weight-mode"
                :class="{ manual: weightModeOf(ws.sidebars.top) === 'manual' }"
                :title="weightModeTitle(ws.sidebars.top)"
                :data-testid="'weight-mode-top'"
                @click="onToggleWeightMode('top')"
              >{{ weightModeOf(ws.sidebars.top) === 'even' ? '均分' : '手动' }}</button>
              <button
                class="weight-mode"
                :class="{ manual: ws.sidebars.top.vacancyMode === 'placeholder' }"
                title="空缺策略：拉伸填满 / 虚线留位"
                @click="onToggleVacancy('top')"
              >{{ ws.sidebars.top.vacancyMode === 'placeholder' ? '留位' : '拉伸' }}</button>
              <button title="移至左侧" @click="onMoveSidebar('top', 'left')">←</button>
              <button title="移至右侧" @click="onMoveSidebar('top', 'right')">→</button>
              <button title="移至底部" @click="onMoveSidebar('top', 'bottom')">↓</button>
              <button title="脱离为独立容器" @click="onDetachSidebar('top')">↗ 脱离</button>
              <button title="收起" @click="onToggleSidebar('top')">−</button>
              <button title="移除侧边栏（槽位保留回主区）" @click="onRemoveSidebar('top')">✕</button>
            </div>
          </div>
          <div class="sidebar-slots row-slots" :style="rowGridStyle(ws.sidebars.top.slots.length, ws.sidebars.top.weights, placeholderCount(ws.sidebars.top))">
            <template v-for="(slot, idx) in ws.sidebars.top.slots" :key="slot.pid">
              <div class="dock-slot" :class="{ primary: slot.isPrimary, focused: focusedPid === slot.pid }">
                <div class="slot-bar" @mousedown.prevent="focusGame(slot.pid)" @click="focusGame(slot.pid)">
                  <span class="slot-title">{{ editMode ? `#${slotOrder(slot.pid)} · ${slot.label}` : slot.label }}</span>
                  <div class="slot-btns" @mousedown.stop @click.stop>
                    <template v-if="editMode">
                      <button
                        class="slot-star"
                        :class="{ primary: slot.isPrimary }"
                        title="置主换位"
                        @click="onSwapPrimary(slot.pid)"
                      >{{ slot.isPrimary ? '★' : '☆' }}</button>
                      <button title="移至主区" @click="onMoveSlot(slot.pid, 'center')">⊞</button>
                      <button title="脱离为独立窗" @click="onDetachSlot(slot)">↗</button>
                    </template>
                    <button class="danger" title="关闭该游戏" @click="onCloseGame(slot)">✕</button>
                  </div>
                </div>
                <div class="slot-viewport" :data-slot-pid="slot.pid">
                  <div v-if="showSnapshots && slotSnapshots[slot.pid]" class="slot-frozen-wrap">
                    <img class="slot-frozen-img" :src="slotSnapshots[slot.pid]" draggable="false" alt="" />
                    <span class="slot-frozen-badge">调整中 · 松手贴合</span>
                  </div>
                  <div v-else-if="inMotion" class="slot-placeholder">
                    <div class="ph-badge">{{ slot.isPrimary ? '主视口' : '顶部栏' }}</div>
                    <div class="ph-name">{{ slot.label }}</div>
                    <div class="ph-size">{{ slotSizeLabel(slot.pid) }}</div>
                  </div>
                </div>
              </div>
              <div
                v-if="idx < ws.sidebars.top.slots.length - 1 || placeholderCount(ws.sidebars.top) > 0"
                class="slot-splitter vertical"
                @pointerdown="editMode && startSlotResize('top', idx, 'x', $event)"
              ></div>
            </template>
            <template v-for="ph in placeholderCount(ws.sidebars.top)" :key="'ph-top-' + ph">
              <div class="dock-slot vacant-slot"><span>虚线留位</span></div>
              <div v-if="ph < placeholderCount(ws.sidebars.top)" class="slot-splitter vertical"></div>
            </template>
            <div v-if="ws.sidebars.top.slots.length === 0 && placeholderCount(ws.sidebars.top) === 0" class="sidebar-empty">
              点击任意窗口标题条上的方位按钮即可移入顶部栏
            </div>
          </div>
        </section>
        <div
          class="dock-splitter horizontal"
          data-testid="splitter-top"
          @pointerdown="editMode && startSidebarResize('top', $event)"
        ></div>
      </template>

      <!-- 中部一行：左轨 + 左侧边栏 + 中央主画布 + 右侧边栏 + 右轨 -->
      <div class="dock-middle-row">
        <!-- 左侧 IDEA 边缘停靠轨（仅折叠时显示） -->
        <div
          v-if="ws.sidebars.left && ws.sidebars.left.collapsed && (editMode || ws.sidebars.left.slots.length > 0)"
          class="dock-rail vertical left"
          data-testid="rail-left"
        >
          <button
            class="dock-rail-chip vertical"
            :class="{ active: !ws.sidebars.left.collapsed }"
            @click="onToggleSidebar('left')"
          >
            <span class="rail-dot"></span>
            <span class="rail-vtext">左侧栏 ({{ ws.sidebars.left.slots.length }})</span>
          </button>
        </div>

        <!-- 左侧展开的侧边栏 -->
        <template v-if="shouldShowSidebar('left') && ws.sidebars.left && !ws.sidebars.left.collapsed">
          <section
            class="dock-sidebar vertical"
            :style="{ width: ws.sidebars.left.sizePx + 'px' }"
            data-testid="sidebar-left"
          >
            <div v-if="editMode" class="sidebar-header">
              <span class="sidebar-title">左侧栏 · {{ ws.sidebars.left.slots.length }}</span>
              <div class="sidebar-tools">
                <button
                  class="weight-mode"
                  :class="{ manual: weightModeOf(ws.sidebars.left) === 'manual' }"
                  :title="weightModeTitle(ws.sidebars.left)"
                  :data-testid="'weight-mode-left'"
                  @click="onToggleWeightMode('left')"
                >{{ weightModeOf(ws.sidebars.left) === 'even' ? '均分' : '手动' }}</button>
                <button
                  class="weight-mode"
                  :class="{ manual: ws.sidebars.left.vacancyMode === 'placeholder' }"
                  title="空缺策略：拉伸填满 / 虚线留位"
                  @click="onToggleVacancy('left')"
                >{{ ws.sidebars.left.vacancyMode === 'placeholder' ? '留位' : '拉伸' }}</button>
                <button title="移至右侧" @click="onMoveSidebar('left', 'right')">→</button>
                <button title="移至顶部" @click="onMoveSidebar('left', 'top')">↑</button>
                <button title="移至底部" @click="onMoveSidebar('left', 'bottom')">↓</button>
                <button title="脱离为独立容器" @click="onDetachSidebar('left')">↗</button>
                <button title="收起" @click="onToggleSidebar('left')">−</button>
                <button title="移除" @click="onRemoveSidebar('left')">✕</button>
              </div>
            </div>
            <div class="sidebar-slots col-slots" :style="colGridStyle(ws.sidebars.left.slots.length, ws.sidebars.left.weights, placeholderCount(ws.sidebars.left))">
              <template v-for="(slot, idx) in ws.sidebars.left.slots" :key="slot.pid">
                <div class="dock-slot" :class="{ primary: slot.isPrimary, focused: focusedPid === slot.pid }">
                  <div class="slot-bar" @mousedown.prevent="focusGame(slot.pid)" @click="focusGame(slot.pid)">
                    <span class="slot-title">{{ editMode ? `#${slotOrder(slot.pid)} · ${slot.label}` : slot.label }}</span>
                    <div class="slot-btns" @mousedown.stop @click.stop>
                      <template v-if="editMode">
                        <button
                          class="slot-star"
                          :class="{ primary: slot.isPrimary }"
                          title="置主换位"
                          @click="onSwapPrimary(slot.pid)"
                        >{{ slot.isPrimary ? '★' : '☆' }}</button>
                        <button title="移至主区" @click="onMoveSlot(slot.pid, 'center')">⊞</button>
                        <button title="脱离" @click="onDetachSlot(slot)">↗</button>
                      </template>
                      <button class="danger" title="关闭" @click="onCloseGame(slot)">✕</button>
                    </div>
                  </div>
                  <div class="slot-viewport" :data-slot-pid="slot.pid">
                    <div v-if="showSnapshots && slotSnapshots[slot.pid]" class="slot-frozen-wrap">
                      <img class="slot-frozen-img" :src="slotSnapshots[slot.pid]" draggable="false" alt="" />
                      <span class="slot-frozen-badge">调整中 · 松手贴合</span>
                    </div>
                    <div v-else-if="inMotion" class="slot-placeholder">
                      <div class="ph-badge">左侧栏</div>
                      <div class="ph-name">{{ slot.label }}</div>
                      <div class="ph-size">{{ slotSizeLabel(slot.pid) }}</div>
                    </div>
                  </div>
                </div>
                <div
                  v-if="idx < ws.sidebars.left.slots.length - 1 || placeholderCount(ws.sidebars.left) > 0"
                  class="slot-splitter horizontal"
                  @pointerdown="editMode && startSlotResize('left', idx, 'y', $event)"
                ></div>
              </template>
              <template v-for="ph in placeholderCount(ws.sidebars.left)" :key="'ph-left-' + ph">
                <div class="dock-slot vacant-slot"><span>虚线留位</span></div>
                <div v-if="ph < placeholderCount(ws.sidebars.left)" class="slot-splitter horizontal"></div>
              </template>
              <div v-if="ws.sidebars.left.slots.length === 0 && placeholderCount(ws.sidebars.left) === 0" class="sidebar-empty">
                空闲侧边栏 · 可从主区或他处移入游戏
              </div>
            </div>
          </section>
          <div
            class="dock-splitter vertical"
            data-testid="splitter-left"
            @pointerdown="editMode && startSidebarResize('left', $event)"
          ></div>
        </template>

        <!-- 中间主视口区（Center Stage） -->
        <main class="dock-center" data-testid="center-stage">
          <div class="center-grid" :style="centerGridStyle">
            <div
              v-for="slot in ws.centerSlots"
              :key="slot.pid"
              class="dock-slot center-slot"
              :class="{ primary: slot.isPrimary, focused: focusedPid === slot.pid }"
            >
              <div class="slot-bar" @mousedown.prevent="focusGame(slot.pid)" @click="focusGame(slot.pid)">
                <span class="slot-title">{{ editMode ? `#${slotOrder(slot.pid)} · ${slot.label}` : slot.label }}</span>
                <div class="slot-btns" @mousedown.stop @click.stop>
                  <template v-if="editMode">
                    <button
                      class="slot-star"
                      :class="{ primary: slot.isPrimary }"
                      title="置主换位"
                      @click="onSwapPrimary(slot.pid)"
                    >{{ slot.isPrimary ? '★' : '☆' }}</button>
                    <button title="移入左侧栏" @click="onMoveSlot(slot.pid, 'left')">◧</button>
                    <button title="移入右侧栏" @click="onMoveSlot(slot.pid, 'right')">◨</button>
                    <button title="移入底部栏" @click="onMoveSlot(slot.pid, 'bottom')">⬓</button>
                    <button title="脱离为独立窗" @click="onDetachSlot(slot)">↗</button>
                  </template>
                  <button class="danger" title="关闭该游戏" @click="onCloseGame(slot)">✕</button>
                </div>
              </div>
              <div class="slot-viewport" :data-slot-pid="slot.pid">
                <div v-if="showSnapshots && slotSnapshots[slot.pid]" class="slot-frozen-wrap">
                  <img class="slot-frozen-img" :src="slotSnapshots[slot.pid]" draggable="false" alt="" />
                  <span class="slot-frozen-badge">调整中 · 松手贴合</span>
                </div>
                <div v-else-if="inMotion" class="slot-placeholder center">
                  <div class="ph-badge" :class="{ primary: slot.isPrimary }">
                    {{ slot.isPrimary ? '★ 主控视口' : '主画布窗口' }}
                  </div>
                  <div class="ph-name">{{ slot.label }}</div>
                  <div class="ph-size">{{ slotSizeLabel(slot.pid) }}</div>
                </div>
              </div>
            </div>
            <div v-if="ws.centerSlots.length === 0" class="center-empty">
              主视口区暂无游戏 · {{ editMode ? '点击侧边栏窗口上的 ⊞ 按钮即可移回主区' : '点击右上角「编辑布局」调整' }}
            </div>
          </div>
        </main>

        <!-- 右侧展开的侧边栏 -->
        <template v-if="shouldShowSidebar('right') && ws.sidebars.right && !ws.sidebars.right.collapsed">
          <div
            class="dock-splitter vertical"
            data-testid="splitter-right"
            @pointerdown="editMode && startSidebarResize('right', $event)"
          ></div>
          <section
            class="dock-sidebar vertical"
            :style="{ width: ws.sidebars.right.sizePx + 'px' }"
            data-testid="sidebar-right"
          >
            <div v-if="editMode" class="sidebar-header">
              <span class="sidebar-title">右侧栏 · {{ ws.sidebars.right.slots.length }}</span>
              <div class="sidebar-tools">
                <button
                  class="weight-mode"
                  :class="{ manual: weightModeOf(ws.sidebars.right) === 'manual' }"
                  :title="weightModeTitle(ws.sidebars.right)"
                  :data-testid="'weight-mode-right'"
                  @click="onToggleWeightMode('right')"
                >{{ weightModeOf(ws.sidebars.right) === 'even' ? '均分' : '手动' }}</button>
                <button
                  class="weight-mode"
                  :class="{ manual: ws.sidebars.right.vacancyMode === 'placeholder' }"
                  title="空缺策略：拉伸填满 / 虚线留位"
                  @click="onToggleVacancy('right')"
                >{{ ws.sidebars.right.vacancyMode === 'placeholder' ? '留位' : '拉伸' }}</button>
                <button title="移至左侧" data-testid="move-right-to-left" @click="onMoveSidebar('right', 'left')">←</button>
                <button title="移至顶部" @click="onMoveSidebar('right', 'top')">↑</button>
                <button title="移至底部" @click="onMoveSidebar('right', 'bottom')">↓</button>
                <button title="脱离为独立容器" @click="onDetachSidebar('right')">↗</button>
                <button title="收起" @click="onToggleSidebar('right')">−</button>
                <button title="移除" @click="onRemoveSidebar('right')">✕</button>
              </div>
            </div>
            <div class="sidebar-slots col-slots" :style="colGridStyle(ws.sidebars.right.slots.length, ws.sidebars.right.weights, placeholderCount(ws.sidebars.right))">
              <template v-for="(slot, idx) in ws.sidebars.right.slots" :key="slot.pid">
                <div class="dock-slot" :class="{ primary: slot.isPrimary, focused: focusedPid === slot.pid }">
                  <div class="slot-bar" @mousedown.prevent="focusGame(slot.pid)" @click="focusGame(slot.pid)">
                    <span class="slot-title">{{ editMode ? `#${slotOrder(slot.pid)} · ${slot.label}` : slot.label }}</span>
                    <div class="slot-btns" @mousedown.stop @click.stop>
                      <template v-if="editMode">
                        <button
                          class="slot-star"
                          :class="{ primary: slot.isPrimary }"
                          title="置主换位"
                          @click="onSwapPrimary(slot.pid)"
                        >{{ slot.isPrimary ? '★' : '☆' }}</button>
                        <button title="移至主区" @click="onMoveSlot(slot.pid, 'center')">⊞</button>
                        <button title="脱离" @click="onDetachSlot(slot)">↗</button>
                      </template>
                      <button class="danger" title="关闭" @click="onCloseGame(slot)">✕</button>
                    </div>
                  </div>
                  <div class="slot-viewport" :data-slot-pid="slot.pid">
                    <div v-if="showSnapshots && slotSnapshots[slot.pid]" class="slot-frozen-wrap">
                      <img class="slot-frozen-img" :src="slotSnapshots[slot.pid]" draggable="false" alt="" />
                      <span class="slot-frozen-badge">调整中 · 松手贴合</span>
                    </div>
                    <div v-else-if="inMotion" class="slot-placeholder">
                      <div class="ph-badge">右侧栏</div>
                      <div class="ph-name">{{ slot.label }}</div>
                      <div class="ph-size">{{ slotSizeLabel(slot.pid) }}</div>
                    </div>
                  </div>
                </div>
                <div
                  v-if="idx < ws.sidebars.right.slots.length - 1 || placeholderCount(ws.sidebars.right) > 0"
                  class="slot-splitter horizontal"
                  @pointerdown="editMode && startSlotResize('right', idx, 'y', $event)"
                ></div>
              </template>
              <template v-for="ph in placeholderCount(ws.sidebars.right)" :key="'ph-right-' + ph">
                <div class="dock-slot vacant-slot"><span>虚线留位</span></div>
                <div v-if="ph < placeholderCount(ws.sidebars.right)" class="slot-splitter horizontal"></div>
              </template>
              <div v-if="ws.sidebars.right.slots.length === 0 && placeholderCount(ws.sidebars.right) === 0" class="sidebar-empty">
                空闲侧边栏 · 可从主区或他处移入游戏
              </div>
            </div>
          </section>
        </template>

        <!-- 右侧 IDEA 边缘停靠轨（仅折叠时显示） -->
        <div
          v-if="ws.sidebars.right && ws.sidebars.right.collapsed && (editMode || ws.sidebars.right.slots.length > 0)"
          class="dock-rail vertical right"
          data-testid="rail-right"
        >
          <button
            class="dock-rail-chip vertical"
            :class="{ active: !ws.sidebars.right.collapsed }"
            @click="onToggleSidebar('right')"
          >
            <span class="rail-dot"></span>
            <span class="rail-vtext">右侧栏 ({{ ws.sidebars.right.slots.length }})</span>
          </button>
        </div>
      </div>

      <!-- 底部展开的侧边栏 -->
      <template v-if="shouldShowSidebar('bottom') && ws.sidebars.bottom && !ws.sidebars.bottom.collapsed">
        <div
          class="dock-splitter horizontal"
          data-testid="splitter-bottom"
          @pointerdown="editMode && startSidebarResize('bottom', $event)"
        ></div>
        <section
          class="dock-sidebar horizontal"
          :style="{ height: ws.sidebars.bottom.sizePx + 'px' }"
          data-testid="sidebar-bottom"
        >
          <div v-if="editMode" class="sidebar-header">
            <span class="sidebar-title">底部栏 · {{ ws.sidebars.bottom.slots.length }} 窗</span>
            <div class="sidebar-tools">
              <button
                class="weight-mode"
                :class="{ manual: weightModeOf(ws.sidebars.bottom) === 'manual' }"
                :title="weightModeTitle(ws.sidebars.bottom)"
                :data-testid="'weight-mode-bottom'"
                @click="onToggleWeightMode('bottom')"
              >{{ weightModeOf(ws.sidebars.bottom) === 'even' ? '均分' : '手动' }}</button>
              <button
                class="weight-mode"
                :class="{ manual: ws.sidebars.bottom.vacancyMode === 'placeholder' }"
                title="空缺策略：拉伸填满 / 虚线留位"
                @click="onToggleVacancy('bottom')"
              >{{ ws.sidebars.bottom.vacancyMode === 'placeholder' ? '留位' : '拉伸' }}</button>
              <button title="移至左侧" @click="onMoveSidebar('bottom', 'left')">←</button>
              <button title="移至右侧" @click="onMoveSidebar('bottom', 'right')">→</button>
              <button title="移至顶部" @click="onMoveSidebar('bottom', 'top')">↑</button>
              <button title="脱离为独立容器" @click="onDetachSidebar('bottom')">↗ 脱离</button>
              <button title="收起" @click="onToggleSidebar('bottom')">−</button>
              <button title="移除" @click="onRemoveSidebar('bottom')">✕</button>
            </div>
          </div>
          <div class="sidebar-slots row-slots" :style="rowGridStyle(ws.sidebars.bottom.slots.length, ws.sidebars.bottom.weights, placeholderCount(ws.sidebars.bottom))">
            <template v-for="(slot, idx) in ws.sidebars.bottom.slots" :key="slot.pid">
              <div class="dock-slot" :class="{ primary: slot.isPrimary, focused: focusedPid === slot.pid }">
                <div class="slot-bar" @mousedown.prevent="focusGame(slot.pid)" @click="focusGame(slot.pid)">
                  <span class="slot-title">{{ editMode ? `#${slotOrder(slot.pid)} · ${slot.label}` : slot.label }}</span>
                  <div class="slot-btns" @mousedown.stop @click.stop>
                    <template v-if="editMode">
                      <button
                        class="slot-star"
                        :class="{ primary: slot.isPrimary }"
                        title="置主换位"
                        @click="onSwapPrimary(slot.pid)"
                      >{{ slot.isPrimary ? '★' : '☆' }}</button>
                      <button title="移至主区" @click="onMoveSlot(slot.pid, 'center')">⊞</button>
                      <button title="脱离" @click="onDetachSlot(slot)">↗</button>
                    </template>
                    <button class="danger" title="关闭" @click="onCloseGame(slot)">✕</button>
                  </div>
                </div>
                <div class="slot-viewport" :data-slot-pid="slot.pid">
                  <div v-if="showSnapshots && slotSnapshots[slot.pid]" class="slot-frozen-wrap">
                    <img class="slot-frozen-img" :src="slotSnapshots[slot.pid]" draggable="false" alt="" />
                    <span class="slot-frozen-badge">调整中 · 松手贴合</span>
                  </div>
                  <div v-else-if="inMotion" class="slot-placeholder">
                    <div class="ph-badge">底部栏</div>
                    <div class="ph-name">{{ slot.label }}</div>
                    <div class="ph-size">{{ slotSizeLabel(slot.pid) }}</div>
                  </div>
                </div>
              </div>
              <div
                v-if="idx < ws.sidebars.bottom.slots.length - 1 || placeholderCount(ws.sidebars.bottom) > 0"
                class="slot-splitter vertical"
                @pointerdown="editMode && startSlotResize('bottom', idx, 'x', $event)"
              ></div>
            </template>
            <template v-for="ph in placeholderCount(ws.sidebars.bottom)" :key="'ph-bottom-' + ph">
              <div class="dock-slot vacant-slot"><span>虚线留位</span></div>
              <div v-if="ph < placeholderCount(ws.sidebars.bottom)" class="slot-splitter vertical"></div>
            </template>
            <div v-if="ws.sidebars.bottom.slots.length === 0 && placeholderCount(ws.sidebars.bottom) === 0" class="sidebar-empty">
              空闲底部栏 · 点击任意窗口标题条上的 ⬓ 即可移入
            </div>
          </div>
        </section>
      </template>

      <!-- 底部 IDEA 边缘停靠轨（仅折叠时显示） -->
      <div
        v-if="ws.sidebars.bottom && ws.sidebars.bottom.collapsed && (editMode || ws.sidebars.bottom.slots.length > 0)"
        class="dock-rail horizontal bottom"
        data-testid="rail-bottom"
      >
        <button
          class="dock-rail-chip"
          :class="{ active: !ws.sidebars.bottom.collapsed }"
          @click="onToggleSidebar('bottom')"
        >
          <span class="rail-dot"></span>
          <span>底部栏 ({{ ws.sidebars.bottom.slots.length }})</span>
          <span class="rail-state">{{ ws.sidebars.bottom.collapsed ? '展开' : '收起' }}</span>
        </button>
      </div>
      </template>
    </div>

    <!-- 窗口边缘缩放条：网页内容窗口会把鼠标吃掉，容器窗口原生的边缘命中测试收不到消息，
         所以由页面自己接住四个边和四个角，通知宿主开始缩放 -->
    <div
      v-for="edge in RESIZE_EDGES"
      :key="edge"
      :class="['dock-resize-edge', 'edge-' + edge]"
      :data-testid="'resize-' + edge"
      @pointerdown="startWindowResize(edge, $event)"
    ></div>

    <!-- 多容器保存范围确认弹窗 -->
    <div v-if="saveModalOpen" class="dock-modal-backdrop" @click.self="closeSaveModal">
      <div class="dock-modal-card" role="dialog" aria-modal="true" aria-label="保存容器布局">
        <h4>保存容器布局</h4>
        <p>当前启动组存在多个容器或分窗，请选择保存范围：</p>
        <div class="dock-modal-actions">
          <button type="button" class="dock-modal-btn" data-testid="btn-save-single" @click="performSave('single')">
            仅保存当前容器
          </button>
          <button type="button" class="dock-modal-btn primary" data-testid="btn-save-group" @click="performSave('group')">
            保存启动组全部容器及窗口
          </button>
          <button type="button" class="dock-modal-btn ghost" @click="closeSaveModal">取消</button>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from "vue";
import AppLogo from "../components/AppLogo.vue";
import {
  SIDE_LABEL,
  addSidebar,
  buildInitialWorkspace,
  dragWeightPair,
  moveSidebarToSide,
  moveSlotToZone,
  normalizeWeights,
  reconcileRemoteSlots,
  remapSavedLayoutSlots,
  removeSidebar,
  resizeSidebar,
  setSidebarWeightMode,
  setZoneVacancyMode,
  swapSlotWithPrimary,
  toggleSidebarCollapse,
  weightModeOf,
  type DockSide,
  type DockSidebarPane,
  type DockSlotItem,
  type DockWorkspaceState,
  type DockZoneId,
} from "./dockState";
import { buildPresetWorkspace, normalizePresetId, type BuiltinPreset, type PresetId } from "./presetLayout";
import { refitWorkspace, shouldRestoreLayout } from "./dockPresetApply";
import {
  dragRuleSplitter,
  solveRuleTree,
  type RuleSplitter,
  type SolvedRuleTree,
} from "./ruleTree";

type PeerDock = {
  id: string;
  name: string;
  count: number;
  isOrigin?: boolean;
  originName?: string;
  createdSeq?: number;
};

declare global {
  interface Window {
    __dockStartDrag?: () => Promise<void> | void;
    __dockSetCover?: (active: boolean) => Promise<void> | void;
    __dockSetMotion?: (active: boolean) => Promise<void> | void;
    __dockSyncSlots?: (payloadJson: string) => Promise<void> | void;
    __dockSyncSlotsAnimated?: (payloadJson: string, focusPid: number) => Promise<void> | void;
    __dockCloseWithGames?: () => Promise<void> | void;
    __dockFocusGame?: (pid: number) => Promise<void> | void;
    __dockControl?: (action: "min" | "max" | "close") => Promise<void> | void;
    __dockSetTitle?: (title: string) => Promise<void> | void;
    __dockSetSnapshots?: (snapshots: Record<string, string>) => void;
    __dockSetNativeMotion?: (active: boolean) => void;
    __dockOnDragEnd?: () => void;
    __dockOnNativeResize?: () => void;
    __dockOnNativeRestore?: () => void;
    __dockCloseMenus?: () => void;
    __dockOnGameFocused?: (pid: number, byUser?: boolean) => void;
    __dockSetWindowRect?: (x: number, y: number, w: number, h: number) => Promise<void> | void;
    __dockRebuildPreset?: (preset: string) => Promise<void> | void;
    __dockStartResize?: (edge: string) => Promise<void> | void;
  }
}

const params = new URLSearchParams(location.search);
const isMock = params.has("mock");
const dockIdParam = params.get("dockId") || "dock-main";

const allSides: DockSide[] = ["left", "right", "top", "bottom"];
/** 窗口边缘缩放条：四条边 + 四个角（n/s/e/w 的组合） */
const RESIZE_EDGES = ["n", "s", "e", "w", "ne", "nw", "se", "sw"] as const;
/** 拖分隔条时每一格至少留这么宽（CSS 像素） */
const SLOT_MIN_PX = 120;
const ws = ref<DockWorkspaceState>(
  buildInitialWorkspace("l_top_right", [], dockIdParam, "主游戏容器", true)
);
const otherDocks = ref<PeerDock[]>([]);
const frozenPeers = ref<PeerDock[]>([]);
const editMode = ref(false);
const isOrigin = ref(true);
const originDockId = ref("");
const originName = ref("");
const editingName = ref(false);
const draftName = ref("");
const nameInputRef = ref<HTMLInputElement | null>(null);
const saveModalOpen = ref(false);
const inMotion = ref(false);
const slotSnapshots = ref<Record<number, string>>({});
const bodyEl = ref<HTMLElement | null>(null);
const bodySize = ref({
  w: Math.max(480, window.innerWidth - 2),
  h: Math.max(320, window.innerHeight - 36),
});
const openMenu = ref<"" | "addSidebar" | "mergeDock">("");
const focusedPid = ref<number>(0);
const slotSizes = ref<Record<number, { w: number; h: number }>>({});
const mountedAt = Date.now();
let lastVersion = 0;
let lastSyncSig = "";
let syncTimer: number | null = null;
let pollTimer: number | null = null;
let healTimer: number | null = null;
let ro: ResizeObserver | null = null;
/** 当前生效的预设 id；用户手动调整过或恢复了记住的排列后变 custom */
let currentPreset: PresetId = "auto";
/**
 * 上一轮轮询看到的远端预设。只在它「变了」的时候才当成外部改了预设：页面刚被
 * 手动调成 custom、记录还没跟上（或这次应答是在手动调整之前发出去的）时，远端
 * 仍是原来那个内置预设——那不是外部改动，拿它重排会把用户刚调的排列冲掉。
 */
let lastRemotePreset: PresetId | "" = "";
/** 预设排出来、且用户还没手动调过 = true（此时容器拉伸会自动按预设重排） */
let pristine = false;
/** 最近一次轮询的 cmdSeq，用于识别新指令 */
let lastCmdSeq = 0;
/** 自动切主位进行中：applyWorkspace 期间不持久化 */
let autoSwapping = false;
const autoEnterActive = ref(false);
let autoEnterCooldownUntil = 0;
/** 最近一次轮询拿到的远端槽位，供 workspace 指令 reconcile 用 */
let lastRemoteSlots: DockSlotItem[] = [];
/** 容器拉伸后的预设重排防抖定时器 */
let refitTimer: number | null = null;
/** 上次按预设构建时的可排区域尺寸，尺寸没变就不重排 */
let lastPresetW = 0;
let lastPresetH = 0;
/** 有手动调整还没写回启动组（点了「保存」才写回） */
const dirty = ref(false);
/** 标题栏里一闪而过的提示（已保存 / 已重置） */
const toastMsg = ref("");
let toastTimer: number | null = null;
/** 启动时（或上次保存 / 切预设时）的排列，「重置」回到它 */
let savedWs: DockWorkspaceState | null = null;
let savedPreset: PresetId = "auto";
let savedPristine = false;

const showSnapshots = computed(
  () => inMotion.value || Boolean(openMenu.value) || saveModalOpen.value
);

const totalSlotCount = computed(() => {
  let n = ws.value.centerSlots.length;
  for (const s of allSides) {
    n += ws.value.sidebars[s]?.slots.length ?? 0;
  }
  return n;
});

const ruleTreeSolved = computed<SolvedRuleTree | null>(() => {
  if (!ws.value.ruleTree) return null;
  const slots = allMockSlots();
  return solveRuleTree(ws.value.ruleTree, slots, bodySize.value.w, bodySize.value.h, {
    slotBarH: editMode.value ? 24 : 20,
    gap: editMode.value ? 4 : 2,
  });
});

function makeMockSnapshot(label: string, isPrimary?: boolean): string {
  const bg = isPrimary ? "#1d1810" : "#12151c";
  const fg = isPrimary ? "#d8b47c" : "#a5a29c";
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="${bg}"/><rect x="8" y="8" width="304" height="164" fill="none" stroke="${fg}" stroke-opacity="0.35" stroke-dasharray="6 4"/><text x="160" y="96" fill="${fg}" font-size="16" font-family="sans-serif" text-anchor="middle">${label.replace(/[<>&"]/g, "")}</text></svg>`;
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
}

function populateMockSnapshots() {
  const next: Record<number, string> = {};
  for (const sl of allMockSlots()) {
    next[sl.pid] = makeMockSnapshot(sl.label, sl.isPrimary);
  }
  slotSnapshots.value = next;
}

const centerGridStyle = computed(() => {
  const n = ws.value.centerSlots.length;
  const centerCols = ws.value.centerCols;
  if (centerCols > 0 && n > 0) {
    const cols = Math.min(centerCols, n);
    const rows = Math.ceil(n / cols);
    return {
      gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))`,
      gridTemplateRows: `repeat(${rows}, minmax(0, 1fr))`,
    };
  }
  if (n <= 1) return { gridTemplateColumns: "1fr", gridTemplateRows: "1fr" };
  if (n === 2) return { gridTemplateColumns: "1fr 1fr", gridTemplateRows: "1fr" };
  if (n <= 4) return { gridTemplateColumns: "1fr 1fr", gridTemplateRows: "1fr 1fr" };
  const cols = n <= 6 ? 3 : 4;
  const rows = Math.ceil(n / cols);
  return {
    gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))`,
    gridTemplateRows: `repeat(${rows}, minmax(0, 1fr))`,
  };
});

function placeholderCount(sb?: DockSidebarPane): number {
  if (!sb || sb.vacancyMode !== "placeholder") return 0;
  return Math.max(0, (sb.capacity ?? sb.slots.length) - sb.slots.length);
}

function shouldShowSidebar(side: DockSide): boolean {
  const sb = ws.value.sidebars[side];
  if (!sb) return false;
  if (!editMode.value && sb.slots.length === 0 && placeholderCount(sb) === 0) return false;
  return true;
}

function rowGridStyle(len: number, weights: number[], phCount = 0) {
  const total = len + phCount;
  if (total <= 0) return {};
  const w = normalizeWeights(len, weights);
  const fullW = phCount > 0 ? [...w, ...Array(phCount).fill(len > 0 ? w.reduce((a, b) => a + b, 0) / len : 1)] : w;
  const seam = editMode.value ? "5px" : "2px";
  const parts: string[] = [];
  for (let i = 0; i < fullW.length; i++) {
    parts.push(`${fullW[i]}fr`);
    if (i < fullW.length - 1) parts.push(seam);
  }
  return { gridTemplateColumns: parts.join(" ") };
}

function colGridStyle(len: number, weights: number[], phCount = 0) {
  const total = len + phCount;
  if (total <= 0) return {};
  const w = normalizeWeights(len, weights);
  const fullW = phCount > 0 ? [...w, ...Array(phCount).fill(len > 0 ? w.reduce((a, b) => a + b, 0) / len : 1)] : w;
  const seam = editMode.value ? "5px" : "2px";
  const parts: string[] = [];
  for (let i = 0; i < fullW.length; i++) {
    parts.push(`${fullW[i]}fr`);
    if (i < fullW.length - 1) parts.push(seam);
  }
  return { gridTemplateRows: parts.join(" ") };
}

function sideIcon(side: DockSide): string {
  switch (side) {
    case "left":
      return "◧";
    case "right":
      return "◨";
    case "top":
      return "⬒";
    case "bottom":
      return "⬓";
  }
}

/**
 * 每个槽位的画面元素上带 data-slot-pid，同步前直接从 DOM 里现查。
 * 以前用函数 ref 记在一张表里：窗口从主区挪到顶栏时，顶栏在模板里排在主区前面，
 * 顶栏先渲染（新元素的 ref 先登记），主区后卸载（旧元素的空 ref 再把登记删掉），
 * 这个窗口就从表里丢了，被当成「不可见」留在原地——两个窗口叠在一起、另一格空着。
 */
function collectViewportRects(): Map<number, DOMRect> {
  const out = new Map<number, DOMRect>();
  for (const el of document.querySelectorAll<HTMLElement>(".slot-viewport[data-slot-pid]")) {
    const pid = Number(el.dataset.slotPid);
    if (pid) {
      out.set(pid, el.getBoundingClientRect());
    }
  }
  return out;
}

function slotSizeLabel(pid: number): string {
  const s = slotSizes.value[pid];
  if (!s) return "自适应贴合";
  return `${Math.round(s.w)} × ${Math.round(s.h)}`;
}

function slotOrder(pid: number): number {
  const all: DockSlotItem[] = [...ws.value.centerSlots];
  for (const s of allSides) {
    const sb = ws.value.sidebars[s];
    if (sb) all.push(...sb.slots);
  }
  const idx = all.findIndex((x) => x.pid === pid);
  return idx >= 0 ? idx + 1 : 1;
}

/** 下拉菜单打开时用：把容器页面提到游戏窗上面（盖住模式），菜单才露得出来 */
function setCover(active: boolean) {
  window.__dockSetCover?.(active);
}

/**
 * 拖分隔条 / 窗口缩放时用：只立「调整中」标志，不动层叠关系——游戏画面留在
 * 页面上面照常显示，松手后页面重新同步槽位。旧宿主没有 motion 绑定时退回 cover。
 */
function setMotion(active: boolean) {
  if (window.__dockSetMotion) {
    window.__dockSetMotion(active);
  } else {
    window.__dockSetCover?.(active);
  }
}

function closeMenus() {
  if (openMenu.value) {
    openMenu.value = "";
    if (!saveModalOpen.value) {
      setCover(false);
    }
  }
}

function snapshotPeers() {
  frozenPeers.value = [...otherDocks.value].sort((a, b) => {
    const ao = a.isOrigin === false ? 1 : 0;
    const bo = b.isOrigin === false ? 1 : 0;
    if (ao !== bo) return ao - bo;
    const as = a.createdSeq ?? 0;
    const bs = b.createdSeq ?? 0;
    if (as !== bs) return as - bs;
    return a.id.localeCompare(b.id);
  });
}

function toggleMenu(menu: "addSidebar" | "mergeDock") {
  if (openMenu.value === menu) {
    closeMenus();
    return;
  }
  if (menu === "mergeDock") {
    snapshotPeers();
  }
  openMenu.value = menu;
  setCover(true);
}

async function toggleEditMode() {
  editMode.value = !editMode.value;
  if (!editMode.value) {
    editingName.value = false;
    closeMenus();
  }
  await nextTick();
  performSyncSlots(true);
}

async function startRename() {
  if (!editMode.value && !isMock) return;
  draftName.value = ws.value.name || "游戏容器";
  editingName.value = true;
  await nextTick();
  nameInputRef.value?.focus();
  nameInputRef.value?.select();
}

function cancelRename() {
  editingName.value = false;
}

function commitRename() {
  if (!editingName.value) return;
  editingName.value = false;
  const trimmed = draftName.value.trim();
  if (!trimmed || trimmed === ws.value.name) return;
  ws.value = { ...ws.value, name: trimmed };
  window.__dockSetTitle?.(trimmed);
  dirty.value = true;
  if (!isMock) {
    fetch("/api/dock/rename", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ dockId: ws.value.dockId, name: trimmed }),
    }).catch(() => {});
  }
  showToast("已重命名");
}

function onTitleMouseDown(e: MouseEvent) {
  if (e.button !== 0) return;
  e.preventDefault();
  window.getSelection()?.removeAllRanges();
  closeMenus();
  window.__dockStartDrag?.();
}

function controlWindow(action: "min" | "max" | "close") {
  window.__dockControl?.(action);
}

function focusGame(pid: number) {
  focusedPid.value = pid;
  window.__dockFocusGame?.(pid);
}

/** 用户手动调过排列：不再是纯预设排列，拉伸后也不自动重排；标记为未保存 */
function markManuallyAdjusted() {
  pristine = false;
  currentPreset = "custom";
  dirty.value = true;
}

/**
 * 换一套排列并同步。persist = true 表示这是用户的手动调整：标记成自定义 + 未保存
 * （只往容器记录存内存快照，要点「保存」才写回启动组）；false = 非手动动作（重置、
 * 指令 setRect、自动切主位），不碰未保存标记。
 */
async function applyWorkspace(
  next: DockWorkspaceState,
  forceSync = false,
  persist = true,
  animateFocusPid = 0
) {
  ws.value = next;
  if (persist && !autoSwapping) {
    markManuallyAdjusted();
  }
  persistLayout(false);
  await nextTick();
  performSyncSlots(forceSync, animateFocusPid > 0, animateFocusPid);
}

function cloneWorkspace(state: DockWorkspaceState): DockWorkspaceState {
  return JSON.parse(JSON.stringify(state)) as DockWorkspaceState;
}

/** 记住「当前排列 = 已保存」：重置回到它 */
function rememberSaved() {
  savedWs = cloneWorkspace(ws.value);
  savedPreset = currentPreset;
  savedPristine = pristine;
}

function showToast(msg: string) {
  toastMsg.value = msg;
  if (toastTimer !== null) {
    window.clearTimeout(toastTimer);
  }
  toastTimer = window.setTimeout(() => {
    toastMsg.value = "";
    toastTimer = null;
  }, 1500);
}

/** 保存入口：单原始容器直接保存，存在多容器或分窗时弹出范围确认 */
function onClickSave() {
  if (otherDocks.value.length === 0 && isOrigin.value) {
    void performSave("single");
    return;
  }
  closeMenus();
  saveModalOpen.value = true;
  setCover(true);
}

function closeSaveModal() {
  if (!saveModalOpen.value) return;
  saveModalOpen.value = false;
  if (!openMenu.value) {
    setCover(false);
  }
}

async function performSave(scope: "single" | "group") {
  closeSaveModal();
  if (isMock) {
    dirty.value = false;
    rememberSaved();
    showToast(scope === "group" ? "已保存全部容器" : "已保存当前容器");
    return;
  }
  try {
    await fetch("/api/dock/save", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        dockId: ws.value.dockId,
        layoutJson: JSON.stringify(ws.value),
        scope,
      }),
    });
    dirty.value = false;
    rememberSaved();
    showToast(scope === "group" ? "已保存全部容器" : "已保存当前容器");
  } catch {
    showToast("保存失败");
  }
}

/** 重置：放弃本次的手动调整，回到启动时（或上次保存 / 切预设时）的排列 */
async function resetLayout() {
  if (!savedWs) return;
  // 恢复后按远端最新槽位对一遍账：期间退出的窗口不复活、新来的窗口不丢
  const remote = lastRemoteSlots.length > 0 ? lastRemoteSlots : allMockSlots();
  const restored = reconcileRemoteSlots(cloneWorkspace(savedWs), remote);
  // 「自动切主位」开关不跟着排列走，以页面当前值为准（点开关时会写回容器记录 / 启动组）：
  // 否则启动后关掉的开关，一点「重置」又自己亮回去
  restored.autoSwap = ws.value.autoSwap;
  currentPreset = savedPreset;
  pristine = savedPristine;
  dirty.value = false;
  lastPresetW = window.innerWidth - 2;
  lastPresetH = window.innerHeight - 36;
  await applyWorkspace(restored, true, false);
  showToast("已重置");
}

function weightModeTitle(pane: DockSidebarPane): string {
  return weightModeOf(pane) === "even"
    ? "平均分配：窗口增减后重新平分。点击切成全手动"
    : "全手动：保持拖出来的比例，窗口增减只动被增减的那一格。点击切成平均分配";
}

function onToggleWeightMode(side: DockSide) {
  const pane = ws.value.sidebars[side];
  if (!pane) return;
  const next = weightModeOf(pane) === "even" ? "manual" : "even";
  applyWorkspace(setSidebarWeightMode(ws.value, side, next));
}

function onToggleVacancy(side: DockSide) {
  const pane = ws.value.sidebars[side];
  if (!pane) return;
  const nextMode = pane.vacancyMode === "placeholder" ? "stretch" : "placeholder";
  const nextCap = nextMode === "placeholder" ? Math.max(pane.capacity ?? 0, pane.slots.length + 1, 2) : pane.slots.length;
  applyWorkspace(setZoneVacancyMode(ws.value, side, nextMode, nextCap));
}

function onAddSidebar(side: DockSide) {
  openMenu.value = "";
  setCover(false);
  const next = addSidebar(ws.value, side);
  applyWorkspace(next);
}

function onRemoveSidebar(side: DockSide) {
  applyWorkspace(removeSidebar(ws.value, side));
}

function onToggleSidebar(side: DockSide) {
  applyWorkspace(toggleSidebarCollapse(ws.value, side));
}

function onMoveSidebar(from: DockSide, to: DockSide) {
  applyWorkspace(moveSidebarToSide(ws.value, from, to));
}

function onMoveSlot(pid: number, target: DockZoneId) {
  applyWorkspace(moveSlotToZone(ws.value, pid, target));
}

function onSwapPrimary(pid: number) {
  focusedPid.value = pid;
  void applyWorkspace(swapSlotWithPrimary(ws.value, pid), true, true, pid);
}

function toggleAutoSwap() {
  ws.value = { ...ws.value, autoSwap: !ws.value.autoSwap };
  // 预设排列不存排列快照，这个开关要单独写回容器记录 / 启动组，否则下次启动就丢
  if (!isMock) {
    fetch("/api/dock/autoswap", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ dockId: ws.value.dockId, on: ws.value.autoSwap }),
    }).catch(() => {});
  }
}

/**
 * 分隔条拖动的公共骨架：按下时立「调整中」标志（不动层叠关系，游戏画面照常显示），
 * 跟 pointermove 改排列；松开、取消、窗口失焦三种情况都算结束——后两种不接的话
 * 标志会一直立着，之后的层叠维护全被挡住。
 */
function runSplitterDrag(ev: PointerEvent, onMove: (e: PointerEvent) => void) {
  ev.preventDefault();
  if (isMock) {
    populateMockSnapshots();
  }
  inMotion.value = true;
  setMotion(true);
  let finished = false;
  const finish = async () => {
    if (finished) return;
    finished = true;
    window.removeEventListener("pointermove", onMove);
    window.removeEventListener("pointerup", finish);
    window.removeEventListener("pointercancel", finish);
    window.removeEventListener("blur", finish);
    inMotion.value = false;
    setMotion(false);
    markManuallyAdjusted();
    persistLayout(false);
    await nextTick();
    performSyncSlots();
    window.setTimeout(() => {
      if (!inMotion.value) slotSnapshots.value = {};
    }, 120);
  };
  window.addEventListener("pointermove", onMove);
  window.addEventListener("pointerup", finish);
  window.addEventListener("pointercancel", finish);
  window.addEventListener("blur", finish);
}

function startRuleTreeSplitterDrag(sp: RuleSplitter, ev: PointerEvent) {
  if (!ws.value.ruleTree) return;
  const startCoord = sp.axis === "vertical" ? ev.clientX : ev.clientY;
  const totalPx = Math.max(120, sp.axis === "vertical" ? bodySize.value.w : bodySize.value.h);
  const baseTree = ws.value.ruleTree;
  runSplitterDrag(ev, (e) => {
    const delta = (sp.axis === "vertical" ? e.clientX : e.clientY) - startCoord;
    ws.value = {
      ...ws.value,
      ruleTree: dragRuleSplitter(baseTree, sp.parentId, sp.index, delta / totalPx),
    };
  });
}

function startSidebarResize(side: DockSide, ev: PointerEvent) {
  const sb = ws.value.sidebars[side];
  if (!sb) return;
  const startCoord = side === "left" || side === "right" ? ev.clientX : ev.clientY;
  const startSize = sb.sizePx;

  runSplitterDrag(ev, (e) => {
    const cur = side === "left" || side === "right" ? e.clientX : e.clientY;
    let delta = cur - startCoord;
    if (side === "right" || side === "bottom") delta = -delta;
    ws.value = resizeSidebar(ws.value, side, startSize + delta);
  });
}

function startSlotResize(side: DockSide, index: number, axis: "x" | "y", ev: PointerEvent) {
  const sb = ws.value.sidebars[side];
  if (!sb || index < 0 || index >= sb.slots.length - 1) return;
  const containerEl = (ev.currentTarget as HTMLElement)?.parentElement;
  if (!containerEl) return;
  const rect = containerEl.getBoundingClientRect();
  const totalPx = Math.max(120, axis === "x" ? rect.width : rect.height);
  const startCoord = axis === "x" ? ev.clientX : ev.clientY;
  const baseWeights = normalizeWeights(sb.slots.length, sb.weights);
  const sumW = baseWeights.reduce((a, b) => a + b, 0);
  // 每格至少留 SLOT_MIN_PX 宽，换算成权重单位（原来写死 0.25，4 个窗口就是死区）
  const minW = (SLOT_MIN_PX / totalPx) * sumW;

  runSplitterDrag(ev, (e) => {
    const deltaPx = (axis === "x" ? e.clientX : e.clientY) - startCoord;
    const nextW = dragWeightPair(baseWeights, index, (deltaPx / totalPx) * sumW, minW);
    // 手动拖过比例：这个侧边栏切到全手动，之后窗口增减不再把它平分回去
    ws.value = {
      ...ws.value,
      sidebars: {
        ...ws.value.sidebars,
        [side]: { ...sb, weights: nextW, weightMode: "manual" },
      },
    };
  });
}

/** 窗口边缘缩放条按下：通知宿主自己跟光标改窗口矩形（原生缩放循环收不到网页里的鼠标） */
function startWindowResize(edge: string, ev: PointerEvent) {
  if (ev.button !== 0) return;
  ev.preventDefault();
  window.__dockStartResize?.(edge);
}

async function onDetachSlot(slot: DockSlotItem) {
  if (isMock) {
    const nextSlots = allMockSlots().filter((x) => x.pid !== slot.pid);
    ws.value = reconcileRemoteSlots(ws.value, nextSlots);
    otherDocks.value = [...otherDocks.value, { id: `mock-${slot.pid}`, name: slot.label, count: 1 }];
    scheduleSyncSlots(30);
    return;
  }
  await fetch("/api/dock/detach", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      sourceDockId: ws.value.dockId,
      pids: [slot.pid],
      title: slot.label,
      rect: { x: 120, y: 90, w: 960, h: 600 },
    }),
  });
  await refreshRemoteState();
}

async function onDetachSidebar(side: DockSide) {
  const sb = ws.value.sidebars[side];
  if (!sb || sb.slots.length === 0) return;
  const pids = sb.slots.map((x) => x.pid);
  if (isMock) {
    ws.value = removeSidebar(ws.value, side);
    for (const pid of pids) {
      ws.value = reconcileRemoteSlots(
        ws.value,
        allMockSlots().filter((x) => !pids.includes(x.pid))
      );
    }
    otherDocks.value = [
      ...otherDocks.value,
      { id: `mock-${side}`, name: `${ws.value.name} · ${SIDE_LABEL[side]}`, count: pids.length },
    ];
    scheduleSyncSlots(30);
    return;
  }
  await fetch("/api/dock/detach", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      sourceDockId: ws.value.dockId,
      pids,
      title: `${ws.value.name} · ${SIDE_LABEL[side]}`,
      rect: { x: 140, y: 100, w: 860, h: 640 },
    }),
  });
  await refreshRemoteState();
}

async function onMergeToPeer(targetDockId: string, targetSide: DockZoneId) {
  openMenu.value = "";
  setCover(false);
  if (isMock) {
    otherDocks.value = otherDocks.value.filter((p) => p.id !== targetDockId);
    return;
  }
  await fetch("/api/dock/merge", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      sourceDockId: ws.value.dockId,
      targetDockId,
      targetSide,
    }),
  });
}

async function onCloseGame(slot: DockSlotItem) {
  if (isMock) {
    const rest = allMockSlots().filter((x) => x.pid !== slot.pid);
    ws.value = reconcileRemoteSlots(ws.value, rest);
    scheduleSyncSlots(30);
    return;
  }
  await fetch("/api/dock/close-game", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ dockId: ws.value.dockId, pid: slot.pid }),
  });
  await refreshRemoteState();
}

async function onCloseContainer() {
  if (isMock) return;
  try {
    const resp = await fetch("/api/dock/close-container", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ dockId: ws.value.dockId, stopGames: true }),
    });
    if (!resp.ok) {
      throw new Error(`HTTP ${resp.status}`);
    }
    controlWindow("close");
  } catch {
    // 后端不可达时通过宿主本地校验 sky.exe 并联动结束游戏进程，避免留下孤儿窗口
    if (window.__dockCloseWithGames) {
      await window.__dockCloseWithGames();
    } else {
      controlWindow("close");
    }
  }
}

function allMockSlots(): DockSlotItem[] {
  const out: DockSlotItem[] = [...ws.value.centerSlots];
  for (const s of allSides) {
    const sb = ws.value.sidebars[s];
    if (sb) out.push(...sb.slots);
  }
  return out;
}

/**
 * 把当前排列存到容器记录。persist = true 才写回启动组（变成自定义排列）；
 * false 只留在登录器内存里——`--ctl docks` 靠它报每个窗口在哪个区域。
 */
function persistLayout(persist = true) {
  if (isMock) return;
  fetch("/api/dock/layout", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      dockId: ws.value.dockId,
      layoutJson: JSON.stringify(ws.value),
      persist,
    }),
  }).catch(() => {});
}

const VALID_ZONES: readonly DockZoneId[] = ["center", "top", "right", "left", "bottom"];

function asDockSide(v: unknown): DockSide | null {
  return v === "left" || v === "right" || v === "top" || v === "bottom" ? v : null;
}

/**
 * 指令通道（规格 W2 §2.1）：解析后端放进轮询状态里的命令并执行。
 * moveSlot / resizeSidebar / setWeights / workspace 视为用户动作（applyWorkspace 里
 * 会置 pristine=false、currentPreset="custom"、未保存；要点保存 / 下 save 才写回启动组）；
 * save / reset 对应标题栏的「保存」「重置」；setRect 只调原生桥、不改排列。
 * 未知 op、解析失败：console.warn 后忽略。
 */
async function runDockCommand(json: string) {
  let cmd: Partial<Record<string, unknown>>;
  try {
    cmd = JSON.parse(json) as Partial<Record<string, unknown>>;
  } catch {
    console.warn("[dock] cmd 解析失败，忽略:", json);
    return;
  }
  if (!cmd || typeof cmd !== "object") {
    console.warn("[dock] cmd 不是对象，忽略:", json);
    return;
  }
  switch (cmd.op) {
    case "setRect": {
      const { x, y, w, h } = cmd;
      if (
        typeof x === "number" && Number.isFinite(x) &&
        typeof y === "number" && Number.isFinite(y) &&
        typeof w === "number" && Number.isFinite(w) &&
        typeof h === "number" && Number.isFinite(h)
      ) {
        window.__dockSetWindowRect?.(x, y, w, h);
      } else {
        console.warn("[dock] setRect 参数非法，忽略:", json);
      }
      return;
    }
    case "moveSlot": {
      const pid = Number(cmd.pid);
      const zone = cmd.zone;
      if (!Number.isFinite(pid) || typeof zone !== "string" || !VALID_ZONES.includes(zone as DockZoneId)) {
        console.warn("[dock] moveSlot 参数非法，忽略:", json);
        return;
      }
      await applyWorkspace(moveSlotToZone(ws.value, pid, zone as DockZoneId), true);
      return;
    }
    case "resizeSidebar": {
      const side = asDockSide(cmd.side);
      const sizePx = Number(cmd.sizePx);
      if (!side || !Number.isFinite(sizePx) || !ws.value.sidebars[side]) {
        console.warn("[dock] resizeSidebar 参数非法，忽略:", json);
        return;
      }
      await applyWorkspace(resizeSidebar(ws.value, side, sizePx), true);
      return;
    }
    case "setWeights": {
      const side = asDockSide(cmd.side);
      const pane = side ? ws.value.sidebars[side] : undefined;
      if (!side || !pane || !Array.isArray(cmd.weights)) {
        console.warn("[dock] setWeights 参数非法 / 侧边栏不存在，忽略:", json);
        return;
      }
      await applyWorkspace(
        {
          ...ws.value,
          sidebars: {
            ...ws.value.sidebars,
            [side]: { ...pane, weights: normalizeWeights(pane.slots.length, cmd.weights as number[]), weightMode: "manual" },
          },
        },
        true,
      );
      return;
    }
    case "save": {
      void performSave("single");
      return;
    }
    case "reset": {
      await resetLayout();
      return;
    }
    case "workspace": {
      const incoming = cmd.ws as DockWorkspaceState | undefined;
      if (!incoming || !Array.isArray(incoming.centerSlots)) {
        console.warn("[dock] workspace 指令缺少合法 ws，忽略:", json);
        return;
      }
      // 外部给的排列里 pid 可能是别的批次的，同样先按账号键换成本次槽位
      const next = reconcileRemoteSlots(remapSavedLayoutSlots(incoming, lastRemoteSlots), lastRemoteSlots);
      // 「自动切主位」开关以页面当前值为准，不采用下发排列里带的
      next.autoSwap = ws.value.autoSwap;
      await applyWorkspace(next, true);
      return;
    }
    default:
      console.warn("[dock] 未知 cmd op，忽略:", cmd.op);
  }
}

/**
 * 外部改了预设（规格 W2 §2.2）：用「当前视觉顺序 + 当前主位」按新预设重建，
 * 不持久化，pristine 置 true。mock 模式经 window.__dockRebuildPreset 也能调。
 */
async function rebuildByPreset(preset: BuiltinPreset) {
  lastPresetW = window.innerWidth - 2;
  lastPresetH = window.innerHeight - 36;
  ws.value = refitWorkspace(ws.value, preset, lastPresetW, lastPresetH);
  currentPreset = preset;
  pristine = true;
  // 切预设由后端直接写回启动组：这就是新的「已保存」排列，之前的未保存调整作废
  dirty.value = false;
  rememberSaved();
  persistLayout(false); // 只存内存，给 --ctl docks 报区域用
  await nextTick();
  performSyncSlots(true);
}

/** 容器拉伸后的预设重排（规格 W2 §4）：仅纯预设排列响应，防抖 250ms；拖动 / 原生缩放中不排。 */
function schedulePresetRefit() {
  if (currentPreset === "custom" || !pristine || inMotion.value) return;
  if (refitTimer !== null) {
    window.clearTimeout(refitTimer);
  }
  refitTimer = window.setTimeout(() => {
    refitTimer = null;
    void refitPreset();
  }, 250);
}

/** 用当前窗口尺寸重算两条栏厚度；尺寸没变就不重排；不改 currentPreset / pristine、不持久化。 */
async function refitPreset() {
  if (currentPreset === "custom" || !pristine || inMotion.value) return;
  const preset: BuiltinPreset = currentPreset;
  const w = window.innerWidth - 2;
  const h = window.innerHeight - 36;
  if (w === lastPresetW && h === lastPresetH) return;
  lastPresetW = w;
  lastPresetH = h;
  ws.value = refitWorkspace(ws.value, preset, w, h);
  persistLayout(false); // 只存内存，给 --ctl docks 报区域用
  await nextTick();
  performSyncSlots(true);
}

function scheduleSyncSlots(delayMs = 50, force = false) {
  if (syncTimer !== null) {
    window.clearTimeout(syncTimer);
  }
  syncTimer = window.setTimeout(() => {
    syncTimer = null;
    performSyncSlots(force);
  }, delayMs);
}

function performSyncSlots(force = false, animate = false, focusPid = 0) {
  if (inMotion.value) return;
  const visibleMap = new Map<number, DOMRect>();
  const nextSizes: Record<number, { w: number; h: number }> = {};
  const viewportRects = collectViewportRects();

  if (ruleTreeSolved.value) {
    for (const sl of allMockSlots()) {
      const r = viewportRects.get(sl.pid);
      if (r) {
        visibleMap.set(sl.pid, r);
        nextSizes[sl.pid] = { w: Math.round(r.width), h: Math.round(r.height) };
      }
    }
  } else {
    for (const sl of ws.value.centerSlots) {
      const r = viewportRects.get(sl.pid);
      if (r) {
        visibleMap.set(sl.pid, r);
        nextSizes[sl.pid] = { w: Math.round(r.width), h: Math.round(r.height) };
      }
    }
    for (const s of allSides) {
      const sb = ws.value.sidebars[s];
      if (!sb || sb.collapsed) continue;
      for (const sl of sb.slots) {
        const r = viewportRects.get(sl.pid);
        if (r) {
          visibleMap.set(sl.pid, r);
          nextSizes[sl.pid] = { w: Math.round(r.width), h: Math.round(r.height) };
        }
      }
    }
  }

  let sizesChanged = Object.keys(nextSizes).length !== Object.keys(slotSizes.value).length;
  if (!sizesChanged) {
    for (const [k, v] of Object.entries(nextSizes)) {
      const old = slotSizes.value[Number(k)];
      if (!old || old.w !== v.w || old.h !== v.h) {
        sizesChanged = true;
        break;
      }
    }
  }
  if (sizesChanged) {
    slotSizes.value = nextSizes;
  }

  if (!window.__dockSyncSlots) return;
  const all = allMockSlots();
  const payload = {
    cssW: window.innerWidth,
    cssH: window.innerHeight,
    slots: all.map((sl) => {
      const r = visibleMap.get(sl.pid);
      return {
        pid: sl.pid,
        hwnd: sl.hwnd,
        primary: Boolean(sl.isPrimary),
        visible: Boolean(r && r.width > 20 && r.height > 20),
        x: r ? r.left : 0,
        y: r ? r.top : 0,
        w: r ? r.width : 0,
        h: r ? r.height : 0,
      };
    }),
  };

  const sigParts = [`${payload.cssW}x${payload.cssH}`];
  for (const s of payload.slots) {
    sigParts.push(`${s.pid}:${s.hwnd}:${s.visible ? 1 : 0}:${Math.round(s.x)},${Math.round(s.y)},${Math.round(s.w)},${Math.round(s.h)}`);
  }
  const sig = sigParts.join("|");
  if (!force && sig === lastSyncSig) {
    return;
  }
  const changed = sig !== lastSyncSig;
  lastSyncSig = sig;
  if (animate && window.__dockSyncSlotsAnimated) {
    window.__dockSyncSlotsAnimated(JSON.stringify(payload), focusPid);
  } else {
    window.__dockSyncSlots(JSON.stringify(payload));
  }
  if (changed) {
    reportSlotRects(payload);
  }
}

/**
 * 把这次同步的槽位矩形报给启动器（只存内存）：--ctl docks 用它算每个窗口的期望位置和
 * 偏移，窗口叠在一起 / 空一格时能直接看出是谁没到位。只在矩形变了的时候报
 * （兜底对位每 2 秒强制同步一次，多数时候没有变化）。
 */
function reportSlotRects(payload: { cssW: number; cssH: number; slots: unknown[] }) {
  if (isMock) return;
  fetch("/api/dock/slots", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      dockId: ws.value.dockId,
      viewport: { cssW: payload.cssW, cssH: payload.cssH, slots: payload.slots },
    }),
  }).catch(() => {});
}

function hasSlotHwndChanged(remoteSlots: DockSlotItem[]): boolean {
  const localByPid = new Map<number, number>();
  for (const sl of allMockSlots()) {
    localByPid.set(sl.pid, sl.hwnd);
  }
  if (remoteSlots.length !== localByPid.size) return true;
  for (const sl of remoteSlots) {
    if (localByPid.get(sl.pid) !== sl.hwnd) return true;
  }
  return false;
}

async function refreshRemoteState() {
  if (isMock) return;
  try {
    const resp = await fetch(`/api/dock/state?id=${encodeURIComponent(dockIdParam)}`);
    const data = await resp.json();
    if (!data?.ok || !data.dock) return;
    const d = data.dock;
    const nextAE = Boolean(d.autoEnterActive);
    if (autoEnterActive.value && !nextAE) {
      autoEnterCooldownUntil = Date.now() + 1800;
    }
    autoEnterActive.value = nextAE;
    otherDocks.value = Array.isArray(d.otherDocks) ? d.otherDocks : [];
    isOrigin.value = d.isOrigin !== false;
    originDockId.value = d.originDockId || "";
    originName.value = d.originName || "";
    if (!editingName.value && d.name && d.name !== ws.value.name) {
      ws.value = { ...ws.value, name: d.name };
    }
    const remoteSlots: DockSlotItem[] = Array.isArray(d.slots) ? d.slots : [];
    lastRemoteSlots = remoteSlots;

    // 指令通道：放在 lastVersion === 0 分支之前，首轮也能收到命令
    if ((d.cmdSeq ?? 0) !== lastCmdSeq) {
      lastCmdSeq = d.cmdSeq ?? 0;
      if (d.cmd) void runDockCommand(d.cmd);
    }

    if (lastVersion === 0) {
      lastVersion = d.version || 1;
      lastRemotePreset = normalizePresetId(d.preset);
      if (shouldRestoreLayout(d.preset, d.layoutJson, remoteSlots.map((s) => s.accountKey))) {
        // 恢复记住的排列（d.preset === "custom"，槽位集合与远端完全一致）
        const parsed = JSON.parse(d.layoutJson as string) as DockWorkspaceState;
        // 自动切主位以容器记录为准（页面里点过开关会写回它），排列快照里的不作数
        parsed.autoSwap = Boolean(d.autoSwap);
        // 快照里是上次那批进程的 pid：先按账号键换成这次的，否则对账时全被当成新窗口扔进主区
        ws.value = reconcileRemoteSlots(remapSavedLayoutSlots(parsed, remoteSlots), remoteSlots);
        currentPreset = "custom";
        persistLayout(false); // 只存内存，让 --ctl docks 启动后就能报出区域
      } else {
        // 其余情况：按预设引擎排（preset 为 custom 但没恢复成功时回退 auto）
        const preset = normalizePresetId(d.preset);
        const builtin: BuiltinPreset = preset === "custom" ? "auto" : preset;
        ws.value = buildPresetWorkspace(
          builtin,
          remoteSlots,
          d.id,
          d.name,
          Boolean(d.autoSwap),
          window.innerWidth - 2,
          window.innerHeight - 36
        );
        currentPreset = builtin;
        pristine = true;
        lastPresetW = window.innerWidth - 2;
        lastPresetH = window.innerHeight - 36;
        persistLayout(false); // 只存内存，给 --ctl docks 报区域用
      }
      rememberSaved(); // 启动时的排列 = 已保存的排列，「重置」回到它
      await nextTick();
      performSyncSlots(true);
      scheduleSyncSlots(350, true);
      return;
    }

    // 预设被外部改了（规格 W2 §2.2）：用新预设重建，不持久化。
    // 「改了」= 和上一轮轮询看到的不一样（见 lastRemotePreset），不是和页面当前的不一样。
    if (d.preset) {
      const remotePreset = normalizePresetId(d.preset);
      const remoteChanged = remotePreset !== lastRemotePreset;
      lastRemotePreset = remotePreset;
      if (remoteChanged && remotePreset !== "custom" && remotePreset !== currentPreset) {
        await rebuildByPreset(remotePreset);
        return;
      }
    }

    if ((d.version || 0) !== lastVersion || hasSlotHwndChanged(remoteSlots)) {
      lastVersion = d.version || lastVersion;
      const existingPids = new Set(allMockSlots().map((s) => s.pid));
      let nextWs = reconcileRemoteSlots(ws.value, remoteSlots);
      const hint = d.mergeHint as DockZoneId | undefined;
      if (hint && hint !== "center") {
        for (const sl of remoteSlots) {
          if (!existingPids.has(sl.pid)) {
            nextWs = moveSlotToZone(nextWs, sl.pid, hint);
          }
        }
      }
      ws.value = nextWs;
      await nextTick();
      performSyncSlots(true);
    }
  } catch {
    // ignore transient poll errors
  }
}

function loadMockWorkspace() {
  const mockSlots: DockSlotItem[] = [
    { pid: 1001, hwnd: 1001, accountKey: "a1", label: "主号 · 星夜", isPrimary: true, alive: true },
    { pid: 1002, hwnd: 1002, accountKey: "a2", label: "小号 · 云野", isPrimary: false, alive: true },
    { pid: 1003, hwnd: 1003, accountKey: "a3", label: "小号 · 雨林", isPrimary: false, alive: true },
    { pid: 1004, hwnd: 1004, accountKey: "a4", label: "小号 · 霞谷", isPrimary: false, alive: true },
    { pid: 1005, hwnd: 1005, accountKey: "a5", label: "小号 · 暮土", isPrimary: false, alive: true },
    { pid: 1006, hwnd: 1006, accountKey: "a6", label: "小号 · 禁阁", isPrimary: false, alive: true },
    { pid: 1007, hwnd: 1007, accountKey: "a7", label: "小号 · 晨岛", isPrimary: false, alive: true },
    { pid: 1008, hwnd: 1008, accountKey: "a8", label: "小号 · 伊甸", isPrimary: false, alive: true },
  ];
  ws.value = buildPresetWorkspace(
    "auto",
    mockSlots,
    "dock-mock",
    "IDEA 游戏工作台",
    true,
    window.innerWidth - 2,
    window.innerHeight - 36
  );
  currentPreset = "auto";
  pristine = true;
  lastPresetW = window.innerWidth - 2;
  lastPresetH = window.innerHeight - 36;
  isOrigin.value = true;
  originDockId.value = "dock-mock";
  originName.value = "";
  otherDocks.value = [
    { id: "dock-peer-1", name: "副屏容器", count: 2, isOrigin: true, createdSeq: 1 },
    { id: "dock-peer-2", name: "小号 · 霞谷（分窗）", count: 1, isOrigin: false, originName: "IDEA 游戏工作台", createdSeq: 2 },
  ];
}

function onDocKeyDown(e: KeyboardEvent) {
  if (e.key === "Escape") {
    if (saveModalOpen.value) {
      closeSaveModal();
    } else if (openMenu.value) {
      closeMenus();
    }
  }
}

onMounted(async () => {
  window.__dockSetSnapshots = (snaps: Record<string, string>) => {
    const next: Record<number, string> = {};
    if (snaps && typeof snaps === "object") {
      for (const [k, v] of Object.entries(snaps)) {
        const pid = Number(k);
        if (pid > 0 && typeof v === "string" && v) {
          next[pid] = v;
        }
      }
    }
    slotSnapshots.value = next;
  };
  window.__dockSetNativeMotion = (active: boolean) => {
    inMotion.value = active;
    if (!active) {
      scheduleSyncSlots(20, true);
      // 缩放过程中预设重排被 inMotion 挡掉了（用户停住超过防抖时间再松手时不会再有
      // 尺寸事件），结束时补排一次，否则预设排列要等下次缩放才跟上
      schedulePresetRefit();
      window.setTimeout(() => {
        if (!inMotion.value) slotSnapshots.value = {};
      }, 120);
    }
  };
  window.__dockOnDragEnd = () => {
    inMotion.value = false;
    scheduleSyncSlots(20, true);
  };
  window.__dockOnNativeResize = () => {
    scheduleSyncSlots(30);
    schedulePresetRefit();
  };
  window.__dockOnNativeRestore = () => {
    scheduleSyncSlots(40, true);
    schedulePresetRefit();
  };
  window.__dockCloseMenus = () => {
    if (saveModalOpen.value) {
      closeSaveModal();
    }
    if (openMenu.value) {
      openMenu.value = "";
      setCover(false);
    }
  };
  window.addEventListener("keydown", onDocKeyDown);
  window.__dockRebuildPreset = (preset: string) => {
    const p = normalizePresetId(preset);
    if (p === "custom") return;
    void rebuildByPreset(p);
  };
  window.__dockOnGameFocused = (pid: number, byUser?: boolean) => {
    focusedPid.value = pid;
    if (Date.now() - mountedAt < 3000) {
      return;
    }
    // 自动切主位只认用户真的点了这个游戏窗口（byUser = false：启动期登录器自动
    // 进入的提前台、客户端自己冒出来）。自动进入活跃及冷却期内一律抑制换位，
    // 防止容器窗口来回切换导致漏点或位置偏移。
    if (byUser === false) return;
    if (autoEnterActive.value || Date.now() < autoEnterCooldownUntil) return;
    if (ws.value.autoSwap && ws.value.centerSlots[0]?.pid !== pid) {
      // 自动切主位：只存内存，不写回启动组（persist = false）
      // applyWorkspace 在首个 await 前同步调 persistLayout，这里的标志位覆盖到它即可
      autoSwapping = true;
      try {
        onSwapPrimary(pid);
      } finally {
        autoSwapping = false;
      }
    }
  };

  ro = new ResizeObserver(() => {
    if (bodyEl.value) {
      const br = bodyEl.value.getBoundingClientRect();
      if (br.width > 100 && br.height > 100) {
        bodySize.value = { w: Math.round(br.width), h: Math.round(br.height) };
      }
    }
    if (!inMotion.value) {
      scheduleSyncSlots(30);
      schedulePresetRefit();
    }
  });
  ro.observe(document.documentElement);
  if (bodyEl.value) {
    ro.observe(bodyEl.value);
  }

  if (isMock) {
    loadMockWorkspace();
    await nextTick();
    performSyncSlots(true);
  } else {
    await refreshRemoteState();
    pollTimer = window.setInterval(refreshRemoteState, 1000);
    // 兜底对位：每 2 秒按当前页面强制同步一次。窗口都在位时这次同步什么都不做；
    // 哪一次同步没生效（窗口被游戏自己挪回去、刚才还不可用没纳管）最多 2 秒自动吸回，
    // 不用等下一次排列变化，更不用用户去拖一下分隔条来触发。
    healTimer = window.setInterval(() => performSyncSlots(true), 2000);
  }
});

onBeforeUnmount(() => {
  window.removeEventListener("keydown", onDocKeyDown);
  if (syncTimer !== null) window.clearTimeout(syncTimer);
  if (pollTimer !== null) window.clearInterval(pollTimer);
  if (healTimer !== null) window.clearInterval(healTimer);
  if (refitTimer !== null) window.clearTimeout(refitTimer);
  if (toastTimer !== null) window.clearTimeout(toastTimer);
  ro?.disconnect();
});
</script>

<style scoped>
.dock-shell {
  width: 100vw;
  height: 100vh;
  display: flex;
  flex-direction: column;
  background: #09090a;
  color: #f4f2ef;
  border: 1px solid rgba(255, 255, 255, 0.08);
  overflow: hidden;
  user-select: none;
  font-family: "Microsoft YaHei UI", "Segoe UI", sans-serif;
}

.dock-titlebar {
  height: 34px;
  flex: 0 0 34px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 8px 0 10px;
  background: #101012;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
  cursor: move;
}

.dock-title-left {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
}

.dock-brand-logo {
  /* 容器顶栏标识不拦截鼠标事件，保持拖拽与双击最大化手感 */
  pointer-events: none;
}

.dock-status-dot {
  flex-shrink: 0;
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: #53b888;
}

.dock-status-dot.motion {
  background: #d8b47c;
}

.dock-origin-badge {
  font-size: 10px;
  padding: 1px 5px;
  border-radius: 3px;
  background: rgba(216, 180, 124, 0.14);
  color: #d8b47c;
  border: 1px solid rgba(216, 180, 124, 0.35);
  white-space: nowrap;
}

.dock-origin-badge.detached {
  background: rgba(255, 255, 255, 0.06);
  color: #a5a29c;
  border-color: rgba(255, 255, 255, 0.14);
}

.dock-origin-badge.mini {
  margin-right: 5px;
}

.dock-name {
  font-size: 13px;
  font-weight: 600;
  color: #f4f2ef;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.dock-name-input {
  width: 150px;
  height: 22px;
  padding: 0 6px;
  border-radius: 4px;
  border: 1px solid #d8b47c;
  background: #161619;
  color: #f4f2ef;
  font-size: 12px;
  outline: none;
}

.dock-rename-btn {
  border: none;
  background: transparent;
  color: #a5a29c;
  font-size: 12px;
  cursor: pointer;
  padding: 0 3px;
}

.dock-rename-btn:hover {
  color: #d8b47c;
}

.dock-count-badge {
  font-size: 11px;
  padding: 1px 6px;
  border-radius: 4px;
  background: #161619;
  border: 1px solid rgba(255, 255, 255, 0.08);
  color: #a5a29c;
}

.dock-motion-pill {
  font-size: 11px;
  padding: 1px 7px;
  border-radius: 4px;
  background: rgba(216, 180, 124, 0.14);
  color: #d8b47c;
  border: 1px solid rgba(216, 180, 124, 0.35);
}

.dock-title-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  cursor: default;
}

.dock-menu-wrap {
  position: relative;
}

.dock-tool-btn {
  height: 24px;
  padding: 0 8px;
  font-size: 11px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.1);
  background: #161619;
  color: #cfccc6;
  cursor: pointer;
}

.dock-tool-btn:hover {
  background: #1e1e22;
  color: #f4f2ef;
}

.dock-tool-btn.active {
  border-color: #d8b47c;
  color: #d8b47c;
  background: rgba(216, 180, 124, 0.14);
}

.dock-tool-btn.accent {
  border-color: rgba(216, 180, 124, 0.35);
  color: #d8b47c;
}

.dock-dropdown {
  position: absolute;
  top: 28px;
  right: 0;
  min-width: 204px;
  background: #161619;
  border: 1px solid rgba(255, 255, 255, 0.12);
  border-radius: 6px;
  padding: 6px;
  box-shadow: 0 12px 28px rgba(0, 0, 0, 0.65);
  z-index: 999;
}

.dock-dropdown.wide {
  min-width: 256px;
}

.dock-dropdown-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 2px 6px 6px;
}

.dock-dropdown-title {
  font-size: 11px;
  color: #a5a29c;
}

.dock-refresh-btn {
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: #101012;
  color: #cfccc6;
  font-size: 10px;
  border-radius: 3px;
  padding: 1px 6px;
  cursor: pointer;
}

.dock-refresh-btn:hover {
  border-color: #d8b47c;
  color: #d8b47c;
}

.dock-dropdown-item {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 6px 8px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: #dce3f0;
  font-size: 12px;
  cursor: pointer;
}

.dock-dropdown-item:hover {
  background: #242d3e;
}

.dock-dropdown-meta {
  font-size: 10px;
  color: #7c89a0;
}

.dock-merge-group {
  padding: 6px;
  border-top: 1px solid #252c3b;
}

.dock-merge-peer {
  font-size: 12px;
  margin-bottom: 5px;
  color: #dbe3f2;
}

.dock-merge-targets {
  display: flex;
  gap: 4px;
}

.dock-merge-targets button {
  flex: 1;
  font-size: 11px;
  padding: 3px 4px;
  border-radius: 3px;
  border: 1px solid #2e384b;
  background: #1d2432;
  color: #b7c4da;
  cursor: pointer;
}

.dock-merge-targets button:hover {
  background: #2b3548;
  color: #fff;
}

.dock-win-btns {
  display: flex;
  align-items: center;
  margin-left: 4px;
}

.dock-win-btn {
  width: 28px;
  height: 26px;
  border: none;
  background: transparent;
  color: #9ba7be;
  font-size: 12px;
  border-radius: 4px;
  cursor: pointer;
}

.dock-win-btn:hover {
  background: #242b3a;
  color: #fff;
}

.dock-win-btn.close:hover {
  background: #c42b1c;
  color: #fff;
}

.dock-body {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.dock-middle-row {
  flex: 1;
  min-height: 0;
  display: flex;
}

/* IDEA 边缘停靠轨 */
.dock-rail {
  background: #11151e;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.dock-rail.horizontal {
  height: 24px;
  padding: 0 8px;
  justify-content: flex-start;
  border-bottom: 1px solid #222938;
}

.dock-rail.horizontal.bottom {
  border-bottom: none;
  border-top: 1px solid #222938;
}

.dock-rail.vertical {
  width: 26px;
  padding: 8px 0;
  flex-direction: column;
  justify-content: flex-start;
  border-right: 1px solid #222938;
}

.dock-rail.vertical.right {
  border-right: none;
  border-left: 1px solid #222938;
}

.dock-rail-chip {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 2px 10px;
  border-radius: 4px;
  border: 1px solid transparent;
  background: transparent;
  color: #8f9bb3;
  font-size: 11px;
  cursor: pointer;
}

.dock-rail-chip.vertical {
  padding: 10px 3px;
  flex-direction: column;
}

.dock-rail-chip:hover {
  background: #1b2230;
  color: #e4e8f0;
}

.dock-rail-chip.active {
  background: #1d2638;
  border-color: #2f3b52;
  color: #e2e8f0;
}

.rail-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: #475569;
}

.dock-rail-chip.active .rail-dot {
  background: #38bdf8;
}

.rail-vtext {
  writing-mode: vertical-rl;
  letter-spacing: 1px;
}

.rail-state {
  font-size: 10px;
  color: #6b7a94;
}

/* 侧边栏容器 */
.dock-sidebar {
  display: flex;
  flex-direction: column;
  background: #101012;
  flex-shrink: 0;
  min-width: 140px;
  min-height: 120px;
}

.sidebar-header {
  min-height: 26px;
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 4px;
  padding: 3px 6px 3px 8px;
  background: #161619;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}

.sidebar-title {
  font-size: 11px;
  font-weight: 600;
  color: #a5a29c;
  white-space: nowrap;
}

.sidebar-tools {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px;
}

.sidebar-tools button {
  height: 20px;
  padding: 0 4px;
  border: none;
  border-radius: 3px;
  background: transparent;
  color: #8b97ad;
  font-size: 10px;
  white-space: nowrap;
  cursor: pointer;
}

.sidebar-tools button:hover {
  background: #252e40;
  color: #fff;
}

/* 分配方式切换：平均分配时素色，切到全手动后高亮提醒 */
.sidebar-tools button.weight-mode.manual {
  color: #f5ca73;
}

.dock-tool-btn:disabled {
  opacity: 0.45;
  cursor: default;
}

.dock-toast {
  font-size: 11px;
  color: #7dd3a0;
  white-space: nowrap;
}

/* 窗口边缘缩放条：贴在页面最外圈、压在所有内容上面，透明不画东西，只负责接鼠标 */
.dock-resize-edge {
  position: fixed;
  z-index: 1000;
  background: transparent;
}

.dock-resize-edge.edge-n,
.dock-resize-edge.edge-s {
  left: 12px;
  right: 12px;
  height: 6px;
  cursor: ns-resize;
}

.dock-resize-edge.edge-e,
.dock-resize-edge.edge-w {
  top: 12px;
  bottom: 12px;
  width: 6px;
  cursor: ew-resize;
}

.dock-resize-edge.edge-n {
  top: 0;
}

.dock-resize-edge.edge-s {
  bottom: 0;
}

.dock-resize-edge.edge-e {
  right: 0;
}

.dock-resize-edge.edge-w {
  left: 0;
}

.dock-resize-edge.edge-ne,
.dock-resize-edge.edge-nw,
.dock-resize-edge.edge-se,
.dock-resize-edge.edge-sw {
  width: 12px;
  height: 12px;
}

.dock-resize-edge.edge-nw,
.dock-resize-edge.edge-se {
  cursor: nwse-resize;
}

.dock-resize-edge.edge-ne,
.dock-resize-edge.edge-sw {
  cursor: nesw-resize;
}

.dock-resize-edge.edge-nw {
  top: 0;
  left: 0;
}

.dock-resize-edge.edge-ne {
  top: 0;
  right: 0;
}

.dock-resize-edge.edge-sw {
  bottom: 0;
  left: 0;
}

.dock-resize-edge.edge-se {
  bottom: 0;
  right: 0;
}

.sidebar-slots {
  flex: 1;
  min-height: 0;
  display: grid;
  padding: 4px;
  gap: 0;
}

.sidebar-empty,
.center-empty {
  display: flex;
  align-items: center;
  justify-content: center;
  color: #6b7890;
  font-size: 12px;
  border: 1px dashed #283142;
  border-radius: 6px;
  padding: 12px;
  text-align: center;
}

/* 分割线 */
.dock-splitter,
.slot-splitter {
  background: rgba(255, 255, 255, 0.06);
  transition: background 0.12s;
  flex-shrink: 0;
}

.dock-splitter:hover,
.slot-splitter:hover {
  background: #d8b47c;
}

.dock-splitter.vertical,
.slot-splitter.vertical {
  width: 5px;
  cursor: col-resize;
}

.dock-splitter.horizontal,
.slot-splitter.horizontal {
  height: 5px;
  cursor: row-resize;
}

.dock-shell.play-mode .dock-splitter.vertical,
.dock-shell.play-mode .slot-splitter.vertical {
  width: 2px;
  cursor: default;
  background: rgba(255, 255, 255, 0.04);
}

.dock-shell.play-mode .dock-splitter.horizontal,
.dock-shell.play-mode .slot-splitter.horizontal {
  height: 2px;
  cursor: default;
  background: rgba(255, 255, 255, 0.04);
}

.dock-shell.play-mode .dock-splitter:hover,
.dock-shell.play-mode .slot-splitter:hover {
  background: rgba(255, 255, 255, 0.04);
}

/* 中央主视口区 */
.dock-center {
  flex: 1;
  min-width: 0;
  min-height: 0;
  padding: 5px;
  background: #09090a;
}

.dock-shell.play-mode .dock-center {
  padding: 3px;
}

.center-grid {
  width: 100%;
  height: 100%;
  display: grid;
  gap: 5px;
}

.dock-shell.play-mode .center-grid {
  gap: 3px;
}

/* 单个游戏槽位 */
.dock-slot {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  border: 1px solid rgba(255, 255, 255, 0.08);
  border-radius: 4px;
  overflow: hidden;
  background: #09090a;
  transition: border-color 0.24s cubic-bezier(0.4, 0, 0.2, 1);
}

.dock-slot.focused {
  border-color: rgba(216, 180, 124, 0.58);
}

.dock-slot.primary {
  /* 主位仅作为布局角色，不再使用与选中态相同的金色高亮，避免非活动时看起来像一直处于选中状态 */
}

.dock-slot.vacant-slot {
  border: 1px dashed rgba(255, 255, 255, 0.18);
  background: rgba(255, 255, 255, 0.02);
  align-items: center;
  justify-content: center;
  color: #7a7670;
  font-size: 11px;
}

.slot-bar {
  height: 24px;
  flex: 0 0 24px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 4px 0 8px;
  background: #161619;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
  cursor: pointer;
  transition: background 0.24s cubic-bezier(0.4, 0, 0.2, 1), border-color 0.24s cubic-bezier(0.4, 0, 0.2, 1);
}

.dock-shell.play-mode .slot-bar {
  height: 20px;
  flex: 0 0 20px;
  background: #101012;
}

.dock-slot.focused .slot-bar {
  background: linear-gradient(90deg, rgba(216, 180, 124, 0.24) 0%, rgba(216, 180, 124, 0.08) 100%);
  border-bottom-color: rgba(216, 180, 124, 0.48);
}

.slot-title {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  color: #f4f2ef;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transition: color 0.24s cubic-bezier(0.4, 0, 0.2, 1);
}

.dock-slot.focused .slot-title::before {
  content: "";
  width: 5px;
  height: 5px;
  border-radius: 50%;
  background: #d8b47c;
  flex-shrink: 0;
}

.dock-slot.focused .slot-title {
  color: #f7dfb8;
  font-weight: 600;
}

.slot-btns {
  display: flex;
  align-items: center;
  gap: 2px;
  flex-shrink: 0;
}

.slot-btns button {
  width: 20px;
  height: 18px;
  border: none;
  border-radius: 3px;
  background: transparent;
  color: #8c98ae;
  font-size: 11px;
  cursor: pointer;
  padding: 0;
}

.slot-btns button:hover {
  background: #293347;
  color: #fff;
}

.slot-btns button.danger:hover {
  background: #c42b1c;
  color: #fff;
}

.slot-star.primary {
  color: #f5b942;
}

.slot-viewport {
  flex: 1;
  min-height: 0;
  position: relative;
  background: #080a0f;
}

/* 轻量占位卡片：0 截屏开销，纯 CSS 144Hz */
.slot-placeholder {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 6px;
  background: radial-gradient(circle at 50% 45%, #161e2e 0%, #0b0e15 80%);
  border: 1px dashed rgba(99, 123, 168, 0.35);
}

.slot-placeholder.center {
  background: radial-gradient(circle at 50% 45%, #1a2234 0%, #0b0e15 80%);
}

.ph-badge {
  font-size: 11px;
  padding: 2px 8px;
  border-radius: 999px;
  background: rgba(56, 189, 248, 0.14);
  color: #7dd3fc;
  border: 1px solid rgba(56, 189, 248, 0.3);
}

.ph-badge.primary {
  background: rgba(229, 169, 60, 0.16);
  color: #f6c86e;
  border-color: rgba(229, 169, 60, 0.4);
}

.ph-name {
  font-size: 14px;
  font-weight: 600;
  color: #e2e8f0;
}

.ph-size {
  font-size: 12px;
  font-family: Consolas, monospace;
  color: #8b9bb4;
}

.dock-modal-backdrop {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.65);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 1200;
}

.dock-modal-card {
  width: 340px;
  max-width: 90vw;
  background: #161619;
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 8px;
  padding: 16px;
  color: #f4f2ef;
  box-shadow: 0 18px 42px rgba(0, 0, 0, 0.72);
}

.dock-modal-card h4 {
  margin: 0 0 8px;
  font-size: 14px;
  color: #f4f2ef;
}

.dock-modal-card p {
  margin: 0 0 14px;
  font-size: 12px;
  color: #a5a29c;
  line-height: 1.5;
}

.dock-modal-actions {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.dock-modal-btn {
  height: 32px;
  border-radius: 5px;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: #101012;
  color: #f4f2ef;
  font-size: 12px;
  cursor: pointer;
}

.dock-modal-btn:hover {
  border-color: #d8b47c;
}

.dock-modal-btn.primary {
  background: #d8b47c;
  border-color: #d8b47c;
  color: #141210;
  font-weight: 600;
}

.dock-modal-btn.ghost {
  background: transparent;
  color: #a5a29c;
}
.slot-frozen-wrap {
  position: absolute;
  inset: 0;
  overflow: hidden;
  background: #09090a;
}
.slot-frozen-img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
  user-select: none;
  pointer-events: none;
}
.slot-frozen-badge {
  position: absolute;
  right: 6px;
  bottom: 6px;
  padding: 2px 6px;
  border-radius: 4px;
  background: rgba(9, 9, 10, 0.78);
  border: 1px solid rgba(216, 180, 124, 0.4);
  color: #d8b47c;
  font-size: 10px;
}
.dock-ruletree-stage {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: hidden;
  background: #09090a;
}
.dock-rt-slot {
  position: absolute;
}
.slot-viewport-wrap {
  flex: 1;
  min-height: 0;
  position: relative;
  background: #080a0f;
}
.dock-rt-slot .slot-viewport {
  position: absolute;
}
.dock-rt-splitter {
  position: absolute;
  z-index: 30;
  background: rgba(216, 180, 124, 0.25);
  transition: background 0.12s;
}
.dock-rt-splitter:hover {
  background: #d8b47c;
}
.dock-rt-splitter.vertical {
  cursor: col-resize;
}
.dock-rt-splitter.horizontal {
  cursor: row-resize;
}
</style>
