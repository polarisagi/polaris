import { packages } from '../workbench.mjs'
import { BUILTIN_MCP_REGISTRY_ID, LOCAL_TAXONOMY, PURPOSE_DEFS, REGISTRY_SEARCH_MIN_RUNES, computePurposeCounts, entryPurposes, evaluateUninstallPoll, isBuiltinMCPRegistry, resolveLocalFacetLabel, resolvePackageUninstallTarget, runeLength } from '../catalog_purposes.mjs'
import Alpine from 'alpinejs'
import { authHeaders } from '../utils.js'
import { readHTTPError, readHTTPErrorMessage } from '../http_error.mjs'
import { mcpAppsHost } from '../mcp_apps.js'

const pendingInstalls = new Map()
// ══════════════════════════════════════════════════════════════════════════
// store: plugins（插件目录 Catalog）
// ══════════════════════════════════════════════════════════════════════════
Alpine.store('plugins', {
  catalog: [],
  loading: false,
  syncing: false,
  filter: 'workbench',
  section: 'workbench',
  role: '',
  loadError: '',
  loadSeq: 0,
  get discovery() { return this.section === 'expert' || this.section === 'workbench' },

  get groups() {
    if (!this.discovery || this.loading || this.loadError) return []
    const cards = packages(this.catalog, this.installed, this.section)
    const query = this.search.trim().toLowerCase()
    const matches = value => !query || JSON.stringify(value).toLowerCase().includes(query)
    const groups = [[], []]
    for (const card of cards) {
      const w = card.workbench
      const common = matches([card.name, card.display_name, card.description])
      let roles = []
      if (this.section === 'workbench') {
        if (!common && !matches([w.name, w.description, w.tasks])) continue
      } else {
        roles = card.experts.filter(e => (!this.role || e.type === this.role) && (common || matches(e)))
        if (!roles.length) continue
      }
      groups[card.installed ? 0 : 1].push({ ...card, roles })
    }
    return groups.map((items, i) => ({ key: i ? 'wb_discover' : 'plugins_installed', items })).filter(g => g.items.length)
  },

  async startRole(card, role) {
    const experts = Alpine.store('experts')
    const match = experts.find(card.row.id, role.id)
    if (!match) return Alpine.store('toast').show('error', experts.error || Alpine.store('i18n').t('wb_unavailable'))
    await experts.start(match)
  },
  connectorScope: 'curated', // 'curated' (本地目录) | 'registry' (外部 MCP Registry 按需搜索)
  search: '',
  installing: {},  // catalogID → true
  uninstalling: {},
  uninstallErrors: {}, // card.id → error message
  showUninstallModal: false,
  uninstallModal: null, // { card, packageName, target, dependents, selectedCatalogID, canDisable }
  uninstallLoadingDeps: false,
  showEnvModal: false,
  envPending: null, // { entry, envVars: {} }
  showApprovalModal: false,
  approvalPending: null, // { id: 'ext_xxx', entry: {...} }
  marketplaces: [],

  // ── 外部 MCP Registry 按需搜索状态（只读、单页游标，不套本地筛选/总数）────────
  registryResults: [],
  registryNextCursor: '',
  registryLoading: false,
  registryLoadingMore: false,
  registryError: '',
  registryHint: '',
  registryQueried: false,
  registryQuery: '',
  _registryAbort: null,
  _registrySeq: 0,

  // ── 目录覆盖层：双语短摘要 + 用途分组 + 细分四维筛选（ADR-0123，2027-01-01 复核）────────
  // 本地单源词表（LOCAL_TAXONOMY）始终为显示名与定义权威；远端 taxonomy 不得覆盖本地标签、顺序和定义。
  // 筛选是内存内过滤（与 search 同一模式），计数基于「类型 + 搜索 + 状态」过滤后的集合，所以数字与当前视图一致。
  taxonomy: LOCAL_TAXONOMY,
  facetKeys: ['topic', 'department', 'industry', 'life'],
  facets: { topic: '', department: '', industry: '', life: '' },
  facetExpanded: { topic: false, department: false, industry: false, life: false },
  purpose: '',                    // '' | PURPOSE_DEFS[].id
  uncategorizedOnly: false,
  moreFiltersOpen: false,
  moreFiltersQuery: '',
  purposeOverflowLimit: 8,
  status: '',                     // '' | 'polaris' | 'verified' | 'community' | 'installed'
  sortMode: 'recommended',        // 'recommended'（后端顺序：已安装→精选→官方→名称）| 'name'

  // ── 文档层状态（CONTRACT & PROMPT-B）────────────────────────────────────
  entryTab: 'overview',           // 'overview' | 'docs'
  doc: null,                      // 当前文档响应对象
  docLoading: false,              // 文档 GET 请求中
  docError: null,                 // 文档加载或翻译错误信息
  docLocale: 'zh-CN',             // 请求的目标语言 ('zh-CN' | 'en')
  docTranslating: false,          // 翻译 POST 请求中（防双击）
  docPollingTaskId: null,         // 轮询中的任务 ID
  _docAbortController: null,      // GET 请求 AbortController
  _docPollTimer: null,            // 轮询定时器
  _activeDocKey: null,            // 标识当前请求的目标：`${catalogId}::${locale}`
  _docGen: 0,                     // 详情与请求世代计数器（防串页与旧任务覆盖）

  // ── 自建扩展手动分类与可选智能补全状态（A3：默认关闭自动调用，零静默外发）────
  enrichRuleSuggestion: null,
  enrichDraft: null,
  enrichDrafts: [],
  enrichLoading: false,
  enrichError: '',
  enrichNotice: '',
  enrichPolicy: null,
  enrichPolicySource: 'user',
  enrichPolicySaving: false,
  showEnrichPolicyModal: false,
  enrichConsentOnce: false,
  enrichOverwriteManual: false,
  enrichEditOpen: false,
  enrichEditForm: { topicsText: '', departmentsText: '', industriesText: '', lifeText: '', name_zh: '', summary_zh: '', doc_zh: '' },
  enrichPollingDraftId: null,
  _enrichPollTimer: null,
  _enrichGen: 0,
  _enrichPollAttempts: 0,

  isZh() {
    return Alpine.store('i18n').lang === 'zh'
  },

  // 卡片短摘要按语言对称读取 summary_zh / summary_en（新鲜时生效），过期或缺失回退原文短描述。
  useZh(entry) {
    return this.isZh() && !entry.i18n_stale && !!(entry.name_zh || entry.summary_zh)
  },

  displayName(entry) {
    if (!entry) return ''
    if (this.useZh(entry) && entry.name_zh) return entry.name_zh
    return entry.display_name || entry.name || ''
  },

  displaySummary(entry) {
    if (!entry) return ''
    if (this.isZh()) {
      if (!entry.i18n_stale && entry.summary_zh) return entry.summary_zh
      if (!entry.i18n_stale && entry.summary_en) return entry.summary_en
      return entry.short_description || entry.description || ''
    }
    if (!entry.i18n_stale && entry.summary_en) return entry.summary_en
    return entry.short_description || entry.description || ''
  },

  // marketDescription 内置市场说明按界面语言取 i18n（plugins_market_desc_<市场ID>）；无对应键（用户自建市场）时回落到数据库原文。
  marketDescription(mp) {
    if (!mp) return ''
    const i18n = Alpine.store('i18n')
    const key = 'plugins_market_desc_' + mp.id
    const text = i18n.t(key)
    return text === key ? (mp.description || '') : text
  },

  entryFacet(entry, key) {
    const m = { topic: entry.topics, department: entry.departments, industry: entry.industries, life: entry.life }
    return m[key] || []
  },

  facetLabel(key, id) {
    return resolveLocalFacetLabel(key, id, this.isZh())
  },

  facetTitle(key) {
    return Alpine.store('i18n').t('plugins_facet_' + key)
  },

  // entryTags 卡片展示的分类徽标：优先置顶当前命中的已选维度，再按主题→部门→行业→生活依次补充。
  entryTags(entry) {
    const out = []
    const pushUnique = (key, id) => {
      if (id && !out.some(t => t.key === key && t.id === id)) out.push({ key, id })
    }
    for (const k of this.facetKeys) {
      if (this.facets[k] && this.entryFacet(entry, k).includes(this.facets[k])) {
        pushUnique(k, this.facets[k])
      }
    }
    for (const id of this.entryFacet(entry, 'topic')) pushUnique('topic', id)
    for (const k of ['department', 'industry', 'life']) {
      const first = this.entryFacet(entry, k)[0]
      if (first) pushUnique(k, first)
    }
    return out
  },

  matchStatus(entry) {
    switch (this.status) {
      case 'polaris': return entry.publisher === 'polarisagi'
      case 'verified': return (entry.trust_tier || 0) >= 3
      case 'community': return (entry.trust_tier || 0) < 3
      case 'installed': return !!entry.installed
      default: return true
    }
  },

  isBuiltinEntry(entry) {
    if (!entry) return false
    if (typeof entry.is_builtin === 'boolean') return entry.is_builtin
    if (typeof entry.is_builtin === 'number') return entry.is_builtin === 1
    if (typeof entry.builtin === 'boolean') return entry.builtin
    if (entry.marketplace_id) {
      const mp = this.marketplaces.find(m => m.id === entry.marketplace_id)
      if (mp) return !!(mp.is_builtin === 1 || mp.is_builtin === true)
    }
    const matchedMp = this.marketplaces.find(m => entry.id && entry.id.startsWith(m.id + '/'))
    if (matchedMp) return !!(matchedMp.is_builtin === 1 || matchedMp.is_builtin === true)
    if (entry.trust_tier === 4) return true
    return false
  },

  // crossFilteredFor 在 baseFiltered 基础上，排除 targetKey 维度，叠加其它维度的已选条件以实现交叉联动。
  crossFilteredFor(targetKey) {
    let list = this.baseFiltered
    for (const k of this.facetKeys) {
      if (k !== targetKey && this.facets[k]) {
        list = list.filter(e => this.entryFacet(e, k).includes(this.facets[k]))
      }
    }
    return list
  },

  // facetCounts 基于交叉过滤集合统计某维度下各取值的数量（只返回 > 0 的，按数量降序、名称升序）。
  facetCounts(key) {
    const counts = {}
    for (const e of this.crossFilteredFor(key)) {
      for (const id of this.entryFacet(e, key)) counts[id] = (counts[id] || 0) + 1
    }
    return Object.entries(counts)
      .map(([id, count]) => ({ id, count, label: this.facetLabel(key, id) }))
      .sort((a, b) => b.count - a.count || a.label.localeCompare(b.label))
  },

  // visibleFacetItems 根据展开态返回前 10 项或完整项；若当前选中项不在列表中则保底可见，避免选中态丢失。
  visibleFacetItems(key) {
    const all = this.facetCounts(key)
    const sel = this.facets[key]
    if (this.facetExpanded[key]) {
      if (sel && !all.some(item => item.id === sel)) {
        return [...all, { id: sel, count: 0, label: this.facetLabel(key, sel) }]
      }
      return all
    }
    const top = all.slice(0, 10)
    if (sel && !top.some(item => item.id === sel)) {
      const found = all.find(item => item.id === sel) || { id: sel, count: 0, label: this.facetLabel(key, sel) }
      if (top.length >= 10) {
        top[top.length - 1] = found
      } else {
        top.push(found)
      }
    }
    return top
  },

  get isExternalRegistryMode() {
    return this.section === 'mcp' && this.connectorScope === 'registry'
  },

  isBuiltinRegistryMarket(mp) {
    return isBuiltinMCPRegistry(mp)
  },

  resetRegistryState() {
    this._registrySeq++
    if (this._registryAbort) {
      try { this._registryAbort.abort() } catch {}
      this._registryAbort = null
    }
    this.registryResults = []
    this.registryNextCursor = ''
    this.registryLoading = false
    this.registryLoadingMore = false
    this.registryError = ''
    this.registryHint = ''
    this.registryQueried = false
    this.registryQuery = ''
  },

  onSearchInput() {
    if (this.isExternalRegistryMode) {
      this._registrySeq++
      if (this._registryAbort) {
        try { this._registryAbort.abort() } catch {}
        this._registryAbort = null
      }
      this.registryLoading = false
      this.registryLoadingMore = false
      this.registryError = ''
      const trimmed = this.search.trim()
      if (!trimmed) {
        this.registryResults = []
        this.registryNextCursor = ''
        this.registryQueried = false
        this.registryQuery = ''
        this.registryHint = ''
      } else if (runeLength(trimmed) < REGISTRY_SEARCH_MIN_RUNES) {
        this.registryHint = Alpine.store('i18n').t('connectors_registry_short_hint')
      } else {
        this.registryHint = ''
      }
      return
    }
    this.resetVisible()
  },

  submitSearch() {
    if (this.isExternalRegistryMode) {
      this.searchRegistry(false)
    }
  },

  searchInRegistry(query) {
    const q = String(query ?? this.search ?? '').trim()
    this.section = 'mcp'
    this.filter = 'mcp'
    this.connectorScope = 'registry'
    this.purpose = ''
    this.uncategorizedOnly = false
    this.moreFiltersOpen = false
    this.facets = { topic: '', department: '', industry: '', life: '' }
    this.search = q
    this.resetRegistryState()
    if (q) this.searchRegistry(false)
  },

  async searchRegistry(append = false) {
    const i18n = Alpine.store('i18n')
    const q = (append ? this.registryQuery : this.search).trim()
    if (!q) {
      this.resetRegistryState()
      return
    }
    if (runeLength(q) < REGISTRY_SEARCH_MIN_RUNES) {
      this.registryHint = i18n.t('connectors_registry_short_hint')
      this.registryError = ''
      if (!append) {
        this.registryResults = []
        this.registryNextCursor = ''
        this.registryQueried = false
      }
      return
    }
    const cursor = append ? this.registryNextCursor : ''
    if (append && (!cursor || this.registryLoadingMore || this.registryLoading)) return

    if (this._registryAbort) {
      try { this._registryAbort.abort() } catch {}
    }
    const ac = new AbortController()
    this._registryAbort = ac
    const seq = ++this._registrySeq

    this.registryHint = ''
    this.registryError = ''
    if (append) {
      this.registryLoadingMore = true
    } else {
      this.registryLoading = true
      this.registryResults = []
      this.registryNextCursor = ''
      this.registryQuery = q
      this.registryQueried = false
    }

    try {
      const params = new URLSearchParams({
        view: 'connector',
        scope: 'registry',
        q,
      })
      if (cursor) params.set('cursor', cursor)
      const r = await fetch('/v1/plugins/catalog?' + params.toString(), {
        headers: authHeaders(),
        signal: ac.signal,
      })
      if (seq !== this._registrySeq || !this.isExternalRegistryMode) return

      if (!r.ok) {
        const msg = await readHTTPErrorMessage(r)
        if (r.status === 429) {
          const retry = r.headers?.get?.('Retry-After')
          this.registryError = retry ? `${msg} (${retry}s)` : msg
        } else {
          this.registryError = msg || `HTTP ${r.status}`
        }
        return
      }
      const d = await r.json()
      if (seq !== this._registrySeq || !this.isExternalRegistryMode) return

      const incoming = Array.isArray(d.catalog) ? d.catalog : []
      if (append) {
        const seen = new Set(this.registryResults.map(e => e.id))
        const merged = [...this.registryResults]
        for (const item of incoming) {
          if (!seen.has(item.id)) {
            seen.add(item.id)
            merged.push(item)
          }
        }
        this.registryResults = merged
      } else {
        this.registryResults = incoming
      }
      const next = typeof d.next_cursor === 'string' ? d.next_cursor : ''
      this.registryNextCursor = next && next !== cursor ? next : ''
      this.registryQueried = true
    } catch (e) {
      if (e?.name === 'AbortError') return
      if (seq !== this._registrySeq || !this.isExternalRegistryMode) return
      this.registryError = e?.message || 'Network error'
    } finally {
      if (seq === this._registrySeq) {
        this.registryLoading = false
        this.registryLoadingMore = false
        if (this._registryAbort === ac) this._registryAbort = null
      }
    }
  },

  get registryLoadedCountText() {
    const i18n = Alpine.store('i18n')
    return (i18n?.t('connectors_registry_loaded_count') || '已加载 {0} 项').replace('{0}', this.registryResults.length)
  },

  // ── 用途分组与「更多筛选」面板 ────────────────────────────────────────────
  get _purposeStats() {
    let list = this.baseFiltered
    for (const k of this.facetKeys) {
      if (this.facets[k]) {
        list = list.filter(e => this.entryFacet(e, k).includes(this.facets[k]))
      }
    }
    return computePurposeCounts(list)
  },

  get uncategorizedCount() {
    return this._purposeStats.uncategorizedCount
  },

  get purposeItems() {
    const stats = this._purposeStats
    const i18n = Alpine.store('i18n')
    const out = []
    for (const def of PURPOSE_DEFS) {
      const count = stats.counts[def.id] || 0
      if (count > 0 || this.purpose === def.id) {
        out.push({ id: def.id, label: i18n.t(def.i18nKey), count })
      }
    }
    return out
  },

  get visiblePurposeItems() {
    const items = this.purposeItems
    const limit = Math.max(1, this.purposeOverflowLimit || items.length)
    if (items.length <= limit) return items
    const head = items.slice(0, limit)
    if (this.purpose && !head.some(it => it.id === this.purpose)) {
      const active = items.find(it => it.id === this.purpose)
      if (active) head[head.length - 1] = active
    }
    return head
  },

  get overflowPurposeItems() {
    const visibleIds = new Set(this.visiblePurposeItems.map(it => it.id))
    return this.purposeItems.filter(it => !visibleIds.has(it.id))
  },

  updatePurposeOverflow(width) {
    if (!width || width >= 1120) this.purposeOverflowLimit = 8
    else if (width >= 960) this.purposeOverflowLimit = 6
    else if (width >= 820) this.purposeOverflowLimit = 5
    else if (width >= 660) this.purposeOverflowLimit = 4
    else if (width >= 500) this.purposeOverflowLimit = 3
    else if (width >= 380) this.purposeOverflowLimit = 2
    else this.purposeOverflowLimit = 1
  },

  get hasPurposeBar() {
    if (this.discovery || this.filter === 'marketplace' || this.isExternalRegistryMode) return false
    return this.purposeItems.length > 0 || this.hasFineFilters
  },

  get hasFineFilters() {
    if (this.isExternalRegistryMode) return false
    return this.hasAnyFacetCounts || this.uncategorizedCount > 0 || this.uncategorizedOnly
  },

  get activeFineFilterCount() {
    let n = this.facetKeys.filter(k => !!this.facets[k]).length
    if (this.uncategorizedOnly) n++
    return n
  },

  purposeLabel(id) {
    const def = PURPOSE_DEFS.find(d => d.id === id)
    return def ? Alpine.store('i18n').t(def.i18nKey) : id
  },

  setPurpose(id) {
    if (!id || this.purpose === id) {
      this.purpose = ''
    } else {
      this.purpose = id
      this.uncategorizedOnly = false
    }
    this.resetVisible()
  },

  toggleUncategorized() {
    this.uncategorizedOnly = !this.uncategorizedOnly
    if (this.uncategorizedOnly) {
      this.purpose = ''
      this.facets = { topic: '', department: '', industry: '', life: '' }
    }
    this.resetVisible()
  },

  filteredMoreFacetItems(key) {
    const all = this.facetCounts(key)
    const q = this.moreFiltersQuery.trim().toLowerCase()
    if (!q) return all
    return all.filter(item => {
      const meta = this.taxonomy?.values?.[key]?.[item.id]
      return item.id.toLowerCase().includes(q) ||
        item.label.toLowerCase().includes(q) ||
        (meta?.en || '').toLowerCase().includes(q) ||
        (meta?.zh || '').toLowerCase().includes(q)
    })
  },

  get hasMatchingMoreFilters() {
    const q = this.moreFiltersQuery.trim().toLowerCase()
    if (!q) return this.hasFineFilters
    if (this.facetKeys.some(k => this.filteredMoreFacetItems(k).length > 0)) return true
    if (this.uncategorizedCount > 0 || this.uncategorizedOnly) {
      const label = Alpine.store('i18n').t('plugins_filter_uncategorized').toLowerCase()
      return label.includes(q) || 'uncategorized'.includes(q)
    }
    return false
  },

  get hasActiveFacet() {
    return !!this.purpose || this.uncategorizedOnly || this.facetKeys.some(k => !!this.facets[k])
  },

  get activeFacets() {
    const list = []
    if (this.purpose) {
      list.push({
        key: '__purpose__',
        id: this.purpose,
        title: '',
        label: this.purposeLabel(this.purpose),
      })
    }
    if (this.uncategorizedOnly) {
      list.push({
        key: '__uncategorized__',
        id: 'uncategorized',
        title: '',
        label: Alpine.store('i18n').t('plugins_filter_uncategorized'),
      })
    }
    for (const k of this.facetKeys) {
      if (this.facets[k]) {
        list.push({
          key: k,
          id: this.facets[k],
          title: this.facetTitle(k),
          label: this.facetLabel(k, this.facets[k]),
        })
      }
    }
    return list
  },

  setFacet(key, value) {
    if (!key) {
      this.facets = { topic: '', department: '', industry: '', life: '' }
    } else if (key === '__purpose__') {
      this.purpose = ''
    } else if (key === '__uncategorized__') {
      this.uncategorizedOnly = false
    } else if (!value || this.facets[key] === value) {
      this.facets[key] = ''
    } else {
      this.facets[key] = value
      this.uncategorizedOnly = false
    }
    this.resetVisible()
  },

  setStatus(s) {
    if (s === 'zh') s = ''
    this.status = s
    this.resetVisible()
  },

  setSort(m) {
    this.sortMode = m
    this.resetVisible()
  },

  clearFilters() {
    this.facets = { topic: '', department: '', industry: '', life: '' }
    this.purpose = ''
    this.uncategorizedOnly = false
    this.moreFiltersQuery = ''
    this.status = ''
    this.search = ''
    if (this.isExternalRegistryMode) this.resetRegistryState()
    this.resetVisible()
  },


  // MCP OAuth（8e-2）：serverID -> {auth_required, auth_scopes, oauth} 来自 /v1/mcp-servers，
  // 与 catalog（/v1/plugins/catalog）按 id 关联叠加渲染，两个接口的语义/字段不同不合并存储。
  mcpAuth: {},
  authorizing: {},   // serverID -> true（发起授权中）
  deauthorizing: {}, // serverID -> true（注销授权中）
  mcpServers: [],    // 全量 /v1/mcp-servers 快照（Apps 绑定下拉框用，需要 name 字段）

  // 插件设置向导（setupTool/statusTool，ADR-0103 私有字段；ADR-0125 在详情弹窗「设置」页呈现，不新建会话）：
  // setupBusy 为设置请求进行中的 pluginRow.id；
  // setupHints[pluginRow.id] 为"依赖插件需要先完成设置"的提示列表，随 load() 刷新。
  setupBusy: {},
  setupHints: {},
  // setupReady[pluginRow.id] = { ready: boolean, message } —— 声明了 statusTool 的插件自身就绪状态；
  // ready 未知（null）的不入表。与依赖提示共用同一轮查询，随 load() 刷新。
  setupReady: {},

  // 已安装插件详情（config/apps/dependencies/agents/hooks/channels，见 §插件详情弹窗）。
  // installedIndex: entry.id（目录条目 ID，两种命名空间之一）→ pluginRow（plugins 表行，
  // 詳情类接口唯一认的 ID）。目录条目分两类来源，ID 命名空间不同：
  //   1) 市场安装：entry.id = extension_catalog.id，等于 pluginRow.catalog_id（安装时原样写入，
  //      见 internal/extension/lifecycle/plugin_installer.go savePlugin CatalogID: req.CatalogID）。
  //   2) 来源直装（/v1/plugins/create）：entry.id = extension_instances.id = "ext_xxx"（见
  //      internal/gateway/server/plugin/catalog.go AppendCustomCatalogs），而 pluginRow.ID =
  //      "pl_xxx"（PluginRuntimeID 把 "ext_" 前缀换成 "pl_"，两者后缀相同）；catalog_id 为空。
  // 两个键都建进同一张表，entry.id 命中哪个都能解析到同一行，不需要调用方区分来源。
  installed: [],
  installedIndex: {},
  showDetail: false,
  detail: null,       // 当前打开详情的 pluginRow
  // 目录条目详情（未安装 / 非 plugin 类型 / 无 pluginRow 可查的条目）：纯展示目录元数据，
  // 不发请求。与上面 pluginRow 详情（config/apps/... 需已安装）是两个弹窗。
  showEntryDetail: false,
  entryDetail: null,
  detailTab: 'config',
  detailLoading: {},  // tab -> true
  detailData: { setup: null, config: null, apps: null, deps: null, agents: null, hooks: null, channels: null },
  // 「设置」页：setupView 为页内挂载的插件设置视图（POST /setup 返回）；打开期间每 5 秒刷新状态清单。
  setupView: null,
  _setupPoll: null,
  detailConfigValues: {}, // scope\x00key -> 待保存的表单值（敏感项默认留空=不变更）
  detailConfigClear: {},  // scope\x00key -> true（用户勾选「清除」）
  bindingApp: {},      // alias -> true（绑定中）

  // Creation Modal State
  showCreateModal: false,
  // editingId 非空时 submitCreation() 走编辑分支（PUT 而非 POST），仅用于独立
  // （非插件内嵌）MCP 连接器——插件 MCP 的基础字段本就不允许脱离插件单独编辑。
  editingId: null,
  createForm: {
    name: '',
    description: '',
    source: '',
    mp_type: 'plugin',
    url: '',
    transport: 'stdio',
    command: '',
    args: '',    // JSON array string
    env: '',     // JSON object string
    headers: '', // JSON object string（远程传输请求头，如 Authorization）
    // OAuth 预注册（仅远程传输 MCP 连接器编辑时展示，可折叠区）
    oauthClientId: '',
    oauthClientSecret: '',
    oauthAuthServerMetadataUrl: '',
    oauthScopes: '', // 空格分隔
    oauthClearSecret: false,
    oauthHasClientSecret: false,
  },

  // ── 窗口化渲染（性能）──────────────────────────────────────────────────
  // 目录条目可达数千（如社区插件市场单市场 2000+，见 M13-bis §5.6）；filter/search
  // 只是内存内过滤，真正的卡顿来自一次性把几千张卡片全部挂进 DOM（Alpine 每张卡片
  // 还各自持有若干响应式绑定）。切一次 tab 就是一次同步的几千节点创建，这才是用户
  // 感知到的"切换卡"。数据本身不分页取（一次性拉回全量、内存内过滤/搜索不受影响），
  // 只是渲染层按页窗口化——比后端分页侵入小得多，且不影响搜索能搜到全量数据。
  //
  // 切窗口只在 setFilter()/resetVisible() 里显式重置（不放进 filtered/visibleFiltered
  // 的 getter 里做隐式副作用）：Alpine 的响应式基于 @vue/reactivity，在一个被追踪读取
  // 的 getter 内部写自身依赖的属性容易造成同一次求值里"读后又写"，不同 Alpine/Vue
  // 版本下表现不一致（轻则多算一轮，重则触发递归更新告警）；显式调用没有这层不确定性。
  pageSize: 60,
  _visibleCount: 60,

  get visibleFiltered() {
    return this.filtered.slice(0, this._visibleCount)
  },

  resetVisible() {
    this._visibleCount = this.pageSize
  },

  loadMoreVisible() {
    this._visibleCount += this.pageSize
  },

  setFilter(f) {
    this.filter = f
    this.resetVisible()
  },

  setSection(sec) {
    this.role = sec === 'team' ? 'team' : ''
    if (sec === 'team') sec = 'expert'
    if (!['workbench', 'expert', 'plugin', 'skill', 'mcp', 'marketplace'].includes(sec)) return
    this.search = ''
    this.status = ''
    this.purpose = ''
    this.uncategorizedOnly = false
    this.facets = { topic: '', department: '', industry: '', life: '' }
    this.moreFiltersOpen = false
    this.moreFiltersQuery = ''
    this.resetRegistryState()
    this.section = sec
    if (sec === 'mcp') this.connectorScope = 'curated'
    this.setFilter(sec)
    this.load()
  },

  setConnectorScope(scope) {
    if (this.connectorScope === scope) return
    this.connectorScope = scope
    this.moreFiltersOpen = false
    this.moreFiltersQuery = ''
    this.resetRegistryState()
    if (scope === 'registry') {
      // 切到外部注册表只显示空白说明，不自动联网请求；清空本地筛选条件。
      this.purpose = ''
      this.uncategorizedOnly = false
      this.facets = { topic: '', department: '', industry: '', life: '' }
      this.status = ''
      this.search = ''
      this.resetVisible()
      return
    }
    this.resetVisible()
    this.load()
  },

  get hasAnyFacetCounts() {
    if (!this.taxonomy?.values) return false
    return this.facetKeys.some(k => this.facetCounts(k).length > 0 || this.facets[k])
  },

  get resultsCountText() {
    const count = this.filtered.length
    const i18n = Alpine.store('i18n')
    return (i18n?.t('plugins_results_count') || '{0} 个条目').replace('{0}', count)
  },

  // baseFiltered 类型 + 搜索 + 状态（不含分类），分类计数基于它。
  get baseFiltered() {
    let list = this.catalog
    if (this.filter !== 'all') {
      list = list.filter(e => {
        if (this.filter === 'mcp') {
          return (e.browse_kinds || []).includes('connector') || (e.type || 'mcp') === 'mcp'
        }
        if (this.filter === 'skill') {
          return (e.browse_kinds || []).includes('skill') || e.type === 'skill'
        }
        if (this.filter === 'plugin') {
          return (e.browse_kinds || []).includes('plugin') || (!e.browse_kinds?.length && e.type === 'plugin')
        }
        return (e.type || 'mcp') === this.filter
      })
    }
    if (this.search.trim()) {
      const tokens = this.search.trim().toLowerCase().split(/\s+/).filter(Boolean)
      list = list.filter(e => {
        const fields = [
          e.id,
          e.name,
          e.display_name,
          e.description,
          e.short_description,
          e.publisher,
          e.name_zh,
          e.summary_zh,
          e.summary_en,
          ...(e.tags || []),
          ...(e.topics || []),
          ...(e.departments || []),
          ...(e.industries || []),
          ...(e.life || []),
          ...((e.topics || []).map(id => LOCAL_TAXONOMY?.values?.topic?.[id]?.zh || '')),
          ...((e.topics || []).map(id => LOCAL_TAXONOMY?.values?.topic?.[id]?.en || '')),
          ...((e.departments || []).map(id => LOCAL_TAXONOMY?.values?.department?.[id]?.zh || '')),
          ...((e.departments || []).map(id => LOCAL_TAXONOMY?.values?.department?.[id]?.en || '')),
          ...((e.industries || []).map(id => LOCAL_TAXONOMY?.values?.industry?.[id]?.zh || '')),
          ...((e.industries || []).map(id => LOCAL_TAXONOMY?.values?.industry?.[id]?.en || '')),
          ...((e.life || []).map(id => LOCAL_TAXONOMY?.values?.life?.[id]?.zh || '')),
          ...((e.life || []).map(id => LOCAL_TAXONOMY?.values?.life?.[id]?.en || '')),
        ]
        const lowerFields = fields.filter(Boolean).map(v => String(v).toLowerCase())
        return tokens.every(token => lowerFields.some(f => f.includes(token)))
      })
    }
    if (this.status) list = list.filter(e => this.matchStatus(e))

    // Deduplicate by ID
    const seen = new Set()
    const uniqueList = []
    for (const item of list) {
      if (!seen.has(item.id)) {
        seen.add(item.id)
        uniqueList.push(item)
      }
    }
    return uniqueList
  },

  get filtered() {
    let list = this.baseFiltered
    if (this.uncategorizedOnly) {
      list = list.filter(e => entryPurposes(e).length === 0)
    } else if (this.purpose) {
      list = list.filter(e => entryPurposes(e).includes(this.purpose))
    }
    for (const k of this.facetKeys) {
      if (this.facets[k]) {
        list = list.filter(e => this.entryFacet(e, k).includes(this.facets[k]))
      }
    }
    if (this.sortMode === 'name') {
      list = [...list].sort((a, b) => this.displayName(a).localeCompare(this.displayName(b)))
    }
    return list
  },

  get filteredMarketplaces() {
    let list = this.marketplaces
    if (this.search.trim()) {
      const q = this.search.toLowerCase()
      list = list.filter(e =>
        e.name.toLowerCase().includes(q) ||
        this.marketDescription(e).toLowerCase().includes(q) ||
        (e.publisher || '').toLowerCase().includes(q)
      )
    }
    return list
  },

  async load() {
    const seq = ++this.loadSeq
    this.loading = true
    this.loadError = ''
    if (this.discovery) {
      try {
        const get = async url => {
          const r = await fetch(url, { headers: authHeaders() })
          if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
          return r.json()
        }
        const [data, rows] = await Promise.all([
          get('/v1/plugins/catalog?view=' + this.section), get('/v1/plugins'),
          this.section === 'expert' && Alpine.store('experts').load(true),
        ])
        if (seq !== this.loadSeq) return
        this.catalog = data.catalog || []
        this.indexInstalled(rows.plugins || [])
      } catch (e) {
        if (seq === this.loadSeq) this.loadError = e.message || 'Error'
      } finally {
        if (seq === this.loadSeq) this.loading = false
      }
      return
    }
    // 市场页仅展示市场源卡片，无需请求完整目录。
    if (this.section === 'marketplace') {
      try {
        const mpRes = await fetch('/v1/plugins/marketplaces', { headers: authHeaders() })
        if (mpRes.ok && seq === this.loadSeq) {
          const d = await mpRes.json()
          this.marketplaces = d.marketplaces || []
        }
      } catch { /* 静默 */ }
      if (seq === this.loadSeq) this.loading = false
      return
    }
    // 外部 MCP Registry 仅按需搜索，切换/打开页面不自动发搜索请求。
    if (this.isExternalRegistryMode) {
      try {
        const [mpRes, msRes, plRes] = await Promise.all([
          fetch('/v1/plugins/marketplaces', { headers: authHeaders() }),
          fetch('/v1/mcp-servers', { headers: authHeaders() }),
          fetch('/v1/plugins', { headers: authHeaders() }),
        ])
        if (seq !== this.loadSeq) return
        if (mpRes.ok) this.marketplaces = (await mpRes.json()).marketplaces || []
        if (msRes.ok) {
          const d = await msRes.json()
          this.mcpServers = d.mcp_servers || []
          const auth = {}
          for (const s of this.mcpServers) {
            auth[s.id] = {
              auth_required: !!s.auth_required,
              auth_scopes: s.auth_scopes || [],
              authorized: !!s.oauth_authorized,
              oauth: s.oauth || null,
              transport: s.transport,
              headers: s.headers || {},
            }
          }
          this.mcpAuth = auth
        }
        if (plRes.ok) this.indexInstalled((await plRes.json()).plugins || [])
      } catch { /* 静默 */ }
      if (seq === this.loadSeq) this.loading = false
      return
    }
    try {
      let catalogUrl = '/v1/plugins/catalog'
      const params = new URLSearchParams()
      if (this.section === 'mcp') {
        params.set('view', 'connector')
        params.set('scope', 'curated')
      } else if (this.section === 'skill') {
        params.set('view', 'skill')
      } else if (this.section === 'plugin') {
        params.set('view', 'plugin')
      }
      const qs = params.toString()
      if (qs) catalogUrl += '?' + qs

      const [catRes, mpRes, msRes] = await Promise.all([
        fetch(catalogUrl, { headers: authHeaders() }),
        fetch('/v1/plugins/marketplaces', { headers: authHeaders() }),
        fetch('/v1/mcp-servers', { headers: authHeaders() }),
      ])
      if (catRes.ok) {
        const d = await catRes.json()
        if (seq !== this.loadSeq) return
        this.catalog = d.catalog || []
        // 本地词表始终为主权定义；远端 taxonomy 不得改写本地标签、顺序和定义。
        this.taxonomy = LOCAL_TAXONOMY
      }
      if (mpRes.ok) {
        const d = await mpRes.json()
        this.marketplaces = d.marketplaces || []
      }
      if (msRes.ok) {
        const d = await msRes.json()
        this.mcpServers = d.mcp_servers || []
        const auth = {}
        for (const s of (d.mcp_servers || [])) {
          auth[s.id] = {
            auth_required: !!s.auth_required,
            auth_scopes: s.auth_scopes || [],
            authorized: !!s.oauth_authorized,
            oauth: s.oauth || null,
            transport: s.transport,
            headers: s.headers || {},
          }
        }
        this.mcpAuth = auth
      }
    } catch { /* 静默 */ }
    try {
      const plRes = await fetch('/v1/plugins', { headers: authHeaders() })
      if (plRes.ok) {
        const d = await plRes.json()
        if (seq === this.loadSeq) this.indexInstalled(d.plugins || [])
      }
    } catch { /* 静默：installedIndex 为空时 onDetail 自然回落到目录条目详情 */ }
    if (seq !== this.loadSeq) return
    this.loading = false
    this.loadSetupHints() // 不阻塞列表渲染：依赖状态是附加提示
  },

  // ── 插件快捷提示 / 设置向导 ───────────────────────────────────────────

  indexInstalled(rows) {
    this.installed = rows
    const idx = Object.create(null)
    for (const p of rows) {
      if (p.catalog_id) idx[p.catalog_id] = p
      idx[p.id] = p
      idx['ext_' + p.id.replace(/^pl_/, '')] = p
    }
    this.installedIndex = idx
  },

  promptsFor(entry) {
    if (!entry) return []
    return this.installedPluginFor(entry)?.defaultPrompts || []
  },

  // setupFor 返回 { row, setup }；未安装或插件未声明 setupTool 返回 null（不显示设置入口）。
  setupFor(entry) {
    const row = this.installedPluginFor(entry)
    return row?.setup?.tool ? { row, setup: row.setup } : null
  },

  // readyFor 自身卡片的就绪标记；未声明 statusTool 或状态未知返回 null（不显示）。
  readyFor(entry) {
    const row = this.installedPluginFor(entry)
    return row ? (this.setupReady[row.id] || null) : null
  },

  hintsFor(entry) {
    const row = this.installedPluginFor(entry)
    return row ? (this.setupHints[row.id] || []) : []
  },

  // reasonText 后端机器码 → 本地化文案；未知码回落到通用文案，避免界面露出内部码。
  reasonText(reason) {
    const i18n = Alpine.store('i18n')
    const key = 'plugins_setup_reason_' + reason
    const text = i18n.t(key)
    return text === key ? i18n.t('plugins_setup_reason_unknown') : text
  },

  // usePrompt 新建会话并发送该提示（与 projects.startChat 同一条"新会话 → 进入聊天页"路径）。
  usePrompt(prompt) {
    const chat = Alpine.store('chat')
    chat.newSession()
    Alpine.store('nav').navigate('chat')
    chat.submit(prompt)
  },

  // runSetup 插件卡片与依赖提示的「设置」入口：打开该插件详情弹窗的「设置」页（ADR-0125）。
  runSetup(row) {
    if (row) this.openDetail(row, 'setup')
  },

  // openSetupWizard 不经 LLM 直接触发插件的设置工具，把返回的设置视图挂在「设置」页内。
  async openSetupWizard() {
    const row = this.detail
    if (!row || this.setupBusy[row.id]) return
    this.setupBusy[row.id] = true
    try {
      const r = await fetch(`/v1/plugins/${encodeURIComponent(row.id)}/setup`, {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: '{}',
      })
      if (!r.ok) {
        const error = await readHTTPError(r)
        const reason = typeof error.payload?.reason === 'string' ? error.payload.reason : ''
        Alpine.store('toast').show('error', reason ? this.reasonText(reason) : error.message)
        return
      }
      const d = await r.json()
      // x-if 只在 null ↔ 非 null 切换时重建节点：先卸载旧视图并置空，下一帧再挂新视图。
      await this._teardownSetupView()
      await Alpine.nextTick()
      if (this.detail && this.detail.id === row.id) this.setupView = d.view
      this._loadDetailSetup()
    } catch (e) {
      Alpine.store('toast').show('error', `${Alpine.store('i18n').t('plugins_setup_failed')}: ${e.message}`)
    } finally {
      delete this.setupBusy[row.id]
    }
  },

  async _teardownSetupView() {
    const v = this.setupView
    this.setupView = null
    if (v) await mcpAppsHost.teardown(v.view_id, 'plugin_settings_closed')
  },

  // loadSetupHints 对每个已安装插件找出"声明了 setupTool 的依赖插件"。
  // 有 statusTool 的依赖才查就绪状态，ready===false 才提示；没有 statusTool 的依赖无法判断，
  // 只给设置入口、不报未就绪。依赖插件均无 setupTool 时整段跳过，避免白打一轮请求。
  async loadSetupHints() {
    const byName = {}
    for (const p of this.installed) if (p.setup?.tool) byName[p.name] = p
    if (Object.keys(byName).length === 0) { this.setupHints = {}; this.setupReady = {}; return }
    // 自身卡片与依赖提示共用 readyCache：同一插件一轮 load() 只查一次 setup-status。
    const readyCache = {}
    const statusOf = (dep) => {
      if (!dep.setup.statusTool) return Promise.resolve({ ready: null, message: '' })
      if (!(dep.id in readyCache)) {
        readyCache[dep.id] = fetch(`/v1/plugins/${encodeURIComponent(dep.id)}/setup-status`, { headers: authHeaders() })
          .then(r => (r.ok ? r.json() : null))
          .then(d => ({ ready: d && typeof d.ready === 'boolean' ? d.ready : null, message: (d && d.message) || '' }))
          .catch(() => ({ ready: null, message: '' }))
      }
      return readyCache[dep.id]
    }
    const own = {}
    await Promise.all(Object.values(byName).map(async (p) => {
      const st = await statusOf(p)
      if (st.ready !== null) own[p.id] = st
    }))
    this.setupReady = own
    const hints = {}
    for (const p of this.installed) {
      try {
        const r = await fetch(`/v1/plugins/${encodeURIComponent(p.id)}/dependencies`, { headers: authHeaders() })
        if (!r.ok) continue
        const deps = (await r.json()).dependencies || []
        const list = []
        for (const d of deps) {
          const dep = byName[d.name]
          if (!dep || dep.id === p.id) continue
          const { ready, message } = await statusOf(dep)
          if (dep.setup.statusTool && ready !== false) continue
          list.push({ name: dep.display_name || dep.name, row: dep, ready, message, hasStatus: !!dep.setup.statusTool })
        }
        if (list.length) hints[p.id] = list
      } catch { /* 静默：依赖提示是附加信息 */ }
    }
    this.setupHints = hints
  },

  // installedPluginFor 目录条目 → 对应的已安装 pluginRow；找不到（未安装/非 plugin 类型
  // 装成 mcp/skill 单体）返回 null，调用方据此决定是否显示「详情」入口。
  installedPluginFor(entry) {
    if (!entry) return null
    return this.installedIndex[entry.instance_id] || this.installedIndex[entry.id] || null
  },

  async syncMarketplaces(localOnly = false) {
    this.syncing = true
    try {
      const url = localOnly ? '/v1/plugins/sync?local_only=true' : '/v1/plugins/sync'
      const r = await fetch(url, { 
        method: 'POST', 
        headers: authHeaders() 
      })
      if (r.ok) {
        const d = await r.json()
        Alpine.store('toast').show('ok', `同步完成，成功拉取 ${d.synced_count} 个项目`)
        await this.load()
      } else {
        const t = await readHTTPErrorMessage(r)
        Alpine.store('toast').show('error', `同步失败：${t}`)
      }
    } catch (e) {
      Alpine.store('toast').show('error', `同步失败：${e.message}`)
    } finally {
      this.syncing = false
    }
  },

  // tryInstall: MCP 带空 env var 时弹框收集，否则直接安装
  tryInstall(entry) {
    const type = entry.type || 'mcp'
    if (type === 'mcp') {
      const required = Object.entries(entry.env || {}).filter(([, v]) => v === '')
      if (required.length > 0) {
        this.envPending = {
          entry,
          envVars: Object.fromEntries(required.map(([k]) => [k, ''])),
        }
        this.showEnvModal = true
        return
      }
    }
    this.doInstall(entry, {})
  },

  async confirmInstall() {
    const pending = this.envPending
    this.showEnvModal = false
    this.envPending = null
    if (!pending) return
    await this.doInstall(pending.entry, pending.envVars)
  },

  // 201 仅登记安装意图，运行时记录由安装状态机异步写入。
  async refreshInstall(entry) {
    if (!entry.workbench && !entry.experts?.length) return this.load()
    const view = entry.workbench ? 'workbench' : 'expert'
    for (let i = 0; i < 24; i++) {
      if (this.section !== view || Alpine.store('nav').page !== 'plugins') return
      await new Promise(resolve => setTimeout(resolve, Math.min(250 * (i + 1), 2000)))
      const res = await fetch('/v1/plugins/catalog?view=' + view, { headers: authHeaders() })
      if (!res.ok) break
      const item = (await res.json()).catalog?.find(e => e.id === entry.id)
      if (item?.install_status && !['installing', 'downloading'].includes(item.install_status)) break
    }
    if (this.section === view) await this.load()
  },

  cancelInstall(id) {
    pendingInstalls.get(id)?.abort()
  },

  async doInstall(entry, env) {
    if (pendingInstalls.has(entry.id)) return
    const controller = entry.upstream ? new AbortController() : null
    if (controller) pendingInstalls.set(entry.id, controller)
    this.installing[entry.id] = true
    try {
      const body = { catalog_id: entry.id }
      if (entry.marketplace_id === BUILTIN_MCP_REGISTRY_ID) {
        if (entry.version) body.expected_version = entry.version
        if (entry.source_pin) body.expected_pin = entry.source_pin
      }
      if (env && Object.keys(env).length > 0) body.env = env
      const r = await fetch('/v1/plugins/install', {
        signal: controller?.signal,
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json', ...(entry.source_pin ? { 'X-Polaris-Source-Pin': entry.source_pin } : {}) },
        body: JSON.stringify(body),
      })
      if (r.ok) {
        if (r.status === 202) {
          const d = await r.json()
          this.approvalPending = { id: d.id, entry }
          this.showApprovalModal = true
          return
        }
        if (entry.marketplace_id === BUILTIN_MCP_REGISTRY_ID) {
          this.registryResults = this.registryResults.map(item =>
            item.id === entry.id ? { ...item, installed: true } : item
          )
        }
        if (!entry.workbench && !entry.experts?.length) Alpine.store('toast').show('ok', `已安装：${entry.name}`)
        await this.refreshInstall(entry)
      } else {
        const t = await readHTTPErrorMessage(r)
        if (r.status === 409 && entry.marketplace_id === BUILTIN_MCP_REGISTRY_ID) {
          Alpine.store('toast').show('warning', Alpine.store('i18n').t('connectors_registry_drift_hint'))
        } else {
          Alpine.store('toast').show('error', `安装失败：${t}`)
        }
      }
    } catch (e) {
      if (controller?.signal.aborted) await this.load()
      else Alpine.store('toast').show('error', `安装失败：${e.message}`)
    } finally {
      pendingInstalls.delete(entry.id)
      delete this.installing[entry.id]
    }
  },

  async resolveApproval(action) {
    const pending = this.approvalPending
    if (!pending) return
    this.showApprovalModal = false
    this.approvalPending = null
    try {
      const r = await fetch(`/v1/approvals/${pending.id}/resolve`, {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ action, comment: `User ${action} via UI` })
      })
      if (r.ok) {
        Alpine.store('toast').show(action === 'approve' ? 'ok' : 'info', `已${action==='approve'?'批准':'拒绝'}：${pending.entry.name}`)
        if (action === 'approve') {
          setTimeout(() => this.refreshInstall(pending.entry).catch(() => this.load()), 1500)
        }
      } else {
        const t = await readHTTPErrorMessage(r)
        Alpine.store('toast').show('error', `操作失败：${t}`)
      }
    } catch (e) {
      Alpine.store('toast').show('error', `操作失败：${e.message}`)
    }
  },

  // openUninstallConfirm 打开按包卸载确认弹窗（专家、专家团、工作台及冲突来源）。
  // 展示包名、同包角色、工作台及已知依赖方影响，冲突或身份不明时禁止猜测并引导显式选择来源。
  async openUninstallConfirm(card) {
    if (!card || this.uninstalling[card.id] || this.installing[card.id]) return
    const target = resolvePackageUninstallTarget(card, this.installed)
    const packageName = card.workbench?.name || card.display_name || card.name || target.catalogID || card.id
    const row = card.row || this.installedPluginFor(card)
    const modal = {
      card,
      row,
      packageName,
      target,
      dependents: [],
      selectedCatalogID: target.catalogID || '',
      canDisable: !!(row?.enabled && !target.conflict),
    }
    this.uninstallModal = modal
    this.showUninstallModal = true

    const pkgName = row?.name || card.name
    if (!pkgName || !this.installed?.length) return
    this.uninstallLoadingDeps = true
    try {
      const others = this.installed.filter(p => p && p.id !== row?.id)
      const depResults = await Promise.all(others.map(async (p) => {
        try {
          const r = await fetch(`/v1/plugins/${encodeURIComponent(p.id)}/dependencies`, { headers: authHeaders() })
          if (!r.ok) return null
          const deps = (await r.json()).dependencies || []
          return deps.some(d => d.name === pkgName) ? (p.display_name || p.name) : null
        } catch {
          return null
        }
      }))
      if (this.uninstallModal?.card?.id === card.id) {
        this.uninstallModal.dependents = depResults.filter(Boolean)
      }
    } finally {
      if (this.uninstallModal?.card?.id === card.id) this.uninstallLoadingDeps = false
    }
  },

  closeUninstallConfirm() {
    this.showUninstallModal = false
    this.uninstallModal = null
    this.uninstallLoadingDeps = false
  },

  async disableFromUninstallModal() {
    const modal = this.uninstallModal
    if (!modal?.row) return
    this.closeUninstallConfirm()
    await this.toggleUpstream({ row: modal.row })
    await Alpine.store('experts')?.load?.(true)
  },

  async confirmPackageUninstall() {
    const modal = this.uninstallModal
    if (!modal) return
    const chosen = (modal.selectedCatalogID || '').trim()
    if (!chosen || chosen.startsWith('pl_')) {
      Alpine.store('toast').show('error', Alpine.store('i18n').t('plugins_uninstall_ambiguous_hint'))
      return
    }
    const card = modal.card
    this.closeUninstallConfirm()
    await this.uninstall(card, chosen)
  },

  async _refreshAfterUninstall(catalogID, pluginRowID) {
    await this.load()
    try {
      await Alpine.store('experts')?.load?.(true)
    } catch { /* 静默 */ }
    try {
      await Alpine.store('skills')?.load?.()
    } catch { /* 静默 */ }
    const desk = Alpine.store('workbench')
    if (desk?.active?.row && (
      (pluginRowID && desk.active.row.id === pluginRowID) ||
      (catalogID && desk.active.row.catalog_id === catalogID)
    )) {
      desk.reset()
    }
  },

  async _pollUninstallStatus(target, maxAttempts = 20) {
    for (let i = 0; i < maxAttempts; i++) {
      await new Promise(resolve => setTimeout(resolve, Math.min(300 + i * 150, 1500)))
      let catalogList = null
      let pluginsList = null
      try {
        // 核对未过滤的全量目录（反映 extension_instances）与 /v1/plugins 运行时行，
        // 绝不以筛选后卡片消失、请求失败或 runtime 行单方面消失判成功。
        const [catRes, plRes] = await Promise.all([
          fetch('/v1/plugins/catalog', { headers: authHeaders() }),
          fetch('/v1/plugins', { headers: authHeaders() }),
        ])
        if (!catRes.ok || !plRes.ok) continue
        catalogList = (await catRes.json()).catalog || []
        pluginsList = (await plRes.json()).plugins || []
      } catch {
        continue
      }
      const verdict = evaluateUninstallPoll(catalogList, pluginsList, target)
      if (verdict.state === 'done' || verdict.state === 'failed') {
        return verdict
      }
    }
    return { state: 'timeout', error: '' }
  },

  async uninstall(entry, explicitCatalogID = '') {
    if (!entry) return
    const key = entry.id || explicitCatalogID
    if (!key || this.uninstalling[key] || this.installing[key]) return

    const row = entry.row || this.installedPluginFor(entry)
    const entryWithRow = row && !entry.row ? { ...entry, row } : entry
    const targetInfo = typeof resolvePackageUninstallTarget === 'function'
      ? resolvePackageUninstallTarget(entryWithRow, this.installed)
      : { catalogID: row?.catalog_id || entry.id || '', ambiguous: false }
    const sourceId = (explicitCatalogID || '').trim() || targetInfo.catalogID
    if (!sourceId || sourceId.startsWith('pl_')) {
      if (targetInfo.ambiguous && !explicitCatalogID) {
        await this.openUninstallConfirm(entryWithRow)
        return
      }
      Alpine.store('toast').show('error', Alpine.store('i18n').t('plugins_uninstall_ambiguous_hint'))
      return
    }

    const displayName = entry.workbench?.name || this.displayName(entry) || entry.name || sourceId
    const i18n = Alpine.store('i18n')

    delete this.uninstallErrors[key]
    this.uninstalling[key] = true
    try {
      const r = await fetch(`/v1/plugins/${encodeURIComponent(sourceId)}`, {
        method: 'DELETE',
        headers: authHeaders(),
      })
      if (!r.ok) {
        const t = await readHTTPErrorMessage(r)
        this.uninstallErrors[key] = t
        Alpine.store('toast').show('error', i18n.t('plugins_uninstall_failed_retry').replace('{0}', t))
        return
      }

      if (r.status === 202) {
        // 202 仅表示受理异步卸载，不得立即提示“已卸载”。
        Alpine.store('toast').show('info', i18n.t('plugins_uninstall_in_progress').replace('{0}', displayName))
        const outcome = await this._pollUninstallStatus({
          catalogID: sourceId,
          instanceID: entry.instance_id || (row?.id ? 'ext_' + row.id.replace(/^pl_/, '') : ''),
          pluginRowID: row?.id || '',
        })
        if (outcome.state === 'done') {
          delete this.uninstallErrors[key]
          if (this.isExternalRegistryMode) {
            this.registryResults = this.registryResults.map(item =>
              item.id === sourceId ? { ...item, installed: false } : item
            )
          }
          await this._refreshAfterUninstall(sourceId, row?.id || '')
          Alpine.store('toast').show('ok', i18n.t('plugins_uninstall_done').replace('{0}', displayName))
        } else if (outcome.state === 'failed') {
          this.uninstallErrors[key] = outcome.error
          await this.load()
          Alpine.store('toast').show('error', i18n.t('plugins_uninstall_failed_retry').replace('{0}', outcome.error))
        } else {
          await this.load()
          Alpine.store('toast').show('warning', i18n.t('plugins_uninstall_timeout'))
        }
        return
      }

      delete this.uninstallErrors[key]
      if (this.isExternalRegistryMode) {
        this.registryResults = this.registryResults.map(item =>
          item.id === sourceId ? { ...item, installed: false } : item
        )
      }
      await this._refreshAfterUninstall(sourceId, row?.id || '')
      Alpine.store('toast').show('ok', i18n.t('plugins_uninstall_done').replace('{0}', displayName))
    } catch (e) {
      const msg = e?.message || 'Network error'
      this.uninstallErrors[key] = msg
      Alpine.store('toast').show('error', i18n.t('plugins_uninstall_failed_retry').replace('{0}', msg))
    } finally {
      delete this.uninstalling[key]
    }
  },

  // upgrade 原地升级：保留实例 ID、安装路径、插件数据与用户配置。此前是「卸载再安装」——
  // 卸载会删插件数据与配置，且卸载异步进行，紧随其后的安装会因实例仍在卸载中被拒。
  upstreamStatus(entry) {
    if (entry.delisted) return '已下架 · 保留安装'
    if (entry.source_conflict) return '来源冲突 · 已暂停更新'
    if (entry.install_status === 'failed') return '安装失败 · 可重试'
    if (!entry.installed) return entry.upstream?.availability === 'CREDENTIAL_REQUIRED' ? '需要配置或授权' : '未安装'
    const row = this.installedPluginFor(entry)
    if (!row) return entry.install_status
    const server = row.mcp_servers?.[0]
    if (!row.enabled) return '已核验 · 未启用'
    if (!server) return '已启用'
    const auth = this.mcpAuth[server.id]
    if (auth?.auth_required) return '需要授权'
    if (server.connected) return '已连接 · ' + server.tool_count + ' 个工具'
    return server.error ? '连接失败' : '未连接'
  },

  async toggleUpstream(entry) {
    const row = entry.row || this.installedPluginFor(entry)
    if (!row) return
    const r = await fetch('/v1/plugins/' + encodeURIComponent(row.id), {
      method: 'PUT', headers: { ...authHeaders(), 'Content-Type': 'application/json' },
      body: JSON.stringify({ enabled: !row.enabled }),
    })
    if (!r.ok) Alpine.store('toast').show('error', await readHTTPErrorMessage(r))
    await this.load()
  },

  async upgrade(entry, action = '') {
    if (!entry.instance_id) return
    this.installing[entry.id] = true
    try {
      const r = await fetch(`/v1/plugins/${encodeURIComponent(entry.instance_id)}/upgrade${action}`, {
        method: 'POST',
        headers: { ...authHeaders(), ...(entry.source_pin ? { 'X-Polaris-Source-Pin': entry.source_pin } : {}) },
      })
      if (r.ok || r.status === 304) {
        Alpine.store('toast').show('ok', `已更新：${entry.name}`)
        await this.load()
      } else {
        const t = await readHTTPErrorMessage(r)
        Alpine.store('toast').show('error', `升级失败：${t}`)
      }
    } catch (e) {
      Alpine.store('toast').show('error', `升级失败：${e.message}`)
    } finally {
      delete this.installing[entry.id]
    }
  },

  resetCreateForm() {
    this.editingId = null
    this.createForm = {
      name: '', description: '', source: '', mp_type: 'plugin', url: '', transport: 'stdio', command: '', args: '', env: '', headers: '',
      oauthClientId: '', oauthClientSecret: '', oauthAuthServerMetadataUrl: '', oauthScopes: '',
      oauthClearSecret: false, oauthHasClientSecret: false,
    }
  },

  openCreateModal() {
    this.resetCreateForm()
    this.showCreateModal = true
  },

  // openEditMCPServer 打开「编辑连接器」表单（仅用于独立安装的远程传输 MCP，
  // 复用创建弹窗）。表单内含可折叠的「OAuth 预注册」区，预填自 /v1/mcp-servers
  // 已配置的 client_id/auth_server_metadata_url/scopes（不含明文/密文 secret，
  // 服务端只回 has_client_secret，见 8e-2 PUT .../oauth）。
  openEditMCPServer(entry) {
    const info = this.mcpAuth[entry.id] || {}
    const oauth = info.oauth || {}
    this.editingId = entry.id
    this.filter = 'mcp'
    this.createForm = {
      name: entry.name || '',
      description: '',
      source: '',
      mp_type: 'plugin',
      url: entry.url || '',
      transport: info.transport || entry.transport || 'stdio',
      command: entry.command || '',
      args: JSON.stringify(entry.args || []),
      env: '{}',
      headers: JSON.stringify(info.headers || {}),
      oauthClientId: oauth.client_id || '',
      oauthClientSecret: '',
      oauthAuthServerMetadataUrl: oauth.auth_server_metadata_url || '',
      oauthScopes: (oauth.scopes || []).join(' '),
      oauthClearSecret: false,
      oauthHasClientSecret: !!oauth.has_client_secret,
    }
    this.showCreateModal = true
  },

  async previewLocal() {
    const form = this.createForm
    const source = form.source
    try {
      const r = await fetch('/v1/plugins/create', { method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ source, preview: true }) })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      const data = await r.json()
      if (form.source === source) form.preview = { ...data, source }
    } catch (err) { Alpine.store('toast').show('error', err.message) }
  },

  async submitCreation() {
    if (this.editingId) {
      await this.submitEditMCPServer()
      return
    }
    let endpoint = ''
    let body = {}
    const filter = this.filter

    try {
      if (filter === 'skill') {
        endpoint = '/v1/skills/create'
        body = {
          name: this.createForm.name,
          source: this.createForm.source
        }
      } else if (filter === 'plugin') {
        endpoint = '/v1/plugins/create'
        const preview = this.createForm.preview
        body = {
          digest: preview?.source === this.createForm.source ? preview?.digest : undefined,
          name: this.createForm.name,
          source: this.createForm.source
        }
      } else if (filter === 'mcp') {
        endpoint = '/v1/mcp/create'
        body = {
          name: this.createForm.name,
          transport: this.createForm.transport,
          command: this.createForm.command,
          args: this.createForm.args ? JSON.parse(this.createForm.args) : [],
          env: this.createForm.env ? JSON.parse(this.createForm.env) : {},
          headers: this.createForm.headers ? JSON.parse(this.createForm.headers) : {},
          url: this.createForm.url
        }
      } else if (filter === 'marketplace') {
        endpoint = '/v1/plugins/marketplaces'
        body = {
          name: this.createForm.name,
          description: this.createForm.description,
          type: this.createForm.mp_type,
          publisher: 'user',
          repo_url: this.createForm.url
        }
      }

      const r = await fetch(endpoint, {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
      })

      if (r.ok) {
        Alpine.store('toast').show('ok', r.status === 202 ? Alpine.store('i18n').t('wb_pending') : `已创建：${this.createForm.name}`)
        this.showCreateModal = false
        await this.load()
      } else {
        const t = await readHTTPErrorMessage(r)
        Alpine.store('toast').show('error', `创建失败：${t}`)
      }
    } catch (e) {
      Alpine.store('toast').show('error', `创建失败：${e.message}`)
    }
  },

  // submitEditMCPServer 编辑已安装的独立 MCP 连接器：先 PUT 基础字段，
  // 远程传输时再 PUT OAuth 预注册字段（stdio 无 OAuth 语义，跳过第二步）。
  async submitEditMCPServer() {
    const id = this.editingId
    const f = this.createForm
    try {
      const r = await fetch(`/v1/mcp-servers/${encodeURIComponent(id)}`, {
        method: 'PUT',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: f.name,
          transport: f.transport,
          command: f.command,
          args: f.args ? JSON.parse(f.args) : [],
          env: f.env ? JSON.parse(f.env) : {},
          headers: f.headers ? JSON.parse(f.headers) : {},
          url: f.url,
          enabled: true,
        }),
      })
      if (!r.ok) {
        const t = await readHTTPErrorMessage(r)
        Alpine.store('toast').show('error', `保存失败：${t}`)
        return
      }
      if (f.transport !== 'stdio') {
        if (f.oauthAuthServerMetadataUrl && !f.oauthAuthServerMetadataUrl.startsWith('https://')) {
          Alpine.store('toast').show('error', '授权服务器元数据 URL 必须使用 https')
          return
        }
        const or = await fetch(`/v1/mcp-servers/${encodeURIComponent(id)}/oauth`, {
          method: 'PUT',
          headers: { ...authHeaders(), 'Content-Type': 'application/json' },
          body: JSON.stringify({
            client_id: f.oauthClientId,
            auth_server_metadata_url: f.oauthAuthServerMetadataUrl,
            scopes: (f.oauthScopes || '').split(/\s+/).filter(Boolean),
            client_secret: f.oauthClearSecret ? null : f.oauthClientSecret,
          }),
        })
        if (!or.ok) {
          const t = await readHTTPErrorMessage(or)
          Alpine.store('toast').show('error', `OAuth 配置保存失败：${t}`)
          return
        }
      }
      Alpine.store('toast').show('ok', `已保存：${f.name}`)
      this.showCreateModal = false
      this.resetCreateForm()
      await this.load()
    } catch (e) {
      Alpine.store('toast').show('error', `保存失败：${e.message}`)
    }
  },

  // authorizeConnector 发起一次 MCP OAuth 授权：弹出授权服务器页面，通过
  // postMessage（回调页 window.opener.postMessage）或弹窗关闭两种信号感知完成，
  // 随后刷新列表。origin 校验防止其它窗口伪造消息触发误刷新。
  async authorizeConnector(entry) {
    this.authorizing[entry.id] = true
    try {
      const r = await fetch(`/v1/mcp-servers/${encodeURIComponent(entry.id)}/oauth/authorize`, {
        method: 'POST',
        headers: authHeaders(),
      })
      if (!r.ok) {
        const t = await readHTTPErrorMessage(r)
        Alpine.store('toast').show('error', `发起授权失败：${t}`)
        return
      }
      const d = await r.json()
      const popup = window.open(d.authorization_url, 'polaris-oauth', 'popup,width=600,height=720')
      let settled = false
      const finish = () => {
        if (settled) return
        settled = true
        window.removeEventListener('message', onMessage)
        clearInterval(poll)
        this.load()
      }
      const onMessage = (event) => {
        if (event.origin !== location.origin) return
        if (!event.data || event.data.type !== 'polaris-mcp-oauth') return
        finish()
      }
      window.addEventListener('message', onMessage)
      const poll = setInterval(() => {
        if (!popup || popup.closed) finish()
      }, 1000)
    } catch (e) {
      Alpine.store('toast').show('error', `发起授权失败：${e.message}`)
    } finally {
      delete this.authorizing[entry.id]
    }
  },

  // deauthorizeConnector 注销：删除已获取的令牌并触发重连，重连会因无令牌
  // 重新置为「需要授权」（见网关 DELETE .../oauth/token 注释）。
  async deauthorizeConnector(entry) {
    this.deauthorizing[entry.id] = true
    try {
      const r = await fetch(`/v1/mcp-servers/${encodeURIComponent(entry.id)}/oauth/token`, {
        method: 'DELETE',
        headers: authHeaders(),
      })
      if (r.ok) {
        Alpine.store('toast').show('ok', `已注销授权：${entry.name}`)
        await this.load()
      } else {
        const t = await readHTTPErrorMessage(r)
        Alpine.store('toast').show('error', `注销失败：${t}`)
      }
    } catch (e) {
      Alpine.store('toast').show('error', `注销失败：${e.message}`)
    } finally {
      delete this.deauthorizing[entry.id]
    }
  },

  // onDetail 目录卡片「详情」统一入口：已安装的 plugin 走 pluginRow 详情（可配置），
  // 其余（未安装、skill、mcp）走目录条目详情。旧实现对有 homepage 的条目渲染
  // <a target=_blank>，桌面外壳里新窗口请求被 WebView 吞掉，表现为点击无反应。
  onDetail(entry) {
    const row = (entry.upstream || entry.type === 'plugin') ? this.installedPluginFor(entry) : null
    if (row) { this.openDetail(row); return }
    this.showDetail = false
    this.entryDetail = entry
    this.entryTab = 'docs'
    this.resetDocState()
    this.resetEnrichmentState()
    this.showEntryDetail = true
    this.loadDocumentation(entry)
    if (this.canEnrichEntry(entry)) {
      this.loadEnrichmentContext(entry)
    }
  },

  closeEntryDetail() {
    this.showEntryDetail = false
    this.entryDetail = null
    this.resetDocState()
    this.resetEnrichmentState()
  },

  switchEntryTab(tab) {
    this.entryTab = tab
    if (tab === 'docs') {
      this.loadDocumentation(this.entryDetail)
      if (this.canEnrichEntry(this.entryDetail) && !this.enrichPolicy && !this.enrichPollingDraftId) {
        this.loadEnrichmentContext(this.entryDetail)
      }
    }
  },

  // ── 插件详情弹窗：setup / config / docs / apps / dependencies / agents / hooks / channels ──

  // 扩展详情默认显示说明；设置入口传入的显式 tab 保持优先。
  openDetail(pluginRow, tab) {
    this.showEntryDetail = false
    this.detail = pluginRow
    this.detailTab = tab || 'docs'
    this.detailData = { setup: null, config: null, apps: null, deps: null, agents: null, hooks: null, channels: null }
    this.detailConfigValues = {}
    this.detailConfigClear = {}
    this.resetDocState()
    this.resetEnrichmentState()
    this.showDetail = true
    this.switchDetailTab(this.detailTab)
  },

  // closeDetail 弹窗关闭：停止状态轮询并卸载页内设置视图（iframe 不随弹窗隐藏而释放）。
  closeDetail() {
    clearInterval(this._setupPoll)
    this._setupPoll = null
    this._teardownSetupView()
    this.resetDocState()
    this.resetEnrichmentState()
    this.showDetail = false
    this.detail = null
  },

  switchDetailTab(tab) {
    this.detailTab = tab
    clearInterval(this._setupPoll)
    this._setupPoll = null
    if (tab === 'setup') {
      this._setupPoll = setInterval(() => {
        if (this.showDetail && this.detailTab === 'setup' && !document.hidden) this._loadDetailSetup()
      }, 5000)
    }
    if (tab === 'docs') {
      const entry = this.currentDocEntry()
      this.loadDocumentation(entry)
      if (this.canEnrichEntry(entry)) {
        this.loadEnrichmentContext(entry)
      }
    } else if (!this.detailData[tab]) {
      this.loadDetailTab(tab)
    }
  },

  // targetCatalogId 统一解析扩展文档目标标识（兼容 catalog ID、已安装 pluginRow 的 catalog_id、来源直装 ext_xxx）
  targetCatalogId(entry) {
    if (!entry) return ''
    if (typeof entry === 'string') return entry
    if (entry.catalog_id && !entry.catalog_id.startsWith('pl_')) {
      return entry.catalog_id
    }
    if (entry.id && !entry.id.startsWith('pl_')) {
      return entry.id
    }
    return entry.catalog_id || entry.instance_id || entry.id || ''
  },

  currentDocEntry() {
    if (this.showDetail && this.detail) {
      const catId = this.targetCatalogId(this.detail)
      const found = this.catalog.find(e => e.id === catId || (catId && e.catalog_id === catId) || e.legacy_catalog_ids?.includes(catId))
      if (found) return { ...found, catalog_id: catId }
      return this.detail
    }
    if (this.showEntryDetail && this.entryDetail) {
      return this.entryDetail
    }
    return null
  },

  hasDocSource() {
    if (!this.doc) return false
    if (this.doc.fallback_reason === 'no_source_document') return false
    return !!(this.doc.source?.sha256 || this.doc.markdown || this.doc.translation?.source_sha256)
  },

  // docNeedsTranslation 判定当前请求中文时，是否具备有效英文源但缺少中文翻译
  docNeedsTranslation() {
    if (this.docLocale !== 'zh-CN') return false
    if (!this.hasDocSource()) return false
    if (this.doc.stale || this.doc.status === 'stale') return true
    if (this.doc.resolved_locale === 'en') return true
    if (this.doc.fallback_reason === 'untranslated') return true
    if (!this.doc.translation && this.doc.resolved_locale !== 'zh-CN') return true
    if (this.doc.status === 'missing') return true
    return false
  },

  resetDocState() {
    this._docGen++
    if (this._docAbortController) {
      try { this._docAbortController.abort() } catch {}
      this._docAbortController = null
    }
    if (this._docPollTimer) {
      clearTimeout(this._docPollTimer)
      clearInterval(this._docPollTimer)
      this._docPollTimer = null
    }
    this.doc = null
    this.docLoading = false
    this.docError = null
    this.docTranslating = false
    this.docPollingTaskId = null
    this._activeDocKey = null
  },

  async loadDocumentation(entry, forceLocale) {
    if (!entry) return
    const catalogId = this.targetCatalogId(entry)
    if (!catalogId) return

    let locale = forceLocale
    if (!locale) {
      locale = this.isZh() ? 'zh-CN' : 'en'
    }
    this.docLocale = locale

    this.resetDocState()
    const gen = this._docGen
    const docKey = `${catalogId}::${locale}`
    this._activeDocKey = docKey
    this.docLoading = true
    this.docError = null

    const ac = new AbortController()
    this._docAbortController = ac

    try {
      const params = new URLSearchParams()
      params.set('catalog_id', catalogId)
      params.set('locale', locale)
      const res = await fetch(`/v1/plugins/documentation?${params.toString()}`, {
        headers: authHeaders(),
        signal: ac.signal
      })

      if (!res.ok) {
        const msg = await readHTTPErrorMessage(res)
        throw new Error(msg || `HTTP ${res.status}`)
      }

      const data = await res.json()

      // 世代、目标标识与弹窗有效性校验（防竞态与脏写）
      if (this._docGen !== gen) return
      if (this._activeDocKey !== docKey) return
      if (!this.showDetail && !this.showEntryDetail) return
      if (this.targetCatalogId(this.currentDocEntry()) !== catalogId) return

      this.doc = data
      this.docLoading = false

      if ((data.status === 'queued' || data.status === 'translating') && data.task_id) {
        this.startPollingTask(data.task_id, entry, gen)
      }
    } catch (err) {
      if (err.name === 'AbortError') return
      if (this._docGen !== gen || this._activeDocKey !== docKey) return
      this.docLoading = false
      this.docError = err.message
    }
  },

  async triggerTranslation(entry) {
    if (!entry || this.docTranslating) return
    const catalogId = this.targetCatalogId(entry)
    if (!catalogId) return

    const gen = this._docGen
    const sourceSha = this.doc?.source?.sha256 || ''
    this.docTranslating = true
    this.docError = null

    try {
      const body = {
        catalog_id: catalogId,
        locale: 'zh-CN',
        source_sha256: sourceSha
      }
      const res = await fetch('/v1/plugins/documentation/translations', {
        method: 'POST',
        headers: authHeaders(),
        body: JSON.stringify(body)
      })

      // 世代与活跃条目校验：切换条目或关闭后立即丢弃响应，防止旧任务串页
      if (this._docGen !== gen || (!this.showDetail && !this.showEntryDetail) ||
          this.targetCatalogId(this.currentDocEntry()) !== catalogId) {
        return
      }

      if (res.status === 202) {
        const task = await res.json()
        if (this._docGen !== gen || (!this.showDetail && !this.showEntryDetail) ||
            this.targetCatalogId(this.currentDocEntry()) !== catalogId) {
          return
        }

        this.docTranslating = false
        if (task.task_id) {
          this.startPollingTask(task.task_id, entry, gen, task.retry_after)
        } else {
          await this.loadDocumentation(entry, 'zh-CN')
        }
        return
      }

      if (res.status === 403) {
        const err = await res.json().catch(() => ({}))
        if (this._docGen !== gen) return
        if (err.code === 'builtin_translation_managed') {
          this.docError = Alpine.store('i18n').t('plugin_doc_builtin_managed')
        } else {
          this.docError = err.error || '无权执行翻译'
        }
        this.docTranslating = false
        return
      }

      if (res.status === 409) {
        if (this._docGen !== gen) return
        this.docError = '源正文已更新，正在重新加载...'
        this.docTranslating = false
        await this.loadDocumentation(entry, 'zh-CN')
        return
      }

      if (res.status === 429) {
        const retryAfter = res.headers.get('Retry-After') || 5
        if (this._docGen !== gen) return
        this.docError = `请求过于频繁，请等待 ${retryAfter} 秒后重试`
        this.docTranslating = false
        return
      }

      const msg = await readHTTPErrorMessage(res)
      if (this._docGen !== gen) return
      throw new Error(msg || `HTTP ${res.status}`)
    } catch (err) {
      if (this._docGen === gen) {
        this.docTranslating = false
        this.docError = err.message
      }
    }
  },

  startPollingTask(taskId, entry, gen, initialRetryAfter = 0) {
    if (this._docPollTimer) {
      clearTimeout(this._docPollTimer)
      clearInterval(this._docPollTimer)
      this._docPollTimer = null
    }

    const catalogId = this.targetCatalogId(entry)
    this.docPollingTaskId = taskId
    let attempts = 0
    const maxAttempts = 60
    const initialDelay = Math.max(2000, (initialRetryAfter || 0) * 1000)

    const poll = async () => {
      attempts++
      // 边界守卫：世代变动、弹窗关闭、活跃条目失配或任务ID失效时即刻退出
      if (this._docGen !== gen || (!this.showDetail && !this.showEntryDetail) ||
          this.targetCatalogId(this.currentDocEntry()) !== catalogId ||
          this.docPollingTaskId !== taskId) {
        if (this._docPollTimer) {
          clearTimeout(this._docPollTimer)
          this._docPollTimer = null
        }
        return
      }

      try {
        const res = await fetch(`/v1/plugins/documentation/translations?task_id=${encodeURIComponent(taskId)}`, {
          headers: authHeaders()
        })

        if (this._docGen !== gen || (!this.showDetail && !this.showEntryDetail) ||
            this.targetCatalogId(this.currentDocEntry()) !== catalogId ||
            this.docPollingTaskId !== taskId) {
          return
        }

        if (!res.ok) {
          throw new Error(`HTTP ${res.status}`)
        }

        const data = await res.json()

        if (this._docGen !== gen || (!this.showDetail && !this.showEntryDetail) ||
            this.targetCatalogId(this.currentDocEntry()) !== catalogId ||
            this.docPollingTaskId !== taskId) {
          return
        }

        if (data.status === 'ready') {
          this.docPollingTaskId = null
          if (this._docPollTimer) {
            clearTimeout(this._docPollTimer)
            this._docPollTimer = null
          }
          await this.loadDocumentation(entry, 'zh-CN')
          return
        }

        if (data.status === 'failed') {
          this.docPollingTaskId = null
          if (this._docPollTimer) {
            clearTimeout(this._docPollTimer)
            this._docPollTimer = null
          }
          this.docError = data.error_code || '翻译任务失败'
          return
        }

        if (data.status === 'budget_exceeded') {
          this.docPollingTaskId = null
          if (this._docPollTimer) {
            clearTimeout(this._docPollTimer)
            this._docPollTimer = null
          }
          this.docError = Alpine.store('i18n').t('plugin_doc_budget_exceeded')
          return
        }

        if (attempts >= maxAttempts) {
          this.docPollingTaskId = null
          if (this._docPollTimer) {
            clearTimeout(this._docPollTimer)
            this._docPollTimer = null
          }
          this.docError = '翻译超时，请稍后刷新重试'
          return
        }

        // 依据服务端每轮返回的 retry_after 动态设置下次轮询延时，避免 setInterval 请求重叠
        const nextDelay = Math.max(2000, (data.retry_after || 0) * 1000)
        this._docPollTimer = setTimeout(poll, nextDelay)
      } catch {
        if (this._docGen !== gen) return
        if (attempts >= maxAttempts) {
          this.docPollingTaskId = null
          if (this._docPollTimer) {
            clearTimeout(this._docPollTimer)
            this._docPollTimer = null
          }
          this.docError = '轮询任务状态失败，请刷新重试'
        } else {
          this._docPollTimer = setTimeout(poll, 3000)
        }
      }
    }

    this._docPollTimer = setTimeout(poll, initialDelay)
  },

  async loadDetailTab(tab) {
    if (!this.detail) return
    this.detailLoading[tab] = true
    try {
      if (tab === 'setup') await this._loadDetailSetup()
      else if (tab === 'config') await this._loadDetailConfig()
      else if (tab === 'apps') await this._loadDetailApps()
      else if (tab === 'deps') await this._loadDetailDeps()
      else if (tab === 'agents') await this._loadDetailAgents()
      else if (tab === 'hooks') await this._loadDetailHooks()
      else if (tab === 'channels') await this._loadDetailChannels()
    } catch (e) {
      Alpine.store('toast').show('error', `加载失败：${e.message}`)
    } finally {
      delete this.detailLoading[tab]
    }
  },

  // _loadDetailSetup 读取 statusTool 的就绪状态与逐项清单；无法得出结论时 ready=null。
  // 同步刷新卡片上的就绪徽标，弹窗内完成设置后不必重新加载列表。
  async _loadDetailSetup() {
    const row = this.detail
    if (!row) return
    let d = null
    try {
      const r = await fetch(`/v1/plugins/${encodeURIComponent(row.id)}/setup-status`, { headers: authHeaders() })
      d = r.ok ? await r.json() : null
    } catch { /* 轮询中的瞬时失败按未知处理 */ }
    if (!this.detail || this.detail.id !== row.id) return
    const ready = d && typeof d.ready === 'boolean' ? d.ready : null
    this.detailData.setup = { ready, message: (d && d.message) || '', checks: (d && d.checks) || [] }
    if (ready !== null) this.setupReady = { ...this.setupReady, [row.id]: { ready, message: this.detailData.setup.message } }
  },

  async _loadDetailConfig() {
    const r = await fetch(`/v1/plugins/${encodeURIComponent(this.detail.id)}/config`, { headers: authHeaders() })
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    this.detailData.config = await r.json()
  },

  async _loadDetailApps() {
    const r = await fetch(`/v1/plugins/${encodeURIComponent(this.detail.id)}/apps`, { headers: authHeaders() })
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    const d = await r.json()
    this.detailData.apps = d.apps || []
  },

  async _loadDetailDeps() {
    const r = await fetch(`/v1/plugins/${encodeURIComponent(this.detail.id)}/dependencies`, { headers: authHeaders() })
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    const d = await r.json()
    this.detailData.deps = d.dependencies || []
  },

  // _loadDetailAgents GET /v1/agents 是全局列表（子 Agent 未按插件建索引），按
  // source === "plugin:<id>" 客户端过滤。
  async _loadDetailAgents() {
    const r = await fetch('/v1/agents', { headers: authHeaders() })
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    const d = await r.json()
    const want = `plugin:${this.detail.id}`
    this.detailData.agents = (d.agents || []).filter(a => a.source === want)
  },

  // _loadDetailHooks GET /v1/hooks 同样是全局列表，按 plugin_id 客户端过滤。
  async _loadDetailHooks() {
    const r = await fetch('/v1/hooks', { headers: authHeaders() })
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    const d = await r.json()
    this.detailData.hooks = (d.sources || []).filter(s => s.plugin_id === this.detail.id)
  },

  // _loadDetailChannels GET /v1/plugins/channels 同样是全局列表，按 plugin_id 客户端过滤。
  async _loadDetailChannels() {
    const r = await fetch('/v1/plugins/channels', { headers: authHeaders() })
    if (!r.ok) throw new Error(`HTTP ${r.status}`)
    const d = await r.json()
    this.detailData.channels = (d.channels || []).filter(c => c.plugin_id === this.detail.id)
  },

  // configValueKey scope 可能为空串（插件级选项），与 key 之间需要分隔符防止
  // "a"+"bc" 与 "ab"+"c" 撞键；\x00 在合法 scope/key 取值中不可能出现。
  configValueKey(scope, key) { return `${scope}\x00${key}` },

  // configFieldModel 表单双向绑定的取值：用户本次编辑过的值优先；否则用已保存的值
  // （非敏感项）；敏感项已设置时不回显明文，留空表示"不变更"。saved.value / opt.default
  // 都是 Go json.RawMessage 字段，经 fetch().json() 后已是原生 JS 值（数字/字符串/布尔/
  // 数组），不需要（也不能）再 JSON.parse 一次。
  configFieldModel(scope, opt) {
    const k = this.configValueKey(scope, opt.key)
    if (k in this.detailConfigValues) return this.detailConfigValues[k]
    if (opt.sensitive) return ''
    const saved = (this.detailData.config?.values || []).find(v => v.scope === scope && v.key === opt.key)
    if (saved && saved.value !== undefined) return saved.value
    if (opt.default !== undefined) return opt.default
    return opt.type === 'boolean' ? false : (opt.multiple ? [] : '')
  },
  setConfigField(scope, key, value) {
    this.detailConfigValues[this.configValueKey(scope, key)] = value
  },
  isConfigSet(scope, key) {
    return !!(this.detailData.config?.values || []).find(v => v.scope === scope && v.key === key && v.is_set)
  },

  // saveDetailConfig 只提交本次编辑过的字段（detailConfigValues）与显式清除的字段
  // （detailConfigClear）；未触碰的敏感项留在服务端原值不变（PUT 语义：未出现在
  // 更新集合中的敏感项保留原值，见 lifecycle.ConfigUpdate 注释）。
  async saveDetailConfig() {
    const updates = []
    for (const [k, cleared] of Object.entries(this.detailConfigClear)) {
      if (!cleared) continue
      const [scope, key] = k.split('\x00')
      updates.push({ scope, key, value: null })
    }
    for (const [k, value] of Object.entries(this.detailConfigValues)) {
      if (this.detailConfigClear[k]) continue
      const [scope, key] = k.split('\x00')
      // value 直接嵌入外层 JSON.stringify（不再手动 JSON.stringify 一次）：
      // 后端 ConfigUpdate.Value 是 json.RawMessage，按 option.Type 原生反序列化校验，
      // 若这里先转成字符串会把布尔/数字统统包成 JSON 字符串，类型校验必然失败。
      updates.push({ scope, key, value })
    }
    if (updates.length === 0) {
      Alpine.store('toast').show('ok', '没有改动')
      return
    }
    this.detailLoading.config = true
    try {
      const r = await fetch(`/v1/plugins/${encodeURIComponent(this.detail.id)}/config`, {
        method: 'PUT',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ values: updates }),
      })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      Alpine.store('toast').show('ok', '配置已保存')
      this.detailConfigValues = {}
      this.detailConfigClear = {}
      await this._loadDetailConfig()
    } catch (e) {
      Alpine.store('toast').show('error', `保存失败：${e.message}`)
    } finally {
      delete this.detailLoading.config
    }
  },

  async bindApp(alias, serverID) {
    this.bindingApp[alias] = true
    try {
      const r = await fetch(`/v1/plugins/${encodeURIComponent(this.detail.id)}/apps/${encodeURIComponent(alias)}`, {
        method: 'PUT',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ server_id: serverID }),
      })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      Alpine.store('toast').show('ok', serverID ? `已绑定 ${alias}` : `已解绑 ${alias}`)
      await this._loadDetailApps()
    } catch (e) {
      Alpine.store('toast').show('error', `绑定失败：${e.message}`)
    } finally {
      delete this.bindingApp[alias]
    }
  },

  async trustHook(src) {
    try {
      const r = await fetch('/v1/hooks/trust', {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ key: src.key, digest: src.digest }),
      })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      Alpine.store('toast').show('ok', `已信任：${src.key}`)
      await this._loadDetailHooks()
    } catch (e) {
      Alpine.store('toast').show('error', `信任失败：${e.message}`)
    }
  },

  async revokeHookTrust(src) {
    try {
      const r = await fetch(`/v1/hooks/trust?key=${encodeURIComponent(src.key)}`, { method: 'DELETE', headers: authHeaders() })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      Alpine.store('toast').show('ok', `已撤销信任：${src.key}`)
      await this._loadDetailHooks()
    } catch (e) {
      Alpine.store('toast').show('error', `撤销失败：${e.message}`)
    }
  },

  async toggleChannel(ch) {
    try {
      const r = await fetch('/v1/plugins/channels', {
        method: 'PUT',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ plugin_id: ch.plugin_id, server: ch.server, enabled: !ch.enabled, permission_relay: ch.permission_relay }),
      })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      await this._loadDetailChannels()
    } catch (e) {
      Alpine.store('toast').show('error', `切换失败：${e.message}`)
    }
  },

  async togglePermissionRelay(ch) {
    try {
      const r = await fetch('/v1/plugins/channels', {
        method: 'PUT',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ plugin_id: ch.plugin_id, server: ch.server, enabled: ch.enabled, permission_relay: !ch.permission_relay }),
      })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      await this._loadDetailChannels()
    } catch (e) {
      Alpine.store('toast').show('error', `切换失败：${e.message}`)
    }
  },

  depStateBadge(state) {
    return { ok: 'badge-success', missing: 'badge-error', disabled: 'badge-warning', version_mismatch: 'badge-warning' }[state] || 'badge-ghost'
  },

  async prunePlugins() {
    try {
      const r = await fetch('/v1/plugins/prune', { method: 'POST', headers: authHeaders() })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      const d = await r.json()
      const n = (d.pruned || []).length
      Alpine.store('toast').show('ok', n > 0 ? `已清理 ${n} 个孤儿依赖插件` : '没有可清理的插件')
      if (n > 0) await this.load()
    } catch (e) {
      Alpine.store('toast').show('error', `清理失败：${e.message}`)
    }
  },

  // ── 自建扩展零成本规则、手动分类与可选 AI 草稿预览（仅非内置、仅显式触发）──
  canEnrichEntry(entry) {
    if (!entry || this.isBuiltinEntry(entry)) return false
    const id = this.targetCatalogId ? this.targetCatalogId(entry) : entry.id
    if (!id) return false
    if (id.startsWith('polarisagi/polaris-official') || id.startsWith('builtin/')) return false
    return true
  },

  entrySourceKey(entry) {
    if (!entry) return 'user'
    if (entry.marketplace_id) return entry.marketplace_id
    const id = this.targetCatalogId ? this.targetCatalogId(entry) : entry.id
    if (id && id.includes('/')) {
      const mp = this.marketplaces.find(m => id.startsWith(m.id + '/'))
      if (mp) return mp.id
    }
    return 'user'
  },

  enrichErrorMessage(codeOrMsg) {
    const raw = String(codeOrMsg || '').trim()
    if (!raw) return ''
    const key = 'plugins_enrich_err_' + raw
    const translated = Alpine.store('i18n').t(key)
    return translated && translated !== key ? translated : raw
  },

  enrichStatusLabel(status) {
    const key = 'plugins_enrich_status_' + String(status || '').trim()
    const translated = Alpine.store('i18n').t(key)
    return translated && translated !== key ? translated : (status || '')
  },

  // stopEnrichmentPolling 只停止前端查询定时器，不取消后台正在执行的任务。
  stopEnrichmentPolling() {
    if (this._enrichPollTimer) {
      clearTimeout(this._enrichPollTimer)
      this._enrichPollTimer = null
    }
    this.enrichPollingDraftId = null
    this._enrichPollAttempts = 0
  },

  resetEnrichmentState() {
    this._enrichGen = (this._enrichGen || 0) + 1
    this.stopEnrichmentPolling()
    this.enrichRuleSuggestion = null
    this.enrichDraft = null
    this.enrichDrafts = []
    this.enrichLoading = false
    this.enrichError = ''
    this.enrichNotice = ''
    this.enrichPolicy = null
    this.enrichConsentOnce = false
    this.enrichOverwriteManual = false
    this.enrichEditOpen = false
    this.enrichEditForm = { topicsText: '', departmentsText: '', industriesText: '', lifeText: '', name_zh: '', summary_zh: '', doc_zh: '' }
  },

  _isCurrentEnrichTarget(catalogID, gen) {
    if (gen !== this._enrichGen) return false
    const cur = this.currentDocEntry()
    if (!cur) return false
    return (this.targetCatalogId ? this.targetCatalogId(cur) : cur.id) === catalogID
  },

  async loadEnrichmentContext(entry) {
    if (!this.canEnrichEntry(entry)) return
    const targetID = this.targetCatalogId ? this.targetCatalogId(entry) : entry.id
    const sourceKey = this.entrySourceKey(entry)
    const gen = this._enrichGen
    this.enrichPolicySource = sourceKey
    try {
      const [polResp, draftsResp] = await Promise.all([
        fetch('/v1/plugins/enrichment/policy?source_key=' + encodeURIComponent(sourceKey), { headers: authHeaders() }),
        fetch('/v1/plugins/enrichment/drafts?catalog_id=' + encodeURIComponent(targetID), { headers: authHeaders() }),
      ])
      if (!this._isCurrentEnrichTarget(targetID, gen)) return
      if (polResp.ok) {
        this.enrichPolicy = await polResp.json()
      }
      if (draftsResp.ok) {
        const data = await draftsResp.json()
        const list = Array.isArray(data?.drafts) ? data.drafts : []
        this.enrichDrafts = list
        const latest = list[0] || null
        this.enrichDraft = latest
        if (latest && (latest.status === 'queued' || latest.status === 'running')) {
          this._pollEnrichmentDraft(targetID, latest.draft_id, gen)
        }
      }
    } catch { /* 只读恢复失败不影响详情正常打开 */ }
  },

  _pollEnrichmentDraft(catalogID, draftID, gen) {
    this.stopEnrichmentPolling()
    this.enrichPollingDraftId = draftID
    this._enrichPollAttempts = 0
    const maxAttempts = 40
    const poll = async () => {
      if (!this._isCurrentEnrichTarget(catalogID, gen) || this.enrichPollingDraftId !== draftID) {
        this.stopEnrichmentPolling()
        return
      }
      if (this._enrichPollAttempts >= maxAttempts) {
        this.stopEnrichmentPolling()
        this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_poll_timeout')
        return
      }
      this._enrichPollAttempts++
      try {
        const r = await fetch('/v1/plugins/enrichment/drafts?draft_id=' + encodeURIComponent(draftID), {
          headers: authHeaders(),
        })
        if (!this._isCurrentEnrichTarget(catalogID, gen) || this.enrichPollingDraftId !== draftID) return
        if (!r.ok) {
          this.stopEnrichmentPolling()
          this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
          return
        }
        const cur = await r.json()
        if (!this._isCurrentEnrichTarget(catalogID, gen) || this.enrichPollingDraftId !== draftID) return
        this.enrichDraft = cur
        if (cur.status !== 'queued' && cur.status !== 'running') {
          this.stopEnrichmentPolling()
          if (cur.error_code) {
            this.enrichError = this.enrichErrorMessage(cur.error_code)
          }
          return
        }
      } catch (e) {
        if (!this._isCurrentEnrichTarget(catalogID, gen) || this.enrichPollingDraftId !== draftID) return
        this.stopEnrichmentPolling()
        this.enrichError = this.enrichErrorMessage(e.message || 'Error')
        return
      }
      const delay = this._enrichPollAttempts < 5 ? 1000 : 2500
      this._enrichPollTimer = setTimeout(poll, delay)
    }
    this._enrichPollTimer = setTimeout(poll, 800)
  },

  openEnrichEdit(source = null) {
    const entry = this.currentDocEntry()
    const d = source
    const listToText = (arr) => Array.isArray(arr) ? arr.join(', ') : ''
    if (d) {
      this.enrichEditForm = {
        topicsText: listToText(d.suggested_topics),
        departmentsText: listToText(d.suggested_departments),
        industriesText: listToText(d.suggested_industries),
        lifeText: listToText(d.suggested_life),
        name_zh: d.suggested_name_zh || '',
        summary_zh: d.suggested_summary_zh || '',
        doc_zh: d.suggested_doc_zh || '',
      }
    } else {
      this.enrichEditForm = {
        topicsText: listToText(entry?.topics),
        departmentsText: listToText(entry?.departments),
        industriesText: listToText(entry?.industries),
        lifeText: listToText(entry?.life),
        name_zh: entry?.name_zh || '',
        summary_zh: entry?.summary_zh || '',
        doc_zh: '',
      }
    }
    this.enrichEditOpen = true
  },

  _parseIdList(text) {
    return String(text || '')
      .split(/[,，\s]+/)
      .map(s => s.trim())
      .filter(Boolean)
  },

  async saveManualFromEdit(entry) {
    const ok = await this.saveManualClassification(entry, {
      topics: this._parseIdList(this.enrichEditForm.topicsText),
      departments: this._parseIdList(this.enrichEditForm.departmentsText),
      industries: this._parseIdList(this.enrichEditForm.industriesText),
      life: this._parseIdList(this.enrichEditForm.lifeText),
      cleared: false,
      name_zh: this.enrichEditForm.name_zh || '',
      summary_zh: this.enrichEditForm.summary_zh || '',
    })
    if (ok) {
      this.enrichEditOpen = false
      this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_manual_saved')
      this._syncEntryDetailFromCatalog()
    }
    return ok
  },

  async applyLocalRuleSuggestion(entry) {
    const sug = this.enrichRuleSuggestion
    if (!sug) return false
    const ok = await this.saveManualClassification(entry, {
      topics: sug.topics || [],
      departments: sug.departments || [],
      industries: sug.industries || [],
      life: sug.life || [],
      cleared: false,
    })
    if (ok) {
      this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_manual_saved')
      this._syncEntryDetailFromCatalog()
    }
    return ok
  },

  async clearClassification(entry) {
    const ok = await this.saveManualClassification(entry, { cleared: true, topics: [], departments: [], industries: [], life: [] })
    if (ok) {
      this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_cleared_done')
      this._syncEntryDetailFromCatalog()
    }
    return ok
  },

  async adoptEditedDraft(draftID) {
    const override = {
      overwrite_manual: !!this.enrichOverwriteManual,
    }
    if (this.enrichEditOpen) {
      override.topics = this._parseIdList(this.enrichEditForm.topicsText)
      override.departments = this._parseIdList(this.enrichEditForm.departmentsText)
      override.industries = this._parseIdList(this.enrichEditForm.industriesText)
      override.life = this._parseIdList(this.enrichEditForm.lifeText)
      override.name_zh = this.enrichEditForm.name_zh || ''
      override.summary_zh = this.enrichEditForm.summary_zh || ''
      override.doc_zh = this.enrichEditForm.doc_zh || ''
    }
    const adopted = await this.adoptEnrichmentDraft(draftID, override)
    if (adopted) {
      this.enrichEditOpen = false
      this.enrichOverwriteManual = false
      this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_adopted_done')
      this._syncEntryDetailFromCatalog()
      const cur = this.currentDocEntry()
      if (cur) await this.loadDocumentation(cur, 'zh-CN')
    }
    return adopted
  },

  _syncEntryDetailFromCatalog() {
    if (this.showEntryDetail && this.entryDetail) {
      const id = this.targetCatalogId ? this.targetCatalogId(this.entryDetail) : this.entryDetail.id
      const updated = this.catalog.find(e => e.id === id)
      if (updated) this.entryDetail = updated
    }
  },

  async openEnrichPolicyModal(sourceKey = 'user') {
    this.enrichPolicySource = sourceKey || 'user'
    this.enrichError = ''
    this.enrichNotice = ''
    this.showEnrichPolicyModal = true
    await this.loadEnrichmentPolicy(this.enrichPolicySource)
  },

  async fetchLocalClassificationRules(entry) {
    if (!this.canEnrichEntry(entry)) return null
    const targetID = this.targetCatalogId ? this.targetCatalogId(entry) : entry.id
    const gen = this._enrichGen
    this.enrichLoading = true
    this.enrichError = ''
    this.enrichNotice = ''
    try {
      const r = await fetch('/v1/plugins/enrichment/rules?catalog_id=' + encodeURIComponent(targetID), {
        headers: authHeaders(),
      })
      if (!r.ok) throw new Error(await readHTTPErrorMessage(r))
      const data = await r.json()
      if (gen !== this._enrichGen) return null
      this.enrichRuleSuggestion = data
      return this.enrichRuleSuggestion
    } catch (e) {
      if (gen === this._enrichGen) this.enrichError = this.enrichErrorMessage(e.message || 'Error')
      return null
    } finally {
      if (gen === this._enrichGen) this.enrichLoading = false
    }
  },

  async saveManualClassification(entry, payload) {
    const targetID = this.targetCatalogId ? this.targetCatalogId(entry) : entry?.id
    if (!targetID) return false
    this.enrichError = ''
    const r = await fetch('/v1/plugins/classification', {
      method: 'PUT',
      headers: { ...authHeaders(), 'Content-Type': 'application/json' },
      body: JSON.stringify({ catalog_id: targetID, ...payload }),
    })
    if (!r.ok) {
      this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
      return false
    }
    await this.load()
    return true
  },

  async undoManualClassification(entry) {
    const targetID = this.targetCatalogId ? this.targetCatalogId(entry) : entry?.id
    if (!targetID) return false
    this.enrichError = ''
    const r = await fetch('/v1/plugins/classification/undo', {
      method: 'POST',
      headers: { ...authHeaders(), 'Content-Type': 'application/json' },
      body: JSON.stringify({ catalog_id: targetID }),
    })
    if (!r.ok) {
      this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
      return false
    }
    this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_undone_done')
    await this.load()
    this._syncEntryDetailFromCatalog()
    const cur = this.currentDocEntry()
    if (cur) await this.loadDocumentation(cur, this.docLocale)
    return true
  },

  async loadEnrichmentPolicy(sourceKey = 'user') {
    const r = await fetch('/v1/plugins/enrichment/policy?source_key=' + encodeURIComponent(sourceKey), {
      headers: authHeaders(),
    })
    if (!r.ok) {
      this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
      return null
    }
    this.enrichPolicy = await r.json()
    return this.enrichPolicy
  },

  async updateEnrichmentPolicy(update) {
    this.enrichPolicySaving = true
    this.enrichError = ''
    try {
      const r = await fetch('/v1/plugins/enrichment/policy', {
        method: 'PUT',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify(update),
      })
      if (!r.ok) {
        this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
        return null
      }
      this.enrichPolicy = await r.json()
      this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_policy_saved')
      return this.enrichPolicy
    } finally {
      this.enrichPolicySaving = false
    }
  },

  async requestCustomEnrichmentDraft(entry, { consentOutbound = false, forceRefresh = false } = {}) {
    if (!this.canEnrichEntry(entry)) return null
    const targetID = this.targetCatalogId ? this.targetCatalogId(entry) : entry.id
    const gen = this._enrichGen
    this.enrichLoading = true
    this.enrichError = ''
    this.enrichNotice = ''
    try {
      const r = await fetch('/v1/plugins/enrichment/drafts', {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({ catalog_id: targetID, consent_outbound: !!consentOutbound, force_refresh: !!forceRefresh }),
      })
      if (!r.ok) {
        throw new Error(await readHTTPErrorMessage(r))
      }
      const draft = await r.json()
      if (gen !== this._enrichGen) return null
      this.enrichDraft = draft
      this.enrichConsentOnce = false
      if (draft.status === 'queued' || draft.status === 'running') {
        this._pollEnrichmentDraft(targetID, draft.draft_id, gen)
      }
      return this.enrichDraft
    } catch (e) {
      if (gen === this._enrichGen) this.enrichError = this.enrichErrorMessage(e.message || 'Error')
      return null
    } finally {
      if (gen === this._enrichGen) this.enrichLoading = false
    }
  },

  async adoptEnrichmentDraft(draftID, override = {}) {
    this.enrichError = ''
    const r = await fetch('/v1/plugins/enrichment/drafts/' + encodeURIComponent(draftID) + '/adopt', {
      method: 'POST',
      headers: { ...authHeaders(), 'Content-Type': 'application/json' },
      body: JSON.stringify(override),
    })
    if (!r.ok) {
      this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
      return null
    }
    this.enrichDraft = await r.json()
    await this.load()
    return this.enrichDraft
  },

  async rejectEnrichmentDraft(draftID) {
    this.enrichError = ''
    const r = await fetch('/v1/plugins/enrichment/drafts/' + encodeURIComponent(draftID) + '/reject', {
      method: 'POST',
      headers: authHeaders(),
    })
    if (!r.ok) {
      this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
      return null
    }
    this.stopEnrichmentPolling()
    this.enrichDraft = await r.json()
    this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_rejected_done')
    return this.enrichDraft
  },

  async cancelEnrichmentDraft(draftID) {
    this.enrichError = ''
    const r = await fetch('/v1/plugins/enrichment/drafts/' + encodeURIComponent(draftID) + '/cancel', {
      method: 'POST',
      headers: authHeaders(),
    })
    if (!r.ok) {
      this.enrichError = this.enrichErrorMessage(await readHTTPErrorMessage(r))
      return null
    }
    this.stopEnrichmentPolling()
    this.enrichDraft = await r.json()
    this.enrichNotice = Alpine.store('i18n').t('plugins_enrich_cancelled_done')
    return this.enrichDraft
  },

  typeLabel(type) {
    const key = {
      workbench: 'plugins_tab_workbench', expert: 'plugins_tab_expert',
      mcp: 'plugins_tab_mcp',
      skill: 'plugins_tab_skill',
      plugin: 'plugins_tab_plugin',
      marketplace: 'plugins_tab_marketplace',
    }[type]
    return key ? Alpine.store('i18n').t(key) : (type || Alpine.store('i18n').t('plugins_tab_plugin'))
  },
  typeColor(type) {
    return {
      mcp: '#3b82f6',
      skill: '#8b5cf6',
      plugin: '#f59e0b',
      marketplace: '#ec4899',
    }[type] || '#3b82f6'
  },
  typeIcon(type) {
    return {
      mcp: '🔌',
      skill: '⚡',
      plugin: '📦',
      marketplace: '🛒',
    }[type] || '📦'
  },

  trustLabel(tier) {
    const key = ({ 0: 'plugins_trust_untrusted', 1: 'plugins_trust_local', 2: 'plugins_trust_community', 3: 'plugins_trust_verified', 4: 'plugins_trust_builtin' })[tier]
    return key ? Alpine.store('i18n').t(key) : Alpine.store('i18n').t('plugins_trust_unknown')
  },
  trustColor(tier) {
    return [
      'var(--color-error)',
      'var(--color-text-dim)',
      '#f59e0b',
      'var(--color-ok)',
      'var(--color-accent)',
    ][tier] ?? 'var(--color-text-dim)'
  },

  publisherIcon(publisher) {
    return ({
      openai: '🔷',
      anthropic: '🟣',
      google: '🔴',
      modelcontextprotocol: '🔌',
      github: '🐙',
      microsoft: '🪟',
      figma: '🎨',
    })[publisher] || '🌐'
  },
})

if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
  window.addEventListener('pagehide', () => {
    try { Alpine.store('plugins')?.stopEnrichmentPolling?.() } catch { /* 忽略卸载阶段异常 */ }
  })
}
