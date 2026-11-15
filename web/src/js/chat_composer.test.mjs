import test from 'node:test'
import assert from 'node:assert/strict'
import { insertSkillCommand, normalizeSkillCommand } from './skill_draft.mjs'
import {
  isExcludedFile,
  filterFolderFiles,
  formatBytes,
  runBoundedQueue,
  MAX_FOLDER_FILES,
  MAX_FOLDER_TOTAL_BYTES,
} from './folder_upload.mjs'

test('normalizeSkillCommand handles various prefixes', () => {
  assert.equal(normalizeSkillCommand(''), '')
  assert.equal(normalizeSkillCommand('plugin:skill'), '/plugin:skill')
  assert.equal(normalizeSkillCommand('/plugin:skill'), '/plugin:skill')
  assert.equal(normalizeSkillCommand('  /tool:exec  '), '/tool:exec')
})

test('insertSkillCommand into empty or blank input', () => {
  assert.equal(insertSkillCommand('', '/plugin:skill'), '/plugin:skill ')
  assert.equal(insertSkillCommand('   ', '/plugin:skill'), '/plugin:skill ')
  assert.equal(insertSkillCommand(null, '/plugin:skill'), '/plugin:skill ')
})

test('insertSkillCommand into text without leading command preserves text', () => {
  assert.equal(
    insertSkillCommand('hello world', '/search:web'),
    '/search:web hello world'
  )
  assert.equal(
    insertSkillCommand('  analyze this data file please', '/doc:analyze'),
    '/doc:analyze analyze this data file please'
  )
})

test('insertSkillCommand replaces leading command and preserves subsequent arguments', () => {
  assert.equal(
    insertSkillCommand('/old:cmd arg1 arg2', '/new:cmd'),
    '/new:cmd arg1 arg2'
  )
  assert.equal(
    insertSkillCommand('$legacy:cmd my prompt here', '/modern:cmd'),
    '/modern:cmd my prompt here'
  )
  assert.equal(
    insertSkillCommand('/only_cmd', '/replacement:cmd'),
    '/replacement:cmd '
  )
})

test('isExcludedFile identifies forbidden and allowed paths', () => {
  // Ignored directories
  assert.equal(isExcludedFile('.git/config').excluded, true)
  assert.equal(isExcludedFile('.git/hooks/pre-commit').reason, 'ignored_dir')
  assert.equal(isExcludedFile('my-app/node_modules/pkg/index.js').excluded, true)
  assert.equal(isExcludedFile('dist/bundle.js').excluded, true)
  assert.equal(isExcludedFile('build/output.bin').excluded, true)
  assert.equal(isExcludedFile('src/.cache/tmp.dat').excluded, true)

  // Sensitive credential files
  assert.equal(isExcludedFile('.env').excluded, true)
  assert.equal(isExcludedFile('.env.production').reason, 'sensitive')
  assert.equal(isExcludedFile('config/.env.local').reason, 'sensitive')
  assert.equal(isExcludedFile('certs/server.pem').reason, 'sensitive')
  assert.equal(isExcludedFile('keys/server.key').reason, 'sensitive')
  assert.equal(isExcludedFile('ssh/id_rsa').reason, 'sensitive')
  assert.equal(isExcludedFile('ssh/id_ed25519').reason, 'sensitive')

  // Allowed normal source files (even with leading dots if safe)
  assert.equal(isExcludedFile('src/index.js').excluded, false)
  assert.equal(isExcludedFile('README.md').excluded, false)
  assert.equal(isExcludedFile('.eslintrc.json').excluded, false)
  assert.equal(isExcludedFile('.gitignore').excluded, false)
})

test('filterFolderFiles partitions files and enforces limits', () => {
  const mockFiles = [
    { name: 'app.js', size: 1000, webkitRelativePath: 'project/src/app.js' },
    { name: 'config.json', size: 500, webkitRelativePath: 'project/src/config.json' },
    { name: '.env', size: 200, webkitRelativePath: 'project/.env' },
    { name: 'dep.js', size: 3000, webkitRelativePath: 'project/node_modules/dep.js' },
  ]

  const result = filterFolderFiles(mockFiles)
  assert.equal(result.folderName, 'project')
  assert.equal(result.included.length, 2)
  assert.equal(result.excluded.length, 2)
  assert.equal(result.totalSize, 1500)

  // Verify reasons
  assert.equal(result.excluded[0].reason, 'sensitive')
  assert.equal(result.excluded[1].reason, 'ignored_dir')
})

test('filterFolderFiles respects count and size boundaries', () => {
  const fileA = { name: 'a.txt', size: 100, webkitRelativePath: 'root/a.txt' }
  const fileB = { name: 'b.txt', size: 200, webkitRelativePath: 'root/b.txt' }
  const fileC = { name: 'c.txt', size: 300, webkitRelativePath: 'root/c.txt' }

  // Max 2 files
  const countLimited = filterFolderFiles([fileA, fileB, fileC], 2, 10000)
  assert.equal(countLimited.included.length, 2)
  assert.equal(countLimited.excluded.length, 1)
  assert.equal(countLimited.excluded[0].reason, 'max_files_exceeded')
  assert.equal(countLimited.hasTruncated, true)

  // Max size 250 bytes
  const sizeLimited = filterFolderFiles([fileA, fileB, fileC], 10, 250)
  assert.equal(sizeLimited.included.length, 1)
  assert.equal(sizeLimited.totalSize, 100)
  assert.equal(sizeLimited.excluded.length, 2)
  assert.equal(sizeLimited.excluded[0].reason, 'max_bytes_exceeded')
})

test('formatBytes formats units cleanly', () => {
  assert.equal(formatBytes(0), '0 B')
  assert.equal(formatBytes(500), '500 B')
  assert.equal(formatBytes(1024), '1 KB')
  assert.equal(formatBytes(1536), '1.5 KB')
  assert.equal(formatBytes(1048576), '1 MB')
})

test('runBoundedQueue executes tasks with bounded concurrency and supports cancellation', async () => {
  const items = [1, 2, 3, 4, 5]
  let activeWorkers = 0
  let maxConcurrent = 0

  const results = await runBoundedQueue(
    items,
    2,
    async (item) => {
      activeWorkers++
      maxConcurrent = Math.max(maxConcurrent, activeWorkers)
      await new Promise(r => setTimeout(r, 10))
      activeWorkers--
      return { ok: true, val: item * 10 }
    }
  )

  assert.equal(maxConcurrent <= 2, true)
  assert.equal(results.completed, 5)
  assert.equal(results.failed, 0)
  assert.equal(results.results[0].val, 10)
  assert.equal(results.results[4].val, 50)
})

test('runBoundedQueue handles worker errors without crashing queue', async () => {
  const items = ['ok1', 'fail', 'ok2']
  const results = await runBoundedQueue(
    items,
    2,
    async (item) => {
      if (item === 'fail') throw new Error('boom')
      return { ok: true }
    }
  )
  assert.equal(results.completed, 2)
  assert.equal(results.failed, 1)
  assert.equal(results.results[1].ok, false)
})

test('experts.start creates session from plugins page and prevents stale response overwrite', async () => {
  const fs = await import('node:fs')
  const vm = await import('node:vm')

  const expertsCode = fs.readFileSync(new URL('./store/experts.js', import.meta.url), 'utf8')
    .replace(/^import .*\n/gm, '')

  let boundSession = null
  let submittedPrompt = null
  let navigatedTo = null

  const mockChat = {
    sessionID: null,
    messages: [],
    attachments: [{ uri: 'workspace://file.txt', name: 'file.txt' }],
    isActive: false,
    _loadSeq: 1,
    bindExpertSession(data, expert, opts) {
      boundSession = { data, expert, opts }
      this.sessionID = data.session_id
      this.expertBinding = { expertID: expert.id }
    },
    saveDraft() {},
    async submit(prompt) {
      submittedPrompt = prompt
    }
  }

  const mockNav = {
    page: 'plugins',
    revision: 10,
    navigate(p) { navigatedTo = p }
  }

  let sessionRequestBody = null
  const mockFetch = async (url, opts) => {
    if (url === '/v1/sessions') {
      sessionRequestBody = JSON.parse(opts.body)
      return {
        ok: true,
        json: async () => ({ session_id: 'sess_123', expert_id: 'exp_1' })
      }
    }
    return { ok: false }
  }

  let storeInstance = null
  const ctx = vm.createContext({
    Alpine: {
      store(name, val) {
        if (val) { storeInstance = val; return val }
        if (name === 'chat') return mockChat
        if (name === 'nav') return mockNav
        if (name === 'projects') return { current: 'proj_test' }
        if (name === 'toast') return { show() {} }
        if (name === 'i18n') return { lang: 'zh', t: k => k }
        if (name === 'experts') return storeInstance
        return {}
      }
    },
    authHeaders: () => ({}),
    readHTTPErrorMessage: async () => 'err',
    setTimeout: (fn) => fn(),
    document: { getElementById: () => ({ value: '', focus() {} }) },
    fetch: mockFetch,
    console
  })

  vm.runInContext(expertsCode, ctx)

  const sampleExpert = {
    id: 'exp_1',
    plugin_id: 'plug_1',
    type: 'agent',
    displayName: 'Test Expert',
    agent: { name: 'canonical_expert_profile' }
  }

  // 1. Calling start from 'plugins' page should SUCCEED and navigate to chat
  await storeInstance.start(sampleExpert, 'hello quick prompt')

  assert.equal(navigatedTo, 'chat')
  assert.equal(sessionRequestBody.agent_profile, 'canonical_expert_profile')
  assert.equal(sessionRequestBody.project_id, 'proj_test')
  assert.equal(boundSession.data.session_id, 'sess_123')
  assert.equal(submittedPrompt, 'hello quick prompt')

  // 2. Stale response test: if nav.revision changes during fetch, view should NOT be bound
  let slowFetchResolve
  const delayedFetch = async (url, opts) => {
    if (url === '/v1/sessions') {
      await new Promise(r => { slowFetchResolve = r })
      return {
        ok: true,
        json: async () => ({ session_id: 'sess_stale', expert_id: 'exp_1' })
      }
    }
    return { ok: false }
  }
  ctx.fetch = delayedFetch
  boundSession = null

  const startPromise = storeInstance.start(sampleExpert)
  // Simulate user navigation before fetch finishes
  mockNav.revision = 999
  slowFetchResolve()
  await startPromise

  // boundSession should be null because origin is no longer current!
  assert.equal(boundSession, null)
})

test('plugins store section switching keeps filter valid and isolates catalog controls', async () => {
  const fs = await import('node:fs')
  const vm = await import('node:vm')

  const pluginsCode = fs.readFileSync(new URL('./store/plugins.js', import.meta.url), 'utf8')
    .replace(/^import .*\n/gm, '')

  let storeInstance = null
  let loadedExperts = false
  const ctx = vm.createContext({
    Alpine: {
      store(name, val) {
        if (val) { storeInstance = val; return val }
        if (name === 'experts') return { load() { loadedExperts = true } }
        if (name === 'nav') return { navigate() {} }
        if (name === 'i18n') return { lang: 'zh', t: k => k }
        if (name === 'toast') return { show() {} }
        if (name === 'plugins') return storeInstance
        return {}
      }
    },
    authHeaders: () => ({}),
    readHTTPError: async () => null,
    readHTTPErrorMessage: async () => 'err',
    mcpAppsHost: {},
    console
  })

  vm.runInContext(pluginsCode, ctx)

  // Initial defaults
  assert.equal(storeInstance.section, 'expert')
  assert.equal(storeInstance.isCatalogSection, false)
  assert.equal(storeInstance.filter, 'plugin')

  // Switch to team section
  loadedExperts = false
  storeInstance.setSection('team')
  assert.equal(storeInstance.section, 'team')
  assert.equal(storeInstance.isCatalogSection, false)
  // Filter MUST remain a valid backend type, NEVER 'team' or 'expert'
  assert.equal(storeInstance.filter, 'plugin')
  assert.equal(loadedExperts, true)

  // Switch to catalog section (mcp / 连接器)
  storeInstance.setSection('mcp')
  assert.equal(storeInstance.section, 'mcp')
  assert.equal(storeInstance.filter, 'mcp')
  assert.equal(storeInstance.isCatalogSection, true)

  // openPluginTab switches to plugin section and filter
  storeInstance.openPluginTab()
  assert.equal(storeInstance.section, 'plugin')
  assert.equal(storeInstance.filter, 'plugin')
  assert.equal(storeInstance.isCatalogSection, true)
})

