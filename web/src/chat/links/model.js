// The small decisions of Settings > Linked Papayas, without a page: what a
// link's status says, and what is wrong with an address, a short name or an
// owner before the hub is asked (the hub checks them again).

/** A link's status as a badge: its words and its tone. */
export function statusBadge(status) {
  switch (status) {
    case 'active':
      return { text: 'Active', tone: 'ok' }
    case 'waiting':
      return { text: 'Waiting for the other side', tone: 'wait' }
    case 'identity':
      return { text: 'Another node answers', tone: 'err' }
    case 'unreachable':
      return { text: 'Unreachable', tone: 'err' }
  }
  return { text: 'Unknown', tone: 'wait' }
}

/**
 * The address as the hub keeps it (https://host, lower case), or '' when it
 * is not the other Papaya's full tailnet name over HTTPS.
 */
export function normalizeUrl(raw) {
  let s = String(raw ?? '').trim()
  if (!s) return ''
  if (!s.includes('://')) s = `https://${s}`
  let u
  try {
    u = new URL(s)
  } catch {
    return ''
  }
  if (u.protocol !== 'https:' || u.username || u.password || u.search || u.hash || (u.pathname && u.pathname !== '/')) return ''
  const host = u.hostname.toLowerCase().replace(/\.$/, '')
  if (!/^[a-z0-9.-]+$/.test(host) || !host.endsWith('.ts.net') || host.split('.').length < 4) return ''
  return `https://${host}${u.port && u.port !== '443' ? `:${u.port}` : ''}`
}

/** The short name a link gets when none is given: the first label of its host. */
export function defaultLabel(url) {
  const n = normalizeUrl(url)
  if (!n) return ''
  return new URL(n).hostname.split('.')[0].slice(0, 32)
}

export const LABEL_RE = /^[a-z0-9][a-z0-9-]{0,31}$/

/** What is wrong with a new link's fields, or '' when nothing is. */
export function linkProblem({ url, label = '', owner }, self = {}) {
  const n = normalizeUrl(url)
  if (!n) return 'The address is the other Papaya’s full tailnet name, like https://papaya.tail1234.ts.net.'
  if (self.url && n === normalizeUrl(self.url)) return 'That is this Papaya’s own address.'
  const l = String(label).trim().toLowerCase()
  if (l && !LABEL_RE.test(l)) return 'A short name is 1 to 32 lower-case letters, digits or “-”.'
  const o = String(owner ?? '').trim()
  if (!o || /\s/.test(o) || o.startsWith('tag:') || o.length > 200) return 'The owner is the other Papaya’s tailnet login, like someone@example.com.'
  return ''
}

/** How agents name an agent of that Papaya. */
export const agentAddress = (label) => `name@${label}`
