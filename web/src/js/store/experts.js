import Alpine from 'alpinejs'
import { authHeaders } from '../utils.js'
import { readHTTPErrorMessage } from '../http_error.mjs'

const isMatch = (expert, query, text) => {
  if (!query) return true
  const tokens = query.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (tokens.length === 0) return true

  const fields = [
    text(expert.displayName),
    text(expert.description),
    expert.displayName?.zh,
    expert.displayName?.en,
    expert.description?.zh,
    expert.description?.en,
    expert.package_title_zh,
    expert.package_title,
    expert.package_name,
    expert.plugin_name,
    expert.id,
    expert.expert_id,
    expert.entryAgent,
    ...(expert.members || []),
    ...(expert.topics || []),
    ...(expert.departments || []),
  ].map(value => String(value || '').toLowerCase())

  return tokens.every(token => fields.some(f => f.includes(token)))
}

Alpine.store('experts', {
  list: [],             // /v1/experts 返回的可运行专家列表
  catalog: [],          // /v1/experts/catalog 返回的发现目录列表
  diagnostics: [],
  loading: false,
  loaded: false,
  catalogLoading: false,
  catalogLoaded: false,
  error: '',
  query: '',
  expertQuery: '',
  teamQuery: '',
  filter: 'all',
  starting: false,
  installing: {},       // catalog_id -> true
  _gen: 0,

  // 四维分类词表（继承官方 taxonomy.yaml）
  taxonomy: null,
  facetKeys: ['topic', 'department', 'industry', 'life'],
  facets: {
    expert: { topic: '', department: '', industry: '', life: '' },
    team: { topic: '', department: '', industry: '', life: '' },
  },
  facetExpanded: {
    expert: { topic: false, department: false, industry: false, life: false },
    team: { topic: false, department: false, industry: false, life: false },
  },

  get hasExperts() {
    return this.catalog.some(e => e.type === 'agent') || this.list.some(e => e.type === 'agent')
  },

  get hasTeams() {
    return this.catalog.some(e => e.type === 'team') || this.list.some(e => e.type === 'team')
  },

  entryFacet(expert, key) {
    const m = {
      topic: expert.topics || [],
      department: expert.departments || [],
      industry: expert.industries || [],
      life: expert.life || [],
    }
    return m[key] || []
  },

  facetLabel(key, id) {
    const l = this.taxonomy?.values?.[key]?.[id]
    if (!l) return id
    const lang = Alpine.store('i18n')?.lang || 'zh'
    return lang === 'zh' ? (l.zh || l.en) : (l.en || l.zh)
  },

  facetTitle(key) {
    return Alpine.store('i18n')?.t('plugins_facet_' + key)
  },

  setFacet(section, key, val) {
    if (this.facets[section]) {
      this.facets[section][key] = val
    }
  },

  clearFilters(section) {
    if (section === 'expert') {
      this.expertQuery = ''
      this.facets.expert = { topic: '', department: '', industry: '', life: '' }
    } else if (section === 'team') {
      this.teamQuery = ''
      this.facets.team = { topic: '', department: '', industry: '', life: '' }
    }
  },

  hasActiveFacet(section) {
    const f = this.facets[section]
    return f ? Object.values(f).some(v => !!v) : false
  },

  activeFacets(section) {
    const out = []
    const f = this.facets[section]
    if (!f) return out
    for (const k of this.facetKeys) {
      if (f[k]) {
        out.push({
          key: k,
          id: f[k],
          title: this.facetTitle(k),
          label: this.facetLabel(k, f[k]),
        })
      }
    }
    return out
  },

  facetCounts(section, key) {
    if (!this.taxonomy?.values?.[key]) return []
    const type = section === 'team' ? 'team' : 'agent'
    const q = (section === 'team' ? this.teamQuery : this.expertQuery).trim().toLowerCase()
    const sourceList = (this.catalog.length > 0 ? this.catalog : this.list).filter(e => (e.type || 'agent') === type)

    let base = sourceList.filter(e => isMatch(e, q, v => this.text(v)))
    const f = this.facets[section] || {}
    for (const otherKey of this.facetKeys) {
      if (otherKey !== key && f[otherKey]) {
        base = base.filter(e => this.entryFacet(e, otherKey).includes(f[otherKey]))
      }
    }

    const counts = {}
    for (const e of base) {
      for (const val of this.entryFacet(e, key)) {
        counts[val] = (counts[val] || 0) + 1
      }
    }

    const out = []
    for (const id of Object.keys(this.taxonomy.values[key])) {
      const c = counts[id] || 0
      if (c > 0 || f[key] === id) {
        out.push({ id, label: this.facetLabel(key, id), count: c })
      }
    }
    return out.sort((a, b) => b.count - a.count)
  },

  visibleFacetItems(section, key) {
    const items = this.facetCounts(section, key)
    if (this.facetExpanded[section]?.[key]) return items
    return items.slice(0, 10)
  },

  get expertList() {
    const q = this.expertQuery.trim().toLowerCase()
    const f = this.facets.expert || {}
    let items = (this.catalog.length > 0 ? this.catalog : this.list).filter(e => (e.type || 'agent') === 'agent')
    if (q) {
      items = items.filter(e => isMatch(e, q, v => this.text(v)))
    }
    for (const k of this.facetKeys) {
      if (f[k]) {
        items = items.filter(e => this.entryFacet(e, k).includes(f[k]))
      }
    }
    return items
  },

  get teamList() {
    const q = this.teamQuery.trim().toLowerCase()
    const f = this.facets.team || {}
    let items = (this.catalog.length > 0 ? this.catalog : this.list).filter(e => e.type === 'team')
    if (q) {
      items = items.filter(e => isMatch(e, q, v => this.text(v)))
    }
    for (const k of this.facetKeys) {
      if (f[k]) {
        items = items.filter(e => this.entryFacet(e, k).includes(f[k]))
      }
    }
    return items
  },

  packageList(section) {
    const sourceItems = section === 'team' ? this.teamList : this.expertList
    const packageMap = new Map()
    for (const item of sourceItems) {
      const catId = item.catalog_id || item.plugin_id || item.package_name || item.id
      if (!packageMap.has(catId)) {
        packageMap.set(catId, {
          id: catId,
          catalog_id: catId,
          package_name: item.package_name || item.plugin_name || '',
          package_title: item.package_title || item.plugin_name || item.package_name || '',
          package_title_zh: item.package_title_zh || '',
          installed: !!item.installed,
          availability: item.availability || (item.installed ? 'ready' : 'available_to_install'),
          topics: item.topics || [],
          departments: item.departments || [],
          industries: item.industries || [],
          life: item.life || [],
          roles: [],
        })
      }
      packageMap.get(catId).roles.push(item)
    }
    return Array.from(packageMap.values())
  },

  hasAnyFacetCounts(section) {
    if (!this.taxonomy?.values) return false
    return this.facetKeys.some(k => this.facetCounts(section, k).length > 0 || (this.facets[section] && this.facets[section][k]))
  },

  resultsCountText(section) {
    const list = this.packageList(section)
    const count = list.length
    const i18n = Alpine.store('i18n')
    if (section === 'team') {
      return (i18n?.t('teams_packages_count') || '{0} 个专家团包').replace('{0}', count)
    }
    return (i18n?.t('experts_packages_count') || '{0} 个专家包').replace('{0}', count)
  },

  get filtered() {
    const query = this.query.trim().toLowerCase()
    return this.list.filter(expert => {
      if (this.filter === 'general') return false
      if (this.filter === 'experts' && expert.type !== 'agent') return false
      if (this.filter === 'teams' && expert.type !== 'team') return false
      return isMatch(expert, query, value => this.text(value))
    })
  },

  async load(force = false) {
    await Promise.all([
      this.loadRunnable(force),
      this.loadCatalog(force),
    ])
  },

  async loadRunnable(force = false) {
    if (this.loading || (this.loaded && !force)) return
    this.loading = true
    this.error = ''
    try {
      const response = await fetch('/v1/experts', { headers: authHeaders() })
      if (!response.ok) throw new Error(await readHTTPErrorMessage(response))
      const data = await response.json()
      this.list = Array.isArray(data.experts) ? data.experts : []
      this.diagnostics = Array.isArray(data.diagnostics) ? data.diagnostics : []
      this.loaded = true
    } catch (error) {
      this.error = error.message || 'Unable to load experts'
    } finally {
      this.loading = false
    }
  },

  async loadCatalog(force = false) {
    if (this.catalogLoading || (this.catalogLoaded && !force)) return
    this.catalogLoading = true
    const currentGen = ++this._gen
    try {
      const response = await fetch('/v1/experts/catalog', { headers: authHeaders() })
      if (!response.ok) throw new Error(await readHTTPErrorMessage(response))
      const data = await response.json()
      if (this._gen !== currentGen) return
      this.catalog = Array.isArray(data.experts) ? data.experts : []
      if (data.taxonomy) {
        this.taxonomy = data.taxonomy
      }
      this.catalogLoaded = true
    } catch (error) {
      if (this._gen === currentGen) {
        this.error = error.message || 'Unable to load expert catalog'
      }
    } finally {
      if (this._gen === currentGen) {
        this.catalogLoading = false
      }
    }
  },

  text(value) {
    if (typeof value === 'string') return value
    if (!value || typeof value !== 'object') return ''
    const lang = Alpine.store('i18n')?.lang || 'zh'
    return value[lang] || value.zh || value.en || ''
  },

  displayName(expert) {
    if (!expert) return ''
    return this.text(expert.displayName) || expert.expert_id || expert.id || ''
  },

  displayDescription(expert) {
    if (!expert) return ''
    return this.text(expert.description) || ''
  },

  displayPackage(expert) {
    if (!expert) return ''
    return expert.package_title_zh || expert.package_title || expert.package_name || expert.plugin_name || ''
  },

  find(pluginID, expertID) {
    return this.list.find(item => (item.plugin_id === pluginID || item.catalog_id === pluginID) && (item.id === expertID || item.expert_id === expertID)) || null
  },

  greeting(binding) {
    if (!binding) return ''
    return this.text(this.find(binding.pluginID, binding.expertID)?.greeting)
  },

  async installPackage(catalogId) {
    if (!catalogId || this.installing[catalogId]) return
    this.installing[catalogId] = true
    try {
      const pluginsStore = Alpine.store('plugins')
      if (pluginsStore?.doInstall) {
        const catEntry = pluginsStore.catalog?.find(e => e.id === catalogId) || { id: catalogId, name: catalogId.split('/').pop() }
        await pluginsStore.doInstall(catEntry, {})
      } else {
        const r = await fetch('/v1/plugins/install', {
          method: 'POST',
          headers: { ...authHeaders(), 'Content-Type': 'application/json' },
          body: JSON.stringify({ catalog_id: catalogId }),
        })
        if (r.ok) {
          Alpine.store('toast')?.show('ok', '已安装')
        }
      }
      await this.load(true)
    } catch (err) {
      Alpine.store('toast')?.show('error', err.message || 'Install failed')
    } finally {
      delete this.installing[catalogId]
    }
  },

  async startPackageRole(entry, exp, prompt = '') {
    if (this.starting || !exp) return

    // 1. 优先在可运行专家列表中匹配已安装并解析成功的角色定义
    let runnable = this.list.find(item =>
      (item.plugin_id === entry.instance_id || item.plugin_name === entry.name || item.package_name === entry.name) &&
      (item.id === exp.id || item.entryAgent === exp.entryAgent)
    )
    if (!runnable) {
      runnable = this.list.find(item => item.id === exp.id || item.entryAgent === exp.entryAgent)
    }
    if (runnable) {
      await this.start(runnable, prompt)
      return
    }

    // 2. 若尚未进入 runnable 列表，构造执行元数据进行会话绑定
    const fallbackExpert = {
      id: exp.id,
      type: exp.type || 'agent',
      plugin_id: entry.instance_id || entry.id,
      plugin_name: entry.name,
      package_name: entry.name,
      entryAgent: exp.entryAgent,
      displayName: exp.displayName,
      description: exp.description,
      quickPrompts: exp.quickPrompts,
      members: exp.members,
      greeting: exp.greeting,
      agent: { name: `${entry.name}:${exp.entryAgent}` },
    }
    await this.start(fallbackExpert, prompt)
  },

  async start(expert, prompt = '') {
    if (this.starting || !expert) return

    // 如果是未安装或停用角色，提供引导动作
    if (expert.availability === 'available_to_install') {
      await this.installPackage(expert.catalog_id)
      return
    }
    if (expert.availability === 'installed_disabled') {
      Alpine.store('toast')?.show('info', Alpine.store('i18n')?.t('experts_installed_disabled') || 'Plugin is disabled')
      this.openPluginManager()
      return
    }
    if (expert.availability === 'invalid') {
      Alpine.store('toast')?.show('error', Alpine.store('i18n')?.t('experts_invalid') || 'Expert is invalid')
      return
    }

    this.starting = true
    let originIsCurrent = () => false
    try {
      const chat = Alpine.store('chat')
      const nav = Alpine.store('nav')

      // 在当前聊天视图正在生成时，禁止通过加号等原位操作打断当前流式
      if (nav.page === 'chat' && chat.isActive) {
        Alpine.store('toast')?.show('warning', Alpine.store('i18n')?.t('chat_phase_respond') || 'AI is responding')
        return
      }

      const navPage = nav.page
      const navRevision = nav.revision
      const chatLoadSeq = chat._loadSeq
      const chatSessionID = chat.sessionID
      const chatMessagesCount = (chat.messages || []).length
      const projectID = Alpine.store('projects')?.current || 'default'

      // 仅在空白会话中（无会话ID且0消息）保留当前输入的草稿与附件
      const isBlankChat = navPage === 'chat' && !chatSessionID && chatMessagesCount === 0
      const currentInput = document.getElementById('input')?.value || ''
      const draftSnapshot = {
        input: currentInput,
        attachments: [...(chat.attachments || [])],
      }

      originIsCurrent = () => {
        if (navPage === 'chat') {
          return nav.page === 'chat'
            && nav.revision === navRevision
            && chat._loadSeq === chatLoadSeq
            && chat.sessionID === chatSessionID
            && (chat.messages || []).length === chatMessagesCount
            && ((Alpine.store('projects')?.current || 'default') === projectID)
        }
        if (navPage === 'plugins') {
          return nav.page === 'plugins'
            && nav.revision === navRevision
            && ((Alpine.store('projects')?.current || 'default') === projectID)
        }
        return false
      }

      const agentProfile = expert.agent?.name || (expert.package_name ? `${expert.package_name}:${expert.entryAgent}` : expert.entryAgent)
      if (!agentProfile) throw new Error('Expert entry agent is unavailable')
      const displayName = this.displayName(expert)

      const response = await fetch('/v1/sessions', {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: displayName,
          project_id: projectID,
          agent_profile: agentProfile,
        }),
      })
      if (!response.ok) throw new Error(await readHTTPErrorMessage(response))
      const data = await response.json()
      if (!data.session_id) throw new Error('Session creation returned no session ID')

      // 请求返回时核验来源快照：若已切页/切项目/换会话，则保留服务端新会话但不覆盖当前页面
      if (!originIsCurrent()) return

      // 若非空白会话，离开前暂存旧会话的草稿
      if (!isBlankChat && navPage === 'chat') {
        chat.saveDraft?.(chatSessionID || '__blank__', currentInput)
      }

      chat.bindExpertSession(data, expert, {
        preserveDraft: isBlankChat,
        draft: draftSnapshot,
      })
      nav.navigate('chat')

      setTimeout(() => {
        const ta = document.getElementById('input')
        if (ta && typeof ta.focus === 'function') ta.focus()
      }, 50)

      if (prompt && chat.sessionID === data.session_id && chat.expertBinding?.expertID === expert.id) {
        await chat.submit(prompt)
      }
    } catch (error) {
      if (originIsCurrent()) {
        Alpine.store('toast')?.show('error', error.message || 'Failed to start expert session')
      }
    } finally {
      this.starting = false
    }
  },

  focusGeneralChat() {
    document.getElementById('input')?.focus()
  },

  openPluginManager() {
    Alpine.store('plugins')?.setSection('plugin')
    Alpine.store('nav')?.navigate('plugins', { section: 'plugin' })
  },
})
