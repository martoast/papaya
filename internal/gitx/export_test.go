package gitx

// SetRevertTestHooks installs test-only hooks on c. Only compiled during tests.
func (c *Client) SetRevertTestHooks(onLocked func(), beforeMarkersScript, afterMutatingScript string) {
	c.onRevertLocked = onLocked
	c.beforeMarkersHook = beforeMarkersScript
	c.afterMutatingHook = afterMutatingScript
}
