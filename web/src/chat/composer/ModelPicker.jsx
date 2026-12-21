// Unified model + effort popover across all providers of a machine (item 5 of
// briefs/t3-model-selector-report.md). Left rail picks the provider account,
// search filters across all providers, main list picks the model, and a docked
// effort column sits beside it. Selecting a model on another provider emits
// {agent, account, model, effort} so Composer sends thread.set for a mid-chat
// handoff and NewThread creates the chat on that provider directly.

import { useEffect, useMemo, useRef, useState } from 'preact/hooks'
import { agentProvider, effortLabel, resolveCatalogModel } from './modelGroups.js'
import { modelName } from './modelName.js'
import { UsageBars, UsageMeter } from '../usage/UsageBars.jsx'
import { limitsFor, noUsageWhy, summarize, usageKey } from '../usage/usage.js'

function ProviderIcon({ provider = 'claude', size = 15 }) {
  if (provider === 'openai')
    return (
      <svg class="chat-provider-mark" data-provider="openai" width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true">
        <path d="M12 3.5 19.4 7.75v8.5L12 20.5l-7.4-4.25v-8.5z" />
        <path d="M12 3.5v8.5l7.4 4.25M12 12l-7.4 4.25" />
      </svg>
    )
  if (provider === 'gemini')
    return (
      <svg class="chat-provider-mark" data-provider="gemini" width={size} height={size} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
        <path d="M12 2c.6 5.2 4.8 9.4 10 10-5.2.6-9.4 4.8-10 10-.6-5.2-4.8-9.4-10-10 5.2-.6 9.4-4.8 10-10z" />
      </svg>
    )
  return (
    <svg class="chat-provider-mark chat-pick-sparkle" data-provider="claude" width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
      <path d="M12 3v18M3 12h18M5.6 5.6l12.8 12.8M18.4 5.6L5.6 18.4" />
    </svg>
  )
}

function ChevronDown() {
  return (
    <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="m6 9 6 6 6-6" />
    </svg>
  )
}

function findActiveInstance(instances, agent, account) {
  if (!instances.length) return null
  const exact = instances.find((i) => i.driver === agent && i.account === (account || ''))
  if (exact) return exact
  const byDriver = instances.find((i) => i.driver === agent)
  if (byDriver) return byDriver
  return instances[0]
}

function resolveModelObj(inst, model, effort = '') {
  const { match, inferredEffort } = resolveCatalogModel(inst, model, effort)
  if (match) return { modelObj: match, inferredEffort }
  const fallback = inst?.models?.find((m) => m.isDefault) || inst?.models?.[0] || null
  return { modelObj: fallback, inferredEffort: '' }
}

function effectiveEffort(modelObj, currentEffort) {
  const efforts = Array.isArray(modelObj?.efforts) ? modelObj.efforts : []
  if (!efforts.length) return ''
  if (currentEffort && efforts.includes(currentEffort)) return currentEffort
  return modelObj.defaultEffort || efforts[0] || ''
}

export function ModelPicker({
  instances = [],
  agent = 'claude',
  account = '',
  // Every account's usage limits (caps.usage) and the machine the chat runs
  // on, for the machine sign-in's key: shown per account, as T3 Code does.
  usage = null,
  machine = '',
  model = '',
  effort = '',
  switchPending = false,
  disabled = false,
  placement = 'top',
  onOpen = null,
  onSelect = () => {},
  keepFocus = undefined,
  triggerRef = null,
  toggleRef = null,
}) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState('')
  const [railKey, setRailKey] = useState('')
  const wrapRef = useRef(null)
  const searchRef = useRef(null)
  const btnRef = useRef(null)

  const activeInst = useMemo(() => findActiveInstance(instances, agent, account), [instances, agent, account])
  const { modelObj: activeModelObj, inferredEffort } = useMemo(
    () => resolveModelObj(activeInst, model, effort),
    [activeInst, model, effort],
  )
  const shownEffort = useMemo(() => effectiveEffort(activeModelObj, effort || inferredEffort), [activeModelObj, effort, inferredEffort])
  const activeProvider = activeInst?.provider || agentProvider(agent)
  const multiAccount = useMemo(
    () => !!activeInst && instances.filter((i) => i.driver === activeInst.driver).length > 1,
    [instances, activeInst],
  )
  const shownAccount = multiAccount ? activeInst?.accountLabel || '' : ''
  const pillLabel =
    model && model !== 'default'
      ? activeModelObj?.id === model
        ? activeModelObj.label
        : activeProvider === 'claude' && /^claude-/i.test(model)
          ? modelName(model)
          : activeModelObj
            ? activeModelObj.label
            : modelName(model)
      : activeModelObj?.label || 'Default'

  // Sync the rail to the active provider when the popover opens.
  useEffect(() => {
    if (!open) return
    setRailKey(activeInst?.key || instances[0]?.key || '')
    setSearch('')
    onOpen?.()
    requestAnimationFrame(() => searchRef.current?.focus({ preventScroll: true }))
  }, [open])

  useEffect(() => {
    if (toggleRef) {
      toggleRef.current = () => {
        if (!disabled) setOpen((o) => !o)
      }
    }
  }, [toggleRef, disabled])

  // Close on click outside or Escape (window capture so it intercepts before host sheet listeners).
  useEffect(() => {
    if (!open) return
    const onDocDown = (e) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target)) setOpen(false)
    }
    const onWinKey = (e) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        e.stopImmediatePropagation?.()
        setOpen(false)
        ;(triggerRef?.current || btnRef.current)?.focus?.({ preventScroll: true })
      }
    }
    document.addEventListener('pointerdown', onDocDown, true)
    window.addEventListener('keydown', onWinKey, true)
    return () => {
      document.removeEventListener('pointerdown', onDocDown, true)
      window.removeEventListener('keydown', onWinKey, true)
    }
  }, [open])

  const selectedRail = instances.find((i) => i.key === railKey) || activeInst || instances[0] || null
  const usageOf = (inst) => (inst ? summarize(limitsFor(usage, usageKey(inst, machine))) : null)
  const railUsage = usageOf(selectedRail)
  const q = search.trim().toLowerCase()

  const searchResults = useMemo(() => {
    if (!q) return null
    const out = []
    for (const inst of instances) {
      const hits = (inst.models || []).filter(
        (m) => m.label.toLowerCase().includes(q) || m.id.toLowerCase().includes(q) || inst.label.toLowerCase().includes(q),
      )
      if (hits.length) out.push({ inst, models: hits })
    }
    return out
  }, [q, instances])

  const effortTargetModel = useMemo(() => {
    if (selectedRail && activeInst && selectedRail.key === activeInst.key) return activeModelObj
    return resolveModelObj(selectedRail, '').modelObj
  }, [selectedRail, activeInst, activeModelObj])

  const effortTargetOptions = Array.isArray(effortTargetModel?.efforts) ? effortTargetModel.efforts : []
  const effortTargetValue =
    selectedRail && activeInst && selectedRail.key === activeInst.key
      ? shownEffort
      : effectiveEffort(effortTargetModel, '')

  const pickModel = (inst, m) => {
    if (!inst || !m) return
    const nextEff = effectiveEffort(m, inst.driver === agent && inst.account === (account || '') ? effort : '')
    Promise.resolve(
      onSelect({
        agent: inst.driver,
        account: inst.account,
        model: m.id,
        effort: nextEff,
      }),
    ).then((ok) => ok === false && setOpen(false))
    setRailKey(inst.key)
    if (!m.efforts?.length) setOpen(false)
  }

  const pickEffort = (inst, m, ef) => {
    if (!inst || !m) return
    onSelect({
      agent: inst.driver,
      account: inst.account,
      model: m.id,
      effort: ef,
    })
    setOpen(false)
  }

  return (
    <div class="chat-mp-wrap" ref={wrapRef} data-placement={placement}>
      <button
        type="button"
        ref={(el) => {
          btnRef.current = el
          if (triggerRef) triggerRef.current = el
        }}
        class="chat-mp-pill chat-pick-model"
        aria-haspopup="dialog"
        aria-expanded={open ? 'true' : 'false'}
        aria-label={`Model: ${pillLabel}${shownAccount ? `, ${shownAccount}` : ''}${shownEffort ? `, effort ${effortLabel(shownEffort)}` : ''}`}
        data-tip="Model"
        data-tip-key="model"
        disabled={disabled}
        onPointerDown={keepFocus}
        onClick={() => setOpen((o) => !o)}
      >
        <ProviderIcon provider={activeProvider} size={14} />
        {switchPending ? (
          <span class="chat-mp-switch-badge" title="Switches on next message" aria-label="Pending switch">
            ⇄
          </span>
        ) : null}
        <span class="chat-mp-pill-label">{pillLabel}</span>
        {shownAccount ? <span class="chat-mp-pill-acct">· {shownAccount}</span> : null}
        {shownEffort ? <span class="chat-mp-pill-effort">· {effortLabel(shownEffort)}</span> : null}
        <ChevronDown />
      </button>

      {open ? (
        <div class={`chat-mp-popover chat-mp-popover-${placement}`} role="dialog" aria-label="Choose model and effort">
          <div class="chat-mp-rail" role="tablist" aria-label="Providers">
            {instances.map((inst) => {
              const isSelected = selectedRail?.key === inst.key
              const isCurrent = activeInst?.key === inst.key
              return (
                <button
                  key={inst.key}
                  type="button"
                  role="tab"
                  aria-selected={isSelected ? 'true' : 'false'}
                  class={`chat-mp-rail-btn${isSelected ? ' is-selected' : ''}${isCurrent ? ' is-current' : ''}${inst.ready === false ? ' is-unready' : ''}`}
                  title={inst.ready === false && inst.reason ? `${inst.label} — ${inst.reason}` : inst.label}
                  onClick={() => {
                    setRailKey(inst.key)
                    setSearch('')
                  }}
                >
                  <ProviderIcon provider={inst.provider} size={16} />
                  <span class="chat-mp-rail-name">{inst.shortLabel}</span>
                  <UsageMeter summary={usageOf(inst)} />
                  {usageOf(inst)?.headline ? null : <span class="chat-mp-rail-nousage">{inst.ready === false ? 'Sign in' : 'No usage'}</span>}
                </button>
              )
            })}
          </div>

          <div class="chat-mp-main">
            <div class="chat-mp-search-wrap">
              <input
                ref={searchRef}
                type="search"
                class="chat-mp-search"
                value={search}
                placeholder="Search models…"
                aria-label="Search models"
                onInput={(e) => setSearch(e.currentTarget.value)}
              />
            </div>

            <div class="chat-mp-body">
              <div class="chat-mp-list" role="listbox" aria-label="Models">
                {searchResults ? (
                  searchResults.length > 0 ? (
                    searchResults.map(({ inst, models }) => (
                      <div key={inst.key} class="chat-mp-group">
                        <div class="chat-mp-group-head">
                          <ProviderIcon provider={inst.provider} size={13} />
                          <span>{inst.label}</span>
                        </div>
                        {models.map((m) => {
                          const isCur = activeInst?.key === inst.key && activeModelObj?.id === m.id
                          return (
                            <button
                              key={`${inst.key}:${m.id}`}
                              type="button"
                              role="option"
                              aria-selected={isCur ? 'true' : 'false'}
                              class={`chat-mp-row${isCur ? ' is-active' : ''}${m.unavailable ? ' is-unavailable' : ''}`}
                              disabled={inst.ready === false}
                              onClick={() => pickModel(inst, m)}
                            >
                              <span class="chat-mp-row-label">{m.label}</span>
                              {isCur ? <span class="chat-mp-check" aria-hidden="true">✓</span> : null}
                            </button>
                          )
                        })}
                      </div>
                    ))
                  ) : (
                    <p class="chat-mp-empty">No models match “{search.trim()}”.</p>
                  )
                ) : selectedRail ? (
                  <>
                    <div class="chat-mp-group-head">
                      <span>{selectedRail.label}</span>
                      {selectedRail.ready === false && selectedRail.reason ? (
                        <span class="chat-mp-status">{selectedRail.reason}</span>
                      ) : null}
                    </div>
                    {railUsage ? (
                      <div class="chat-mp-usage">
                        <UsageBars summary={railUsage} />
                      </div>
                    ) : (
                      // No usage to show: say why rather than show nothing
                      // (Alex, 2026-12-14: Gemini showed no quota).
                      <p class="chat-mp-usage chat-usage-note">{noUsageWhy(selectedRail, machine)}</p>
                    )}
                    {selectedRail.models.length > 0 ? (
                      selectedRail.models.map((m) => {
                        const isCur = activeInst?.key === selectedRail.key && activeModelObj?.id === m.id
                        return (
                          <button
                            key={m.id}
                            type="button"
                            role="option"
                            aria-selected={isCur ? 'true' : 'false'}
                            class={`chat-mp-row${isCur ? ' is-active' : ''}${m.unavailable ? ' is-unavailable' : ''}`}
                            disabled={selectedRail.ready === false}
                            onClick={() => pickModel(selectedRail, m)}
                          >
                            <span class="chat-mp-row-label">{m.label}</span>
                            {isCur ? <span class="chat-mp-check" aria-hidden="true">✓</span> : null}
                          </button>
                        )
                      })
                    ) : (
                      <p class="chat-mp-empty">
                        {selectedRail.ready === false && selectedRail.reason
                          ? selectedRail.reason
                          : 'No models reported yet.'}
                      </p>
                    )}
                  </>
                ) : (
                  <p class="chat-mp-empty">No providers available.</p>
                )}
              </div>

              {!searchResults && effortTargetOptions.length > 0 ? (
                <div class="chat-mp-efforts" role="radiogroup" aria-label="Effort">
                  <div class="chat-mp-efforts-head">Effort</div>
                  {effortTargetOptions.map((ef) => {
                    const isOn = ef === effortTargetValue
                    return (
                      <button
                        key={ef}
                        type="button"
                        role="radio"
                        aria-checked={isOn ? 'true' : 'false'}
                        class={`chat-mp-effort-btn${isOn ? ' is-active' : ''}`}
                        disabled={selectedRail?.ready === false}
                        onClick={() => pickEffort(selectedRail, effortTargetModel, ef)}
                      >
                        <span>{effortLabel(ef)}</span>
                        {isOn ? <span class="chat-mp-check" aria-hidden="true">✓</span> : null}
                      </button>
                    )
                  })}
                </div>
              ) : null}
            </div>
          </div>
        </div>
      ) : null}
    </div>
  )
}

