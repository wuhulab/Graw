<!--
  综合设置中心窗口

  业务：按「通用与外观 / 桌面应用 / 账户与安全 / 节点与 Agent / 系统与维护 / 关于」六个分类
  聚合面板级设置；纯视觉品牌（网站名、Logo、壁纸、环形配色）仍由独立的「界面设置」窗口维护。
  后端模块：/api/ui、/api/nodes、/api/agent、/api/webmode、/api/auth（2FA）、/api/update、/api/shunx、/api/health
  关键状态：节点/Web模式/2FA/更新/版本等多区块响应式数据；dangerConfirm（删除节点/清除入口高危二次确认）
  打开方式：桌面「设置」入口 / 开始菜单挂载
-->
<template>
  <div class="settings-root">
    <!-- 左侧分类导航：把原先一长串区块按用途分组，避免设置项过多时反复滚动查找 -->
    <aside class="settings-nav">
      <button
        v-for="tab in visibleTabs"
        :key="tab.key"
        class="settings-nav-item"
        :class="{ active: activeTab === tab.key }"
        @click="activeTab = tab.key"
      >
        <component :is="tab.icon" :size="15" />
        <span>{{ $t(tab.labelKey) }}</span>
      </button>
    </aside>
    <div class="settings-body">
    <div style="flex:1; overflow:auto; padding:16px; display:flex; flex-direction:column; gap:14px;">
      <!-- 界面设置入口（仅完整管理员）：品牌/壁纸/概览等全局外观在独立的「界面设置」窗口维护 -->
      <div class="block" v-show="activeTab === 'general'" v-if="isFullAdmin()">
        <div class="block-title">{{ $t('settings.uiSettingsTitle') }}</div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">{{ $t('settings.uiSettingsHint') }}</div>
        <button class="btn" @click="emit('openUiSettings')">{{ $t('settings.openUiSettings') }}</button>
      </div>

      <!-- 主题外观：浅色 / 暗色（本机偏好，即改即存） -->
      <div class="block" v-show="activeTab === 'general'">
        <div class="block-title">{{ $t('settings.themeTitle') }}</div>
        <div class="hint" style="margin-bottom:8px;">{{ $t('settings.themeHint') }}</div>
        <div class="choice-grid">
          <button class="choice-card" :class="{ active: settings.theme === 'light' }" @click="settings.theme = 'light'">
            <Sun :size="20" />
            <span class="choice-name">{{ $t('settings.themeLight') }}</span>
          </button>
          <button class="choice-card" :class="{ active: settings.theme === 'dark' }" @click="settings.theme = 'dark'">
            <Moon :size="20" />
            <span class="choice-name">{{ $t('settings.themeDark') }}</span>
          </button>
        </div>
      </div>

      <!-- 界面形态：传统服务器面板 / 新一代理论桌面 -->
      <div class="block" v-show="activeTab === 'general'">
        <div class="block-title">{{ $t('settings.interfaceModeTitle') }}</div>
        <div class="hint" style="margin-bottom:8px;">{{ $t('settings.interfaceModeHint') }}</div>
        <div class="choice-grid">
          <button class="choice-card tall" :class="{ active: !settings.panelMode }" @click="settings.panelMode = false">
            <Monitor :size="20" />
            <span class="choice-name">{{ $t('settings.modeDesktop') }}</span>
            <span class="choice-desc">{{ $t('settings.modeDesktopHint') }}</span>
          </button>
          <button class="choice-card tall" :class="{ active: settings.panelMode }" @click="settings.panelMode = true">
            <PanelLeft :size="20" />
            <span class="choice-name">{{ $t('settings.modePanel') }}</span>
            <span class="choice-desc">{{ $t('settings.modePanelHint') }}</span>
          </button>
        </div>
        <div class="row" style="justify-content:space-between; padding:8px 0 0;">
          <label class="switch-label">
            <input type="checkbox" v-model="settings.panelTabs" :disabled="!settings.panelMode" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('settings.panelTabs') }}</span>
          </label>
        </div>
        <div class="hint">{{ $t('settings.panelTabsHint') }}</div>
      </div>

      <!-- 语言：改为下拉选择，避免 28 个语言在页面上铺成一大片 -->
      <div class="block" v-show="activeTab === 'general'">
        <div class="block-title">{{ $t('settings.language') }}</div>
        <div class="hint" style="margin-bottom:8px;">{{ $t('settings.languageHint') }}</div>
        <select class="settings-select" :value="settings.locale" @change="changeLocale($event.target.value)">
          <option v-for="lang in LANGUAGES" :key="lang.code" :value="lang.code">{{ lang.name }}</option>
        </select>
      </div>

      <!-- 语言括号提示：古代语言（古埃及语、苏美尔语等）的文案约定写成
           「本语言书写 (中文原文/拉丁转写)」，这里控制该括号注释的显示与内容 -->
      <div class="block" v-show="activeTab === 'general'">
        <div class="block-title">{{ $t('settings.bracketTitle') }}</div>
        <div class="row">
          <label class="switch-label">
            <input type="checkbox" v-model="settings.bracketEnabled" />
            <span>{{ $t('settings.bracketEnabled') }}</span>
          </label>
        </div>
        <div class="row" style="gap:10px;">
          <span class="row-label">{{ $t('settings.bracketLang') }}</span>
          <select v-model="settings.bracketLang" class="settings-select" style="width:180px;" :disabled="!settings.bracketEnabled">
            <option v-for="opt in BRACKET_LANGS" :key="opt.code" :value="opt.code">{{ $t(opt.label) }}</option>
          </select>
        </div>
        <div class="hint">{{ $t('settings.bracketHint') }}</div>
      </div>

      <!-- 桌面应用：应用收藏/隐藏/固定的账号级偏好（右键应用可隐藏或固定，在此恢复/取消） -->
      <div class="block" v-show="activeTab === 'desktop'">
        <div class="block-title">{{ $t('desktop.title') }}</div>
        <div class="hint" style="margin-bottom:8px;">{{ $t('desktop.titleHint') }}</div>
        <div class="row" style="justify-content:space-between; padding:2px 0;">
          <label class="switch-label">
            <input type="checkbox" v-model="desktopPrefs.perUser" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('desktop.perUser') }}</span>
          </label>
        </div>
        <div class="hint">{{ $t('desktop.perUserHint') }}</div>

        <template v-if="hiddenApps.length">
          <div style="font-size:12px;font-weight:600;color:var(--g-text);margin:10px 0 4px;">{{ $t('desktop.hiddenSection') }}</div>
          <div v-for="a in hiddenApps" :key="'hide-' + a.key" class="row" style="justify-content:space-between;padding:3px 0;">
            <span style="font-size:12px;color:var(--g-text);">{{ a.name }}</span>
            <button class="btn btn-mini" @click="restoreApp(a.key)">{{ $t('desktop.restore') }}</button>
          </div>
        </template>

        <template v-if="pinnedApps.length">
          <div style="font-size:12px;font-weight:600;color:var(--g-text);margin:10px 0 4px;">{{ $t('desktop.pinnedSection') }}</div>
          <div v-for="a in pinnedApps" :key="'pin-' + a.key" class="row" style="justify-content:space-between;padding:3px 0;">
            <span style="font-size:12px;color:var(--g-text);">{{ a.name }}</span>
            <button class="btn btn-mini" @click="unpinApp(a.key)">{{ $t('desktop.unpin') }}</button>
          </div>
        </template>

        <div v-if="!hiddenApps.length && !pinnedApps.length" class="hint" style="margin-top:8px;">{{ $t('desktop.empty') }}</div>
      </div>

      <div class="block" v-show="activeTab === 'account'">
        <div class="block-title">{{ $t('settings.title') }}</div>
        <button class="btn" @click="emit('openUsers')" :disabled="!isAdmin()">{{ $t('settings.openUsers') }}</button>
        <span v-if="!isAdmin()" style="font-size:11px;color:var(--g-text-muted);margin-left:8px;">{{ $t('common.adminOnly') }}</span>
      </div>

      <!-- ShunX 安全入口管理（仅管理员） -->
      <div class="block" v-show="activeTab === 'account'" v-if="isAdmin()">
        <div class="block-title">{{ $t('settings.shunxTitle') }}</div>
        <div class="row" style="flex-wrap:wrap; gap:6px;">
          <span class="status-dot" :class="currentEntry ? 'on' : 'off'"></span>
          <span style="font-size:12px;color:var(--g-text);">
            {{ statusText }}
          </span>
        </div>
        <div class="row" style="flex-direction:column; align-items:stretch; gap:8px;">
          <input v-model="entryPath" :placeholder="$t('settings.shunxPlaceholder')" spellcheck="false" @keyup.enter="saveEntry" />
          <div style="display:flex; gap:8px;">
            <button class="btn" :disabled="saving" @click="saveEntry">{{ saving ? $t('settings.saveSaving') : $t('settings.save') }}</button>
            <button class="btn btn-danger" v-if="currentEntry" :disabled="saving" @click="clearEntry">{{ $t('settings.clearEntry') }}</button>
          </div>
          <div v-if="msg" :class="['msg', msgType]">{{ msg }}</div>
        </div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-top:4px;">
          {{ $t('settings.entryHint', { url: origin + '/' + (currentEntry || '...') }) }}
        </div>
      </div>

      <!-- 面板安全：授权 IP / 域名绑定 / 密码策略 / 水印 / 标签页锁（仅完整管理员） -->
      <div class="block" v-show="activeTab === 'account'" v-if="isFullAdmin()">
        <div class="block-title">{{ $t('settings.panelSecurityTitle') }}</div>
        <div class="hint" style="margin-bottom:8px;">{{ $t('settings.panelSecurityHint') }}</div>
        <label class="ui-label">{{ $t('settings.allowedIps') }}</label>
        <textarea v-model="secForm.allowed_ips_text" class="ui-textarea mono" rows="3"
          :placeholder="$t('settings.allowedIpsHint')"></textarea>
        <label class="ui-label">{{ $t('settings.allowedDomains') }}</label>
        <textarea v-model="secForm.allowed_domains_text" class="ui-textarea mono" rows="2"
          :placeholder="$t('settings.allowedDomainsHint')"></textarea>
        <p class="hint">{{ $t('settings.lockoutWarning') }}</p>
        <div class="row" style="gap:12px; flex-wrap:wrap; align-items:center;">
          <label class="row" style="gap:6px;">
            <span style="font-size:12px;">{{ $t('settings.passwordMinLength') }}</span>
            <input v-model.number="secForm.password_min_length" type="number" min="8" max="64" style="width:70px;" />
          </label>
          <label class="switch-label">
            <input type="checkbox" v-model="secForm.password_complexity" />
            <span style="font-size:12px;">{{ $t('settings.passwordComplexity') }}</span>
          </label>
        </div>
        <div class="row" style="gap:12px; flex-wrap:wrap; align-items:center;">
          <label class="row" style="gap:6px; flex:1; min-width:220px;">
            <span style="font-size:12px;">{{ $t('settings.watermark') }}</span>
            <input v-model="secForm.watermark" maxlength="64" style="flex:1;" :placeholder="$t('settings.watermarkHint')" />
          </label>
          <label class="switch-label">
            <input type="checkbox" v-model="secForm.tab_lock" />
            <span style="font-size:12px;">{{ $t('settings.tabLock') }}</span>
          </label>
        </div>
        <div class="row" style="gap:8px; margin-top:8px;">
          <button class="btn" :disabled="secSaving" @click="savePanelSecuritySetting">
            {{ secSaving ? $t('settings.saveSaving') : $t('settings.save') }}
          </button>
          <div v-if="secMsg" :class="['msg', secMsgType]" style="flex:1;">{{ secMsg }}</div>
        </div>
      </div>

      <!-- 多机（多节点）管理（仅管理员） -->
      <div class="block" v-show="activeTab === 'nodes'" v-if="isAdmin()">
        <div class="block-title">{{ $t('nodes.title') }}</div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">{{ $t('nodes.subtitle') }}</div>

        <!-- 列表加载 / 重新加载 -->
        <div class="row" style="gap:8px;">
          <button class="btn btn-mini" :disabled="loadingNodes" @click="loadNodes">
            {{ loadingNodes ? $t('nodes.loadingNodes') : $t('nodes.reload') }}
          </button>
          <span v-if="loadingNodes" style="font-size:11px;color:var(--g-text-muted);">{{ $t('nodes.loadingNodes') }}…</span>
        </div>

        <!-- 当前管理主机 -->
        <div class="row" style="gap:8px;">
          <span class="status-dot" style="background:var(--g-text-success);"></span>
          <span style="font-size:12px;color:var(--g-text);">{{ $t('nodes.currentLabel') }}</span>
          <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ current.name || currentId }}</span>
          <span :class="['tag', current.type === 'ssh' ? 'tag-remote' : 'tag-local']">{{ current.type === 'ssh' ? $t('nodes.remoteBadge') : $t('nodes.localBadge') }}</span>
        </div>

        <!-- 统一面板兼容开关：开启后每个窗口绑定打开时对应的节点，聚焦窗口即操作该节点 -->
        <div class="row" style="justify-content:space-between; padding:2px 0;">
          <label class="switch-label">
            <input type="checkbox" v-model="settings.unifiedPanel" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">
              {{ $t('nodes.unifiedPanel') }}
            </span>
          </label>
        </div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:6px;">
          {{ $t('nodes.unifiedPanelHint') }}
        </div>

        <!-- 测试连接独立反馈区 -->
        <div v-if="connMsg" :class="['msg', connMsgType]" style="margin-top:6px;">{{ connMsg }}</div>

        <!-- 节点列表 -->
        <div v-if="nodesList.length" style="display:flex;flex-direction:column;gap:6px;margin-top:4px;">
          <div v-for="n in nodesList" :key="n.id" class="node-item">
            <label class="switch-label" style="flex:1;min-width:0;">
              <input type="radio" name="currentHost" :value="n.id" :checked="n.id === currentId" @change="switchNode(n)" />
              <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">
                {{ n.name }}
                <span v-if="n.type === 'ssh'" style="color:var(--g-text-muted);font-size:11px;">{{ n.user }}@{{ n.host }}:{{ n.port }}</span>
              </span>
            </label>
            <span v-if="n.id === currentId" class="tag tag-current">{{ $t('nodes.current') }}</span>
            <span v-if="n.agent_enabled" class="tag tag-agenty">{{ $t('nodes.agentBadge') }}</span>
            <button class="btn btn-mini" @click="testNode(n)">{{ testingId === n.id ? $t('nodes.testing') : $t('nodes.test') }}</button>
            <button class="btn btn-mini" v-if="n.type === 'ssh'" @click="startEdit(n)">{{ $t('nodes.edit') }}</button>
            <button class="btn btn-mini btn-danger" v-if="n.type === 'ssh'" @click="removeNode(n)">{{ $t('nodes.delete') }}</button>
          </div>
        </div>
        <div v-else-if="!loadingNodes" style="font-size:12px;color:var(--g-text-muted);padding:6px 0;">{{ $t('nodes.noNodes') }}</div>
        <div v-if="nodeLoadError" :class="['msg', 'err']" style="margin-top:6px;">{{ nodeLoadError }}</div>

        <div v-if="!showEditor" style="margin-top:8px;">
          <button class="btn" @click="startAdd">{{ $t('nodes.addNode') }}</button>
        </div>

        <!-- 添加 / 编辑 SSH 节点表单 -->
        <div v-if="showEditor" class="editor">
          <div class="row" style="flex-direction:column;align-items:stretch;gap:6px;">
            <input v-model="form.name" :placeholder="$t('nodes.namePlaceholder')" spellcheck="false" />
            <div class="row" style="gap:6px;">
              <input v-model="form.host" :placeholder="$t('nodes.hostPlaceholder')" spellcheck="false" style="flex:1;" />
              <input v-model.number="form.port" type="number" placeholder="22" style="width:70px;" />
            </div>
            <input v-model="form.user" :placeholder="$t('nodes.userPlaceholder')" spellcheck="false" />
            <div class="row" style="gap:6px;">
              <input v-model="form.group" :placeholder="$t('nodeoverview.groupPlaceholder')" spellcheck="false" style="flex:1;" />
              <input v-model="form.tags" :placeholder="$t('nodeoverview.tagsPlaceholder')" spellcheck="false" style="flex:1;" />
            </div>
            <div class="row" style="gap:12px;">
              <label class="switch-label"><input type="radio" name="auth" value="password" v-model="form.auth" /><span>{{ $t('nodes.authPassword') }}</span></label>
              <label class="switch-label"><input type="radio" name="auth" value="key" v-model="form.auth" /><span>{{ $t('nodes.authKey') }}</span></label>
            </div>
            <input v-if="form.auth === 'password'" v-model="form.password" type="password" :placeholder="$t('nodes.passwordPlaceholder')" spellcheck="false" />
            <input v-else v-model="form.key_path" :placeholder="$t('nodes.keyPathPlaceholder')" spellcheck="false" />
            <div style="font-size:11px;color:var(--g-text-muted);">{{ form.auth === 'password' ? $t('nodes.passwordHint') : $t('nodes.keyHint') }}</div>
            <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;">
              SSH 连接已强制启用抗量子混合密钥交换（mlkem768x25519-sha256 / sntrup761x25519-sha512 等）；建议在「SSH 密钥」中生成 ML-DSA-44 + Ed25519 抗量子密钥。
            </div>

            <!-- Agent 配置（子节点 API）：让主面板能经 SSH 隧道回调子节点 Graw -->
            <div style="border-top:1px dashed var(--g-border); margin:6px 0 8px; padding-top:10px;">
              <div class="row" style="justify-content:space-between; padding:0 0 2px;">
                <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('nodes.agentTitle') }}</span>
                <label class="switch-label">
                  <input type="checkbox" v-model="form.agent_enabled" />
                  <span style="font-size:11px;color:var(--g-text-muted);">{{ $t('nodes.agentEnable') }}</span>
                </label>
              </div>
              <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:6px;">{{ $t('nodes.agentHint') }}</div>
              <template v-if="form.agent_enabled">
                <input v-model.number="form.agent_port" type="number" :placeholder="$t('nodes.agentPortPlaceholder')" spellcheck="false" />
                <input v-model="form.agent_key" :placeholder="$t('nodes.agentKeyPlaceholder')" spellcheck="false" style="margin-top:6px;" />
                <input v-model="form.agent_secret" :placeholder="$t('nodes.agentSecretPlaceholder')" spellcheck="false" style="margin-top:6px;" />
                <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-top:4px;">{{ $t('nodes.agentSecretHint') }}</div>
              </template>
            </div>

            <div style="display:flex;gap:8px;">
              <button class="btn" :disabled="saving" @click="saveNode">{{ saving ? $t('settings.saveSaving') : $t('nodes.save') }}</button>
              <button class="btn btn-mini" @click="cancelEdit">{{ $t('nodes.cancel') }}</button>
            </div>
            <div v-if="editorMsg" :class="['msg', msgType]">{{ editorMsg }}</div>
          </div>
        </div>
      </div>

      <!-- 「作为子节点」Agent 收取模式（仅管理员）：让本面板自身可被其它主面板接入 -->
      <div class="block" v-show="activeTab === 'nodes'" v-if="isAdmin()">
        <div class="block-title">{{ $t('agent.title') }}</div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">{{ $t('agent.desc') }}</div>

        <!-- 当前状态开关 -->
        <div class="row" style="justify-content:space-between; padding:4px 0 6px;">
          <label class="switch-label">
            <input type="checkbox" v-model="agentForm.enabled" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('agent.enable') }}</span>
          </label>
          <span :class="['tag', agentStatus.enabled ? 'tag-remote' : 'tag-local']">{{ agentStatus.enabled ? $t('agent.enabled') : $t('agent.disabled') }}</span>
        </div>

        <template v-if="agentForm.enabled">
          <!-- 成对密钥配置 -->
          <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">
            {{ $t('agent.endpointHint') }}
          </div>
          <div class="row" style="flex-direction:column;align-items:stretch;gap:6px;">
            <input v-model="agentForm.key" :placeholder="$t('agent.keyLabel') + ' · ' + $t('agent.keyPlaceholder')" spellcheck="false" />
            <div class="row" style="gap:6px; padding:0;">
              <input v-model="agentForm.secret"
                     :type="agentSecretVisible ? 'text' : 'password'"
                     :placeholder="$t('agent.secretLabel') + ' · ' + $t('agent.secretPlaceholder')"
                     spellcheck="false" style="flex:1;" />
              <button class="btn btn-mini" type="button" :disabled="agentSaving || agentSecretBusy"
                      :title="$t('agent.toggleSecret')" @click="toggleAgentSecret">
                <svg v-if="!agentSecretVisible" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z"></path>
                  <circle cx="12" cy="12" r="3"></circle>
                </svg>
                <svg v-else width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94"></path>
                  <path d="M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19"></path>
                  <path d="M14.12 14.12a3 3 0 1 1-4.24-4.24"></path>
                  <line x1="1" y1="1" x2="23" y2="23"></line>
                </svg>
              </button>
              <button class="btn btn-mini" type="button" :disabled="agentSaving || agentSecretBusy"
                      :title="$t('agent.copySecret')" @click="copyAgentSecret">
                {{ agentSecretVisible ? $t('common.copy') : $t('agent.copySecret') }}
              </button>
            </div>
            <div style="font-size:11px;color:var(--g-text-muted);">{{ $t('agent.secretHint') }}</div>
            <div v-if="agentSecretMsg" :class="['msg', agentSecretMsgType]" style="font-size:11px;">{{ agentSecretMsg }}</div>
          </div>
        </template>

        <div class="row" style="gap:8px; margin-top:8px;">
          <button class="btn" :disabled="agentSaving" @click="saveAgentCfg">
            {{ agentSaving ? $t('settings.saveSaving') : $t('settings.save') }}
          </button>
          <button class="btn btn-mini" @click="genAgentKey" :disabled="agentSaving">{{ $t('agent.genKey') }}</button>
          <div v-if="agentMsg" :class="['msg', agentMsgType]" style="flex:1;">{{ agentMsg }}</div>
        </div>
      </div>

      <!-- Web 服务器引擎模式（NGINX / OpenResty）（仅管理员） -->
      <div class="block" v-show="activeTab === 'system'" v-if="isAdmin()">
        <div class="block-title">{{ $t('settings.webmode.title') }}</div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">{{ $t('settings.webmode.desc') }}</div>
        <div class="row" style="flex-wrap:wrap; gap:16px;">
          <label class="switch-label">
            <input type="radio" name="webMode" value="nginx" v-model="wmMode" />
            <span>{{ $t('settings.webmode.nginx') }}</span>
          </label>
          <label class="switch-label">
            <input type="radio" name="webMode" value="openresty" v-model="wmMode" />
            <span>{{ $t('settings.webmode.openresty') }}</span>
          </label>
        </div>
        <!-- 可用性提示：两个引擎 + 当前配置目录 -->
        <div class="row" style="flex-direction:column; align-items:stretch; gap:4px;">
          <div style="font-size:11px;color:var(--g-text-muted);">
            {{ $t('settings.webmode.bin', { bin: wmStatus.binary }) }}
            <span :class="['status-dot', wmStatus.available ? 'on' : 'off']"></span>
            {{ wmStatus.available ? $t('settings.webmode.installed') : $t('settings.webmode.notInstalled') }}
          </div>
          <div style="font-size:11px;color:var(--g-text-muted);">
            {{ $t('settings.webmode.nginxBin') }}: <span :class="['status-dot', wmStatus.nginx_available ? 'on' : 'off']"></span>
            <span style="color:var(--g-text);">{{ wmStatus.nginx_available ? $t('settings.webmode.installed') : $t('settings.webmode.notInstalled') }}</span>
            &nbsp;·&nbsp;
            {{ $t('settings.webmode.openrestyBin') }}: <span :class="['status-dot', wmStatus.openresty_available ? 'on' : 'off']"></span>
            <span style="color:var(--g-text);">{{ wmStatus.openresty_available ? $t('settings.webmode.installed') : $t('settings.webmode.notInstalled') }}</span>
          </div>
          <div style="font-size:11px;color:var(--g-text-muted);">
            {{ $t('settings.webmode.confDir', { dir: wmStatus.conf_base }) }}
          </div>
        </div>
        <div class="row" style="gap:8px;">
          <button class="btn" :disabled="wmsaving" @click="saveWebMode">
            {{ wmsaving ? $t('settings.saveSaving') : $t('settings.save') }}
          </button>
          <div v-if="wmmsg" :class="['msg', wmmsgType]" style="flex:1;">{{ wmmsg }}</div>
        </div>
      </div>

      <!-- 两步验证（2FA）：为当前账号开启 / 关闭 TOTP 动态口令 -->
      <div class="block" v-show="activeTab === 'account'">
        <div class="block-title">两步验证（2FA）</div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">
          开启后登录需输入密码 + 手机验证器（Google Authenticator 等）中的 6 位动态验证码
        </div>

        <template v-if="!otpState.enabled">
          <div class="row" style="align-items:center;">
            <span style="font-size:12.5px;">{{ otpState.has_secret ? '已生成密钥，扫描或手动输入后启用' : '尚未开启两步验证' }}</span>
            <input v-model="otpPassword" type="password" autocomplete="current-password" placeholder="输入当前密码" style="width:160px;" />
            <button class="btn" :disabled="otpBusy || !otpPassword" @click="otpSetup">{{ otpState.has_secret ? '重新生成密钥' : '开启两步验证' }}</button>
          </div>

          <!-- 密钥 / 二维码展示（setup 后） -->
          <div v-if="otpSecret" style="margin-top:10px;border:1px dashed #c7d2e0;border-radius:8px;padding:12px;background:var(--g-surface-muted);">
            <img
              v-if="otpUri"
              :src="qrUrl(otpUri)"
              alt="2FA QR"
              style="width:120px;height:120px;border-radius:6px;margin-bottom:8px;"
              @error="otpUriQrFail = true"
            />
            <div v-if="otpUriQrFail" class="hint" style="color:var(--g-text-danger);">无法加载二维码（离线），请手动添加：</div>
            <div class="mono" style="font-size:12px;word-break:break-all;">密钥：<code>{{ otpSecret }}</code></div>
            <div class="mono" style="font-size:11px;color:var(--g-text-muted);word-break:break-all;margin-top:4px;">{{ otpUri }}</div>
            <div class="row" style="margin-top:10px;">
              <input v-model.trim="otpCode" placeholder="输入 6 位验证码" maxlength="6" inputmode="numeric" style="width:160px;" />
              <button class="btn btn-primary" :disabled="otpBusy || otpCode.length !== 6" @click="otpEnable">启用</button>
            </div>
          </div>
          <div v-if="otpMsg" :class="['msg', otpMsgType]" style="margin-top:8px;">{{ otpMsg }}</div>
        </template>

        <template v-else>
          <div class="row" style="align-items:center;">
            <span class="badge ok" style="padding:3px 10px;border-radius:999px;font-size:12px;font-weight:600;">已启用</span>
            <span style="font-size:12.5px;color:var(--g-text-muted);">登录时需要动态验证码</span>
          </div>
          <div class="row" style="margin-top:8px;">
            <input v-model.trim="otpCode" placeholder="输入当前验证码以关闭" maxlength="6" inputmode="numeric" style="width:200px;" />
            <button class="btn btn-danger" :disabled="otpBusy || otpCode.length !== 6" @click="otpDisable">关闭两步验证</button>
          </div>
          <div v-if="otpMsg" :class="['msg', otpMsgType]" style="margin-top:8px;">{{ otpMsg }}</div>
        </template>
      </div>

      <!-- OAuth2.0 登录（仅完整管理员）：可自定义提供方，内置 GitHub 模板一键填充 -->
      <div class="block" v-show="activeTab === 'account'" v-if="isFullAdmin()">
        <div class="block-title">{{ $t('settings.oauthTitle') }}</div>
        <div class="hint" style="margin-bottom:8px;">{{ $t('settings.oauthHint') }}</div>

        <div class="row" style="justify-content:space-between; padding:2px 0;">
          <label class="switch-label">
            <input type="checkbox" v-model="oauthForm.enabled" :disabled="oauthSaving" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('settings.oauthEnabled') }}</span>
          </label>
          <span :class="['tag', oauthForm.enabled ? 'tag-current' : 'tag-local']">
            {{ oauthForm.enabled ? $t('common.enabled') : $t('common.disabled') }}
          </span>
        </div>

        <div class="row" style="gap:8px; flex-wrap:wrap;">
          <span style="color:var(--g-text-muted);">{{ $t('settings.oauthTemplate') }}</span>
          <select v-model="oauthTemplate" class="oauth-select" :disabled="oauthSaving" @change="applyOAuthTemplate($event.target.value)">
            <option value="custom">{{ $t('settings.oauthTemplateCustom') }}</option>
            <option value="github">{{ $t('settings.oauthTemplateGithub') }}</option>
          </select>
          <span class="hint" style="margin:0;">{{ $t('settings.oauthTemplateHint') }}</span>
        </div>

        <div class="oauth-grid">
          <label>{{ $t('settings.oauthProviderName') }}</label>
          <input v-model.trim="oauthForm.provider_name" placeholder="GitHub" :disabled="oauthSaving" />

          <label>{{ $t('settings.oauthClientId') }}</label>
          <input v-model.trim="oauthForm.client_id" spellcheck="false" :disabled="oauthSaving" />

          <label>{{ $t('settings.oauthClientSecret') }}</label>
          <input v-model="oauthForm.client_secret" type="password" spellcheck="false"
            :placeholder="oauthForm.has_secret ? $t('settings.oauthSecretKeep') : ''" :disabled="oauthSaving" />

          <label>{{ $t('settings.oauthAuthUrl') }}</label>
          <input v-model.trim="oauthForm.auth_url" spellcheck="false" :disabled="oauthSaving" />

          <label>{{ $t('settings.oauthTokenUrl') }}</label>
          <input v-model.trim="oauthForm.token_url" spellcheck="false" :disabled="oauthSaving" />

          <label>{{ $t('settings.oauthUserinfoUrl') }}</label>
          <input v-model.trim="oauthForm.userinfo_url" spellcheck="false" :disabled="oauthSaving" />

          <label>{{ $t('settings.oauthScopes') }}</label>
          <input v-model.trim="oauthForm.scopes" spellcheck="false" :disabled="oauthSaving" />

          <label>{{ $t('settings.oauthUsernameField') }}</label>
          <select v-model="oauthForm.username_field" class="oauth-select" :disabled="oauthSaving">
            <option value="login">login</option>
            <option value="email">email</option>
            <option value="preferred_username">preferred_username</option>
            <option value="username">username</option>
          </select>
        </div>
        <div class="hint">{{ $t('settings.oauthUsernameFieldHint') }}</div>

        <div class="row" style="justify-content:space-between; padding:4px 0;">
          <label class="switch-label">
            <input type="checkbox" v-model="oauthForm.auto_create" :disabled="oauthSaving" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('settings.oauthAutoCreate') }}</span>
          </label>
        </div>
        <div class="hint">{{ $t('settings.oauthAutoCreateHint') }}</div>

        <div class="oauth-grid" style="margin-top:6px;">
          <label>{{ $t('settings.oauthBindUsername') }}</label>
          <input v-model.trim="oauthForm.bind_username" :placeholder="$t('settings.oauthBindPlaceholder')" spellcheck="false" :disabled="oauthSaving" />
          <label>{{ $t('settings.oauthBindIdentity') }}</label>
          <input v-model.trim="oauthForm.bind_identity" :placeholder="$t('settings.oauthBindIdentityPlaceholder')" spellcheck="false" :disabled="oauthSaving" />
        </div>
        <div class="hint">{{ $t('settings.oauthBindHint') }}</div>

        <div class="oauth-grid" style="margin-top:6px;">
          <label>{{ $t('settings.oauthCallback') }}</label>
          <div style="display:flex; gap:6px;">
            <input :value="oauthCallback" readonly spellcheck="false" />
            <button class="btn btn-mini" type="button" @click="copyOAuthCallback">{{ $t('common.copy') }}</button>
          </div>
        </div>
        <div class="hint">{{ $t('settings.oauthCallbackHint') }}</div>

        <div class="row" style="gap:8px; margin-top:8px;">
          <button class="btn" :disabled="oauthSaving" @click="saveOAuth">
            {{ oauthSaving ? $t('settings.saveSaving') : $t('settings.save') }}
          </button>
          <span v-if="oauthMsg" :class="['msg', oauthMsgType]" style="flex:1;">{{ oauthMsg }}</span>
        </div>
      </div>

      <!-- 回收站设置（仅管理员）：删除的文件是否进入回收站、到期自动清理天数 -->
      <div class="block" v-show="activeTab === 'system'" v-if="isAdmin()">
        <div class="block-title">{{ $t('recycle.settingsTitle') }}</div>
        <div class="row" style="justify-content:space-between; padding:4px 0;">
          <label class="switch-label">
            <input type="checkbox" v-model="rcForm.enabled" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('recycle.enabled') }}</span>
          </label>
        </div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;">{{ $t('recycle.enabledHint') }}</div>
        <div class="row" style="justify-content:space-between; padding:4px 0;">
          <label class="switch-label" :style="rcForm.enabled ? {} : { opacity: 0.5 }">
            <input type="checkbox" v-model="rcForm.autoDelete" :disabled="!rcForm.enabled" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('recycle.autoDelete') }}</span>
          </label>
        </div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;">{{ $t('recycle.autoDeleteHint') }}</div>
        <div class="row" style="gap:8px; padding:6px 0 10px;">
          <span style="font-size:12px;color:var(--g-text);">{{ $t('recycle.days') }}</span>
          <input v-model.number="rcForm.days" type="number" min="1" max="365" style="width:90px;" :disabled="!rcForm.enabled || !rcForm.autoDelete" />
          <button class="btn" :disabled="rcSaving" @click="saveRecycle">
            {{ rcSaving ? $t('settings.saveSaving') : $t('recycle.save') }}
          </button>
          <span v-if="rcMsg" :class="['msg', rcMsgType]">{{ rcMsg }}</span>
        </div>
      </div>

      <!-- 应用接口开放协议（GPOP）：插件功能总开关（仅管理员） -->
      <div class="block" v-show="activeTab === 'system'" v-if="isAdmin()">
        <div class="block-title">{{ $t('plugins.title') }}</div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">{{ $t('plugins.titleHint') }}</div>
        <div class="row" style="justify-content:space-between; padding:4px 0 6px;">
          <label class="switch-label">
            <input type="checkbox" v-model="pluginForm.enabled" :disabled="pluginSaving" />
            <span style="font-size:12px;font-weight:600;color:var(--g-text);">{{ $t('plugins.enable') }}</span>
          </label>
          <span :class="['tag', pluginForm.enabled ? 'tag-current' : 'tag-local']">{{ pluginForm.enabled ? $t('plugins.enabled') : $t('plugins.disabled') }}</span>
        </div>
        <div style="font-size:11px;color:var(--g-text-muted);line-height:1.6;margin-bottom:8px;">{{ pluginForm.enabled ? $t('plugins.enabledHint') : $t('plugins.disabledHint') }}</div>
        <div class="row" style="gap:8px;">
          <button class="btn" :disabled="pluginSaving" @click="savePluginSettings">
            {{ pluginSaving ? $t('settings.saveSaving') : $t('settings.save') }}
          </button>
          <span v-if="pluginMsg" :class="['msg', pluginMsgType]" style="flex:1;">{{ pluginMsg }}</span>
        </div>
      </div>

      <!-- 关于：项目与社区相关链接（外链新窗口打开，rel=noopener 防钓鱼） -->
      <div class="block" v-show="activeTab === 'about'">
        <div class="block-title">{{ $t('settings.about.title') }}</div>
        <div class="about-version" v-if="panelVersion">
          {{ $t('settings.about.version') }}: <span class="about-version-val">Graw v{{ panelVersion }}</span>
          <!-- 版本更新提示：发现新版显示一键更新；已最新则提示已是最新 -->
          <template v-if="updateAvailable">
            <span class="update-hint">→ {{ $t('settings.about.updateAvailable', { version: latestVersion }) }}</span>
            <button v-if="canUpdate" class="btn btn-update" :disabled="updating" @click="doUpdate">
              {{ updating ? $t('settings.about.updating') : $t('settings.about.updateNow') }}
            </button>
          </template>
          <span v-else-if="updateChecked" class="update-latest">{{ $t('settings.about.upToDate') }}</span>
        </div>
        <div v-if="updateMsg" :class="['msg', updateMsgType]" style="margin-bottom:8px;">{{ updateMsg }}</div>
        <div class="about-list">
          <a
            v-for="l in aboutLinks"
            :key="l.key"
            :href="l.url"
            target="_blank"
            rel="noopener noreferrer"
            class="about-link"
            :title="l.url"
          >
            <span class="about-name">{{ $t(l.nameKey) }}</span>
            <span class="about-url">{{ l.url }}</span>
          </a>
        </div>
        <!-- 赞助商推广位：明确标注「赞助商」，外链新窗口打开（rel=noopener 防钓鱼） -->
        <div class="sponsor-card">
          <div class="sponsor-head">
            <span class="sponsor-tag">{{ $t('settings.about.sponsorTag') }}</span>
            <span class="sponsor-name">{{ $t('settings.about.sponsorResourceName') }}</span>
          </div>
          <div class="sponsor-desc">{{ $t('settings.about.sponsorResourceDesc') }}</div>
          <a
            class="about-link"
            href="https://resource-station.shunx.top/"
            target="_blank"
            rel="noopener noreferrer"
            title="https://resource-station.shunx.top/"
          >
            <span class="about-name">{{ $t('settings.about.sponsorResourceOpen') }}</span>
            <span class="about-url">resource-station.shunx.top</span>
          </a>
        </div>
      </div>
    </div>
    </div>
  </div>

  <!-- 高风险操作二次确认：删除远程节点 / 清除安全入口等需输入面板密码 -->
  <ConfirmDialog
    :show="dangerConfirm.show"
    :mode="dangerConfirm.mode"
    :title="dangerConfirm.title"
    :message="dangerConfirm.message"
    :required-text="dangerConfirm.requiredText"
    :input-label="dangerConfirm.inputLabel"
    :placeholder="dangerConfirm.placeholder"
    :confirm-label="dangerConfirm.confirmLabel"
    @confirm="doConfirm"
    @cancel="dangerConfirm.show = false"
  />
</template>

<script setup>
import { ref, reactive, computed, onMounted, watch } from 'vue'         // 响应式、计算属性、挂载、监听
import { useI18n } from 'vue-i18n'                               // 国际化：取 t() 生成动态文案
import { settings } from '../../store/settings'                 // 全局界面设置（任务栏/语言等）
import { desktopPrefs, showShortcut, unpinShortcut } from '../../store/desktopPrefs'   // 应用收藏/隐藏/固定偏好（分账号隔离与恢复）
import { isAdmin, isFullAdmin } from '../../store/auth'          // 管理员门控：限定敏感区块（OAuth 配置要求完整管理员）
import { nodesApi, shunxApi, panelApi, updateApi, webmodeApi, authApi, agentApi, recycleApi, pluginApi, panelSecurityApi } from '../../api'   // 各设置区块后端接口
import { nodes as nodesStore, refreshNodes, setCurrentNode } from '../../store/nodes'   // 多节点状态与当前节点切换
import { LANGUAGES, setLocale } from '../../locales'            // 语言清单与切换函数
import ConfirmDialog from '../ConfirmDialog.vue'                // 高危操作二次确认弹窗（输入面板密码）
import { Sun, Moon, Monitor, PanelLeft, Palette, ShieldCheck, Server, Wrench, Info, LayoutGrid } from 'lucide-vue-next'   // 设置分类导航与主题/界面形态选项图标

// 外部跳转参数（面板模式页脚版本号点击 → 关于页）：
//   initialTab 指定打开时选中的分类；tabJumpAt 为重复跳转令牌，窗口已打开时再次点击也能重新定位。
const props = defineProps({
  initialTab: { type: String, default: '' },
  tabJumpAt: { type: Number, default: 0 },
})

// 设置分类：把原有区块按「通用外观 / 桌面应用 / 账户安全 / 节点 / 系统维护 / 关于」归组。
// 受限管理员看不到节点与系统维护两个分类（对应区块本身也带 isAdmin 门控）。
const SETTINGS_TABS = [
  { key: 'general', labelKey: 'settings.nav.general', icon: Palette },
  { key: 'desktop', labelKey: 'desktop.title', icon: LayoutGrid },
  { key: 'account', labelKey: 'settings.nav.account', icon: ShieldCheck },
  { key: 'nodes', labelKey: 'settings.nav.nodes', icon: Server, adminOnly: true },
  { key: 'system', labelKey: 'settings.nav.system', icon: Wrench, adminOnly: true },
  { key: 'about', labelKey: 'settings.nav.about', icon: Info },
]
const activeTab = ref('general')   // 当前设置分类（默认通用与外观）

// 应用外部指定的分类：仅接受已注册且当前用户有权限的分类，其余保持在通用页
function applyInitialTab() {
  const tab = SETTINGS_TABS.find((item) => item.key === props.initialTab)
  if (!tab || (tab.adminOnly && !isAdmin())) return
  activeTab.value = tab.key
}
applyInitialTab()   // 首次打开：窗口创建时即定位到指定分类
watch(() => props.tabJumpAt, applyInitialTab)   // 已打开窗口：跳转令牌变化时重新定位

// 面板安全：授权 IP / 绑定域名 / 密码策略 / 水印 / 标签页锁
const secForm = reactive({
  allowed_ips_text: '', allowed_domains_text: '',
  password_min_length: 8, password_complexity: false,
  watermark: '', tab_lock: false,
})
const secMsg = ref('')
const secMsgType = ref('ok')
const secSaving = ref(false)

async function loadPanelSecuritySetting() {
  if (!isFullAdmin()) return
  try {
    const data = await panelSecurityApi.get()
    const s = data.security || {}
    secForm.allowed_ips_text = (s.allowed_ips || []).join('\n')
    secForm.allowed_domains_text = (s.allowed_domains || []).join('\n')
    secForm.password_min_length = s.password_min_length || 8
    secForm.password_complexity = !!s.password_complexity
    secForm.watermark = s.watermark || ''
    secForm.tab_lock = !!s.tab_lock
  } catch (e) {
    secMsg.value = e?.response?.data?.detail || e?.message || ''
    secMsgType.value = 'err'
  }
}

function splitLines(text) {
  return String(text || '').split(/[\n,]+/).map(s => s.trim()).filter(Boolean)
}

async function savePanelSecuritySetting() {
  secSaving.value = true
  secMsg.value = ''
  try {
    const data = await panelSecurityApi.save({
      allowed_ips: splitLines(secForm.allowed_ips_text),
      allowed_domains: splitLines(secForm.allowed_domains_text),
      password_min_length: Number(secForm.password_min_length) || 8,
      password_complexity: !!secForm.password_complexity,
      watermark: secForm.watermark.trim(),
      tab_lock: !!secForm.tab_lock,
    })
    const s = data.security || {}
    secForm.allowed_ips_text = (s.allowed_ips || []).join('\n')
    secForm.allowed_domains_text = (s.allowed_domains || []).join('\n')
    secMsg.value = t('settings.panelSecuritySaved')
    secMsgType.value = 'ok'
    // 水印与标签页锁立即生效：通知全局安全状态刷新
    window.dispatchEvent(new CustomEvent('graw:panel-security-updated'))
  } catch (e) {
    secMsg.value = e?.response?.data?.detail || e?.message || ''
    secMsgType.value = 'err'
  } finally {
    secSaving.value = false
  }
}
const visibleTabs = computed(() => SETTINGS_TABS.filter((tab) => !tab.adminOnly || isAdmin()))

const { t, te } = useI18n()

// 应用显示名：按 key 从语言包推断（app.shortcut.<key> → app.winTitle.<key> → key），
// 与 App.vue 的应用清单保持一致，避免在这里再维护一份易失真的名称映射。
function appDisplayName(key) {
  const scKey = `app.shortcut.${key}`
  const winKey = `app.winTitle.${key}`
  return te(scKey) ? t(scKey) : (te(winKey) ? t(winKey) : key)
}

// 已隐藏 / 已固定到任务栏的应用清单（均按当前生效作用域读取）
const hiddenApps = computed(() => desktopPrefs.hiddenKeys.map((key) => ({ key, name: appDisplayName(key) })))
const pinnedApps = computed(() => desktopPrefs.pinnedKeys.map((key) => ({ key, name: appDisplayName(key) })))

// 恢复显示：从隐藏列表移除，应用立即回到侧边栏 / 桌面 / 全局搜索
function restoreApp(key) {
  showShortcut(key)
}

// 取消任务栏固定：应用立即从底栏移除
function unpinApp(key) {
  unpinShortcut(key)
}

// 语言括号提示的「括号内语言」选项：code 对应 settings.bracketLang，
// label 为 i18n key（在模板里用 $t(opt.label) 渲染，保证随语言切换实时更新）
const BRACKET_LANGS = [
  { code: 'both', label: 'settings.bracketLangBoth' },    // 中文原文 + 拉丁转写
  { code: 'zh', label: 'settings.bracketLangZh' },        // 仅中文原文
  { code: 'latin', label: 'settings.bracketLangLatin' },  // 仅拉丁转写
]
// 声明父组件（App.vue 窗口插槽）统一绑定的监听事件。本组件模板为双根
// （内容区 + ConfirmDialog），无法自动继承属性；全部声明为组件自定义事件后，
// Vue 不再尝试把它们落到 DOM 上，从而消除「Extraneous non-emits listener」告警。
// 其中仅 openUsers 会被本组件实际触发，其余为窗口系统公共事件。
const emit = defineEmits([
  'close', 'dirty',
  'openUsers', 'openUiSettings',
  'openTerminal', 'openEditor', 'openMedia', 'openLogs',
  'openContainerTerminal', 'openContainerDetails', 'openContainerStats', 'openContainerEdit',
  'openFiles', 'openDockerConfigEditor',
  'openAppInstall', 'openComposeEditor', 'openInstallLog', 'openReadme',
  'openTaskCenter', 'openRuntimeCreate', 'openConnectionForm',
  'openNetStorageBrowse', 'openNetStorageForm', 'openSiteEdit',
])

// 高风险操作二次确认状态（删除远程节点 / 清除安全入口等需输入面板密码）
// 注意：不能命名为 confirm，否则会遮蔽全局 window.confirm（doUpdate 仍在用）
const dangerConfirm = ref({ show: false, mode: 'password', title: '', message: '', requiredText: '', inputLabel: '', placeholder: '', confirmLabel: '', action: null })

// ShunX 安全入口状态
const entryPath = ref('')
const currentEntry = ref('')
const saving = ref(false)
const msg = ref('')
const msgType = ref('')
const origin = computed(() => window.location.origin)

// ---- Web 服务器引擎模式（NGINX / OpenResty）----
const wmMode = ref('nginx')
const wmStatus = reactive({ binary: 'nginx', available: false, nginx_available: false, openresty_available: false, conf_base: '/etc/nginx' })
const wmsaving = ref(false)
const wmmsg = ref('')
const wmmsgType = ref('')

async function loadWebMode() {
  try {
    const s = await webmodeApi.status()
    wmMode.value = s.mode || 'nginx'
    Object.assign(wmStatus, {
      binary: s.binary || 'nginx',
      available: !!s.available,
      nginx_available: !!s.nginx_available,
      openresty_available: !!s.openresty_available,
      conf_base: s.conf_base || '/etc/nginx',
    })
    wmmsg.value = ''
  } catch (e) {
    // 非管理员/接口异常时静默，不阻塞设置窗口其它功能
  }
}

async function saveWebMode() {
  if (wmsaving.value) return
  wmsaving.value = true
  wmmsg.value = ''
  try {
    const s = await webmodeApi.setMode(wmMode.value)
    wmMode.value = s.mode || wmMode.value
    Object.assign(wmStatus, {
      binary: s.binary || 'nginx',
      available: !!s.available,
      nginx_available: !!s.nginx_available,
      openresty_available: !!s.openresty_available,
      conf_base: s.conf_base || '/etc/nginx',
    })
    wmmsg.value = t('settings.webmode.saved', { bin: wmStatus.binary, dir: wmStatus.conf_base })
    wmmsgType.value = 'ok'
  } catch (e) {
    wmmsg.value = e?.response?.data?.detail || t('settings.webmode.saveFailed')
    wmmsgType.value = 'err'
  } finally {
    wmsaving.value = false
  }
}

// ---- 「作为子节点」Agent 收取模式 ----
const agentForm = reactive({ enabled: false, key: '', secret: '' })
const agentStatus = reactive({ enabled: false })
const agentSaving = ref(false)
const agentMsg = ref('')
const agentMsgType = ref('')
// secret 明文展示（一次性）：仅在「初次/重置后」允许拉取明文复制，展示后即隐藏
const agentSecretVisible = ref(false)
const agentSecretMsg = ref('')
const agentSecretMsgType = ref('')
// 拉取 secret / 复制过程中的忙态：防止并发点击
const agentSecretBusy = ref(false)

// 复制文本到剪贴板。优先 Clipboard API（仅 https/localhost 的 secure context 可用）；
// 面板常以纯 http 提供服务（如 http://ip:8041），此时 navigator.clipboard 不可用，
// 旧实现会直接报「复制失败」，故降级到隐藏 textarea + document.execCommand('copy')。
async function copyTextToClipboard(text) {
  if (navigator.clipboard && window.isSecureContext) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch (e) {
      /* 权限被拒等：降级到 execCommand，不中断流程 */
    }
  }
  return fallbackCopy(text)
}

function fallbackCopy(text) {
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.top = '-1000px'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    ta.setSelectionRange(0, text.length)
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return ok
  } catch (e) {
    return false
  }
}

// 一次性拉取子节点校验 secret 明文（供复制/眼睛查看）。后端返回即标记已展示，第二次为空。
async function fetchAgentSecret() {
  if (agentSecretBusy.value) return ''
  agentSecretBusy.value = true
  try {
    const r = await agentApi.revealSecret()
    if (r.secret) {
      agentForm.secret = r.secret
      agentSecretVisible.value = true
      agentSecretMsg.value = t('agent.secretShownOnce')
      agentSecretMsgType.value = 'ok'
      return r.secret
    }
    agentSecretVisible.value = false
    agentSecretMsg.value = t('agent.secretAlreadyShown')
    agentSecretMsgType.value = 'err'
    return ''
  } catch (e) {
    const d = e?.response?.data?.detail
    agentSecretMsg.value = (typeof d === 'string' && d) ? d : (t('agent.loadFailed') || '').replace('{error}', '')
    agentSecretMsgType.value = 'err'
    return ''
  } finally {
    agentSecretBusy.value = false
  }
}

// 复制 secret 到剪贴板；尚未拉取明文则先拉取再复制（初次/重置后触发）
async function copyAgentSecret() {
  if (agentSecretBusy.value) return
  let secret = agentForm.secret
  if (!agentSecretVisible.value || !secret) {
    secret = await fetchAgentSecret()
  }
  if (!secret) return
  const ok = await copyTextToClipboard(secret)
  agentSecretMsg.value = ok ? t('agent.copySuccess') : (t('agent.copyFailed') || '').replace('{error}', '')
  agentSecretMsgType.value = ok ? 'ok' : 'err'
}

// 眼睛按钮：切换 secret 明文可见。框内无明文但后端存有可展示 secret（初次/重置后）
// 时，先拉取一次明文再显示；其余情况仅切换当前输入框明文/密文显示。
async function toggleAgentSecret() {
  if (agentSecretBusy.value) return
  if (agentSecretVisible.value) {
    agentSecretVisible.value = false
    return
  }
  if (!agentForm.secret && agentStatus.has_secret) {
    await fetchAgentSecret()
  } else {
    agentSecretVisible.value = true
  }
}

async function loadAgentCfg() {
  try {
    const s = await agentApi.status()
    agentStatus.enabled = !!s.enabled
    agentStatus.has_secret = !!s.has_secret
    Object.assign(agentForm, {
      enabled: !!s.enabled,
      key: s.key || '',
      secret: '', // 明文不回显，留空表示保持原值
    })
    agentMsg.value = ''
  } catch (e) {
    // 非管理员 / 接口异常时静默，不阻塞设置窗口
  }
}

// 生成随机成对密钥并将「启用」打开，方便快速接入
function genAgentKey() {
  const rand = (chars) => {
    // 安全：成对密钥 / secret 属安全上下文，必须用加密安全的随机源。
    // 现代浏览器均支持 Web Crypto（getRandomValues），不再回退 Math.random。
    const bytes = new Uint8Array(chars)
    try {
      window.crypto.getRandomValues(bytes)
    } catch (e) {
      // 理论上不会发生（非 HTTPS 环境 Web Crypto 仍可用），仅兜底阻止崩溃
      return ''
    }
    // 转 URL-safe 字符：每字节扩成 base64url 片段，保证无特殊符号
    return Array.from(bytes, (b) =>
      'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'[b % 64]
    ).join('')
  }
  agentForm.key = rand(16)
  agentForm.secret = rand(32)
  agentForm.enabled = true
  agentMsg.value = ''
}

async function saveAgentCfg() {
  if (agentSaving.value) return
  if (agentForm.enabled) {
    if (!agentForm.key.trim()) {
      agentMsg.value = t('agent.keyRequired')
      agentMsgType.value = 'err'
      return
    }
    // 首次启用 / 需更换 secret 时必须非空；「已配置过再编辑」可留空保持原值
    if (!agentForm.secret.trim() && !agentStatus.has_secret) {
      agentMsg.value = t('agent.secretRequired')
      agentMsgType.value = 'err'
      return
    }
  }
  agentSaving.value = true
  agentMsg.value = ''
  try {
    const res = await agentApi.save({
      enabled: !!agentForm.enabled,
      key: agentForm.key.trim(),
      secret: agentForm.secret.trim(), // 后端留空保持原值
    })
    agentStatus.enabled = !!res.enabled
    agentStatus.has_secret = !!res.has_secret
    agentForm.secret = '' // 保存后清空，避免编辑区残留明文
    // 初次/重置后 can_reveal 为 true → 自动拉取明文展示一次，便于复制到其它面板
    agentSecretVisible.value = false
    if (res.can_reveal) {
      await fetchAgentSecret()
    } else {
      agentSecretMsg.value = ''
    }
    agentMsg.value = t('agent.saved')
    agentMsgType.value = 'ok'
  } catch (e) {
    const d = e?.response?.data?.detail
    agentMsg.value = (typeof d === 'string' && d) ? d : (t('agent.saveFailed') || '').replace('{error}', '')
    agentMsgType.value = 'err'
  } finally {
    agentSaving.value = false
  }
}

const statusText = computed(() => {
  if (!currentEntry.value) return t('settings.shunxNotSet')
  return t('settings.shunxEnabled', { path: currentEntry.value })
})

// ---- 两步验证（2FA）----
const otpState = reactive({ enabled: false, has_secret: false })
const otpSecret = ref('')
const otpUri = ref('')
const otpUriQrFail = ref(false)
const otpCode = ref('')
const otpPassword = ref('')
const otpBusy = ref(false)
const otpMsg = ref('')
const otpMsgType = ref('')

// 二维码用外部公共服务生成（失败时回退到手动输入密钥，不影响功能）
function qrUrl(uri) {
  return `https://api.qrserver.com/v1/create-qr-code/?size=240x240&data=${encodeURIComponent(uri)}`
}

async function loadOtpStatus() {
  try {
    const st = await authApi.me2faStatus()
    otpState.enabled = !!st.otp_enabled
    otpState.has_secret = !!st.has_secret
    otpMsg.value = ''
  } catch (e) {
    // 接口异常时静默，不阻塞设置窗口
  }
}

async function otpSetup() {
  otpBusy.value = true
  otpMsg.value = ''
  otpUriQrFail.value = false
  try {
    const r = await authApi.twoFaSetup(otpPassword.value)
    otpSecret.value = r.secret
    otpUri.value = r.otpauth_uri
    otpState.has_secret = true
    otpCode.value = ''
    otpPassword.value = ''
  } catch (e) {
    otpMsg.value = e?.response?.data?.detail || '生成失败'
    otpMsgType.value = 'err'
  } finally {
    otpBusy.value = false
  }
}

async function otpEnable() {
  if (otpBusy.value) return
  otpBusy.value = true
  otpMsg.value = ''
  try {
    await authApi.twoFaEnable(otpCode.value)
    otpState.enabled = true
    otpSecret.value = ''
    otpUri.value = ''
    otpCode.value = ''
    otpMsg.value = '两步验证已启用'
    otpMsgType.value = 'ok'
  } catch (e) {
    otpMsg.value = e?.response?.data?.detail || '启用失败'
    otpMsgType.value = 'err'
  } finally {
    otpBusy.value = false
  }
}

async function otpDisable() {
  if (otpBusy.value) return
  otpBusy.value = true
  otpMsg.value = ''
  try {
    await authApi.twoFaDisable(otpCode.value)
    otpState.enabled = false
    otpState.has_secret = false
    otpCode.value = ''
    otpMsg.value = '两步验证已关闭'
    otpMsgType.value = 'ok'
  } catch (e) {
    otpMsg.value = e?.response?.data?.detail || '关闭失败'
    otpMsgType.value = 'err'
  } finally {
    otpBusy.value = false
  }
}

// ---- OAuth2.0 登录（仅管理员） ----
// GitHub 模板：一键填充授权 / 令牌 / 用户信息地址与常用 scope、用户名映射字段。
// client_secret 不回传：留空保存表示保持原密钥。
const OAUTH_GITHUB_TEMPLATE = {
  provider_name: 'GitHub',
  auth_url: 'https://github.com/login/oauth/authorize',
  token_url: 'https://github.com/login/oauth/access_token',
  userinfo_url: 'https://api.github.com/user',
  scopes: 'read:user user:email',
  username_field: 'login',
}
const oauthForm = reactive({
  enabled: false,
  provider_name: '',
  client_id: '',
  client_secret: '',
  has_secret: false,
  auth_url: '',
  token_url: '',
  userinfo_url: '',
  scopes: '',
  username_field: 'login',
  auto_create: false,
  bind_username: '',
  bind_identity: '',
})
const oauthTemplate = ref('custom')
const oauthSaving = ref(false)
const oauthMsg = ref('')
const oauthMsgType = ref('')
// 回调地址以后端推导值为准（反向代理 / 开发代理下 location.origin 可能不是后端对外地址）
const oauthCallback = ref(`${location.origin}/api/auth/oauth/callback`)

async function loadOAuth() {
  try {
    const c = await authApi.oauthConfig()
    Object.assign(oauthForm, {
      enabled: !!c.enabled,
      provider_name: c.provider_name || '',
      client_id: c.client_id || '',
      client_secret: '',                       // 密钥只存后端，前端永远从空开始
      has_secret: !!c.has_secret,
      auth_url: c.auth_url || '',
      token_url: c.token_url || '',
      userinfo_url: c.userinfo_url || '',
      scopes: c.scopes || '',
      username_field: c.username_field || 'login',
      auto_create: !!c.auto_create,
      bind_username: c.bind_username || '',
      bind_identity: c.bind_identity || '',
    })
    if (c.callback_url) oauthCallback.value = c.callback_url
  } catch (e) {
    // 读取失败时静默：不影响设置窗口其它区块
  }
}

function applyOAuthTemplate(value) {
  if ((value || oauthTemplate.value) === 'github') {
    Object.assign(oauthForm, OAUTH_GITHUB_TEMPLATE)
  }
}

async function saveOAuth() {
  if (oauthSaving.value) return
  oauthSaving.value = true
  oauthMsg.value = ''
  try {
    const res = await authApi.saveOAuthConfig({
      enabled: !!oauthForm.enabled,
      provider_name: oauthForm.provider_name,
      client_id: oauthForm.client_id,
      client_secret: oauthForm.client_secret,
      auth_url: oauthForm.auth_url,
      token_url: oauthForm.token_url,
      userinfo_url: oauthForm.userinfo_url,
      scopes: oauthForm.scopes,
      username_field: oauthForm.username_field,
      auto_create: !!oauthForm.auto_create,
      bind_username: oauthForm.bind_username,
      bind_identity: oauthForm.bind_identity,
    })
    const c = res?.config || {}
    oauthForm.client_secret = ''
    oauthForm.has_secret = !!c.has_secret
    oauthForm.enabled = !!c.enabled
    oauthMsg.value = t('settings.oauthSaved')
    oauthMsgType.value = 'ok'
  } catch (e) {
    const d = e?.response?.data?.detail
    oauthMsg.value = (typeof d === 'string' && d) ? d : t('settings.oauthSaveFailed', { error: e?.message || '' })
    oauthMsgType.value = 'err'
  } finally {
    oauthSaving.value = false
  }
}

async function copyOAuthCallback() {
  const text = oauthCallback.value
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
    } else {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.style.cssText = 'position:fixed; left:-9999px; top:0; opacity:0;'
      document.body.appendChild(ta)
      ta.select()
      document.execCommand('copy')
      document.body.removeChild(ta)
    }
    oauthMsg.value = t('settings.oauthCallbackCopied')
    oauthMsgType.value = 'ok'
  } catch (e) {
    oauthMsg.value = t('settings.oauthCopyFailed')
    oauthMsgType.value = 'err'
  }
}

// ---- 回收站设置（仅管理员） ----
const rcForm = reactive({ enabled: true, autoDelete: true, days: 30 })
const rcSaving = ref(false)
const rcMsg = ref('')
const rcMsgType = ref('')

async function loadRecycle() {
  try {
    const cfg = await recycleApi.config()
    rcForm.enabled = !!cfg.enabled
    rcForm.autoDelete = !!cfg.auto_delete
    rcForm.days = cfg.auto_delete_days || 30
  } catch (e) {
    // 接口异常时静默，不阻塞设置窗口其它功能
  }
}

async function saveRecycle() {
  if (rcSaving.value) return
  // 表单校验：保留天数限制 1-365
  const days = rcForm.days
  if (!days || days < 1 || days > 365 || !Number.isInteger(days)) {
    rcMsg.value = t('recycle.daysInvalid')
    rcMsgType.value = 'err'
    return
  }
  rcSaving.value = true
  rcMsg.value = ''
  try {
    await recycleApi.saveConfig({ enabled: !!rcForm.enabled, auto_delete: !!rcForm.autoDelete, auto_delete_days: days })
    rcMsg.value = t('recycle.saved')
    rcMsgType.value = 'ok'
  } catch (e) {
    const d = e?.response?.data?.detail
    rcMsg.value = (typeof d === 'string' && d) ? d : t('recycle.saveFailed', { error: e?.message || '' })
    rcMsgType.value = 'err'
  } finally {
    rcSaving.value = false
  }
}

// ---- 应用接口开放协议（GPOP）：插件功能总开关 ----
const pluginForm = reactive({ enabled: true })
const pluginSaving = ref(false)
const pluginMsg = ref('')
const pluginMsgType = ref('')

async function loadPluginSettings() {
  try {
    const s = await pluginApi.settings()
    pluginForm.enabled = !!s.enabled
    pluginMsg.value = ''
  } catch (e) {
    // 接口失败说明后端不支持/不可达：保持默认开启，不阻塞设置窗口
  }
}

async function savePluginSettings() {
  if (pluginSaving.value) return
  pluginSaving.value = true
  pluginMsg.value = ''
  try {
    const s = await pluginApi.saveSettings(!!pluginForm.enabled)
    pluginForm.enabled = !!s.enabled
    // 关闭/开启需重启面板才完全生效，明确提示避免误以为即时切换
    pluginMsg.value = t('plugins.needRestart')
    pluginMsgType.value = 'ok'
  } catch (e) {
    const d = e?.response?.data?.detail
    pluginMsg.value = (typeof d === 'string' && d) ? d : t('plugins.saveFailed', { error: e?.message || '' })
    pluginMsgType.value = 'err'
  } finally {
    pluginSaving.value = false
  }
}

// ---- 关于：项目与社区链接 ----
// nameKey 为多语言键，url 为固定外链；集中在此便于维护与扩展
const aboutLinks = [
  { key: 'donate', nameKey: 'Graw Web', url: 'https://graw.shunx.top/' },
  { key: 'donate', nameKey: 'settings.about.donate', url: 'https://ifdian.net/a/shunianssy' },
  { key: 'github', nameKey: 'settings.about.githubSource', url: 'https://github.com/wuhulab/Graw' },
  { key: 'appstore', nameKey: 'settings.about.appStore', url: 'https://github.com/wuhulab/Graw-app-store' },
  { key: 'yuyun', nameKey: '雨云-便宜服务器购买', url: 'https://www.rainyun.com/NjQwNjg5_' },
  { key: 'docker', nameKey: 'settings.about.docker', url: 'https://hub.docker.com/repository/docker/shunx/graw/general' },
  { key: 'wuhulab', nameKey: 'settings.about.wuhulab', url: 'https://github.com/wuhulab/' },
  { key: 'sponsor', nameKey: 'settings.about.sponsorFai', url: 'https://fai.shunx.top/' },
  { key: 'qq1', nameKey: 'settings.about.qqYearnstudio', url: 'https://qm.qq.com/cgi-bin/qm/qr?k=tBGCIw9wWxxvR8Y37HzQYVu6IXA6ewCf&jump_from=webapi&authKey=IyaUqb5UDh/VFbNJ4YGEOMChPr6HUpGBeBzz8zweQeFHV8RsiHFiK4xJ1IXR/Y1x' },
  { key: 'qq2', nameKey: 'settings.about.qqSbox', url: 'https://qm.qq.com/cgi-bin/qm/qr?k=qMHdqob8wFPfeKNjWCgVB2k3EQD90KaL&jump_from=webapi&authKey=k0gFk6S1kjJFYSYzDU9pCFjpNdCmjGvaAAABo2WOuH/lKMGonWwXkqMFNDn0mVov' },
  { key: 'qq3', nameKey: 'settings.about.qqFox', url: 'https://qm.qq.com/cgi-bin/qm/qr?k=0BEct4NXBJ9b628GLej_4_W9W4KBvOXk&jump_from=webapi&authKey=UJWc1dTVUj98iwOadM5fOw7tP2+s/xnN1oG1JiOlMUvjWCYFgwK2ygXIEaYq6uen' },
  { key: 'shunx', nameKey: 'settings.about.shunxTeam', url: 'https://www.shunx.top/' },
  { key: 'bili', nameKey: 'settings.about.bilibili', url: 'https://space.bilibili.com/3546925812943471' },
  { key: 'bili2', nameKey: 'settings.about.bilibili2', url: 'https://space.bilibili.com/3493133419546943' },
  { key: 'contributor', nameKey: 'settings.about.contributor', url: 'https://github.com/shunianssy' },
]

// 面板版本号：来自公开接口 /api/health，加载失败时静默留空（不阻塞页面）
const panelVersion = ref('')
async function loadVersion() {
  try {
    const res = await panelApi.health()
    panelVersion.value = res.version || ''
    window.__GRAW_VERSION__ = panelVersion.value   // 供全局错误日志附带版本号
  } catch (e) {
    // 版本号获取失败不影响设置窗口其它功能，仅隐藏版本行
    panelVersion.value = ''
  }
}

// ---- 面板版本更新检测与一键更新 ----
// 仅管理员可更新（后端 /api/update 挂 ADMIN 依赖）；检测失败时静默隐藏更新区
const updateAvailable = ref(false)
const canUpdate = ref(false) // compose 与官方镜像 docker run 部署支持面板内一键更新
const latestVersion = ref('')
const updateChecked = ref(false) // 是否已完成版本检测（区分「未检测」与「已是最新」）
const updating = ref(false)
const updateMsg = ref('')
const updateMsgType = ref('')

async function loadUpdateStatus() {
  try {
    const res = await updateApi.status()
    updateAvailable.value = !!res.update_available
    canUpdate.value = !!res.update_available && res.deploy_mode === 'docker' &&
      (res.deploy_detail === 'compose' || res.deploy_detail === 'docker-run')
    latestVersion.value = res.latest_version || ''
    updateChecked.value = true
  } catch (e) {
    // 网络/权限异常（如非管理员）时静默，不显示任何更新提示
    updateAvailable.value = false
    canUpdate.value = false
    updateChecked.value = false
  }
}

async function doUpdate() {
  if (updating.value) return
  if (!confirm(t('settings.about.updateConfirm', { version: latestVersion.value }))) return
  updating.value = true
  updateMsg.value = ''
  try {
    const res = await updateApi.apply()
    updateMsg.value = res.message || t('settings.about.updateStarted')
    updateMsgType.value = 'ok'
  } catch (e) {
    updateMsg.value = e?.response?.data?.detail || t('settings.about.updateFailed')
    updateMsgType.value = 'err'
  } finally {
    updating.value = false
  }
}

// ---- 多机（多节点）管理 ----
const nodesList = ref([])
const currentId = ref('local')
const loadingNodes = ref(false)
const nodeLoadError = ref('')
const connMsg = ref('')
const connMsgType = ref('')
const current = computed(() => {
  const cur = nodesList.value.find((n) => n.id === currentId.value)
  return cur || { id: 'local', name: 'local', type: 'local' }
})
const showEditor = ref(false)
const editingId = ref(null)
const form = reactive({ id: '', name: '', host: '', port: 22, user: '', auth: 'password', password: '', key_path: '', agent_enabled: false, agent_port: 8000, agent_key: '', agent_secret: '', group: '', tags: '' })
const savingNode = ref(false)
const testingId = ref('')
const editorMsg = ref('')
const editorMsgType = ref('')

async function loadNodes() {
  if (loadingNodes.value) return
  loadingNodes.value = true
  nodeLoadError.value = ''
  try {
    await refreshNodes()
    nodesList.value = nodesStore.list
    currentId.value = nodesStore.currentId
  } catch (e) {
    nodeLoadError.value = t('nodes.loadFailed', { error: e?.response?.data?.detail || e.message })
  } finally {
    loadingNodes.value = false
  }
}

function startAdd() {
  editingId.value = null
  Object.assign(form, { id: '', name: '', host: '', port: 22, user: '', auth: 'password', password: '', key_path: '', agent_enabled: false, agent_port: 8000, agent_key: '', agent_secret: '', group: '', tags: '' })
  editorMsg.value = ''
  showEditor.value = true
}

function startEdit(n) {
  editingId.value = n.id
  // 密钥/校验 secret 出于安全不回传列表，编辑时留空表示「保持原值」
  Object.assign(form, {
    id: n.id,
    name: n.name,
    host: n.host,
    port: n.port,
    user: n.user,
    auth: n.auth,
    password: '',
    key_path: n.key_path || '',
    agent_enabled: !!n.agent_enabled,
    agent_port: n.agent_port || 8000,
    agent_key: '',
    agent_secret: '',
    group: n.group || '',
    tags: (n.tags || []).join(', '),
  })
  editorMsg.value = ''
  showEditor.value = true
}

function cancelEdit() {
  showEditor.value = false
  editorMsg.value = ''
}

async function saveNode() {
  if (savingNode.value) return
  const name = (form.name || '').trim()
  const host = (form.host || '').trim()
  const user = (form.user || '').trim()
  if (!name) return editorError(t('nodes.nameRequired'))
  if (!host) return editorError(t('nodes.hostRequired'))
  if (!user) return editorError(t('nodes.userRequired'))
  if (form.auth === 'key' && !(form.key_path || '').trim()) return editorError(t('nodes.keyRequired'))
  if (form.agent_enabled) {
    if (!(form.agent_key || '').trim()) return editorError(t('nodes.agentKeyRequired'))
    // agent_secret：新增必须填；编辑可留空表示保持原值
    if (!editingId.value && !(form.agent_secret || '').trim()) return editorError(t('nodes.agentSecretRequired'))
  }
  editorMsg.value = ''
  editorMsgType.value = ''
  savingNode.value = true
  try {
    const body = {
      name,
      host,
      port: form.port || 22,
      user,
      auth: form.auth,
      password: form.password || '',
      key_path: (form.key_path || '').trim(),
      agent_port: form.agent_port || 8000,
      agent_key: form.agent_enabled ? (form.agent_key || '').trim() : '',
      agent_secret: form.agent_enabled ? (form.agent_secret || '').trim() : '',
      agent_enabled: !!form.agent_enabled,
      group: (form.group || '').trim(),
      tags: (form.tags || '').split(',').map((s) => s.trim()).filter(Boolean),
    }
    if (editingId.value) {
      await nodesApi.update(editingId.value, body)
    } else {
      await nodesApi.create(body)
    }
    await loadNodes()
    showEditor.value = false
    editorMsg.value = t('nodes.saved')
    editorMsgType.value = 'ok'
  } catch (e) {
    editorError(t('nodes.saveFailed', { error: e?.response?.data?.detail || e.message }))
  } finally {
    savingNode.value = false
  }
}

function editorError(msg) {
  editorMsg.value = msg
  editorMsgType.value = 'err'
  return false
}

async function switchNode(n) {
  if (n.id === currentId.value) return
  try {
    await setCurrentNode(n.id)
    currentId.value = nodesStore.currentId
    editorMsg.value = t('nodes.switched', { name: n.name })
    editorMsgType.value = 'ok'
  } catch (e) {
    editorError(t('nodes.switchFailed', { error: e?.response?.data?.detail || e.message }))
  }
}

async function testNode(n) {
  if (testingId.value) return
  testingId.value = n.id
  connMsg.value = ''
  connMsgType.value = ''
  try {
    const res = await nodesApi.test(n.id)
    connMsg.value = res.ok ? t('nodes.testOk') : t('nodes.testFail', { error: res.message || '' })
    connMsgType.value = res.ok ? 'ok' : 'err'
  } catch (e) {
    connMsg.value = t('nodes.testFail', { error: e?.response?.data?.detail || e.message })
    connMsgType.value = 'err'
  } finally {
    testingId.value = ''
  }
}

function removeNode(n) {
  // 高风险操作：删除远程节点需输入面板密码确认后才真正执行
  dangerConfirm.value = {
    show: true,
    mode: 'password',
    title: t('confirmDanger.deleteNodeTitle'),
    message: t('confirmDanger.deleteNodeMsg', { name: n.name }),
    requiredText: '',
    inputLabel: t('confirmDanger.inputPwdLabel'),
    placeholder: t('confirmDanger.inputPwdPlaceholder'),
    confirmLabel: t('common.delete'),
    action: { type: 'node', node: n }
  }
}

onMounted(() => {
  // 并行加载各区块数据：多机管理、Web 模式等不再被前置串行请求阻塞
  loadVersion()
  loadUpdateStatus()
  loadOtpStatus()
  // ShunX 安全入口配置（自身独立加载，失败不阻塞其它区块）
  shunxApi.config()
    .then((config) => {
      currentEntry.value = config.entry_path || ''
      entryPath.value = currentEntry.value
    })
    .catch(() => {
      currentEntry.value = ''
    })
  if (isAdmin()) loadNodes()
  if (isAdmin()) loadWebMode()
  if (isFullAdmin()) loadOAuth()
  if (isAdmin()) loadAgentCfg()
  if (isAdmin()) loadRecycle()
  if (isAdmin()) loadPluginSettings()
  if (isAdmin()) loadPanelSecuritySetting()
})

// 切换界面语言
function changeLocale(code) {
  setLocale(code)
}

async function saveEntry() {
  if (saving.value) return
  saving.value = true
  msg.value = ''
  try {
    const res = await shunxApi.update(entryPath.value)
    const config = res.config || {}
    currentEntry.value = config.entry_path || ''
    entryPath.value = currentEntry.value
    msg.value = currentEntry.value
      ? t('settings.entrySet', { url: `${origin.value}/${currentEntry.value}` })
      : t('settings.entryCleared')
    msgType.value = 'ok'
  } catch (e) {
    msg.value = e?.response?.data?.detail || t('settings.saveFailed')
    msgType.value = 'err'
  } finally {
    saving.value = false
  }
}

function clearEntry() {
  // 高风险配置变更：清除安全入口后任何设备可直接访问登录页，需输入面板密码确认
  dangerConfirm.value = {
    show: true,
    mode: 'password',
    title: '清除安全入口确认',
    message: '清除 ShunX 安全入口后，任何设备将可直接访问登录页面。\n请输入面板密码以确认。',
    requiredText: '',
    inputLabel: t('confirmDanger.inputPwdLabel'),
    placeholder: t('confirmDanger.inputPwdPlaceholder'),
    confirmLabel: '清除',
    action: { type: 'entry' }
  }
}

// ConfirmDialog 密码校验通过后的回调：按 action.type 真正执行高风险操作
async function doConfirm() {
  const a = dangerConfirm.value.action
  dangerConfirm.value.show = false
  if (!a) return
  if (a.type === 'node') {
    try {
      await nodesApi.delete(a.node.id)
      await loadNodes()
    } catch (e) {
      editorError(t('nodes.deleteFailed', { error: e?.response?.data?.detail || e.message }))
    }
  } else if (a.type === 'entry') {
    await clearEntryNow()
  }
}

// 真正执行清除安全入口（密码已通过校验，原 clearEntry 的业务逻辑）
async function clearEntryNow() {
  if (saving.value) return
  saving.value = true
  msg.value = ''
  try {
    await shunxApi.update('')
    currentEntry.value = ''
    entryPath.value = ''
    msg.value = t('settings.entryCleared')
    msgType.value = 'ok'
  } catch (e) {
    msg.value = e?.response?.data?.detail || t('settings.clearFailed')
    msgType.value = 'err'
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.ui-label { display: block; margin: 8px 0 4px; font-size: 12px; color: var(--g-text-secondary); }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace; }
/* ---- 设置窗口外壳：左侧分类导航 + 右侧内容 ---- */
.settings-root {
  display: flex;
  height: 100%;
  background: var(--g-surface-soft);
}
.settings-nav {
  display: flex;
  flex-direction: column;
  gap: 4px;
  width: 148px;
  flex-shrink: 0;
  padding: 14px 8px;
  background: var(--g-sidebar);
  border-right: 1px solid var(--g-border-soft);
  overflow-y: auto;
}
.settings-nav-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border: none;
  border-radius: 8px;
  background: transparent;
  color: var(--g-text-secondary);
  font-size: 12.5px;
  font-family: inherit;
  text-align: left;
  cursor: pointer;
}
.settings-nav-item:hover { background: var(--g-hover); color: var(--g-text); }
.settings-nav-item.active { background: #0a84ff; color: #fff; font-weight: 600; }
.settings-body { flex: 1; min-width: 0; display: flex; flex-direction: column; }

/* 主题 / 界面形态选择卡片 */
.choice-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}
.choice-card {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 6px;
  padding: 12px;
  border: 1px solid var(--g-border);
  border-radius: 10px;
  background: var(--g-surface);
  color: var(--g-text-secondary);
  font-family: inherit;
  text-align: left;
  cursor: pointer;
  transition: border-color 0.15s, background 0.15s, color 0.15s;
}
.choice-card:hover { border-color: rgba(10, 132, 255, 0.45); }
.choice-card.active {
  border-color: #0a84ff;
  background: rgba(10, 132, 255, 0.08);
  color: var(--g-text-selected);
}
.choice-card .choice-name { font-size: 12.5px; font-weight: 600; color: var(--g-text); }
.choice-card.active .choice-name { color: var(--g-text-selected); }
.choice-card .choice-desc { font-size: 11px; line-height: 1.5; color: var(--g-text-muted); }

/* 下拉选择：与原输入框一致的圆角与聚焦效果 */
.settings-select {
  width: 100%;
  padding: 8px 10px;
  font-size: 12px;
  font-family: inherit;
  color: var(--g-text);
  background: var(--g-surface);
  border: 1px solid var(--g-border);
  border-radius: 8px;
  outline: none;
  cursor: pointer;
}
.settings-select:focus {
  border-color: #0a84ff;
  box-shadow: 0 0 0 3px rgba(10, 132, 255, 0.15);
}

/* 窄屏（手机窗口全屏）：分类导航改为顶部横向标签，避免挤压内容 */
@media (max-width: 600px) {
  .settings-root { flex-direction: column; }
  .settings-nav {
    flex-direction: row;
    width: 100%;
    padding: 8px;
    border-right: none;
    border-bottom: 1px solid var(--g-border-soft);
    overflow-x: auto;
    overflow-y: hidden;
  }
  .settings-nav-item { white-space: nowrap; flex-shrink: 0; }
  .choice-grid { grid-template-columns: 1fr; }
}

.block {
  background: var(--g-surface);
  border-radius: 10px;
  padding: 12px 14px;
  border: 1px solid var(--g-border-soft);
}
.block-title {
  font-size: 12px;
  font-weight: 600;
  color: var(--g-text);
  margin-bottom: 10px;
}
.row {
  display: flex;
  align-items: center;
  padding: 6px 0;
  font-size: 12px;
}
.switch-label {
  display: flex;
  align-items: center;
  gap: 8px;
  cursor: pointer;
  color: var(--g-text);
}
.switch-label input {
  width: 16px;
  height: 16px;
  cursor: pointer;
}
/* 语言括号提示区块：行内小标签与灰色说明文字 */
.row-label {
  color: var(--g-text-muted);
}
.hint {
  font-size: 11px;
  color: var(--g-text-muted);
  line-height: 1.6;
  margin-top: 2px;
}
.btn {
  padding: 6px 14px;
  font-size: 12px;
  color: #fff;
  background: #0a84ff;
  border: none;
  border-radius: 8px;
  cursor: pointer;
}
.btn:hover:not(:disabled) { background: #006ee6; }
.btn:disabled { opacity: 0.6; cursor: not-allowed; }
.btn-danger {
  background: #e5484d;
}
.btn-danger:hover:not(:disabled) { background: #d63d42; }
.status-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  display: inline-block;
}
.status-dot.on { background: var(--g-text-success); }
.status-dot.off { background: var(--g-text-danger); }
input {
  width: 100%;
  padding: 8px 10px;
  font-size: 12px;
  font-family: inherit;
  color: var(--g-text);
  border: 1px solid var(--g-border);
  border-radius: 8px;
  outline: none;
  box-sizing: border-box;
}
input:focus {
  border-color: #0a84ff;
  box-shadow: 0 0 0 3px rgba(10,132,255,0.15);
}
/* OAuth2 配置表单：两列（标签 + 输入控件），窄屏自动单列 */
.oauth-grid {
  display: grid;
  grid-template-columns: 120px minmax(0, 1fr);
  gap: 8px 10px;
  align-items: center;
  margin-top: 8px;
}
.oauth-grid > label {
  font-size: 11px;
  color: var(--g-text-muted);
}
.oauth-select {
  padding: 7px 10px;
  font-size: 12px;
  font-family: inherit;
  color: var(--g-text);
  background: var(--g-surface);
  border: 1px solid var(--g-border);
  border-radius: 8px;
  outline: none;
}
.oauth-select:focus {
  border-color: #0a84ff;
  box-shadow: 0 0 0 3px rgba(10,132,255,0.15);
}
@media (max-width: 600px) {
  .oauth-grid { grid-template-columns: 1fr; }
}
.msg {
  font-size: 12px;
  border-radius: 6px;
  padding: 6px 8px;
}
.msg.ok {
  color: var(--g-text-success);
  background: rgba(10,132,255,0.08);
  border: 1px solid rgba(10,132,255,0.25);
}
.msg.err {
  color: var(--g-text-danger);
  background: rgba(255,59,48,0.08);
  border: 1px solid rgba(255,59,48,0.2);
}
/* ---- 多机（多节点）管理 ---- */
.node-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 8px;
  background: var(--g-surface-muted);
  border-radius: 8px;
  border: 1px solid var(--g-border-soft);
}
.tag {
  font-size: 10px;
  padding: 1px 7px;
  border-radius: 999px;
  flex-shrink: 0;
}
.tag-local {
  color: var(--g-text-success);
  background: rgba(10,125,59,0.12);
}
.tag-remote {
  color: var(--g-text-selected);
  background: rgba(10,132,255,0.12);
}
.tag-current {
  color: #fff;
  background: #0a84ff;
}
.tag-agenty {
  color: var(--g-text-selected);
  background: rgba(10,132,255,0.12);
}
.btn-mini {
  padding: 3px 10px;
  font-size: 11px;
}
.editor {
  margin-top: 10px;
  padding: 10px;
  background: var(--g-surface-muted);
  border-radius: 8px;
  border: 1px solid var(--g-border-soft);
}
/* ---- 关于（About）---- */
.about-version {
  font-size: 12px;
  color: var(--g-text);
  margin-bottom: 10px;
}
.about-version-val {
  font-weight: 600;
  color: var(--g-text-selected);
}
/* 版本更新提示 */
.update-hint {
  margin-left: 6px;
  font-size: 11px;
  color: var(--g-text-danger);
}
.update-latest {
  margin-left: 6px;
  font-size: 11px;
  color: var(--g-text-success);
}
.btn-update {
  margin-left: 8px;
  padding: 3px 12px;
  font-size: 11px;
  background: #e5484d;
}
.btn-update:hover:not(:disabled) { background: #d63d42; }
.btn-update:disabled { opacity: 0.6; cursor: not-allowed; }
.about-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.about-link {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 10px;
  background: var(--g-surface-muted);
  border: 1px solid var(--g-border-soft);
  border-radius: 8px;
  text-decoration: none;
  color: var(--g-text);
  transition: background 0.15s;
}
.about-link:hover {
  background: rgba(10,132,255,0.06);
  border-color: rgba(10,132,255,0.25);
}
.about-name {
  font-size: 12px;
  font-weight: 500;
  flex-shrink: 0;
}
.about-url {
  font-size: 11px;
  color: var(--g-text-selected);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 60%;
}
/* 赞助商推广位：中性色卡片 + 选中蓝链接，遵守全站字体颜色约束 */
.sponsor-card {
  margin-top: 12px;
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 8px;
  background: var(--g-surface-muted);
  border: 1px solid var(--g-border-soft);
  border-radius: 10px;
}
.sponsor-head {
  display: flex;
  align-items: center;
  gap: 8px;
}
.sponsor-tag {
  padding: 1px 6px;
  font-size: 11px;
  font-weight: 600;
  color: var(--g-text-selected);
  border: 1px solid var(--g-border-soft);
  border-radius: 4px;
}
.sponsor-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--g-text);
}
.sponsor-desc {
  font-size: 11px;
  line-height: 1.6;
  color: var(--g-text-muted);
}
</style>
