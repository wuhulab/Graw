<!--
  DockerMonitorPanel.vue — Docker「Docker监视」页签
  ==========================================================
  业务作用：
    配置后台容器日志监视：开启后可勾选「抓取疑似报错日志」并填写多个抓取关键字；
    下方展示后台抓取到的命中记录（时间 / 容器 / 类型 / 关键字 / 日志内容）。
  后端模块：
    GET/PUT /api/docker/monitor（配置）、GET/DELETE /api/docker/monitor/records（记录），
    实现见 backend-go/internal/graw/handlers_docker_monitor.go。
  打开方式：
    由 DockerWindow 的「Docker监视」页签渲染，每 5 秒刷新一次抓取记录。
-->
<template>
  <div class="dm-panel">
    <div class="dm-card">
      <div class="dm-title">{{ $t('docker.monitor.title') }}</div>

      <label class="dm-check">
        <input type="checkbox" v-model="form.enabled" />
        <span>{{ $t('docker.monitor.enable') }}</span>
      </label>

      <!-- 开启后才显示抓取规则（对应需求「开启后可以选择」） -->
      <template v-if="form.enabled">
        <label class="dm-check sub">
          <input type="checkbox" v-model="form.capture_errors" />
          <span>{{ $t('docker.monitor.captureErrors') }}</span>
        </label>
        <div class="dm-hint">{{ $t('docker.monitor.captureErrorsHint') }}</div>

        <div class="dm-field">
          <div class="dm-label">{{ $t('docker.monitor.keywordsLabel') }}</div>
          <textarea
            v-model="form.keywordsText"
            class="dm-textarea"
            spellcheck="false"
            :placeholder="$t('docker.monitor.keywordsPlaceholder')"
          ></textarea>
        </div>

        <!-- 从已填写关键字中选择需要「锁定通知」的关键字：命中后通过信息推送发送通知 -->
        <div v-if="keywordList.length" class="dm-field">
          <div class="dm-label">{{ $t('docker.monitor.notifyLabel') }}</div>
          <div class="dm-hint dm-notify-hint">{{ $t('docker.monitor.notifyHint') }}</div>
          <div class="dm-lock-list">
            <label v-for="kw in keywordList" :key="kw" class="dm-lock-item">
              <input type="checkbox" :value="kw" v-model="form.notifyKeywords" />
              <span>{{ kw }}</span>
            </label>
          </div>
        </div>
      </template>

      <div class="dm-actions">
        <button class="btn primary" :disabled="saving" @click="save">
          {{ saving ? $t('common.loading') : $t('docker.monitor.save') }}
        </button>
        <span v-if="lastScan" class="dm-scan">{{ $t('docker.monitor.lastScan', { time: lastScan }) }}</span>
      </div>
      <div v-if="msg" class="dm-msg" :class="{ err: msgErr }">{{ msg }}</div>
    </div>

    <div class="dm-records">
      <div class="dm-records-head">
        <span class="dm-records-title">{{ $t('docker.monitor.recordsTitle') }} ({{ records.length }})</span>
        <button class="btn sm" @click="refreshRecords">{{ $t('docker.monitor.refresh') }}</button>
        <button class="btn sm danger" :disabled="!records.length" @click="clearRecords">{{ $t('docker.monitor.clear') }}</button>
      </div>
      <table class="dt dm-table">
        <thead>
          <tr>
            <th style="width:150px;">{{ $t('docker.monitor.colTime') }}</th>
            <th style="width:150px;">{{ $t('docker.monitor.colContainer') }}</th>
            <th style="width:96px;">{{ $t('docker.monitor.colType') }}</th>
            <th style="width:160px;">{{ $t('docker.monitor.colKeyword') }}</th>
            <th>{{ $t('docker.monitor.colLog') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="r in records" :key="r.id">
            <td class="mono">{{ r.time }}</td>
            <td :title="r.container_id">{{ r.container }}</td>
            <td>
              <span class="dm-tag" :class="r.kind">
                {{ r.kind === 'keyword' ? $t('docker.monitor.kindKeyword') : $t('docker.monitor.kindError') }}
              </span>
            </td>
            <td>
              {{ r.keyword || '-' }}
              <span v-if="r.notify" class="dm-tag lock">{{ $t('docker.monitor.notifyTag') }}</span>
            </td>
            <td class="dm-log">{{ r.line }}</td>
          </tr>
          <tr v-if="!records.length">
            <td colspan="5"><div class="dm-empty">{{ $t('docker.monitor.noRecords') }}</div></td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, watch, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { dockerApi } from '../../api'

const { t } = useI18n()

const form = ref({ enabled: false, capture_errors: true, keywordsText: '', notifyKeywords: [] })
const records = ref([])
const lastScan = ref('')
const saving = ref(false)
const msg = ref('')
const msgErr = ref(false)

// 从关键字文本框解析出的去重关键字列表（与后端 normalize 规则保持一致：去空白、忽略大小写去重）
const keywordList = computed(() => {
  const out = []
  const seen = new Set()
  for (const line of form.value.keywordsText.split(/\r?\n/)) {
    const kw = line.trim()
    if (!kw) continue
    const key = kw.toLowerCase()
    if (seen.has(key)) continue
    seen.add(key)
    out.push(kw)
  }
  return out
})

// 关键字被删除后同步移除对应的锁定通知勾选
watch(keywordList, (list) => {
  const set = new Set(list)
  const next = (form.value.notifyKeywords || []).filter((k) => set.has(k))
  if (next.length !== (form.value.notifyKeywords || []).length) {
    form.value.notifyKeywords = next
  }
})

let timer = null   // 5 秒轮询抓取记录

function errText(e) {
  return e?.response?.data?.detail || e?.message || String(e)
}

async function loadConfig() {
  try {
    const r = await dockerApi.monitor()
    const kws = r.keywords || []
    const locked = new Set(r.notify_keywords || [])
    form.value = {
      enabled: !!r.enabled,
      capture_errors: r.capture_errors !== false,
      keywordsText: kws.join('\n'),
      notifyKeywords: kws.filter((k) => locked.has(k)),
    }
    lastScan.value = r.last_scan || ''
  } catch (e) {
    msgErr.value = true
    msg.value = t('docker.monitor.loadFailed', { error: errText(e) })
  }
}

async function refreshRecords() {
  try {
    const r = await dockerApi.monitorRecords()
    records.value = r.records || []
    if (r.last_scan) lastScan.value = r.last_scan
  } catch (e) {
    // 记录轮询失败时保持上一次结果，不打断配置区操作
  }
}

async function save() {
  if (saving.value) return
  saving.value = true
  msg.value = ''
  try {
    const keywords = keywordList.value
    const keywordSet = new Set(keywords)
    const notifyKeywords = (form.value.notifyKeywords || []).filter((k) => keywordSet.has(k))
    const r = await dockerApi.saveMonitor({
      enabled: !!form.value.enabled,
      capture_errors: !!form.value.capture_errors,
      keywords,
      notify_keywords: notifyKeywords,
    })
    form.value.keywordsText = (r.keywords || keywords).join('\n')
    form.value.notifyKeywords = r.notify_keywords || notifyKeywords
    msgErr.value = false
    msg.value = t('docker.monitor.saved')
    const cfg = await dockerApi.monitor()
    lastScan.value = cfg.last_scan || lastScan.value
  } catch (e) {
    msgErr.value = true
    msg.value = t('docker.monitor.saveFailed', { error: errText(e) })
  } finally {
    saving.value = false
  }
}

async function clearRecords() {
  if (!records.value.length) return
  if (!window.confirm(t('docker.monitor.clearConfirm'))) return
  try {
    await dockerApi.clearMonitorRecords()
    records.value = []
  } catch (e) {
    msgErr.value = true
    msg.value = t('docker.monitor.clearFailed', { error: errText(e) })
  }
}

onMounted(async () => {
  await Promise.all([loadConfig(), refreshRecords()])
  timer = setInterval(refreshRecords, 5000)
})

onUnmounted(() => {
  if (timer) clearInterval(timer)
})
</script>

<style scoped>
.dm-panel { padding: 12px; height: 100%; overflow: auto; box-sizing: border-box; }
.dm-card {
  max-width: 640px; border: 1px solid var(--g-border); border-radius: 10px;
  padding: 16px; background: var(--g-surface-muted);
}
.dm-title { font-weight: 600; font-size: 14px; margin-bottom: 10px; }
.dm-check { display: flex; align-items: center; gap: 8px; font-size: 13px; cursor: pointer; }
.dm-check.sub { margin-top: 12px; font-size: 12.5px; }
.dm-hint { font-size: 11.5px; color: var(--g-text-muted); margin: 4px 0 0 24px; }
.dm-notify-hint { margin: 0 0 6px 0; }
.dm-lock-list { display: flex; flex-wrap: wrap; gap: 6px 14px; }
.dm-lock-item {
  display: inline-flex; align-items: center; gap: 6px;
  font-size: 12.5px; cursor: pointer; padding: 2px 4px; border-radius: 5px;
}
.dm-lock-item:hover { background: var(--g-hover); }
.dm-field { margin-top: 12px; }
.dm-label { font-size: 12px; color: var(--g-text); margin-bottom: 4px; }
.dm-textarea {
  width: 100%; min-height: 76px; resize: vertical; padding: 8px;
  border: 1px solid var(--g-border-strong); border-radius: 6px;
  font-size: 12.5px; box-sizing: border-box; font-family: Consolas, monospace;
}
.dm-actions { display: flex; align-items: center; gap: 10px; margin-top: 14px; }
.btn.primary { background: var(--g-strong); color: #fff; border-color: #0a3d7a; }
.dm-scan { font-size: 11.5px; color: var(--g-text-muted); }
.dm-msg { margin-top: 10px; font-size: 12px; color: var(--g-text-success); }
.dm-msg.err { color: var(--g-text-danger); }

.dm-records { margin-top: 14px; }
.dm-records-head { display: flex; align-items: center; gap: 8px; margin-bottom: 8px; }
.dm-records-title { font-weight: 600; font-size: 13px; margin-right: auto; }
.btn.sm { padding: 2px 8px; font-size: 11px; }
.btn.sm.danger { color: var(--g-text-danger); }
.dm-table { width: 100%; }
.dm-table td { vertical-align: top; font-size: 12px; }
.mono { font-family: Consolas, monospace; font-size: 11px; }
.dm-tag { display: inline-block; padding: 1px 7px; border-radius: 999px; font-size: 11px; }
.dm-tag.error { background: #fef2f2; color: var(--g-text-danger); }
.dm-tag.keyword { background: #e6f4ff; color: var(--g-text-selected); }
.dm-tag.lock { background: #fee2e2; color: var(--g-text-danger); margin-left: 4px; }
.dm-log { font-family: Consolas, monospace; font-size: 11.5px; white-space: pre-wrap; word-break: break-all; max-width: 520px; }
.dm-empty { text-align: center; color: var(--g-text-muted); padding: 24px; }
</style>
