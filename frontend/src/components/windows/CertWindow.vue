<!--
  CertWindow.vue — 证书到期提醒窗口
  ==========================================================
  业务作用：
    展示面板已管理的全部 SSL 证书及其到期状态（正常/临期/已过期/无法解析），
    提供证书到期提醒的总开关、立即检查一次，以及提醒阈值（剩余天数档位）配置。
  后端模块：
    /api/certcheck 的 status（开关与汇总）、certs（证书列表）、test（立即
    检查）、updateConfig（保存开关与阈值）。
  关键状态：
    - status     提醒开关、证书总数/临期数/过期数、提醒阈值档位
    - certs      证书列表（域名、到期时间、剩余天数、状态）
    - remindDaysText 提醒阈值输入框文本（逗号分隔的剩余天数档位）
  打开方式：
    由桌面/任务栏（或安全中心聚合窗口）打开，无 props。
-->
<template>
  <div class="certcheck-window">
    <!-- 顶部：开关 + 汇总 -->
    <div class="toolbar">
      <div class="global-status">
        <span class="status-badge" :class="status.enabled ? 'ok' : 'off'">提醒开关：{{ status.enabled ? '已开启' : '已关闭' }}</span>
        <span class="hint">共 {{ status.cert_count || 0 }} 个证书 / 临期 {{ status.warn_count || 0 }} / 过期 {{ status.expired_count || 0 }}</span>
      </div>
      <div class="toolbar-actions">
        <button class="btn" :class="{ primary: !status.enabled }" :disabled="busy" @click="toggleEnabled">
          {{ status.enabled ? '关闭提醒' : '开启提醒' }}
        </button>
        <button class="btn" :disabled="busy" @click="doCheck">立即检查</button>
        <button class="btn" :disabled="loading" @click="loadAll"><RefreshCw :size="14" /> 刷新</button>
      </div>
    </div>

    <!-- 证书列表 -->
    <div v-if="loading" class="empty">加载中…</div>
    <div v-else-if="certs.length === 0" class="empty">
      <Lock :size="40" style="color:var(--g-text-muted);" />
      <div>还没有证书，先在「SSL」窗口上传或申请证书</div>
    </div>
    <div v-else class="table-wrap">
      <table>
        <thead>
          <tr>
            <th>证书</th>
            <th>域名</th>
            <th>到期时间</th>
            <th>剩余天数</th>
            <th>状态</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="c in certs" :key="c.id">
            <td>{{ c.name || c.id }}</td>
            <td class="mono">{{ (c.domains || []).join(', ') || '—' }}</td>
            <td class="mono">{{ c.expiry ? c.expiry.slice(0, 16).replace('T', ' ') : '—' }}</td>
            <td :class="{'warn-text': c.status !== 'ok' && c.status !== 'unknown'}">
              {{ c.days_left != null ? (c.days_left < 0 ? '已过期' : c.days_left + ' 天') : '—' }}
            </td>
            <td>
              <span v-if="c.status === 'ok'" class="badge ok">正常</span>
              <span v-else-if="c.status === 'warn'" class="badge warn">临期</span>
              <span v-else-if="c.status === 'expired'" class="badge danger">已过期</span>
              <span v-else class="badge off">无法解析</span>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <!-- 配置 -->
    <div class="config-row">
      <label class="field">
        <span class="label">提醒阈值（剩余天数，逗号分隔）</span>
        <input v-model.trim="remindDaysText" placeholder="30,7" spellcheck="false" />
        <span class="hint">证书剩余天数 ≤ 阈值时推送通知，每档只提醒一次</span>
      </label>
      <button class="btn primary" :disabled="busy" @click="saveConfig">保存配置</button>
      <span v-if="configMsg" :class="['msg', configMsgType]">{{ configMsg }}</span>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, onMounted } from 'vue'   // 响应式状态/表单/挂载钩子
import { Lock, RefreshCw } from 'lucide-vue-next'   // 空状态/刷新按钮图标
import { certcheckApi } from '../../api'   // /api/certcheck：证书到期检查

const loading = ref(false)   // 列表加载中
const busy = ref(false)   // 操作进行中（禁用按钮防重复提交）
const certs = ref([])   // 证书列表
const status = reactive({ enabled: false, cert_count: 0, warn_count: 0, expired_count: 0, remind_days: [30, 7] })   // 开关/汇总/提醒阈值
const remindDaysText = ref('30,7')   // 提醒阈值输入框文本（默认 30,7 与后端一致）
const configMsg = ref('')   // 底部操作反馈文案
const configMsgType = ref('')   // 反馈文案类型：ok 绿 / err 红

// --- 并行加载状态与证书列表 ---
async function loadAll() {
  loading.value = true
  try {
    const [st, cs] = await Promise.all([certcheckApi.status(), certcheckApi.certs()])
    Object.assign(status, st || {})
    certs.value = (cs && cs.certs) || []
    remindDaysText.value = (st && st.remind_days && st.remind_days.length ? st.remind_days : [30, 7]).join(',')   // 空档位回退默认 30,7
  } catch (e) {
    alert('加载失败：' + (e.response?.data?.detail || e.message))
  } finally {
    loading.value = false
  }
}

// --- 切换提醒总开关 ---
async function toggleEnabled() {
  busy.value = true
  try {
    const r = await certcheckApi.updateConfig({ enabled: !status.enabled })
    status.enabled = r.enabled
  } catch (e) {
    alert('操作失败：' + (e.response?.data?.detail || e.message))
  } finally {
    busy.value = false
  }
}

// --- 立即执行一次到期检查（会触发符合条件的提醒） ---
async function doCheck() {
  busy.value = true
  configMsg.value = ''
  try {
    const r = await certcheckApi.test()
    configMsg.value = `检查完成，触发 ${r.triggered || 0} 条提醒`
    configMsgType.value = 'ok'
    await loadAll()
  } catch (e) {
    configMsg.value = e.response?.data?.detail || e.message
    configMsgType.value = 'err'
  } finally {
    busy.value = false
  }
}

// --- 保存提醒阈值：解析逗号/全角逗号/空格分隔的天数档位 ---
async function saveConfig() {
  busy.value = true
  configMsg.value = ''
  const days = (remindDaysText.value || '').split(/[,，\s]+/).map((s) => parseInt(s, 10)).filter((n) => !isNaN(n) && n > 0)
  if (days.length === 0) { configMsg.value = '请填写有效的提醒天数'; configMsgType.value = 'err'; busy.value = false; return }   // 无有效档位直接中止
  try {
    await certcheckApi.updateConfig({ remind_days: days })   // 调用保存接口（写库有副作用，勿删调用）
    configMsg.value = '配置已保存'
    configMsgType.value = 'ok'
  } catch (e) {
    configMsg.value = e.response?.data?.detail || e.message
    configMsgType.value = 'err'
  } finally {
    busy.value = false
  }
}

onMounted(loadAll)   // 进入窗口即加载状态与证书列表
</script>

<style scoped>
.certcheck-window { padding: 10px; display: flex; flex-direction: column; height: 100%; box-sizing: border-box; }
.toolbar { display: flex; align-items: center; gap: 10px; margin: -10px -10px 10px -10px; flex-wrap: wrap; justify-content: space-between; }
.global-status { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.status-badge { display: inline-block; padding: 4px 10px; border-radius: 999px; font-size: 12px; font-weight: 600; }
.status-badge.ok { background: #d1fae5; color: var(--g-text-success); }
.status-badge.off { background: #fee2e2; color: var(--g-text-danger); }
.hint { color: var(--g-text-muted); font-size: 12px; }
.toolbar-actions { display: flex; gap: 8px; }

.table-wrap { overflow: auto; border: 1px solid var(--g-border); border-radius: 8px; flex: 1; }
table { width: 100%; border-collapse: collapse; font-size: 12.5px; }
th, td { padding: 8px 10px; border-bottom: 1px solid var(--g-border); text-align: left; vertical-align: middle; white-space: nowrap; }
th { background: var(--g-surface-muted); position: sticky; top: 0; }
tbody tr:hover { background: var(--g-surface-muted); }
.mono { font-family: ui-monospace, Menlo, Consolas, monospace; font-size: 12px; word-break: break-all; white-space: normal; }
.warn-text { color: var(--g-text-danger); font-weight: 600; }

.btn { padding: 6px 12px; border: 1px solid var(--g-border-strong); background: var(--g-surface); border-radius: 6px; cursor: pointer; font-size: 12.5px; display: inline-flex; align-items: center; gap: 6px; }
.btn:hover:not(:disabled) { background: var(--g-surface-muted); }
.btn:disabled { opacity: 0.5; cursor: not-allowed; }
.btn.primary { background: var(--g-strong); color: #fff; border-color: #111827; }
.btn.primary:hover:not(:disabled) { background: var(--g-strong); }

.badge { display: inline-block; padding: 2px 8px; border-radius: 999px; font-size: 11px; }
.badge.ok { background: #d1fae5; color: var(--g-text-success); }
.badge.off { background: var(--g-surface-soft); color: var(--g-text-muted); }
.badge.warn { background: #fee2e2; color: var(--g-text-danger); }
.badge.danger { background: #fee2e2; color: var(--g-text-danger); font-weight: 600; }

.empty { text-align: center; color: var(--g-text-muted); padding: 40px 20px; display: flex; flex-direction: column; align-items: center; gap: 10px; }

.config-row { display: flex; align-items: flex-end; gap: 10px; margin-top: 10px; flex-wrap: wrap; }
.field { flex: 1; min-width: 220px; display: block; }
.field .label { display: block; font-size: 11px; color: var(--g-text); font-weight: 600; margin-bottom: 5px; }
.field input { width: 100%; box-sizing: border-box; border: 1px solid var(--g-border); border-radius: 8px; padding: 8px 10px; font-size: 12.5px; font-family: inherit; }
.field input:focus { outline: none; border-color: #0a84ff; box-shadow: 0 0 0 3px rgba(10,132,255,0.15); }
.field .hint { display: block; margin-top: 4px; }
.msg { font-size: 12px; }
.msg.ok { color: var(--g-text-success); }
.msg.err { color: var(--g-text-danger); }
</style>
