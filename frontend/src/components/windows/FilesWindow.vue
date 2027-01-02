<!--
  文件管理器窗口（后端 /api/files 模块）
  作用：浏览/上传/下载/编辑/压缩/解压/改权限/复制/重命名/删除服务器文件，支持拖拽上传与右键菜单。
  后端模块：/api/files（list/read/write/delete/mkdir/rename/chmod/copy/compress/extract/upload/download）。
  关键状态：items（当前目录条目）、parent（上级目录）、path（当前路径）、uploadingFiles（批量上传进度）、
            contextMenu（右键菜单）、selected（多选选中集）、共享剪贴板（store/fileClipboard，跨窗口复制/粘贴）。
  界面样式：settings.filesStyle 控制两套风格（同一份状态与操作逻辑）——
            style1 = 原有工具栏 + 表格（默认，保持现有风格）；
            style2 = 侧边栏 + 面包屑胶囊 + 图标网格/列表 + 大号空状态（参照 GNOME Files 风格），
                     通过 window 内样式切换胶囊或侧栏底部切换，偏好存 localStorage。
  打开方式：桌面「文件」卡片；双击图片/视频走 MediaWindow，文本文件走 EditorWindow，右键可开终端。
  快捷键：Ctrl+C 复制选中 / Ctrl+V 粘贴到当前目录 / Delete 删除选中（类 Windows）。
  下载必须带 Bearer 头（window.open 无法携带），故用 fetch+blob 触发下载（见 download）。
-->
<template>
  <div class="files-root" :class="{ 'is-style2': isStyle2 }" @click="onRootClick"
    @dragover.prevent="onDragOver"
    @dragenter.prevent="onDragOver"
    @dragleave.prevent="onDragLeave"
    @drop.prevent="onDrop"
    @contextmenu.prevent="onBlankContextMenu">
    <!-- ========== 样式1：原有工具栏 + 表格（保持现有风格） ========== -->
    <template v-if="!isStyle2">
    <div class="toolbar">
      <button class="btn" @click="goUp" :disabled="!parent"><ArrowUp :size="14" /> {{ $t('files.parent') }}</button>
      <button class="btn" @click="refresh">{{ $t('files.refresh') }}</button>
      <input type="text" v-model="pathInput" @keyup.enter="go" />
      <div style="position:relative;">
        <button class="btn" @click.stop="newMenuOpen = !newMenuOpen">{{ $t('files.new') }}</button>
        <div v-if="newMenuOpen" style="position:absolute; top:100%; left:0; margin-top:4px; background:var(--g-surface); border:1px solid var(--g-border); border-radius:8px; box-shadow:0 8px 24px rgba(0,0,0,0.12); z-index:100; min-width:120px;">
          <div class="menu-item" @click="createFolder">{{ $t('files.newFolder') }}</div>
          <div class="menu-item" @click="createFile">{{ $t('files.newFile') }}</div>
        </div>
      </div>
      <label class="btn" style="cursor:pointer;">
        <input type="file" style="display:none;" @change="onUpload" />
        <Upload :size="14" /> {{ $t('files.upload') }}
      </label>
      <button class="btn" @click.stop="openFavorites"><Star :size="14" /> {{ $t('files.p1.favorites') }}</button>
      <button class="btn" @click.stop="openTransfers"><ArrowDownUp :size="14" /> {{ $t('files.p1.transfers') }}</button>
      <!-- 剪贴板状态提示：已复制内容后可在任意文件管理窗口「粘贴」（跨窗口共享） -->
      <span v-if="fileClipboard.items.length" class="clip-chip">
        <Clipboard :size="13" /> {{ $t('files.clipboardHas', { n: fileClipboard.items.length }) }}
        <span class="clip-clear" @click="clearClipboard">&times;</span>
      </span>
      <!-- 样式切换：样式1（现有风格）/ 样式2（参照 GNOME Files 风格） -->
      <div class="style-switch" @click.stop>
        <button :class="{ active: !isStyle2 }" @click="settings.filesStyle = 'style1'">{{ $t('files.s2.style1') }}</button>
        <button :class="{ active: isStyle2 }" @click="settings.filesStyle = 'style2'">{{ $t('files.s2.style2') }}</button>
      </div>
    </div>
    <!-- 批量上传进度条 -->
    <div v-if="uploadingFiles.length > 0" class="upload-progress">
      <span>{{ $t('files.uploading', { current: uploadIdx + 1, total: uploadingFiles.length }) }}</span>
      <div class="progress-bar"><div class="progress-fill" :style="{ width: ((uploadIdx / uploadingFiles.length) * 100) + '%' }"></div></div>
    </div>
    <div style="flex:1; overflow:auto;" @scroll="closeMenus">
      <table class="dt">
        <thead>
          <tr>
            <th>{{ $t('files.name') }}</th>
            <th style="width:120px;">{{ $t('files.size') }}</th>
            <th style="width:160px;">{{ $t('files.modified') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(it, idx) in items" :key="it.path"
            :class="{ selected: isSelected(it.path) }"
            @click.stop="selectItem(it, idx, $event)"
            @dblclick="openItem(it)"
            @contextmenu.prevent.stop="onContextMenu($event, it)">
            <td>
               <span style="margin-right:4px;"><component :is="it.is_dir ? Folder : (isImage(it.name) ? ImageIcon : isVideo(it.name) ? Film : FileText)" :size="14" /></span>{{ it.name }}
            </td>
            <td>{{ it.is_dir ? '-' : formatBytes(it.size) }}</td>
            <td>{{ it.modified ? formatTime(it.modified) : '-' }}</td>
          </tr>
          <tr v-if="!items.length">
            <td colspan="3"><div class="empty">{{ $t('files.emptyDir') }}</div></td>
          </tr>
        </tbody>
      </table>
    </div>
    </template>

    <!-- ========== 样式2：GNOME Files 风格（侧边栏 + 面包屑 + 图标网格/空状态） ========== -->
    <template v-else>
      <div class="f2-shell">
        <!-- 左侧栏：主文件夹 / 最近 / 收藏 / 网络 / 回收站 + 常用目录 -->
        <aside v-if="!f2SideCollapsed" class="f2-side">
          <div class="f2-side-head">
            <span class="f2-side-title">{{ $t('files.s2.appTitle') }}</span>
            <div class="f2-side-head-actions">
              <button class="f2-iconbtn" :title="$t('files.s2.search')" @click.stop="toggleSearch"><Search :size="17" /></button>
              <button class="f2-iconbtn" :title="$t('files.s2.toggleSidebar')" @click.stop="f2SideCollapsed = true"><Menu :size="17" /></button>
            </div>
          </div>
          <nav class="f2-nav">
            <button class="f2-nav-item" :class="{ active: activeNav === 'home' }" @click.stop="goHome">
              <Home :size="16" /><span>{{ $t('files.s2.home') }}</span>
            </button>
            <button class="f2-nav-item" :class="{ active: activeNav === 'recent' }" @click.stop="goRecent">
              <Clock :size="16" /><span>{{ $t('files.s2.recent') }}</span>
            </button>
            <button class="f2-nav-item" @click.stop="menuOpenFavorites">
              <Star :size="16" /><span>{{ $t('files.p1.favorites') }}</span>
            </button>
            <button class="f2-nav-item" @click.stop="emit('openNetStorage')">
              <Network :size="16" /><span>{{ $t('files.s2.network') }}</span>
            </button>
            <button class="f2-nav-item" @click.stop="emit('openRecycle')">
              <Trash2 :size="16" /><span>{{ $t('files.s2.trash') }}</span>
            </button>
            <div class="f2-nav-sep"></div>
            <button v-for="q in quickList" :key="q.key" class="f2-nav-item" :class="{ active: activeNav === q.key }" @click.stop="goQuick(q.key)">
              <component :is="q.icon" :size="16" /><span>{{ $t(q.label) }}</span>
            </button>
          </nav>
          <div class="f2-side-foot">
            <div class="f2-style-switch" @click.stop>
              <button :class="{ active: !isStyle2 }" @click="settings.filesStyle = 'style1'">{{ $t('files.s2.style1') }}</button>
              <button :class="{ active: isStyle2 }" @click="settings.filesStyle = 'style2'">{{ $t('files.s2.style2') }}</button>
            </div>
          </div>
        </aside>
        <div class="f2-main">
          <!-- 顶栏：后退 / 前进 + 面包屑胶囊 + 右侧操作 -->
          <header class="f2-topbar">
            <button v-if="f2SideCollapsed" class="f2-iconbtn" :title="$t('files.s2.toggleSidebar')" @click.stop="f2SideCollapsed = false"><Menu :size="18" /></button>
            <button class="f2-iconbtn" :disabled="navIdx <= 0" @click.stop="goBack"><ChevronLeft :size="18" /></button>
            <button class="f2-iconbtn" :disabled="navIdx >= navStack.length - 1" @click.stop="goForward"><ChevronRight :size="18" /></button>
            <!-- 搜索框（点击侧栏放大镜后替换面包屑） -->
            <div v-if="f2SearchOpen" class="f2-searchpill">
              <Search :size="15" />
              <input ref="f2SearchInput" v-model="f2Search" :placeholder="$t('files.s2.searchPlaceholder')" @keydown.esc.stop="closeSearch" />
              <button class="f2-iconbtn tiny" @click.stop="closeSearch"><X :size="14" /></button>
            </div>
            <!-- 面包屑路径胶囊 -->
            <div v-else class="f2-crumb">
              <button class="f2-crumb-home" :title="$t('files.s2.home')" @click.stop="goHome"><Home :size="15" /></button>
              <template v-for="(c, i) in f2Crumbs" :key="i">
                <span v-if="i > 0" class="f2-crumb-sep">/</span>
                <button class="f2-crumb-seg" :class="{ current: i === f2Crumbs.length - 1 }" :disabled="c.path == null" @click.stop="c.path != null && load(c.path)">{{ c.label }}</button>
              </template>
            </div>
            <div class="f2-top-actions">
              <div class="f2-menu-wrap">
                <button class="f2-iconbtn" :title="$t('files.s2.more')" @click.stop="toggleMoreMenu"><MoreVertical :size="17" /></button>
                <div v-if="f2MoreOpen" class="f2-dropdown right">
                  <div class="f2-menu-item" @click.stop="createFile"><FileText :size="14" /> {{ $t('files.newFile') }}</div>
                  <label class="f2-menu-item" @click.stop>
                    <input type="file" style="display:none;" @change="onUpload" />
                    <Upload :size="14" /> {{ $t('files.upload') }}
                  </label>
                  <div class="f2-menu-item" @click.stop="menuRefresh"><RefreshCw :size="14" /> {{ $t('files.refresh') }}</div>
                  <div class="f2-menu-item" @click.stop="menuOpenFavorites"><Star :size="14" /> {{ $t('files.p1.favorites') }}</div>
                  <div class="f2-menu-item" @click.stop="menuOpenTransfers"><ArrowDownUp :size="14" /> {{ $t('files.p1.transfers') }}</div>
                  <div class="f2-menu-item" @click.stop="menuOpenTerminal"><Terminal :size="14" /> {{ $t('files.openTerminal') }}</div>
                </div>
              </div>
              <button class="f2-iconbtn" :title="$t('files.newFolder')" @click.stop="createFolder"><FolderPlus :size="17" /></button>
              <button class="f2-iconbtn" :title="$t('files.s2.viewToggle')" @click.stop="toggleView">
                <component :is="f2View === 'grid' ? List : LayoutGrid" :size="17" />
              </button>
              <div class="f2-menu-wrap">
                <button class="f2-iconbtn" :title="$t('files.s2.sort')" @click.stop="toggleSortMenu"><ChevronDown :size="17" /></button>
                <div v-if="f2SortOpen" class="f2-dropdown right">
                  <div class="f2-menu-item" :class="{ active: f2Sort === 'name' }" @click.stop="setSort('name')">{{ $t('files.s2.sortName') }}</div>
                  <div class="f2-menu-item" :class="{ active: f2Sort === 'size' }" @click.stop="setSort('size')">{{ $t('files.s2.sortSize') }}</div>
                  <div class="f2-menu-item" :class="{ active: f2Sort === 'modified' }" @click.stop="setSort('modified')">{{ $t('files.s2.sortModified') }}</div>
                </div>
              </div>
            </div>
          </header>
          <!-- 批量上传进度条（样式2） -->
          <div v-if="uploadingFiles.length > 0" class="upload-progress f2-upload">
            <span>{{ $t('files.uploading', { current: uploadIdx + 1, total: uploadingFiles.length }) }}</span>
            <div class="progress-bar"><div class="progress-fill" :style="{ width: ((uploadIdx / uploadingFiles.length) * 100) + '%' }"></div></div>
          </div>
          <div class="f2-body" @scroll="closeMenus">
            <!-- 最近访问 -->
            <template v-if="recentView">
              <div class="f2-section-title">{{ $t('files.s2.recent') }}</div>
              <div v-if="!f2Recent.length" class="f2-empty small">
                <Clock :size="64" :stroke-width="1.3" class="f2-empty-icon" />
                <div class="f2-empty-text">{{ $t('files.s2.noRecent') }}</div>
              </div>
              <div v-else class="f2-recent-list">
                <button v-for="p in f2Recent" :key="p" class="f2-recent-item" @click.stop="load(p)">
                  <Clock :size="15" /><span class="f2-recent-path">{{ p }}</span>
                </button>
              </div>
            </template>
            <!-- 空状态：大号文件夹图标 + 「文件夹为空」 -->
            <div v-else-if="!f2Items.length" class="f2-empty">
              <Folder :size="120" :stroke-width="1.2" class="f2-empty-icon" />
              <div class="f2-empty-text">{{ f2Searching ? $t('files.s2.noMatch') : $t('files.s2.emptyFolder') }}</div>
            </div>
            <!-- 图标网格视图 -->
            <div v-else-if="f2View === 'grid'" class="f2-grid">
              <div v-for="it in f2Items" :key="it.path" class="f2-item" :class="{ selected: isSelected(it.path) }"
                @click.stop="onF2ItemClick(it, $event)"
                @dblclick="openItem(it)"
                @contextmenu.prevent.stop="onContextMenu($event, it)">
                <component :is="itemIcon(it)" :size="46" :stroke-width="1.3" class="f2-item-icon" />
                <span class="f2-item-name" :title="it.name">{{ it.name }}</span>
              </div>
            </div>
            <!-- 列表视图 -->
            <div v-else class="f2-list">
              <div class="f2-list-head">
                <span class="col-name">{{ $t('files.name') }}</span>
                <span class="col-size">{{ $t('files.size') }}</span>
                <span class="col-mod">{{ $t('files.modified') }}</span>
              </div>
              <div v-for="it in f2Items" :key="it.path" class="f2-row" :class="{ selected: isSelected(it.path) }"
                @click.stop="onF2ItemClick(it, $event)"
                @dblclick="openItem(it)"
                @contextmenu.prevent.stop="onContextMenu($event, it)">
                <span class="col-name"><component :is="itemIcon(it)" :size="16" /><span class="f2-row-name" :title="it.name">{{ it.name }}</span></span>
                <span class="col-size">{{ it.is_dir ? '-' : formatBytes(it.size) }}</span>
                <span class="col-mod">{{ it.modified ? formatTime(it.modified) : '-' }}</span>
              </div>
            </div>
          </div>
        </div>
      </div>
    </template>

    <!-- 拖拽上传提示遮罩（两种样式共用） -->
    <div v-if="dragOver" class="drag-overlay">
      <div class="drag-inner">
        <Upload :size="48" />
        <div class="drag-text">{{ $t('files.dropUpload', { path }) }}</div>
      </div>
    </div>
    <!-- 右键菜单：行条目时展示条目操作；空白处展示目录操作 -->
    <Teleport to="body">
      <div v-if="contextMenu.show" ref="ctxMenuEl" class="context-menu" :style="{ left: contextMenu.x + 'px', top: contextMenu.y + 'px' }" @click.stop @contextmenu.prevent.stop>
        <template v-if="contextMenu.item">
          <div class="menu-item" @click="menuEdit">{{ $t('files.openEdit') }}</div>
          <div class="menu-item" @click="menuRename">{{ $t('files.rename') }}</div>
          <div class="menu-item" @click="menuMove">{{ $t('files.p1.moveTo') }}</div>
          <div class="menu-item" @click="menuHash">{{ $t('files.p1.hash') }}</div>
          <div class="menu-item" @click="menuNote">{{ $t('files.p1.note') }}</div>
          <div class="menu-item" @click="menuFavorite">{{ $t('files.p1.addFavorite') }}</div>
          <div class="menu-item" @click="menuDelete">{{ $t('files.delete') }}</div>
          <div class="menu-item" @click="menuCopy">{{ $t('files.copy') }}</div>
          <!-- 右键目录条目时提供「粘贴到此处」（Windows 行为） -->
          <div class="menu-item" v-if="fileClipboard.items.length && contextMenu.item.is_dir" @click="menuPasteIntoFolder">{{ $t('files.pasteInto') }}</div>
          <div class="menu-item" @click="menuCompress">{{ $t('files.compress') }}</div>
          <div class="menu-item" @click="menuExtract" v-if="isArchive(contextMenu.item?.name)">{{ $t('files.extract') }}</div>
          <div class="menu-item" @click="menuChmod">{{ $t('files.permissions') }}</div>
          <div class="menu-item" @click="menuDownload">{{ $t('files.download') }}</div>
          <div class="menu-item" @click="menuOpenTerminal">{{ $t('files.openTerminal') }}</div>
        </template>
        <template v-else>
          <div class="menu-item" @click="menuPaste" :class="{ disabled: !fileClipboard.items.length }">{{ $t('files.paste') }}</div>
          <div class="menu-item" @click="createFolder">{{ $t('files.newFolder') }}</div>
          <div class="menu-item" @click="createFile">{{ $t('files.newFile') }}</div>
          <div class="menu-item" @click="menuSelectAll">{{ $t('files.selectAll') }}</div>
          <div class="menu-item" @click="refresh">{{ $t('files.refresh') }}</div>
          <div class="menu-item" @click="menuOpenTerminal">{{ $t('files.openTerminal') }}</div>
        </template>
      </div>
    </Teleport>

    <!-- 收藏夹 -->
    <div v-if="favOpen" class="file-mask" @click.self="favOpen = false">
      <div class="file-dialog">
        <div class="file-dialog-title">{{ $t('files.p1.favorites') }}</div>
        <div class="file-dialog-body">
          <div v-for="f in favorites" :key="f.id" class="fav-row">
            <button class="fav-name" @click="gotoFavorite(f)">{{ f.name }}</button>
            <span class="fav-path mono">{{ f.path }}</span>
            <button class="btn sm" @click="removeFavorite(f)">{{ $t('common.delete') }}</button>
          </div>
          <div v-if="!favorites.length" class="file-muted">{{ $t('files.p1.noFavorites') }}</div>
        </div>
        <div class="file-dialog-foot">
          <button class="btn" @click="addCurrentFavorite">{{ $t('files.p1.addCurrent') }}</button>
          <button class="btn" @click="favOpen = false">{{ $t('common.close') }}</button>
        </div>
      </div>
    </div>

    <!-- 传输记录 -->
    <div v-if="transfersOpen" class="file-mask" @click.self="transfersOpen = false">
      <div class="file-dialog wide">
        <div class="file-dialog-title">{{ $t('files.p1.transfers') }}</div>
        <div class="file-dialog-body">
          <table class="file-table">
            <thead><tr><th>{{ $t('files.p1.direction') }}</th><th>{{ $t('files.name') }}</th><th>{{ $t('files.size') }}</th><th>{{ $t('files.modified') }}</th></tr></thead>
            <tbody>
              <tr v-for="(t, i) in transfers" :key="i">
                <td>{{ t.direction === 'upload' ? $t('files.p1.upload') : $t('files.p1.download') }}</td>
                <td class="mono">{{ t.path }}</td><td>{{ formatBytes(t.size) }}</td><td>{{ t.time }}</td>
              </tr>
              <tr v-if="!transfers.length"><td colspan="4" class="file-muted">{{ $t('files.p1.noTransfers') }}</td></tr>
            </tbody>
          </table>
        </div>
        <div class="file-dialog-foot"><button class="btn" @click="transfersOpen = false">{{ $t('common.close') }}</button></div>
      </div>
    </div>

    <!-- 移动 -->
    <div v-if="moveDialog.show" class="file-mask" @click.self="moveDialog.show = false">
      <div class="file-dialog">
        <div class="file-dialog-title">{{ $t('files.p1.moveTo') }}</div>
        <div class="file-dialog-body">
          <div class="file-muted mono">{{ moveDialog.src }}</div>
          <input v-model.trim="moveDialog.dst" class="file-input" :placeholder="$t('files.p1.movePlaceholder')" />
        </div>
        <div class="file-dialog-foot">
          <button class="btn" @click="moveDialog.show = false">{{ $t('common.cancel') }}</button>
          <button class="btn primary" :disabled="!moveDialog.dst" @click="doMove">{{ $t('common.confirm') }}</button>
        </div>
      </div>
    </div>

    <!-- 哈希 -->
    <div v-if="hashDialog.show" class="file-mask" @click.self="hashDialog.show = false">
      <div class="file-dialog">
        <div class="file-dialog-title">{{ $t('files.p1.hash') }}</div>
        <div class="file-dialog-body">
          <div class="file-muted mono">{{ hashDialog.path }}</div>
          <select v-model="hashDialog.algo" class="file-input" @change="runHash">
            <option value="sha256">SHA256</option>
            <option value="sha1">SHA1</option>
            <option value="md5">MD5</option>
          </select>
          <div v-if="hashDialog.busy" class="file-muted">{{ $t('common.loading') }}</div>
          <div v-else-if="hashDialog.result" class="hash-result mono">{{ hashDialog.result }}</div>
          <div v-if="hashDialog.err" class="file-err">{{ hashDialog.err }}</div>
        </div>
        <div class="file-dialog-foot"><button class="btn" @click="hashDialog.show = false">{{ $t('common.close') }}</button></div>
      </div>
    </div>

    <!-- 备注 -->
    <div v-if="noteDialog.show" class="file-mask" @click.self="noteDialog.show = false">
      <div class="file-dialog">
        <div class="file-dialog-title">{{ $t('files.p1.note') }}</div>
        <div class="file-dialog-body">
          <div class="file-muted mono">{{ noteDialog.path }}</div>
          <textarea v-model="noteDialog.note" class="file-input" rows="5" :placeholder="$t('files.p1.notePlaceholder')" />
        </div>
        <div class="file-dialog-foot">
          <button class="btn" @click="noteDialog.show = false">{{ $t('common.cancel') }}</button>
          <button class="btn primary" :disabled="noteDialog.busy" @click="saveNote">{{ noteDialog.busy ? $t('common.saving') : $t('common.save') }}</button>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup>
// 响应式状态与生命周期钩子
import { ref, computed, onMounted, onUnmounted, nextTick, watch } from 'vue'
// 国际化
import { useI18n } from 'vue-i18n'
// 文件管理 API 与字节格式化工具
import { filesApi, formatBytes } from '../../api'
// 统一的后端错误消息提取（读取 detail 或 i18n 兜底）
import { getApiErrorMessage } from '../../utils/apiErrors'
// 登录态 store：下载接口需带 Bearer token
import { auth } from '../../store/auth'
// 共享剪贴板 store：复制/粘贴跨文件管理窗口生效（类 Windows）
import { fileClipboard, setClipboard, clearClipboard } from '../../store/fileClipboard'
// 本机偏好：文件管理窗口样式（style1=现有风格 / style2=GNOME Files 风格）
import { settings } from '../../store/settings'
// 图标（样式1：返回上级 / 目录 / 文本 / 图片 / 视频 / 上传 / 剪贴板；
//       样式2：侧栏导航 / 面包屑 / 视图与排序菜单图标）
import {
  ArrowUp, Folder, FileText, Image as ImageIcon, Film, Upload, Clipboard, Star, ArrowDownUp,
  Home, Clock, Network, Trash2, Music, Download, Search, Menu, ChevronLeft, ChevronRight,
  MoreVertical, FolderPlus, LayoutGrid, List, ChevronDown, X, RefreshCw, Terminal,
} from 'lucide-vue-next'

const { t } = useI18n()
const items = ref([])            // 当前目录条目列表
const parent = ref(null)         // 上级目录路径（null 表示已到根）
const path = ref('')             // 当前路径
const pathInput = ref('')        // 地址栏输入值
const newMenuOpen = ref(false)   // 「新建」下拉菜单显隐
const contextMenu = ref({ show: false, x: 0, y: 0, item: null })   // 右键菜单
const ctxMenuEl = ref(null)      // 右键菜单 DOM（用于打开后按实际尺寸修正位置）
// 选中态与剪贴板（复刻 Windows：单击选中、Ctrl/Shift 多选、Ctrl+C 复制、Ctrl+V 粘贴、Delete 删除）
const selected = ref([])         // 当前选中条目路径数组（支持多选）
const anchorIdx = ref(-1)        // Shift 范围选择锚点（条目在当前可见列表中的下标）
// 拖拽上传状态
const dragOver = ref(false)      // 是否显示拖拽上传遮罩
const uploadingFiles = ref([])   // 待批量上传的文件列表（驱动进度条）
const uploadIdx = ref(0)         // 当前正在上传的文件序号（进度条用）

// P1：收藏夹 / 传输记录 / 移动 / 哈希 / 备注
const favOpen = ref(false)
const favorites = ref([])
const transfersOpen = ref(false)
const transfers = ref([])
const moveDialog = ref({ show: false, src: '', dst: '' })
const hashDialog = ref({ show: false, path: '', algo: 'sha256', result: '', busy: false, err: '' })
const noteDialog = ref({ show: false, path: '', note: '', busy: false })

// 子窗口事件：打开终端 / 编辑器 / 媒体预览 / 回收站 / 网络储存（由父窗口接收创建）
const emit = defineEmits(['openTerminal', 'openEditor', 'openMedia', 'openRecycle', 'openNetStorage'])
// 父窗口传入的初始目录路径（如 Docker「进入安装目录」）；命名为 initialPath
// 以避免与内部状态 path 在模板命名空间冲突（vue/no-dupe-keys）
const props = defineProps({ initialPath: String })

// ---------- 样式切换与样式2（GNOME Files 风格）状态 ----------
const isStyle2 = computed(() => settings.filesStyle === 'style2')   // 当前是否样式2
const homeDir = ref('')            // 当前节点主文件夹（由 /api/files/list 的 home 字段下发）
const recentView = ref(false)      // 样式2 侧栏「最近」视图
const f2SideCollapsed = ref(false) // 样式2 侧栏折叠
const f2SearchOpen = ref(false)    // 样式2 搜索框显隐
const f2Search = ref('')           // 样式2 搜索关键字（仅过滤当前列表）
const f2SearchInput = ref(null)    // 搜索框 DOM（打开时自动聚焦）
const f2View = ref('grid')         // 样式2 视图：grid=图标网格 / list=列表
const f2Sort = ref('name')         // 样式2 排序：name / size / modified
const f2MoreOpen = ref(false)      // 样式2 「更多」菜单
const f2SortOpen = ref(false)      // 样式2 排序菜单
const navStack = ref([])           // 样式2 后退/前进历史栈（目录路径）
const navIdx = ref(-1)             // 当前所在历史下标
const RECENT_KEY = 'graw_files_recent'   // 最近访问目录（仅本机 localStorage 记录）
const recentDirs = ref(readRecentDirs())
// 侧栏底部常用目录：映射到主文件夹下的标准子目录（与 GNOME Files 对应）
const quickList = [
  { key: 'docs', sub: 'Documents', label: 'files.s2.docs', icon: FileText },
  { key: 'music', sub: 'Music', label: 'files.s2.music', icon: Music },
  { key: 'pictures', sub: 'Pictures', label: 'files.s2.pictures', icon: ImageIcon },
  { key: 'videos', sub: 'Videos', label: 'files.s2.videos', icon: Film },
  { key: 'downloads', sub: 'Downloads', label: 'files.s2.downloads', icon: Download },
]

// 读取本机记录的最近访问目录（缓存损坏时回退空数组）
function readRecentDirs() {
  try {
    const arr = JSON.parse(localStorage.getItem(RECENT_KEY) || '[]')
    return Array.isArray(arr) ? arr.filter(x => typeof x === 'string').slice(0, 12) : []
  } catch {
    return []
  }
}

// 记录最近访问目录：去重后置顶，最多保留 12 条
function rememberRecentDir(p) {
  if (!p) return
  const next = [p, ...recentDirs.value.filter(x => x !== p)].slice(0, 12)
  recentDirs.value = next
  try { localStorage.setItem(RECENT_KEY, JSON.stringify(next)) } catch { /* 隐私模式写入失败可忽略 */ }
}

// 路径归一化：统一分隔符并去掉末尾多余分隔符（用于比较 / 面包屑）
function normPath(p) {
  const s = String(p || '').replace(/\\/g, '/').replace(/\/+$/, '')
  return s || '/'
}

// 拼接路径：沿用 base 的分隔符风格（POSIX / Windows 均适用）
function joinBase(base, name) {
  const b = String(base || '')
  const sep = b.includes('\\') ? '\\' : '/'
  return b.replace(/[\\/]+$/, '') + sep + name
}

// 条目图标：目录 / 图片 / 视频 / 普通文本文件
function itemIcon(it) {
  return it.is_dir ? Folder : (isImage(it.name) ? ImageIcon : (isVideo(it.name) ? Film : FileText))
}

// 样式2 搜索是否生效（决定空状态文案是「没有匹配项」还是「文件夹为空」）
const f2Searching = computed(() => f2SearchOpen.value && f2Search.value.trim().length > 0)

// 样式2 过滤 + 排序后的条目（目录始终排在文件前）
const f2Items = computed(() => {
  const q = f2Searching.value ? f2Search.value.trim().toLowerCase() : ''
  let arr = items.value.slice()
  if (q) arr = arr.filter(it => String(it.name).toLowerCase().includes(q))
  arr.sort((a, b) => {
    if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1
    if (f2Sort.value === 'size') return (a.size || 0) - (b.size || 0)
    if (f2Sort.value === 'modified') return (b.modified || 0) - (a.modified || 0)
    return String(a.name).toLowerCase().localeCompare(String(b.name).toLowerCase())
  })
  return arr
})

// 样式2 「最近」列表（按搜索关键字过滤）
const f2Recent = computed(() => {
  const q = f2Searching.value ? f2Search.value.trim().toLowerCase() : ''
  return q ? recentDirs.value.filter(p => p.toLowerCase().includes(q)) : recentDirs.value
})

// 当前实际渲染的条目顺序：样式1 用原始目录条目；样式2 用过滤+排序后的列表，
// 「最近」视图不展示目录条目，选择/删除/复制只能作用于当前可见的条目。
const activeItems = computed(() => {
  if (isStyle2.value) return recentView.value ? [] : f2Items.value
  return items.value
})

// 当前仍处于可见列表中的选中项：防止搜索过滤后误删被隐藏的旧选中项。
const visibleSelectedPaths = computed(() => {
  const visible = new Set(activeItems.value.map(x => x.path))
  return selected.value.filter(p => visible.has(p))
})

// 过滤/排序/切换样式或进入「最近」后可见集合变化，清空旧选择与范围锚点。
watch([isStyle2, f2Search, f2Sort, recentView], () => {
  selected.value = []
  anchorIdx.value = -1
})

// 样式2 面包屑：主文件夹下显示「主文件夹 / …」，其余从根 / 盘符开始
const f2Crumbs = computed(() => {
  if (recentView.value) return [{ label: t('files.s2.recent'), path: null }]
  const raw = path.value || '/'
  const isWin = raw.includes('\\')
  const sep = isWin ? '\\' : '/'
  const pNorm = normPath(raw)
  const home = homeDir.value || ''
  const homeNorm = home ? normPath(home) : ''
  const crumbs = []
  if (homeNorm && homeNorm !== '/' && (pNorm === homeNorm || pNorm.startsWith(homeNorm + '/'))) {
    crumbs.push({ label: t('files.s2.home'), path: home })
    let cur = home.replace(/[\\/]+$/, '')
    for (const seg of pNorm.slice(homeNorm.length).split('/').filter(Boolean)) {
      cur = cur + sep + seg
      crumbs.push({ label: seg, path: cur })
    }
    return crumbs
  }
  if (!isWin) {
    crumbs.push({ label: '/', path: '/' })
    let cur = ''
    for (const seg of pNorm.split('/').filter(Boolean)) {
      cur = cur + '/' + seg
      crumbs.push({ label: seg, path: cur })
    }
    return crumbs
  }
  // Windows 盘符路径：首段为盘符（如 C:）
  const parts = pNorm.split('/').filter(Boolean)
  let cur = parts[0] || ''
  crumbs.push({ label: cur || '\\', path: cur ? cur + '\\' : '\\' })
  for (let i = 1; i < parts.length; i++) {
    cur = cur + '\\' + parts[i]
    crumbs.push({ label: parts[i], path: cur })
  }
  return crumbs
})

// 样式2 侧栏高亮项：主文件夹 / 最近 / 五个常用目录
const activeNav = computed(() => {
  if (recentView.value) return 'recent'
  const p = normPath(path.value)
  const home = homeDir.value || ''
  if (home && p === normPath(home)) return 'home'
  if (home) {
    for (const q of quickList) {
      if (p === normPath(joinBase(home, q.sub))) return q.key
    }
  }
  return ''
})

// 历史栈：记录成功进入的目录，供样式2 顶栏后退/前进使用
function pushHistory(p) {
  if (navIdx.value >= 0 && navStack.value[navIdx.value] === p) return
  navStack.value = navStack.value.slice(0, navIdx.value + 1)
  navStack.value.push(p)
  navIdx.value = navStack.value.length - 1
}
function goBack() {
  if (navIdx.value <= 0) return
  navIdx.value -= 1
  load(navStack.value[navIdx.value], { history: false })
}
function goForward() {
  if (navIdx.value >= navStack.value.length - 1) return
  navIdx.value += 1
  load(navStack.value[navIdx.value], { history: false })
}

// 侧栏导航：主文件夹 / 最近 / 常用目录
function goHome() {
  recentView.value = false
  load(homeDir.value || '')
}
function goRecent() {
  recentView.value = true
  selected.value = []
  anchorIdx.value = -1
  closeMenus()
}
async function goQuick(k) {
  const q = quickList.find(x => x.key === k)
  if (!q) return
  const base = homeDir.value || (String(path.value || '').includes('\\') ? '' : '/')
  const target = joinBase(base, q.sub)
  const ok = await load(target, { silent: true })
  if (!ok) alert(t('files.s2.dirMissing', { path: target }))
}

// 样式2 顶栏操作：搜索 / 更多菜单 / 视图切换 / 排序
function toggleSearch() {
  f2SearchOpen.value = !f2SearchOpen.value
  if (f2SearchOpen.value) nextTick(() => f2SearchInput.value?.focus())
  else f2Search.value = ''
}
function closeSearch() {
  f2SearchOpen.value = false
  f2Search.value = ''
}
function toggleMoreMenu() {
  f2MoreOpen.value = !f2MoreOpen.value
  f2SortOpen.value = false
}
function toggleSortMenu() {
  f2SortOpen.value = !f2SortOpen.value
  f2MoreOpen.value = false
}
function setSort(k) {
  f2Sort.value = k
  f2SortOpen.value = false
}
function toggleView() {
  f2View.value = f2View.value === 'grid' ? 'list' : 'grid'
  closeMenus()
}
function menuRefresh() {
  closeMenus()
  refresh()
}
function menuOpenFavorites() {
  closeMenus()
  openFavorites()
}
function menuOpenTransfers() {
  closeMenus()
  openTransfers()
}

// 样式2 条目单击：先关菜单再走通用选中逻辑（支持 Ctrl/Shift 多选）
function onF2ItemClick(it, e) {
  closeMenus()
  const idx = activeItems.value.findIndex(x => x.path === it.path)
  if (idx >= 0) selectItem(it, idx, e)
}

// --- 动作：加载指定目录的文件列表（opts.silent 不弹错、opts.history=false 不写历史） ---
async function load(p, opts = {}) {
  try {
    const r = await filesApi.list(p)   // 调用 /api/files/list
    items.value = r.items
    parent.value = r.parent
    path.value = r.path
    pathInput.value = r.path
    // 后端下发的主文件夹（旧版子节点无该字段时保持空，界面回退根目录）
    if (typeof r.home === 'string') homeDir.value = r.home
    recentView.value = false
    // 目录切换后旧选中项已不在列表中，清空选中态与范围锚点
    selected.value = []
    anchorIdx.value = -1
    rememberRecentDir(r.path)
    if (opts.history !== false) pushHistory(r.path)
    return true
  } catch (e) {
    if (!opts.silent) alert(t('files.accessFailed', { error: getApiErrorMessage(e, t) }))
    return false
  }
}

// --- 动作：刷新 / 跳转 / 返回上级（三个导航入口） ---
function refresh() { load(path.value) }
function go() { load(pathInput.value || '') }
function goUp() { if (parent.value) load(parent.value) }

// --- 动作：单击选中条目 —— 支持 Windows 式多选 ---
// - 普通点击：单选当前项并更新 Shift 范围锚点
// - Ctrl/Meta+点击：切换该项的选中状态（多选累计）
// - Shift+点击：从锚点到当前项之间的连续范围全部选中
function selectItem(it, idx, e) {
  const list = activeItems.value
  if (idx < 0 || idx >= list.length) return
  if (e && (e.ctrlKey || e.metaKey)) {
    toggleSelected(it.path)
    return
  }
  if (e && e.shiftKey && anchorIdx.value >= 0) {
    const from = Math.min(anchorIdx.value, idx)
    const to = Math.max(anchorIdx.value, idx)
    selected.value = list.slice(from, to + 1).map(x => x.path)
    return
  }
  selected.value = [it.path]
  anchorIdx.value = idx
}

// 切换单个条目是否选中（Ctrl 多选用）
function toggleSelected(p) {
  const i = selected.value.indexOf(p)
  if (i >= 0) selected.value.splice(i, 1)
  else selected.value.push(p)
}

// 判断条目是否在选中集内（行高亮用）
function isSelected(p) {
  return selected.value.includes(p)
}

// --- 动作：Ctrl+A 全选当前目录 ---
function selectAll() {
  const list = activeItems.value
  selected.value = list.map(x => x.path)
  anchorIdx.value = selected.value.length ? 0 : -1
}

// 按扩展名判断是否图片（用于选择图标与媒体预览）
function isImage(name) {
  const ext = name.split('.').pop().toLowerCase()
  return ['png', 'jpg', 'jpeg', 'gif', 'bmp', 'webp', 'svg'].includes(ext)
}

// 按扩展名判断是否视频
function isVideo(name) {
  const ext = name.split('.').pop().toLowerCase()
  return ['mp4', 'webm', 'mov', 'avi', 'mkv'].includes(ext)
}

// --- 动作：双击条目按类型打开（目录进入、图片/视频媒体预览、小文本文件走编辑器） ---
function openItem(it) {
  if (it.is_dir) load(it.path)
  else if (isImage(it.name)) emit('openMedia', { path: it.path, name: it.name, type: 'image' })
  else if (isVideo(it.name)) emit('openMedia', { path: it.path, name: it.name, type: 'video' })
  else if (it.size < 2 * 1024 * 1024) openEditorWindow(it)   // 超过 2MB 不自动编辑，避免一次拉取过大内容
}

// --- 动作：读取文本内容并打开编辑窗口 ---
async function openEditorWindow(it) {
  try {
    const r = await filesApi.read(it.path)   // 调用 /api/files/read
    emit('openEditor', { path: r.path, content: r.content })
  } catch (e) {
    alert(t('files.readFailed', { error: getApiErrorMessage(e, t) }))
  }
}

// --- 动作：删除文件/文件夹（先确认；回收站启用时移入回收站） ---
// 支持批量：传入的路径数组会逐个删除，单独/批量共用同一流程
async function deletePaths(paths) {
  if (!paths || !paths.length) return
  const msg = paths.length === 1
    ? t('files.confirmDelete', { name: baseName(paths[0]) })
    : t('files.confirmDeleteMulti', { n: paths.length })
  if (!confirm(msg)) return
  const errors = []
  for (const p of paths) {
    try {
      await filesApi.remove(p)   // 调用 /api/files/delete（回收站启用时移入回收站）
    } catch (e) {
      errors.push(`${baseName(p)}: ${getApiErrorMessage(e, t)}`)
    }
  }
  // 清理已删除的选中项，保持选中集只是「仍然存在的条目」
  selected.value = selected.value.filter(p => !paths.includes(p))
  refresh()
  if (errors.length) alert(t('files.deleteFailed', { error: errors.join('\n') }))
}

// --- 动作：重命名文件（替换路径最后一段，保留原分隔符） ---
async function renameItem(it) {
  const name = prompt(t('files.renamePrompt'), it.name)
  if (!name || name === it.name) return
  const dst = it.path.replace(/[\\/][^\\/]+$/, m => m[0] + name)
  try {
    await filesApi.rename(it.path, dst)   // 调用 /api/files/rename
    refresh()
  } catch (e) {
    alert(t('files.renameFailed', { error: getApiErrorMessage(e, t) }))
  }
}

// --- 动作：新建文件夹（沿用当前路径的分隔符风格拼出新路径） ---
async function createFolder() {
  newMenuOpen.value = false
  closeMenus()
  const name = prompt(t('files.newFolderPrompt'))
  if (!name) return
  const sep = path.value.includes('\\') ? '\\' : '/'
  const newPath = path.value.replace(/[\\/]$/, '') + sep + name
  try {
    await filesApi.mkdir(newPath)   // 调用 /api/files/mkdir
    refresh()
  } catch (e) {
    alert(t('files.createFailed', { error: getApiErrorMessage(e, t) }))
  }
}

// --- 动作：新建空文件 ---
async function createFile() {
  newMenuOpen.value = false
  closeMenus()
  const name = prompt(t('files.newFilePrompt'))
  if (!name) return
  const sep = path.value.includes('\\') ? '\\' : '/'
  const newPath = path.value.replace(/[\\/]$/, '') + sep + name
  try {
    await filesApi.write(newPath, '')   // 调用 /api/files/write 写空内容创建
    refresh()
  } catch (e) {
    alert(t('files.createFailed', { error: getApiErrorMessage(e, t) }))
  }
}

// 下载必须携带 Authorization 头：下载接口有登录鉴权，
// window.open 打开的新窗口不会带 Bearer 头（原实现必 401），
// 改用 fetch + blob 后由临时 <a> 触发浏览器保存
async function download(it) {
  try {
    const resp = await fetch(`/api/files/download?path=${encodeURIComponent(it.path)}`, {
      headers: { Authorization: `Bearer ${auth.token}` },
    })
    if (!resp.ok) {
      const detail = await resp.json().catch(() => '')
      throw new Error(detail?.detail || `HTTP ${resp.status}`)
    }
    const blob = await resp.blob()
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = it.name
    a.click()
    URL.revokeObjectURL(url)
  } catch (e) {
    alert(t('files.downloadFailed', { error: getApiErrorMessage(e, t) }))
  }
}

function formatTime(t) {
  return new Date(t * 1000).toLocaleString()
}

// --- 动作：关闭所有弹出菜单（点击窗口空白处/选择菜单项后调用） ---
function closeMenus() {
  newMenuOpen.value = false
  contextMenu.value.show = false
  f2MoreOpen.value = false
  f2SortOpen.value = false
}

// 菜单打开后按实际尺寸把位置限制在视口内，避免窗口拖出屏幕边缘后
// 菜单位置溢出视口、出现「右键了却点不到菜单」的情况；同时给场景
// 兜底（窗口嵌套/缩放过），保证菜单始终落在可点击区域。
function clampMenuPos() {
  try {
    const el = ctxMenuEl.value
    if (!el) return
    const r = el.getBoundingClientRect()
    const vw = window.innerWidth
    const vh = window.innerHeight
    let x = contextMenu.value.x
    let y = contextMenu.value.y
    if (r.right > vw) x = Math.max(0, vw - r.width - 4)
    if (r.bottom > vh) y = Math.max(0, vh - r.height - 4)
    if (x !== contextMenu.value.x || y !== contextMenu.value.y) {
      contextMenu.value = { ...contextMenu.value, x, y }
    }
  } catch (e) {
    /* 位置修正失败不影响菜单弹出 */
  }
}

// 记录右键位置与目标条目，弹出上下文菜单（行条目）。
// Windows 行为对齐：右键一个「未选中」的文件会先只选中它；右键已选中的文件则保持多选。
// 用 try/catch 兜底：即使条目数据异常也保证菜单能弹出/关闭，不出现「点不了菜单」的假死。
function onContextMenu(e, it) {
  try {
    if (!selected.value.includes(it.path)) {
      selected.value = [it.path]
      anchorIdx.value = activeItems.value.findIndex(x => x.path === it.path)
    }
  } catch (err) {
    if (selected.value) selected.value = []
  }
  contextMenu.value = { show: true, x: e.clientX, y: e.clientY, item: it }
  nextTick(clampMenuPos)
}

// 右键/键盘删除等批量操作的对象：右键条目在选中集内则作用于整个选中集，否则仅该条目
function contextSelection() {
  const it = contextMenu.value.item
  if (it && selected.value.includes(it.path)) return visibleSelectedPaths.value
  return it ? [it.path] : []
}

// 空白处右键：item 置 null 以渲染目录级菜单（粘贴 / 新建 / 刷新 / 终端）
function onBlankContextMenu(e) {
  // 仅当点击发生在条目行/样式2 侧栏与顶栏之外的空白处才弹目录级菜单；防与行菜单冲突
  if (e.target.closest('tr') || e.target.closest('.f2-side') || e.target.closest('.f2-topbar')) return
  contextMenu.value = { show: true, x: e.clientX, y: e.clientY, item: null }
  nextTick(clampMenuPos)
}

// ---------- 剪贴板（复制 / 粘贴，复刻 Windows，跨文件管理窗口共享） ----------
// 把当前选中集写入共享剪贴板（当前仅实现「复制」语义）。
// 复制内容存于全局 store，切换到其它文件管理窗口后粘贴同样生效。
function menuCopy() {
  const paths = contextSelection()
  closeMenus()
  if (!paths.length) return
  setClipboard(paths, 'copy')
}

// Ctrl+C：复制当前选中集（支持多选一次性复制）
function onCopySelected() {
  if (visibleSelectedPaths.value.length) setClipboard(visibleSelectedPaths.value, 'copy')
}

// 计算粘贴目标路径：拼接当前目录与源文件名（沿用当前目录分隔符风格）
function joinDir(dir, name) {
  const sep = String(dir || '').includes('\\') ? '\\' : '/'
  return String(dir || '').replace(/[\\/]$/, '') + sep + encodeName(name)
}
function encodeName(name) {
  return String(name || '').replace(/[\\/]/g, '')   // 文件名内不允许出现路径分隔符
}

// 取出路径最后一段作为文件名（兼容 / 与 \）
function baseName(p) {
  const parts = String(p || '').replace(/\\/g, '/').split('/').filter(Boolean)
  return parts.length ? parts[parts.length - 1] : String(p || '')
}

// --- 动作：粘贴剪贴板内容到当前目录（后端自动处理同名冲突，支持多文件） ---
async function pasteTo(dirPath) {
  const srcs = fileClipboard.items || []
  if (!srcs.length) return
  const errors = []
  for (const src of srcs) {
    try {
      await filesApi.copy(src, joinDir(dirPath, baseName(src)))
    } catch (e) {
      errors.push(`${baseName(src)}: ${getApiErrorMessage(e, t)}`)
    }
  }
  refresh()
  if (errors.length) alert(t('files.pasteFailed', { error: errors.join('\n') }))
}

function menuPaste() {
  closeMenus()
  if (fileClipboard.items.length) pasteTo(path.value)
}

// 右键目录条目时：粘贴到该目录内（Windows 行为）
function menuPasteIntoFolder() {
  const it = contextMenu.value.item
  closeMenus()
  if (it && it.is_dir) pasteTo(it.path)
}

// 空白区右键菜单「全选」
function menuSelectAll() {
  closeMenus()
  selectAll()
}

// ---------- 右键菜单动作：取出目标条目后分发到对应操作 ----------
function menuRename() {
  const it = contextMenu.value.item
  closeMenus()
  if (it) renameItem(it)
}

function menuDelete() {
  const paths = contextSelection()
  closeMenus()
  if (paths.length) deletePaths(paths)
}

// 在当前目录打开终端
function menuOpenTerminal() {
  closeMenus()
  if (path.value) emit('openTerminal', path.value)
}

// 右键「打开编辑」：目录不可编辑，图片/视频走媒体预览，其余走文本编辑器
function menuEdit() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it || it.is_dir) return
  if (isImage(it.name)) emit('openMedia', { path: it.path, name: it.name, type: 'image' })
  else if (isVideo(it.name)) emit('openMedia', { path: it.path, name: it.name, type: 'video' })
  else openEditorWindow(it)
}

// 按扩展名判断是否压缩包（决定右键菜单是否显示「解压」）
function isArchive(name) {
  const ext = name.split('.').pop().toLowerCase()
  return ['zip', 'tar', 'gz', 'tgz', 'bz2', 'xz', '7z', 'rar'].includes(ext) || name.endsWith('.tar.gz')
}

function menuDownload() {
  const it = contextMenu.value.item
  closeMenus()
  if (it && !it.is_dir) download(it)
}

// --- 动作：压缩为 zip / tar.gz（zip 走 .zip，其余格式统一 .tar.gz） ---
async function menuCompress() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it) return
  const fmt = prompt(t('files.compressFormatPrompt'), 'zip')
  if (!fmt) return
  const archive = prompt(t('files.compressPathPrompt'), it.path + (fmt==='zip'?'.zip':'.tar.gz'))
  if (!archive) return
  try { await filesApi.compress([it.path], archive, fmt); refresh() } catch (e) { alert(t('files.compressFailed', { error: getApiErrorMessage(e, t) })) }
}

// --- 动作：解压到指定目录（默认当前目录） ---
async function menuExtract() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it) return
  const dest = prompt(t('files.extractToPrompt'), path.value)
  if (!dest) return
  try { await filesApi.extract(it.path, dest); refresh() } catch (e) { alert(t('files.extractFailed', { error: getApiErrorMessage(e, t) })) }
}

// --- 动作：修改权限（八进制 mode，如 755） ---
async function menuChmod() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it) return
  const modeStr = prompt(t('files.permissionPrompt'), '755')
  if (!modeStr) return
  const mode = parseInt(modeStr, 8)   // 权限值按八进制解析（0755 语义）
  if (isNaN(mode)) { alert(t('files.permissionInvalid')); return }
  try { await filesApi.chmod(it.path, mode); refresh() } catch (e) { alert(t('files.permissionFailed', { error: getApiErrorMessage(e, t) })) }
}

// ---------- P1：收藏夹 ----------
async function openFavorites() {
  favOpen.value = true
  try {
    const r = await filesApi.favorites()
    favorites.value = r.favorites || []
  } catch (e) {
    alert(getApiErrorMessage(e, t))
  }
}

function gotoFavorite(f) {
  favOpen.value = false
  // 收藏的是文件时，跳到它所在目录，避免把文件路径当目录列目录报错。
  if (f.is_dir === false) {
    const p = String(f.path || '')
    const idx = Math.max(p.lastIndexOf('/'), p.lastIndexOf('\\'))
    if (idx > 0) {
      const dir = p.slice(0, idx)
      // Windows 盘符根目录（C:\file）取父目录时补回分隔符，避免退化成相对盘符。
      load(/^[A-Za-z]:$/.test(dir) ? dir + p[idx] : dir)
    } else {
      load('/')
    }
    return
  }
  load(f.path)
}

async function addCurrentFavorite() {
  try {
    const r = await filesApi.addFavorite(path.value, baseName(path.value) || '/')
    favorites.value = r.favorites || []
  } catch (e) {
    alert(getApiErrorMessage(e, t))
  }
}

async function removeFavorite(f) {
  try {
    const r = await filesApi.deleteFavorite(f.id)
    favorites.value = r.favorites || []
  } catch (e) {
    alert(getApiErrorMessage(e, t))
  }
}

function menuFavorite() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it) return
  filesApi.addFavorite(it.path, it.name).then(r => { favorites.value = r.favorites || [] }).catch(e => alert(getApiErrorMessage(e, t)))
}

// ---------- P1：传输记录 ----------
async function openTransfers() {
  transfersOpen.value = true
  try {
    const r = await filesApi.transfers()
    transfers.value = r.transfers || []
  } catch (e) {
    alert(getApiErrorMessage(e, t))
  }
}

// ---------- P1：移动 ----------
function menuMove() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it) return
  moveDialog.value = { show: true, src: it.path, dst: path.value }
}

async function doMove() {
  try {
    await filesApi.move(moveDialog.value.src, moveDialog.value.dst)
    moveDialog.value.show = false
    refresh()
  } catch (e) {
    alert(getApiErrorMessage(e, t))
  }
}

// ---------- P1：哈希 ----------
function menuHash() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it || it.is_dir) return
  hashDialog.value = { show: true, path: it.path, algo: 'sha256', result: '', busy: false, err: '' }
  runHash()
}

async function runHash() {
  hashDialog.value.busy = true
  hashDialog.value.err = ''
  try {
    const r = await filesApi.hash(hashDialog.value.path, hashDialog.value.algo)
    hashDialog.value.result = r.hash
  } catch (e) {
    hashDialog.value.err = getApiErrorMessage(e, t)
    hashDialog.value.result = ''
  } finally {
    hashDialog.value.busy = false
  }
}

// ---------- P1：备注 ----------
async function menuNote() {
  const it = contextMenu.value.item
  closeMenus()
  if (!it) return
  noteDialog.value = { show: true, path: it.path, note: '', busy: false }
  try {
    const r = await filesApi.notes(it.path)
    noteDialog.value.note = r.note?.note || ''
  } catch { /* 读取失败按空备注处理 */ }
}

async function saveNote() {
  noteDialog.value.busy = true
  try {
    await filesApi.saveNote(noteDialog.value.path, noteDialog.value.note)
    noteDialog.value.show = false
  } catch (e) {
    alert(getApiErrorMessage(e, t))
  } finally {
    noteDialog.value.busy = false
  }
}

// --- 动作：工具栏选择文件上传到当前目录 ---
async function onUpload(e) {
  const file = e.target.files[0]
  if (!file) return
  closeMenus()
  try {
    const fd = new FormData()
    fd.append('path', path.value)
    fd.append('file', file)
    await filesApi.upload(fd)   // 调用 /api/files/upload
    refresh()
  } catch (e) {
    alert(t('files.uploadFailed', { error: getApiErrorMessage(e, t) }))
  }
}

// ---------- 拖拽上传 ----------
function onDragOver() {
  dragOver.value = true
}

function onDragLeave(e) {
  // 仅当离开整个容器时才隐藏遮罩（避免子元素切换闪烁）
  if (e.relatedTarget === null) dragOver.value = false
}

// 递归遍历拖入内容：支持拖拽「文件夹」时按其目录结构上传
// - 优先 DataTransferItem.webkitGetAsEntry（Chrome/Edge/Firefox）可还原相对路径；
// - 不支持时退回 dataTransfer.files（仅能拿到文件列表，文件夹会被浏览器跳过）。
function getEntries(dataTransfer) {
  return new Promise((resolve) => {
    const items = dataTransfer && dataTransfer.items ? Array.from(dataTransfer.items) : []
    if (items.length && items[0].webkitGetAsEntry) {
      const results = []
      let pending = 0
      let done = false
      const finish = () => {
        if (done) return
        done = true
        resolve(results)
      }
      const walk = (entry, relDir) => {
        pending++
        if (entry.isFile) {
          entry.file((file) => {
            results.push({ file, relPath: relDir ? `${relDir}/${file.name}` : file.name })
            pending--
            if (!pending) finish()
          }, () => { pending--; if (!pending) finish() })
        } else if (entry.isDirectory) {
          const reader = entry.createReader()
          // 循环读取目录内全部条目（readEntries 分批返回）
          const readBatch = () => {
            reader.readEntries((batch) => {
              if (!batch.length) {
                pending--
                if (!pending) finish()
                return
              }
              batch.forEach((e) => walk(e, relDir ? `${relDir}/${entry.name}` : entry.name))
              readBatch()
            }, () => { pending--; if (!pending) finish() })
          }
          readBatch()
        } else {
          pending--
          if (!pending) finish()
        }
      }
      items.forEach((it) => {
        const entry = it.webkitGetAsEntry()
        if (entry) walk(entry, '')
      })
      // items 中没有条目时（极端情况）直接结束
      if (!items.some((it) => it.webkitGetAsEntry())) setTimeout(finish, 0)
    } else {
      // 降级：仅普通文件列表
      const files = Array.from(dataTransfer ? dataTransfer.files : [])
      resolve(files.map((f) => ({ file: f, relPath: f.name || '' })))
    }
  })
}

// --- 动作：把拖入的文件/文件夹逐个上传到当前目录并更新进度条 ---
async function onDrop(e) {
  dragOver.value = false
  const uploads = await getEntries(e.dataTransfer)
  if (uploads.length === 0) return
  uploadingFiles.value = uploads
  uploadIdx.value = 0
  for (let i = 0; i < uploads.length; i++) {
    uploadIdx.value = i
    try {
      const fd = new FormData()
      fd.append('path', path.value)
      fd.append('file', uploads[i].file)
      fd.append('relpath', uploads[i].relPath || '')
      await filesApi.upload(fd)
    } catch (err) {
      alert(t('files.uploadFileFailed', { name: uploads[i].file.name, error: err.response?.data?.detail || err.message }))
    }
  }
  uploadingFiles.value = []
  uploadIdx.value = 0
  refresh()
}

// ---------- 键盘快捷键（复刻 Windows 常用操作） ----------
function onKeyDown(e) {
  const tag = (e.target && e.target.tagName) || ''
  // 输入框中不拦截快捷键（用户可能正在编辑路径/文件名）
  if (['INPUT', 'TEXTAREA'].includes(tag)) return
  // Escape：关闭右键/新建菜单（挂久后若菜单残留，按 Esc 也能关掉），同时退出样式2 搜索
  if (e.key === 'Escape') {
    closeMenus()
    if (f2SearchOpen.value) closeSearch()
    return
  }
  const mod = e.ctrlKey || e.metaKey
  const key = String(e.key).toLowerCase()
  if (mod && key === 'c') {
    e.preventDefault()
    onCopySelected()
  } else if (mod && key === 'v') {
    e.preventDefault()
    if (fileClipboard.items.length) pasteTo(path.value)
  } else if (mod && key === 'a') {
    // Ctrl+A 全选当前目录
    e.preventDefault()
    selectAll()
  } else if (e.key === 'Delete' || e.key === 'Backspace') {
    const paths = visibleSelectedPaths.value.slice()
    if (paths.length) {
      e.preventDefault()
      deletePaths(paths)
    }
  }
}

// 窗口内任意点击：关闭菜单；点击非表格空白/非工具栏区域时清空选中（Windows 习惯）
function onRootClick(e) {
  closeMenus()
  if (e.target.closest('tr') || e.target.closest('.toolbar')
    || e.target.closest('.f2-side') || e.target.closest('.f2-topbar')
    || e.target.closest('.f2-item') || e.target.closest('.f2-row') || e.target.closest('.f2-recent-item')) return
  selected.value = []
  anchorIdx.value = -1
}

// 窗口失焦（切走浏览器/最小化）时关闭菜单，防止挂机后菜单残留遮挡
function onWindowBlur() {
  closeMenus()
}

onMounted(async () => {
  await load(props.initialPath || '')   // 挂载后进入父窗口指定的初始目录
  document.addEventListener('keydown', onKeyDown)
  window.addEventListener('blur', onWindowBlur)
})

onUnmounted(() => {
  document.removeEventListener('keydown', onKeyDown)
  window.removeEventListener('blur', onWindowBlur)
})
</script>

<style scoped>
.menu-item { padding: 8px 12px; font-size: 12px; cursor: pointer; }
.menu-item:hover { background: var(--g-surface-soft); }
.menu-item.disabled { opacity: 0.45; cursor: not-allowed; }
.context-menu {  position: fixed;
  background: var(--g-surface);
  border: 1px solid var(--g-border);
  border-radius: 8px;
  box-shadow: 0 8px 24px rgba(0,0,0,0.12);
  z-index: 200;
  min-width: 140px;
  padding: 4px 0;
}
/* 选中行高亮 */
tr.selected td { background: rgba(10, 132, 255, 0.10); }
/* 剪贴板状态提示 */
.clip-chip {
  display: inline-flex; align-items: center; gap: 4px;
  font-size: 11px; color: var(--g-text-selected); background: rgba(10,132,255,0.08);
  border: 1px solid rgba(10,132,255,0.22); border-radius: 999px;
  padding: 2px 8px;
}
.clip-clear { cursor: pointer; font-weight: 700; padding: 0 2px; }
.clip-clear:hover { color: var(--g-text-danger); }
/* 拖拽上传遮罩 */
.drag-overlay {
  position: absolute; inset: 0; background: rgba(10, 132, 255, 0.12);
  border: 2px dashed #0a84ff; border-radius: 8px;
  display: flex; align-items: center; justify-content: center;
  z-index: 50; pointer-events: none;
}
.drag-inner { display: flex; flex-direction: column; align-items: center; gap: 10px; color: var(--g-text-selected); }
.drag-text { font-size: 14px; font-weight: 600; }
/* 上传进度条 */
.upload-progress {
  padding: 6px 12px; background: #f0f7ff; border: 1px solid #b3d7ff;
  border-radius: 6px; margin-bottom: 6px; font-size: 12px; color: var(--g-text);
}
.progress-bar { height: 4px; background: var(--g-border); border-radius: 2px; margin-top: 4px; overflow: hidden; }
.progress-fill { height: 100%; background: #0a84ff; transition: width 0.3s; }

/* P1：收藏夹 / 传输记录 / 移动 / 哈希 / 备注弹窗 */
.file-mask { position: fixed; inset: 0; background: var(--g-overlay, rgba(15,23,42,.55)); display: flex; align-items: center; justify-content: center; z-index: 90; padding: 24px; }
.file-dialog { width: 100%; max-width: 520px; max-height: 86vh; background: var(--g-surface); border-radius: 12px; border: 1px solid var(--g-border); display: flex; flex-direction: column; overflow: hidden; box-shadow: 0 20px 50px rgba(0,0,0,.28); }
.file-dialog.wide { max-width: 720px; }
.file-dialog-title { padding: 11px 14px; border-bottom: 1px solid var(--g-border); font-weight: 700; font-size: 13.5px; background: var(--g-surface-muted); }
.file-dialog-body { padding: 12px 14px; overflow: auto; display: flex; flex-direction: column; gap: 8px; }
.file-dialog-foot { padding: 10px 14px; border-top: 1px solid var(--g-border); display: flex; justify-content: flex-end; gap: 8px; background: var(--g-surface-muted); }
.file-input { width: 100%; box-sizing: border-box; padding: 6px 8px; border: 1px solid var(--g-border); border-radius: 8px; background: var(--g-surface); color: var(--g-text); font-size: 12px; }
.fav-row { display: flex; align-items: center; gap: 8px; border-bottom: 1px solid var(--g-border); padding-bottom: 6px; }
.fav-name { border: none; background: transparent; color: var(--g-text-selected); font-size: 12.5px; cursor: pointer; padding: 0; flex-shrink: 0; }
.fav-path { flex: 1; font-size: 11.5px; color: var(--g-text-muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.file-muted { font-size: 12px; color: var(--g-text-muted); }
.file-err { font-size: 12px; color: var(--g-text-danger); }
.hash-result { background: var(--g-surface-soft); border-radius: 8px; padding: 8px; font-size: 12px; word-break: break-all; }
.file-table { width: 100%; border-collapse: collapse; font-size: 12px; }
.file-table th, .file-table td { border-bottom: 1px solid var(--g-border); padding: 5px 6px; text-align: left; }
.file-table th { color: var(--g-text-muted); font-weight: 600; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }

/* 根容器：替代原内联布局，两种样式共用；position:relative 让拖拽遮罩贴合窗口 */
.files-root { display: flex; flex-direction: column; height: 100%; position: relative; }

/* ---- 样式切换胶囊（样式1 工具栏右侧 / 样式2 侧栏底部共用） ---- */
.style-switch { display: inline-flex; align-items: center; gap: 2px; padding: 2px; margin-left: auto; border-radius: 999px; background: var(--g-surface-hover); flex-shrink: 0; }
.style-switch button { border: none; background: transparent; color: var(--g-text-muted); font-size: 11px; padding: 3px 10px; border-radius: 999px; cursor: pointer; white-space: nowrap; }
.style-switch button.active { background: var(--g-surface); color: var(--g-text); font-weight: 600; }

/* ============================================================
   样式2：GNOME Files 风格（参照图片）
   结构：浅灰侧边栏（分组导航 + 底部样式切换） + 右侧主区
        （顶栏：后退/前进 + 圆角面包屑胶囊 + 操作图标；内容区：图标网格/列表/空状态）
   配色全部走 theme.css 的 --g-* 令牌，浅色 / 暗色主题自动适配。
   ============================================================ */
.f2-shell { flex: 1; min-height: 0; display: flex; background: var(--g-surface); color: var(--g-text); }

/* 左侧栏 */
.f2-side { width: 186px; flex-shrink: 0; display: flex; flex-direction: column; background: var(--g-surface-soft); border-right: 1px solid var(--g-border-soft); padding: 6px 0 8px; overflow: hidden; }
.f2-side-head { display: flex; align-items: center; justify-content: space-between; padding: 2px 8px 8px 14px; flex-shrink: 0; }
.f2-side-title { font-size: 14px; font-weight: 700; color: var(--g-text); }
.f2-side-head-actions { display: flex; align-items: center; gap: 2px; }
.f2-nav { flex: 1; min-height: 0; overflow-y: auto; display: flex; flex-direction: column; gap: 1px; padding: 0 6px; }
.f2-nav-item { display: flex; align-items: center; gap: 10px; width: 100%; padding: 7px 10px; border: none; background: transparent; border-radius: 8px; font-size: 13px; color: var(--g-text); cursor: pointer; text-align: left; white-space: nowrap; }
.f2-nav-item:hover { background: var(--g-hover); }
.f2-nav-item.active { background: var(--g-active); font-weight: 600; }
.f2-nav-item svg { flex-shrink: 0; }
.f2-nav-sep { height: 1px; background: var(--g-border); margin: 6px 8px; flex-shrink: 0; }
.f2-side-foot { padding: 8px 10px 0; margin-top: 6px; border-top: 1px solid var(--g-border-soft); flex-shrink: 0; }
.f2-style-switch { display: flex; gap: 2px; padding: 2px; border-radius: 999px; background: var(--g-surface-hover); }
.f2-style-switch button { flex: 1; border: none; background: transparent; color: var(--g-text-muted); font-size: 11px; padding: 4px 0; border-radius: 999px; cursor: pointer; }
.f2-style-switch button.active { background: var(--g-surface); color: var(--g-text); font-weight: 600; box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08); }

/* 右侧主区 */
.f2-main { flex: 1; min-width: 0; min-height: 0; display: flex; flex-direction: column; background: var(--g-surface); }
.f2-topbar { display: flex; align-items: center; gap: 6px; padding: 10px 12px; flex-shrink: 0; }
.f2-iconbtn { width: 30px; height: 30px; padding: 0; border: none; background: transparent; border-radius: 8px; color: var(--g-text); display: inline-flex; align-items: center; justify-content: center; cursor: pointer; flex-shrink: 0; }
.f2-iconbtn:hover:not(:disabled) { background: var(--g-hover); }
.f2-iconbtn:disabled { opacity: 0.35; cursor: default; }
.f2-iconbtn.tiny { width: 22px; height: 22px; border-radius: 6px; }

/* 面包屑胶囊 */
.f2-crumb { flex: 1; min-width: 0; display: flex; align-items: center; gap: 2px; height: 32px; padding: 0 10px; background: var(--g-surface-soft); border-radius: 8px; overflow: hidden; }
.f2-crumb-home { width: 24px; height: 24px; padding: 0; border: none; background: transparent; color: var(--g-text); display: inline-flex; align-items: center; justify-content: center; border-radius: 6px; cursor: pointer; flex-shrink: 0; }
.f2-crumb-home:hover { background: var(--g-hover); }
.f2-crumb-sep { margin: 0 2px; font-size: 12px; color: var(--g-text-faint); flex-shrink: 0; }
.f2-crumb-seg { border: none; background: transparent; color: var(--g-text); font-size: 13px; padding: 2px 4px; border-radius: 5px; cursor: pointer; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 180px; }
.f2-crumb-seg:hover:not(:disabled) { background: var(--g-hover); }
.f2-crumb-seg:disabled { cursor: default; }
.f2-crumb-seg.current { font-weight: 600; }

/* 搜索框（替换面包屑胶囊） */
.f2-searchpill { flex: 1; min-width: 0; display: flex; align-items: center; gap: 6px; height: 32px; padding: 0 6px 0 10px; background: var(--g-surface-soft); border-radius: 8px; color: var(--g-text-muted); }
.f2-searchpill input { flex: 1; min-width: 0; border: none; outline: none; background: transparent; color: var(--g-text); font-size: 13px; padding: 0; }
.f2-searchpill input::placeholder { color: var(--g-text-faint); }

/* 顶栏右侧操作与下拉菜单 */
.f2-top-actions { display: flex; align-items: center; gap: 2px; margin-left: auto; flex-shrink: 0; }
.f2-menu-wrap { position: relative; }
.f2-dropdown { position: absolute; top: 100%; margin-top: 4px; min-width: 150px; padding: 4px; background: var(--g-surface); border: 1px solid var(--g-border); border-radius: 10px; box-shadow: 0 8px 24px rgba(0, 0, 0, 0.14); z-index: 120; }
.f2-dropdown.right { right: 0; }
.f2-menu-item { display: flex; align-items: center; gap: 8px; padding: 7px 10px; border-radius: 7px; font-size: 12.5px; color: var(--g-text); cursor: pointer; white-space: nowrap; }
.f2-menu-item:hover { background: var(--g-surface-soft); }
.f2-menu-item.active { color: var(--g-text-selected); font-weight: 600; }
.f2-upload { margin: 0 12px 8px; background: var(--g-accent-soft); border-color: var(--g-border); }

/* 内容区 */
.f2-body { flex: 1; min-height: 0; overflow: auto; padding: 4px 12px 12px; }
.f2-empty { height: 100%; min-height: 260px; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 18px; color: var(--g-text-faint); }
.f2-empty.small { gap: 12px; }
.f2-empty-icon { color: var(--g-text-muted); opacity: 0.75; }
.f2-empty-text { font-size: 18px; font-weight: 700; color: var(--g-text); }
.f2-empty.small .f2-empty-text { font-size: 13px; font-weight: 500; color: var(--g-text-muted); }

/* 图标网格视图 */
.f2-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(96px, 1fr)); gap: 4px; padding-top: 8px; }
.f2-item { display: flex; flex-direction: column; align-items: center; gap: 6px; padding: 10px 6px 8px; border-radius: 8px; cursor: default; user-select: none; min-width: 0; }
.f2-item:hover { background: var(--g-hover); }
.f2-item.selected { background: var(--g-selected); }
.f2-item-icon { color: var(--g-text-muted); flex-shrink: 0; }
.f2-item.selected .f2-item-icon { color: var(--g-text-selected); }
.f2-item-name { width: 100%; font-size: 12px; color: var(--g-text); text-align: center; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.f2-item.selected .f2-item-name { color: var(--g-text-selected); }

/* 列表视图 */
.f2-list { display: flex; flex-direction: column; font-size: 12px; padding-top: 4px; }
.f2-list-head, .f2-row { display: flex; align-items: center; gap: 8px; padding: 7px 8px; }
.f2-row { border-radius: 6px; }
.f2-list-head { position: sticky; top: 0; z-index: 2; background: var(--g-surface); color: var(--g-text-muted); font-weight: 600; border-bottom: 1px solid var(--g-border-soft); border-radius: 0; }
.f2-row:hover { background: var(--g-hover); }
.f2-row.selected { background: var(--g-selected); }
.f2-list .col-name { flex: 1; min-width: 0; display: flex; align-items: center; gap: 8px; overflow: hidden; }
.f2-row .col-name svg { color: var(--g-text-muted); flex-shrink: 0; }
.f2-row.selected .col-name svg { color: var(--g-text-selected); }
.f2-row-name { color: var(--g-text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.f2-row.selected .f2-row-name { color: var(--g-text-selected); }
.f2-list .col-size { width: 90px; flex-shrink: 0; text-align: right; color: var(--g-text-muted); }
.f2-list .col-mod { width: 150px; flex-shrink: 0; text-align: right; color: var(--g-text-muted); }

/* 最近访问 */
.f2-section-title { padding: 6px 4px 10px; font-size: 13px; font-weight: 700; color: var(--g-text); }
.f2-recent-list { display: flex; flex-direction: column; gap: 2px; }
.f2-recent-item { display: flex; align-items: center; gap: 10px; padding: 8px 10px; border: none; background: transparent; border-radius: 8px; color: var(--g-text); font-size: 12.5px; cursor: pointer; text-align: left; }
.f2-recent-item:hover { background: var(--g-hover); }
.f2-recent-item svg { color: var(--g-text-muted); flex-shrink: 0; }
.f2-recent-path { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
</style>
