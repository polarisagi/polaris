import { mountHome } from '../home.mjs'
let stopHome
import Alpine from 'alpinejs'
import { authHeaders } from '../utils.js'
import { resolveTask } from '../workbench.mjs'

const t = key => Alpine.store('i18n').t(key)
const project = () => Alpine.store('projects').current
const input = () => document.getElementById('input')?.value || ''
const restore = value => window.dispatchEvent(new CustomEvent('restore-input', { detail: value }))
const warn = key => Alpine.store('toast').show('warning', t(key))

const approve = (row, data, key = 'wb_call') => Alpine.store('dialog').confirm({
  title: t(key), message: row.name + ' · ' + (typeof data === 'string' ? data : JSON.stringify(data)),
})

async function deskCallRPC(row, call, startup, signal) {
  const r = await fetch('/v1/plugins/' + encodeURIComponent(row.id) + '/workbench/call', {
    method: 'POST', headers: authHeaders(), signal,
    body: JSON.stringify({ version: row.version, updated_at: row.updated_at, startup, call }),
  })
  if (!r.ok) throw Error()
  const result = await r.json()
  if (!Array.isArray(result.content)) throw Error()
  return result
}

async function runtime() {
  const data = { plugins: [], experts: [], commands: [] }
  await Promise.all(['plugins', 'experts', 'skills/commands'].map(async path => {
    try {
      const r = await fetch('/v1/' + path, { headers: authHeaders() })
      if (!r.ok) {
        data.error = [401, 403].includes(r.status) ? 'wb_denied' : 'wb_load_error'
        return
      }
      const key = path.split('/').pop()
      data[key] = (await r.json())[key] || []
    } catch { data.error = 'wb_load_error' }
  }))
  return data
}

Alpine.store('workbench', {
  active: null,
  more: false,
  busy: false,
  revision: 0,

  reset() {
    stopHome?.()
    stopHome = null
    this.revision++
    this.active = null
    this.more = this.busy = false
  },

  async open(card) {
    const chat = Alpine.store('chat')
    if (chat.isActive || chat.isUploading || this.busy) return warn('wb_busy')
    const origin = this.active?.origin || { session: chat.sessionID, project: project() }
    if (!this.active) chat.saveDraft(chat.sessionID || '__blank__', input())
    chat.newSession()
    this.active = { origin, row: card.row, tasks: [], selected: null, drafts: {}, bindings: {}, options: [] }
    Alpine.store('nav').navigate('chat')
    await this.refresh()
  },

  async refresh() {
    const revision = ++this.revision
    this.busy = true
    const data = await runtime()
    if (revision !== this.revision) return
    this.busy = false
    const desk = this.active
    const row = data.plugins.find(p => p.id === desk.row.id && p.catalog_id === desk.row.catalog_id)
    desk.error = data.error
    if (!row?.enabled || row.workbench?.version !== 1 || row.version !== desk.row.version || row.updated_at !== desk.row.updated_at) {
      desk.error ||= 'wb_unavailable'
      stopHome?.()
      desk.tasks = []
      return
    }
    const source = row.catalog_id?.endsWith('/' + row.name) ? row.catalog_id.slice(0, -row.name.length - 1) : ''
    if (row.workbench.mode) {
      desk.options = data.commands.filter(c => c.plugin_id && data.plugins.some(p => p.enabled && p.id === c.plugin_id))
      desk.tasks = (row.workbench.tasks || []).map((task, index) => {
        const bound = desk.bindings[task.target]
        const cmd = desk.options.find(c => c.plugin_id === bound?.plugin_id && c.command === bound.command)
        const error = task.invalid ? 'wb_invalid' : task.link || task.tool || cmd ? null : 'wb_missing'
        return { ...task, index, error, label: cmd?.command, command: cmd?.command, plugin: cmd?.plugin_id }
      })
      return
    }
    desk.tasks = row.workbench.tasks.map((task, index) => ({
      ...task, index, ...resolveTask(task, source, data),
    }))
  },

  async bind(resource, value) {
    const desk = this.active
    const key = resource.type + ':' + resource.id
    desk.bindings[key] = value ? desk.options[Number(value) - 1] : null
    if (desk.selected?.target === key) { desk.selected = null; restore('') }
    await this.refresh()
  },

  async launch(box) {
    const desk = this.active
    await this.refresh()
    if (this.active !== desk || desk.error || this.busy) return
    stopHome?.()
    const ctl = new AbortController()
    stopHome = () => ctl.abort()
    desk.pageFailed = false
    const session = Alpine.store('chat').sessionID
    const nav = Alpine.store('nav').revision
    const current = () => !ctl.signal.aborted && this.active === desk && session === Alpine.store('chat').sessionID &&
      nav === Alpine.store('nav').revision && box.isConnected && !desk.error && project() === desk.origin.project
    const row = desk.row
    const startup = []
    const calls = row.workbench.startup_calls || []
    if (calls.length && await approve(row, calls)) {
      const unique = [...new Map(calls.map(c => [JSON.stringify(c), c])).values()]
      for (const call of unique) {
        if (!current()) return
        try { startup.push([call, await deskCallRPC(row, call, true, ctl.signal)]) }
        catch { if (current()) warn('wb_call_error') }
      }
    }
    if (!current()) return
    const unmount = mountHome(box, row.workbench.home_html, current, () => { desk.pageFailed = true }, {
      id: row.id, version: row.version, servers: row.workbench.servers, startup,
      async call(params, signal) {
        if (!current() || signal.aborted || !await approve(row, params) || !current() || signal.aborted) throw Error()
        return deskCallRPC(row, params, false, signal)
      },
      async prefill(text, signal) {
        const chat = Alpine.store('chat')
        const old = input()
        if (!current() || signal.aborted || !await approve(row, text, 'wb_fill')) throw Error()
        const data = await runtime()
        if (!current() || signal.aborted || chat.isActive || chat.isUploading || input() !== old || data.error ||
            !data.plugins.some(p => p.id === row.id && p.enabled && p.version === row.version && p.updated_at === row.updated_at)) throw Error()
        desk.selected = null
        restore(text)
        document.getElementById('input')?.focus()
        return {}
      },
    })
    stopHome = () => { ctl.abort(); unmount() }
  },

  prefill(q) {
    const desk = this.active
    const context = desk.row.workbench.context
    restore(desk.selected.command + ' ' + [context && t('wb_context') + context, q.prompt].filter(Boolean).join('\n\n'))
  },

  async pick(task) {
    const chat = Alpine.store('chat')
    const desk = this.active
    if (!desk || this.busy || task.error || chat.isActive || chat.isUploading) return
    if (task.tool) {
      if (!await approve(desk.row, task.tool) || this.active !== desk) return
      try {
        const result = await deskCallRPC(desk.row, task.tool, false)
        if (this.active === desk) desk.toolResult = result.content.filter(c => c.type === 'text').map(c => c.text).join('\n') || JSON.stringify(result.structuredContent || result.content)
      } catch { warn('wb_call_error') }
      return
    }
    if (task.link) {
      if (new URL(task.link).protocol === 'https:') window.open(task.link, '_blank', 'noopener,noreferrer')
      return
    }
    stopHome?.()
    const previous = desk.selected
    const draft = { input: input(), attachments: [...chat.attachments] }
    const switching = previous?.target !== task.target
    if (switching && task.expert) {
      const ok = await Alpine.store('experts').start(task.expert, { workbench: true })
      if (!ok) return
    } else if (switching) {
      chat.newSession({ workbench: true })
    }
    desk.drafts[previous?.index ?? -1] = draft
    desk.selected = task
    const saved = desk.drafts[task.index]
    chat.attachments = saved?.attachments || []
    if (desk.row.workbench.mode) {
      restore(task.command + ' ')
      return
    }
    const context = desk.row.workbench.context
    const text = [context && t('wb_context') + context, t('wb_task') + task.prompt].filter(Boolean).join('\n\n')
    restore(saved?.input || ((task.command ? task.command + ' ' : '') + text))
    document.getElementById('input')?.focus()
  },

  async validate(value) {
    const desk = this.active
    if (!desk) return true
    if (!desk.selected) {
      const seq = this.revision
      await this.refresh()
      return this.active === desk && this.revision === seq + 1 && !desk.error && value === input().trim()
    }
    const task = desk.selected
    if (task.command && !value.startsWith(task.command + ' ')) {
      warn('wb_command')
      return false
    }
    const nav = Alpine.store('nav')
    const revision = nav.revision
    const seq = this.revision
    if (this.busy) return false
    await this.refresh()
    if (this.revision !== seq + 1 || nav.revision !== revision || project() !== desk.origin.project || value !== input().trim()) return false
    const current = desk.tasks[task.index]
    if (!current || current.error || current.label !== task.label || current.plugin !== task.plugin ||
        current.expert?.plugin_id !== task.expert?.plugin_id) {
      warn(current?.error || desk.error || 'wb_unavailable')
      return false
    }
    return true
  },

  exit() {
    const chat = Alpine.store('chat')
    const { origin } = this.active
    if (chat.isActive || chat.isUploading) return warn('wb_busy')
    if (origin.project !== project()) return chat.newSession()
    if (origin.session) return chat.loadSession(origin.session)
    chat.newSession()
    chat.restoreDraft('__blank__')
  },
})
