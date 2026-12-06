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

	s, err := OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), SQLiteOptions{TrustedRoot: root, Attachments: true})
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

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root, Attachments: true})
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

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root, Attachments: true})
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

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root, Attachments: true})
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
	s, err := OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), SQLiteOptions{TrustedRoot: root, Attachments: true})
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
	s, err := OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), SQLiteOptions{TrustedRoot: root, Attachments: true})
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

// DeleteThreadAudited removes the thread and appends the audit entry in one
// transaction: a failure of the audit insert leaves the thread stored, a
// failure of the thread's removal leaves the audit trail without the entry,
// and when nothing fails both are done.
func TestDeleteThreadAuditedIsAtomic(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	s, err := OpenSQLiteWithOptions(filepath.Join(dir, "papaya.db"), SQLiteOptions{TrustedRoot: root, Attachments: true})
	require.NoError(t, err)
	defer s.Close()
	ctx := context.Background()
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "t1", Owner: "alice", Machine: "node:n1", Status: agent.ThreadIdle}))
	end := AuditEntry{At: 5, Actor: "alice", Role: "member", Action: "thread.delete", ThreadID: "t1", Target: "node:n1", Outcome: "ok"}
	oks := func() int {
		es, err := s.ListAudit(ctx, AuditFilter{ThreadID: "t1"})
		require.NoError(t, err)
		n := 0
		for _, e := range es {
			if e.Action == "thread.delete" && e.Outcome == "ok" {
				n++
			}
		}
		return n
	}

	// The audit insert fails: the thread stays.
	_, err = s.writer.Exec(`CREATE TRIGGER fail_audit BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'audit refused'); END`)
	require.NoError(t, err)
	require.Error(t, s.DeleteThreadAudited(ctx, "t1", end))
	_, err = s.GetThread(ctx, "t1")
	require.NoError(t, err, "the thread went without the record of its end")
	_, err = s.writer.Exec(`DROP TRIGGER fail_audit`)
	require.NoError(t, err)
	require.Zero(t, oks())

	// The thread's removal fails: no audit entry.
	_, err = s.writer.Exec(`CREATE TRIGGER fail_delete BEFORE DELETE ON threads BEGIN SELECT RAISE(ABORT, 'delete refused'); END`)
	require.NoError(t, err)
	require.Error(t, s.DeleteThreadAudited(ctx, "t1", end))
	require.Zero(t, oks(), "the end was recorded without the removal")
	_, err = s.GetThread(ctx, "t1")
	require.NoError(t, err)
	_, err = s.writer.Exec(`DROP TRIGGER fail_delete`)
	require.NoError(t, err)

	require.NoError(t, s.DeleteThreadAudited(ctx, "t1", end))
	_, err = s.GetThread(ctx, "t1")
	require.ErrorIs(t, err, ErrNotFound)
	require.Equal(t, 1, oks())
	require.ErrorIs(t, s.DeleteThreadAudited(ctx, "t1", end), ErrNotFound)
	require.Equal(t, 1, oks(), "a missing thread recorded an end")
}

// Review chat-attach-5ebe9a9, blocking 2: the step to schema 5 is dormant
// until attachments are switched on. Off, a new database is created at
// schema 4 and an existing schema-4 one stays there, with the tables the
// release before attachments knows (so that release, which refuses a schema
// above 4, can still open it); every attachment operation is refused. On,
// it migrates. A database already at 5 opens either way.
func TestAttachmentSchemaDormantUntilSwitchedOn(t *testing.T) {
	ctx := context.Background()
	newDir := func(t *testing.T) (root, path string) {
		root = t.TempDir()
		dir := filepath.Join(root, "db")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.Chmod(dir, 0o700))
		return root, filepath.Join(dir, "papaya.db")
	}
	open := func(t *testing.T, root, path string, on bool) *SQLite {
		t.Helper()
		s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root, Attachments: on})
		require.NoError(t, err)
		return s
	}
	version := func(t *testing.T, s *SQLite) int {
		t.Helper()
		var v int
		require.NoError(t, s.writer.QueryRow("PRAGMA user_version").Scan(&v))
		return v
	}
	hasV5Columns := func(t *testing.T, s *SQLite) bool {
		t.Helper()
		var n int
		require.NoError(t, s.writer.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('attachments') WHERE name = 'sha256'`).Scan(&n))
		return n == 1
	}
	refusesAttachments := func(t *testing.T, s *SQLite) {
		t.Helper()
		require.ErrorIs(t, s.CreateAttachment(ctx, agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: "a1"}, ThreadID: "t1", Owner: "alice"}), ErrAttachmentsOff)
		_, err := s.GetAttachment(ctx, "a1")
		require.ErrorIs(t, err, ErrAttachmentsOff)
		_, err = s.ListAttachments(ctx, AttachmentFilter{})
		require.ErrorIs(t, err, ErrAttachmentsOff)
		_, _, err = s.AttachmentBytes(ctx, "t1")
		require.ErrorIs(t, err, ErrAttachmentsOff)
		require.ErrorIs(t, s.DeleteAttachment(ctx, "a1", true), ErrAttachmentsOff)
		require.ErrorIs(t, s.MarkAttachmentSent(ctx, "a1", ""), ErrAttachmentsOff)
		_, err = s.CommitBatch(ctx, "t1", Batch{Attachments: []AttachmentClaim{{ID: "a1", MessageID: "m1", Owner: "alice"}}})
		require.ErrorIs(t, err, ErrAttachmentsOff)
	}

	t.Run("new database, off", func(t *testing.T) {
		root, path := newDir(t)
		s := open(t, root, path, false)
		require.Equal(t, preAttachmentsSchema, version(t, s))
		require.False(t, hasV5Columns(t, s))
		require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "t1", Owner: "alice", Machine: "m1", Status: agent.ThreadIdle}))
		refusesAttachments(t, s)
		require.NoError(t, s.DeleteThread(ctx, "t1"), "deleting a thread needs no attachment columns")
		require.NoError(t, s.Close())
		s = open(t, root, path, false)
		defer s.Close()
		require.Equal(t, preAttachmentsSchema, version(t, s))
	})

	t.Run("schema 4, off then on", func(t *testing.T) {
		root, path := newDir(t)
		raw, err := sql.Open("sqlite", "file:"+path)
		require.NoError(t, err)
		for _, q := range []string{schemaV1, schemaV2, schemaV3, schemaV4, "PRAGMA user_version = 4",
			`INSERT INTO threads (id, owner, machine, status) VALUES ('t1', 'alice', 'm1', 'idle')`} {
			_, err = raw.Exec(q)
			require.NoError(t, err, q)
		}
		require.NoError(t, raw.Close())
		require.NoError(t, os.Chmod(path, 0o600))

		s := open(t, root, path, false)
		require.Equal(t, 4, version(t, s), "off: the schema-4 store stays at 4")
		require.False(t, hasV5Columns(t, s))
		_, err = s.GetThread(ctx, "t1")
		require.NoError(t, err)
		refusesAttachments(t, s)
		require.NoError(t, s.Close())

		// The release before attachments migrates up to 4 and refuses
		// anything newer: what it would do with this file.
		raw, err = sql.Open("sqlite", "file:"+path)
		require.NoError(t, err)
		var v int
		require.NoError(t, raw.QueryRow("PRAGMA user_version").Scan(&v))
		require.LessOrEqual(t, v, 4, "the previous release could no longer open it")
		require.NoError(t, raw.Close())

		s = open(t, root, path, true)
		require.Equal(t, currentSchemaVersion, version(t, s), "on: it migrates")
		require.True(t, hasV5Columns(t, s))
		require.NoError(t, s.CreateAttachment(ctx, agent.Attachment{AttachmentRef: agent.AttachmentRef{ID: "a1"}, ThreadID: "t1", Owner: "alice"}))
		require.NoError(t, s.Close())

		s = open(t, root, path, false)
		defer s.Close()
		require.Equal(t, currentSchemaVersion, version(t, s), "a store at 5 opens with the switch off too")
		a, err := s.GetAttachment(ctx, "a1")
		require.NoError(t, err, "and its attachments stay readable")
		require.Equal(t, "t1", a.ThreadID)
	})
}

// The handoff columns (a thread's change of agent, a run's agent) are added
// to any database that lacks them, attachments on or off, without moving its
// schema version, so the release before them still opens it. A thread's
// switch fields, earlier sessions and agent, and a run's agent and handoff,
// are stored and read back.
func TestHandoffColumnsWithoutASchemaStep(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir := filepath.Join(root, "db")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "papaya.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	for _, q := range []string{schemaV1, schemaV2, schemaV3, schemaV4, "PRAGMA user_version = 4",
		`INSERT INTO threads (id, owner, machine, status, agent) VALUES ('t1', 'alice', 'm1', 'idle', 'claude')`,
		`INSERT INTO runs (id, thread_id, ordinal, status) VALUES ('r1', 't1', 1, 'completed')`} {
		_, err = raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())
	require.NoError(t, os.Chmod(path, 0o600))

	for _, on := range []bool{false, false, true} {
		s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root, Attachments: on})
		require.NoError(t, err, "opening again finds the columns there")
		for _, c := range handoffColumns {
			var n int
			require.NoError(t, s.writer.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).Scan(&n))
			require.Equal(t, 1, n, c.table+"."+c.column)
		}
		var v int
		require.NoError(t, s.writer.QueryRow("PRAGMA user_version").Scan(&v))
		if !on {
			require.Equal(t, 4, v, "no schema step for the handoff columns")
		}
		require.NoError(t, s.Close())
	}

	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: root, Attachments: true})
	require.NoError(t, err)
	defer s.Close()
	th, err := s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, "claude", th.Agent)
	require.Empty(t, th.SwitchAgent)
	require.Empty(t, th.Natives)
	r, err := s.GetRun(ctx, "r1")
	require.NoError(t, err)
	require.Empty(t, r.Agent, "a run from before reads with no agent")

	natives := agent.NativeList("").With(agent.NativeSession{Agent: "claude", ID: "native-1", Opened: true, LastRun: 1})
	codex, sw, model, eff := "codex", "gemini", "gemini-x", "high"
	nat := string(natives)
	_, err = s.CommitBatch(ctx, "t1", Batch{
		ThreadPatch: &ThreadPatch{Agent: &codex, Natives: &nat, SwitchAgent: &sw, SwitchModel: &model, SwitchEffort: &eff, UpdatedAt: 5},
		Runs: []agent.Run{{ID: "r2", ThreadID: "t1", Ordinal: 2, Status: agent.RunCompleted,
			Agent: "codex", Account: "hub:a1", Model: "gpt-x", Effort: "low", HandoffItemID: "t1/handoff:r2"}},
	})
	require.NoError(t, err)
	th, err = s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, "codex", th.Agent)
	require.Equal(t, "gemini", th.SwitchAgent)
	require.Equal(t, "gemini-x", th.SwitchModel)
	require.Equal(t, "high", th.SwitchEffort)
	got, ok := th.Natives.Find("claude", "")
	require.True(t, ok)
	require.Equal(t, "native-1", got.ID)
	r, err = s.GetRun(ctx, "r2")
	require.NoError(t, err)
	require.Equal(t, "codex", r.Agent)
	require.Equal(t, "hub:a1", r.Account)
	require.Equal(t, "gpt-x", r.Model)
	require.Equal(t, "low", r.Effort)
	require.Equal(t, "t1/handoff:r2", r.HandoffItemID)
	th2 := agent.Thread{ID: "t2", Owner: "alice", Machine: "m1", Status: agent.ThreadIdle, Agent: "claude", SwitchAgent: "codex", Natives: natives}
	require.NoError(t, s.CreateThread(ctx, th2))
	back, err := s.GetThread(ctx, "t2")
	require.NoError(t, err)
	require.Equal(t, "codex", back.SwitchAgent)
	require.Equal(t, natives, back.Natives)
}
