<!--
  SshKeyGenWindow.vue — SSH 密钥对生成表单（独立窗口）
  ==========================================================
  业务作用：原内嵌于 SSHKeysWindow 的「生成密钥对」modal 独立为桌面窗口，
  避免误触灰色遮罩丢失已填的名称/算法/注释。
  默认使用抗量子混合算法 ML-DSA-44 + Ed25519；若选择 Ed25519 / RSA 等经典算法，
  会展示安全警告并在生成前弹出二次确认。
  后端模块：/api/sshkeys 的 create。保存成功后 bumpForm('sshkeys') + emit('close')。
-->
<template>
  <div class="gen-key-window">
    <div v-if="error" class="error-box">{{ error }}</div>

    <label class="ui-field">
      <span class="ui-label">密钥名称</span>
      <input class="ui-input" v-model.trim="form.name" maxlength="128" placeholder="如：个人笔记本" />
    </label>

    <label class="ui-field">
      <span class="ui-label">加密算法</span>
      <select class="ui-select" v-model="form.key_type">
        <option value="ml-dsa-44-ed25519">ML-DSA-44 + Ed25519（抗量子混合，推荐）</option>
        <option value="ml-dsa-44">ML-DSA-44（抗量子）</option>
        <option value="ml-dsa-65">ML-DSA-65（抗量子）</option>
        <option value="ml-dsa-87">ML-DSA-87（抗量子）</option>
        <option value="ed25519">Ed25519（不安全）</option>
        <option value="rsa">RSA（3072，不安全）</option>
        <option value="ecdsa">ECDSA（不安全）</option>
      </select>
    </label>

    <!-- 经典算法安全警告（选中 Ed25519 / RSA 等非抗量子算法时展示） -->
    <div v-if="isLegacy" class="security-warning">
      <AlertTriangle :size="16" />
      <span>此算法不可安全，建议不要使用</span>
    </div>
    <div class="pq-hint">
      SSH 连接已强制启用抗量子混合密钥交换（mlkem768x25519-sha256 / sntrup761x25519-sha512 等）。
    </div>

    <label class="ui-field">
      <span class="ui-label">注释（可选）</span>
      <input class="ui-input" v-model.trim="form.comment" placeholder="user@host" />
    </label>

    <div class="ui-actions">
      <button class="ui-btn" :disabled="saving" @click="emit('close')">取消</button>
      <button class="ui-btn primary" :disabled="saving" @click="create">{{ saving ? '生成中…' : '生成密钥对' }}</button>
    </div>

    <!-- 使用经典算法时的安全警告弹窗 -->
    <div v-if="warnOpen" class="ui-modal-overlay" @click.self="cancelWarning">
      <div class="ui-modal">
        <h3><AlertTriangle :size="18" style="color:var(--g-text-danger);" /> 安全警告</h3>
        <p class="warn-text">此算法不可安全，建议不要使用</p>
        <p class="warn-sub">
          当前选择的算法「{{ legacyLabel }}」不具备抗量子能力，存在被量子计算攻击的风险。
          建议改用 ML-DSA-44 + Ed25519 等抗量子密钥算法。
        </p>
        <div class="ui-actions">
          <button class="ui-btn" @click="cancelWarning">取消</button>
          <button class="ui-btn danger" @click="confirmWarning">仍要继续</button>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed } from 'vue'
import { AlertTriangle } from 'lucide-vue-next'
import { sshkeysApi } from '../../api'
import { bumpForm } from '../../store/formBus'

const emit = defineEmits(['close'])
const saving = ref(false)
const error = ref('')
// 默认使用抗量子混合算法（ML-DSA-44 + Ed25519）
const form = reactive({ name: '', key_type: 'ml-dsa-44-ed25519', comment: '' })

const LEGACY_TYPES = ['ed25519', 'rsa', 'ecdsa']
const LEGACY_LABELS = { ed25519: 'Ed25519', rsa: 'RSA', ecdsa: 'ECDSA' }
const isLegacy = computed(() => LEGACY_TYPES.includes(form.key_type))
const legacyLabel = computed(() => LEGACY_LABELS[form.key_type] || form.key_type)

// 经典算法需要先弹安全警告确认，确认后再真正生成
const warnOpen = ref(false)
let pendingCreate = false

function create() {
  if (saving.value) return   // 防重复生成
  if (isLegacy.value) {
    pendingCreate = true
    warnOpen.value = true
    return
  }
  doCreate()
}

function cancelWarning() {
  warnOpen.value = false
  pendingCreate = false
}

function confirmWarning() {
  warnOpen.value = false
  if (pendingCreate) {
    pendingCreate = false
    doCreate()
  }
}

async function doCreate() {
  if (saving.value) return
  saving.value = true
  error.value = ''
  try {
    await sshkeysApi.create({
      name: form.name.trim(),
      key_type: form.key_type,
      comment: form.comment.trim()
    })
    bumpForm('sshkeys')
    emit('close')
  } catch (e) {
    error.value = e.response?.data?.detail || e.message
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.gen-key-window { padding: 14px; }
.error-box { color: var(--g-text-danger); font-size: 12.5px; background: #fef2f2; border: 1px solid #fecaca; border-radius: 8px; padding: 8px 10px; margin-bottom: 10px; word-break: break-all; }
.security-warning {
  display: flex; align-items: center; gap: 6px;
  color: var(--g-text-danger); font-size: 12.5px; font-weight: 600;
  background: #fee2e2; border: 1px solid #fcd34d; border-radius: 8px;
  padding: 8px 10px; margin-bottom: 8px;
}
.pq-hint { font-size: 11px; color: var(--g-text-muted); line-height: 1.6; margin-bottom: 10px; }
.warn-text { color: var(--g-text-danger); font-size: 14px; font-weight: 600; margin: 0 0 8px; }
.warn-sub { color: var(--g-text-muted); font-size: 12.5px; line-height: 1.7; margin: 0; }
</style>
