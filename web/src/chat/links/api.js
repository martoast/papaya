// Settings > Linked Papayas (internal/httpapi/federation.go): GET, POST
// /api/federation/links, PATCH and DELETE /api/federation/links/{id}. Every
// refusal is {error, code?}; the page shows the hub's own words.

import { DeviceError, refusalWords } from '../devices/api.js'

async function call(fetchImpl, method, url, body) {
  let res
  try {
    res = await fetchImpl(url, {
      method,
      credentials: 'same-origin',
      headers: body ? { 'Content-Type': 'application/json', Accept: 'application/json' } : { Accept: 'application/json' },
      ...(body ? { body: JSON.stringify(body) } : {}),
    })
  } catch {
    throw new DeviceError(0, '', 'Papaya could not be reached.')
  }
  let data = null
  if (res.status !== 204) {
    try {
      data = await res.json()
    } catch {
      data = null
    }
  }
  if (!res.ok) {
    const code = typeof data?.code === 'string' ? data.code : ''
    const said = typeof data?.error === 'string' ? data.error.trim() : ''
    const words = said || (res.status >= 500 ? `Papaya could not do it now (${res.status}).` : refusalWords(code))
    throw new DeviceError(res.status, code, words)
  }
  return data
}

/** The hub has no linked Papayas (federation off, or not this person's to see): the item is not shown. */
export const linksHidden = (err) => (err?.status === 404 && err?.code === 'federation_off') || err?.status === 403

/** @param {typeof fetch} [fetchImpl] */
export function createLinksApi(fetchImpl = (...a) => globalThis.fetch(...a)) {
  const link = (id) => `/api/federation/links/${encodeURIComponent(id)}`
  return {
    /** {available, self: {url, owner}, links: [Link]}; each link's status is checked now. */
    list: () => call(fetchImpl, 'GET', '/api/federation/links'),
    /** The new Link, with its status. */
    add: ({ url, label = '', owner, reachTeam = false }) => call(fetchImpl, 'POST', '/api/federation/links', { url, label, owner, reachTeam }),
    /** The Link, with its status. */
    setReachTeam: (id, reachTeam) => call(fetchImpl, 'PATCH', link(id), { reachTeam }),
    remove: (id) => call(fetchImpl, 'DELETE', link(id)),
  }
}
