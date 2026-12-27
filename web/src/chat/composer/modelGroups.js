// The model picker's groups (items 3-4 of briefs/t3-model-selector-report.md):
// reads discovered providers per machine from caps.providers (pushed in hello
// and the `providers` frame). No static KNOWN_MODELS fallback: not-ready
// providers are shown with their reason, and a thread's own model that
// disappears from the catalog is kept marked Unavailable. Pure, tested in Node.

import { modelName } from './modelName.js'

export const PROVIDERS = {
  claude: 'Claude',
  openai: 'GPT',
  gemini: 'Gemini',
}
const ORDER = ['claude', 'openai', 'gemini']

const AGENT_PROVIDER = { claude: 'claude', codex: 'openai', gemini: 'gemini', antigravity: 'gemini' }
const PROVIDER_AGENT = { claude: 'claude', openai: 'codex', gemini: 'gemini' }
export const agentProvider = (agent) => AGENT_PROVIDER[agent] || 'claude'
export const providerAgent = (provider) => PROVIDER_AGENT[provider] || 'claude'

const EFFORT_LABELS = {
  none: 'None',
  minimal: 'Minimal',
  low: 'Low',
  medium: 'Medium',
  high: 'High',
  xhigh: 'Extra high',
  max: 'Max',
}
export const effortLabel = (ef) => (ef ? EFFORT_LABELS[ef] || cap(ef) : '')

const STATE_REASONS = {
  sign_in: 'Sign in',
  not_installed: 'Not installed',
  update_needed: 'Update needed',
  unreachable: 'Unreachable',
  unknown: 'Unavailable',
}

const cap = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : '')

/** The provider a model belongs to, from its own field or its name. */
export function providerOf(m) {
  if (m && typeof m === 'object' && typeof m.provider === 'string' && m.provider) return m.provider
  const id = String((m && typeof m === 'object' ? m.id : m) || '').toLowerCase()
  if (/^(gpt|o\d|codex|openai)/.test(id)) return 'openai'
  if (/^gemini/.test(id)) return 'gemini'
  return 'claude'
}

/** A model's id, label, provider, and optional effort metadata. */
function entry(m, forcedProvider = '') {
  const obj = m && typeof m === 'object'
  const id = String(obj ? m.id : m)
  const given = obj && typeof m.label === 'string' ? m.label : ''
  const label = given || (/^claude-|^gpt-|^gemini-/.test(id) ? modelName(id) : cap(id))
  const out = { id, label, provider: forcedProvider || providerOf(m) }
  if (obj && Array.isArray(m.efforts) && m.efforts.length) out.efforts = [...m.efforts]
  if (obj && typeof m.defaultEffort === 'string' && m.defaultEffort) out.defaultEffort = m.defaultEffort
  if (obj && m.isDefault) out.isDefault = true
  return out
}

function normalizeProvider(p) {
  const provider = p.driver ? agentProvider(p.driver) : (p.id || 'claude')
  const state = typeof p.state === 'string' ? p.state : (p.ready === false ? 'unknown' : 'ready')
  const ready = p.ready !== undefined ? p.ready !== false : state === 'ready'
  const reason = ready ? '' : (p.message || STATE_REASONS[state] || 'Unavailable')
  const label = p.label || PROVIDERS[provider] || cap(provider)
  const models = Array.isArray(p.models)
    ? p.models.map((m) => entry(m, provider)).filter((e) => e.id && e.id !== 'default')
    : []
  return { provider, label, ready, state, reason, models, machine: p.machine || '' }
}

const EFFORT_SUFFIXES = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max']

/**
 * Matches a thread's stored model ID against a provider instance's catalog:
 *  - exact id match;
 *  - Claude full version IDs (e.g. "claude-sonnet-5-5") -> family alias ("sonnet");
 *  - Gemini raw effort-suffixed IDs (e.g. "gemini-4-neon-high") -> folded base
 *    model ("gemini-4-neon") + inferredEffort ("high").
 */
export function resolveCatalogModel(inst, model = '', _effort = '') {
  const list = Array.isArray(inst?.models) ? inst.models : []
  if (!model || model === 'default') {
    return { match: list.find((m) => m.isDefault) || list[0] || null, inferredEffort: '' }
  }
  const exact = list.find((m) => m.id === model)
  if (exact) return { match: exact, inferredEffort: '' }

  const prov = inst?.provider || providerOf(model)
  if (prov === 'claude') {
    const m = String(model).match(/^claude-(?:[0-9.-]+-)?(opus|sonnet|haiku|fable)(?:[-@].*)?$/i)
    if (m) {
      const alias = m[1].toLowerCase()
      const found = list.find((x) => x.id.toLowerCase() === alias)
      if (found) return { match: found, inferredEffort: '' }
    }
  }
  if (prov === 'gemini') {
    const low = String(model).toLowerCase()
    for (const ef of EFFORT_SUFFIXES) {
      const suf = `-${ef}`
      if (low.endsWith(suf) && model.length > suf.length) {
        const base = model.slice(0, -suf.length)
        const found = list.find((x) => x.id === base)
        if (found) return { match: found, inferredEffort: ef }
      }
    }
  }
  return { match: null, inferredEffort: '' }
}

/**
 * @param {Array<string|{id: string, provider?: string, label?: string}>} models  fallback models (thread.models or hello.models)
 * @param {string} current  the thread's model ('' = default)
 * @param {Array<object>|null} providers  caps.providers (per-machine discovered providers)
 * @param {string} [agent]  the chat's agent (claude | codex | gemini)
 * @param {string} [machine]  the chat's machine name, to filter per-machine caps.providers
 * @returns {Array<{provider: string, label: string, ready?: boolean, state?: string, reason?: string, models: Array<{id: string, label: string, efforts?: string[], defaultEffort?: string, unavailable?: boolean}>}>}
 */
export function modelGroups(models = [], current = '', providers = null, agent = '', machine = '') {
  const wantProvider = agent ? agentProvider(agent) : ''

  // Hub-discovered per-machine providers (objects with `driver` and/or `models`).
  if (Array.isArray(providers) && providers.length && providers.some((p) => p && (p.driver || Array.isArray(p.models)))) {
    const filtered = providers
      .filter((p) => p && (!machine || !p.machine || p.machine === machine))
      .map(normalizeProvider)
      .filter((p) => !wantProvider || p.provider === wantProvider)

    if (filtered.length) {
      // Deduplicate by provider (preferring ready / with models).
      const byProv = new Map()
      for (const p of filtered) {
        const prev = byProv.get(p.provider)
        if (!prev || (!prev.ready && p.ready) || (!prev.models.length && p.models.length)) {
          byProv.set(p.provider, { ...p, models: p.models.map(({ provider: _, ...m }) => m) })
        }
      }
      // Merge any thread-reported models for that provider if discovery had none yet.
      for (const m of Array.isArray(models) ? models : []) {
        const e = entry(m)
        if (!e.id || e.id === 'default') continue
        const g = byProv.get(e.provider)
        if (g && !g.models.some((x) => x.id === e.id)) {
          const { provider: _, ...rest } = e
          g.models.push(rest)
        }
      }
      // Keep the thread's own model, marked Unavailable if it disappeared from the catalog.
      if (current && current !== 'default') {
        const cur = entry(current, wantProvider || providerOf(current))
        const g = byProv.get(cur.provider)
        if (g && !resolveCatalogModel(g, cur.id).match) {
          g.models.push({ id: cur.id, label: `${cur.label} (Unavailable)`, unavailable: true })
        }
      }
      const keys = [...byProv.keys()].sort((a, b) => (ORDER.indexOf(a) + 1 || 99) - (ORDER.indexOf(b) + 1 || 99) || a.localeCompare(b))
      return keys.map((k) => byProv.get(k))
    }
  }

  // Fallback when caps.providers is not yet present (or simple {id, label, ready} form).
  if (wantProvider && wantProvider !== 'claude') {
    const reported = (Array.isArray(models) ? models : []).map(entry).filter((e) => e.provider === wantProvider && e.id !== 'default')
    const list = reported.map(({ provider: _, ...m }) => m)
    if (current && current !== 'default' && !list.some((m) => m.id === current)) {
      list.push({ id: current, label: `${entry(current, wantProvider).label} (Unavailable)`, unavailable: true })
    }
    return [{ provider: wantProvider, label: PROVIDERS[wantProvider], ready: true, models: list }]
  }

  const ready = Array.isArray(providers) ? new Set(providers.filter((p) => p && p.ready !== false).map((p) => p.id)) : null
  const names = Object.fromEntries((Array.isArray(providers) ? providers : []).filter((p) => p?.label).map((p) => [p.id, p.label]))
  const byProvider = new Map()
  const add = (e) => {
    if (ready && !ready.has(e.provider)) return
    if (!byProvider.has(e.provider)) byProvider.set(e.provider, [])
    const list = byProvider.get(e.provider)
    if (!list.some((x) => x.id === e.id)) {
      const { provider: _, ...rest } = e
      list.push(rest)
    }
  }
  for (const m of Array.isArray(models) ? models : []) {
    const e = entry(m)
    if (e.id && e.id !== 'default') add(e)
  }
  if (current && current !== 'default') {
    const e = entry(current)
    if (!ready || ready.has(e.provider)) add(e)
  }
  const keys = [...byProvider.keys()].sort((a, b) => (ORDER.indexOf(a) + 1 || 99) - (ORDER.indexOf(b) + 1 || 99) || a.localeCompare(b))
  if (!keys.length) keys.push('claude')
  return keys.map((p) => ({ provider: p, label: names[p] || PROVIDERS[p] || cap(p), models: byProvider.get(p) ?? [] }))
}

/** The provider the composer's pill shows the mark of: the current model's, else the first group's. */
export function currentProvider(models, current, providers = null, agent = '', machine = '') {
  if (agent && agentProvider(agent) !== 'claude') return agentProvider(agent)
  if (current && current !== 'default') return providerOf(current)
  return modelGroups(models, current, providers, agent, machine)[0]?.provider ?? 'claude'
}

/**
 * Returns the effort options and effective value for the selected model.
 * A stored effort the new model lacks falls back to the model's defaultEffort.
 */
export function modelEfforts(groups = [], currentModel = '', currentEffort = '') {
  let chosen = null
  for (const g of Array.isArray(groups) ? groups : []) {
    for (const m of g?.models ?? []) {
      if (currentModel && currentModel !== 'default' && m.id === currentModel) {
        chosen = m
        break
      }
      if (!chosen && m.isDefault) chosen = m
    }
  }
  if (!chosen) chosen = groups?.[0]?.models?.[0] || null
  const efforts = Array.isArray(chosen?.efforts) ? chosen.efforts : []
  const defaultEffort = chosen?.defaultEffort || ''
  if (!efforts.length) return { efforts: [], value: currentEffort || '', defaultEffort: '' }
  const value = currentEffort && efforts.includes(currentEffort) ? currentEffort : defaultEffort
  return { efforts, value, defaultEffort }
}

/** Whether a hub vault account is usable on a given machine. */
export function accountAllowedOnMachine(acct, machine = '') {
  if (!acct || acct.state === 'needs_sign_in' || !acct.id) return false
  if (!machine) return true
  if (acct.allMachines) return true
  return Array.isArray(acct.machines) && acct.machines.includes(machine)
}

/**
 * Builds the full list of provider instances for one machine across ALL
 * providers (Claude, Codex/GPT, Gemini), expanding signed-in hub accounts
 * into distinct instances so picking any model carries {agent, account, model, effort}.
 */
export function providerInstances({
  providers = null,
  accounts = [],
  machine = '',
  fallbackModels = [],
  currentModel = '',
  currentAgent = '',
  currentAccount = '',
} = {}) {
  const allGroups = modelGroups(fallbackModels, '', providers, '', machine)
  const accts = Array.isArray(accounts) ? accounts : []
  const rawProvs = Array.isArray(providers)
    ? providers.filter((p) => p && (!machine || !p.machine || p.machine === machine))
    : []
  const instances = []

  for (const g of allGroups) {
    const driver = providerAgent(g.provider)
    const shortLabel = PROVIDERS[g.provider] || g.label || cap(g.provider)

    if (driver === 'claude') {
      // Collect per-account Claude entries from caps.providers (enriched by hub)
      // and/or GET /api/chat/accounts, deduplicated by account id.
      const hubEntries = []
      const seenAcct = new Set()
      for (const p of rawProvs) {
        if (p.driver === 'claude' && typeof p.account === 'string' && p.account.startsWith('hub:')) {
          seenAcct.add(p.account)
          const np = normalizeProvider(p)
          const aLabel = p.label || 'Claude'
          hubEntries.push({
            key: `claude:${p.account}`,
            driver: 'claude',
            provider: 'claude',
            account: p.account,
            label: aLabel,
            shortLabel: aLabel,
            accountLabel: aLabel,
            ready: np.ready,
            state: np.state,
            reason: np.reason,
            models: (np.models.length ? np.models : g.models).map((m) => ({ ...m })),
          })
        }
      }
      for (const a of accts) {
        if (a.driver !== 'claude' || !accountAllowedOnMachine(a, machine)) continue
        const acctRef = `hub:${a.id}`
        if (seenAcct.has(acctRef)) continue
        seenAcct.add(acctRef)
        const aLabel = a.label || 'Claude'
        hubEntries.push({
          key: `claude:${acctRef}`,
          driver: 'claude',
          provider: 'claude',
          account: acctRef,
          label: aLabel,
          shortLabel: aLabel,
          accountLabel: aLabel,
          ready: g.ready !== false,
          state: g.state || (g.ready === false ? 'unknown' : 'ready'),
          reason: g.reason || '',
          models: g.models.map((m) => ({ ...m })),
        })
      }
      if (hubEntries.length > 0) {
        instances.push(...hubEntries)
      } else {
        instances.push({
          key: 'claude',
          driver: 'claude',
          provider: 'claude',
          account: '',
          label: g.label || shortLabel,
          shortLabel,
          accountLabel: '',
          ready: g.ready !== false,
          state: g.state || (g.ready === false ? 'unknown' : 'ready'),
          reason: g.reason || '',
          models: g.models.map((m) => ({ ...m })),
        })
      }
      continue
    }

    const matching = accts.filter((a) => a.driver === driver && accountAllowedOnMachine(a, machine))
    if (matching.length > 0) {
      for (const a of matching) {
        const acctRef = `hub:${a.id}`
        const lbl = matching.length > 1 || a.label ? `${shortLabel} · ${a.label || shortLabel}` : shortLabel
        instances.push({
          key: `${driver}:${acctRef}`,
          driver,
          provider: g.provider,
          account: acctRef,
          label: lbl,
          shortLabel: matching.length > 1 ? (a.label || shortLabel) : shortLabel,
          accountLabel: a.label || shortLabel,
          ready: g.ready !== false,
          state: g.state || (g.ready === false ? 'unknown' : 'ready'),
          reason: g.reason || '',
          models: g.models.map((m) => ({ ...m })),
        })
      }
    } else {
      instances.push({
        key: driver,
        driver,
        provider: g.provider,
        account: '',
        label: g.label || shortLabel,
        shortLabel,
        accountLabel: '',
        ready: g.ready !== false,
        state: g.state || (g.ready === false ? 'unknown' : 'ready'),
        reason: g.reason || '',
        models: g.models.map((m) => ({ ...m })),
      })
    }
  }

  // Keep the thread's current model if it disappeared from its instance's catalog.
  // Mark it Unavailable only when hub discovery actually reported providers.
  const hasDiscovered = Array.isArray(providers) && providers.some((p) => p && (p.driver || Array.isArray(p.models)))
  if (currentModel && currentModel !== 'default') {
    const curDriver = currentAgent || providerAgent(providerOf(currentModel))
    let target = instances.find((inst) => inst.driver === curDriver && inst.account === (currentAccount || ''))
    if (!target) target = instances.find((inst) => inst.driver === curDriver)
    if (target && !resolveCatalogModel(target, currentModel).match) {
      const cur = entry(currentModel, target.provider)
      target.models.push(
        hasDiscovered
          ? { id: cur.id, label: `${cur.label} (Unavailable)`, unavailable: true }
          : { id: cur.id, label: cur.label },
      )
    }
  }

  return instances
}
