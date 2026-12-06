// Words for which agent answered (docs/chat/19-providers.md 19.8): the
// provider a thread was handed to, and the mark on each answer once a thread
// has had more than one. Pure, so it is tested in Node.

import { modelName } from '../composer/modelName.js'

const PROVIDER = { claude: 'claude', codex: 'openai', gemini: 'gemini', antigravity: 'gemini' }
const WORD = { claude: 'Claude', codex: 'GPT', gemini: 'Gemini', antigravity: 'Gemini' }

const cap = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : '')

/** The provider whose mark an agent kind wears: claude, openai or gemini. */
export const providerOf = (agent) => PROVIDER[agent] || 'claude'

/** An agent kind in a word: codex → "GPT". */
export const agentWord = (agent) => WORD[agent] || cap(String(agent || '')) || 'the agent'

/** A model id said shortly: claude-opus-5-5 → "Opus 5.5", gpt-6-astra → "GPT-6 Astra". */
export function modelWord(model) {
  const id = String(model || '')
  if (!id || id === 'default') return ''
  if (id.startsWith('claude-')) return modelName(id)
  const g = /^gpt-([\d.]+)(?:-(.+))?$/.exec(id)
  if (g) return `GPT-${g[1]}${g[2] ? ` ${g[2].split('-').map(cap).join(' ')}` : ''}`
  const m = /^gemini-(.+)$/.exec(id)
  if (m) return `Gemini ${m[1].split('-').map(cap).join(' ')}`
  return id
}

/**
 * An agent with its model, as one name: "Claude · Opus 5.5", "GPT-6 Astra".
 * The model alone when it already names the provider.
 * @param {{agent?: string, model?: string}} end
 */
export function agentName(end) {
  const word = agentWord(end?.agent)
  const model = modelWord(end?.model)
  if (!model) return word
  if (model.toLowerCase().startsWith(word.toLowerCase())) return model
  return `${word} · ${model}`
}
