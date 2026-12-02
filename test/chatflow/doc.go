// Package chatflow runs the real pieces of Papaya chat together: the SQLite
// store, the thread manager, the Claude adapter, the runner client over SSH
// and papaya-runner, with the fake agent (test/fakeagent) standing in for the
// claude binary. Nothing in between is faked: the only test seams are the
// adapter's binary path and a latency shim around runner writes.
//
// The tests need Linux (process groups, /proc) and a Go toolchain, which
// TestMain uses to build papaya-runner and the fake agent. See
// docs/chat/progress/henry-e2e.md.
package chatflow
