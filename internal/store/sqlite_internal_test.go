package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
)

// TestWriterSynchronousFullAndUserVersion verifies on the active writer
// connection that PRAGMA synchronous is FULL (2) and PRAGMA user_version is
// set to currentSchemaVersion.
func TestWriterSynchronousFullAndUserVersion(t *testing.T) {
	root := t.TempDir() // trusted state root: 0700, owned by this user
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))

	s, err := OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), SQLiteOptions{TrustedRoot: root})
	require.NoError(t, err)
	defer s.Close()

	var syncMode int
	require.NoError(t, s.writer.QueryRow("PRAGMA synchronous").Scan(&syncMode))
	require.Equal(t, 2, syncMode, "writer connection must run with synchronous=FULL (2)")

	var userVer int
	require.NoError(t, s.writer.QueryRow("PRAGMA user_version").Scan(&userVer))
	require.Equal(t, currentSchemaVersion, userVer)
}

// A database created at schema v1, before outbox rows kept the
// authorisation they were decided under (12 T7), opens at the current
// version: its pending row reads as authority unknown with no policy,
// principal or deadline, and a row written after the upgrade keeps its own.
func TestOutboxAuthorityMigrationFromV1(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "papaya.db")

	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	_, err = raw.Exec(schemaV1)
	require.NoError(t, err)
	_, err = raw.Exec("PRAGMA user_version = 1")
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO threads (id, owner, machine) VALUES ('t1', 'alice', 'm1')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO outbox (id, thread_id, kind, request_id, line_json, state, created_at)
		VALUES ('o-old', 't1', 'respond', 'q1', '{}', 'pending', 7)`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	// The store refuses a database file others can read; this one was made
	// by hand, so it gets the mode the store gives its own.
	require.NoError(t, os.Chmod(path, 0o600))

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root})
	require.NoError(t, err)
	defer s.Close()
	var userVer int
	require.NoError(t, s.writer.QueryRow("PRAGMA user_version").Scan(&userVer))
	require.Equal(t, currentSchemaVersion, userVer)

	ctx := context.Background()
	rows, err := s.PendingOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	old := rows[0]
	require.Equal(t, "o-old", old.ID)
	require.Equal(t, "respond", old.Kind)
	require.Equal(t, AuthorityUnknown, old.Authority, "a row from before the upgrade has no recorded authority")
	require.Zero(t, old.Policy)
	require.Empty(t, old.Login)
	require.Empty(t, old.Node)
	require.Zero(t, old.NotAfter)

	_, err = s.CommitBatch(ctx, "t1", Batch{Outbox: []OutboxEntry{{
		ID: "o-new", Kind: "respond", RequestID: "q2", Line: []byte(`{}`),
		Authority: AuthorityPerson, Policy: 4, Login: "alice", Node: "n-phone", NotAfter: 99,
	}}})
	require.NoError(t, err)
	rows, err = s.ListOutbox(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, AuthorityPerson, rows[1].Authority)
	require.Equal(t, int64(4), rows[1].Policy)
	require.Equal(t, "alice", rows[1].Login)
	require.Equal(t, "n-phone", rows[1].Node)
	require.Equal(t, int64(99), rows[1].NotAfter)
}

// A database at schema v2, before runs kept the authorisation they were
// asked for under (agent.Run Decider; 12 T7), opens at the current version:
// its queued run reads as authority unknown.
func TestRunDeciderMigrationFromV2(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "papaya.db")

	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	for _, q := range []string{schemaV1, schemaV2, "PRAGMA user_version = 2",
		`INSERT INTO threads (id, owner, machine) VALUES ('t1', 'alice', 'm1')`,
		`INSERT INTO runs (id, thread_id, ordinal, status, queue_pos) VALUES ('r1', 't1', 1, 'queued', 1)`,
	} {
		_, err = raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())
	require.NoError(t, os.Chmod(path, 0o600))

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root})
	require.NoError(t, err)
	defer s.Close()
	var userVer int
	require.NoError(t, s.writer.QueryRow("PRAGMA user_version").Scan(&userVer))
	require.Equal(t, currentSchemaVersion, userVer)
	r, err := s.GetRun(context.Background(), "r1")
	require.NoError(t, err)
	require.Equal(t, agent.Decider{}, r.Decider, "a run from before the upgrade has no recorded decider")
}

// A database at schema v3, before a thread kept the sidebar's view of its
// runs, its machine's display name and the process its log last showed
// running, opens at the current version: the run fields are filled from the
// stored runs as the manager would have kept them (the active run's start;
// the run that finished last, interrupted and cancelled included), the name
// and the process are empty, and the thread reads back as such.
func TestThreadSidebarMigrationFromV3(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "papaya.db")

	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	for _, q := range []string{schemaV1, schemaV2, schemaV3, "PRAGMA user_version = 3",
		`INSERT INTO threads (id, owner, machine, status, active_run_id) VALUES ('t1', 'alice', 'node:n1', 'running', 'r4')`,
		`INSERT INTO threads (id, owner, machine, status) VALUES ('t2', 'alice', 'node:n1', 'idle')`,
		// t1: a completed run, then an interrupted one that ended later, a
		// running one, and a queued one.
		`INSERT INTO runs (id, thread_id, ordinal, status, started_at, completed_at) VALUES ('r1', 't1', 1, 'completed', 10, 20)`,
		`INSERT INTO runs (id, thread_id, ordinal, status, started_at, completed_at) VALUES ('r2', 't1', 2, 'interrupted', 30, 40)`,
		`INSERT INTO runs (id, thread_id, ordinal, status, started_at) VALUES ('r4', 't1', 4, 'running', 50)`,
		`INSERT INTO runs (id, thread_id, ordinal, status, queue_pos) VALUES ('r5', 't1', 5, 'queued', 1)`,
	} {
		_, err = raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())
	require.NoError(t, os.Chmod(path, 0o600))

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root})
	require.NoError(t, err)
	defer s.Close()
	var userVer int
	require.NoError(t, s.writer.QueryRow("PRAGMA user_version").Scan(&userVer))
	require.Equal(t, currentSchemaVersion, userVer)

	ctx := context.Background()
	t1, err := s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, int64(50), t1.ActiveRunStartedAt)
	require.Equal(t, agent.RunInterrupted, t1.LastRunStatus, "the run that finished last, interrupted or not")
	require.Equal(t, int64(40), t1.LastRunEndedAt)
	require.Empty(t, t1.MachineName)
	require.Zero(t, t1.Attention)
	require.Empty(t, t1.RunnerProc)
	t2, err := s.GetThread(ctx, "t2")
	require.NoError(t, err)
	require.Zero(t, t2.ActiveRunStartedAt)
	require.Empty(t, t2.LastRunStatus)
	require.Zero(t, t2.LastRunEndedAt)
}

// Deleting a thread leaves nothing keyed to it in any table but the audit
// trail, which records what was done; another thread is untouched.
func TestDeleteThreadLeavesNothing(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	s, err := OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), SQLiteOptions{TrustedRoot: root})
	require.NoError(t, err)
	defer s.Close()
	ctx := context.Background()

	fill := func(id, other string) {
		require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: id, Owner: "alice", Machine: "node:n1", Status: agent.ThreadIdle}))
		_, err := s.CommitBatch(ctx, id, Batch{
			Runs:     []agent.Run{{ID: id + "-r", ThreadID: id, Ordinal: 1, Status: agent.RunCompleted, UserItemID: id + "-i"}},
			Items:    []agent.Item{{ID: id + "-i", ThreadID: id, Pos: 1, Type: agent.ItemUserMessage, Status: agent.ItemCompleted, Payload: []byte(`{}`)}},
			Requests: []agent.Request{{ID: id + "-q", ThreadID: id, Kind: agent.ReqCommand, Status: agent.ReqPending, Payload: []byte(`{}`)}},
			Events:   []agent.Event{{ThreadID: id, Kind: agent.EventThread, Payload: []byte(`{}`)}},
			Outbox:   []OutboxEntry{{ID: id + "-o", Kind: "turn", Line: []byte(`{}`)}},
			Audit:    []AuditEntry{{Action: "thread.create", ThreadID: id}},
		})
		require.NoError(t, err)
		require.NoError(t, s.MarkRead(ctx, id, "alice", 1))
		require.NoError(t, s.CreateAttachment(ctx, agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: id + "-a"}, ThreadID: id, Owner: "alice"}))
		_, _, err = s.CreateAgentMessage(ctx, agent.AgentMessage{ID: id + "-m", RequestKey: id + "-k", FromThread: id, ToThread: other})
		require.NoError(t, err)
	}
	fill("t1", "t9")
	fill("t2", "t9")

	require.NoError(t, s.DeleteThread(ctx, "t1"))
	require.ErrorIs(t, s.DeleteThread(ctx, "t1"), ErrNotFound)
	count := func(q, id string) int {
		var n int
		require.NoError(t, s.writer.QueryRow(q, id).Scan(&n), q)
		return n
	}
	tables := map[string]string{
		"threads":        `SELECT COUNT(*) FROM threads WHERE id = ?`,
		"thread_reads":   `SELECT COUNT(*) FROM thread_reads WHERE thread_id = ?`,
		"runs":           `SELECT COUNT(*) FROM runs WHERE thread_id = ?`,
		"items":          `SELECT COUNT(*) FROM items WHERE thread_id = ?`,
		"requests":       `SELECT COUNT(*) FROM requests WHERE thread_id = ?`,
		"events":         `SELECT COUNT(*) FROM events WHERE thread_id = ?`,
		"outbox":         `SELECT COUNT(*) FROM outbox WHERE thread_id = ?`,
		"attachments":    `SELECT COUNT(*) FROM attachments WHERE thread_id = ?`,
		"agent_messages": `SELECT COUNT(*) FROM agent_messages WHERE from_thread = ?1 OR to_thread = ?1`,
	}
	for name, q := range tables {
		require.Zero(t, count(q, "t1"), "%s keeps rows of the deleted thread", name)
		require.Equal(t, 1, count(q, "t2"), "%s lost rows of another thread", name)
	}
	require.Equal(t, 1, count(`SELECT COUNT(*) FROM audit WHERE thread_id = ?`, "t1"), "the audit trail is kept")
}

// Releasing an owner's claims on a machine removes exactly those.
func TestReleaseMachineAccounts(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	s, err := OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), SQLiteOptions{TrustedRoot: root})
	require.NoError(t, err)
	defer s.Close()
	ctx := context.Background()
	for _, c := range [][3]string{{"node:n1", "1000", "alice"}, {"node:n1", "1001", "alice"}, {"node:n1", "1002", "bob"}, {"node:n2", "1000", "alice"}} {
		_, ok, err := s.ClaimMachineAccount(ctx, c[0], c[1], c[2])
		require.NoError(t, err)
		require.True(t, ok)
	}
	n, err := s.ReleaseMachineAccounts(ctx, "node:n1", "alice")
	require.NoError(t, err)
	require.Equal(t, 2, n)
	_, ok, err := s.ClaimMachineAccount(ctx, "node:n1", "1000", "bob")
	require.NoError(t, err)
	require.True(t, ok, "a released account can be claimed again")
	cur, ok, err := s.ClaimMachineAccount(ctx, "node:n2", "1000", "bob")
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, "alice", cur, "a claim on another machine stays")
}

// A database at v3 (the version in the field) migrates through both v4 (the
// sidebar fields, chat-core-b11) and v5 (attachment checks and claims,
// chat-core-b12, written as its v4 in parallel and renumbered at release
// 0.4), in that order, in one transaction: a thread and an attachment
// stored at v3 read back with the new fields at their defaults. No database
// at either branch's own v4 exists outside development builds, so no other
// starting point is supported.
func TestMigrationFromV3AppliesV4ThenV5(t *testing.T) {
	require.Equal(t, 5, currentSchemaVersion)
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "papaya.db")

	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	for _, q := range []string{schemaV1, schemaV2, schemaV3, "PRAGMA user_version = 3",
		`INSERT INTO threads (id, owner, machine, status) VALUES ('t1', 'alice', 'node:n1', 'idle')`,
		`INSERT INTO attachments (id, thread_id, owner, name, mime, size, kind, inline_flag, path, remote_path, sent, created_at)
			VALUES ('a1', 't1', 'alice', 'notes.txt', 'text/plain', 3, 'file', 0, 'a1', '', 0, 5)`,
	} {
		_, err = raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())
	require.NoError(t, os.Chmod(path, 0o600))

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root})
	require.NoError(t, err)
	defer s.Close()
	var userVer int
	require.NoError(t, s.writer.QueryRow("PRAGMA user_version").Scan(&userVer))
	require.Equal(t, 5, userVer)

	ctx := context.Background()
	th, err := s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Zero(t, th.DeletingAt)
	require.Empty(t, th.LastRunStatus)
	a, err := s.GetAttachment(ctx, "a1")
	require.NoError(t, err)
	require.Equal(t, "t1", a.ThreadID)
	require.Empty(t, a.SHA256)
	require.Empty(t, a.MessageID)
	require.Empty(t, a.DeclaredMime)
	all, err := s.ListAttachments(ctx, AttachmentFilter{ThreadID: "t1"})
	require.NoError(t, err)
	require.Len(t, all, 1)
	for _, idx := range []string{"idx_attachments_thread", "idx_attachments_unclaimed"} {
		var n int
		require.NoError(t, s.writer.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n))
		require.Equal(t, 1, n, idx)
	}
}
