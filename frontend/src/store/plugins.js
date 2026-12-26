/*
  插件模块状态（面板插件化功能门控）
  ==========================================================
  背景：frp / vpn / netmap / ai / foxcode 模块已从面板内核拆分为应用商店「插件专区」的
  面板插件（kind=panel）。后端通过 /api/plugins/enabled 返回当前已启用的模块 key，
  前端据此决定是否展示对应快捷方式入口（真正权限边界仍在后端路由门控）。

  用法：
    - App.vue 在登录/刷新时调用 loadPluginModules(true) 拉取最新列表；
    - visibleShortcuts 过滤 s.plugin 不在列表中的入口；
    - 应用商店插件专区安装/卸载/启停插件后再次调用 loadPluginModules(true) 即时生效。
*/
import { reactive } from 'vue'
import { pluginApi } from '../api'

export const pluginState = reactive({
  modules: [],      // 已启用的面板插件模块 key 列表，如 ['frp', 'vpn']
  loaded: false,    // 是否已完成至少一次拉取
  loading: false,   // 请求中标记（避免并发重复请求）
  error: '',        // 最近一次错误信息（UI 可按需展示）
})

/**
 * 拉取当前已启用的面板插件模块列表。
 * 插件总开关关闭或接口不存在（404）时按「无任何面板插件」处理，不阻塞登录流程。
 * @param {boolean} force 为 true 时忽略缓存强制重新拉取
 * @returns {Promise<string[]>} 已启用模块 key 列表
 */
export async function loadPluginModules(force = false) {
  if (pluginState.loading) return pluginState.modules
  if (pluginState.loaded && !force) return pluginState.modules
  pluginState.loading = true
  try {
    const r = await pluginApi.enabled()
    pluginState.modules = Array.isArray(r?.modules) ? r.modules : []
    pluginState.error = ''
  } catch (e) {
    // 404 = 插件功能总开关关闭；其它异常也降级为空列表，避免影响面板正常使用
    pluginState.modules = []
    pluginState.error = e?.response?.data?.detail || ''
  } finally {
    pluginState.loaded = true
    pluginState.loading = false
  }
  return pluginState.modules
}

/** 判断某个面板插件模块是否已启用 */
export function isPluginModuleEnabled(module) {
  return pluginState.modules.includes(module)
}

/** 退出登录时重置，避免下一个账号短暂看到上一个账号的插件入口 */
export function resetPluginModules() {
  pluginState.modules = []
  pluginState.loaded = false
  pluginState.loading = false
  pluginState.error = ''
}
