# B7 pilot scope ruling

## Finding 4 — Verified execution targets

**Accepted as proposed.** Persist the verified identity of every configured execution target. For a tailnet target, take the stable node ID from the tailnet's answer for the endpoint actually dialed. Approval uses that node ID, and every alias for it inherits the worker restriction. A successful status response with no matching node is insufficient to classify a target as outside the tailnet. An explicit non-tailnet classification needs a verified SSH endpoint and must be invalidated if its address or endpoint identity changes.

While any configured target is unverified, refuse new work on that target and disable approvals across the install, including approvals using existing sessions. If a verified target changes or the dialed endpoint no longer matches, put it back in quarantine before allowing new work or approval. Test an unresolved target, an enrolled worker reached through an alias, and a previously verified target whose endpoint changes while a session is open.

## Finding 5 — Single-person pilot

**Accepted as pilot scope.** The default resolver can continue to refuse all creation in B7. Before enabling the real resolver, require an explicitly selected single-person pilot with exactly one authorized human principal across the admin and member lists. Key the claim on the verified machine identity and freshly resolved effective UID, and use that same verified target for execution. A failed creation must either leave no claim or have a tested, safe recovery path before the pilot is used.

Enforce the scope at the server boundary. Checking only at creation would leave existing chat active after a second person joins. For the pilot, refuse adding a second authorized person while chat is enabled. If startup or a policy reload finds more than one authorized person, keep chat disabled. Test both transitions, including an open chat socket during an attempted team change. Existing terminal behavior remains available when chat is disabled.

Full T3 remains a blocker for enabling chat on a multi-person install. That includes existing shared terminal accounts, new terminal access to a claimed account, and safe reassignment. This ruling narrows the deployment scope of Finding 5. The revocation and enrolment blockers from the B7 review still apply to the pilot.
