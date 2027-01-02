<!--
  InfoNotesCard.vue — 系统信息 / 备忘录 / 待办卡片（桌面版 + 面板模式主页）
  作用：卡片可在「系统信息」「备忘录」「待办」标签页间切换：
        - 桌面模式（fixed=''）：三个标签全部可选；
        - 面板模式主页：左卡片 fixed='info' 固定系统信息，右卡片 fixed='notes' 仅在「备忘录 / 待办」间切换。
        系统信息展示主机名 / 系统 / 架构 / CPU 核数 / 运行环境 / 启动时间 / 运行时长；
        备忘录为一块失焦自动保存的文本区；
        待办支持添加（加号弹出输入框）、划掉（完成）、备注、删除，列表整表保存到后端。
  数据：系统信息来自共享 systemState.info（store/systemMetrics，单条 WS 驱动）；
        备忘录经 notesApi 读写；待办经 todosApi 读写（/api/todos，data/todos.json）。
        节点不可达时由 MetricsFallback 覆盖提示。
  打开方式：桌面卡片 / 面板模式主页卡片。
-->
<template>
  <div class="win7-card" style="display:flex; flex-direction:column;">
    <div class="card-title">
      <span>{{ $t(titleKey) }}</span>
      <div v-if="tabs.length > 1" class="tabs">
        <button v-for="t in tabs" :key="t" :class="{ active: mode === t }" @click="mode = t">{{ $t(tabKeys[t]) }}</button>
      </div>
    </div>
    <div class="card-body">
      <div v-if="mode === 'info'" class="sysinfo">
        <div class="row"><span class="k">{{ $t('cards.info.hostname') }}</span><span class="v">{{ info.hostname }}</span></div>
        <div class="row"><span class="k">{{ $t('cards.info.system') }}</span><span class="v">{{ info.system }} {{ info.release }}</span></div>
        <div class="row"><span class="k">{{ $t('cards.info.arch') }}</span><span class="v">{{ info.machine }}</span></div>
        <div class="row"><span class="k">{{ $t('cards.info.cpuCount') }}</span><span class="v">{{ $t('cards.info.cpuCountValue', { physical: info.cpu_count_physical, logical: info.cpu_count }) }}</span></div>
        <div class="row"><span class="k">{{ $t('cards.info.runtime') }}</span><span class="v">{{ info.python_version }}</span></div>
        <div class="row"><span class="k">{{ $t('cards.info.bootTime') }}</span><span class="v">{{ formatTime(info.boot_time) }}</span></div>
        <div class="row"><span class="k">{{ $t('cards.info.uptime') }}</span><span class="v">{{ uptimeStr }}</span></div>
      </div>
      <textarea
        v-else-if="mode === 'notes'"
        v-model="noteContent"
        class="notes-area"
        :placeholder="$t('cards.notesPlaceholder')"
        @blur="saveNote"
      ></textarea>
      <div v-else class="todos">
        <div class="todo-bar">
          <button
            class="todo-plus"
            :class="{ active: todoInputOpen }"
            :title="$t('cards.todoAdd')"
            :aria-label="$t('cards.todoAdd')"
            @mousedown.prevent
            @click="toggleTodoInput"
          >
            <Plus :size="14" />
          </button>
        </div>
        <!-- 点击加号弹出的输入框：回车添加、Esc 或失焦关闭 -->
        <div v-if="todoInputOpen" class="todo-pop">
          <input
            :ref="(el) => { todoInputEl = el }"
            v-model="newTodoText"
            class="todo-input"
            :placeholder="$t('cards.todoPlaceholder')"
            maxlength="500"
            @keyup.enter="addTodo"
            @keyup.esc="closeTodoInput"
            @blur="onTodoInputBlur"
          />
        </div>
        <div class="todo-list">
          <div v-for="t in todos" :key="t.id" class="todo-item" :class="{ done: t.done }">
            <button
              class="todo-check"
              :class="{ done: t.done }"
              :title="$t('cards.todoToggle')"
              :aria-label="$t('cards.todoToggle')"
              @click="toggleTodo(t)"
            ></button>
            <div class="todo-main">
              <div class="todo-text" :class="{ done: t.done }" @click="toggleTodo(t)">{{ t.text }}</div>
              <div v-if="t.note && editingNoteId !== t.id" class="todo-note" @click="startEditNote(t)">{{ t.note }}</div>
              <input
                v-if="editingNoteId === t.id"
                :ref="(el) => { noteInputEl = el }"
                v-model="noteDraft"
                class="todo-note-input"
                :placeholder="$t('cards.todoRemarkPlaceholder')"
                maxlength="500"
                @keyup.enter="commitNote(t)"
                @keyup.esc="cancelEditNote"
                @blur="commitNote(t)"
              />
            </div>
            <div class="todo-ops">
              <button class="todo-op" :title="$t('cards.todoRemark')" @click="startEditNote(t)">{{ $t('cards.todoRemark') }}</button>
              <button class="todo-op danger" :title="$t('common.delete')" @click="removeTodo(t.id)">{{ $t('common.delete') }}</button>
            </div>
          </div>
          <div v-if="todosLoaded && !todos.length" class="todo-empty">{{ $t('cards.todoEmpty') }}</div>
        </div>
      </div>
    </div>
    <!-- 当前管理节点不可达/数据过期时的降级提示（仅系统信息页展示，备忘录与监控无关） -->
    <MetricsFallback v-if="mode === 'info'" />
  </div>
</template>

<script setup>
import { ref, onMounted, onBeforeUnmount, computed, watch, nextTick } from 'vue'   // Vue 响应式与生命周期
import { notesApi, todosApi } from '../../api'           // 备忘录 / 待办 API
import { systemState } from '../../store/systemMetrics' // 共享系统指标状态（单条 WS 驱动）
import MetricsFallback from './MetricsFallback.vue'     // 监控数据降级提示组件
import { Plus } from 'lucide-vue-next'                  // 待办添加加号图标

// fixed 约定：
//   ''      桌面模式：系统信息 / 备忘录 / 待办 三个标签都可切换；
//   'info'  面板模式左卡片：固定展示系统信息；
//   'notes' 面板模式右卡片：在「备忘录 / 待办」之间切换（像实时监控的流量/磁盘IO 一样）。
const props = defineProps({
  fixed: { type: String, default: '' },
})

// 标签 key → i18n 文案 key
const tabKeys = {
  info: 'cards.systemInfo',
  notes: 'cards.notes',
  todos: 'cards.todos',
}
// 当前允许的标签集合：由 fixed 决定
const tabs = computed(() => {
  if (props.fixed === 'info') return ['info']
  if (props.fixed === 'notes' || props.fixed === 'todos') return ['notes', 'todos']
  return ['info', 'notes', 'todos']
})
// 初始标签：fixed='notes' 从备忘录开始，fixed='todos' 从待办开始，其余从系统信息开始
function initialMode(fixed) {
  if (fixed === 'notes') return 'notes'
  if (fixed === 'todos') return 'todos'
  return 'info'
}
const mode = ref(initialMode(props.fixed))   // 当前标签页：info=系统信息 / notes=备忘录 / todos=待办
// 卡片标题：随当前标签页切换
const titleKey = computed(() => {
  if (mode.value === 'info') return 'cards.systemInfo'
  if (mode.value === 'notes') return 'cards.notes'
  return 'cards.todos'
})
// fixed 变化（如父组件重建）时同步初始页；之后用户仍可自行切换标签
watch(() => props.fixed, (v) => {
  if (v === 'info' || v === 'notes' || v === 'todos') mode.value = v
}, { immediate: true })
// 系统信息由共享「单条 WS」指标推送驱动（见 store/systemMetrics.js），
// 无需再单独 5s 轮询 /api/system/info。
const info = computed(() => systemState.info)
const noteContent = ref('')   // 备忘录文本（textarea 双向绑定）

// 拉取已有备忘录内容
async function loadNote() {
  try { noteContent.value = (await notesApi.get()).content || '' } catch (e) {}   // 读取失败静默，保留空白可继续输入
}
let saveTimeout = null   // 防抖句柄，避免每次失焦都重复打接口
let noteDirty = false    // 是否有尚未发出的备忘录修改（卸载时兜底 flush）
function sendNote() {
  notesApi.save(noteContent.value).catch(() => {})   // 保存失败静默，不打断用户
}
function flushNote() {
  if (!noteDirty) return
  noteDirty = false
  clearTimeout(saveTimeout)
  saveTimeout = null
  sendNote()
}
// 失焦防抖保存：300ms 内连续保存合并为一次
function saveNote() {
  noteDirty = true
  clearTimeout(saveTimeout)
  saveTimeout = setTimeout(() => {
    noteDirty = false
    saveTimeout = null
    sendNote()
  }, 300)
}

// ---- 待办事项：添加 / 划掉（完成）/ 备注 / 删除 ----
const todos = ref([])            // 待办列表（每项 { id, text, note, done }）
const todosLoaded = ref(false)   // 是否已从后端加载过（首次切到待办页才请求）
const newTodoText = ref('')      // 新建输入框内容
const todoInputOpen = ref(false) // 点击加号后弹出的新建输入框是否展开
const editingNoteId = ref(null)  // 正在编辑备注的待办 id（null=没有）
const noteDraft = ref('')        // 备注编辑草稿
let noteInputEl = null           // 当前备注输入框 DOM（用于自动聚焦）
let todoInputEl = null           // 新建待办输入框 DOM（用于自动聚焦）
let todoSaveTimer = null         // 整表保存防抖句柄
let todosDirty = false           // 是否有尚未发出的待办修改（卸载时兜底 flush）

// 规范化后端返回的待办条目，避免字段缺失/类型异常导致渲染报错
function normalizeTodo(raw) {
  return {
    id: String(raw?.id || ''),
    text: String(raw?.text || ''),
    note: String(raw?.note || ''),
    done: !!raw?.done
  }
}
// 拉取待办列表（失败静默，保留空列表，不影响其它标签页）
async function loadTodos() {
  try {
    const res = await todosApi.list()
    const list = Array.isArray(res?.items) ? res.items : []
    todos.value = list.map(normalizeTodo).filter((t) => t.text)
  } catch (e) {}
  todosLoaded.value = true
}
// 整表保存（200ms 防抖：连续划掉/输入备注合并成一次请求）
function sendTodos() {
  const items = todos.value.map((t) => ({ id: t.id, text: t.text, note: t.note || '', done: !!t.done }))
  todosApi.save(items).catch(() => {})   // 保存失败静默，不打断用户操作
}
function flushTodos() {
  if (!todosDirty) return
  todosDirty = false
  clearTimeout(todoSaveTimer)
  todoSaveTimer = null
  sendTodos()
}
function saveTodos() {
  todosDirty = true
  clearTimeout(todoSaveTimer)
  todoSaveTimer = setTimeout(() => {
    todosDirty = false
    todoSaveTimer = null
    sendTodos()
  }, 200)
}
// 前端生成稳定 id（服务端在缺失/重复时会兜底补发），仅用于列表 key 与操作定位
function newTodoId() {
  return 't' + Date.now().toString(36) + Math.random().toString(36).slice(2, 8)
}
// 打开 / 收起「添加待办」输入框（点击加号触发）
function toggleTodoInput() {
  if (todoInputOpen.value) {
    closeTodoInput()
    return
  }
  todoInputOpen.value = true
  nextTick(() => { todoInputEl?.focus() })
}
// 关闭输入框并清空草稿（Esc / 失焦 / 添加完成后）
function closeTodoInput() {
  todoInputOpen.value = false
  newTodoText.value = ''
}
// 输入框失焦：有内容则直接添加，空内容则收起
function onTodoInputBlur() {
  if (!todoInputOpen.value) return
  if (newTodoText.value.trim()) addTodo()
  else closeTodoInput()
}
// 添加：新待办放在列表最上方，空文本直接收起输入框
function addTodo() {
  const text = newTodoText.value.trim()
  if (!text) {
    closeTodoInput()
    return
  }
  todos.value.unshift({ id: newTodoId(), text, note: '', done: false })
  closeTodoInput()
  saveTodos()
}
// 划掉 / 取消划掉（完成状态切换）
function toggleTodo(t) {
  t.done = !t.done
  saveTodos()
}
// 删除待办
function removeTodo(id) {
  todos.value = todos.value.filter((t) => t.id !== id)
  if (editingNoteId.value === id) editingNoteId.value = null
  saveTodos()
}
// 开始编辑某条待办的备注：自动聚焦输入框
function startEditNote(t) {
  editingNoteId.value = t.id
  noteDraft.value = t.note || ''
  nextTick(() => { noteInputEl?.focus() })
}
// 提交备注（回车或失焦保存；Escape 走 cancelEditNote 取消）
function commitNote(t) {
  if (editingNoteId.value !== t.id) return
  t.note = noteDraft.value.trim()
  editingNoteId.value = null
  saveTodos()
}
// 取消备注编辑：不改动原备注
function cancelEditNote() {
  editingNoteId.value = null
}

// 切走待办标签时收起输入框；首次进入待办标签页时再拉取列表
watch(mode, (m) => {
  if (m !== 'todos') closeTodoInput()
  if (m === 'todos' && !todosLoaded.value) loadTodos()
})

// 系统信息里 ISO 时间的展示格式化；无值显示占位符
function formatTime(iso) {
  if (!iso) return '-'
  try { return new Date(iso).toLocaleString() } catch { return iso }   // 非法时间回退原始串
}

// 运行时长：把秒数拆成「天 / 时 / 分」
const uptimeStr = computed(() => {
  let s = info.value.uptime_seconds || 0
  const d = Math.floor(s / 86400); s %= 86400   // 86400 秒 = 1 天
  const h = Math.floor(s / 3600); s %= 3600     // 3600 秒 = 1 小时
  const m = Math.floor(s / 60)                  // 剩余秒数折算为分钟
  return `${d}天 ${h}时 ${m}分`
})

onMounted(() => {
  loadNote()   // 打开卡片即载入备忘录
  if (mode.value === 'todos') loadTodos()
})

onBeforeUnmount(() => {
  // 卸载前把防抖中的最后一次编辑立即发出，避免关闭卡片/切换布局时丢数据。
  flushNote()
  flushTodos()
  clearTimeout(saveTimeout)
  clearTimeout(todoSaveTimer)
})
</script>

<style scoped>
.card-body {
  flex: 1;
  min-height: 0;
  overflow: auto;
}
.todos {
  position: relative;   /* 供「添加待办」弹出输入框绝对定位锚定 */
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  padding-top: 2px;
}
/* 顶部右侧：添加待办加号按钮 */
.todo-bar {
  display: flex;
  justify-content: flex-end;
  margin-bottom: 6px;
  flex-shrink: 0;
}
.todo-plus {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 1px solid var(--g-border);
  border-radius: 7px;
  background: var(--g-surface);
  color: var(--g-text);
  cursor: pointer;
}
.todo-plus:hover { background: var(--g-hover); border-color: var(--g-border-strong); }
.todo-plus.active { border-color: var(--g-primary); color: var(--g-text-selected); }
/* 点击加号后弹出的输入框浮层 */
.todo-pop {
  position: absolute;
  top: 32px;
  left: 0;
  right: 0;
  z-index: 6;
  padding: 6px;
  background: var(--g-surface);
  border: 1px solid var(--g-border);
  border-radius: 10px;
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.18);
}
.todo-input {
  width: 100%;
  min-width: 0;
  height: 28px;
  padding: 0 9px;
  border: 1px solid var(--g-border);
  border-radius: 8px;
  background: var(--g-surface);
  color: var(--g-text);
  font-family: inherit;
  font-size: 12px;
  outline: none;
}
.todo-input:focus {
  border-color: var(--g-primary);
  box-shadow: 0 0 0 2px var(--g-primary-ring);
}
.todo-input::placeholder { color: var(--g-text-muted); }
.todo-list {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding-right: 2px;
}
.todo-item {
  display: flex;
  align-items: flex-start;
  gap: 7px;
  padding: 5px 4px 5px 2px;
  border-radius: 8px;
}
.todo-item:hover { background: var(--g-hover); }
.todo-check {
  flex-shrink: 0;
  width: 15px;
  height: 15px;
  margin-top: 2px;
  padding: 0;
  border: 1.5px solid var(--g-border-strong);
  border-radius: 50%;
  background: transparent;
  cursor: pointer;
  position: relative;
}
.todo-check:hover { border-color: var(--g-primary); }
.todo-check.done {
  border-color: var(--g-primary);
  background: var(--g-primary);
}
.todo-check.done::after {
  content: '';
  position: absolute;
  left: 4px;
  top: 1px;
  width: 4px;
  height: 8px;
  border-right: 1.5px solid #fff;
  border-bottom: 1.5px solid #fff;
  transform: rotate(40deg);
}
.todo-main {
  flex: 1;
  min-width: 0;
}
.todo-text {
  font-size: 12px;
  line-height: 1.45;
  color: var(--g-text);
  word-break: break-word;
  cursor: pointer;
}
.todo-text.done {
  color: var(--g-text-muted);
  text-decoration: line-through;
}
.todo-note {
  margin-top: 2px;
  font-size: 11px;
  line-height: 1.4;
  color: var(--g-text-muted);
  word-break: break-word;
  white-space: pre-wrap;
  cursor: pointer;
}
.todo-note-input {
  width: 100%;
  margin-top: 3px;
  height: 24px;
  padding: 0 6px;
  border: 1px solid var(--g-border);
  border-radius: 6px;
  background: var(--g-surface);
  color: var(--g-text);
  font-family: inherit;
  font-size: 11px;
  outline: none;
}
.todo-note-input:focus { border-color: var(--g-primary); }
.todo-ops {
  flex-shrink: 0;
  display: flex;
  gap: 2px;
  opacity: 0.55;
  transition: opacity 0.15s;
}
.todo-item:hover .todo-ops,
.todo-item:focus-within .todo-ops { opacity: 1; }
.todo-op {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 22px;
  padding: 0 6px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--g-text-muted);
  font-family: inherit;
  font-size: 11px;
  line-height: 1;
  white-space: nowrap;
  cursor: pointer;
}
.todo-op:hover { background: var(--g-hover); color: var(--g-text); }
.todo-op.danger:hover { background: rgba(255, 59, 48, 0.12); color: var(--g-text-danger); }
.todo-empty {
  padding: 18px 0;
  text-align: center;
  font-size: 12px;
  color: var(--g-text-faint);
}
</style>
