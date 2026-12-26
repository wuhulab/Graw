<!--
  AppStoreReadmeWindow.vue — 应用商店 README 阅读窗口
  ==========================================================
  业务作用：
    展示某个应用的 README（GitHub 风格 Markdown 渲染）：加载 README 原文后，
    用 markdown-it + DOMPurify 渲染成安全 HTML；把相对图片/链接补全为 GitHub
    绝对地址，并对外链做协议白名单校验（防止 javascript: 注入）。
  后端模块：
    /api/appstore 的 readme 接口（appStoreApi.readme），返回 readme 原文、
    仓库信息与源码地址。
  关键状态：
    - loading   首次加载中
    - errorMsg  拉取失败原因
    - raw       README 原文（Markdown）
    - repoCtx   GitHub 仓库上下文，用于相对链接/图片拼接
    - safeSource 经过协议白名单校验的源码外链（Vue 不会自动过滤危险协议）
  打开方式：
    由 AppStoreWindow 应用卡片上的「查看 README」打开，props 传入 app 对象。
-->
<template>
  <div class="readme-window">
    <!-- 顶部工具栏 -->
    <div class="toolbar">
      <span class="title"><BookOpen :size="15" /> {{ $t('appreadme.title', { name }) }}</span>
      <span class="repo mono">{{ repo || '' }}</span>
      <a v-if="safeSource" class="btn" :href="safeSource" target="_blank" rel="noopener" style="text-decoration:none;">{{ $t('appreadme.github') }}</a>
      <button class="btn" style="margin-left:auto;" @click="emit('close')">{{ $t('appreadme.close') }}</button>
    </div>

    <!-- 加载 / 错误 / 内容 -->
    <div class="body">
      <div v-if="loading" class="center"><Loader2 :size="28" class="spin" /> {{ $t('appreadme.loading') }}</div>
      <div v-else-if="errorMsg" class="center err">
        <AlertTriangle :size="28" />
        <div>{{ errorMsg }}</div>
      </div>
      <div v-else class="md-body" v-html="html"></div>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, onMounted } from 'vue'   // 状态/派生值/挂载后加载 README
import { useI18n } from 'vue-i18n'   // 翻译函数与当前语种
import MarkdownIt from 'markdown-it'   // Markdown 渲染引擎
import taskLists from 'markdown-it-task-lists'   // 渲染 GitHub 任务列表（- [ ] / - [x]）
import DOMPurify from 'dompurify'   // 渲染结果白名单清理，移除 script/on* 等危险内容
import { appStoreApi } from '../../api'   // 应用商店 API（拉取 README）
import { localizedName } from '../../appStoreL10n'   // 应用名的多语言文案
import { BookOpen, AlertTriangle, Loader2 } from 'lucide-vue-next'   // 工具栏/加载/错误图标

const { t, locale } = useI18n()

const props = defineProps({ app: Object })   // 要展示 README 的应用信息
const emit = defineEmits(['close'])   // 对外仅暴露 close：通知桌面关闭本窗口

const name = ref('')   // 标题展示的应用名称
const repo = ref('')   // 仓库标识 owner/name，用于相对链接拼接
const source = ref('')   // 源码外链地址（需白名单校验）
const raw = ref('')   // README 原文（Markdown 源文本）
const loading = ref(true)   // 首次加载中
const errorMsg = ref('')   // 拉取失败原因

// ---------- 完整 Markdown 渲染（GitHub 兼容） ----------
// markdown-it 默认 preset 已支持：标题 / 表格 / 删除线(~~) / 自动链接 /
// 引用 / 代码块 / 有序无序列表 / 嵌套列表 / 图片。
// markdown-it-task-lists 补充 GitHub 任务列表（- [ ] / - [x]）。
// html: true 允许 GitHub README 中常见的原始 HTML 排版（<div align>、<a>、<img>），
// 渲染结果统一经过 DOMPurify 白名单清理，移除 script / on* / javascript: 等危险内容。
const md = new MarkdownIt({
  html: true,      // 允许内联 HTML（如 GitHub README 中的 <div align=center> / <a> / <img src=>）
  linkify: true,   // 裸 URL 自动转链接
  breaks: false,   // 保留 GitHub 换行语义（段落内换行不强制 <br>）
}).use(taskLists, { enabled: false, label: true })

// GitHub 仓库上下文：用于把 README 中的相对链接/图片转成可访问的绝对地址
const repoCtx = { owner: '', name: '', rawBase: '', blobBase: '' }

// 自定义图片渲染：相对路径 → https://github.com/<owner>/<repo>/raw/HEAD/<path>
const _defaultImage = md.renderer.rules.image || function (tokens, idx, options, env, self) {
  return self.renderToken(tokens, idx, options)
}
md.renderer.rules.image = function (tokens, idx, options, env, self) {
  const token = tokens[idx]
  const src = token.attrGet('src') || ''
  if (src && !/^(https?:|data:|mailto:)/i.test(src) && repoCtx.rawBase) {
    token.attrSet('src', repoCtx.rawBase + src.replace(/^\.\//, ''))
  }
  return _defaultImage(tokens, idx, options, env, self)
}

// 自定义链接渲染：相对链接 → https://github.com/<owner>/<repo>/blob/HEAD/<path>
const _defaultLinkOpen = md.renderer.rules.link_open || function (tokens, idx, options, env, self) {
  return self.renderToken(tokens, idx, options)
}
md.renderer.rules.link_open = function (tokens, idx, options, env, self) {
  const token = tokens[idx]
  const href = token.attrGet('href') || ''
  // 跳过绝对地址、锚点、邮件协议（javascript: 等危险协议已被 markdown-it 过滤）
  if (href && !/^(https?:|mailto:|#)/i.test(href) && repoCtx.blobBase) {
    token.attrSet('href', repoCtx.blobBase + href.replace(/^\.\//, ''))
  }
  token.attrSet('target', '_blank')
  token.attrSet('rel', 'noopener')
  return _defaultLinkOpen(tokens, idx, options, env, self)
}

// 外链协议白名单：source 来自后端 readme 接口 / 远程索引（不可信），
// Vue 3 的 :href 绑定不会自动过滤 javascript: 等危险协议，必须显式校验
const safeSource = computed(() => (/^https?:\/\//i.test(source.value || '') ? source.value : ''))

// --- 渲染 README：每次刷新仓库上下文后经 DOMPurify 净化输出 ---
const html = computed(() => {
  if (!raw.value) return `<p class="md-empty">${t('appreadme.noContent')}</p>`
  // 每次渲染前刷新仓库上下文，保证相对链接正确拼接。
  // markdown-it 的 renderer 回调在 md.render() 期间同步读取模块级 repoCtx，
  // 因此必须在这里就地写入（同步生效），属于刻意的副作用，豁免该规则。
  const [owner, name] = (repo.value || '/').split('/')
  /* eslint-disable vue/no-side-effects-in-computed-properties */
  repoCtx.owner = owner || ''
  repoCtx.name = name || ''
  repoCtx.rawBase = repoCtx.owner && repoCtx.name ? `https://github.com/${repoCtx.owner}/${repoCtx.name}/raw/HEAD/` : ''
  repoCtx.blobBase = repoCtx.owner && repoCtx.name ? `https://github.com/${repoCtx.owner}/${repoCtx.name}/blob/HEAD/` : ''
  /* eslint-enable vue/no-side-effects-in-computed-properties */
  return DOMPurify.sanitize(md.render(raw.value), {
    ADD_ATTR: ['target', 'rel'],        // 允许链接的 target/rel 属性
    FORBID_ATTR: ['style'],             // 禁止 style 属性（见下方说明）
    FORBID_TAGS: ['style', 'template'], // 禁止 style/template 元素（见下方说明）
    // URI 安全：沿用 DOMPurify 官方默认白名单（http/https/mailto/tel 等 + 相对
    // 地址），拦截 javascript: / data: / vbscript: / file: 等危险 scheme。
    //
    // 安全修复（第十五轮审计，High）：此前自定义 ALLOWED_URI_REGEXP 的排除字符
    // 类漏掉了冒号——正则第三分支 [a-z+.-]+(?:[^a-z+.-]|$) 中 [^a-z+.-] 能匹配
    // ":"，导致 "javascript:" / "data:" / "vbscript:" 全部被判定为合法 URI，
    // 等于彻底关闭 DOMPurify 的 scheme 过滤。README 中的原始 HTML
    // <a href="javascript:..."> 经 markdown-it（html:true）透传后原样存活，
    // 管理员点击即在面板同源上下文执行脚本（存储型 XSS → 窃取 localStorage
    // 中的 JWT → 提权调用全部管理员接口 → 宿主 RCE）。
    // 移除自定义覆盖，直接使用 DOMPurify 默认 URI 正则（其排除字符类
    // [^a-z+.\-:] 保留冒号，可正确拦截上述 scheme；data:image/svg+xml 等
    // data: URI 同样被默认正则拦截）。
    //
    // 配套加固：DOMPurify 把 style 列为 URI 惰性属性（属性值不校验），其中的
    // url(javascript:...) / expression() / data:image/svg+xml 背景图等向量会被
    // 原样保留；<style> 元素内的 CSS 也可加载外部资源（数据外带面）。README
    // 阅读排版不依赖内联样式/CSS 块，FORBID 掉 style 属性与 style/template 元素
    // 以彻底封堵 CSS 注入面。
  })
})

// --- 挂载后拉取该应用的 README 与仓库信息 ---
onMounted(async () => {
  try {
    const r = await appStoreApi.readme(props.app.id)
    // 标题名称：优先索引内嵌翻译（i18n.<locale>.yml），否则回退接口/默认名称
    name.value = localizedName(props.app, locale.value) || r.name || props.app.name || ''
    repo.value = r.repo || ''
    source.value = r.source || props.app.source || ''
    raw.value = r.readme || ''
  } catch (e) {
    errorMsg.value = e.response?.data?.detail || e.message || t('appreadme.loadFailed')
  } finally {
    loading.value = false
  }
})
</script>

<style scoped>
.readme-window { display: flex; flex-direction: column; height: 100%; overflow: hidden; }

.toolbar { display: flex; align-items: center; gap: 8px; padding: 8px 12px; border-bottom: 1px solid var(--g-border); flex-shrink: 0; }
.title { font-weight: 700; font-size: 13.5px; display: inline-flex; align-items: center; gap: 6px; }
.repo { font-size: 11.5px; color: var(--g-text-muted); }
.mono { font-family: Consolas, monospace; }

.body { flex: 1; overflow-y: auto; padding: 14px 18px; }
.center { height: 100%; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 8px; color: var(--g-text-muted); font-size: 13px; }
.center.err { color: var(--g-text-danger); }
.spin { animation: spin 1s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }

/* ============ markdown 内容样式（GitHub 风格） ============ */
.md-body { font-size: 13px; color: var(--g-text); line-height: 1.7; word-break: break-word; }

.md-body h1, .md-body h2, .md-body h3, .md-body h4, .md-body h5, .md-body h6 {
  margin: 20px 0 10px;
  line-height: 1.4;
  font-weight: 600;
}
.md-body h1 { font-size: 20px; border-bottom: 1px solid var(--g-border); padding-bottom: 7px; }
.md-body h2 { font-size: 17px; border-bottom: 1px solid var(--g-border); padding-bottom: 5px; }
.md-body h3 { font-size: 15px; }
.md-body h4 { font-size: 13.5px; }
.md-body h5, .md-body h6 { font-size: 13px; }

.md-body p { margin: 8px 0; }

.md-body a { color: var(--g-text-selected); text-decoration: none; }
.md-body a:hover { text-decoration: underline; }

.md-body ul, .md-body ol { margin: 8px 0; padding-left: 26px; }
.md-body li { margin: 4px 0; }
.md-body li > ul, .md-body li > ol { margin: 4px 0; }

/* 任务列表 */
.md-body li.task-list-item { list-style: none; margin-left: -20px; }
.md-body input[type="checkbox"] { margin-right: 6px; vertical-align: -2px; }

/* 行内代码 / 代码块 */
.md-body code {
  background: rgba(175, 184, 193, 0.2);
  padding: 2px 5px;
  border-radius: 5px;
  font-family: Consolas, "SF Mono", monospace;
  font-size: 12px;
  color: var(--g-text-danger);
}
.md-body pre {
  background: var(--g-surface-soft);
  border: 1px solid var(--g-border);
  border-radius: 8px;
  padding: 12px 14px;
  overflow-x: auto;
  font-size: 12px;
  line-height: 1.55;
  margin: 10px 0;
}
.md-body pre code {
  background: transparent;
  color: var(--g-text);
  padding: 0;
  font-size: 12px;
}

/* 引用 */
.md-body blockquote {
  border-left: 4px solid var(--g-border);
  margin: 10px 0;
  padding: 2px 14px;
  color: var(--g-text-muted);
  background: var(--g-surface-soft);
}
.md-body blockquote > p { margin: 6px 0; }

/* 表格 */
.md-body table {
  border-collapse: collapse;
  margin: 12px 0;
  display: block;
  width: max-content;
  max-width: 100%;
  overflow-x: auto;
  font-size: 12.5px;
}
.md-body th, .md-body td {
  border: 1px solid var(--g-border);
  padding: 6px 12px;
  text-align: left;
}
.md-body th {
  background: var(--g-surface-soft);
  font-weight: 600;
}
.md-body tr:nth-child(2n) td { background: var(--g-surface-soft); }

/* 水平线 */
.md-body hr { border: none; border-top: 1px solid #d0d7de; margin: 16px 0; }

/* 图片 */
.md-body img { max-width: 100%; border-radius: 6px; margin: 6px 0; }

/* 删除线 */
.md-body del { color: var(--g-text-muted); }

/* GitHub README 常用原始 HTML 元素 */
.md-body kbd {
  display: inline-block;
  padding: 1px 6px;
  font: 11px Consolas, monospace;
  color: var(--g-text);
  vertical-align: middle;
  background-color: var(--g-surface-soft);
  border: 1px solid var(--g-border);
  border-bottom-color: var(--g-border-strong);
  border-radius: 5px;
  box-shadow: inset 0 -1px 0 var(--g-border-strong);
}
.md-body details { margin: 10px 0; }
.md-body summary { cursor: pointer; font-weight: 600; }
.md-body sup { font-size: 10px; }
.md-body mark { background: #fff8c5; color: var(--g-text); padding: 0 2px; }
</style>
