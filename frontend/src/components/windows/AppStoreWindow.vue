<!--
  AppStoreWindow.vue — 应用商店主窗口
  ==========================================================
  业务作用：
    应用商店的浏览与入口页：加载远程/本地应用索引（index），展示应用卡片网格，
    支持按分类筛选与关键词搜索；卡片上可打开应用官网/源码、查看 README、发起
    安装。同时承载索引地址配置弹窗与首次进入的免责声明弹窗。
  后端模块：
    /api/appstore 的 index（拉取应用列表）、config / saveConfig（索引地址
    读写）。安装与 README 分别由 AppStoreInstallWindow / AppStoreReadmeWindow
    继续消费。
  关键状态：
    - apps           索引中的应用列表
    - indexState     索引来源（远程/本地）、更新时间、错误信息
    - filteredApps   按分类 + 搜索过滤后的展示列表
    - showDisclaimer 首次进入的免责声明弹窗（已同意写入 localStorage 不再弹出）
  打开方式：
    由桌面/任务栏打开应用商店入口，无 props 传入。
-->
<template>
  <div class="store-window" @click="closePopovers">
    <!-- 顶部工具栏 -->
    <div class="toolbar">
      <div class="title-wrap">
        <span class="title"><Store :size="16" /> {{ $t('appstore.title') }}</span>
        <span class="mode-tabs">
          <button class="mode-tab" :class="{ active: mode === 'store' }" @click="mode = 'store'">{{ $t('appstore.tabStore') }}</button>
          <button class="mode-tab" :class="{ active: mode === 'plugin' }" @click="mode = 'plugin'">{{ $t('appstore.tabPlugins') }}</button>
          <button class="mode-tab" :class="{ active: mode === 'installed' }" @click="mode = 'installed'">{{ $t('appstore.tabInstalled') }}</button>
        </span>
        <span class="badge" :class="indexState.source === 'remote' ? 'ok' : 'warn'">
          {{ indexState.source === 'remote' ? $t('appstore.remoteIndex') : $t('appstore.localIndex') }}
        </span>
        <span v-if="indexState.updated_at" class="updated">{{ $t('appstore.updatedAt', { time: fmtTime(indexState.updated_at) }) }}</span>
      </div>
      <!-- 分类筛选下拉 -->
      <select v-if="mode === 'store'" class="cat-select" v-model="selectedCategory" :title="$t('appstore.filterByCategory')">
        <option value="">{{ $t('appstore.allCategories') }}</option>
        <option v-for="cat in categories" :key="cat" :value="cat">{{ $t('appstore.categories.' + cat, cat) }}</option>
      </select>
      <!-- 搜索输入框 -->
      <input v-if="mode === 'store' || mode === 'plugin'" class="search-inp" type="text" v-model.trim="searchQuery"
             :placeholder="mode === 'plugin' ? $t('appstore.pluginSearchPlaceholder') : $t('appstore.searchPlaceholder')" />
      <button v-if="mode === 'store'" class="btn" :disabled="loading" @click="loadIndex(true)">
        {{ loading ? $t('common.loading') : $t('common.refresh') }}
      </button>
      <button v-if="mode === 'plugin'" class="btn" :disabled="pluginsLoading" @click="loadPlugins(true)">
        {{ pluginsLoading ? $t('common.loading') : $t('common.refresh') }}
      </button>
      <button class="btn" @click="emit('openAppStoreConfig', { indexUrl: configForm.index_url })"><Settings2 :size="14" /> {{ $t('appstore.indexConfig') }}</button>
    </div>

    <!-- ============ 商店索引视图 ============ -->
    <template v-if="mode === 'store'">
    <!-- 索引错误提示 -->
    <div v-if="indexState.error" class="error-banner">
      <AlertTriangle :size="14" /> {{ indexState.error }}
      <span class="hint">{{ $t('appstore.indexFallbackHint') }}</span>
    </div>

    <!-- 加载 / 空状态 -->
    <div v-if="loading && apps.length === 0" class="empty">
      <Loader2 :size="36" class="spin" />
      <div>{{ $t('appstore.loadingIndex') }}</div>
    </div>
    <div v-else-if="apps.length === 0" class="empty">
      <Store :size="40" style="color:var(--g-text-muted);" />
      <div>{{ $t('appstore.noApps') }}</div>
    </div>
    <!-- 筛选无结果 -->
    <div v-else-if="filteredApps.length === 0" class="empty">
      <Search :size="40" style="color:var(--g-text-muted);" />
      <div>{{ $t('appstore.noMatch') }}</div>
      <div class="hint">{{ $t('appstore.noMatchHint') }}</div>
    </div>

    <!-- 应用卡片网格（按分类 / 搜索过滤） -->
    <div v-else class="app-grid">
      <div v-for="app in filteredApps" :key="app.id" class="app-card">
        <div class="card-head">
          <img class="app-icon" :src="app.icon" alt="" loading="lazy"
               @error="e => e.target.style.visibility = 'hidden'" />
          <div class="card-titles">
            <div class="app-name">
              <span class="name-text">{{ appName(app) }}</span>
              <span v-for="t in (app.tags || [])" :key="t" class="app-tag" :class="tagClass(t)">{{ $t('appstore.tags.' + t, t) }}</span>
            </div>
            <div class="app-id mono">{{ app.id }}</div>
          </div>
          <div class="card-actions">
            <a v-if="safeUrl(app.homepage)" class="icon-link" :href="safeUrl(app.homepage)" target="_blank" rel="noopener" :title="$t('appstore.officialWebsite')"><Globe :size="14" /></a>
            <a v-if="safeUrl(app.source)" class="icon-link" :href="safeUrl(app.source)" target="_blank" rel="noopener" :title="$t('appstore.openSource')"><Github :size="14" /></a>
            <button v-if="app.source" class="readme-btn" :title="$t('appstore.viewReadme')" @click="emit('openReadme', app)"><BookOpen :size="14" /></button>
          </div>
        </div>

        <p class="app-desc">{{ appDesc(app) }}</p>

        <div class="card-foot">
          <div class="tags">
            <span class="tag" :title="$t('appstore.defaultVersion', { version: app.version })">{{ fmtVersion(app.version) }}</span>
            <span v-for="a in (app.arch || []).slice(0, 3)" :key="a" class="tag arch">{{ a }}</span>
            <span v-if="app.ports && app.ports.length" class="tag port">
              <Container :size="11" /> {{ app.ports.map(p => p.container).join(', ') }}
            </span>
          </div>
          <button class="btn primary install" @click="emit('openAppInstall', app)">{{ $t('appstore.install') }}</button>
        </div>
      </div>
    </div>
    </template>
    <!-- ============ 插件专区视图 ============ -->
    <template v-else-if="mode === 'plugin'">
      <div class="plugin-zone-hint">
        <Package :size="14" /> {{ $t('appstore.pluginsHint') }}
      </div>
      <!-- 社区插件源（GitHub 连接）：添加仓库地址即可把社区插件项目接入插件专区 -->
      <div class="community-bar">
        <div class="community-head">
          <Github :size="14" />
          <span class="community-title">{{ $t('appstore.communityTitle') }}</span>
          <span class="community-hint">{{ $t('appstore.communityHint') }}</span>
        </div>
        <div class="community-add">
          <input v-model.trim="sourceInput" class="community-input" type="text"
                 :placeholder="$t('appstore.communityPlaceholder')"
                 @keyup.enter="addSource" />
          <button class="btn primary" :disabled="sourceBusy" @click="addSource">
            {{ sourceBusy ? $t('common.loading') : $t('appstore.communityConnect') }}
          </button>
        </div>
        <div v-if="sources.length" class="source-list">
          <div v-for="s in sources" :key="s.repo" class="source-item">
            <a v-if="safeUrl(s.repo_url)" class="source-link" :href="safeUrl(s.repo_url)" target="_blank" rel="noopener">
              <Github :size="12" /> {{ s.repo }}
            </a>
            <span class="source-count">{{ $t('appstore.communityPluginCount', { count: s.count || 0 }) }}</span>
            <span v-if="s.error" class="source-err" :title="s.error">{{ s.error }}</span>
            <button class="btn danger mini" :disabled="sourceBusy" @click="removeSource(s)">
              {{ $t('appstore.communityDisconnect') }}
            </button>
          </div>
        </div>
      </div>
      <div v-if="pluginError" class="error-banner">
        <AlertTriangle :size="14" /> {{ pluginError }}
      </div>
      <div v-if="pluginsLoading && plugins.length === 0" class="empty">
        <Loader2 :size="36" class="spin" />
        <div>{{ $t('appstore.loadingIndex') }}</div>
      </div>
      <div v-else-if="filteredPlugins.length === 0" class="empty">
        <Package :size="40" style="color:var(--g-text-muted);" />
        <div>{{ plugins.length ? $t('appstore.noMatch') : $t('appstore.noPlugins') }}</div>
      </div>
      <div v-else class="app-grid">
        <div v-for="p in filteredPlugins" :key="p.id" class="app-card plugin-card">
          <div class="card-head">
            <img class="app-icon" :src="p.icon" alt="" loading="lazy"
                 @error="e => e.target.style.visibility = 'hidden'" />
            <div class="card-titles">
              <div class="app-name">
                <span class="name-text">{{ pluginName(p) }}</span>
                <span class="app-tag plugin-kind">{{ p.kind === 'panel' ? $t('appstore.pluginKindPanel') : $t('appstore.pluginKindApp') }}</span>
                <span v-if="p.community" class="app-tag plugin-community">{{ $t('appstore.pluginKindCommunity') }}</span>
              </div>
              <div class="app-id mono">{{ p.id }}<template v-if="p.module"> · {{ p.module }}</template></div>
            </div>
            <div class="card-actions">
              <a v-if="safeUrl(p.homepage)" class="icon-link" :href="safeUrl(p.homepage)" target="_blank" rel="noopener" :title="$t('appstore.officialWebsite')"><Globe :size="14" /></a>
              <a v-if="safeUrl(p.source || p.repo_url)" class="icon-link" :href="safeUrl(p.source || p.repo_url)" target="_blank" rel="noopener" :title="$t('appstore.openSource')"><Github :size="14" /></a>
            </div>
          </div>
          <p class="app-desc">{{ pluginDesc(p) }}</p>
          <div class="card-foot">
            <div class="tags">
              <span class="tag">{{ fmtVersion(p.version) }}</span>
              <span v-if="p.installed" class="tag" :class="p.enabled ? 'port' : 'arch'">
                {{ p.enabled ? $t('appstore.pluginEnabled') : $t('appstore.pluginStopped') }}
              </span>
            </div>
            <div class="plugin-actions">
              <button v-if="!p.installed" class="btn primary install" :disabled="pluginBusy === p.id" @click="installPlugin(p)">
                {{ pluginBusy === p.id ? $t('appstore.pluginInstalling') : $t('appstore.pluginInstall') }}
              </button>
              <template v-else>
                <button class="btn" :disabled="pluginBusy === p.id" @click="togglePlugin(p)">
                  {{ p.enabled ? $t('common.stop') : $t('common.start') }}
                </button>
                <button class="btn danger" :disabled="pluginBusy === p.id" @click="uninstallPlugin(p)">
                  {{ $t('appstore.pluginUninstall') }}
                </button>
              </template>
            </div>
          </div>
        </div>
      </div>
    </template>
    <!-- ============ 已安装应用视图 ============ -->
    <AppLifecyclePanel v-else />

    <!-- ============ 首次进入免责声明弹窗（保留内嵌确认） ============ -->
    <div v-if="showDisclaimer" class="disc-modal-overlay">
      <div class="disc-modal">
        <div class="disc-head">
          <ShieldAlert :size="20" />
          <span>{{ $t('appstore.disclaimerTitle') }}</span>
          <span class="disc-version">{{ $t('appstore.disclaimerVersion', { version: '1.1.0' }) }}</span>
        </div>
        <div class="disc-body" ref="discBodyEl" @scroll="onDiscScroll">
          <pre class="disc-text">{{ disclaimerText }}</pre>
        </div>
        <div class="disc-foot">
          <label class="disc-agree-label">
            <input type="checkbox" :disabled="!discScrolled" v-model="discAgreed" />
            <span>
              {{ $t('appstore.disclaimerAgree') }}
              <em v-if="!discScrolled" style="color:var(--g-text-danger);">{{ $t('appstore.disclaimerScrollHint') }}</em>
            </span>
          </label>
          <div class="disc-actions">
            <button class="btn" @click="emit('close')">{{ $t('appstore.close') }}</button>
            <button class="btn primary" :disabled="!discAgreed" @click="acceptDisclaimer">{{ $t('appstore.enter') }}</button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted, watch } from 'vue'   // 状态/表单/派生值/挂载钩子
import { useI18n } from 'vue-i18n'   // 翻译函数与当前语种
import { appStoreApi, pluginApi } from '../../api'   // 应用商店 API（索引/配置）+ 插件管理 API
import { localizedName, localizedDescription } from '../../appStoreL10n'   // 应用名/描述的多语言文案
import { formBus } from '../../store/formBus'   // 表单保存信号：索引配置窗口保存成功后强制刷新
import { loadPluginModules } from '../../store/plugins'   // 面板插件模块状态：安装/卸载后即时刷新功能入口
import { Store, Settings2, Globe, Github, Container, AlertTriangle, Loader2, BookOpen, Search, ShieldAlert, Package } from 'lucide-vue-next'   // 工具栏/卡片/弹窗图标
import AppLifecyclePanel from './AppLifecyclePanel.vue'   // 已安装应用生命周期页签

const { t, te, locale } = useI18n()
const emit = defineEmits(['openAppInstall', 'openReadme', 'openAppStoreConfig', 'close'])   // openAppInstall 打开安装表单；openReadme 打开 README；openAppStoreConfig 打开索引配置窗口；close 关窗

// 应用显示名称：优先索引内嵌翻译（i18n.<locale>.yml），
// 其次前端语言包内 appNames 覆盖，最后回退索引默认名称。
// 用 te() 先判断 key 是否存在：t(key, 默认值) 在缺 key 时仍会触发 intlify 警告。
function appName(app) {
  const key = 'appstore.appNames.' + app.id
  return localizedName(app, locale.value) || (te(key) ? t(key) : (app.name || ''))
}

// 应用显示描述：优先索引内嵌翻译，否则回退索引默认描述
function appDesc(app) {
  return localizedDescription(app, locale.value) || app.description || ''
}

// 外链协议白名单：homepage / source 来自索引数据（index_url 可指向任意
// 远程源，属不可信输入），Vue 3 的 :href 不会自动过滤 javascript: 协议，
// 恶意索引注入 javascript: 链接即可在点击时执行任意脚本窃取 token
function safeUrl(u) {
  return /^https?:\/\//i.test(u || '') ? u : ''
}

// 应用标签徽标样式映射：推荐=金色，官方=蓝色（其余标签不显示特殊样式）
function tagClass(t) {
  if (t === '推荐') return 'recommend'
  if (t === '官方') return 'blue'
  return ''
}

const apps = ref([])   // 索引中的应用列表
const mode = ref('store')   // store=商店索引，plugin=插件专区，installed=已安装应用
const loading = ref(false)   // 索引加载中（禁用刷新按钮）
const indexState = reactive({ source: '', updated_at: '', error: '' })   // 索引来源（远程/本地）、更新时间、错误信息

// ---- 插件专区（frp / vpn / netmap / ai-assistant / foxcode 等面板插件） ----
const plugins = ref([])             // 插件专区列表（含 installed/enabled 状态）
const pluginsLoading = ref(false)   // 插件目录加载中
const pluginBusy = ref('')          // 正在安装/启停/卸载的插件 id（防重复点击）
const pluginError = ref('')         // 插件操作错误提示
const pluginCatalogSource = ref('local')   // 插件目录来源：local=本地商店目录，其它=远程索引
// ---- 社区插件源（GitHub 连接） ----
const sources = ref([])             // 已连接的 GitHub 插件源列表（含解析状态与插件数）
const sourceInput = ref('')         // 待连接的 GitHub 仓库地址输入框
const sourceBusy = ref(false)       // 连接/断开操作进行中（防重复点击）

// 插件显示名/描述：复用应用商店的本地化读取，缺翻译回退默认中文
function pluginName(p) {
  const key = 'appstore.appNames.' + p.id
  return localizedName(p, locale.value) || (te(key) ? t(key) : (p.name || ''))
}
function pluginDesc(p) {
  return localizedDescription(p, locale.value) || p.description || ''
}

// 插件搜索过滤（按名称 / id / 描述）
const filteredPlugins = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  if (!q) return plugins.value
  return plugins.value.filter(p =>
    (pluginName(p) || '').toLowerCase().includes(q)
    || (p.id || '').toLowerCase().includes(q)
    || (pluginDesc(p) || '').toLowerCase().includes(q)
  )
})

async function loadPlugins(refresh = false) {
  pluginsLoading.value = true
  pluginError.value = ''
  try {
    const r = await pluginApi.catalog(refresh)
    plugins.value = Array.isArray(r.plugins) ? r.plugins : []
    pluginCatalogSource.value = r.source || 'local'
    // 社区插件源解析状态（失败不影响主目录展示）；catalog 刷新时已清过缓存，这里直接读结果
    try {
      const s = await pluginApi.sources(false)
      sources.value = Array.isArray(s.sources) ? s.sources : []
    } catch (e) {
      sources.value = []
    }
  } catch (e) {
    pluginError.value = e?.response?.data?.detail || e?.message || String(e)
  } finally {
    pluginsLoading.value = false
  }
}

// 连接一个 GitHub 插件源（仓库根目录含 plugin.yml 或 index.json）
async function addSource() {
  const raw = sourceInput.value.trim()
  if (!raw || sourceBusy.value) return
  sourceBusy.value = true
  pluginError.value = ''
  try {
    await pluginApi.addSource(raw)
    sourceInput.value = ''
    await loadPlugins()
  } catch (e) {
    pluginError.value = e?.response?.data?.detail || e?.message || String(e)
  } finally {
    sourceBusy.value = false
  }
}

// 断开一个 GitHub 插件源（已安装的插件不受影响，仅从目录移除来源）
async function removeSource(s) {
  if (sourceBusy.value) return
  if (!confirm(t('appstore.communityDisconnectConfirm', { repo: s.repo }))) return
  sourceBusy.value = true
  pluginError.value = ''
  try {
    await pluginApi.removeSource(s.repo)
    await loadPlugins()
  } catch (e) {
    pluginError.value = e?.response?.data?.detail || e?.message || String(e)
  } finally {
    sourceBusy.value = false
  }
}

async function installPlugin(p) {
  if (pluginBusy.value) return
  pluginBusy.value = p.id
  pluginError.value = ''
  try {
    // 社区插件始终走其 GitHub 清单 URL；官方插件在本地商店目录优先 source=local（离线可用），
    // 远程索引则用 manifest_url 拉取 plugin.yml
    const src = p.community && p.manifest_url
      ? p.manifest_url
      : (String(pluginCatalogSource.value).startsWith('local') ? 'local' : (p.manifest_url || 'local'))
    await pluginApi.install({ id: p.id, source: src, panel_url: window.location.origin })
    await loadPlugins()
    await loadPluginModules(true)
  } catch (e) {
    pluginError.value = e?.response?.data?.detail || e?.message || String(e)
  } finally {
    pluginBusy.value = ''
  }
}

async function togglePlugin(p) {
  if (pluginBusy.value) return
  pluginBusy.value = p.id
  pluginError.value = ''
  try {
    if (p.enabled) await pluginApi.stop(p.id)
    else await pluginApi.start(p.id)
    await loadPlugins()
    await loadPluginModules(true)
  } catch (e) {
    pluginError.value = e?.response?.data?.detail || e?.message || String(e)
  } finally {
    pluginBusy.value = ''
  }
}

async function uninstallPlugin(p) {
  if (pluginBusy.value) return
  if (!confirm(t('appstore.pluginUninstallConfirm', { name: pluginName(p) }))) return
  pluginBusy.value = p.id
  pluginError.value = ''
  try {
    await pluginApi.uninstall(p.id)
    await loadPlugins()
    await loadPluginModules(true)
  } catch (e) {
    pluginError.value = e?.response?.data?.detail || e?.message || String(e)
  } finally {
    pluginBusy.value = ''
  }
}

// 分类筛选 + 搜索
const selectedCategory = ref('')       // 空 = 全部分类
const searchQuery = ref('')            // 搜索关键词
// 分类展示顺序（与 data.yml category 字段保持一致）
const CATEGORY_ORDER = ['数据库/存储', '面板/网站', 'AI/开发', '网络/工具', '监控/运维', '开发/DevOps']

// 索引中存在应用的分类列表（按固定顺序，忽略空分类）
const categories = computed(() => {
  const seen = new Set(apps.value.map(a => a.category).filter(Boolean))
  return CATEGORY_ORDER.filter(c => seen.has(c))
})

// 按分类 + 搜索关键词过滤后的应用列表
const filteredApps = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return apps.value.filter(a => {
    // 分类过滤
    if (selectedCategory.value && a.category !== selectedCategory.value) return false
    // 搜索过滤：匹配本地化名称 / ID / 本地化描述
    if (!q) return true
    return (appName(a) || '').toLowerCase().includes(q)
        || (a.id || '').toLowerCase().includes(q)
        || (appDesc(a) || '').toLowerCase().includes(q)
  })
})

// 索引地址配置已拆分为独立窗口（AppStoreConfigWindow）：
// 保存成功后 bumpForm('appstore') 触发此处强制刷新索引
watch(() => formBus.appstore, async () => {
  await loadIndex(true)
  if (mode.value === 'plugin') await loadPlugins(true)
})
const configForm = reactive({ index_url: '' })

// ===================== 首次进入免责声明 =====================
const DISCLAIMER_KEY = 'graw_appstore_disclaimer_v1'   // 本地存储键（按文档版本）
const showDisclaimer = ref(false)                        // 免责弹窗是否显示
const discScrolled = ref(false)                          // 是否已滚动到底部
const discAgreed = ref(false)                            // 是否已勾选同意
const discBodyEl = ref(null)                             // 免责文本滚动容器

// 免责声明全文：迁入 i18n 语言包（zh-CN 为完整中文版，属「以中文为准」的
// 法律文本；其余语种未提供该 key 时由 vue-i18n 回退到中文，避免误译）。
const disclaimerText = computed(() => t('appstore.disclaimerText'))

// 滚动容器滚动事件：滚动到底部后启用"同意并继续使用"
function onDiscScroll() {
  const el = discBodyEl.value
  if (!el) return
  discScrolled.value = el.scrollHeight - el.scrollTop - el.clientHeight < 8
}

// 同意免责声明：写入本地存储，后续进入不再弹出
function acceptDisclaimer() {
  localStorage.setItem(DISCLAIMER_KEY, '1')
  showDisclaimer.value = false
}

// 时间展示：把 ISO 时间串去掉 T 与毫秒，变成 "YYYY-MM-DD HH:mm:ss"
function fmtTime(t) {
  if (!t) return ''
  return String(t).replace('T', ' ').replace(/\.\d+.*$/, '')
}

// 版本号显示：部分应用 tag 自带 v 前缀（如 AList v3.40.0），避免重复显示 "vv"
function fmtVersion(v) {
  if (!v) return ''
  return String(v).startsWith('v') ? String(v) : 'v' + String(v)
}

// --- 加载应用索引：refresh=true 时强制后端重新拉取 ---
async function loadIndex(refresh) {
  loading.value = true
  try {
    const r = await appStoreApi.index(refresh)
    apps.value = r.apps || []
    // 插件专区的列表由 /api/plugins/catalog 合并社区源后提供；配置变更时如果用户
    // 正停留在插件页签，不能用商店索引里的官方插件子集覆盖完整目录。
    if (mode.value !== 'plugin') {
      if (Array.isArray(r.plugins) && r.plugins.length) plugins.value = r.plugins
      pluginCatalogSource.value = r.source || 'local'
    }
    indexState.source = r.source || ''
    indexState.updated_at = r.updated_at || ''
    indexState.error = r.error || ''
  } catch (e) {
    // 拉取失败：保留错误信息给界面提示，并清空列表走空状态
    indexState.error = e.response?.data?.detail || e.message
    apps.value = []
  } finally {
    loading.value = false
  }
}

// 切到插件专区时刷新目录（合并本机安装状态，确保状态最新）
watch(mode, (m) => {
  if (m === 'plugin' && !pluginsLoading.value) loadPlugins()
})

function closePopovers() { /* 预留：点击空白收起下拉 */ }

// --- 保存索引地址并强制刷新（已移至独立配置窗口） ---

onMounted(async () => {
  try {
    const cfg = await appStoreApi.config()
    configForm.index_url = cfg.index_url || ''
  } catch (e) { /* 忽略 */ }
  await loadIndex(false)
  // 首次进入：检查是否已同意免责声明
  showDisclaimer.value = !localStorage.getItem(DISCLAIMER_KEY)
})
</script>

<style scoped>
.store-window { position: relative; display: flex; flex-direction: column; height: 100%; overflow: hidden; }

.toolbar { display: flex; align-items: center; gap: 8px; padding: 8px 12px; border-bottom: 1px solid var(--g-border); flex-wrap: wrap; }
.title-wrap { display: flex; align-items: center; gap: 8px; margin-right: auto; min-width: 0; }
.title { font-weight: 700; font-size: 13.5px; display: inline-flex; align-items: center; gap: 6px; }
.updated { color: var(--g-text-muted); font-size: 11.5px; }
.badge { font-size: 11px; padding: 1px 8px; border-radius: 999px; }
.badge.ok { background: #ecfdf5; color: var(--g-text-success); }
.badge.warn { background: #fee2e2; color: var(--g-text-danger); }

/* 商店 / 已安装 页签 */
.mode-tabs { display: inline-flex; border: 1px solid var(--g-border); border-radius: 8px; overflow: hidden; }
.mode-tab { border: none; background: transparent; color: var(--g-text-muted); font-size: 11.5px; padding: 3px 10px; cursor: pointer; }
.mode-tab.active { background: var(--g-surface-soft); color: var(--g-text); font-weight: 600; }

/* 分类下拉 */
.cat-select {
  font-size: 12px;
  padding: 4px 8px;
  border: 1px solid var(--g-border);
  border-radius: 8px;
  background: var(--g-surface);
  color: var(--g-text);
  cursor: pointer;
  max-width: 130px;
}
.cat-select:focus { outline: none; border-color: #6366f1; box-shadow: 0 0 0 3px rgba(99,102,241,.15); }

/* 搜索输入框 */
.search-inp {
  font-size: 12px;
  padding: 5px 10px;
  border: 1px solid var(--g-border);
  border-radius: 8px;
  background: var(--g-surface);
  color: var(--g-text);
  width: 180px;
  min-width: 120px;
}
.search-inp::placeholder { color: var(--g-text-muted); }
.search-inp:focus { outline: none; border-color: #6366f1; box-shadow: 0 0 0 3px rgba(99,102,241,.15); }

.error-banner { margin: 8px 12px 0; padding: 6px 10px; background: #fef2f2; color: var(--g-text-danger); border: 1px solid #fecaca; border-radius: 6px; font-size: 12px; display: flex; align-items: center; gap: 6px; }
.error-banner .hint { color: var(--g-text-muted); }

.empty { flex: 1; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 8px; color: var(--g-text-muted); font-size: 13px; }
.empty .hint { color: var(--g-text-muted); font-size: 11.5px; }
.spin { animation: spin 1s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }

/* 应用卡片网格 */
.app-grid { flex: 1; overflow-y: auto; padding: 12px; display: grid; grid-template-columns: repeat(auto-fill, minmax(250px, 1fr)); gap: 12px; align-content: start; }

.app-card { border: 1px solid var(--g-border); border-radius: 10px; background: var(--g-surface); padding: 12px; display: flex; flex-direction: column; gap: 8px; transition: box-shadow .15s, border-color .15s; }
.app-card:hover { border-color: #c7d2fe; box-shadow: 0 4px 14px rgba(0,0,0,.08); }

.card-head { display: flex; align-items: center; gap: 10px; }
.app-icon { width: 42px; height: 42px; border-radius: 8px; object-fit: cover; background: var(--g-surface-soft); }
.card-titles { min-width: 0; flex: 1; }
.app-name { font-weight: 700; font-size: 13.5px; display: flex; align-items: center; gap: 4px; min-width: 0; }
.app-name .name-text { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.app-tag { flex-shrink: 0; font-size: 10px; font-weight: 600; padding: 0 6px; border-radius: 999px; }
.app-tag.recommend { background: #e6f4ff; color: var(--g-text-selected); border: 1px solid rgba(10, 132, 255, 0.35); }
.app-tag.blue { background: #e6f4ff; color: var(--g-text-selected); border: 1px solid #91caff; }
.app-id { font-size: 11px; color: var(--g-text-muted); }
.card-actions { display: flex; align-items: center; gap: 2px; }
.icon-link { color: var(--g-text-muted); padding: 4px; border-radius: 6px; display: inline-flex; }
.icon-link:hover { background: var(--g-surface-soft); color: var(--g-text-selected); }
.readme-btn { display: inline-flex; align-items: center; color: var(--g-text-muted); background: transparent; border: none; padding: 4px; border-radius: 6px; cursor: pointer; }
.readme-btn:hover { background: var(--g-surface-soft); color: var(--g-text-selected); }

.app-desc { font-size: 12px; color: var(--g-text); line-height: 1.6; margin: 0; display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; min-height: 58px; }

.card-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-top: auto; }
.tags { display: flex; flex-wrap: wrap; gap: 4px; }
.tag { font-size: 10.5px; background: var(--g-surface-soft); color: var(--g-text); padding: 1px 6px; border-radius: 999px; display: inline-flex; align-items: center; gap: 3px; }
.tag.arch { background: #e6f4ff; color: var(--g-text-selected); }
.tag.port { background: #ecfdf5; color: var(--g-text-success); }
.btn.install { flex-shrink: 0; }

/* 插件专区 */
.plugin-zone-hint { margin: 8px 12px 0; padding: 6px 10px; border-radius: 6px; background: var(--g-surface-muted); color: var(--g-text-muted); font-size: 11.5px; display: flex; align-items: center; gap: 6px; }
.plugin-card .app-tag.plugin-kind { background: #e6f4ff; color: var(--g-text-selected); border: 1px solid #c7d2fe; }
.plugin-card .app-tag.plugin-community { background: var(--g-surface-muted); color: var(--g-text-muted); border: 1px solid var(--g-border); }
.plugin-actions { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }

/* 社区插件源（GitHub 连接） */
.community-bar { margin: 8px 12px 0; padding: 8px 10px; border: 1px solid var(--g-border); border-radius: 8px; background: var(--g-surface); display: flex; flex-direction: column; gap: 8px; }
.community-head { display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--g-text); }
.community-title { font-weight: 600; }
.community-hint { color: var(--g-text-muted); font-size: 11.5px; }
.community-add { display: flex; align-items: center; gap: 8px; }
.community-input { flex: 1; min-width: 0; font-size: 12px; padding: 5px 10px; border: 1px solid var(--g-border); border-radius: 8px; background: var(--g-surface); color: var(--g-text); }
.community-input:focus { outline: none; border-color: #6366f1; box-shadow: 0 0 0 3px rgba(99,102,241,.15); }
.source-list { display: flex; flex-direction: column; gap: 6px; }
.source-item { display: flex; align-items: center; gap: 8px; font-size: 11.5px; padding: 4px 6px; border-radius: 6px; background: var(--g-surface-muted); }
.source-link { display: inline-flex; align-items: center; gap: 4px; color: var(--g-text-selected); text-decoration: none; font-family: Consolas, monospace; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.source-count { color: var(--g-text-muted); flex-shrink: 0; }
.source-err { color: var(--g-text-danger); flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.source-item .btn.mini { padding: 2px 8px; font-size: 11px; flex-shrink: 0; }
.source-item .source-link { flex: 1; min-width: 0; }

/* 免责声明弹窗 */
.disc-modal-overlay {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(15, 23, 42, 0.55);
  z-index: 60;
  padding: 24px;
}
.disc-modal {
  width: 100%;
  max-width: 620px;
  max-height: 92%;
  background: var(--g-surface);
  border-radius: 12px;
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.3);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.disc-head {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 12px 16px;
  font-weight: 700;
  font-size: 14px;
  color: var(--g-text);
  border-bottom: 1px solid var(--g-border);
  background: var(--g-surface-muted);
  flex-shrink: 0;
}
.disc-version {
  margin-left: auto;
  font-size: 11px;
  color: var(--g-text-muted);
  background: var(--g-surface-soft);
  padding: 1px 8px;
  border-radius: 999px;
}
.disc-body {
  flex: 1;
  overflow-y: auto;
  padding: 14px 18px;
  min-height: 0;
}
.disc-text {
  font-family: inherit;
  font-size: 12.5px;
  line-height: 1.75;
  color: var(--g-text);
  white-space: pre-wrap;
  word-break: break-word;
}
.disc-foot {
  padding: 12px 16px;
  border-top: 1px solid var(--g-border);
  background: var(--g-surface-muted);
  display: flex;
  flex-direction: column;
  gap: 10px;
  flex-shrink: 0;
}
.disc-agree-label {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  font-size: 12.5px;
  color: var(--g-text);
  cursor: pointer;
  line-height: 1.6;
}
.disc-agree-label input { margin-top: 2px; }
.disc-actions { display: flex; justify-content: flex-end; gap: 8px; }
</style>
