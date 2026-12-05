// The model picker's groups, as T3's (18-mobile 18.8): models grouped by
// provider under the provider's logo, only the providers the machine reports
// ready. Today the hello sends model names (all Claude); it will send
// {id, provider} per model and a per-machine provider list
// ({id, label?, ready}). Pure, tested in Node.

import { modelName } from './modelName.js'

export const PROVIDERS = {
  claude: 'Claude',
  openai: 'GPT',
  gemini: 'Gemini',
}
const ORDER = ['claude', 'openai', 'gemini']

// The provider a chat's agent speaks for: a chat's agent is fixed when it is
// created, so its picker offers that provider's models only.
const AGENT_PROVIDER = { claude: 'claude', codex: 'openai', gemini: 'gemini' }
export const agentProvider = (agent) => AGENT_PROVIDER[agent] || 'claude'

// Models offered when the machine does not report a provider's own list (it
// reports Claude's today). The ones each CLI lists as visible (Codex's
// models_cache, `agy models`), 2026-12-05. Until the drivers report theirs.
export const KNOWN_MODELS = {
  openai: [
    { id: 'gpt-6.2-sol', label: 'GPT-6.2 Sol' },
    { id: 'gpt-6.2-astra', label: 'GPT-6.2 Astra' },
    { id: 'gpt-6.1-terra', label: 'GPT-6.1 Terra' },
    { id: 'gpt-6.1-sol', label: 'GPT-6.1 Sol' },
    { id: 'gpt-6-astra', label: 'GPT-6 Astra' },
    { id: 'gpt-6-sol', label: 'GPT-6 Sol' },
    { id: 'gpt-6-luna', label: 'GPT-6 Luna' },
    { id: 'gpt-5.6-luna', label: 'GPT-5.6 Luna' },
  ],
  gemini: [
    { id: 'gemini-4-neon-medium', label: 'Gemini 4 Neon' },
    { id: 'gemini-4-neon-high', label: 'Gemini 4 Neon (High)' },
    { id: 'gemini-4-carbon-medium', label: 'Gemini 4 Carbon' },
    { id: 'gemini-4-carbon-high', label: 'Gemini 4 Carbon (High)' },
    { id: 'gemini-4-hydrogen-medium', label: 'Gemini 4 Hydrogen' },
    { id: 'gemini-4-hydrogen-high', label: 'Gemini 4 Hydrogen (High)' },
  ],
}
const cap = (s) => s.charAt(0).toUpperCase() + s.slice(1)

/** The provider a model belongs to, from its own field or its name. */
export function providerOf(m) {
  if (m && typeof m === 'object' && typeof m.provider === 'string' && m.provider) return m.provider
  const id = String((m && typeof m === 'object' ? m.id : m) || '').toLowerCase()
  if (/^(gpt|o\d|codex|openai)/.test(id)) return 'openai'
  if (/^gemini/.test(id)) return 'gemini'
  return 'claude'
}

/** A model's id and its label in the picker. */
function entry(m) {
  const id = String(m && typeof m === 'object' ? m.id : m)
  const given = m && typeof m === 'object' && typeof m.label === 'string' ? m.label : ''
  const label = given || (/^claude-|^gpt-|^gemini-/.test(id) ? modelName(id) : cap(id))
  return { id, label, provider: providerOf(m) }
}

/**
 * @param {Array<string|{id: string, provider?: string, label?: string}>} models  the hello's models
 * @param {string} current  the thread's model ('' = default)
 * @param {Array<{id: string, label?: string, ready?: boolean}>|null} providers  the machine's providers, when the hub sends them
 * @param {string} [agent]  the chat's agent (claude | codex | gemini): only its provider's group, its known models
 *   when the machine reports none of them
 * @returns {Array<{provider: string, label: string, models: Array<{id: string, label: string}>}>}
 */
export function modelGroups(models = [], current = '', providers = null, agent = '') {
  if (agent && agentProvider(agent) !== 'claude') {
    const p = agentProvider(agent)
    const reported = (Array.isArray(models) ? models : []).map(entry).filter((e) => e.provider === p && e.id !== 'default')
    const list = (reported.length ? reported : KNOWN_MODELS[p] || []).map((m) => ({ id: m.id, label: m.label }))
    if (current && current !== 'default' && !list.some((m) => m.id === current)) list.push({ id: current, label: entry(current).label })
    return [{ provider: p, label: PROVIDERS[p], models: list }]
  }
  const ready = Array.isArray(providers) ? new Set(providers.filter((p) => p && p.ready !== false).map((p) => p.id)) : null
  const names = Object.fromEntries((Array.isArray(providers) ? providers : []).filter((p) => p?.label).map((p) => [p.id, p.label]))
  const byProvider = new Map()
  const add = (e) => {
    if (ready && !ready.has(e.provider)) return
    if (!byProvider.has(e.provider)) byProvider.set(e.provider, [])
    const list = byProvider.get(e.provider)
    if (!list.some((x) => x.id === e.id)) list.push({ id: e.id, label: e.label })
  }
  for (const m of Array.isArray(models) ? models : []) {
    const e = entry(m)
    if (e.id && e.id !== 'default') add(e)
  }
  // The thread's own model is always offered, in its provider's group.
  if (current && current !== 'default') {
    const e = entry(current)
    if (!ready || ready.has(e.provider)) add(e)
  }
  const keys = [...byProvider.keys()].sort((a, b) => (ORDER.indexOf(a) + 1 || 99) - (ORDER.indexOf(b) + 1 || 99) || a.localeCompare(b))
  if (!keys.length) keys.push('claude')
  return keys.map((p) => ({ provider: p, label: names[p] || PROVIDERS[p] || cap(p), models: byProvider.get(p) ?? [] }))
}

/** The provider the composer's pill shows the mark of: the current model's, else the first group's. */
export function currentProvider(models, current, providers = null, agent = '') {
  if (agent && agentProvider(agent) !== 'claude') return agentProvider(agent)
  if (current && current !== 'default') return providerOf(current)
  return modelGroups(models, current, providers)[0]?.provider ?? 'claude'
}
