import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import {
  BUILTIN_MCP_REGISTRY_ID,
  BUILTIN_MCP_REGISTRY_URL,
  LOCAL_TAXONOMY,
  PURPOSE_DEFS,
  REGISTRY_SEARCH_MIN_RUNES,
  computePurposeCounts,
  entryPurposes,
  evaluateUninstallPoll,
  isBuiltinMCPRegistry,
  resolveLocalFacetLabel,
  resolvePackageUninstallTarget,
  runeLength,
} from './catalog_purposes.mjs'
import { packages } from './workbench.mjs'

const pluginsJsCode = fs
  .readFileSync(new URL('./store/plugins.js', import.meta.url), 'utf8')
  .replace(/^import .*\n/gm, '')
  .replace(/^import \{[\s\S]*?\} from .*\n/gm, '')

function createPluginsStore(options = {}) {
  const {
    fetchImpl = async () => ({ ok: true, status: 200, json: async () => ({}) }),
    lang = 'zh',
  } = options

  const toasts = []
  let expertsReloads = 0
  let workbenchResets = 0
  const stores = {
    i18n: { lang, t: (k) => k },
    toast: { show(kind, msg) { toasts.push({ kind, msg }) } },
    nav: { page: 'plugins' },
    experts: {
      load: async () => { expertsReloads++ },
      displayName: (r) => r?.displayName?.zh || r?.id || '',
    },
    skills: { load: async () => {} },
    workbench: {
      active: options.activeWorkbench || null,
      reset() { workbenchResets++; this.active = null },
    },
  }

  const ctx = vm.createContext({
    Alpine: {
      store(name, obj) {
        if (obj) {
          stores[name] = obj
          return obj
        }
        return stores[name] || {}
      },
      nextTick: async () => {},
    },
    packages,
    BUILTIN_MCP_REGISTRY_ID,
    LOCAL_TAXONOMY,
    PURPOSE_DEFS,
    REGISTRY_SEARCH_MIN_RUNES,
    computePurposeCounts,
    entryPurposes,
    evaluateUninstallPoll,
    isBuiltinMCPRegistry,
    resolveLocalFacetLabel,
    resolvePackageUninstallTarget,
    runeLength,
    authHeaders: () => ({ 'Content-Type': 'application/json' }),
    readHTTPError: async () => ({ message: 'err', payload: {} }),
    readHTTPErrorMessage: async (r) => (r && r.statusText) || `HTTP ${r?.status || 500}`,
    mcpAppsHost: { teardown: async () => {} },
    AbortController,
    URLSearchParams,
    console,
    fetch: (...args) => fetchImpl(...args),
    setTimeout: (cb) => { queueMicrotask(cb); return 1 },
    clearTimeout: () => {},
    setInterval: () => 1,
    clearInterval: () => {},
  })

  vm.runInContext(pluginsJsCode, ctx)
  return {
    store: stores.plugins,
    toasts,
    getExpertsReloads: () => expertsReloads,
    getWorkbenchResets: () => workbenchResets,
  }
}

test('P0: marketplace tab skips full catalog request and identifies builtin MCP Registry strictly', async () => {
  const urls = []
  const { store } = createPluginsStore({
    fetchImpl: async (url) => {
      urls.push(String(url))
      return {
        ok: true,
        status: 200,
        json: async () => ({
          marketplaces: [
            { id: BUILTIN_MCP_REGISTRY_ID, type: 'mcp', repo_url: BUILTIN_MCP_REGISTRY_URL, is_builtin: 1 },
            { id: 'mcp-registry', type: 'mcp', repo_url: BUILTIN_MCP_REGISTRY_URL, is_builtin: 1 },
          ],
        }),
      }
    },
  })

  store.section = 'marketplace'
  store.filter = 'marketplace'
  await store.load()

  assert.deepEqual(urls, ['/v1/plugins/marketplaces'])
  assert.equal(isBuiltinMCPRegistry(store.marketplaces[0]), true)
  assert.equal(isBuiltinMCPRegistry(store.marketplaces[1]), false)
})

test('P0: external MCP Registry search is blank until submitted, aborts stale responses, paginates cleanly', async () => {
  const calls = []
  let resolveFirst = null
  const { store, toasts } = createPluginsStore({
    fetchImpl: async (url, init) => {
      const u = String(url)
      calls.push({ url: u, init })
      if (u.includes('q=slow')) {
        return new Promise((resolve, reject) => {
          init?.signal?.addEventListener('abort', () => {
            const e = new Error('aborted')
            e.name = 'AbortError'
            reject(e)
          })
          resolveFirst = () => resolve({
            ok: true,
            status: 200,
            json: async () => ({
              catalog: [{ id: BUILTIN_MCP_REGISTRY_ID + '/stale/one', name: 'stale/one' }],
            }),
          })
        })
      }
      if (u.includes('q=git') && !u.includes('cursor=')) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            catalog: [{
              id: BUILTIN_MCP_REGISTRY_ID + '/io.github.org/git-mcp',
              marketplace_id: BUILTIN_MCP_REGISTRY_ID,
              name: 'io.github.org/git-mcp',
              version: '1.0.0',
              source_pin: 'sha256:abc',
              type: 'mcp',
            }],
            next_cursor: 'cur-2',
            search_only: true,
          }),
        }
      }
      if (u.includes('cursor=cur-2')) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            catalog: [{
              id: BUILTIN_MCP_REGISTRY_ID + '/io.github.org/git-mcp',
              marketplace_id: BUILTIN_MCP_REGISTRY_ID,
              name: 'io.github.org/git-mcp',
            }, {
              id: BUILTIN_MCP_REGISTRY_ID + '/io.github.org/git-extra',
              marketplace_id: BUILTIN_MCP_REGISTRY_ID,
              name: 'io.github.org/git-extra',
            }],
            next_cursor: '',
          }),
        }
      }
      if (u === '/v1/plugins/install') {
        const body = JSON.parse(init.body)
        assert.equal(body.expected_version, '1.0.0')
        assert.equal(body.expected_pin, 'sha256:abc')
        assert.equal(init.headers['X-Polaris-Source-Pin'], 'sha256:abc')
        return { ok: false, status: 409, statusText: 'Conflict', json: async () => ({ error: 'drifted' }) }
      }
      return { ok: true, status: 200, json: async () => ({}) }
    },
  })

  store.section = 'mcp'
  store.filter = 'mcp'
  store.setConnectorScope('registry')
  assert.equal(calls.length, 0)

  // 短词（2 个字符）零网络请求并给出前端提示
  store.search = '数据'
  await store.searchRegistry(false)
  assert.equal(calls.length, 0)
  assert.equal(store.registryHint, 'connectors_registry_short_hint')

  // 慢请求在发起新搜索时取消并丢弃迟到响应
  store.search = 'slow'
  const slowPromise = store.searchRegistry(false)
  store.search = 'git'
  await store.searchRegistry(false)
  resolveFirst?.()
  await slowPromise

  assert.equal(store.registryResults.length, 1)
  assert.equal(store.registryResults[0].name, 'io.github.org/git-mcp')
  assert.equal(store.registryNextCursor, 'cur-2')

  // 加载更多去重
  await store.searchRegistry(true)
  assert.equal(store.registryResults.length, 2)
  assert.equal(store.registryNextCursor, '')

  // 安装带版本与指纹，409 提示内容已漂移
  await store.doInstall(store.registryResults[0], {})
  assert.ok(toasts.some(t => t.kind === 'warning' && t.msg === 'connectors_registry_drift_hint'))
})

test('P1: purpose mapping strictly follows CONTRACT §2 (topic+specific life only, excludes dept/industry and work-career)', () => {
  // CONTRACT §2.4 固定验收样本
  // 1. topic=files-documents + industry=software-saas 只得办公协作（不把 industry 算进用途）
  const docAndSaas = { id: 's1', topics: ['files-documents'], industries: ['software-saas'], departments: ['engineering'] }
  assert.deepEqual(entryPurposes(docAndSaas), ['office_collab'])

  // 2. topic=code,apis 仅计一次开发运维
  const codeAndApis = { id: 's2', topics: ['code', 'apis'] }
  assert.deepEqual(entryPurposes(codeAndApis), ['dev_ops'])

  // 3. topic=code,automation-workflows 得两个用途且顺序固定
  const codeAndAuto = { id: 's3', topics: ['automation-workflows', 'code'] }
  assert.deepEqual(entryPurposes(codeAndAuto), ['dev_ops', 'automation_ai'])

  // 4. 严禁把宽泛的 life:work-career 归入生活
  const workCareerOnly = { id: 'b', life: ['work-career'] }
  assert.deepEqual(entryPurposes(workCareerOnly), [])

  // 5. 无标注 tags=[git]（忽略大小写及首尾空白）得开发运维
  const gitTagOnly = { id: 'g', tags: ['  Git  '] }
  assert.deepEqual(entryPurposes(gitTagOnly), ['dev_ops'])

  // 6. 未知 ID 不崩溃且不影响已知项
  const unknownOnly = { id: 'u', topics: ['future-unknown-topic'], industries: ['future-ind'], tags: ['my-org-secret-tag'] }
  assert.deepEqual(entryPurposes(unknownOnly), [])

  // 7. 自建条目：显式声明可映射 topic/同义词 tag 归类，department/industry 名称不冒充用途
  const customMapped = { id: 'c', tags: ['pipelines-jobs', 'unknown-custom-tag'] }
  assert.deepEqual(entryPurposes(customMapped), ['automation_ai'])

  const devAndData = { id: 'a', topics: ['code', 'databases'], departments: ['data'] }
  assert.deepEqual(entryPurposes(devAndData), ['dev_ops', 'data_analysis'])

  const stats = computePurposeCounts([devAndData, devAndData, workCareerOnly, customMapped, unknownOnly])
  assert.equal(stats.totalCount, 4)
  assert.equal(stats.counts.dev_ops, 1)
  assert.equal(stats.counts.data_analysis, 1)
  assert.equal(stats.counts.automation_ai, 1)
  assert.equal(stats.counts.life, 0)
  assert.equal(stats.uncategorizedCount, 2)
})

test('A1/A2: local taxonomy is authoritative offline, remote cannot overwrite labels, and summary_en works symmetrically', async () => {
  const { store } = createPluginsStore({
    lang: 'en',
    fetchImpl: async (url) => {
      if (String(url).startsWith('/v1/plugins/catalog')) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            catalog: [
              {
                id: 'mp/demo',
                type: 'plugin',
                name: 'demo',
                description: 'raw manifest desc',
                summary_zh: '中文短介绍',
                summary_en: 'Clean English README summary',
                topics: ['code', 'unknown-future-topic'],
                industries: ['software-saas'],
              },
              {
                id: 'mp/stale',
                type: 'plugin',
                name: 'stale',
                description: 'fresh raw fallback',
                summary_zh: '过期中文',
                summary_en: 'Stale English summary',
                i18n_stale: true,
              },
            ],
            // 企图篡改本地词表
            taxonomy: {
              version: 99,
              values: { topic: { code: { en: 'HACKED', zh: '被篡改' } } },
            },
          }),
        }
      }
      return { ok: true, status: 200, json: async () => ({}) }
    },
  })

  // 离线初始态即拥有本地词表
  assert.equal(store.facetLabel('topic', 'code'), 'Code')

  store.section = 'plugin'
  store.filter = 'plugin'
  await store.load()

  // 远端 taxonomy 不得改写本地标签
  assert.equal(store.facetLabel('topic', 'code'), 'Code')
  assert.equal(store.facetLabel('topic', 'unknown-future-topic'), 'unknown-future-topic')

  // 英文界面优先用新鲜的 summary_en，过期时回退原文描述
  assert.equal(store.displaySummary(store.catalog[0]), 'Clean English README summary')
  assert.equal(store.displaySummary(store.catalog[1]), 'fresh raw fallback')

  // 搜索可命中 summary_en
  store.search = 'README summary'
  assert.equal(store.filtered.length, 1)
  assert.equal(store.filtered[0].id, 'mp/demo')
})

test('P1: purpose filter bar overflow keeps active purpose visible and clears invisible filters on section switch', () => {
  const { store } = createPluginsStore()
  store.section = 'plugin'
  store.filter = 'plugin'
  store.catalog = [
    { id: 'p1', type: 'plugin', name: 'Dev', topics: ['code'] },
    { id: 'p2', type: 'plugin', name: 'Office', topics: ['notes-memory'] },
    { id: 'p3', type: 'plugin', name: 'Auto', topics: ['multi-agent'] },
    { id: 'p4', type: 'plugin', name: 'Life', topics: ['trips'] },
    { id: 'p5', type: 'plugin', name: 'Custom', tags: ['internal-only-tag'] },
  ]
  store.taxonomy = { values: { topic: { code: { en: 'Code', zh: '代码' } }, department: {}, industry: {}, life: {} } }

  store.setPurpose('life')
  store.updatePurposeOverflow(380) // 仅保留 2 项可见，选中项 life 必须保底可见
  assert.ok(store.visiblePurposeItems.some(i => i.id === 'life'))
  assert.equal(store.filtered.length, 1)
  assert.equal(store.filtered[0].id, 'p4')

  // 未分类筛选
  store.toggleUncategorized()
  assert.equal(store.purpose, '')
  assert.equal(store.filtered.length, 1)
  assert.equal(store.filtered[0].id, 'p5')

  // 切换标签页清除不可见筛选条件
  store.setSection('workbench')
  assert.equal(store.purpose, '')
  assert.equal(store.uncategorizedOnly, false)
  assert.equal(store.moreFiltersOpen, false)
})

test('P1: package uninstall resolves real catalog_id, rejects conflict guessing, tracks 202 polling accurately', async () => {
  const installedRows = [
    { id: 'pl_multi', name: 'suite', catalog_id: 'polarisagi/polaris-official/suite', enabled: true, experts: [{ id: 'role-a' }, { id: 'role-b' }] },
    { id: 'pl_conflict_1', name: 'dup', catalog_id: 'polarisagi/polaris-official/legacy-dup', enabled: true },
    { id: 'pl_conflict_2', name: 'dup', catalog_id: 'anthropic/knowledge-work-plugins/dup', enabled: true },
  ]

  // 多角色包解析真实 catalog_id（不是 role.id 也不是 pl_multi）
  const multiCard = {
    id: 'polarisagi/polaris-official/suite',
    row: installedRows[0],
    roles: [{ id: 'role-a' }, { id: 'role-b' }],
  }
  const target = resolvePackageUninstallTarget(multiCard, installedRows)
  assert.equal(target.ambiguous, false)
  assert.equal(target.isMultiRole, true)
  assert.equal(target.catalogID, 'polarisagi/polaris-official/suite')

  // 来源冲突禁止猜测
  const conflictCard = {
    id: 'anthropic/knowledge-work-plugins/dup',
    legacy_catalog_ids: ['polarisagi/polaris-official/legacy-dup'],
    source_conflict: true,
    row: installedRows[1],
  }
  const conflictTarget = resolvePackageUninstallTarget(conflictCard, installedRows)
  assert.equal(conflictTarget.ambiguous, true)
  assert.equal(conflictTarget.catalogID, '')
  assert.equal(conflictTarget.candidates.length, 2)

  // evaluateUninstallPoll: runtime 行先消失但 extension_instances 仍在 uninstalling -> 不能判成功
  assert.equal(
    evaluateUninstallPoll(
      [{ id: target.catalogID, installed: true, install_status: 'uninstalling' }],
      [],
      { catalogID: target.catalogID, pluginRowID: 'pl_multi' }
    ).state,
    'uninstalling'
  )

  // 失败态保留错误文本
  const failVerdict = evaluateUninstallPoll(
    [{ id: target.catalogID, installed: true, install_status: 'error', install_error: 'disk busy' }],
    [installedRows[0]],
    { catalogID: target.catalogID, pluginRowID: 'pl_multi' }
  )
  assert.equal(failVerdict.state, 'failed')
  assert.equal(failVerdict.error, 'disk busy')

  // 完整 202 异步卸载成功流 + 刷新专家与工作台
  let pollStep = 0
  let deleteCalls = 0
  const { store, toasts, getExpertsReloads, getWorkbenchResets } = createPluginsStore({
    activeWorkbench: { row: installedRows[0] },
    fetchImpl: async (url, init) => {
      const u = String(url)
      if (init?.method === 'DELETE') {
        deleteCalls++
        assert.equal(u, '/v1/plugins/' + encodeURIComponent('polarisagi/polaris-official/suite'))
        return { ok: true, status: 202, json: async () => ({ status: 'uninstalling' }) }
      }
      if (u === '/v1/plugins/catalog') {
        pollStep++
        if (pollStep === 1) {
          return { ok: true, status: 200, json: async () => ({ catalog: [{ id: target.catalogID, installed: true, install_status: 'uninstalling' }] }) }
        }
        return { ok: true, status: 200, json: async () => ({ catalog: [{ id: target.catalogID, installed: false }] }) }
      }
      if (u === '/v1/plugins') {
        return { ok: true, status: 200, json: async () => ({ plugins: pollStep < 2 ? [installedRows[0]] : [] }) }
      }
      return { ok: true, status: 200, json: async () => ({}) }
    },
  })
  store.section = 'expert'
  store.indexInstalled(installedRows)

  // 并发双击仅发起一次 DELETE
  await Promise.all([store.uninstall(multiCard), store.uninstall(multiCard)])
  assert.equal(deleteCalls, 1)
  assert.equal(toasts[0].kind, 'info')
  assert.match(toasts[0].msg, /plugins_uninstall_in_progress/)
  assert.equal(toasts[toasts.length - 1].kind, 'ok')
  assert.match(toasts[toasts.length - 1].msg, /plugins_uninstall_done/)
  assert.ok(getExpertsReloads() >= 1)
  assert.equal(getWorkbenchResets(), 1)
})

test('P1: 202 uninstall failure preserves error and timeout does not report false success', async () => {
  const card = { id: 'polarisagi/polaris-official/fail-pkg', name: 'fail-pkg', row: { id: 'pl_fail', catalog_id: 'polarisagi/polaris-official/fail-pkg' } }

  // 失败分支
  const failEnv = createPluginsStore({
    fetchImpl: async (url, init) => {
      if (init?.method === 'DELETE') return { ok: true, status: 202, json: async () => ({ status: 'uninstalling' }) }
      if (url === '/v1/plugins/catalog') {
        return { ok: true, status: 200, json: async () => ({ catalog: [{ id: card.id, installed: true, install_status: 'error', install_error: 'permission denied' }] }) }
      }
      return { ok: true, status: 200, json: async () => ({ plugins: [card.row] }) }
    },
  })
  failEnv.store.indexInstalled([card.row])
  await failEnv.store.uninstall(card)
  assert.equal(failEnv.store.uninstallErrors[card.id], 'permission denied')
  assert.ok(!failEnv.toasts.some(t => t.kind === 'ok'))
  assert.ok(failEnv.toasts.some(t => t.kind === 'error'))

  // 超时分支（一直保持 uninstalling）
  const timeoutEnv = createPluginsStore({
    fetchImpl: async (url, init) => {
      if (init?.method === 'DELETE') return { ok: true, status: 202, json: async () => ({ status: 'uninstalling' }) }
      if (url === '/v1/plugins/catalog') {
        return { ok: true, status: 200, json: async () => ({ catalog: [{ id: card.id, installed: true, install_status: 'uninstalling' }] }) }
      }
      return { ok: true, status: 200, json: async () => ({ plugins: [card.row] }) }
    },
  })
  timeoutEnv.store.indexInstalled([card.row])
  await timeoutEnv.store.uninstall(card)
  assert.ok(!timeoutEnv.toasts.some(t => t.kind === 'ok'))
  assert.ok(timeoutEnv.toasts.some(t => t.kind === 'warning' && t.msg === 'plugins_uninstall_timeout'))
})

test('A3: custom enrichment never auto-fires on load/search/filter, blocks builtin, and supports explicit preview/adopt', async () => {
  const requests = []
  const { store } = createPluginsStore({
    fetchImpl: async (url, init) => {
      requests.push({ url: String(url), method: init?.method || 'GET', body: init?.body || '' })
      if (String(url).includes('/adopt')) {
        return { ok: true, status: 200, json: async () => ({ draft_id: 'draft_1', status: 'adopted' }) }
      }
      if (String(url).startsWith('/v1/plugins/enrichment/drafts') && init?.method === 'POST') {
        return { ok: true, status: 202, json: async () => ({ draft_id: 'draft_1', status: 'ready', suggested_topics: ['databases'] }) }
      }
      return { ok: true, status: 200, json: async () => ({ catalog: [], marketplaces: [], mcp_servers: [], plugins: [] }) }
    },
  })

  store.section = 'plugin'
  store.filter = 'plugin'
  await store.load()
  store.search = 'postgres'
  store.onSearchInput()
  store.setPurpose('data_analysis')

  // 加载、搜索、筛选均零模型/补全请求
  assert.equal(requests.some(r => r.url.includes('/enrichment/') || r.url.includes('/translations')), false)

  // 内置条目不允许触发补全
  const builtinEntry = { id: 'polarisagi/polaris-official/browser-use', is_builtin: true }
  assert.equal(store.canEnrichEntry(builtinEntry), false)
  assert.equal(await store.requestCustomEnrichmentDraft(builtinEntry, { consentOutbound: true }), null)

  // 自定义条目显式触发预览与采用
  const customEntry = { id: 'user/my-sql-tool', is_builtin: false }
  assert.equal(store.canEnrichEntry(customEntry), true)
  const draft = await store.requestCustomEnrichmentDraft(customEntry, { consentOutbound: true })
  assert.equal(draft.draft_id, 'draft_1')
  const adopted = await store.adoptEnrichmentDraft('draft_1')
  assert.equal(adopted.status, 'adopted')

  // 核实工作台与专家视图保持独立卡片渲染，保留角色原生短介绍
  const wbCards = packages(
    [{ id: 'polarisagi/polaris-official/desk', name: 'desk', description: 'raw', summary_en: 'overlay en', workbench: { name: '工作台', description: '原生工作台介绍', version: 1, tasks: [] } }],
    [],
    'workbench'
  )
  assert.equal(wbCards.length, 1)
  assert.equal(wbCards[0].workbench.description, '原生工作台介绍')
})

test('FIX-3: enrichment polling distinguishes stop-poll from cancel, discards stale responses on switch, and restores on reopen', async () => {
  const calls = []
  let pollResolve = null
  const { store } = createPluginsStore({
    fetchImpl: async (url, init) => {
      const u = String(url)
      calls.push({ url: u, method: init?.method || 'GET' })
      if (u.includes('/enrichment/policy')) {
        return { ok: true, status: 200, json: async () => ({ global_enabled: true, source_key: 'user', model_id: 'fake-m', will_send_fields: ['name'], never_sent_fields: ['env_vars'] }) }
      }
      if (u.includes('/enrichment/drafts?catalog_id=user%2Fskill-a')) {
        return { ok: true, status: 200, json: async () => ({ drafts: [{ draft_id: 'd_a', catalog_id: 'user/skill-a', status: 'queued' }] }) }
      }
      if (u.includes('/enrichment/drafts?catalog_id=user%2Fskill-b')) {
        return { ok: true, status: 200, json: async () => ({ drafts: [] }) }
      }
      if (u.includes('/enrichment/drafts?draft_id=d_a')) {
        return new Promise((resolve) => { pollResolve = resolve })
      }
      if (u.includes('/enrichment/drafts/d_a/cancel')) {
        return { ok: true, status: 200, json: async () => ({ draft_id: 'd_a', status: 'cancelled' }) }
      }
      if (u.includes('/documentation')) {
        return { ok: true, status: 200, json: async () => ({ status: 'ready', markdown: '# doc' }) }
      }
      return { ok: true, status: 200, json: async () => ({}) }
    },
  })

  const skillA = { id: 'user/skill-a', type: 'skill', name: 'skill-a', is_builtin: false }
  const skillB = { id: 'user/skill-b', type: 'skill', name: 'skill-b', is_builtin: false }

  // 1. 打开 skill-a 自动恢复 queued 草稿并开始轮询
  store.onDetail(skillA)
  await new Promise(r => setTimeout(r, 20))
  assert.equal(store.enrichDraft?.draft_id, 'd_a')
  assert.equal(store.enrichPollingDraftId, 'd_a')

  // 2. 停止轮询不发起 cancel 请求
  store.stopEnrichmentPolling()
  assert.equal(store.enrichPollingDraftId, null)
  assert.equal(calls.some(c => c.url.includes('/cancel')), false)

  // 3. 重新打开后再次恢复轮询；等待 in-flight 请求后切换至 skill-b，迟到响应必须被丢弃
  store.onDetail(skillA)
  await new Promise(r => setTimeout(r, 850))
  assert.ok(pollResolve, 'expected in-flight poll for d_a')
  store.onDetail(skillB)
  assert.equal(store.enrichPollingDraftId, null)
  pollResolve({ ok: true, status: 200, json: async () => ({ draft_id: 'd_a', catalog_id: 'user/skill-a', status: 'ready', suggested_name_zh: 'STALE' }) })
  await new Promise(r => setTimeout(r, 30))
  assert.equal(store.enrichDraft, null)

  // 4. 显式取消才调用 /cancel
  await store.cancelEnrichmentDraft('d_a')
  assert.equal(calls.some(c => c.url.includes('/enrichment/drafts/d_a/cancel') && c.method === 'POST'), true)
  store.closeEntryDetail()
})

test('FIX-6: explicit purposes_cleared suppresses tag fallback while keeping tags searchable and uncategorized count accurate', () => {
  const unset = { id: 'custom/git-tool', type: 'plugin', name: 'git-tool', tags: ['git'] }
  const cleared = { id: 'custom/git-tool', type: 'plugin', name: 'git-tool', topics: [], life: [], tags: ['git'], purposes_cleared: true }

  // 1. 初始未设置：由 tags=['git'] 匹配 dev_ops
  assert.deepEqual(entryPurposes(unset), ['dev_ops'])
  assert.equal(computePurposeCounts([unset]).uncategorizedCount, 0)

  // 2. 主动清空：用途为空、未分类计数 = 1，不回填 dev_ops
  assert.deepEqual(entryPurposes(cleared), [])
  const clearedCounts = computePurposeCounts([cleared])
  assert.equal(clearedCounts.uncategorizedCount, 1)
  assert.equal(clearedCounts.counts.dev_ops || 0, 0)

  // 3. 前端筛选与搜索：搜索 git 仍命中，未分类筛选命中，撤销恢复 dev_ops
  const { store } = createPluginsStore()
  store.section = 'plugin'
  store.filter = 'plugin'
  store.catalog = [cleared]
  assert.equal(store.uncategorizedCount, 1)

  store.search = 'git'
  assert.equal(store.filtered.length, 1)
  assert.equal(store.filtered[0].id, 'custom/git-tool')

  store.search = ''
  store.toggleUncategorized()
  assert.equal(store.filtered.length, 1)
  assert.equal(store.filtered[0].id, 'custom/git-tool')

  // 撤销清空后恢复 dev_ops，未分类归零
  store.toggleUncategorized()
  store.catalog = [unset]
  assert.equal(store.uncategorizedCount, 0)
  assert.deepEqual(entryPurposes(store.catalog[0]), ['dev_ops'])
})

test('HTML balance sanity check for plugins.html', () => {
  const html = fs.readFileSync(new URL('../pages/plugins.html', import.meta.url), 'utf8')
  const count = (tag) => ({
    open: (html.match(new RegExp(`<${tag}\\b`, 'g')) || []).length,
    close: (html.match(new RegExp(`</${tag}>`, 'g')) || []).length,
  })
  for (const tag of ['div', 'section', 'dialog', 'details', 'template']) {
    const c = count(tag)
    assert.equal(c.open, c.close, `<${tag}> open=${c.open} close=${c.close}`)
  }
})
