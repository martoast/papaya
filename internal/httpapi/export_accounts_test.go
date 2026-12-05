package httpapi

// HubAccountUsableForTest exposes the thread-creation account check.
func HubAccountUsableForTest(o *AccountOptions) func(account, agentKind, machine string) string {
	s := &Server{chat: &Chat{opts: ChatOptions{ProviderAccounts: o}}}
	return s.hubAccountUsable
}
