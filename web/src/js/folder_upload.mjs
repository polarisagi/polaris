// ── 文件夹选择与批量上传纯逻辑（契约与安全规则）──────────────────────────────
// 语义：选择本机文件夹，将其中的文件作为会话附件上传。
// 保守批量上限：最多 100 个文件，合计最多 100 MiB。
// 排除规则：
// 1. 默认排除常见缓存/依赖/版本控制目录（.git, node_modules 等）；
// 2. 默认排除明确敏感/凭证文件（.env, *.pem, *.key, id_rsa 等）；
// 3. 正常源码与点文件（非凭证）保留。

export const DEFAULT_EXCLUDED_DIRS = new Set([
  '.git',
  'node_modules',
  '.svn',
  '.hg',
  '.vscode',
  '.idea',
  'dist',
  'build',
  '__pycache__',
  '.next',
  '.nuxt',
  'vendor',
  '.turbo',
  '.cache',
])

export const SENSITIVE_FILE_REGEX = /^(\.env(\..+)?|.*\.pem|.*\.key|.*\.pfx|.*\.p12|id_rsa|id_ed25519)$/i

export const MAX_FOLDER_FILES = 100
export const MAX_FOLDER_TOTAL_BYTES = 100 * 1024 * 1024 // 100 MiB

export function isExcludedFile(relativePath) {
  if (!relativePath) return { excluded: true, reason: 'empty_path' }
  const normalized = String(relativePath).replace(/\\/g, '/')
  const parts = normalized.split('/')
  const fileName = parts[parts.length - 1]
  const dirParts = parts.slice(0, -1)

  for (const d of dirParts) {
    if (DEFAULT_EXCLUDED_DIRS.has(d)) {
      return { excluded: true, reason: 'ignored_dir', detail: d }
    }
  }

  if (SENSITIVE_FILE_REGEX.test(fileName)) {
    return { excluded: true, reason: 'sensitive', detail: fileName }
  }

  return { excluded: false }
}

export function filterFolderFiles(files, maxFiles = MAX_FOLDER_FILES, maxBytes = MAX_FOLDER_TOTAL_BYTES) {
  const fileList = Array.from(files || [])
  const included = []
  const excluded = []
  let totalSize = 0

  let folderName = ''
  if (fileList.length > 0) {
    const firstRel = fileList[0].webkitRelativePath || fileList[0].name || ''
    const parts = firstRel.replace(/\\/g, '/').split('/')
    folderName = parts.length > 1 ? parts[0] : (fileList[0].name || 'Folder')
  }

  for (const file of fileList) {
    const relPath = file.webkitRelativePath || file.name || 'unnamed'
    const check = isExcludedFile(relPath)
    if (check.excluded) {
      excluded.push({ file, relPath, reason: check.reason, detail: check.detail })
      continue
    }

    if (included.length >= maxFiles) {
      excluded.push({ file, relPath, reason: 'max_files_exceeded' })
      continue
    }

    if (totalSize + file.size > maxBytes) {
      excluded.push({ file, relPath, reason: 'max_bytes_exceeded' })
      continue
    }

    included.push(file)
    totalSize += file.size
  }

  return {
    folderName,
    included,
    excluded,
    totalSize,
    totalCount: fileList.length,
    hasTruncated: excluded.some(e => e.reason === 'max_files_exceeded' || e.reason === 'max_bytes_exceeded'),
  }
}

export function formatBytes(bytes) {
  if (!bytes || bytes <= 0) return '0 B'
  const k = 1024
  const sizes = ['B', 'KB', 'MB', 'GB']
  const i = Math.floor(Math.log(bytes) / Math.log(k))
  const idx = Math.min(i, sizes.length - 1)
  return parseFloat((bytes / Math.pow(k, idx)).toFixed(2)) + ' ' + sizes[idx]
}

/**
 * 有界并发队列（默认并发 3），支持取消与进度汇报
 */
export async function runBoundedQueue(items, concurrency = 3, workerFn, onProgress = null, isCancelled = null) {
  const list = Array.from(items || [])
  const limit = Math.max(1, concurrency)
  let nextIndex = 0
  let completed = 0
  let failed = 0
  const results = new Array(list.length)

  async function worker() {
    while (nextIndex < list.length) {
      if (isCancelled && isCancelled()) break
      const i = nextIndex++
      const item = list[i]
      try {
        const res = await workerFn(item, i)
        results[i] = res
        if (res && res.ok) {
          completed++
        } else {
          failed++
        }
      } catch (err) {
        results[i] = { ok: false, error: err }
        failed++
      }
      if (onProgress) {
        onProgress({ completed, failed, total: list.length })
      }
    }
  }

  const workers = []
  for (let w = 0; w < Math.min(limit, list.length); w++) {
    workers.push(worker())
  }
  await Promise.all(workers)

  return {
    results,
    completed,
    failed,
    total: list.length,
    cancelled: isCancelled ? !!isCancelled() : false,
  }
}
