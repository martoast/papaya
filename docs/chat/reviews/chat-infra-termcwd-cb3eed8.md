# Linked terminal review of `cb3eed8`

**CHANGES REQUESTED.** Reviewed by inspection using the reported SSH, hub, HTTP, terminal and architecture race evidence. The ordinary terminal CWD path validates and quotes the folder, and its tests exercise shell metacharacters and fallback.

## BLOCKING

- **Chat visibility does not grant a shell as its owner.** The handler uses chat visibility, then creates a terminal owned by the caller with the thread's SSH login. An admin who can see a member's thread can therefore open a shell as the member's OS account under the admin's terminal owner. Require caller ownership of the thread and a valid account claim. Test a visible member thread that still refuses shell access to the admin, with zero remote exec. Reject caller-supplied CWD in linked mode so the start folder also comes from the thread. [Handler](../../../internal/httpapi/sessions.go#L72-L128) · [Terminal creation](../../../internal/httpapi/sessions.go#L149-L152)
- **The terminal can dial a different endpoint or effective account after lookup.** The handler reduces the verified machine key to a hostname and passes it to ordinary terminal pooling. Persist the linked identity and use checked acquisition for initial open, reconnect and later terminal operations. Confirm the effective UID matches the claim and fail closed on retarget or remap. Test both between lookup and dial. [Target lookup](../../../internal/httpapi/sessions.go#L94-L112) · [PTY acquisition](../../../internal/hub/session.go#L194-L217) · [Same-account ruling](agent-terminal.md)
