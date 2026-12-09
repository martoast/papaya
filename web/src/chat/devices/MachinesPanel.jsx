// Unified Settings > Machines page: combines tailnet machines (Runs agents:
// terminals + chat, SSH user, test) and approving devices (This device block
// with enrol / Confirm it is you / Clear saved chats, plus rename/remove).

import { useEffect, useRef, useState } from 'preact/hooks'
import { needsHttps, HTTPS_WORDS } from './api.js'
import { ConfirmStep, EnrolForm, DeviceRow } from './DevicesPanel.jsx'
import { buildMachineRows, osIcon, osLabel, selfSummary } from './machines.js'
import { PushSection } from './PushSection.jsx'

const when = (ms) => (ms ? new Date(ms).toLocaleDateString([], { year: 'numeric', month: 'short', day: 'numeric' }) : '')

/**
 * @param {{
 *   devicesApi: ReturnType<import('./api.js').createDevicesApi>,
 *   setupApi?: { setup?: () => Promise<object>, saveMachines?: (list: object[]) => Promise<object>, testMachine?: (body: object) => Promise<object>, seenMachines?: () => Promise<void> }|null,
 *   onClose: () => void,
 *   onClearCache?: (() => Promise<void>|void)|null,
 *   onConnectSetup?: ((st: object) => void)|null,
 *   focusThisDevice?: boolean,
 *   win?: object,
 * }} props
 */
export function MachinesPanel({
  devicesApi,
  setupApi = null,
  onClose,
  onClearCache = null,
  onConnectSetup = null,
  focusThisDevice = false,
  win = globalThis,
}) {
  const secure = !needsHttps(win)
  const [devState, setDevState] = useState({ phase: 'loading', devices: [], self: null, error: '' })
  const [setupState, setSetupState] = useState({ phase: setupApi ? 'loading' : 'none', data: null, error: '' })
  const [picks, setPicks] = useState(() => new Map())
  const [dirty, setDirty] = useState(false)
  const [saving, setSaving] = useState(false)
  const [saveErr, setSaveErr] = useState('')
  const [testResults, setTestResults] = useState(() => new Map())
  const [justEnrolled, setJustEnrolled] = useState(false)
  const [cleared, setCleared] = useState(false)

  const heading = useRef(null)
  const thisDeviceRef = useRef(null)

  const loadDevices = async () => {
    if (!devicesApi) {
      setDevState({ phase: 'none', devices: [], self: null, error: '' })
      return
    }
    try {
      const data = await devicesApi.list()
      setDevState({ phase: 'ready', devices: Array.isArray(data?.devices) ? data.devices : [], self: data?.self ?? null, error: '' })
    } catch (err) {
      if (err?.status === 404) {
        setDevState({ phase: 'none', devices: [], self: null, error: '' })
      } else {
        setDevState({ phase: 'error', devices: [], self: null, error: err?.message || 'Could not load devices.', temporary: !!err?.temporary })
      }
    }
  }

  const loadSetup = async () => {
    if (!setupApi?.setup) {
      setSetupState({ phase: 'none', data: null, error: '' })
      return
    }
    try {
      const data = await setupApi.setup()
      const nextPicks = new Map()
      for (const m of data?.machines || []) {
        if (m.selected) nextPicks.set(m.name, { user: m.user || '', method: m.method || '' })
      }
      setPicks(nextPicks)
      setDirty(false)
      setSetupState({ phase: 'ready', data, error: '' })
      setupApi.seenMachines?.().catch?.(() => {})
    } catch (err) {
      // Non-admin team members get 403 on /api/setup: still show "This device" cleanly.
      if (err?.status === 403 || err?.status === 404) {
        setSetupState({ phase: 'none', data: null, error: '' })
      } else {
        setSetupState({ phase: 'error', data: null, error: err?.message || 'Could not load machines.' })
      }
    }
  }

  useEffect(() => {
    loadDevices()
    loadSetup()
    if (focusThisDevice) {
      requestAnimationFrame(() => {
        thisDeviceRef.current?.scrollIntoView?.({ block: 'start' })
        thisDeviceRef.current?.focus?.({ preventScroll: true })
      })
    } else {
      heading.current?.focus({ preventScroll: true })
    }
  }, [])

  const toggleMachine = (m) => {
    setPicks((prev) => {
      const next = new Map(prev)
      if (next.has(m.name)) {
        next.delete(m.name)
      } else {
        const fallbackUser = [...next.values()].map((p) => p.user).filter(Boolean).pop() || setupState.data?.lastUser || ''
        next.set(m.name, { user: m.user || fallbackUser, method: m.method || (m.tailscaleSSH ? 'tailscale' : 'key') })
      }
      return next
    })
    setDirty(true)
    setSaveErr('')
  }

  const setMachineUser = (name, user) => {
    setPicks((prev) => {
      const cur = prev.get(name)
      if (!cur) return prev
      const next = new Map(prev)
      next.set(name, { ...cur, user })
      return next
    })
    setDirty(true)
    setSaveErr('')
  }

  const testMachine = async (m) => {
    if (!setupApi?.testMachine) return
    const p = picks.get(m.name)
    const user = p?.user || m.user || ''
    if (!user) {
      setTestResults((prev) => new Map(prev).set(m.name, { status: 'err', message: 'Enter an SSH username first.' }))
      return
    }
    setTestResults((prev) => new Map(prev).set(m.name, { status: 'testing', message: 'Testing…' }))
    try {
      const res = await setupApi.testMachine({ host: m.name, user, method: p?.method || m.method || '' })
      if (res?.ok) {
        setTestResults((prev) => new Map(prev).set(m.name, { status: 'ok', message: `Connected as ${user}` }))
      } else {
        setTestResults((prev) => new Map(prev).set(m.name, { status: 'err', message: res?.message || 'Connection test failed.' }))
      }
    } catch (err) {
      setTestResults((prev) => new Map(prev).set(m.name, { status: 'err', message: err?.message || 'Connection test failed.' }))
    }
  }

  const saveMachines = async (andConnect = false) => {
    if (!setupApi?.saveMachines || !setupState.data || saving) return
    setSaving(true)
    setSaveErr('')
    try {
      const payload = (setupState.data.machines || [])
        .filter((m) => picks.has(m.name))
        .map((m) => {
          const p = picks.get(m.name)
          return { name: m.name, fqdn: m.fqdn, os: m.os, user: p.user || '', method: p.method || m.method || '' }
        })
      await setupApi.saveMachines(payload)
      setDirty(false)
      await loadSetup()
      if (andConnect && onConnectSetup) {
        const fresh = await setupApi.setup()
        onClose()
        onConnectSetup(fresh)
      }
    } catch (err) {
      setSaveErr(err?.message || 'Could not save machines.')
    } finally {
      setSaving(false)
    }
  }

  const clearCache = async () => {
    if (!onClearCache) return
    await onClearCache()
    setCleared(true)
  }

  const self = devState.self
  const hasDevices = devState.phase === 'ready'
  const selfInfo = selfSummary({ self, devices: devState.devices, setupSelf: setupState.data?.self || '', ua: win?.navigator?.userAgent })
  const rows = buildMachineRows({
    setupMachines: setupState.data?.machines || [],
    picks: setupState.phase === 'ready' ? picks : null,
    devices: devState.devices,
    self,
    setupSelf: setupState.data?.self || '',
  })

  return (
    <div class="lg-sheet dev-sheet mach-sheet" role="dialog" aria-modal="true" aria-labelledby="mach-title">
      <div class="dev-head">
        <h2 id="mach-title" class="lg-sheet-title" tabIndex={-1} ref={heading}>
          Machines
        </h2>
        <button type="button" class="lg-pill-btn dev-btn" onClick={onClose}>
          Close
        </button>
      </div>

      {/* Top block: This device */}
      <section id="mach-this-device" class="dev-section mach-self" aria-labelledby="mach-self-title" tabIndex={-1} ref={thisDeviceRef}>
        <div class="mach-self-head">
          <h3 id="mach-self-title" class="dev-section-title">
            This device
          </h3>
          <span class="dev-row-name">{selfInfo.name}</span>
        </div>

        {hasDevices && !secure ? (
          <p class="dev-warn" role="alert">
            {HTTPS_WORDS}
          </p>
        ) : null}

        {devState.phase === 'loading' ? <p class="dev-hint">Checking approval status…</p> : null}
        {devState.phase === 'error' ? (
          <p class="dev-error" role="alert">
            {devState.error}{' '}
            {devState.temporary ? (
              <button type="button" class="lg-pill-btn dev-btn" onClick={loadDevices}>
                Try again
              </button>
            ) : null}
          </p>
        ) : null}

        {hasDevices ? (
          selfInfo.isWorker ? (
            <p class="dev-note">
              <strong>Runs agents</strong> · can&apos;t approve (by design). Open Papaya on a phone or laptop that doesn&apos;t run agents to approve.
            </p>
          ) : selfInfo.enrolled ? (
            <>
              <p class="dev-note">
                {justEnrolled ? (
                  <>
                    Enrolled as <strong>{selfInfo.name}</strong>. Next: Confirm it is you.
                  </>
                ) : (
                  <>
                    Approves as <strong>{selfInfo.name}</strong>
                    {selfInfo.device?.enrolledAt ? ` · since ${when(selfInfo.device.enrolledAt)}` : ''}.
                  </>
                )}
              </p>
              <ConfirmStep api={devicesApi} secure={secure} />
            </>
          ) : (
            <>
              <p class="dev-note">Not enrolled — can&apos;t approve agent requests yet.</p>
              <EnrolForm
                api={devicesApi}
                self={self}
                secure={secure}
                onEnrolled={() => {
                  setJustEnrolled(true)
                  loadDevices()
                }}
              />
            </>
          )
        ) : null}

        {onClearCache ? (
          <div class="mach-cache-row">
            <button type="button" class="lg-pill-btn dev-btn" data-act="clear-cache" onClick={clearCache}>
              Clear saved chats on this device
            </button>
            {cleared ? (
              <span class="dev-ok" role="status">
                Saved chats cleared on this device.
              </span>
            ) : null}
          </div>
        ) : null}
      </section>

      {/* Phone notifications for this browser (Web Push) */}
      <PushSection win={win} />

      {/* Unified list: every machine on the tailnet + enrolled approving devices */}
      <section class="dev-section" aria-labelledby="mach-list-title">
        <div class="mach-list-head">
          <h3 id="mach-list-title" class="dev-section-title">
            On your tailnet{setupState.data?.owner ? ` · ${setupState.data.owner}` : ''}
          </h3>
          {setupState.phase === 'ready' && onConnectSetup ? (
            <button type="button" class="lg-pill-btn dev-btn" onClick={() => saveMachines(true)} disabled={saving}>
              Connect machines…
            </button>
          ) : null}
        </div>

        {setupState.phase === 'loading' ? <p class="dev-hint">Loading machines…</p> : null}
        {setupState.phase === 'error' ? (
          <p class="dev-error" role="alert">
            {setupState.error}
          </p>
        ) : null}

        {rows.length > 0 ? (
          <ul class="dev-list">
            {rows.map((row) => {
              // Pure enrolled device row (phone/laptop not in setupMachines): reuse DeviceRow directly.
              if (row.kind === 'device' && row.device) {
                return <DeviceRow key={row.key} api={devicesApi} device={row.device} self={self ?? {}} onChanged={loadDevices} />
              }
              const tr = testResults.get(row.name)
              return (
                <li key={row.key} class="dev-row mach-row" data-machine={row.name}>
                  <div class="dev-row-main">
                    {setupState.phase === 'ready' ? (
                      <label class="mach-toggle" title="Runs agents (terminals and chat)">
                        <input type="checkbox" checked={row.selected} onChange={() => toggleMachine(row)} />
                        <span class="mach-os" aria-hidden="true">
                          {osIcon(row.os)}
                        </span>
                        <span class="dev-row-name">{row.name}</span>
                      </label>
                    ) : (
                      <span class="dev-row-name">
                        <span class="mach-os" aria-hidden="true">
                          {osIcon(row.os)}
                        </span>{' '}
                        {row.name}
                      </span>
                    )}
                    {row.isSelf ? <span class="dev-tag">this device</span> : null}
                    {row.isNew ? <span class="dev-tag">new</span> : null}
                    <span class="dev-row-meta">
                      {row.os ? `${osLabel(row.os)} · ` : ''}
                      {row.online ? 'online' : 'offline'}
                      {row.tailscaleSSH ? ' · Tailscale SSH' : ''}
                    </span>
                  </div>

                  <div class="mach-role-line">
                    <span class={row.runsAgents ? 'mach-role mach-role-worker' : row.enrolled ? 'mach-role mach-role-approver' : 'mach-role'}>
                      {row.roleText}
                    </span>
                    {row.runsAgents && row.ready ? <span class="dev-ok"> · Ready</span> : null}
                    {row.enrolled && row.device?.enrolledAt ? (
                      <span class="dev-row-meta">
                        {' '}
                        · enrolled{row.device.enrolledBy ? ` by ${row.device.enrolledBy}` : ''} on {when(row.device.enrolledAt)}
                      </span>
                    ) : null}
                  </div>

                  {row.runsAgents && setupState.phase === 'ready' ? (
                    <div class="mach-ssh-row">
                      <label class="dev-label" for={`mach-user-${row.name}`}>
                        SSH user
                      </label>
                      <input
                        id={`mach-user-${row.name}`}
                        class="lg-field dev-input mach-user-input"
                        value={row.user}
                        placeholder="e.g. alex"
                        autocomplete="off"
                        autocapitalize="off"
                        spellcheck={false}
                        onInput={(e) => setMachineUser(row.name, e.currentTarget.value)}
                      />
                      <button
                        type="button"
                        class="lg-pill-btn dev-btn"
                        disabled={tr?.status === 'testing'}
                        onClick={() => testMachine(row)}
                      >
                        {tr?.status === 'testing' ? 'Testing…' : 'Test'}
                      </button>
                      {tr && tr.status !== 'testing' ? (
                        <span class={tr.status === 'ok' ? 'dev-ok' : 'dev-error'} role="status">
                          {tr.message}
                        </span>
                      ) : null}
                    </div>
                  ) : null}

                  {row.device && hasDevices ? (
                    <ul class="dev-list mach-sub-device">
                      <DeviceRow api={devicesApi} device={row.device} self={self ?? {}} onChanged={loadDevices} />
                    </ul>
                  ) : null}
                </li>
              )
            })}
          </ul>
        ) : setupState.phase !== 'loading' && devState.phase !== 'loading' ? (
          <p class="dev-hint">No machines on your tailnet yet.</p>
        ) : null}

        {saveErr ? (
          <p class="dev-error" role="alert">
            {saveErr}
          </p>
        ) : null}

        {dirty && setupState.phase === 'ready' ? (
          <div class="mach-foot">
            <button type="button" class="lg-pill-btn lg-pill-primary dev-btn" disabled={saving} onClick={() => saveMachines(false)}>
              {saving ? 'Saving…' : 'Save changes'}
            </button>
          </div>
        ) : null}
      </section>
    </div>
  )
}
