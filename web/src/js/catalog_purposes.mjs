// 扩展目录用途分组映射、内置 MCP Registry 识别与按包卸载状态判定纯逻辑模块。
// 唯一可编辑词表单源：configs/extensions/taxonomy.yaml（由 tools/taxonomy_sync.go 生成）。
import {
  LOCAL_TAXONOMY,
  PURPOSE_DEFS,
  TAXONOMY_FACETS,
  TAXONOMY_SHA256,
  TAXONOMY_VALUES,
  TAXONOMY_VERSION,
  UPSTREAM_CATEGORY_MAP,
} from './catalog_taxonomy.generated.mjs'

export {
  LOCAL_TAXONOMY,
  PURPOSE_DEFS,
  TAXONOMY_FACETS,
  TAXONOMY_SHA256,
  TAXONOMY_VALUES,
  TAXONOMY_VERSION,
  UPSTREAM_CATEGORY_MAP,
}

export const BUILTIN_MCP_REGISTRY_ID = 'modelcontextprotocol/registry'
export const BUILTIN_MCP_REGISTRY_URL = 'https://registry.modelcontextprotocol.io/v0.1'
export const REGISTRY_SEARCH_MIN_RUNES = 3

export function isBuiltinMCPRegistry(mp) {
  if (!mp) return false
  const url = String(mp.repo_url || '').trim().replace(/\/+$/, '')
  return (mp.is_builtin === 1 || mp.is_builtin === true) &&
    mp.id === BUILTIN_MCP_REGISTRY_ID &&
    mp.type === 'mcp' &&
    url === BUILTIN_MCP_REGISTRY_URL
}

export function runeLength(str) {
  return Array.from(String(str || '').trim()).length
}

// 仅 topic 与具体 life（排除 work-career）参与普通用途计算；
// department 与 industry 仅供高级筛选与维护者建议，禁止参与普通用途计算（CONTRACT §2）。
const FACET_TO_PURPOSES = { topic: new Map(), life: new Map() }
const TAG_TO_PURPOSES = new Map()

function addToMap(map, key, purposeId) {
  let list = map.get(key)
  if (!list) {
    list = []
    map.set(key, list)
  }
  if (!list.includes(purposeId)) list.push(purposeId)
}

for (const def of PURPOSE_DEFS) {
  for (const id of def.facets.topic || []) {
    addToMap(FACET_TO_PURPOSES.topic, id, def.id)
    addToMap(TAG_TO_PURPOSES, id, def.id)
  }
  for (const id of def.facets.life || []) {
    if (id === 'work-career') continue
    addToMap(FACET_TO_PURPOSES.life, id, def.id)
    addToMap(TAG_TO_PURPOSES, id, def.id)
  }
  for (const syn of def.tagSynonyms || []) {
    addToMap(TAG_TO_PURPOSES, syn, def.id)
  }
}

function normalizeTagToken(raw) {
  return String(raw || '')
    .trim()
    .toLowerCase()
    .replace(/[\s_]+/g, '-')
}

// resolveLocalFacetLabel 始终以本地单源词表返回双语显示名，远端 taxonomy 不得覆盖本地定义。
export function resolveLocalFacetLabel(key, id, isZh) {
  const local = TAXONOMY_VALUES?.[key]?.[id]
  if (!local) return id
  return isZh ? (local.zh || local.en || id) : (local.en || local.zh || id)
}

// entryPurposes 返回条目命中的所有主用途 ID（去重、按 PURPOSE_DEFS 固定顺序输出）。
// 仅按有效 topic 与具体 life（排除 work-career）匹配；department/industry 不参与普通用途计算。
// 若无命中，才用结构化 tags 精确匹配 tag_synonyms（及有效 topic/具体 life ID），忽略大小写与首尾空白。
export function entryPurposes(entry) {
  if (!entry) return []
  // 用户主动清空：不做任何自动回填（标签仍保留给搜索使用）。
  if (entry.purposes_cleared) return []
  const matched = new Set()

  const facetFields = [
    ['topic', entry.topics],
    ['life', entry.life],
  ]
  for (const [key, values] of facetFields) {
    if (!Array.isArray(values)) continue
    const lookup = FACET_TO_PURPOSES[key]
    for (const raw of values) {
      const id = String(raw || '').trim()
      if (!id || (key === 'life' && id === 'work-career')) continue
      const purposes = lookup.get(id)
      if (purposes) {
        for (const p of purposes) matched.add(p)
      }
    }
  }

  // 仅在无有效用途标注时，用结构化 tags 精确匹配同义词/受控 ID（不调用 LLM、不猜自由文本）。
  if (matched.size === 0 && Array.isArray(entry.tags)) {
    for (const rawTag of entry.tags) {
      const norm = normalizeTagToken(rawTag)
      if (!norm || norm === 'work-career') continue
      const purposes = TAG_TO_PURPOSES.get(norm)
      if (purposes) {
        for (const p of purposes) matched.add(p)
      }
    }
  }

  return PURPOSE_DEFS.filter(def => matched.has(def.id)).map(def => def.id)
}

export function entryHasAnyPurpose(entry) {
  return entryPurposes(entry).length > 0
}

// computePurposeCounts 按目录 ID 去重统计各用途条数及未分类条数。
export function computePurposeCounts(entries) {
  const seenPerPurpose = new Map(PURPOSE_DEFS.map(d => [d.id, new Set()]))
  const uncategorized = new Set()
  const allSeen = new Set()

  for (const entry of entries || []) {
    if (!entry?.id || allSeen.has(entry.id)) continue
    allSeen.add(entry.id)
    const purposes = entryPurposes(entry)
    if (purposes.length === 0) {
      uncategorized.add(entry.id)
      continue
    }
    for (const pid of purposes) {
      seenPerPurpose.get(pid)?.add(entry.id)
    }
  }

  const counts = {}
  for (const def of PURPOSE_DEFS) {
    counts[def.id] = seenPerPurpose.get(def.id)?.size || 0
  }
  return {
    counts,
    uncategorizedCount: uncategorized.size,
    totalCount: allSeen.size,
  }
}

// resolvePackageUninstallTarget 严格解析已安装扩展的真实 catalog_id，禁止使用角色 ID 或运行时 pl_ ID。
// 当检测到多来源冲突或身份不明时，标记 ambiguous 要求用户明确选择，禁止猜测。
export function resolvePackageUninstallTarget(card, installedRows = []) {
  const candidates = []
  const seen = new Set()
  const pushCandidate = (catalogID, label, row) => {
    const id = String(catalogID || '').trim()
    if (!id || id.startsWith('pl_') || seen.has(id)) return
    seen.add(id)
    candidates.push({ catalogID: id, label: label || id, row: row || null })
  }

  const matchedRows = []
  const knownIds = new Set([card?.id, card?.catalog_id, card?.row?.catalog_id, ...(card?.legacy_catalog_ids || [])].filter(Boolean))
  for (const row of installedRows || []) {
    if (!row) continue
    if ((card?.row && row.id === card.row.id) ||
        (row.catalog_id && knownIds.has(row.catalog_id)) ||
        (card?.conflict_instance_ids || []).includes('ext_' + String(row.id || '').replace(/^pl_/, ''))) {
      matchedRows.push(row)
    }
  }

  for (const row of matchedRows) {
    if (row.catalog_id) {
      pushCandidate(row.catalog_id, row.catalog_id, row)
    }
  }
  if (card?.row?.catalog_id) {
    pushCandidate(card.row.catalog_id, card.row.catalog_id, card.row)
  }
  if (candidates.length === 0 && card?.catalog_id && !String(card.catalog_id).startsWith('pl_')) {
    pushCandidate(card.catalog_id, card.catalog_id, card.row || null)
  }
  // 非插件单体（独立连接器/技能）无 pluginRow，其 card.id 即真实 catalog_id（排除运行时 pl_ ID）。
  if (candidates.length === 0 && !card?.row && card?.id && !String(card.id).startsWith('pl_')) {
    pushCandidate(card.id, card.id, null)
  }

  const roles = Array.isArray(card?.roles) && card.roles.length > 0
    ? card.roles
    : (Array.isArray(card?.row?.experts) && card.row.experts.length > 0 ? card.row.experts : (card?.experts || []))
  const hasWorkbench = !!(card?.row?.workbench || card?.workbench)
  const isMultiRole = roles.length > 1 || (hasWorkbench && roles.length > 0)

  const conflict = !!card?.source_conflict || candidates.length > 1 || (card?.conflict_instance_ids || []).length > 1
  const ambiguous = candidates.length === 0 || candidates.length > 1 || (card?.conflict_instance_ids || []).length > 1

  return {
    catalogID: !ambiguous ? candidates[0].catalogID : '',
    candidates,
    ambiguous,
    conflict,
    roles,
    hasWorkbench,
    isMultiRole,
  }
}

// evaluateUninstallPoll 根据未过滤的目录快照（反映 extension_instances）与 /v1/plugins 运行时快照，
// 判定异步 202 卸载是否终态：仅当实例与运行时行均消失才判完成；error/failed 判失败；其余继续轮询。
export function evaluateUninstallPoll(catalogList, pluginsList, target) {
  const catalogID = target?.catalogID || ''
  const instanceID = target?.instanceID || ''
  const pluginRowID = target?.pluginRowID || ''

  const catItem = (catalogList || []).find(e =>
    (catalogID && e.id === catalogID) ||
    (instanceID && e.instance_id === instanceID)
  ) || null

  const pluginRow = (pluginsList || []).find(p =>
    (pluginRowID && p.id === pluginRowID) ||
    (catalogID && p.catalog_id === catalogID) ||
    (instanceID && ('ext_' + String(p.id || '').replace(/^pl_/, '')) === instanceID)
  ) || null

  if (catItem && (catItem.install_status === 'error' || catItem.install_status === 'failed')) {
    return {
      state: 'failed',
      error: catItem.install_error || '卸载失败，请重试',
    }
  }

  if (catItem && catItem.install_status === 'uninstalling') {
    return { state: 'uninstalling', error: '' }
  }

  // 绝不因 runtime 行单方面消失判成功：必须同时核对 catalog（extension_instances）已非 installed 且无运行时行。
  if ((!catItem || !catItem.installed) && !pluginRow) {
    return { state: 'done', error: '' }
  }

  return { state: 'uninstalling', error: '' }
}
