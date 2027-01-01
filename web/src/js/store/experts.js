import Alpine from 'alpinejs'
import { authHeaders } from '../utils.js'
import { readHTTPErrorMessage } from '../http_error.mjs'

Alpine.store('experts', {
  list: [],             // /v1/experts 返回的可运行专家列表
  diagnostics: [],
  loading: false,
  loaded: false,
  error: '',
  starting: false,

  async load(force = false) {
    if (!force && (this.loading || this.loaded)) return
    const seq = this.sequence = (this.sequence || 0) + 1
    this.loading = true
    this.error = ''
    try {
      const response = await fetch('/v1/experts', { headers: authHeaders() })
      if (!response.ok) throw new Error(await readHTTPErrorMessage(response))
      const data = await response.json()
      if (seq !== this.sequence) return
      this.list = Array.isArray(data.experts) ? data.experts : []
      this.diagnostics = Array.isArray(data.diagnostics) ? data.diagnostics : []
      this.loaded = true
    } catch (error) {
      if (seq !== this.sequence) return
      this.list = []
      this.loaded = false
      this.error = error.message || 'Unable to load experts'
    } finally {
      if (seq === this.sequence) this.loading = false
    }
  },

  text(value) {
    if (typeof value === 'string') return value
    if (!value || typeof value !== 'object') return ''
    const lang = Alpine.store('i18n')?.lang || 'zh'
    return value[lang] || value.zh || value.en || ''
  },

  displayName(expert) {
    if (!expert) return ''
    return this.text(expert.displayName) || expert.id || ''
  },

  find(pluginID, expertID) {
    return this.list.find(item => item.plugin_id === pluginID && item.id === expertID) || null
  },

  greeting(binding) {
    if (!binding) return ''
    return this.text(this.find(binding.pluginID, binding.expertID)?.greeting)
  },

  async start(expert, options = {}) {
    if (this.starting || !expert) return

    this.starting = true
    let originIsCurrent = () => false
    try {
      const chat = Alpine.store('chat')
      const nav = Alpine.store('nav')

      // 在当前聊天视图正在生成时，禁止通过加号等原位操作打断当前流式
      const origin = nav.page
      const plugins = Alpine.store('plugins')
      const section = plugins?.section
      const desk = Alpine.store('workbench')
      const revision = desk?.revision
      if (origin !== 'chat' && !(origin === 'plugins' && section === 'expert')) return
      if (chat.isActive) {
        Alpine.store('toast')?.show('warning', Alpine.store('i18n')?.t('chat_phase_respond') || 'AI is responding')
        return
      }

      const navRevision = nav.revision
      const chatLoadSeq = chat._loadSeq
      const chatSessionID = chat.sessionID
      const chatMessagesCount = (chat.messages || []).length
      const projectID = Alpine.store('projects')?.current || 'default'

      // 仅在空白会话中（无会话ID且0消息）保留当前输入的草稿与附件
      const isBlankChat = !chatSessionID && chatMessagesCount === 0
      const currentInput = document.getElementById('input')?.value || ''
      const draftSnapshot = {
        input: currentInput,
        attachments: [...(chat.attachments || [])],
      }

      originIsCurrent = () => nav.page === origin
        && plugins?.section === section && desk?.revision === revision
        && (document.getElementById('input')?.value || '') === currentInput
        && !chat.isActive && !chat.isUploading
        && (chat.attachments || []).length === draftSnapshot.attachments.length
        && nav.revision === navRevision
        && chat._loadSeq === chatLoadSeq
        && chat.sessionID === chatSessionID
        && (chat.messages || []).length === chatMessagesCount
        && ((Alpine.store('projects')?.current || 'default') === projectID)

      const agentProfile = expert.agent?.name
      if (!agentProfile) throw new Error('Expert entry agent is unavailable')
      const displayName = this.displayName(expert)

      const response = await fetch('/v1/sessions', {
        method: 'POST',
        headers: { ...authHeaders(), 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: displayName,
          project_id: projectID,
          agent_profile: agentProfile,
          expert_plugin_id: expert.plugin_id, expert_id: expert.id,
        }),
      })
      if (!response.ok) throw new Error(await readHTTPErrorMessage(response))
      const data = await response.json()
      if (!data.session_id) throw new Error('Session creation returned no session ID')

      // 请求返回时核验来源快照：若已切页/切项目/换会话，则保留服务端新会话但不覆盖当前页面
      if (!originIsCurrent()) return

      // 若非空白会话，离开前暂存旧会话的草稿
      if (!isBlankChat && !options.workbench) {
        chat.saveDraft?.(chatSessionID || '__blank__', currentInput)
      }

      chat.bindExpertSession(data, expert, {
        workbench: options.workbench,
        preserveDraft: isBlankChat && !desk?.active && !options.workbench,
        draft: draftSnapshot,
      })
      if (origin !== 'chat' || !options.workbench) nav.navigate('chat')

      setTimeout(() => {
        const ta = document.getElementById('input')
        if (ta && typeof ta.focus === 'function') ta.focus()
      }, 50)
      return true
    } catch (error) {
      if (originIsCurrent()) {
        Alpine.store('toast')?.show('error', error.message || 'Failed to start expert session')
      }
    } finally {
      this.starting = false
    }
  },
})
