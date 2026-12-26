// 任务中心共享轮询状态（供右侧「工具」里的「任务执行日志」标签使用）
//
// 为什么独立成 store：右侧「工具」浮窗常驻挂载，需要持续感知任务中心是否有任务，
// 以便自动打开 / 移除「任务执行日志」标签并显示红点；轮询只在这里维护一份。
// 权限要求与后端一致：/api/tasks 挂 perm("appstore")，无权限时清空列表不轮询请求。
import { reactive } from 'vue'
import { tasksApi } from '../api'
import { auth, hasPerm } from './auth'

export const taskState = reactive({
  tasks: [],        // 任务列表（/api/tasks 返回顺序，最新在前）
  loaded: false,    // 是否已完成首次拉取
  unread: false,    // 新任务出现 / 任务状态变化后置位，查看任务日志标签后清除
})

let timer = null
let running = false
let prevStatus = {}   // task id -> status，用于检测新任务与状态变化

async function poll() {
  if (!auth.token || !hasPerm('appstore')) {
    taskState.tasks = []
    taskState.loaded = true
    prevStatus = {}
    return
  }
  try {
    const r = await tasksApi.list()
    const list = Array.isArray(r.tasks) ? r.tasks : []
    let changed = false
    const nextStatus = {}
    for (const t of list) {
      if (!t || !t.id) continue
      nextStatus[t.id] = t.status
      if (prevStatus[t.id] !== t.status) changed = true
    }
    // 首次拉取不标未读（避免一登录就亮红点）；之后新增任务或状态变化视为未读更新
    if (taskState.loaded && changed) taskState.unread = true
    prevStatus = nextStatus
    taskState.tasks = list
    taskState.loaded = true
  } catch (e) {
    // 轮询失败保留上次数据，等待下一次重试
  }
}

// 开始轮询（幂等）：ToolDock 挂载时调用
export function startTasksPolling() {
  if (running) return
  running = true
  poll()
  timer = setInterval(poll, 2000)
}

// 停止轮询：ToolDock 卸载（退出登录）时调用
export function stopTasksPolling() {
  running = false
  if (timer) {
    clearInterval(timer)
    timer = null
  }
}

// 用户已查看任务执行日志：清除未读红点（进行中任务的红点由 ToolDock 继续按运行态显示）
export function markTaskLogSeen() {
  taskState.unread = false
}
