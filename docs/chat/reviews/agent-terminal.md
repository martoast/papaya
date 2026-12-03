# Agent commands and the linked terminal

**Recommendation.** Let the agent keep running commands through its own command tool and existing permission checks. Show those commands and their output beside the person's linked terminal. Let the person take over with an explicit copy or manual paste. This gives the owner one place to see installation work and intervene, while the agent and the person retain separate input channels.

## First version

- **Open a human terminal from the chat.** On desktop, the chat and shell sit side by side. On a phone, switch between Chat and Terminal without losing scroll position, an active approval, or terminal state. The terminal opens on the chat's verified machine and effective OS account, owned by the same person, in the chat's current folder. An existing terminal keeps its own working directory even if the chat's folder later changes. Show its actual folder when available, or say it is unknown.
- **Show agent command output in a labelled, read-only view.** Display the command, working directory, approval state, running or exited status, and output already available from the tool. Clearly distinguish that view from the interactive shell. If the adapter only supplies output on completion, show that fact. The agent gets only the output from its own tool call. The hub does not feed it the person's terminal screen, scrollback, input, clipboard, or terminal environment.
- **Offer “Copy command” or “Open terminal.”** Copy exact text from a visible command with the working directory beside it. The human can inspect it, choose where to paste, and press Enter. No automatic paste, submission, prompt response, or input replay. If a human takes over while the agent is running a command, offer to stop the agent run first. Copying does not claim the agent ran it or that it succeeded.
- **Keep ownership explicit.** Label Agent command, Approval by the person, and Your terminal separately. The chat timeline records the agent operation and its outcome. Human keystrokes and terminal output stay in the human terminal's existing retention boundary. A human can deliberately share a selected excerpt through chat after inspecting it. Papaya does not claim to detect credentials reliably in an excerpt.

The existing agent tool inherits the thread's effective permission mode. Use the most autonomous mode that needs no extra confirmation for the initial chat, with full access available only through the existing explicit authority path. A terminal link grants no additional agent capability in any mode.

## Wider version — A dedicated agent execution shell

Build this only if the command tool and transcript leave a real workflow blocked. Prefer a separate, clearly labelled shell created for an agent operation, under the same verified account and bound to the specific thread, run, process instance and terminal generation. For ordinary commands, keep the direct, one-shot execution tool. Use an interactive shell only where the task actually needs one and the caller has granted it explicitly.

| Capability | Rule |
|---|---|
| Read the person's terminal | No passive access. A human can share selected output explicitly. Consider a future scoped capture only for the dedicated operation shell, with visible opt-in, bounded output and expiry. Treat output as untrusted data, including instructions printed by a program. |
| Propose a command for one-tap execution | Show exact command, verified machine/account, folder, scope and any elevation needed. One tap authorizes that operation in a fresh, known execution context. Route through the existing approval and command path. The button never injects into the existing human shell. |
| Automatically run commands | Use the existing command tool policy first. A later dedicated shell may accept structured operations under a short-lived, revocable grant scoped to an exact run and purpose. Supervised operations need approval for each new action. Auto may admit actions already allowed by the adapter's policy. Full access still grants no permission to read or write the person's shell, answer credentials, or invoke a different execution identity. |
| Enter arbitrary text in the human shell | Keep unavailable. Foreground program, input focus, hidden prompts and owner intent cannot be inferred safely from the screen, and a queued keystroke can arrive after any of them changes. |

### Authorization and audit

Use T4 only after the hub can bind the tool call to the actual runner, thread and process. Derive ownership and target from that binding. An operation needing consent creates a normal pending request with the exact action to display and a process and generation binding. Only the authorized person session can decide it. The agent's proposal cannot grant approval to itself.

Commit the decision, audit record and operation intent together. At dequeue recheck current policy, the principal and session where required, the verified endpoint and effective UID, process and terminal generation, and any operation deadline. Hold the authorization fence through handoff. If the target or state changed, cancel and show why. A handoff with no confirmation remains unknown until reconciled. It is never automatically replayed. A scoped interactive grant ends on turn exit, loss of the verified input boundary, detach, expiry or revocation. Resume requires fresh authority.

Attribute proposals and executions to the agent and any approval to the person who gave it. Audit who, operation ID, target identity, scope, decision, time and outcome. Keep secrets and unredacted terminal input out of the audit log. Render terminal output as data and apply existing retention and redaction controls where the output is stored.

### Prompts, takeover and stop

A password, passphrase, sudo authentication prompt, or full-screen program belongs to the human. Never capture, store or forward the response to the agent. Do not rely on prompt text or echo detection for this boundary. If a dedicated operation could become interactive unexpectedly, pause or terminate the agent input path, show “Needs your input,” and let the person take over. Hand back control only through a new explicit operation once the context is known. Escape sequences and text emitted by the program do not change Papaya's grants.

Show an always-available Stop control for the agent operation, alongside a clear indicator of who controls the shell. Stop fences further agent input immediately and targets the operation's process; acceptance and confirmed exit have distinct states. Human takeover also fences input before enabling the human control. The person can close the linked terminal without killing a chat run, and stop the chat run without killing an unrelated shell.

## Evidence required before widening

On an actual instance, prove the linked tab opens against the same verified machine, effective account, owner and folder on desktop and phone. Show a command with an approval, a command refused without authority, and human takeover while output is streaming. Before any interactive agent use, add coverage for expired or revoked approvals with a queued operation, target replacement, attach replay without duplicate input, simultaneous takeover, a password prompt and a full-screen app. The real terminal must receive zero agent input in the last two cases. Show that revocation on a multi-person instance also blocks new terminal access and that reclaiming the account waits for confirmed stops.

Same account for the same owner is compatible with T3. It is an ownership rule rather than a sandbox: local programs running under that UID may already have access to the account's files and processes. Terminal linking must not expose a transport or secret to another owner. Anyone requiring isolation from the agent needs a different OS account or stronger isolation. [T3 and T4](../12-review-resolutions.md#L550-L589) · [T6](../12-review-resolutions.md#L436-L443) · [T7 dequeue](../12-review-resolutions.md#L660-L677) · [Cutover direction](../16-cutover.md#L228-L239)
