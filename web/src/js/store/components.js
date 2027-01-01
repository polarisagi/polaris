import Alpine from 'alpinejs'
import { authHeaders } from '../utils.js'
import { readHTTPErrorMessage } from '../http_error.mjs'
import { SLASH_COMMANDS } from './components_slash.js'
import { insertSkillCommand } from '../skill_draft.mjs'
import { filterFolderFiles, formatBytes, runBoundedQueue } from '../folder_upload.mjs'

// ── Alpine 组件：聊天输入框 ───────────────────────────────────────────────
Alpine.data('chatInput', () => ({
  input: '',
  showSlash: false,
  slashFocus: 0,
  slashItems: [],
  rows: 1,

  // 加号菜单状态
  showPlus: false,
  plusView: 'main', // 'main' | 'expert' | 'team' | 'plugin' | 'plugin_action' | 'skill'
  plusQuery: '',
  selectedPlugin: null,

  // 文件夹选择与上传状态
  folderPreviewOpen: false,
  folderPreviewData: null,
  folderUploading: false,
  folderUploadProgress: { completed: 0, failed: 0, total: 0 },
  _folderUploadCancel: null,

  // 已安装的用户可调用技能（/plugin:skill；Codex 风格 $skill 同样可用）
  skillCommands: [],
  skillCommandsLoading: false,
  skillCommandsError: '',

  formatSize(bytes) {
    return formatBytes(bytes)
  },

  isFolderSupported() {
    return typeof HTMLInputElement !== 'undefined' && 'webkitdirectory' in HTMLInputElement.prototype
  },

  async loadSkillCommands(force = false) {
    if (this.skillCommandsLoading) return
    if (this.skillCommands.length > 0 && !force) return
    this.skillCommandsLoading = true
    this.skillCommandsError = ''
    try {
      const res = await fetch('/v1/skills/commands', { headers: authHeaders() })
      if (!res.ok) throw new Error(await readHTTPErrorMessage(res))
      const data = await res.json()
      this.skillCommands = (data.commands || []).map(c => ({
        cmd: c.command,
        command: c.command,
        desc: (c.argument_hint ? c.argument_hint + ' · ' : '') + (c.description || ''),
        description: c.description || '',
        argumentHint: c.argument_hint || '',
        skill: true,
        kind: c.kind || 'command',
      }))
    } catch (err) {
      this.skillCommandsError = err.message || 'Failed to load skills'
    } finally {
      this.skillCommandsLoading = false
    }
  },

  // ── 加号子列表检索 ────────────────────────────────────────────────────────
  get plusExperts() {
    const q = this.plusQuery.trim().toLowerCase()
    const experts = Alpine.store('experts')?.list || []
    return experts.filter(e => {
      if (e.type !== 'agent') return false
      if (!q) return true
      const fields = [
        Alpine.store('experts')?.text(e.displayName),
        Alpine.store('experts')?.text(e.description),
        e.plugin_name, e.id, e.entryAgent,
      ]
      return fields.some(val => String(val || '').toLowerCase().includes(q))
    })
  },

  get plusTeams() {
    const q = this.plusQuery.trim().toLowerCase()
    const experts = Alpine.store('experts')?.list || []
    return experts.filter(e => {
      if (e.type !== 'team') return false
      if (!q) return true
      const fields = [
        Alpine.store('experts')?.text(e.displayName),
        Alpine.store('experts')?.text(e.description),
        e.plugin_name, e.id, e.entryAgent,
        ...(e.members || []),
      ]
      return fields.some(val => String(val || '').toLowerCase().includes(q))
    })
  },

  get plusPlugins() {
    const q = this.plusQuery.trim().toLowerCase()
    const plugins = Alpine.store('plugins')?.installed || []
    return plugins.filter(p => {
      if (!q) return true
      const name = p.display_name || p.name || ''
      const desc = p.description || ''
      return name.toLowerCase().includes(q) || desc.toLowerCase().includes(q)
    })
  },

  get plusSkills() {
    const q = this.plusQuery.trim().toLowerCase()
    if (!q) return this.skillCommands
    return this.skillCommands.filter(c =>
      c.cmd.toLowerCase().includes(q) || (c.description || '').toLowerCase().includes(q)
    )
  },

  pluginSkills(plugin) {
    if (!plugin) return []
    const prefix = '/' + plugin.name + ':'
    return this.skillCommands.filter(c => c.cmd.startsWith(prefix))
  },

  pluginHasEntries(plugin) {
    if (!plugin) return false
    const skills = this.pluginSkills(plugin)
    const prompts = plugin.defaultPrompts || []
    return skills.length > 0 || prompts.length > 0
  },

  // ── 菜单开关与导航 ────────────────────────────────────────────────────────
  togglePlus() {
    this.showPlus = !this.showPlus
    if (this.showPlus) {
      this.showSlash = false
      this.plusView = 'main'
      this.plusQuery = ''
      this.selectedPlugin = null
      Alpine.store('experts')?.load(true)
      Alpine.store('plugins')?.load()
      this.loadSkillCommands()
    }
  },

  closePlus() {
    this.showPlus = false
    this.plusView = 'main'
    this.plusQuery = ''
    this.selectedPlugin = null
  },

  openPlusView(view) {
    this.plusView = view
    this.plusQuery = ''
    this.$nextTick(() => {
      const el = document.getElementById('plus-search-input')
      if (el) el.focus()
    })
  },

  backPlusView() {
    if (this.plusView === 'plugin_action') {
      this.plusView = 'plugin'
      this.selectedPlugin = null
    } else {
      this.plusView = 'main'
      this.plusQuery = ''
    }
  },

  openFilePicker() {
    this.closePlus()
    this.$refs.fileInput?.click()
  },

  openFolderPicker() {
    this.closePlus()
    if (!this.isFolderSupported()) {
      Alpine.store('toast')?.show('warning', Alpine.store('i18n')?.t('chat_plus_folder_unsupported'))
      return
    }
    this.$refs.folderInput?.click()
  },

  handleFolderSelect(e) {
    const files = e.target.files
    if (!files || files.length === 0) return
    const result = filterFolderFiles(files)
    e.target.value = ''

    if (result.included.length === 0) {
      Alpine.store('toast')?.show('warning', Alpine.store('i18n')?.t('folder_empty_or_all_excluded'))
      return
    }

    this.folderPreviewData = result
    this.folderPreviewOpen = true
  },

  async confirmFolderUpload() {
    if (!this.folderPreviewData || !this.folderPreviewData.included.length) return
    const filesToUpload = this.folderPreviewData.included
    this.folderPreviewOpen = false
    this.folderUploading = true
    this.folderUploadProgress = { completed: 0, failed: 0, total: filesToUpload.length }

    const chat = Alpine.store('chat')
    const currentSeq = chat._loadSeq
    let isCancelled = false
    this._folderUploadCancel = () => { isCancelled = true }

    const queueResult = await runBoundedQueue(
      filesToUpload,
      3,
      async (file) => {
        return await chat.uploadFile(file, {
          displayName: file.webkitRelativePath || file.name,
          generation: currentSeq,
        })
      },
      (progress) => { this.folderUploadProgress = progress },
      () => isCancelled
    )

    this.folderUploading = false
    this.folderPreviewData = null
    this._folderUploadCancel = null

    if (queueResult.failed > 0) {
      Alpine.store('toast')?.show(
        'warning',
        Alpine.store('i18n')?.t('folder_upload_partial')
          .replace('{0}', queueResult.completed)
          .replace('{1}', queueResult.failed)
      )
    } else if (queueResult.completed > 0) {
      Alpine.store('toast')?.show(
        'ok',
        Alpine.store('i18n')?.t('folder_upload_complete').replace('{0}', queueResult.completed)
      )
    }
  },

  cancelFolderUpload() {
    if (this._folderUploadCancel) {
      this._folderUploadCancel()
    }
    this.folderPreviewOpen = false
    this.folderPreviewData = null
  },

  selectExpert(expert) {
    this.closePlus()
    Alpine.store('experts')?.start(expert)
  },

  selectPlugin(plugin) {
    this.selectedPlugin = plugin
    this.plusView = 'plugin_action'
    this.plusQuery = ''
  },

  selectSkill(cmd) {
    const rawCmd = typeof cmd === 'string' ? cmd : (cmd.cmd || cmd.command)
    this.input = insertSkillCommand(this.input, rawCmd)
    this.closePlus()
    this.focusInput()
  },

  applyDefaultPrompt(prompt) {
    this.input = prompt || ''
    this.closePlus()
    this.focusInput()
  },

  applyPluginIntentTemplate(plugin) {
    const name = plugin.display_name || plugin.name || ''
    const tpl = (Alpine.store('i18n')?.t('chat_plus_plugin_intent_template') || '').replace('{0}', name)
    this.input = tpl
    this.closePlus()
    this.focusInput()
  },

  createAutomationRoutine() {
    this.closePlus()
    Alpine.store('nav')?.openAutomation('routine', 'create')
  },

  createAutomationWorkflow() {
    this.closePlus()
    Alpine.store('nav')?.openAutomation('workflow', 'create')
  },

  manageExtensions(section = 'plugin') {
    this.closePlus()
    Alpine.store('nav')?.navigate('plugins', { section })
  },

  focusInput() {
    this.$nextTick(() => {
      const ta = document.getElementById('input')
      if (ta) {
        ta.style.height = 'auto'
        ta.style.height = Math.min(ta.scrollHeight, 192) + 'px'
        ta.focus()
        ta.setSelectionRange(ta.value.length, ta.value.length)
      }
    })
  },

  init() {
    this.loadSkillCommands()
    this.$watch('input', v => {
      this.rows = Math.min(8, (v.match(/\n/g) || []).length + 1)
      const head = v.split(' ')[0]
      if (v.startsWith('/') && !v.includes(' ')) {
        this.slashItems = [...SLASH_COMMANDS, ...this.skillCommands].filter(c => c.cmd.startsWith(head))
        this.showSlash = this.slashItems.length > 0
        this.slashFocus = 0
        if (this.showSlash) this.showPlus = false
      } else if (v.startsWith('$') && !v.includes(' ')) {
        const q = '/' + head.slice(1)
        this.slashItems = this.skillCommands.filter(c => c.cmd.startsWith(q))
        this.showSlash = this.slashItems.length > 0
        this.slashFocus = 0
        if (this.showSlash) this.showPlus = false
      } else {
        this.showSlash = false
      }
    })
    window.addEventListener('stt-start', () => {
      this._sttBaseInput = this.input
      this._sttCurrentChunk = ''
    })
    window.addEventListener('stt-chunk', (e) => {
      this._sttCurrentChunk += (this._sttCurrentChunk ? ' ' : '') + e.detail
      this.input = (this._sttBaseInput ? this._sttBaseInput + ' ' : '') + this._sttCurrentChunk
    })
    window.addEventListener('stt-final', (e) => {
      let finalStr = e.detail.text
      if (e.detail.emotion && e.detail.emotion !== "NEUTRAL" && e.detail.emotion !== "UNKNOWN" && e.detail.emotion !== "") {
        finalStr = `[情绪: ${e.detail.emotion}] ` + finalStr
      }
      this.input = (this._sttBaseInput ? this._sttBaseInput + '\n' : '') + finalStr
    })
    // 恢复编辑：将中断的用户消息填回输入框并聚焦
    window.addEventListener('restore-input', (e) => {
      this.input = e.detail || ''
      this.rows = Math.min(8, (this.input.match(/\n/g) || []).length + 1)
      this.focusInput()
    })
  },

  async processFiles(files) {
    const chat = Alpine.store('chat')
    const currentSeq = chat._loadSeq
    for (const file of files) {
      await chat.uploadFile(file, { generation: currentSeq })
    }
  },

  handlePaste(e) {
    if (e.clipboardData && e.clipboardData.files && e.clipboardData.files.length > 0) {
      e.preventDefault()
      this.processFiles(e.clipboardData.files)
    }
  },

  handleDrop(e) {
    e.preventDefault()
    if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length > 0) {
      this.processFiles(e.dataTransfer.files)
    }
  },

  handleFileSelect(e) {
    if (e.target.files && e.target.files.length > 0) {
      this.processFiles(e.target.files)
    }
    e.target.value = '' // reset so the same file can be selected again
  },

  onKeydown(e) {
    // 加号菜单快捷关闭/返回
    if (this.showPlus) {
      if (e.key === 'Escape') {
        e.preventDefault()
        if (this.plusView !== 'main') {
          this.backPlusView()
        } else {
          this.closePlus()
        }
        return
      }
    }

    // 斜杠菜单导航
    if (this.showSlash) {
      if (e.key === 'ArrowDown') { e.preventDefault(); this.slashFocus = (this.slashFocus + 1) % this.slashItems.length; return }
      if (e.key === 'ArrowUp')   { e.preventDefault(); this.slashFocus = (this.slashFocus - 1 + this.slashItems.length) % this.slashItems.length; return }
      if (e.key === 'Tab' || e.key === 'Enter') {
        e.preventDefault()
        this.selectSlash(this.slashItems[this.slashFocus])
        return
      }
      if (e.key === 'Escape') { this.showSlash = false; return }
    }

    // 中文输入法组合中不提交
    if (e.isComposing) return

    // 提交
    if (e.key === 'Enter' && !e.shiftKey && !e.ctrlKey) {
      e.preventDefault()
      this.submit()
      return
    }
    // Ctrl+C → abort
    if (e.key === 'c' && e.ctrlKey && Alpine.store('chat').isActive) {
      e.preventDefault()
      Alpine.store('chat').interrupt('abort')
      return
    }
    // Ctrl+K → clear
    if (e.key === 'k' && e.ctrlKey) {
      e.preventDefault()
      Alpine.store('chat').clearView()
      return
    }
    // 历史导航
    if (e.key === 'ArrowUp' && !this.input) {
      e.preventDefault()
      this.input = Alpine.store('chat').historyUp(this.input)
      return
    }
    if (e.key === 'ArrowDown' && Alpine.store('chat')._historyIdx >= 0) {
      e.preventDefault()
      this.input = Alpine.store('chat').historyDown()
      return
    }
  },

  selectSlash(item) {
    // 技能命令：填入输入框等待补充参数，而不是立即提交
    if (item.skill) {
      this.input = insertSkillCommand(this.input, item.cmd)
      this.showSlash = false
      this.focusInput()
      return
    }
    const nav = Alpine.store('nav')
    switch (item.cmd) {
      case '/sessions': nav.navigate('sessions'); Alpine.store('sessions').load(); break
      case '/skills':   nav.navigate('skills');   Alpine.store('skills').load();   break
      case '/status':   nav.navigate('monitor');                                   break
      case '/context':  Alpine.store('chat').submit('/context'); break
      case '/compact':  this.sendCompact();                      break
      case '/clear':
        Alpine.store('chat').clearView()
        Alpine.store('chat').submit('/clear')
        break
      case '/help':     Alpine.store('chat').submit('/help'); break
      default: Alpine.store('toast').show('ok', `命令 ${item.cmd} 暂未实现`)
    }
    this.input = ''
    this.showSlash = false
  },

  sendCompact() {
    Alpine.store('chat').submit('/compact')
  },

  async submit() {
    if (Alpine.store('chat').isUploading || this.folderUploading) {
      Alpine.store('toast')?.show('warning', Alpine.store('i18n')?.t('folder_upload_uploading'))
      return
    }
    const v = this.input.trim()
    const hasAttachments = Alpine.store('chat').attachments.length > 0
    if (!v && !hasAttachments || Alpine.store('chat').isActive) return
    const desk = Alpine.store('workbench')
    if (desk?.active && !await desk.validate(v)) return
    const wb = desk?.active?.row.workbench
    const context = wb?.mode && !desk.active.selected && !v.startsWith('/') && wb.context
    Alpine.store('chat').submit(context ? Alpine.store('i18n').t('wb_context') + context + '\n\n' + v : v)
    this.input = ''
    this.rows = 1
  },
}))
