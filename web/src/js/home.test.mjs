import test from 'node:test'
import assert from 'node:assert/strict'
import { homeReceiver, PROTOCOL_VERSION } from './home.mjs'
import { resolveTask } from './workbench.mjs'

test('takeover handshake binds a single opaque window and expires with its session', () => {
  const out = []
  let current = true, ready = 0
  const source = { postMessage: msg => out.push(msg) }
  const recv = homeReceiver(source, () => current, () => ready++)
  const rpc = (method, id, extra = {}) => recv({ source, origin: 'null',
    data: { jsonrpc: '2.0', method, id, params: { protocolVersion: PROTOCOL_VERSION } }, ...extra })
  rpc('ui/initialize', 1, { source: {} })
  rpc('ui/initialize', 1, { origin: 'https://other.invalid' })
  rpc('ui/notifications/initialized')
  assert.equal(out.length + ready, 0)
  rpc('ui/initialize', 1)
  assert.deepEqual(out[0].result.hostContext['doubao/home'], { sug: null })
  assert.deepEqual(out[0].result.hostCapabilities, {})
  rpc('ui/notifications/initialized')
  assert.equal(ready, 1)
  rpc('ping', 1)
  assert.equal(out.at(-1).error.code, -32600)
  for (const method of ['doubao/callServerTool', 'doubao/deepLink', 'doubao/claimStartup', 'tools/call']) {
    rpc(method, method)
    assert.equal(out.at(-1).error.code, -32601)
  }
  current = false
  const count = out.length
  rpc('ping', 9)
  assert.equal(out.length, count)
})

test('official aliases resolve only to the installed target instance', () => {
  const source = 'polarisagi/polaris-official'
  const old = { target: 'old:web3' }
  const row = { id:'pl_1', name:'upstream-suite', catalog_id:source + '/suite', enabled:true }
  const expert = { id:'developer', plugin_id:row.id, aliases:[old.target], agent:{name:'upstream-suite:real'} }
  const runtime = { plugins:[row], experts:[expert], commands:[] }
  assert.equal(resolveTask(old, source, runtime).expert, expert)
  assert.equal(resolveTask(old, 'other', runtime).error, 'wb_missing')
  row.enabled = false
  assert.equal(resolveTask(old, source, runtime).error, 'wb_disabled')
  runtime.plugins = []
  assert.equal(resolveTask(old, source, runtime).error, 'wb_missing')
})

test('Doubao package negotiates scoped services, startup results, cancellation and manual prefill', async () => {
  const out = [], requests = [], filled = []
  const source = { postMessage: m => out.push(m) }
  const call = { server: 'desk', name: 'read', arguments: { a: 1, b: 2 } }
  const recv = homeReceiver(source, () => true, () => {}, {
    id: 'pl_one', version: '1', servers: ['desk'],
    startup: [[call, { content: [{ type: 'text', text: 'ready' }] }]],
    call: async (p, signal) => { requests.push(signal); return { content: [] } },
    prefill: async v => { filled.push(v); return {} },
  })
  const rpc = (method, id, params) => recv({ source, origin: 'null', data: { jsonrpc: '2.0', id, method, params } })
  rpc('ui/initialize', 1, { protocolVersion: PROTOCOL_VERSION })
  assert.equal(out[0].result.hostContext['doubao/context'].pluginId, 'pl_one')
  assert.equal(out[0].result.hostCapabilities.experimental['doubao/workbench'].startupClaims, true)
  rpc('ui/notifications/initialized')
  for (const id of [2, 3]) {
    rpc('doubao/claimStartup', id, { ...call, arguments: { b: 2, a: 1 } })
    assert.equal(out.at(-1).result.content[0].text, 'ready')
  }
  rpc('doubao/claimStartup', 4, { ...call, arguments: {} })
  assert.equal(out.at(-1).result._meta['doubao/startup'].status, 'miss')
  rpc('doubao/callServerTool', 5, { ...call, server: 'other' })
  assert.equal(out.at(-1).error.data.code, 'invalid_server_alias')
  rpc('doubao/callServerTool', 6, { ...call, url: 'https://example.org' })
  assert.equal(out.at(-1).error.code, -32602)
  assert.equal(requests.length, 0)
  await rpc('doubao/callServerTool', 7, call)
  assert.deepEqual(out.at(-1).result, { content: [] })
  const pending = rpc('doubao/callServerTool', 8, call)
  await Promise.resolve()
  rpc('notifications/cancelled', undefined, { requestId: 8 })
  await pending
  assert.equal(requests.at(-1).aborted, true)
  assert.equal(out.at(-1).id, 7)
  const url = 'sslocal://flow/agent/workbench?workbench_action=use&workbench_plugin_id=pl_one&input_text=hello'
  await rpc('doubao/deepLink', 9, { url })
  for (const [i, bad] of [url.replace('one','two'), url + '&auto_send_text=1', url + '&input_text=again'].entries()) {
    await rpc('doubao/deepLink', 10 + i, { url: bad })
    assert.equal(out.at(-1).error.code, -32602)
  }
  assert.deepEqual(filled, ['hello'])
  recv.close()
  await rpc('doubao/callServerTool', 13, call)
  assert.equal(requests.length, 2)
})
