<!--
  版本更新窗口（Update）

  这个窗口做什么：
    面板「更新」应用。展示当前版本与最新版本，检查有无可用更新，
    并对 Docker 容器部署的面板执行一键更新：
      - 检查更新（GET /api/update/status）：返回当前 / 最新版本、部署模式与部署细分；
      - 一键更新（POST /api/update/apply）：支持 compose 部署（独立更新容器执行
        docker compose pull / up -d）与 docker run 单容器部署（官方镜像按原配置重建，
        失败自动回滚）；触发后轮询状态直到面板恢复并显示结果；
      - 查看更新日志（GET /api/update/log）：展示最近一次更新执行详情。
    本机运行（非容器）与自定义镜像只提示手动升级，不提供一键按钮。

  用到的后端模块：
    /api/update/*（管理员权限）——status 检查版本、apply 触发更新、log 查看日志。

  关键状态：
    status      版本状态（当前 / 最新版本、deploy_mode、deploy_detail、check_error）
    loading     检查更新进行中
    applying    应用更新进行中
    error       操作失败提示
    showLog     更新日志面板展开状态

  怎么被打开：
    「设置」窗口（SettingsWindow）的「更新」页签内嵌。
-->
<template>
  <div class="update-window">
    <!-- 顶部工具栏：版本信息 + 操作按钮 -->
    <div class="toolbar">
      <div class="version-block">
        <div class="version-row">
          <span class="label">当前版本</span>
          <span class="value">{{ status?.current_version || '—' }}</span>
        </div>
        <div class="version-row">
          <span class="label">最新版本</span>
          <span class="value">{{ status?.latest_version || '—' }}</span>
          <!-- 更新徽标：有新版本显示可更新；无错误且无新版本时显示已是最新 -->
          <span v-if="status?.update_available" class="badge available">可更新</span>
          <span v-else-if="status && !status.check_error" class="badge latest">已是最新</span>
        </div>
      </div>
      <div class="toolbar-right">
        <button class="btn" :disabled="loading" @click="check">
          <RefreshCw :size="14" :class="{ spinning: loading }" /> {{ loading ? '检查中…' : '检查更新' }}
        </button>
        <!-- 仅当有新版本且后端支持一键更新（compose / docker run）时才显示 -->

        <button v-if="canApply" class="btn primary" :disabled="applying" @click="apply">
          <Download :size="14" :class="{ spinning: applying }" /> {{ applying ? '更新中…' : '立即更新' }}
        </button>
        <button class="btn" :disabled="!status" @click="loadLog">
          <FileText :size="14" /> {{ showLog ? '收起日志' : '查看日志' }}
        </button>
      </div>
    </div>

    <!-- 部署模式提示：本机 / 自定义镜像不支持面板内一键更新，需手动升级 -->
    <div class="hint-bar">
      <Info :size="14" /> 部署模式：{{ deployModeText }}<span v-if="status && !updateSupported">，当前部署模式不支持面板内一键更新，请手动升级</span>
    </div>

    <!-- 错误信息：接口调用失败 / 应用更新失败 -->
    <div v-if="error" class="error-bar">
      <AlertTriangle :size="14" /> {{ error }}
    </div>

    <!-- 版本状态主体 -->
    <div v-if="!status" class="empty">
      <RefreshCw :size="40" style="color:var(--g-text-muted);" />
      <div>点击「检查更新」查询面板最新版本</div>
    </div>
    <div v-else-if="status.check_error" class="empty">
      <AlertTriangle :size="40" style="color:var(--g-text-danger);" />
      <div>版本检查失败：{{ status.check_error }}</div>
    </div>

    <!-- 更新日志（最近一次一键更新执行详情，展开查看） -->
    <div v-if="showLog" class="log-box">
      <div class="log-title">最近更新日志</div>
      <pre>{{ logContent }}</pre>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, onBeforeUnmount } from 'vue'   // 响应式状态、派生文案与「可更新」判断
import { RefreshCw, Download, Info, AlertTriangle, FileText } from 'lucide-vue-next'   // 检查 / 更新 / 提示 / 日志图标
import { updateApi } from '../../api'   // 更新后端能力：/api/update/* 的封装

// 版本状态数据（来自 GET /api/update/status）
const status = ref(null)
const loading = ref(false)
const applying = ref(false)
// 操作错误信息（检查/应用更新失败时展示）
const error = ref('')
// 更新日志展示
const showLog = ref(false)
const logContent = ref('')

// 部署模式文案映射（后端返回 deploy_mode: docker/local + deploy_detail: compose/docker-run/unsupported）
const deployModeText = computed(() => {
  const detail = status.value?.deploy_detail
  const detailMap = {
    compose: 'Docker 容器（compose）',
    'docker-run': 'Docker 容器（docker run）',
    unsupported: 'Docker 容器（自定义镜像）',
    local: '本机运行'
  }
  return detailMap[detail] || status.value?.deploy_mode || '未知'
})

// 当前部署模式是否支持面板内一键更新：compose 部署与官方镜像的 docker run 单容器部署均支持；
// 自定义镜像 / 本机运行不支持（后端会返回 400 并提示手动升级）。
const updateSupported = computed(() => {
  const s = status.value
  if (s?.deploy_mode !== 'docker') return false
  return s.deploy_detail === 'compose' || s.deploy_detail === 'docker-run'
})

// 是否显示「立即更新」：支持一键更新且确实有新版本
const canApply = computed(() => !!status.value?.update_available && updateSupported.value)

let pollTimer = null
let pollAborted = false

function stopPolling() {
  pollAborted = true
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
}

onBeforeUnmount(stopPolling)

// 检查更新：GET /api/update/status
async function check() {
  if (loading.value) return
  loading.value = true
  error.value = ''
  try {
    status.value = await updateApi.status()
    console.log('[UpdateWindow] 版本状态:', status.value)
  } catch (e) {
    error.value = '检查更新失败：' + (e.response?.data?.detail || e.message)
    console.warn('[UpdateWindow] 检查更新失败:', e)
  } finally {
    loading.value = false
  }
}

// 应用更新：POST /api/update/apply（compose / docker run 部署）
async function apply() {
  if (applying.value) return
  if (!confirm(`确定要一键更新到 ${status.value?.latest_version || ''} 吗？面板容器将按原配置自动重建（挂载、端口、环境变量保持不变），期间页面短暂不可用。`)) return
  applying.value = true
  error.value = ''
  const prevVersion = status.value?.current_version || ''
  try {
    const res = await updateApi.apply()
    console.log('[UpdateWindow] 更新已触发:', res)
    // 后端在独立更新容器内执行重建；轮询状态直到新版本生效或后台任务结束
    startPolling(prevVersion)
  } catch (e) {
    error.value = '更新失败：' + (e.response?.data?.detail || e.message)
    console.warn('[UpdateWindow] 应用更新失败:', e)
    applying.value = false
  }
}

// 轮询更新结果：面板重建期间接口短暂不可用属预期，持续等待恢复；
// 若后台任务已结束但版本未变化，展示更新日志帮助排查失败原因。
function startPolling(prevVersion) {
  stopPolling()
  pollAborted = false
  const startedAt = Date.now()
  const tick = async () => {
    if (pollAborted) return
    try {
      const s = await updateApi.status()
      if (pollAborted) return
      status.value = s
      const versionChanged = !!s.current_version && s.current_version !== prevVersion
      const upToDate = s.updating === false && !s.update_available && !s.check_error
      if (versionChanged || upToDate) {
        applying.value = false
        pollTimer = null
        error.value = ''
        await refreshLog()
        alert(`更新完成，当前版本 ${s.current_version}`)
        return
      }
      if (s.updating === false) {
        applying.value = false
        pollTimer = null
        error.value = '更新未生效，请查看更新日志排查失败原因'
        await refreshLog()
        return
      }
    } catch (e) {
      // 面板容器重建期间接口短暂不可用，继续等待恢复
    }
    if (pollAborted) return
    if (Date.now() - startedAt > 10 * 60 * 1000) {
      applying.value = false
      pollTimer = null
      error.value = '等待面板恢复超时，请手动刷新页面并查看更新日志'
      await refreshLog()
      return
    }
    pollTimer = setTimeout(tick, 3000)
  }
  pollTimer = setTimeout(tick, 3000)
}

async function refreshLog() {
  showLog.value = true
  try {
    logContent.value = (await updateApi.log()).log || '(暂无更新记录)'
  } catch (e) {
    logContent.value = '读取日志失败：' + (e.response?.data?.detail || e.message)
  }
}

// 展开 / 收起更新日志：GET /api/update/log（每次展开都重新拉取最新内容）
async function loadLog() {
  showLog.value = !showLog.value
  if (!showLog.value) return
  await refreshLog()
}
</script>

<style scoped>
.update-window { padding: 10px; display: flex; flex-direction: column; height: 100%; box-sizing: border-box; gap: 10px; }
.toolbar { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; justify-content: space-between; margin: -10px -10px 0 -10px; }
.version-block { display: flex; flex-direction: column; gap: 6px; }
.version-row { display: flex; align-items: center; gap: 8px; }
.version-row .label { font-size: 12px; color: var(--g-text-muted); min-width: 52px; }
.version-row .value { font-size: 14px; font-weight: 700; font-variant-numeric: tabular-nums; }
.badge { display: inline-block; padding: 2px 10px; border-radius: 999px; font-size: 12px; font-weight: 600; }
.badge.available { background: #fee2e2; color: var(--g-text-danger); }
.badge.latest { background: #d1fae5; color: var(--g-text-success); }
.toolbar-right { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.btn { padding: 6px 12px; border: 1px solid var(--g-border-strong); background: var(--g-surface); border-radius: 6px; cursor: pointer; font-size: 12.5px; display: inline-flex; align-items: center; gap: 6px; }
.btn:hover:not(:disabled) { background: var(--g-surface-muted); }
.btn:disabled { opacity: 0.5; cursor: not-allowed; }
.btn.primary { background: var(--g-strong); color: #fff; border-color: #111827; }
.btn.primary:hover:not(:disabled) { background: var(--g-strong); }
.spinning { animation: spin 1s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.hint-bar { display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--g-text-muted); background: var(--g-surface-muted); border: 1px solid var(--g-border); border-radius: 8px; padding: 6px 10px; }
.error-bar { display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--g-text-danger); background: #fef2f2; border: 1px solid #fecaca; border-radius: 8px; padding: 6px 10px; }
.empty { text-align: center; color: var(--g-text-muted); padding: 40px 20px; display: flex; flex-direction: column; align-items: center; gap: 10px; }
.log-box { flex: 1; min-height: 0; display: flex; flex-direction: column; border: 1px solid var(--g-border); border-radius: 8px; background: var(--g-code-bg); overflow: hidden; }
.log-title { padding: 6px 10px; font-size: 12px; color: rgba(255, 255, 255, 0.62); background: #1e293b; border-bottom: 1px solid #334155; }
.log-box pre { flex: 1; margin: 0; padding: 10px; overflow: auto; font-size: 12px; line-height: 1.5; color: #ffffff; font-family: 'Cascadia Code', Consolas, 'Courier New', monospace; white-space: pre-wrap; word-break: break-all; }
</style>
