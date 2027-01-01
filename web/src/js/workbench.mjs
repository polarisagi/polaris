// 目录只用于发现，已安装卡片始终优先显示本机快照。
export function packages(catalog, installed, section) {
  const cards = new Map()
  const relevant = p => section === 'workbench' ? !!p.workbench : p.experts?.length
  for (const entry of catalog) {
    if (!relevant(entry)) continue
    const uninstalling = entry.install_status === 'uninstalling'
    const pending = ['installing', 'downloading', 'uninstalling'].includes(entry.install_status)
    const failed = ['failed', 'error'].includes(entry.install_status)
    cards.set(entry.id, { ...entry, pending, uninstalling, failed, installed: entry.installed && !pending && !failed })
  }
  for (const row of installed) {
    const id = row.catalog_id || row.id
    const entry = cards.get(id)
    if (entry?.pending || entry?.failed || (!entry && !relevant(row))) continue
    cards.set(id, { ...entry, ...row, id, row, installed: true, type: 'plugin',
      source_conflict: !!(entry?.row || entry?.source_conflict) })
  }
  return [...cards.values()].map(card => section === 'expert' ? { ...card, workbench: null } : card)
}

export function resolveTask(task, source, runtime) {
  let [name, id] = task.target.split(':')
  if (source === 'polarisagi/polaris-official' && !runtime.plugins.some(p => p.catalog_id === source + '/' + name)) {
    const aliases = runtime.experts.filter(e => e.aliases?.includes(task.target) &&
      runtime.plugins.some(p => p.id === e.plugin_id && p.catalog_id?.startsWith(source + '/')))
    if (aliases.length > 1) return { error: 'wb_conflict' }
    if (aliases.length) {
      const bound = runtime.plugins.find(p => p.id === aliases[0].plugin_id)
      name = bound.catalog_id.slice(source.length + 1)
      id = aliases[0].id
    }
  }
  if (task.invalid || !name || !id || !source) return { error: 'wb_invalid' }
  const rows = runtime.plugins.filter(p => p.catalog_id === source + '/' + name && (p.name === name || (source === "polarisagi/polaris-official" && p.name === "upstream-" + name)))
  if (!rows.length) return { error: 'wb_missing' }
  if (rows.length !== 1) return { error: 'wb_conflict' }
  const row = rows[0]
  if (!row.enabled) return { error: 'wb_disabled' }
  const experts = runtime.experts.filter(e => e.plugin_id === row.id && e.id === id)
  const commands = runtime.commands.filter(c => c.command.toLowerCase() === '/' + task.target.toLowerCase())
  const expert = experts[0]
  if (experts.length + commands.length > 1) return { error: 'wb_conflict' }
  if (expert?.agent?.name) {
    if (runtime.experts.some(e => e !== expert && e.agent?.name === expert.agent.name)) return { error: 'wb_conflict' }
    return { expert, label: expert.agent.name }
  }
  if (commands.length && commands[0].plugin_id === row.id && !row.experts?.some(e => e.id === id)) {
    return { command: commands[0].command, label: commands[0].command, plugin: row.id }
  }
  return { error: runtime.error || 'wb_unavailable' }
}
