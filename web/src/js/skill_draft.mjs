// ── 技能命令与草稿插入（契约与纯逻辑）────────────────────────────────────────
// 规则：
// 1. 单次请求只保留一个作为首段生效的技能命令；
// 2. 更换技能替换该段，正文和附件保持；
// 3. 不在正文末尾追加后端不会识别的斜杠命令；
// 4. 选择后追加空格并等待用户补充参数，不得立刻提交。

export function normalizeSkillCommand(cmd) {
  if (!cmd) return ''
  const trimmed = cmd.trim()
  return trimmed.startsWith('/') ? trimmed : `/${trimmed}`
}

export function insertSkillCommand(currentInput, command) {
  const cmd = normalizeSkillCommand(command)
  if (!cmd) return currentInput || ''

  const raw = currentInput || ''
  const leadingWhitespace = raw.match(/^\s*/)[0]
  const trimmed = raw.slice(leadingWhitespace.length)

  // 匹配以 / 或 $ 开头的首段命令（后接空白或字符串结尾）
  const match = trimmed.match(/^(\/[^\s]+|\$[^\s]+)(\s*[\s\S]*)$/)
  if (match) {
    const rest = match[2].trimStart()
    return rest.length > 0 ? `${cmd} ${rest}` : `${cmd} `
  }

  if (trimmed.length > 0) {
    return `${cmd} ${trimmed}`
  }

  return `${cmd} `
}
