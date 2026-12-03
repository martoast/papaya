package runner

// SetFrameQueueFullHookForTest installs a callback invoked by sshConn.readLoop
// when the client's inbound frame queue is full and it is about to block on
// enqueue. Compiled only during tests.
func SetFrameQueueFullHookForTest(c *SSHClient, fn func()) {
	c.onFrameQueueFull = fn
}
