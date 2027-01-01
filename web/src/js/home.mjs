export const PROTOCOL_VERSION = '2026-01-26'
const csp = "default-src 'none'; script-src 'unsafe-inline' data:; style-src 'unsafe-inline' data:; img-src data:; font-src data:; base-uri 'none'; form-action 'none'; connect-src 'none'; frame-src 'none'; worker-src 'none'"

const plain = x => x && typeof x === 'object' && Object.getPrototypeOf(x) === Object.prototype
const validText = x => typeof x === 'string' && x.length > 0 && x.length <= 256 && !/[\x00-\x1f]/.test(x)
function canonical(x, depth = 0) {
  if (depth > 32) throw Error()
  if (Array.isArray(x)) return x.map(v => canonical(v, depth + 1))
  if (plain(x)) return Object.fromEntries(Object.keys(x).sort().map(k => [k, canonical(x[k], depth + 1)]))
  if (x === null || ['string','boolean'].includes(typeof x) || Number.isFinite(x)) return x
  throw Error()
}
function callKey(p) {
  if (!plain(p) || !validText(p.server) || !validText(p.name) ||
      Object.keys(p).some(k => !['name','server','arguments'].includes(k)) ||
      ('arguments' in p && !plain(p.arguments))) throw Error()
  const key = JSON.stringify(canonical({ arguments: {}, ...p }))
  if (key.length > 65536) throw Error()
  return key
}
function deskInput(p, host) {
  if (!plain(p) || Object.keys(p).length !== 1 || typeof p.url !== 'string' || p.url.length > 16384 ||
      !p.url.startsWith('sslocal://flow/agent/workbench?') || /[#\s\\]|%(?![\da-f]{2})/i.test(p.url)) throw Error()
  const q = new URL(p.url).searchParams
  for (const k of q.keys()) {
    if (!['workbench_action','workbench_plugin_id','version','input_text'].includes(k) || q.getAll(k).length !== 1) throw Error()
  }
  if (q.get('workbench_action') !== 'use' || q.get('workbench_plugin_id') !== host.id ||
      (q.has('version') && q.get('version') !== host.version) || !q.get('input_text')?.trim()) throw Error()
  return q.get('input_text')
}

export function homeReceiver(child, current, ready, host = {}) {
  const seen = new Set(), pending = new Map(), startup = new Map()
  const experimental = {}
  const hostContext = { displayMode: 'fullscreen', 'doubao/home': { sug: null } }
  if (host.id && host.prefill) {
    hostContext['doubao/context'] = { pluginId: host.id }
    experimental['doubao/deepLink'] = { sslocal: { versions: [1] } }
  }
  const routed = host.call && host.servers?.length
  if (routed) experimental['doubao/workbench'] = { startupClaims: true, serverRouting: true }
  const hostCapabilities = Object.keys(experimental).length ? { experimental } : {}
  let state = 'new'
  function receive(event) {
    if (!current() || state === 'closed' || event.source !== child || event.origin !== 'null') return
    const rpc = event.data
    if (rpc?.jsonrpc !== '2.0' || typeof rpc.method !== 'string') return
    const { id, method, params } = rpc
    if (id === undefined) {
      if (method === 'notifications/cancelled') pending.get(params?.requestId)?.abort()
      if (method === 'ui/notifications/initialized' && state === 'starting') {
        state = 'ready'
        ready()
      }
      return
    }
    if (!(Number.isSafeInteger(id) || (typeof id === 'string' && id.length <= 128)) || seen.size >= 512) return
    const send = fields => {
      if (current() && state !== 'closed') child.postMessage({ jsonrpc: '2.0', id, ...fields }, '*')
    }
    const reject = (code, message, data) => send({ error: { code, message, data } })
    if (seen.has(id)) return reject(-32600, 'Duplicate id')
    seen.add(id)
    if (method === 'ui/initialize' && state === 'new') {
      if (params?.protocolVersion !== PROTOCOL_VERSION) return reject(-32602, 'Unsupported protocol version')
      state = 'starting'
      return send({ result: { protocolVersion: PROTOCOL_VERSION, hostInfo: { name: 'polaris', version: '1' },
        hostCapabilities, hostContext } })
    }
    if (state !== 'ready') return reject(-32601, 'Capability unavailable')
    if (method === 'ping') return send({ result: {} })
    const claim = method === 'doubao/claimStartup'
    const link = method === 'doubao/deepLink' && hostContext['doubao/context']
    if (!link && !(routed && (claim || method === 'doubao/callServerTool'))) return reject(-32601, 'Capability unavailable')
    let value
    try { value = link ? deskInput(params, host) : callKey(params) }
    catch { return reject(-32602, 'Invalid params') }
    if (!link && !host.servers.includes(params.server)) return reject(-32602, 'Invalid alias', { code: 'invalid_server_alias' })
    if (claim) return send({ result: startup.get(value) || { content: [], _meta: { 'doubao/startup': { status: 'miss' } } } })
    if (pending.size) return reject(-32000, 'Request pending')
    const ctl = new AbortController()
    pending.set(id, ctl)
    return Promise.resolve().then(() => link ? host.prefill(value, ctl.signal) : host.call(params, ctl.signal))
      .then(result => { if (!ctl.signal.aborted) send({ result }) })
      .catch(() => { if (!ctl.signal.aborted) reject(-32000, 'Request unavailable') })
      .finally(() => pending.delete(id))
  }
  for (const [params, result] of host.startup || []) startup.set(callKey(params), result)
  receive.close = () => {
    state = 'closed'
    pending.forEach(ctl => ctl.abort())
    startup.clear()
  }
  return receive
}

export function mountHome(box, html, current, failed, host) {
  const frame = document.createElement('iframe')
  frame.setAttribute('sandbox', 'allow-scripts')
  frame.referrerPolicy = 'no-referrer'
  frame.className = 'w-full h-56 border-0'
  frame.hidden = true
  frame.title = 'Workbench'
  box.replaceChildren(frame)
  const receive = homeReceiver(frame.contentWindow, current, () => {
    clearTimeout(timer)
    frame.hidden = false
  }, host)
  function stop() {
    receive.close()
    clearTimeout(timer)
    window.removeEventListener('message', receive)
    frame.remove()
  }
  const timer = setTimeout(() => { stop(); if (current()) failed() }, 120000)
  window.addEventListener('message', receive)
  frame.srcdoc = '<!doctype html><meta http-equiv="Content-Security-Policy" content="' + csp + '">' + html
  return stop
}
