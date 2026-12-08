# Trying the Single-Person Chat Pilot

> **Pilot procedure prerequisites:** This is a pilot procedure and requires the
> verified production runner wiring and the real browser checks to be completed
> before following these steps.

This guide explains how to run a **second, separate** Papaya container to try
the single-person chat pilot without touching an existing terminal-only Papaya
instance.

Use [`deploy/docker-compose.chat-pilot.yml`](../../deploy/docker-compose.chat-pilot.yml):
it creates a dedicated state volume (`papaya-chat-state`), joins the tailnet
under its own device name (`papaya-chat`), binds no host ports, and builds the
container with `INCLUDE_RUNNER=1` so pre-built `papaya-runner` binaries for
`linux/amd64`, `linux/arm64`, and `darwin/arm64` are available at
`/usr/local/share/papaya/runners` (configurable via `PAPAYA_RUNNER_BIN_DIR`).

## Pilot requirements

- `PAPAYA_CHAT=1` requires `PAPAYA_CHAT_PILOT=single-person`.
- Exactly **one** human admin may be authorized (no teammates and no `tag:`
  admins). Adding a teammate while chat is enabled is refused (`409`), and if
  settings ever contain more than one person, chat shuts off (`503`) while
  terminals keep working.
- Chat needs a **person device** (such as your phone or laptop) that is **not**
  one of the configured worker machines where agents run.

## 1. First start and Tailscale sign-in

Start the separate stack:

```sh
docker compose -f deploy/docker-compose.chat-pilot.yml up -d --build
```

Watch the logs for the Tailscale sign-in link (unless you supplied `TS_AUTHKEY`):

```sh
docker compose -f deploy/docker-compose.chat-pilot.yml logs -f papaya-chat
```

Open the printed URL in your browser to join `papaya-chat` to your tailnet.
Once joined, open `https://papaya-chat.<your-tailnet>.ts.net` (or `http://papaya-chat`
before a tailnet HTTPS certificate is issued).

At startup, the hub never prints an enrolment code; it prints only the
instruction to issue one from the hub host.

## 2. Issue a one-time enrolment code inside the container

Run the operator command inside the running container:

```sh
docker compose -f deploy/docker-compose.chat-pilot.yml exec papaya-chat papaya chat-enrol-code
```

- The command reads the state directory from the container's environment, binds
  a single-use 256-bit code to the login Papaya is signed in with (use
  `-login <login>` if running as a tagged node, and optional `-ttl 15m`),
  appends `device.enrol.code.issue` to the audit log, and prints the code only
  on your terminal.
- The code expires after 15 minutes by default and is consumed on first use.

## 3. Enrol your first device and start a session

From your personal device (phone or laptop signed in to the tailnet as that
same login, and **not** listed as a worker machine):

1. Open the chat UI on `papaya-chat`.
2. Enter a device label and the one-time code from step 2 (this calls
   `PUT /api/chat/devices/<your-node-id>` with `{"label": ..., "proof": "<code>"}`).
3. Confirm it is you to mint a 12-hour person session cookie (`HttpOnly`,
   `Secure`, `SameSite=Strict`). Sessions are held in memory, so restarting the
   hub requires confirming again.

**Recovery if you remove or lose your last device:** removing the last enrolled
device does **not** reopen first-device bootstrap, and team/machine changes
continue to require an approving session. To recover, run
`papaya chat-enrol-code` inside the container again and enrol a new device.

## 4. Adding a machine, verification, and quarantine

Once a device is enrolled, saving the machine list (`PUT /api/setup/machines`)
requires an enrolled person device with an active session.

- **Verification:** The hub records the verified endpoint identity of each
  configured machine (`node:<tailnet-node-id>` for Tailscale SSH, or
  `ssh:<host-key>@<address>` for plain SSH) on first use, after every machine
  list save, every 10 minutes, and on demand (`POST /api/chat/machines/verify`).
  Every chat connection verifies that the remote endpoint reached actually
  matches the recorded identity before any chat work is sent.
- **Quarantine:** If a machine's endpoint identity changes unexpectedly (for
  example, a hostname was reassigned to a different host or a host key
  changed), the hub **quarantines** that host before sending anything, refuses
  chat work to it, and pauses approvals install-wide (so HTTP actions that
  require an approving session are refused while paused). Inspect why the
  identity changed; if the change is expected, use the hub-host operator
  recovery below (`papaya chat-machine accept <name>`, or
  `papaya chat-machine remove <name>` if retiring the machine) to lift the
  quarantine and resume approvals.
- **After a hub restart:** Approvals start paused until every configured
  machine with a recorded identity has been re-verified. If a configured machine
  cannot be reached, approvals stay paused until it answers a later check, or
  until an operator on the hub host removes or accepts it (while approvals are
  paused, no person session can be confirmed, so HTTP actions that need an
  approving session—including saving the machine list or accepting an identity
  over HTTP—are refused).
- **Operator recovery (`papaya chat-machine`):** Run inside the hub container:

  ```sh
  docker compose -f deploy/docker-compose.chat-pilot.yml exec papaya-chat papaya chat-machine remove <name>
  docker compose -f deploy/docker-compose.chat-pilot.yml exec papaya-chat papaya chat-machine accept <name>
  ```

  `remove` takes an unreachable setup machine out of settings and team lists
  (clearing its pending/quarantine state); `accept` records whatever identity
  answers for a quarantined machine now. Each command queues a request file in
  `/var/lib/papaya/chat/operator/`. The hub applies queued requests at start-up
  or at the start of a verification pass (the periodic check, a machine save, or
  an admin's `POST /api/chat/machines/verify`), so on a running hub it can take
  up to one verification interval (**10 minutes**) unless you restart Papaya or
  trigger `/api/chat/machines/verify`. An `accept` for a machine that still does
  not answer stays queued and is retried on each pass until it succeeds or is
  superseded.
- **Confirming the audited outcome:** Once applied, the queued file in
  `/var/lib/papaya/chat/operator/` is removed, open chat pages receive an
  updated hello moving from `paused` to `confirm` (once all remaining machines
  are verified), and the hub appends an audit row to the `audit` table in
  `/var/lib/papaya/chat/papaya.db` with `actor = 'operator'`, `role = 'operator'`,
  `action` = `machine.identity.accept` or `machine.remove` (or
  `machine.operator.invalid`), `target` = `<name>`, and `outcome` = `ok` or
  `not_found`. Query the SQLite file (from a host or helper container with
  `sqlite3` mounted on `papaya-chat-state`) to verify:

  ```sql
  SELECT id, datetime(at/1000, 'unixepoch'), action, target, outcome, policy
  FROM audit
  WHERE actor = 'operator'
  ORDER BY id DESC
  LIMIT 10;
  ```
- **A deletion that waits (`papaya chat-thread forget`):** Deleting a chat
  removes it only once its machine confirms each step: the agent stopped and
  every process of it ended, the runner's state removed. While the machine
  cannot be reached (or a step is not confirmed) the chat stays in the sidebar
  as "Deleting: waiting for <machine>", keeps its account claim and is retried
  (at least every two minutes, at once when you delete it again, and at every
  start). For a machine that will not come back, an operator on the hub host
  can tell Papaya to forget the chat's runner there and delete its records:

  ```sh
  docker compose -f deploy/docker-compose.chat-pilot.yml exec papaya-chat papaya chat-thread forget <thread id>
  ```

  It is refused for a chat that is not being deleted. The request is recorded
  in the audit trail (`action = 'thread.delete.forget'`, `outcome =
  'requested'`, `actor = 'operator'`); the hub applies it at the deletion's
  next attempt and records `thread.delete.runner`/`forgotten`, then
  `thread.delete.step`/`claim_released` and `thread.delete`/`ok`. Anything
  still running for that chat on the machine is no longer tracked by Papaya:
  stop it there by hand. **Before relying on the released claim, isolate or
  retire the old account on that machine** (lock it, or stop everything it
  runs and remove its credentials): forget releases the account claim
  without any proof that the old agent stopped, so until the account is
  isolated or retired an agent of the forgotten chat may still be running
  as it, and a new chat given that account would share it. The thread id is
  the `thread_id` of the `thread.delete` audit row with `outcome =
  'started'`.

  Deleting chats is behind a switch on the hub (`PAPAYA_CHAT_DELETE`, `1` or
  `0`). While it is off, `DELETE /api/threads/{id}` answers 403 with code
  `delete_off` and the hello says `capabilities.deleteThread: false`; a
  deletion already under way still completes, and `forget` still works.

  A deletion also waits, saying so, when the machine's answer proves
  nothing: "Papaya's runner is not installed there any more" (the hub tries
  to install it again, and the deletion goes on once the runner answers),
  the runner state could not be inspected, or the runner state of a chat
  that ran an agent is gone before its stop was confirmed (someone removed
  it while the agent may still run: check the machine, then use `forget`).

## 5. Starting a thread on a machine

**Chat runs only on machines you selected for it.** A configured machine may
be logged into with someone else's account; a chat thread there would run an
agent as that person. So:

- `PAPAYA_CHAT_MACHINES` (comma-separated machine names as configured), when
  set, is the ceiling: chat never runs on a machine outside it.
- Within it, the admin's selection (`PUT /api/chat/machines` with
  `{"machines": ["name", ...]}`, from an enrolled device with an active
  session; `GET /api/chat/machines` shows it and, for each configured
  machine, `"chat": "allowed"` or `"not_allowed"`) is the list. It is saved
  in the settings file and applies at once, without a restart.
- **Default, when neither is set: no machine is allowed**, except that an
  install with exactly one configured machine allows that one (a fresh
  single-machine try-out needs no configuration). With the variable set and
  no selection saved, the variable's list is allowed.
- A thread on a machine that is not allowed is refused before anything is
  contacted (`403`, code `machine_not_allowed`). A machine taken off the list
  stops its existing threads: nothing more is sent and no agent is started
  there (the message ends undeliverable with the reason). Terminals are not
  affected. The page lists the other machines as terminal only.

What the hub does, and what the machine needs, as wired in `internal/chatwire`
(the same wiring the end-to-end tests in `test/chatflow` drive):

- **Only the configured account.** A thread runs as the SSH account
  configured for its machine in Papaya's settings (the one its terminals
  use), never as another login: a creation that names any other account
  (root included) is refused before the machine is contacted (`403`, code
  `account_not_allowed`, naming the machine). Selecting a machine for chat
  therefore selects that one account; keep it private to you (no other
  person's keys or logins on it) before you allow the machine.
- **The account.** Creating a thread resolves the account's effective uid by
  running `id -u` over a connection checked against the machine's verified
  identity, and claims that account (verified identity + uid) for you.
- **papaya-runner.** On the same checked connection the hub checks that
  `papaya-runner` is already there at this hub's version, or that it carries
  a binary for the machine's platform (`uname -s`, `uname -m`) in
  `PAPAYA_RUNNER_BIN_DIR`. If not (the directory is missing, or the platform
  is not linux/amd64, linux/arm64 or darwin/arm64) the creation is refused
  with the reason and nothing is written or claimed.
- **Where it goes on the machine.** The hub installs it at
  `$HOME/.local/share/papaya/bin/papaya-runner` (a folder of Papaya's own,
  created `700`) and keeps per-thread state under `$HOME/.local/state/papaya`.
  The install refuses an unsafe destination: no existing ancestor of that
  folder may be group- or world-writable (except a root-owned sticky
  directory), and the folders under `$HOME` must be the account's.
- **The readiness check installs the runner.** Creating a thread installs
  `papaya-runner` (if it is not already there at this hub's version; the
  install starts nothing) and asks it whether it would start the agent. The
  answer is the runner's own, the one every launch applies, so a machine the
  check accepts is one the first message can run on. A refusal leaves no
  thread (code `machine_not_ready`) and says what to fix.
- **Which agent executable it starts.** `claude` is looked for in an
  absolute path the hub gives, then on the `PATH` of a non-interactive SSH
  command, then in `~/.local/bin`, `~/bin`, `~/.claude/local`,
  `/usr/local/bin` and `/opt/homebrew/bin`. A candidate is started only if
  no other account could have replaced it: following every symlink, the file
  and every folder on the way to it must be owned by the account or root and
  not writable by group or others (a shared sticky folder such as `/tmp` is
  refused too). A normal install passes: `~/.local/bin/claude` a symlink into
  `~/.local/share/...`, a home folder of mode `750` or `755`, a root-owned
  `/usr/local/bin`. A refused candidate is skipped and named in the error with
  the fix (for example `chmod go-w <folder>`).
- **Mode.** An agent starts in its autonomous mode (`auto`) unless you choose
  another; plan mode is not offered in the pilot.
- **Every connection is checked.** Every runner operation (install, start,
  attach, stop) runs on a connection checked against the machine's recorded
  identity; one that reaches a different machine quarantines it before
  anything is sent.
- **Hub restarts and updates leave agents running.** On shutdown the hub
  stops accepting requests, closes chat sockets, and closes its thread
  manager without stopping runners; the next start re-attaches once the
  machine has been verified again.
- **Idle agents are closed.** An agent process with nothing to do (no run
  working or queued, no question or approval waiting, nothing being
  delivered) is closed after `PAPAYA_CHAT_IDLE_CLOSE` (a duration such as
  `2m` or `10m`; default `2m`; `0` never closes one), counted from the
  thread's last activity, also across a hub restart. Each idle agent holds a
  few hundred MB on its machine. The close is silent in the thread, and the
  next message starts a new process that resumes the conversation, which
  takes a few seconds longer than answering from a running one. Papaya only
  hints the runner; the runner closes the process only if nothing arrived
  since, so a reply the agent was still writing is never lost. An agent
  started by an earlier version of the hub closes ten minutes after the
  hint instead.
- **No terminal for a chat in this release.** Opening a terminal from a chat
  (`POST /api/sessions` with `{"thread": ...}`) is refused with
  `403 {"code":"linked_terminal_off"}`, and the hello frame says
  `"linkedTerminal": false` so the page hides the control. Ordinary
  terminals (machine, account, optional folder) are unchanged.
  `PAPAYA_CHAT_LINKED_TERMINAL=1` turns it on for testing only: not for
  production until the reviewer accepts it.

## 6. Turning chat off

To disable chat while keeping terminals working:

1. Set `PAPAYA_CHAT: "0"` (since 0.4.2 removing it is not enough: chat is on by default) in
   `deploy/docker-compose.chat-pilot.yml`.
2. Recreate the container:

   ```sh
   docker compose -f deploy/docker-compose.chat-pilot.yml up -d
   ```

All chat HTTP routes and `/ws/chat` are disabled immediately, existing terminal
functionality continues normally, and the SQLite chat database inside
`papaya-chat-state` is left intact on disk.
