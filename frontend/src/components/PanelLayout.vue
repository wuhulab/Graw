<!--
  PanelLayout.vue — 标准面板前端模式外壳（1Panel 风格侧边栏布局）

  作用：替代工具栏式「类桌面」界面。布局 = 顶栏 + 左侧分组菜单 + 可选标签栏 + 右侧内容区。
        内容区一次只挂载「激活窗口」的组件：多标签模式下用 KeepAlive 缓存失活窗口的组件
        实例（DOM 卸载、状态/WS 连接保留，切回即恢复）；单页切换模式下直接销毁重建。
  数据：windows（App.vue openWindows 响应式数组）、activeId（激活窗口 id）、
        menuShortcuts（当前用户可见的桌面快捷方式，用于分组菜单）、hostName（主机徽标）。
  事件（emits）：open(key)   —— 点侧边栏菜单 / 用户菜单，App 侧复用 openWindow 的门控逻辑
                 focus(id)   —— 点标签，App 侧复用 focusWindow（同步 activeWindowId + 请求节点）
                 close(id)   —— 关闭标签/内容（App 侧走 handleCloseWindow，含 dirty 确认）
                 dirty/attrs —— 其余约 50 个 openXxx 事件经 $attrs 透传给 WindowContent
  （注：本组件不声明 openXxx，inheritAttrs:false 后统一由内容区 WindowContent 显式接收）
-->
<template>
  <div class="pnl-root">
    <!-- 顶栏：汉堡 + 当前标题 + 主机徽标 + 用户菜单 -->
    <header class="pnl-topbar">
      <button class="pnl-iconbtn" :title="$t('panel.toggleSidebar')" @click="toggleSidebar">
        <Menu :size="18" />
      </button>
      <div class="pnl-topbar-title" title="Graw">Graw</div>
      <div class="pnl-topbar-right">
        <!-- 主机切换：点击当前主机名弹出节点列表，选择即切换当前管理主机 -->
        <div v-if="hostName && isAdmin()" class="pnl-hostswitch" @click.stop>
          <button class="pnl-host" :class="{ remote: hostRemote }" :title="hostName" @click="onHostToggle">
            {{ hostName }}
            <ChevronDown :size="12" class="pnl-host-chev" :class="{ open: hostMenuOpen }" />
          </button>
          <Transition name="pnl-drop">
            <div v-if="hostMenuOpen" class="pnl-dropdown pnl-host-menu">
              <div class="pnl-drop-head">{{ $t('panel.switchHost') }}</div>
              <button
                v-for="n in nodeList"
                :key="n.id"
                class="pnl-drop-item"
                :class="{ check: n.id === nodeCurrentId }"
                @click="switchHost(n)"
              >
                <span class="pnl-item-icon"><Server :size="14" /></span>
                <span class="pnl-drop-check">{{ n.id === nodeCurrentId ? '✓' : '' }}</span>
                <span style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">{{ n.name || n.id }}</span>
              </button>
              <button v-if="!nodeList.length" class="pnl-drop-item" disabled style="color:var(--g-text-muted);">
                {{ $t('panel.noNodes') }}
              </button>
            </div>
          </Transition>
        </div>
        <div class="pnl-usermenu" @click.stop>
          <button class="pnl-iconbtn" :title="userName" @click="userMenuOpen = !userMenuOpen">
            <UserCircle2 :size="20" />
          </button>
          <Transition name="pnl-drop">
            <div v-if="userMenuOpen" class="pnl-dropdown">
              <div class="pnl-drop-head">
                <div class="pnl-drop-user">{{ userName }}</div>
                <div class="pnl-drop-role">{{ userRole }}</div>
              </div>
              <button v-if="isAdmin()" class="pnl-drop-item" @click="menuAction('users')">
                <UserCircle2 :size="14" /> {{ $t('app.accountManage') }}
              </button>
              <button class="pnl-drop-item" @click="menuAction('changepwd')">
                <KeyRound :size="14" /> {{ $t('app.changePassword') }}
              </button>
              <button class="pnl-drop-item" @click="menuAction('settings')">
                <Settings :size="14" /> {{ $t('app.settings') }}
              </button>
              <button v-if="isAdmin()" class="pnl-drop-item" @click="menuAction('uisettings')">
                <Palette :size="14" /> {{ $t('app.shortcut.uisettings') }}
              </button>
              <!-- 关于外链：源码仓库 / 捐赠（置于退出登录上方，文案复用 settings.about 既有 i18n 键） -->
              <div class="pnl-drop-sep"></div>
              <button class="pnl-drop-item" @click="openExternal(SOURCE_REPO_URL)">
                <Github :size="14" /> {{ $t('settings.about.githubSource') }}
              </button>
              <button class="pnl-drop-item" @click="openExternal(DONATE_URL)">
                <Heart :size="14" /> {{ $t('settings.about.donate') }}
              </button>
              <div class="pnl-drop-sep"></div>
              <button class="pnl-drop-item danger" @click="onLogout">
                <LogOut :size="14" /> {{ $t('app.logout') }}
              </button>
            </div>
          </Transition>
        </div>
      </div>
    </header>

    <div class="pnl-body">
      <!-- 侧边栏（宽屏） / 抽屉（移动端） -->
      <Transition name="pnl-slide">
        <aside v-show="sidebarVisible" class="pnl-sidebar" :class="[{ 'pnl-hide-text': collapsed && !isMobile }, { 'pnl-drawer': isMobile }]">
          <!-- 品牌区仅保留顶部栏（汉堡前的 Graw 标识），这里不再重复 Logo -->

          <!-- 快速搜索：按名称/标题实时过滤菜单项 -->
          <div v-if="!(collapsed && !isMobile)" class="pnl-search">
            <Search :size="14" class="pnl-search-icon" />
            <!-- autocomplete/name/type 明确声明为搜索框：避免浏览器密码管理器把登录用户名
                 （如 admin）自动填进来，触发过滤后让侧边栏看起来「少了应用」。
                 初始 readonly，用户点击/聚焦后才可输入，进一步阻止加载期自动填充。 -->
            <input
              v-model.trim="search"
              type="search"
              name="graw-panel-menu-search"
              :readonly="!searchReady"
              :placeholder="$t('panel.searchPlaceholder')"
              spellcheck="false"
              autocomplete="off"
              autocapitalize="off"
              autocorrect="off"
              @pointerdown="activateSearch"
              @focus="activateSearch"
            />
            <button v-if="search" class="pnl-search-clear" @click="search = ''"><X :size="12" /></button>
          </div>

          <!-- 主页固定入口：系统概览 + 实时监控 + 系统信息/备忘录 -->
          <button
            class="pnl-item pnl-home-entry"
            :class="{ active: currentMenuKey === 'panelhome' }"
            :title="$t('panel.home')"
            @click="menuAction('panelhome')"
          >
            <span class="pnl-item-icon"><Home :size="16" /></span>
            <span v-if="!(collapsed && !isMobile)" class="pnl-item-label">{{ $t('panel.home') }}</span>
          </button>

          <!-- 收藏分组：右键应用收藏后置顶显示在侧边栏最上方（样式与普通分组一致） -->
          <div v-if="favoriteItems.length && !searching" class="pnl-group pnl-fav-group">
            <div class="pnl-group-head pnl-fav-head">
              <span class="pnl-group-title">{{ $t('panel.favorites') }}</span>
            </div>
            <div class="pnl-group-items">
              <button
                v-for="it in favoriteItems"
                :key="'fav-' + it.key"
                class="pnl-item"
                :class="{ active: it.key === currentMenuKey }"
                :title="itemName(it)"
                @click="menuAction(it.key)"
                @contextmenu.prevent.stop="openFavMenu($event, it.key)"
              >
                <span class="pnl-item-icon"><component :is="it.icon" :size="16" /></span>
                <span v-if="!(collapsed && !isMobile)" class="pnl-item-label">{{ itemName(it) }}</span>
              </button>
            </div>
          </div>

          <!-- 分组菜单 -->
          <nav class="pnl-menu">
            <div v-for="g in groups" :key="g.key" class="pnl-group" :class="{ active: expandedSet.has(g.key) || searching }">
              <!-- 折叠为窄图标条时隐藏分组标题与折叠按钮，全部分组项直接展开 -->
              <button v-if="!(collapsed && !isMobile)" class="pnl-group-head" :title="$t(g.titleKey)" @click.stop="toggleGroup(g.key)">
                <span class="pnl-group-title">{{ $t(g.titleKey) }}</span>
                <ChevronDown :size="14" class="pnl-chev" :class="{ open: expandedSet.has(g.key) || searching }" />
              </button>
              <div v-show="expandedSet.has(g.key) || searching || (collapsed && !isMobile)" class="pnl-group-items">
                <button
                  v-for="it in g.items"
                  :key="it.key"
                  class="pnl-item"
                  :class="{ active: it.key === currentMenuKey }"
                  :title="itemName(it)"
                  @click="menuAction(it.key)"
                  @contextmenu.prevent.stop="openFavMenu($event, it.key)"
                >
                  <span class="pnl-item-icon">
                    <component :is="it.icon" :size="16" />
                    <!-- Star 锁定角标：未点亮 Star 时，高级业务模块图标右下角显示小锁 -->
                    <Lock v-if="it.starLocked" :size="9" class="pnl-item-lock" />
                  </span>
                  <span v-if="!(collapsed && !isMobile)" class="pnl-item-label">{{ itemName(it) }}</span>
                </button>
              </div>
            </div>
          </nav>
        </aside>
      </Transition>

      <!-- 移动端抽屉遮罩 -->
      <Transition name="pnl-fade">
        <div v-if="isMobile && drawerOpen" class="pnl-mask" @click="drawerOpen = false"></div>
      </Transition>

      <!-- 主内容：标签栏 + 内容区 -->
      <main class="pnl-main">
        <!-- 标签栏（多标签模式） -->
        <div v-if="showTabs && windows.length" class="pnl-tabs">
          <div
            v-for="w in windows"
            :key="w.id"
            class="pnl-tab"
            :class="{ active: w.id === activeId }"
            :title="tabTitle(w)"
            @click="emit('focus', w.id)"
          >
            <span class="pnl-tab-icon"><component :is="w.icon" :size="14" /></span>
            <span class="pnl-tab-title">{{ tabTitle(w) }}</span>
            <button v-if="!panelSecurity.tab_lock" class="pnl-tab-close" :title="$t('panel.closeTab')" @click.stop="emit('close', w.id)"><X :size="12" /></button>
            <span v-else class="pnl-tab-lock" :title="$t('settings.tabLockOn')"><Lock :size="11" /></span>
          </div>
        </div>

        <!-- 内容区：仅挂载激活窗口 -->
        <div class="pnl-content">
          <template v-if="activeWindow">
            <!-- 多标签模式：KeepAlive 缓存失活窗口实例（DOM 卸载、状态保留），限制缓存数量防膨胀。
                 窗口内容事件统一由 mergedContentEvents（含 openXxx / close / dirty）显式下发，不依赖隐式 attrs -->
            <KeepAlive v-if="showTabs" :max="20">
              <WindowContent
                :key="'w' + activeWindow.id"
                :window="activeWindow"
                :content-events="mergedContentEvents"
              />
            </KeepAlive>
            <!-- 单页切换模式：直接渲染（切换即销毁重建，不缓存） -->
            <WindowContent
              v-else
              :key="'s' + activeWindow.id"
              :window="activeWindow"
              :content-events="mergedContentEvents"
            />
          </template>
          <div v-else class="pnl-empty">
            <LayoutGrid :size="40" class="pnl-empty-icon" />
            <div class="pnl-empty-text">{{ $t('panel.emptyHint') }}</div>
            <div class="pnl-empty-sub">{{ $t('panel.emptySub') }}</div>
          </div>
        </div>

        <!-- 页脚：社区版版权与版本号。放在主内容列内（左侧菜单栏右侧），不横跨/遮挡菜单栏。
             版本号取公开接口 /api/health；点击后打开「设置 → 关于」页查看版本检测与一键更新。 -->
        <footer class="pnl-footer">
          <span class="pnl-footer-built">
            <!-- 品牌外链：用 i18n-t + 具名插槽，保证不同语种下的语序正确 -->
            <i18n-t keypath="panel.footer.builtOn" tag="span">
              <template #graw>
                <a class="pnl-footer-link" :href="SOURCE_REPO_URL" target="_blank" rel="noopener noreferrer">Graw</a>
              </template>
            </i18n-t>
          </span>
          <span class="pnl-footer-copy">{{ $t('panel.footer.copyright') }}</span>
          <button
            v-if="panelVersion"
            class="pnl-footer-version"
            :title="$t('panel.footer.versionTip')"
            @click="emit('open-version')"
          >v{{ panelVersion }}</button>
          <a
            class="pnl-footer-link"
            :href="FEEDBACK_URL"
            :title="$t('panel.footer.feedbackTip')"
            target="_blank"
            rel="noopener noreferrer"
          >{{ $t('panel.footer.feedback') }}</a>
        </footer>
      </main>
    </div>

    <!-- 侧边栏应用右键菜单：收藏 / 取消收藏 / 隐藏此应用（收藏置顶；隐藏后在设置里可恢复） -->
    <Transition name="pnl-drop">
      <div
        v-if="favMenu.show"
        class="pnl-ctxmenu"
        :style="{ left: favMenu.x + 'px', top: favMenu.y + 'px' }"
        @click.stop
      >
        <div class="pnl-ctxmenu-title">{{ favMenu.name }}</div>
        <button class="pnl-drop-item" @click="toggleFavoriteFromMenu">
          <Star :size="14" :fill="favMenu.favorited ? 'currentColor' : 'none'" />
          {{ favMenu.favorited ? $t('panel.favRemove') : $t('panel.favAdd') }}
        </button>
        <button v-if="favMenu.hideable" class="pnl-drop-item" @click="hideAppFromMenu">
          <EyeOff :size="14" />
          {{ $t('panel.hideApp') }}
        </button>
      </div>
    </Transition>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted, onUnmounted, markRaw, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Menu, X, Search, LogOut, Settings, UserCircle2, KeyRound, Palette,
  ChevronDown, LayoutGrid, Home, Server, Github, Heart, Lock, Star, EyeOff,
} from 'lucide-vue-next'
import WindowContent from './WindowContent.vue'
import { panelApi } from '../api'
import { isAdmin } from '../store/auth'
import { desktopPrefs, isFavorite, toggleFavorite, hideShortcut } from '../store/desktopPrefs'   // 应用收藏 / 隐藏（支持分账号隔离）
import { nodes, refreshNodes, setCurrentNode } from '../store/nodes'   // 多节点状态与当前主机切换
import { panelSecurity } from '../store/panelSecurity'   // 标签页锁定

// 主窗口面板模式：菜单分组定义（组标题 i18n key + 成员 key 清单）。
// 成员 key 与 App.vue shortcuts/extras（openWindow）保持一致，缺失的项自动跳过。
const MENU_GROUPS = [
  { key: 'monitor', titleKey: 'panel.menu.monitor', items: ['nodeoverview', 'monitoring', 'metricshistory', 'webstats'] },
  { key: 'site', titleKey: 'panel.menu.site', items: ['sites', 'rewrite', 'siteopts', 'certcheck', 'gitdeploy'] },
  { key: 'database', titleKey: 'panel.menu.database', items: ['database'] },
  { key: 'container', titleKey: 'panel.menu.container', items: ['docker', 'runtime', 'vms', 'process', 'imgsafety', 'slowquery'] },
  { key: 'file', titleKey: 'panel.menu.file', items: ['files', 'recycle', 'netstorage', 'ftpusers'] },
  { key: 'network', titleKey: 'panel.menu.network', items: ['frp', 'vpn', 'netmap'] },
  { key: 'security', titleKey: 'panel.menu.security', items: ['shunxprotection', 'apikeys', 'sessions'] },
  { key: 'task', titleKey: 'panel.menu.task', items: ['tasks', 'batch', 'sync', 'report'] },
  { key: 'store', titleKey: 'panel.menu.store', items: ['appstore'] },
  { key: 'system', titleKey: 'panel.menu.system', items: ['logs', 'disks', 'phpversions', 'terminal', 'foxcode', 'opsassistant', 'rollback', 'ai', 'uisettings', 'settings', 'users', 'changepwd'] },
]

// 不在桌面 shortcuts 里的内部门栏入口（对应 App.vue openWindow 的 extras key）
const EXTRA_DEFS = {
  settings: { key: 'settings', label: '设置', titleKey: 'app.winTitle.settings', icon: markRaw(Settings) },
  users: { key: 'users', label: '账号管理', titleKey: 'app.winTitle.users', icon: markRaw(UserCircle2), adminOnly: true },
  changepwd: { key: 'changepwd', label: '修改密码', titleKey: 'app.winTitle.changepwd', icon: markRaw(UserCircle2) },
}

const props = defineProps({
  windows: { type: Array, default: () => [] },            // 已打开窗口列表（App.vue openWindows）
  activeId: { type: [Number, String], default: null },        // 激活窗口 id（无窗口时为 null）
  user: { type: Object, default: null },                  // 当前登录用户（auth.user）
  menuShortcuts: { type: Array, default: () => [] },      // 当前用户可见的桌面快捷方式清单
  hostName: { type: String, default: '' },                // 当前管理主机名称（空则不显示徽标）
  hostRemote: { type: Boolean, default: false },          // 当前主机是否为远程（SSH）节点
  showTabs: { type: Boolean, default: true },             // 多标签缓存模式（false = 单页切换）
  contentEvents: { type: Object, default: () => ({}) },   // 窗口内容事件（App 的 winEvents：openXxx 处理器），显式透传给内容区
})
const emit = defineEmits(['open', 'focus', 'close', 'dirty', 'logout', 'open-version'])
// 不把 attrs 落到根元素：openXxx 事件全部由内容区 WindowContent 显式接收后再转给具体窗口组件
defineOptions({ inheritAttrs: false })

const { t } = useI18n()

// ---- 关于外链（源码仓库 / 捐赠）----
// 集中常量便于后续更换地址；点击后新标签页打开，失败仅提示不中断界面
const SOURCE_REPO_URL = 'https://github.com/wuhulab/Graw'   // 源码仓库
const DONATE_URL = 'https://afdian.com/a/shunianssy'        // 捐赠（爱发电）
const FEEDBACK_URL = 'https://v.wjx.cn/vm/YoBQF33.aspx'     // 使用反馈问卷

/**
 * 新标签页打开外部链接
 * @param {string} url - 目标地址
 */
function openExternal(url) {
  userMenuOpen.value = false   // 先收起用户菜单，避免新标签页打开后菜单残留
  try {
    window.open(url, '_blank', 'noopener')
  } catch (e) {
    // 浏览器拦截弹窗等异常：仅提示，不影响面板其余操作
    console.error('[panel] 打开外链失败:', url, e)
    alert(`${url}`)
  }
}

// ---- 页脚版本号 ----
// 版本号来自公开接口 /api/health（与「设置 → 关于」同源）；获取失败只隐藏版本按钮，
// 版权信息照常展示，不影响面板其余功能。
const panelVersion = ref('')
async function loadPanelVersion() {
  try {
    const res = await panelApi.health()
    panelVersion.value = res.version || ''
  } catch (e) {
    panelVersion.value = ''
  }
}
onMounted(loadPanelVersion)

// ---- 顶栏/用户信息 ----
const userName = computed(() => props.user?.username || 'admin')
const userRole = computed(() => {
  const isAdm = isAdmin()
  return isAdm ? t('app.admin') : t('app.normalUser')
})
const userMenuOpen = ref(false)

// ---- 顶栏主机切换 ----
const hostMenuOpen = ref(false)                    // 主机切换下拉可见性
const nodeList = computed(() => nodes.list)         // 已配置节点列表（本机 + SSH 子节点）
const nodeCurrentId = computed(() => nodes.currentId)
// 打开主机切换下拉：节点列表未加载则先拉取（非管理员不会触达此处）
async function onHostToggle() {
  if (!nodes.loaded && isAdmin()) {
    try { await refreshNodes() } catch (e) { /* 拉取失败时以下拉现有数据为准 */ }
  }
  hostMenuOpen.value = !hostMenuOpen.value
}
// 选择目标主机：切换当前管理主机（后端持久化），切换后关闭下拉
async function switchHost(n) {
  if (n.id === nodeCurrentId.value) { hostMenuOpen.value = false; return }
  try {
    await setCurrentNode(n.id)
    hostMenuOpen.value = false
  } catch (e) {
    alert((e?.response?.data?.detail) || `${n.name || n.id} 切换失败`)
  }
}

// 当前激活窗口（内容区渲染对象）；顶栏标题始终固定为品牌名 Graw，不随窗口变化
const activeWindow = computed(() => props.windows.find((x) => x.id === props.activeId) || null)

// 标签标题
function tabTitle(w) {
  if (!w) return ''
  if (w.titleKey) return t(w.titleKey, w.titleArgs)
  return w.title || w.key || ''
}

// 关闭内容区窗口：冒泡给 App 的 handleCloseWindow（含 editor dirty 确认），
// 并把关闭目标窗口的 id 一并带出
function onContentClose() {
  if (!activeWindow.value) return
  emit('close', activeWindow.value.id)
}

// 内容区窗口 dirty 标记：冒泡给 App，按 id 更新对应窗口（编辑器未保存提示用）
function onContentDirty(value) {
  if (!activeWindow.value) return
  emit('dirty', { id: activeWindow.value.id, value })
}

// 统一的内容事件字典：App 传入的 openXxx 处理器 + 按当前激活窗口定位的 close/dirty，
// 一并显式下发给 WindowContent（不依赖 attrs 自动继承，兼容多根窗口组件）
const mergedContentEvents = computed(() => ({
  ...props.contentEvents,
  onClose: () => onContentClose(),
  onDirty: (v) => onContentDirty(v),
}))

// ---- 侧边栏（分组菜单 + 搜索 + 折叠/抽屉） ----
// UI 折叠状态本地持久化：侧边栏折叠（汉堡）与分组展开/收起的记录存 localStorage，
// 刷新/重进面板模式后保持用户上次的折叠习惯。
const PNL_UI_KEY = 'graw_panel_ui'   // 本地存储键：{ collapsed, expanded: [...] }
function loadPanelUi() {
  try {
    const raw = localStorage.getItem(PNL_UI_KEY)
    return raw ? JSON.parse(raw) : null
  } catch (e) {
    // 存储损坏/不可用时回退默认（全部展开、侧边栏不折叠）
    return null
  }
}
const savedPanelUi = loadPanelUi()

const collapsed = ref(!!(savedPanelUi && savedPanelUi.collapsed))  // 宽屏折叠为窄图标条
const drawerOpen = ref(false)                                       // 移动端抽屉展开
const isMobile = ref(false)                                         // 是否进入移动端布局（<768px）
const search = ref('')                                              // 菜单过滤关键词
// 搜索框是否已由用户激活：初始 readonly，避免浏览器密码管理器在页面加载时
// 把登录用户名（如 admin）自动填进来，把菜单过滤成只剩「主页」。
const searchReady = ref(false)
// 只有用户真正激活搜索框后才让关键词参与过滤：自动填充的值不生效，避免侧边栏「看起来少了应用」
const searching = computed(() => searchReady.value && search.value.trim().length > 0)

// 首次点击/聚焦搜索框时激活：只读期间用户无法输入，框内已有内容只可能是浏览器自动填充，
// 直接清空，让搜索从干净状态开始。
function activateSearch() {
  if (searchReady.value) return
  searchReady.value = true
  search.value = ''
}

// 组展开状态：优先恢复上次记忆，首次使用默认全展开
const expandedSet = reactive(
  new Set(
    savedPanelUi && Array.isArray(savedPanelUi.expanded) && savedPanelUi.expanded.length
      ? savedPanelUi.expanded
      : MENU_GROUPS.map((g) => g.key)
  )
)

// 折叠/组展开变化即落盘（deep 监听覆盖 Set 的增删）
watch(
  () => ({ collapsed: collapsed.value, expanded: Array.from(expandedSet) }),
  (v) => {
    try {
      localStorage.setItem(PNL_UI_KEY, JSON.stringify(v))
    } catch (e) {
      // 存储不可用（如隐私模式）时忽略，仅影响刷新后的 UI 记忆
    }
  },
  { deep: true }
)

// 移动端判定：窗口宽度 < 768 视为移动端（抽屉模式）
function updateViewport() {
  const wasMobile = isMobile.value
  isMobile.value = window.innerWidth < 768
  if (!wasMobile && isMobile.value) drawerOpen.value = false // 进入移动端时默认收起抽屉
  if (wasMobile && !isMobile.value) drawerOpen.value = false
}
onMounted(() => {
  updateViewport()
  window.addEventListener('resize', updateViewport)
  // 面板模式默认打开「主页」：进入时若尚无已打开窗口（如直刷进入），自动打开主页
  if (!props.windows.length) emit('open', 'panelhome')
})
onUnmounted(() => window.removeEventListener('resize', updateViewport))

// 汉堡按钮：宽屏切换折叠；移动端切换抽屉
function toggleSidebar() {
  if (isMobile.value) {
    drawerOpen.value = !drawerOpen.value
  } else {
    collapsed.value = !collapsed.value
  }
}

// 侧边栏可见性：移动端由抽屉控制，宽屏由折叠控制（折叠后仍显示窄图标条）
const sidebarVisible = computed(() => (isMobile.value ? drawerOpen.value : true))

// 菜单项解析：优先使用可见快捷方式（含图标/门控），否则回退内部门栏入口
function menuItem(key) {
  return props.menuShortcuts.find((s) => s.key === key) || EXTRA_DEFS[key]
}

// 显示名：titleKey 走 i18n，缺省回退 label/key
function itemName(it) {
  if (!it) return ''
  return it.titleKey ? t(it.titleKey) : (it.label || it.key)
}

// ---- 应用收藏 / 隐藏：右键操作（偏好存 desktopPrefs，可按账号隔离） ----
const favMenu = reactive({ show: false, x: 0, y: 0, key: '', name: '', favorited: false, hideable: false })

// 收藏列表：按收藏顺序解析成菜单项，过滤已下架 / 已隐藏 / 当前用户无权的应用
const favoriteItems = computed(() =>
  desktopPrefs.favoriteKeys
    .filter((key) => !desktopPrefs.hiddenKeys.includes(key))
    .map((key) => menuItem(key))
    .filter(Boolean)
    .filter((it) => !it.adminOnly || isAdmin())
)

// 打开右键菜单：限制在视口内，避免贴右边 / 底部被截断
function openFavMenu(e, key) {
  const it = menuItem(key)
  if (!it) return
  // 只有真正的应用快捷方式才能隐藏（设置 / 账号管理等面板自身入口不参与隐藏）
  const hideable = props.menuShortcuts.some((s) => s.key === key)
  const menuW = 180
  const menuH = hideable ? 122 : 84
  favMenu.key = key
  favMenu.name = itemName(it)
  favMenu.favorited = isFavorite(key)
  favMenu.hideable = hideable
  favMenu.x = Math.min(e.clientX, window.innerWidth - menuW - 8)
  favMenu.y = Math.min(e.clientY, window.innerHeight - menuH - 8)
  favMenu.show = true
}

// 收藏 / 取消收藏（收藏即置顶：收藏分组渲染在菜单分组之前）
function toggleFavoriteFromMenu() {
  if (!favMenu.key) return
  toggleFavorite(favMenu.key)
  favMenu.show = false
}

// 隐藏应用：从侧边栏 / 桌面 / 全局搜索移除，可在「设置 → 应用收藏与隐藏」里恢复
function hideAppFromMenu() {
  if (!favMenu.key) return
  hideShortcut(favMenu.key)
  favMenu.show = false
}

// 组折叠状态：展开/收起由 expandedSet 控制（见上方持久化部分），此处仅提供切换动作
function toggleGroup(key) {
  if (expandedSet.has(key)) expandedSet.delete(key)
  else expandedSet.add(key)
}

// 分组渲染：过滤掉无可见项的组；搜索时按名称/标题过滤成员并自动展开
const groups = computed(() => {
  const q = search.value.trim().toLowerCase()
  return MENU_GROUPS
    .map((g) => {
      let items = g.items.map(menuItem).filter(Boolean).filter((it) => !it.adminOnly || isAdmin())
      if (q) items = items.filter((it) => itemName(it).toLowerCase().includes(q))
      return { ...g, items }
    })
    .filter((g) => g.items.length)
})

// 当前菜单高亮：激活窗口对应 key 的菜单项；无窗口时不高亮
const currentMenuKey = computed(() => (activeWindow.value ? activeWindow.value.key : ''))

// 菜单动作：统一冒泡给 App（App 侧 openWindow 内含 adminOnly/remoteCap 守卫），
// 移动端点选后自动收起抽屉；点用户菜单项时关闭下拉。
// 同时清空侧边栏搜索：打开应用后恢复完整菜单，避免过滤残留让用户误以为应用丢失。
function menuAction(key) {
  userMenuOpen.value = false
  search.value = ''
  if (isMobile.value) drawerOpen.value = false
  emit('open', key)
}

// 激活窗口变化（含从开始菜单 / 全局搜索 / 标签栏打开）时清空侧边栏搜索，
// 保证进入设置等应用后侧边栏始终展示完整菜单。
watch(() => props.activeId, () => { search.value = '' })

// 退出登录：冒泡给 App 执行 doLogout
function onLogout() {
  userMenuOpen.value = false
  emit('logout')
}

// 点击侧边栏/页面任意处关闭下拉菜单（用户菜单 / 主机切换）
function onDocClick(e) {
  if (userMenuOpen.value && !e.target.closest('.pnl-usermenu')) userMenuOpen.value = false
  if (hostMenuOpen.value && !e.target.closest('.pnl-hostswitch')) hostMenuOpen.value = false
  if (favMenu.show && !e.target.closest('.pnl-ctxmenu')) favMenu.show = false
}
onMounted(() => {
  document.addEventListener('mousedown', onDocClick)
  // 兜底：个别浏览器忽略 autocomplete=off / readonly，仍可能在挂载后自动填充。
  // 若搜索内容恰好等于当前登录用户名，视为浏览器误填并清空，恢复完整菜单。
  setTimeout(() => {
    const username = props.user?.username || ''
    if (username && search.value.trim() === username) search.value = ''
  }, 600)
})
onUnmounted(() => document.removeEventListener('mousedown', onDocClick))

// 搜索变化时自动展开全部组（保证命中项可见）；搜索时收起收藏分组与右键菜单
watch(searching, (v) => {
  favMenu.show = false
  if (v) MENU_GROUPS.forEach((g) => expandedSet.add(g.key))
})
</script>

<style scoped>
/* ---- 根布局：全屏 flex 纵向（顶栏 + 主体） ---- */
.pnl-root {
  position: relative;
  display: flex;
  flex-direction: column;
  height: 100vh;
  width: 100%;
  background: var(--g-bg-page);
  overflow: hidden;
}

/* ---- 顶栏 ---- */
.pnl-topbar {
  display: flex;
  align-items: center;
  gap: 8px;
  height: 48px;
  padding: 0 12px;
  background: var(--g-surface);
  border-bottom: 1px solid var(--g-border-soft);
  flex-shrink: 0;
  z-index: 20;
}
.pnl-iconbtn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  border: none;
  background: transparent;
  color: var(--g-text);
  border-radius: 8px;
  cursor: pointer;
}
.pnl-iconbtn:hover { background: var(--g-hover); }
.pnl-topbar-title {
  flex: 1;
  min-width: 0;
  font-size: 14px;
  font-weight: 600;
  color: var(--g-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.pnl-topbar-right { display: flex; align-items: center; gap: 10px; }
.pnl-hostswitch { position: relative; }
.pnl-host {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  max-width: 180px;
  padding: 3px 10px;
  font-size: 11px;
  color: var(--g-primary);
  background: var(--g-primary-soft);
  border: 1px solid var(--g-primary-ring);
  border-radius: 999px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: inherit;
  cursor: pointer;
}
.pnl-host:hover { background: var(--g-primary-ring); }
.pnl-host-chev { flex-shrink: 0; transition: transform 0.2s; }
.pnl-host-chev.open { transform: rotate(180deg); }
.pnl-host.remote { color: var(--g-text-selected); background: rgba(122, 60, 232, 0.08); border-color: rgba(122, 60, 232, 0.25); }
.pnl-host.remote:hover { background: rgba(122, 60, 232, 0.14); }
.pnl-host-menu { min-width: 200px; max-height: 300px; overflow-y: auto; }
.pnl-host-menu .pnl-drop-item { justify-content: flex-start; gap: 8px; }
.pnl-host-menu .pnl-drop-item.check > span.pnl-item-icon { color: var(--g-primary); }
.pnl-drop-check { width: 14px; font-size: 12px; color: var(--g-primary); flex-shrink: 0; }

/* ---- 用户下拉菜单 ---- */
.pnl-usermenu { position: relative; }
.pnl-dropdown {
  position: absolute;
  right: 0;
  top: 40px;
  min-width: 180px;
  background: var(--g-surface);
  border: 1px solid var(--g-border-soft);
  border-radius: 10px;
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.12);
  padding: 6px;
  z-index: 100;
}
.pnl-drop-head {
  padding: 8px 10px;
  border-bottom: 1px solid var(--g-border-soft);
  margin-bottom: 4px;
}
.pnl-drop-user { font-size: 13px; font-weight: 600; color: var(--g-text); }
.pnl-drop-role { font-size: 11px; color: var(--g-text-muted); }
/* 用户菜单分组分隔线：用于「关于外链」与「退出登录」之间 */
.pnl-drop-sep { height: 1px; margin: 4px 6px; background: var(--g-hover); }
.pnl-drop-item {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 8px 10px;
  border: none;
  background: transparent;
  font-size: 12px;
  color: var(--g-text);
  border-radius: 7px;
  cursor: pointer;
  text-align: left;
}
.pnl-drop-item:hover { background: var(--g-nav-hover-bg); color: var(--g-nav-hover-fg); }
.pnl-drop-item.danger:hover { background: rgba(229, 72, 77, 0.08); color: var(--g-text-danger); }
.pnl-drop-enter-active, .pnl-drop-leave-active { transition: opacity 0.15s, transform 0.15s; }
.pnl-drop-enter-from, .pnl-drop-leave-to { opacity: 0; transform: translateY(-4px); }

/* ---- 主体：侧边栏 + 内容 ---- */
.pnl-body {
  display: flex;
  flex: 1;
  min-height: 0;
  position: relative;
}

/* ---- 侧边栏 ---- */
.pnl-sidebar {
  display: flex;
  flex-direction: column;
  width: 240px;
  background: var(--g-sidebar);
  border-right: 1px solid var(--g-border-soft);
  flex-shrink: 0;
  transition: width 0.2s ease, transform 0.25s ease;
  overflow-x: hidden;
  position: relative;
  z-index: 30;
}
.pnl-sidebar.pnl-hide-text { width: 64px; }

/* 搜索框 */
.pnl-search {
  position: relative;
  margin: 12px 12px 8px;
  flex-shrink: 0;
}
.pnl-search input {
  width: 100%;
  padding: 7px 26px 7px 30px;
  font-size: 12px;
  font-family: inherit;
  color: var(--g-text);
  border: 1px solid var(--g-border);
  border-radius: 8px;
  outline: none;
  background: var(--g-bg-page);
  box-sizing: border-box;
}
.pnl-search input:focus { border-color: var(--g-primary); box-shadow: 0 0 0 3px var(--g-primary-ring); }
/* 隐藏 type=search 的原生清除按钮：统一使用右侧自定义 X 按钮 */
.pnl-search input::-webkit-search-cancel-button,
.pnl-search input::-webkit-search-decoration { -webkit-appearance: none; appearance: none; }
.pnl-search-icon {
  position: absolute;
  left: 9px;
  top: 50%;
  transform: translateY(-50%);
  color: var(--g-text-muted);
  pointer-events: none;
}
.pnl-search-clear {
  position: absolute;
  right: 6px;
  top: 50%;
  transform: translateY(-50%);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  border: none;
  background: var(--g-hover);
  color: var(--g-text-muted);
  border-radius: 50%;
  cursor: pointer;
}
.pnl-search-clear:hover { background: var(--g-active); }

/* 菜单 */
.pnl-menu {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 0 8px 12px;
  /* 侧栏滚动条：细窄 + 低对比，颜色贴合侧栏底色（暗色下不再沿用全局偏亮的滚动条） */
  scrollbar-width: thin;
  scrollbar-color: rgba(0, 0, 0, 0.16) transparent;
}
.pnl-menu::-webkit-scrollbar {
  width: 6px;
}
.pnl-menu::-webkit-scrollbar-thumb {
  background: rgba(0, 0, 0, 0.16);
  border-radius: 3px;
}
.pnl-menu::-webkit-scrollbar-thumb:hover {
  background: rgba(0, 0, 0, 0.28);
}
html[data-theme="dark"] .pnl-menu {
  scrollbar-color: rgba(255, 255, 255, 0.14) transparent;
}
html[data-theme="dark"] .pnl-menu::-webkit-scrollbar-thumb {
  background: rgba(255, 255, 255, 0.14);
}
html[data-theme="dark"] .pnl-menu::-webkit-scrollbar-thumb:hover {
  background: rgba(255, 255, 255, 0.24);
}
.pnl-group { margin-bottom: 2px; }
.pnl-group-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  width: 100%;
  padding: 7px 10px;
  border: none;
  background: transparent;
  font-size: 11px;
  font-weight: 600;
  color: var(--g-text-muted);
  border-radius: 7px;
  cursor: pointer;
  text-align: left;
}
.pnl-group-head:hover { background: var(--g-hover); color: var(--g-text); }
.pnl-group-title { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pnl-chev { transition: transform 0.2s; flex-shrink: 0; }
.pnl-chev.open { transform: rotate(180deg); }
.pnl-group-items { padding: 2px 0; }
.pnl-item {
  position: relative;
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  padding: 8px 10px;
  border: none;
  background: transparent;
  font-size: 13px;
  color: var(--g-text-secondary);
  border-radius: 8px;
  cursor: pointer;
  text-align: left;
  white-space: nowrap;
}
.pnl-item:hover { background: var(--g-nav-hover-bg); color: var(--g-nav-hover-fg); }
.pnl-item.active {
  background: var(--g-nav-active-bg);
  color: var(--g-nav-active-fg);
  font-weight: 500;
}
/* 激活项左侧高亮条：对齐 1Panel 的菜单选中样式（浅色主题下透明） */
.pnl-item.active::before {
  content: '';
  position: absolute;
  left: -8px;
  top: 50%;
  width: 3px;
  height: 16px;
  border-radius: 0 2px 2px 0;
  background: var(--g-nav-active-bar);
  transform: translateY(-50%);
}
.pnl-item-icon { position: relative; display: inline-flex; flex-shrink: 0; }
/* Star 锁定角标：未点亮 Star 时，高级业务模块图标右下角的小锁 */
.pnl-item-lock {
  position: absolute;
  right: -3px;
  bottom: -3px;
  padding: 1px;
  color: #fff;
  background: var(--g-active);
  border-radius: 50%;
  pointer-events: none;
}
.pnl-item-label { overflow: hidden; text-overflow: ellipsis; }
/* 收藏分组：与普通分组同色同间距（左缩进对齐 .pnl-menu 的 8px 内边距） */
.pnl-fav-group { margin-bottom: 6px; padding: 0 8px; }
.pnl-fav-head { cursor: default; }
.pnl-fav-head:hover { background: transparent; }

/* 应用右键菜单：浮层固定定位，层级高于侧边栏 */
.pnl-ctxmenu {
  position: fixed;
  z-index: 12000;
  min-width: 170px;
  padding: 5px;
  background: var(--g-menu-bg);
  border: 1px solid var(--g-border);
  border-radius: 10px;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.28);
}
.pnl-ctxmenu-title {
  padding: 6px 10px 8px;
  font-size: 11px;
  font-weight: 600;
  color: var(--g-text-muted);
  border-bottom: 1px solid var(--g-border-soft);
  margin-bottom: 4px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* 主页固定入口：与分组菜单之间留出分隔 */
.pnl-home-entry {
  margin: 2px 8px 8px;
  width: calc(100% - 16px);
  border-bottom: 1px solid var(--g-border-soft);
  border-radius: 8px;
}

/* 移动端抽屉 */
.pnl-sidebar.pnl-drawer {
  position: absolute;
  left: 0;
  top: 0;
  bottom: 0;
  height: 100%;
  box-shadow: 8px 0 24px rgba(0, 0, 0, 0.12);
  z-index: 40;
}
.pnl-mask {
  position: absolute;
  inset: 0;
  background: var(--g-overlay);
  z-index: 35;
}
.pnl-slide-enter-active, .pnl-slide-leave-active { transition: transform 0.25s ease; }
.pnl-slide-enter-from, .pnl-slide-leave-to { transform: translateX(-100%); }
.pnl-fade-enter-active, .pnl-fade-leave-active { transition: opacity 0.2s; }
.pnl-fade-enter-from, .pnl-fade-leave-to { opacity: 0; }

/* ---- 主内容 ---- */
.pnl-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  background: var(--g-bg-page);
}

/* 标签栏 */
.pnl-tabs {
  display: flex;
  align-items: stretch;
  gap: 2px;
  padding: 6px 10px 0;
  background: var(--g-bg-page);
  border-bottom: 1px solid var(--g-border-soft);
  overflow-x: auto;
  overflow-y: hidden;
  flex-shrink: 0;
  scrollbar-width: thin;
}
.pnl-tab {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  max-width: 180px;
  padding: 7px 6px 7px 12px;
  background: transparent;
  color: var(--g-text-muted);
  border-radius: 9px 9px 0 0;
  border: 1px solid transparent;
  cursor: pointer;
  font-size: 12px;
  white-space: nowrap;
  flex-shrink: 0;
}
.pnl-tab:hover { background: var(--g-hover); }
.pnl-tab.active {
  background: var(--g-surface);
  color: var(--g-primary);
  border-color: var(--g-border-soft);
  border-bottom-color: transparent;
  font-weight: 500;
}
.pnl-tab-icon { display: inline-flex; flex-shrink: 0; }
.pnl-tab-title { overflow: hidden; text-overflow: ellipsis; }
.pnl-tab-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  border: none;
  background: transparent;
  color: inherit;
  border-radius: 50%;
  cursor: pointer;
  flex-shrink: 0;
}
.pnl-tab-close:hover { background: var(--g-active); color: var(--g-text-danger); }
.pnl-tab-lock { display: inline-flex; align-items: center; justify-content: center; width: 18px; color: var(--g-text-faint); flex-shrink: 0; }

/* 内容区 */
.pnl-content {
  flex: 1;
  min-height: 0;
  overflow: hidden;
  position: relative;
}
.pnl-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  height: 100%;
  background: var(--g-bg-page);
}
.pnl-empty-icon { color: var(--g-text-faint); }
.pnl-empty-text { font-size: 14px; font-weight: 600; color: var(--g-text-muted); }
.pnl-empty-sub { font-size: 12px; color: var(--g-text-faint); }

/* ---- 页脚：社区版版权 + 版本号（位于主内容列底部，左侧紧贴菜单栏右侧） ---- */
.pnl-footer {
  display: flex;
  align-items: center;
  justify-content: flex-start;
  gap: 5px;
  height: 26px;
  padding: 0 14px;
  background: var(--g-surface);
  border-top: 1px solid var(--g-border-soft);
  font-size: 11px;
  color: var(--g-text-faint);
  white-space: nowrap;
  overflow: hidden;
  flex-shrink: 0;
  z-index: 20;
}
.pnl-footer-built { display: inline-flex; align-items: center; gap: 4px; }
.pnl-footer-link {
  color: var(--g-primary);
  text-decoration: none;
}
.pnl-footer-link:hover { text-decoration: underline; }
.pnl-footer-version {
  padding: 0 2px;
  border: none;
  background: transparent;
  font: inherit;
  color: var(--g-primary);
  cursor: pointer;
}
.pnl-footer-version:hover { text-decoration: underline; }

/* ---- 窄屏（移动端）---- */
@media (max-width: 767px) {
  .pnl-sidebar { width: 220px; }
  .pnl-host { display: none; }
  /* 页脚空间有限：省略「依据 Graw 构建」，保留版权与版本号，避免文字被裁切 */
  .pnl-footer-built { display: none; }
}
</style>
