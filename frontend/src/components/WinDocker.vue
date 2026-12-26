<!--
  WinDocker.vue — Docker 容器管理窗口
  作用：列出本机 Docker 容器（含已停止），展示 ID / 名称 / 镜像 / 运行状态，
        支持启动、停止、重启、删除；工具栏同时展示容器数与镜像数概览。
  数据：列表由 /api/docker/containers?all=true 返回，镜像数来自 /api/docker/info；
        Docker 引擎不可用时统一提示「Docker 不可用」，不抛未捕获异常。
  打开方式：由桌面 / 任务栏按需打开的功能窗口。
-->
<template>
  <div class="docker-wrap">
    <div class="docker-toolbar">
      <button class="win7-btn2" @click="loadContainers">刷新</button>
      <span class="docker-stats">容器: {{ containers.length }} | 镜像: {{ imageCount }}</span>
    </div>
    <div class="docker-table-wrap">
      <!-- 容器列表：启动/停止按钮按运行状态互斥禁用 -->
      <table class="docker-table">
        <thead>
          <tr>
            <th>ID</th>
            <th>名称</th>
            <th>镜像</th>
            <th>状态</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="c in containers" :key="c.id">
            <td>{{ c.id }}</td>
            <td>{{ c.name }}</td>
            <td>{{ c.image }}</td>
            <td>
              <span class="status-badge" :class="c.state === 'running' ? 'green' : 'red'">{{ c.status }}</span>
            </td>
            <td>
              <button class="win7-btn2" :disabled="c.state === 'running'" @click="startC(c.id)">启动</button>
              <button class="win7-btn2" :disabled="c.state !== 'running'" @click="stopC(c.id)">停止</button>
              <button class="win7-btn2" @click="restartC(c.id)">重启</button>
              <button class="win7-btn2 danger" @click="removeC(c.id)">删除</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="error" class="docker-error">{{ error }}</div>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'   // Vue 响应式与生命周期

const containers = ref([])   // 容器列表（含已停止，来自后端全部容器）
const imageCount = ref(0)    // 镜像数量（工具栏概览展示）
const error = ref('')        // 加载失败提示（Docker 不可用）

// 拉取容器列表与镜像数；任一接口失败都归为「Docker 不可用」
async function loadContainers() {
  error.value = ''
  try {
    const r = await fetch('/api/docker/containers?all=true')
    if (!r.ok) { error.value = 'Docker 不可用'; return }   // 接口异常即判定引擎不可用，不继续解析
    containers.value = await r.json()
    const ir = await fetch('/api/docker/info')
    if (ir.ok) {
      const info = await ir.json()
      imageCount.value = info.images
    }
  } catch (e) { error.value = 'Docker 不可用' }   // 网络/连接异常同样按不可用处理
}
// 启动容器
async function startC(id) {
  await fetch(`/api/docker/containers/${id}/start`, { method: 'POST' })
  await loadContainers()   // 操作后刷新列表，反映最新运行状态
}
// 停止容器
async function stopC(id) {
  await fetch(`/api/docker/containers/${id}/stop`, { method: 'POST' })
  await loadContainers()
}
// 重启容器
async function restartC(id) {
  await fetch(`/api/docker/containers/${id}/restart`, { method: 'POST' })
  await loadContainers()
}
// 删除容器（不可逆，需谨慎）
async function removeC(id) {
  await fetch(`/api/docker/containers/${id}`, { method: 'DELETE' })
  await loadContainers()
}

onMounted(loadContainers)   // 打开窗口即加载一次容器列表
</script>

<style scoped>
.docker-wrap { height: 100%; display: flex; flex-direction: column; background: var(--g-surface); }
.docker-toolbar {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 12px;
  background: var(--g-surface-soft);
  border-bottom: 1px solid var(--g-border-soft);
}
.docker-stats {
  font-size: 12px;
  color: var(--g-text-muted);
}
.docker-table-wrap { flex: 1; overflow: auto; }
.docker-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 12px;
}
.docker-table th, .docker-table td {
  text-align: left;
  padding: 8px 10px;
  border-bottom: 1px solid var(--g-border-soft);
}
.docker-table th {
  background: var(--g-surface-soft);
  font-weight: 600;
  color: var(--g-text);
  position: sticky;
  top: 0;
  z-index: 1;
}
.docker-table tr:hover td { background: var(--g-surface-soft); }
.status-badge {
  padding: 2px 10px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
}
.status-badge.green { background: rgba(40, 200, 64, 0.15); color: var(--g-text-success); }
.status-badge.red { background: rgba(255, 59, 48, 0.15); color: var(--g-text-danger); }
.docker-error {
  color: var(--g-text-danger);
  padding: 20px;
  text-align: center;
  font-size: 13px;
}
.win7-btn2 {
  border: 1px solid var(--g-border);
  border-radius: 8px;
  background: var(--g-surface);
  color: var(--g-text);
  padding: 4px 12px;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  margin-right: 4px;
}
.win7-btn2:hover { background: var(--g-surface-soft); }
.win7-btn2:active { background: var(--g-surface-hover); }
.win7-btn2:disabled { opacity: 0.5; cursor: default; }
.win7-btn2.danger {
  background: #ff3b30;
  color: #fff;
  border-color: transparent;
}
.win7-btn2.danger:hover { background: #e0342a; }
</style>
