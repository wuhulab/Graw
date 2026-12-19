/* sw.js — Graw 离线壳 Service Worker（尽力而为）

   策略：
     - 仅生产环境注册（见 src/main.js 的 setupServiceWorker），开发态不注册；
     - 导航请求 network-first，失败时回退缓存的 index.html（离线壳）；
     - 只有 /assets/ 下的构建产物（文件名带内容哈希、不会原地变化）才缓存，
       采用 cache-first；换版本后旧缓存由新版缓存名清理；
     - /api/*、跨源、非 GET，以及其它路径（/src、/@vite、/node_modules、/sw.js 等）
       一律不拦截，避免缓存旧模块导致样式丢失或 HMR 失效。 */
const CACHE = 'graw-shell-v2'
const SHELL = '/index.html'

self.addEventListener('install', () => {
  self.skipWaiting()
})

self.addEventListener('activate', (e) => {
  e.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim())
  )
})

self.addEventListener('fetch', (e) => {
  const req = e.request
  // API、跨源、非 GET 一律网络直连
  if (req.method !== 'GET') return
  const url = new URL(req.url)
  if (url.origin !== location.origin) return
  if (url.pathname.startsWith('/api/')) return

  // 页面导航：network-first，断网时回退上一次缓存的 index.html
  if (req.mode === 'navigate') {
    e.respondWith(
      fetch(req)
        .then((res) => {
          if (res && res.ok) {
            const copy = res.clone()
            caches.open(CACHE).then((c) => c.put(SHELL, copy)).catch(() => {})
          }
          return res
        })
        .catch(async () => (await caches.match(SHELL)) || Response.error())
    )
    return
  }

  // 仅缓存带哈希的构建产物；其它同源 GET 不拦截
  if (!url.pathname.startsWith('/assets/')) return
  e.respondWith(
    caches.match(req).then((cached) => {
      if (cached) return cached
      return fetch(req).then((res) => {
        if (res && res.ok) {
          const copy = res.clone()
          caches.open(CACHE).then((c) => c.put(req, copy)).catch(() => {})
        }
        return res
      })
    })
  )
})
