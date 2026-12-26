<!--
  OpsAssistantWindow.vue — 简单运维助手（只调用终端）
  ==========================================================
  业务作用：
    一个极简的 AI 运维对话窗口。模型只能通过唯一的工具 run_terminal 在当前管理节点
    执行 shell 命令（由后端 /api/opsassistant/chat 完成工具循环），不提供文件、Docker、
    数据库等其它工具。每条命令与输出都会在对话中以「终端执行」卡片展示，便于审计与复核。
  后端模块：
    /api/opsassistant/config（模型地址 / API Key / 模型名 / 超时 / 最大步数 / 执行模式）
    /api/opsassistant/chat（仅暴露 run_terminal 工具）
    /api/opsassistant/approve（审批模式下批准/拒绝待执行的命令并继续对话）
  关键状态：
    - cfg/cfgForm    模型配置（api_key 只回 api_key_set，留空表示保持原值；
                      max_steps=-1 表示无限调用；exec_mode=sole 自动执行 / approve 审批）
    - messages       对话消息（assistant 消息可附带 steps 终端执行轨迹与 pending 待审批命令）
    - sending/err    发送中与错误提示
  打开方式：
    桌面 / 面板侧边栏「运维助手」入口（perm=terminal）。
-->
<template>
  <div class="ops-window">
    <div class="ops-toolbar">
      <span class="ops-title"><Wrench :size="15" /> {{ $t('opsassistant.title') }}</span>
      <span class="ops-badge" :class="cfg.configured ? 'ok' : 'warn'">
        {{ cfg.configured ? cfg.model : $t('opsassistant.notConfigured') }}
      </span>
      <span class="ops-hint">{{ $t('opsassistant.onlyTerminalHint') }}</span>
      <button class="btn" @click="showConfig = !showConfig">
        <Settings :size="13" /> {{ $t('opsassistant.config') }}
      </button>
      <button class="btn" :disabled="sending || !messages.length" @click="clearChat">
        <Trash2 :size="13" /> {{ $t('opsassistant.clear') }}
      </button>
    </div>

    <!-- 模型配置（可折叠） -->
    <div v-if="showConfig" class="ops-config">
      <div class="ops-config-grid">
        <label class="field">
          <span>{{ $t('opsassistant.baseUrl') }}</span>
          <input v-model.trim="cfgForm.base_url" class="inp mono" placeholder="https://fai.shunx.top/v1" />
        </label>
        <label class="field">
          <span>{{ $t('opsassistant.model') }}</span>
          <input v-model.trim="cfgForm.model" class="inp mono" placeholder="gpt-4o-mini" />
        </label>
        <label class="field">
          <span>{{ $t('opsassistant.apiKey') }}</span>
          <input v-model.trim="cfgForm.api_key" class="inp" type="password"
                 :placeholder="cfg.api_key_set ? $t('opsassistant.apiKeyKeep') : $t('opsassistant.apiKeyPlaceholder')" />
        </label>
        <label class="field">
          <span>{{ $t('opsassistant.timeout') }}</span>
          <input v-model.number="cfgForm.timeout_seconds" class="inp" type="number" min="1" max="300" />
        </label>
        <label class="field">
          <span>{{ $t('opsassistant.maxSteps') }}</span>
          <input v-model.number="cfgForm.max_steps" class="inp" type="number" min="-1" max="100" />
        </label>
        <label class="field">
          <span>{{ $t('opsassistant.execMode') }}</span>
          <select v-model="cfgForm.exec_mode" class="inp">
            <option value="approve">{{ $t('opsassistant.modeApprove') }}</option>
            <option value="sole">{{ $t('opsassistant.modeSole') }}</option>
          </select>
        </label>
      </div>
      <div class="ops-config-foot">
        <button class="btn primary" :disabled="cfgSaving" @click="saveConfig">
          {{ cfgSaving ? $t('common.saving') : $t('common.save') }}
        </button>
        <span v-if="cfgMsg" class="msg ok">{{ cfgMsg }}</span>
        <span v-if="cfgErr" class="msg err">{{ cfgErr }}</span>
      </div>
    </div>

    <!-- 对话区 -->
    <div ref="scrollEl" class="ops-messages">
      <div v-if="!messages.length" class="ops-empty">
        <Wrench :size="36" style="color:var(--g-text-muted);" />
        <div>{{ $t('opsassistant.empty') }}</div>
        <div class="ops-quick">
          <button v-for="q in quickPrompts" :key="q" class="btn" :disabled="sending" @click="useQuick(q)">{{ q }}</button>
        </div>
      </div>
      <div v-for="(m, idx) in messages" :key="idx" class="ops-msg" :class="m.role">
        <div class="ops-role">{{ m.role === 'user' ? $t('opsassistant.you') : $t('opsassistant.assistant') }}</div>
        <div v-if="m.content" class="ops-content">{{ m.content }}</div>
        <!-- 终端执行轨迹：模型调用 run_terminal 的命令与输出 -->
        <div v-for="(s, si) in (m.steps || [])" :key="si" class="ops-step" :class="{ blocked: s.blocked || s.rejected }">
          <div class="ops-step-head" @click="toggleStep(idx + '-' + si)">
            <Terminal :size="13" />
            <span class="ops-cmd mono">{{ s.command || s.tool }}</span>
            <span v-if="s.blocked" class="ops-code blocked">{{ $t('opsassistant.blocked') }}</span>
            <span v-else-if="s.rejected" class="ops-code blocked">{{ $t('opsassistant.rejected') }}</span>
            <span v-else-if="s.exit_code !== undefined" class="ops-code" :class="s.exit_code === 0 ? 'ok' : 'err'">exit {{ s.exit_code }}</span>
            <span v-if="s.duration_ms !== undefined" class="ops-dur">{{ s.duration_ms }}ms</span>
            <component :is="isStepOpen(idx + '-' + si) ? ChevronDown : ChevronRight" :size="13" style="margin-left:auto;" />
          </div>
          <div v-if="isStepOpen(idx + '-' + si)" class="ops-step-body">
            <div v-if="s.error" class="ops-step-err">{{ s.error }}</div>
            <template v-else>
              <div v-if="s.stdout" class="ops-out-label">stdout</div>
              <pre v-if="s.stdout" class="ops-pre">{{ s.stdout }}</pre>
              <div v-if="s.stderr" class="ops-out-label">stderr</div>
              <pre v-if="s.stderr" class="ops-pre err">{{ s.stderr }}</pre>
              <div v-if="!s.stdout && !s.stderr" class="ops-muted">{{ $t('opsassistant.noOutput') }}</div>
            </template>
          </div>
        </div>
        <!-- 审批模式：模型请求执行命令，等待用户批准或拒绝 -->
        <div v-if="m.pending" class="ops-approval">
          <div class="ops-approval-title">
            <ShieldAlert :size="13" /> {{ $t('opsassistant.approvalTitle') }}
          </div>
          <div v-for="(c, ci) in m.pending.calls" :key="ci" class="ops-approval-cmd">
            <Terminal :size="12" />
            <span class="mono">{{ c.command || c.tool }}</span>
          </div>
          <div class="ops-approval-actions">
            <button class="btn primary" :disabled="m.approvalBusy" @click="decide(m, true)">
              {{ m.approvalBusy ? $t('opsassistant.approving') : $t('opsassistant.approve') }}
            </button>
            <button class="btn" :disabled="m.approvalBusy" @click="decide(m, false)">
              {{ $t('opsassistant.reject') }}
            </button>
          </div>
        </div>
        <div v-if="m.truncated" class="ops-muted">{{ $t('opsassistant.truncated') }}</div>
      </div>
      <div v-if="sending" class="ops-msg assistant">
        <div class="ops-role">{{ $t('opsassistant.assistant') }}</div>
        <div class="ops-muted">{{ $t('opsassistant.thinking') }}</div>
      </div>
    </div>

    <div v-if="err" class="ops-err">{{ err }}</div>
    <div v-if="hasPending" class="ops-pending-hint">{{ $t('opsassistant.approvalHint') }}</div>

    <!-- 输入区 -->
    <div class="ops-input-row">
      <textarea
        v-model="input"
        class="ops-input"
        rows="2"
        :disabled="sending || hasPending"
        :placeholder="$t('opsassistant.inputPlaceholder')"
        @keydown.enter.exact.prevent="send"
      ></textarea>
      <button class="btn primary" :disabled="sending || hasPending || !input.trim()" @click="send">
        <Send :size="13" /> {{ sending ? $t('opsassistant.sending') : $t('opsassistant.send') }}
      </button>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted, nextTick } from 'vue'
import { useI18n } from 'vue-i18n'
import { opsAssistantApi } from '../../api'
import { Wrench, Settings, Trash2, Terminal, Send, ChevronDown, ChevronRight, ShieldAlert } from 'lucide-vue-next'

const { t } = useI18n()

const DEFAULT_BASE_URL = 'https://fai.shunx.top/v1'

const cfg = reactive({
  base_url: DEFAULT_BASE_URL, model: '', timeout_seconds: 30, max_steps: -1,
  exec_mode: 'approve', api_key_set: false, configured: false,
})
const cfgForm = reactive({
  base_url: DEFAULT_BASE_URL, model: '', api_key: '', timeout_seconds: 30,
  max_steps: -1, exec_mode: 'approve',
})
const showConfig = ref(false)
const cfgSaving = ref(false)
const cfgMsg = ref('')
const cfgErr = ref('')

// assistant 消息：{ role, content, steps?: [], truncated?: bool, pending?: {id,calls}, approvalBusy?: bool }
const messages = ref([])
const input = ref('')
const sending = ref(false)
const err = ref('')
const scrollEl = ref(null)
const openSteps = ref({})  // key -> bool（终端轨迹折叠状态）

const quickPrompts = computed(() => [
  t('opsassistant.quickDisk'),
  t('opsassistant.quickLoad'),
  t('opsassistant.quickService'),
])

// 存在待审批命令时暂停发送，必须先批准或拒绝
const hasPending = computed(() => messages.value.some(m => m.role === 'assistant' && m.pending))

function apiErr(e) {
  return e?.response?.data?.detail || e?.message || String(e)
}

function applyConfig(c) {
  Object.assign(cfg, {
    base_url: c.base_url || DEFAULT_BASE_URL,
    model: c.model || '',
    timeout_seconds: c.timeout_seconds || 30,
    max_steps: c.max_steps ?? -1,
    exec_mode: c.exec_mode || 'approve',
    api_key_set: !!c.api_key_set,
    configured: !!c.configured,
  })
  Object.assign(cfgForm, {
    base_url: cfg.base_url,
    model: cfg.model,
    api_key: '',
    timeout_seconds: cfg.timeout_seconds,
    max_steps: cfg.max_steps,
    exec_mode: cfg.exec_mode,
  })
}

async function loadConfig() {
  cfgErr.value = ''
  try {
    const c = await opsAssistantApi.config()
    applyConfig(c)
    // 首次使用尚未配置模型：自动展开配置面板
    if (!cfg.configured) showConfig.value = true
  } catch (e) {
    cfgErr.value = apiErr(e)
    // 配置读取失败时也展开配置面板，否则错误提示被折叠在面板内不可见
    showConfig.value = true
  }
}

async function saveConfig() {
  if (cfgSaving.value) return
  cfgSaving.value = true
  cfgMsg.value = ''
  cfgErr.value = ''
  try {
    // 最大工具调用次数：-1 表示无限；0 视作恢复默认（-1），上限 100
    const msRaw = Number(cfgForm.max_steps)
    let maxSteps = Number.isFinite(msRaw) ? Math.trunc(msRaw) : -1
    if (maxSteps === 0 || maxSteps < -1) maxSteps = -1
    if (maxSteps > 100) maxSteps = 100
    const body = {
      base_url: cfgForm.base_url || DEFAULT_BASE_URL,
      model: cfgForm.model,
      timeout_seconds: Number(cfgForm.timeout_seconds) || 30,
      max_steps: maxSteps,
      exec_mode: cfgForm.exec_mode || 'approve',
    }
    if (cfgForm.api_key) body.api_key = cfgForm.api_key
    const r = await opsAssistantApi.saveConfig(body)
    applyConfig(r.config || {})
    cfgMsg.value = t('opsassistant.saved')
    showConfig.value = false
  } catch (e) {
    cfgErr.value = apiErr(e)
  } finally {
    cfgSaving.value = false
  }
}

function toggleStep(key) {
  openSteps.value[key] = !openSteps.value[key]
}
function isStepOpen(key) {
  return !!openSteps.value[key]
}

async function scrollToBottom() {
  await nextTick()
  const el = scrollEl.value
  if (el) el.scrollTop = el.scrollHeight
}

function useQuick(q) {
  input.value = q
  send()
}

// 把后端一次响应合并进 assistant 消息：
// chat 返回覆盖 steps；approve 续跑返回只含新增 steps（appendSteps=true）
function applyResult(m, r, appendSteps = false) {
  if (r && typeof r.reply === 'string' && r.reply) m.content = r.reply
  const steps = Array.isArray(r?.steps) ? r.steps : []
  m.steps = appendSteps ? [...(m.steps || []), ...steps] : steps
  if (r?.truncated) m.truncated = true
  m.pending = r?.pending
    ? { id: r.pending.id, calls: Array.isArray(r.pending.calls) ? r.pending.calls : [] }
    : null
}

async function send() {
  if (sending.value || hasPending.value) return
  const text = input.value.trim()
  if (!text) return
  err.value = ''
  if (!cfg.configured) {
    err.value = t('opsassistant.needConfig')
    showConfig.value = true
    return
  }
  // 历史只回传纯文本的 user/assistant 消息（最多 10 条，后端也会截断）
  const history = messages.value
    .filter(m => (m.role === 'user' || m.role === 'assistant') && m.content)
    .slice(-10)
    .map(m => ({ role: m.role, content: m.content }))
  messages.value.push({ role: 'user', content: text })
  input.value = ''
  sending.value = true
  await scrollToBottom()
  try {
    const r = await opsAssistantApi.chat({ message: text, history })
    const msg = {
      role: 'assistant', content: '', steps: [], truncated: false,
      pending: null, approvalBusy: false,
    }
    applyResult(msg, r, false)
    messages.value.push(msg)
  } catch (e) {
    err.value = apiErr(e)
  } finally {
    sending.value = false
    await scrollToBottom()
  }
}

// 审批模式：批准/拒绝当前待执行的命令，后端继续对话循环
async function decide(m, approve) {
  if (!m.pending || m.approvalBusy) return
  const id = m.pending.id
  m.approvalBusy = true
  sending.value = true
  err.value = ''
  try {
    const r = await opsAssistantApi.approve({ id, approve })
    applyResult(m, r, true)
  } catch (e) {
    err.value = apiErr(e)
    // 审批单已过期/不存在时清掉本地待审批块，避免卡住输入
    const status = e?.response?.status
    if (status === 400 || status === 404) m.pending = null
  } finally {
    m.approvalBusy = false
    sending.value = false
    await scrollToBottom()
  }
}

function clearChat() {
  messages.value = []
  openSteps.value = {}
  err.value = ''
}

onMounted(loadConfig)
</script>

<style scoped>
.ops-window { display: flex; flex-direction: column; height: 100%; overflow: hidden; background: var(--g-surface); }

.ops-toolbar { display: flex; align-items: center; gap: 8px; padding: 8px 12px; border-bottom: 1px solid var(--g-border); flex-wrap: wrap; }
.ops-title { font-weight: 700; font-size: 13.5px; display: inline-flex; align-items: center; gap: 6px; }
.ops-badge { font-size: 11px; padding: 1px 8px; border-radius: 999px; }
.ops-badge.ok { background: #ecfdf5; color: var(--g-text-success); }
.ops-badge.warn { background: #fee2e2; color: var(--g-text-danger); }
.ops-hint { font-size: 11px; color: var(--g-text-muted); margin-right: auto; }

.ops-config { padding: 10px 12px; border-bottom: 1px solid var(--g-border); background: var(--g-surface-muted); }
.ops-config-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 8px 12px; }
.field { display: flex; flex-direction: column; gap: 4px; font-size: 11.5px; color: var(--g-text-muted); }
.inp { font-size: 12px; padding: 5px 8px; border: 1px solid var(--g-border); border-radius: 6px; background: var(--g-surface); color: var(--g-text); }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
.ops-config-foot { display: flex; align-items: center; gap: 8px; margin-top: 8px; }
.msg { font-size: 11.5px; }
.msg.ok { color: var(--g-text-success); }
.msg.err { color: var(--g-text-danger); }

.ops-messages { flex: 1; overflow-y: auto; padding: 12px; display: flex; flex-direction: column; gap: 10px; min-height: 0; }
.ops-empty { flex: 1; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 8px; color: var(--g-text-muted); font-size: 13px; }
.ops-quick { display: flex; flex-wrap: wrap; gap: 6px; justify-content: center; margin-top: 6px; }

.ops-msg { border: 1px solid var(--g-border); border-radius: 10px; padding: 8px 10px; background: var(--g-surface); max-width: 92%; }
.ops-msg.user { align-self: flex-end; background: #e6f4ff; border-color: #c7d2fe; }
.ops-msg.assistant { align-self: flex-start; }
.ops-role { font-size: 10.5px; font-weight: 700; color: var(--g-text-muted); margin-bottom: 4px; }
.ops-content { font-size: 12.5px; line-height: 1.65; white-space: pre-wrap; word-break: break-word; color: var(--g-text); }

.ops-step { margin-top: 8px; border: 1px solid var(--g-border); border-radius: 8px; overflow: hidden; background: var(--g-surface-muted); }
.ops-step.blocked { border-color: #fecaca; }
.ops-step-head { display: flex; align-items: center; gap: 6px; padding: 5px 8px; cursor: pointer; font-size: 11.5px; }
.ops-cmd { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 420px; }
.ops-code { font-size: 10px; padding: 1px 6px; border-radius: 999px; background: var(--g-surface-soft); color: var(--g-text); }
.ops-code.ok { background: #ecfdf5; color: var(--g-text-success); }
.ops-code.err, .ops-code.blocked { background: #fef2f2; color: var(--g-text-danger); }
.ops-dur { font-size: 10px; color: var(--g-text-muted); }
.ops-step-body { padding: 6px 8px 8px; border-top: 1px solid var(--g-border); }
.ops-out-label { font-size: 10px; color: var(--g-text-muted); margin: 4px 0 2px; }
.ops-pre { margin: 0; padding: 6px 8px; border-radius: 6px; background: #0f172a; color: #ffffff; font-size: 11.5px; line-height: 1.55; white-space: pre-wrap; word-break: break-word; max-height: 220px; overflow: auto; }
.ops-pre.err { background: #2a1215; color: #f85149; }
.ops-step-err { font-size: 11.5px; color: var(--g-text-danger); }
.ops-muted { font-size: 11.5px; color: var(--g-text-muted); margin-top: 6px; }

.ops-approval { margin-top: 8px; padding: 8px 10px; border: 1px solid #fde68a; border-radius: 8px; background: #fee2e2; }
.ops-approval-title { display: flex; align-items: center; gap: 6px; font-size: 11.5px; font-weight: 700; color: var(--g-text-danger); margin-bottom: 6px; }
.ops-approval-cmd { display: flex; align-items: center; gap: 6px; padding: 4px 6px; border-radius: 6px; background: #fff7ed; font-size: 11.5px; margin-bottom: 4px; overflow-wrap: anywhere; }
.ops-approval-actions { display: flex; gap: 6px; margin-top: 8px; }
.ops-pending-hint { padding: 6px 12px; font-size: 11.5px; color: var(--g-text-danger); background: #fee2e2; border-top: 1px solid var(--g-border); }

.ops-err { margin: 0 12px 6px; padding: 6px 10px; background: #fef2f2; color: var(--g-text-danger); border: 1px solid #fecaca; border-radius: 6px; font-size: 12px; }

.ops-input-row { display: flex; align-items: flex-end; gap: 8px; padding: 8px 12px; border-top: 1px solid var(--g-border); background: var(--g-surface-muted); }
.ops-input { flex: 1; resize: none; font-size: 12.5px; line-height: 1.5; padding: 6px 8px; border: 1px solid var(--g-border); border-radius: 8px; background: var(--g-surface); color: var(--g-text); font-family: inherit; }
.ops-input:focus { outline: none; border-color: #6366f1; box-shadow: 0 0 0 3px rgba(99,102,241,.15); }
</style>
