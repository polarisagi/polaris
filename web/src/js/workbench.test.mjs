import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import { packages, resolveTask } from './workbench.mjs'

const source = 'local/test'
const card = { id: source + '/desk', workbench: { name: 'Preview' } }
const installed = { id: 'pl_d', name: 'desk', enabled: true, catalog_id: card.id,
  workbench: { version: 1, name: 'Desk', context: 'Check', tasks: [{ title: 'Task', prompt: 'Draft', target: 'tools:draw' }] } }
const row = { id: 'pl_one', name: 'tools', catalog_id: source + '/tools', enabled: true }
const expert = { id: 'group', plugin_id: row.id, agent: { name: 'tools:lead' } }
const command = { command: '/tools:draw', plugin_id: row.id }
const runtime = { plugins: [installed, row], experts: [expert], commands: [command] }

test('installation refresh replaces preview, preserves multi-entry bundles and uncached installs', () => {
  assert.equal(packages([card], [], 'workbench')[0].workbench.name, 'Preview')
  for (const install_status of ['failed', 'installing', 'error']) {
    const [item] = packages([{ ...card, installed: true, install_status }], [installed], 'workbench')
    assert.equal(item.installed, false)
    assert.equal(item.pending, install_status === 'installing')
  }
  const cards = packages([card, card], [installed], 'workbench')
  assert.equal(cards.length, 1)
  assert.equal(cards[0].workbench.name, 'Desk')
  const roles = packages([], [{ ...row, experts: [expert, { id: 'second' }] }], 'expert')
  assert.equal(roles.length, 1)
  assert.equal(roles[0].experts.length, 2)
})

test('targets require matching source, package, runtime instance and unique entry', () => {
  const run = (target, data = {}) => resolveTask({ target }, source, { ...runtime, ...data })
  assert.equal(run('tools:group').label, 'tools:lead')
  assert.equal(run('tools:draw').command, '/tools:draw')
  assert.equal(run('tools:lead').error, 'wb_unavailable')
  assert.equal(run('missing:group').error, 'wb_missing')
  assert.equal(run('tools:group', { plugins: [{ ...row, enabled: false }] }).error, 'wb_disabled')
  assert.equal(run('tools:group', { plugins: [{ ...row, catalog_id: 'other/tools' }] }).error, 'wb_missing')
  assert.equal(run('tools:group', { experts: [expert, { ...expert, plugin_id: 'other' }] }).error, 'wb_conflict')
  assert.equal(run('tools:draw', { commands: [{ ...command, plugin_id: 'other' }] }).error, 'wb_unavailable')
  assert.equal(run('tools:draw', { commands: [], error: 'wb_denied' }).error, 'wb_denied')
})

test('desk opens a clean view, keeps project, restores original session draft and rejects stale validation', async () => {
  const el = { value: 'original', focus() {} }
  const chat = { sessionID: 'original-session', attachments: ['file'],
    saveDraft(key, text) { this.saved = { key, text, files: this.attachments } },
    newSession(options) {
      if (!options?.workbench) stores.workbench.reset()
      this.sessionID = null
      this.attachments = []
      el.value = ''
    },
    loadSession(key) {
      assert.equal(key, this.saved.key)
      this.sessionID = key
      el.value = this.saved.text
      this.attachments = this.saved.files
      stores.workbench.reset()
    },
  }
  const stores = { chat, nav: { navigate() {}, revision: 0 }, projects: { current: 'project' }, i18n: { t: k => k } }
  const context = vm.createContext({
    Alpine: { store: (name, obj) => obj ? stores[name] = obj : stores[name] },
    document: { getElementById: () => el }, window: { dispatchEvent(e) { el.value = e.detail } },
    CustomEvent: class { constructor(_, o) { this.detail = o.detail } },
    resolveTask, authHeaders: () => ({}),
    fetch: async () => ({ ok: true, json: async () => runtime }),
  })
  vm.runInContext(fs.readFileSync(new URL('./store/workbench.js', import.meta.url), 'utf8').replace(/^import .*$/gm, ''), context)
  const desk = stores.workbench
  await desk.open({ row: installed })
  assert.equal(el.value, '')
  await desk.pick(desk.active.tasks[0])
  assert.match(el.value, /^\/tools:draw .*Check\n\n.*Draft$/)
  const valid = desk.validate(el.value)
  stores.projects.current = 'changed'
  assert.equal(await valid, false)
  stores.projects.current = 'project'
  desk.exit()
  assert.equal(chat.sessionID, 'original-session')
  assert.equal(el.value, 'original')
  assert.deepEqual(chat.attachments, ['file'])
  assert.equal(desk.active, null)
})
