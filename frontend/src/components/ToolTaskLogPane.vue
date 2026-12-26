<!--
  ToolTaskLogPane.vue — 「工具」浮窗里的「任务执行日志」标签
  ==========================================================
  业务作用：
    右侧「工具」在任务中心有任务时自动打开「任务执行日志」标签，这里展示任务列表
    选择器与当前选中任务的实时日志（每 2 秒刷新一次，运行中自动跟随底部）。
    result 类型日志行解析为「安装成功 / 失败」摘要，其余原样展示。
  数据来源：
    taskState（store/tasks.js，2 秒轮询 /api/tasks）
    GET /api/tasks/{id}/log（每 2 秒轮询选中任务日志）
-->
<template>
  <div class="ttl-root">
    <div class="ttl-head">
      <select v-if="tasks.length" v-model="selectedId" class="ttl-select" :title="$t('toolDock.taskLogSelect')">
        <option v-for="t in tasks" :key="t.id" :value="t.id">
          {{ t.title }} · {{ statusText(t) }}
        </option>
      </select>
      <span v-else class="ttl-head-title">{{ $t('toolDock.taskLogEmpty') }}</span>
      <span v-if="current" class="ttl-badge" :class="current.status">{{ statusText(current) }}</span>
      <span v-if="current && current.status === 'running'" class="ttl-live">● {{ $t('taskcenter.liveUpdate') }}</span>
    </div>

    <div v-if="!tasks.length" class="ttl-empty">{{ $t('toolDock.taskLogEmpty') }}</div>
    <div v-else ref="logBox" class="ttl-log">
      <div v-for="(l, i) in logLines" :key="i" class="ttl-line" :class="lineClass(l)">
        <span class="ttl-arrow">{{ arrowOf(l) }}</span>
        <span class="ttl-text">{{ lineText(l) }}</span>
      </div>
      <div v-if="current && current.status === 'running'" class="ttl-line status">
        <span class="ttl-arrow">»</span>
        <span class="ttl-text">{{ $t('taskcenter.waitingOutput') }}</span>
      </div>
      <div v-if="current && !logLines.length && current.status !== 'running'" class="ttl-no-logs">
        {{ $t('toolDock.taskLogNoLogs') }}
      </div>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, watch, nextTick, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { tasksApi } from '../api'
import { taskState } from '../store/tasks'

const { t } = useI18n()

const tasks = computed(() => taskState.tasks)
const selectedId = ref('')
const logLines = ref([])
const logBox = ref(null)

let timer = null   // 选中任务日志的 2 秒轮询

const current = computed(() => tasks.value.find((x) => x.id === selectedId.value) || null)

function statusText(task) {
  if (task.status === 'running') return t('taskcenter.statusRunning')
  if (task.status === 'error') return t('taskcenter.statusFailed')
  return t('taskcenter.statusCompleted')
}

// 解析 result 日志行（JSON 字符串），失败时返回 null
function parseResult(l) {
  if (!l || l.type !== 'result' || typeof l.text !== 'string') return null
  const m = l.text.match(/\{.*\}/)
  if (!m) return null
  try { return JSON.parse(m[0]) } catch (e) { return null }
}

function resultFailed(l) {
  const d = parseResult(l)
  return d ? d.ok !== true : false
}

function lineText(l) {
  const d = parseResult(l)
  if (d) {
    const parts = []
    if (d.app_name) parts.push(t('taskcenter.appLabel', { name: d.app_name }))
    if (d.container_name) parts.push(t('taskcenter.containerLabel', { name: d.container_name }))
    if (d.version) parts.push(t('taskcenter.versionLabel', { name: d.version }))
    if (d.port) parts.push(t('taskcenter.portLabel', { name: d.port }))
    const head = d.ok === true ? t('taskcenter.installSuccess') : t('taskcenter.installFailed')
    return `${head}（${parts.join('，') || t('taskcenter.seeLogAbove')}）`
  }
  return l.text || ''
}

function lineClass(l) {
  if (l.type === 'result' && resultFailed(l)) return 'error'
  return l.type || 'log'
}

function arrowOf(l) {
  if (l.type === 'status') return '»'
  if (l.type === 'error') return '✖'
  if (l.type === 'result') return resultFailed(l) ? '✖' : '✔'
  return ''
}

// 选中任务不存在时自动切到进行中的任务，其次最新任务；返回是否切换了选中项
function syncSelection() {
  if (!tasks.value.length) {
    selectedId.value = ''
    logLines.value = []
    return false
  }
  if (tasks.value.some((x) => x.id === selectedId.value)) return false
  const running = tasks.value.find((x) => x.status === 'running')
  selectedId.value = (running || tasks.value[0]).id
  logLines.value = []
  return true
}

async function refreshLog() {
  if (!selectedId.value) return
  try {
    const wasAtBottom = logBox.value &&
      (logBox.value.scrollHeight - logBox.value.scrollTop - logBox.value.clientHeight) < 40
    const r = await tasksApi.log(selectedId.value)
    logLines.value = r.lines || []
    if (current.value?.status === 'running' || wasAtBottom) {
      nextTick(() => {
        if (logBox.value) logBox.value.scrollTop = logBox.value.scrollHeight
      })
    }
  } catch (e) {
    // 任务可能刚被删除：保留现有日志，等待列表轮询更新
  }
}

watch(tasks, () => {
  // 选中项未变化时不额外拉日志，由 2 秒定时器统一刷新；切换选中项由下方 watch 触发加载
  syncSelection()
})

watch(selectedId, () => {
  logLines.value = []
  refreshLog()
})

onMounted(() => {
  syncSelection()
  refreshLog()
  timer = setInterval(refreshLog, 2000)
})

onUnmounted(() => {
  if (timer) clearInterval(timer)
})
</script>

<style scoped>
.ttl-root {
  height: 100%;
  display: flex;
  flex-direction: column;
  background: #1e1e1e;
  color: #ffffff;
  font-size: 12px;
  min-height: 0;
}
.ttl-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 10px;
  background: #252526;
  border-bottom: 1px solid #333;
  min-width: 0;
}
.ttl-select {
  flex: 1;
  min-width: 0;
  max-width: 360px;
  padding: 3px 6px;
  font-size: 12px;
  color: #ffffff;
  background: #1e1e1e;
  border: 1px solid #3c3c3c;
  border-radius: 5px;
  outline: none;
}
.ttl-head-title { font-weight: 600; color: #ffffff; }
.ttl-badge {
  flex: none;
  padding: 1px 8px;
  border-radius: 999px;
  font-size: 10.5px;
  background: #333;
  color: #ffffff;
}
.ttl-badge.running { background: #3b1616; color: #f85149; }
.ttl-badge.error { background: #3b1616; color: #f85149; }
.ttl-badge.completed { background: #123324; color: #3fb950; }
.ttl-live {
  flex: none;
  font-size: 11px;
  color: #4da3ff;
  animation: ttl-blink 1.2s infinite;
}
@keyframes ttl-blink { 50% { opacity: 0.4; } }

.ttl-empty,
.ttl-no-logs {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  color: rgba(255, 255, 255, 0.55);
  font-size: 12px;
  padding: 20px;
}
.ttl-log {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 8px 10px;
  font-family: Consolas, monospace;
  font-size: 12px;
  line-height: 1.55;
  user-select: text;
  cursor: text;
}
.ttl-line { display: flex; gap: 6px; white-space: pre-wrap; word-break: break-all; }
.ttl-line.log .ttl-text { color: #ffffff; }
.ttl-line.status .ttl-text { color: #4da3ff; font-weight: 600; }
.ttl-line.error .ttl-text { color: #f85149; font-weight: 600; }
.ttl-line.result .ttl-text { color: #3fb950; font-weight: 600; }
.ttl-arrow { flex: none; color: rgba(255, 255, 255, 0.55); width: 12px; }
.ttl-text { min-width: 0; }
</style>
