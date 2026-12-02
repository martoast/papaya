// Where this device stands on approving (hello capabilities.approval), and
// the one next step there is: "Confirm it is you" when the device is eligible
// but has no person session; otherwise the words, and no action.

import { useEffect, useReducer } from 'preact/hooks'

export const APPROVE_ELSEWHERE = 'Approve from your phone or another enrolled device'
export const APPROVALS_PAUSED = 'Approvals are paused until an admin verifies a machine'

function useSession(session) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => session?.subscribe(bump), [session])
  return session?.state ?? { phase: 'idle', reason: '' }
}

/** Nothing when approving is possible here; otherwise the words, and the action when there is one. */
export function ApprovalGate({ approval, session, compact = false }) {
  const st = useSession(session)
  if (approval === 'here') return null
  if (approval === 'confirm') {
    const busy = st.phase === 'confirming' || st.phase === 'reconnecting'
    const refused = st.phase === 'refused'
    const failed = st.phase === 'failed'
    return (
      <span class={compact ? 'chat-gate chat-gate-compact' : 'chat-gate'}>
        <button type="button" class="chat-btn chat-btn-primary chat-confirm" disabled={busy || refused} onClick={() => session?.confirm()}>
          {busy ? 'Confirming…' : failed ? 'Try again' : 'Confirm it is you'}
        </button>
        {refused || failed ? (
          <span class="chat-req-error" role="alert">
            {st.reason}
          </span>
        ) : compact ? null : (
          <span class="chat-meta">to approve from this device</span>
        )}
      </span>
    )
  }
  if (approval === 'enrol') {
    // This device is not enrolled but could be, and the caller may enrol it.
    return (
      <span class={compact ? 'chat-gate chat-gate-compact' : 'chat-gate'}>
        <button type="button" class="chat-btn chat-btn-primary chat-enrol" onClick={() => document.dispatchEvent(new CustomEvent('papaya:open-devices'))}>
          Enrol this device
        </button>
        {compact ? null : <span class="chat-meta">to approve from it</span>}
      </span>
    )
  }
  if (compact) return null
  return <p class="chat-meta chat-req-elsewhere">{approval === 'paused' ? APPROVALS_PAUSED : APPROVE_ELSEWHERE}</p>
}
