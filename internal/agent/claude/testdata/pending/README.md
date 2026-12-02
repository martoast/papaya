# Recordings not yet wired into tests

Real sessions from Phase 0b (docs/chat/02-protocols.md section 2.1b), scrubbed
like the others: a tool server registered over stdio with `mcp_set_servers`
and called (its call asks permission with `server_policy_ask_only`), and a
user message carrying an inline image. They move up a directory, with golden
files, when the adapter handles Papaya's own tool requests and attachments.
