# Recorded Claude Code sessions

Real exchanges with `claude` 2.1.334 (model haiku) over
`--output-format stream-json --input-format stream-json`, recorded on
2026-12-01 for docs/chat/02-protocols.md section 2.1b. One JSON object per
line: `{"dir": "in" | "out", "line": <the object>}`; `in` is what the host
wrote to the agent's stdin, `out` is what the agent wrote.

Scrubbed: the account, installed commands, skills, plugins and MCP servers,
memory and socket paths, and home paths (now /home/dev). Message shapes and
order are untouched.

| File | Scenario |
|---|---|
| 01-plain-tool | A read-only command (`ls`) that needs no approval, then the answer |
| 02-approve | Resume; `touch` asks permission; allowed |
| 03-deny | The same request denied |
| 04-interrupt | `sleep 40` interrupted, then another turn in the same process |
| 05-steer | A second message with priority next, delivered mid-turn |
| 06-live-settings | set_permission_mode, set_model, get_context_usage, mcp_set_servers, mcp_status |
| 07-question | AskUserQuestion answered |
| 08-plan | Plan mode: ExitPlanMode denied with "wait for the user" |
