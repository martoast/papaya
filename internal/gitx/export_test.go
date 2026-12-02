package gitx

// SetRevertTestHooks installs test-only hooks on c. Only compiled during tests.
func (c *Client) SetRevertTestHooks(onLocked func(), afterMutatingScript string) {
	c.onRevertLocked = onLocked
	c.afterMutatingHook = afterMutatingScript
}
