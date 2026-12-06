// Pure view model for the unified Machines page (merges tailnet machines from
// GET /api/setup with approving devices from GET /api/chat/devices). Tested in Node.

import { defaultLabel } from './api.js'

export function osIcon(os) {
  const o = (os || '').toLowerCase()
  if (o.includes('mac') || o.includes('darwin')) return '🍎'
  if (o.includes('linux')) return '🐧'
  if (o.includes('windows')) return '🪟'
  if (o.includes('ios') || o.includes('android')) return '📱'
  return '🖥️'
}

export function osLabel(os) {
  const o = (os || '').toLowerCase()
  if (o === 'macos' || o === 'darwin') return 'Mac'
  if (o === 'linux') return 'Linux'
  if (o === 'windows') return 'Windows'
  if (o === 'ios') return 'iPhone / iPad'
  if (o === 'android') return 'Android'
  return os || 'Device'
}

/**
 * Plain-word summary for the "This device" block at the top of Machines.
 * @param {{self?: {nodeId?: string, enrolled?: boolean, worker?: boolean}|null, devices?: object[], setupSelf?: string, ua?: string}} opts
 */
export function selfSummary({ self = null, devices = [], setupSelf = '', ua } = {}) {
  const list = Array.isArray(devices) ? devices : []
  const mine = self?.nodeId ? list.find((d) => d.nodeId === self.nodeId) : null
  const name = mine?.label || setupSelf || defaultLabel(ua)
  if (!self || !self.nodeId) {
    return { name, status: '', canApprove: false, canEnrol: false, isWorker: false, enrolled: false, device: mine || null }
  }
  if (self.worker) {
    return {
      name,
      status: "Runs agents · can't approve (by design)",
      canApprove: false,
      canEnrol: false,
      isWorker: true,
      enrolled: false,
      device: mine || null,
    }
  }
  if (self.enrolled) {
    return {
      name,
      status: 'Enrolled — can approve',
      canApprove: true,
      canEnrol: false,
      isWorker: false,
      enrolled: true,
      device: mine || null,
    }
  }
  return {
    name,
    status: "Not enrolled — can't approve yet",
    canApprove: false,
    canEnrol: true,
    isWorker: false,
    enrolled: false,
    device: null,
  }
}

/**
 * Merges tailnet machines (GET /api/setup) and enrolled approving devices
 * (GET /api/chat/devices) into one unified list. Every machine that runs agents
 * shows "Runs agents · can't approve (by design)" and never offers enrolment.
 *
 * @param {{setupMachines?: object[], picks?: Map<string, {user: string, method?: string}>|null, devices?: object[], self?: {nodeId?: string, enrolled?: boolean, worker?: boolean}|null, setupSelf?: string}} opts
 */
export function buildMachineRows({ setupMachines = [], picks = null, devices = [], self = null, setupSelf = '' } = {}) {
  const machines = Array.isArray(setupMachines) ? setupMachines : []
  const devs = Array.isArray(devices) ? devices : []
  const matchedDeviceIds = new Set()
  const rows = []

  const findDeviceForMachine = (m) => {
    const low = String(m.name || '').toLowerCase()
    const byLabel = devs.find((d) => !matchedDeviceIds.has(d.nodeId) && String(d.label || '').toLowerCase() === low)
    if (byLabel) {
      matchedDeviceIds.add(byLabel.nodeId)
      return byLabel
    }
    return null
  }

  for (const m of machines) {
    const pick = picks ? picks.get(m.name) : null
    const selected = picks ? picks.has(m.name) : !!m.selected
    const user = pick ? pick.user : (m.user || '')
    const method = pick?.method || m.method || ''
    const isSelf = !!(setupSelf && m.name && setupSelf.toLowerCase() === m.name.toLowerCase())
    const dev = selected ? null : findDeviceForMachine(m)
    const runsAgents = selected
    const workerBlocked = runsAgents || (isSelf && !!self?.worker)
    const enrolled = !workerBlocked && (!!dev || (isSelf && !!self?.enrolled))
    let roleText = 'Not running agents'
    if (workerBlocked) roleText = "Runs agents · can't approve (by design)"
    else if (enrolled) roleText = 'Approves'

    rows.push({
      key: `m:${m.name}`,
      kind: 'machine',
      name: m.name,
      fqdn: m.fqdn || '',
      os: m.os || '',
      online: !!m.online,
      tailscaleSSH: !!m.tailscaleSSH,
      selected,
      user,
      method,
      ready: !!m.ready,
      isNew: !!m.new,
      runsAgents,
      workerBlocked,
      enrolled,
      canEnrolInline: isSelf && !workerBlocked && !enrolled && !!self?.nodeId,
      device: dev,
      isSelf,
      roleText,
    })
  }

  // Append enrolled approving devices (phones, tablets, laptops) not already listed as tailnet machines.
  for (const d of devs) {
    if (matchedDeviceIds.has(d.nodeId)) continue
    const isSelf = !!(self?.nodeId && d.nodeId === self.nodeId)
    rows.push({
      key: `d:${d.nodeId}`,
      kind: 'device',
      name: d.label || d.nodeId,
      fqdn: '',
      os: '',
      online: null,
      tailscaleSSH: false,
      selected: false,
      user: '',
      method: '',
      ready: false,
      isNew: false,
      runsAgents: false,
      workerBlocked: false,
      enrolled: true,
      canEnrolInline: false,
      device: d,
      isSelf,
      roleText: 'Approves',
    })
  }

  return rows
}
