// The model picker's groups, as T3's (18-mobile 18.8): models grouped by
// provider under the provider's logo, only the providers the machine reports
// ready. Today the hello sends model names (all Claude); it will send
// {id, provider} per model and a per-machine provider list
// ({id, label?, ready}). Pure, tested in Node.

import { modelName } from './modelName.js'

export const PROVIDERS = {
  claude: 'Claude',
  openai: 'Codex',
  gemini: 'Gemini',
}
const ORDER = ['claude', 'openai', 'gemini']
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
 * @returns {Array<{provider: string, label: string, models: Array<{id: string, label: string}>}>}
 */
export function modelGroups(models = [], current = '', providers = null) {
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
export function currentProvider(models, current, providers = null) {
  if (current && current !== 'default') return providerOf(current)
  return modelGroups(models, current, providers)[0]?.provider ?? 'claude'
}
