import Alpine from 'alpinejs'
import { authHeaders } from '../utils.js'
import { readHTTPErrorMessage } from '../http_error.mjs'

const isMatch = (expert, query, text) => {
  if (!query) return true
  const fields = [
    text(expert.displayName),
    text(expert.description),
    expert.plugin_name,
    expert.id,
    expert.entryAgent,
    ...(expert.members || []),
  ]
  return fields.some(value => String(value || '').toLowerCase().includes(query))
}

Alpine.store('experts', {
  list: [],
  diagnostics: [],
  loading: false,
  loaded: false,
  error: '',
  query: '',
  expertQuery: '',
  teamQuery: '',
  filter: 'all',
  starting: false,

  get hasExperts() {
    return this.list.some(e => e.type === 'agent')
  },

  get hasTeams() {
    return this.list.some(e => e.type === 'team')
  },

  get expertList() {
    const q = this.expertQuery.trim().toLowerCase()
    return this.list.filter(e => e.type === 'agent' && isMatch(e, q, v => this.text(v)))
  },

  get teamList() {
    const q = this.teamQuery.trim().toLowerCase()
    return this.list.filter(e => e.type === 'team' && isMatch(e, q, v => this.text(v)))
  },

  get filtered() {
    const query = this.query.trim().toLowerCase()
    return this.list.filter(expert => {
      if (this.filter === 'general') return false
      if (this.filter === 'experts' && expert.type !== 'agent') return false
      if (this.filter === 'teams' && expert.type !== 'team') return false
      return isMatch(expert, query, value => this.text(value))
    })
  },

  async load(force = false) {
    if (this.loading || (this.loaded && !force)) return
    this.loading = true
    this.error = ''
    try {
      const response = await fetch('/v1/experts', { headers: authHeaders() })
      if (!response.ok) throw new Error(await readHTTPErrorMessage(response))
      const data = await response.json()
      this.list = Array.isArray(data.experts) ? data.experts : []
      this.diagnostics = Array.isArray(data.diagnostics) ? data.diagnostics : []
      this.loaded = true
    } catch (error) {
      this.error = error.message || 'Unable to load experts'
    } finally {
      this.loading = false
    }
  },

  text(value) {
    if (typeof value === 'string') return value
    if (!value || typeof value !== 'object') return ''
    const lang = Alpine.store('i18n')?.lang || 'zh'
    return value[lang] || value.zh || value.en || ''
  },

  find(pluginID, expertID) {
    return this.list.find(item => item.plugin_id === pluginID && item.id === expertID) || null
  },

  greeting(binding) {
    if (!binding) return ''
    return this.text(this.find(binding.pluginID, binding.expertID)?.greeting)
  },

  async start(expert, prompt = '') {
    if (this.starting || !expert) return
    this.starting = true
    let originIsCurrent = () => false
    try {
      const chat = Alpine.store('chat')
      const nav = Alpine.store('nav')

      // 在当前聊天视图正在生成时，禁止通过加号等原位操作打断当前流式
      if (nav.page === 'chat' && chat.isActive) {
        Alpine.store('toast')?.show('warning', Alpine.store('i18n')?.t('chat_phase_respond') || 'AI is responding')
        return
      }

      const navPage = nav.page
      const navRevision = nav.revision
      const chatLoadSeq = chat._loadSeq
      const chatSessionID = chat.sessionID
      const chatMessagesCount = (chat.messages || []).length
      const projectID = Alpine.store('projects')?.current || 'default'

      // 仅在空白会话中（无会话ID且0消息）保留当前输入的草稿与附件
      const isBlankChat = navPage === 'chat' && !chatSessionID && chatMessagesCount === 0
      const currentInput = document.getElementById('input')?.value || ''
      const draftSnapshot = {
        input: currentInput,
        attachments: [...(chat.attachments || [])],
      }

      originIsCurrent = () => {
        if (navPage === 'chat') {
          return nav.page === 'chat'
            && nav.revision === navRevision
            && chat._loadSeq === chatLoadSeq
            && chat.sessionID === chatSessionID
            && (chat.messages || []).length === chatMessagesCount
            && ((Alpine.store('projects')?.current || 'default') === projectID)
        }
        if (navPage === 'plugins') {
          return nav.page === 'plugins'
            && nav.revision === navRevision
            && ((Alpine.store('projects')?.current || 'default') === projectID)
        }
        return false
      }

      const agentProfile = expert.agent?.name || ''
      if (!agentProfile) throw new Error('Expert entry agent is unavailable')
      const displayName = this.text(expert.displayName)

      const response = await fetch('/v1/sessions', {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: displayName,
          project_id: projectID,
          agent_profile: agentProfile,
        }),
      })
      if (!response.ok) throw new Error(await readHTTPErrorMessage(response))
      const data = await response.json()
      if (!data.session_id) throw new Error('Session creation returned no session ID')

      // 请求返回时核验来源快照：若已切页/切项目/换会话，则保留服务端新会话但不覆盖当前页面
      if (!originIsCurrent()) return

      // 若非空白会话，离开前暂存旧会话的草稿
      if (!isBlankChat && navPage === 'chat') {
        chat.saveDraft?.(chatSessionID || '__blank__', currentInput)
      }

      chat.bindExpertSession(data, expert, {
        preserveDraft: isBlankChat,
        draft: draftSnapshot,
      })
      nav.navigate('chat')

      setTimeout(() => {
        const ta = document.getElementById('input')
        if (ta && typeof ta.focus === 'function') ta.focus()
      }, 50)

      if (prompt && chat.sessionID === data.session_id && chat.expertBinding?.expertID === expert.id) {
        await chat.submit(prompt)
      }
    } catch (error) {
      if (originIsCurrent()) {
        Alpine.store('toast')?.show('error', error.message || 'Failed to start expert session')
      }
    } finally {
      this.starting = false
    }
  },

  focusGeneralChat() {
    document.getElementById('input')?.focus()
  },

  openPluginManager() {
    Alpine.store('plugins')?.setSection('plugin')
    Alpine.store('nav')?.navigate('plugins', { section: 'plugin' })
  },
})
