import Alpine from 'alpinejs'
import { authHeaders, levelGe, sanitizeContent } from '../utils.js'
// ══════════════════════════════════════════════════════════════════════════
// store: nav（页面路由状态）
// ══════════════════════════════════════════════════════════════════════════
Alpine.store('nav', {
  page: 'chat',   // chat | projects | sessions | search | eval | monitor | settings | tasks | skills | plugins | automation
  revision: 0,
  automationIntent: null,

  navigate(page, options = {}) {
    this.revision++
    this.page = page
    history.pushState({}, '', page === 'chat' ? '/' : `/${page}`)
    if (page === 'settings' || page === 'chat') { Alpine.store('providers').load(); Alpine.store('modelRoles').load() }
    if (page === 'projects' || page === 'chat') Alpine.store('projects').load()
    if (page === 'skills')     Alpine.store('skills').load()
    if (page === 'plugins') {
      const plugins = Alpine.store('plugins')
      if (options.section) {
        plugins?.setSection(options.section)
      } else if (!options.preserveSection) {
        plugins?.setSection('expert')
      } else if (plugins?.section === 'expert' || plugins?.section === 'team') {
        Alpine.store('experts')?.load()
      } else {
        plugins?.load()
      }
    }
    if (page === 'automation') {
      Alpine.store('cron').load()
    }
    Alpine.store('approvals').setFast(page === 'automation')
    if (page === 'chat') {
      Alpine.store('elicitations').startPolling()
      const chat = Alpine.store('chat')
      // 仅在会话已绑定专家时按需拉取专家元数据展示问候，通用空会话不主动全量拉取
      if (chat?.expertBinding) Alpine.store('experts')?.load()
    } else {
      Alpine.store('elicitations').stopPolling()
    }
    // logs 由浮动抽屉控制，不受 nav 干预
  },

  openAutomation(tab = 'routine', action = '') {
    this.automationIntent = { tab, action, timestamp: Date.now() }
    this.navigate('automation')
    window.dispatchEvent(new CustomEvent('open-automation-intent', { detail: this.automationIntent }))
  },
})
