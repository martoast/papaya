package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	"github.com/martoast/papaya/internal/agent"
)

// currentSchemaVersion is the newest schema this build knows. Schema 5 adds
// the attachment checks and claims; a database moves to it only when it is
// opened with attachments switched on (SQLiteOptions.Attachments), because
// the release before attachments knows schema 4 at most and refuses a newer
// one. Without the switch a new database is created at, and an existing
// one kept at, preAttachmentsSchema. One that is already at 5 opens either
// way. The step to 5 is one way: going back to the earlier release
// afterwards needs the database from a backup taken before it.
const (
	currentSchemaVersion = 5
	preAttachmentsSchema = 4
)

// SQLite implements Store backed by a single WAL-mode SQLite file using the
// pure-Go modernc.org/sqlite driver (docs/chat/03-data-model.md §3.2,
// docs/chat/10-performance-memory.md §10.3).
type SQLite struct {
	path   string
	writer *sql.DB // MaxOpenConns(1): serialized durable writes (synchronous=FULL)
	reader *sql.DB // small reader pool for concurrent WAL snapshot reads
	// writeMu serializes multi-statement writer transactions in Go so SQLite
	// never encounters busy/lock errors between goroutines in this process.
	writeMu sync.Mutex
	// now is the store's clock, unix milliseconds: Batch.NotAfter is
	// compared with it inside the commit's transaction.
	now func() int64
	// attachments: the schema holds the attachment checks and claims
	// (schema 5). Without them every attachment operation answers
	// ErrAttachmentsOff.
	attachments bool
	// watchers receive a coalesced post-commit wake signal when threads,
	// events, or policy version change durably.
	watchersMu sync.Mutex
	watchers   map[chan struct{}]struct{}
}

var (
	_ Store          = (*SQLite)(nil)
	_ ChangeNotifier = (*SQLite)(nil)
)

// WatchChanges returns a channel that receives a non-blocking wake signal
// after durable commits affecting threads, events, or policy version, along
// with an idempotent stop function that unregisters the watcher.
func (s *SQLite) WatchChanges() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.watchersMu.Lock()
	if s.watchers == nil {
		s.watchers = make(map[chan struct{}]struct{})
	}
	s.watchers[ch] = struct{}{}
	s.watchersMu.Unlock()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			s.watchersMu.Lock()
			delete(s.watchers, ch)
			s.watchersMu.Unlock()
		})
	}
	return ch, stop
}

func (s *SQLite) notifyChange() {
	s.watchersMu.Lock()
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.watchersMu.Unlock()
}

// SQLiteOptions configures OpenSQLiteWithOptions.
type SQLiteOptions struct {
	// TrustedRoot is the deployment's private state root, for a database kept
	// outside the user's home directory (for example /var/lib/papaya). It
	// must be an absolute path to an existing real directory owned by the
	// effective user or by root and not writable by group or others; the
	// database must lie in it or beneath it. Every directory from the
	// database's directory up to (excluding) the root is then validated. When
	// empty, the database must be inside the home directory, which becomes the
	// boundary. Ancestors above the boundary are not inspected: naming the
	// boundary is the deployment's statement that the path to it is trusted.
	TrustedRoot string
	// Now is the store's clock, read inside CommitBatch's transaction for
	// Batch.NotAfter. Nil uses the system clock. Give it the clock the
	// thread manager and the hub use.
	Now func() time.Time
	// Attachments lets the store move the database to the schema with
	// attachments (currentSchemaVersion). Off, a database before it stays
	// where it is (a new one is created at preAttachmentsSchema), so the
	// release before attachments can still open it; give it only once
	// attachments are switched on (PAPAYA_CHAT_ATTACHMENTS).
	Attachments bool
}

// trustedBoundary returns the directory up to which dbDir's ancestors are
// validated, or an error naming what to configure (12 T3 private storage).
func trustedBoundary(dbPath, dbDir string, opts SQLiteOptions) (string, error) {
	if opts.TrustedRoot != "" {
		if !filepath.IsAbs(opts.TrustedRoot) {
			return "", fmt.Errorf("store: trusted root %q must be an absolute path", opts.TrustedRoot)
		}
		root := filepath.Clean(opts.TrustedRoot)
		if !pathWithin(root, dbDir) {
			return "", fmt.Errorf("store: database %s is not beneath the trusted root %s; set SQLiteOptions.TrustedRoot to the private state directory that contains it", dbPath, root)
		}
		return root, nil
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		home = filepath.Clean(home)
		if pathWithin(home, dbDir) {
			return home, nil
		}
	}
	return "", fmt.Errorf("store: database %s is outside the home directory; set SQLiteOptions.TrustedRoot to the deployment's private state root that contains it (a directory owned by this user or root, not writable by group or others)", dbPath)
}

// pathWithin reports whether p is root or lies beneath it, comparing path
// components so /x/state-evil is not taken to be inside /x/state. Both paths
// must be absolute and clean.
func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ensurePrivateStoreDir validates the trusted boundary, then walks from it
// down to dir one component at a time. Each component must be a real
// directory (never a symlink) owned by the effective user and not writable by
// group or others; dir itself must have mode 0700. Missing components are
// created 0700, but only beneath a component that has already passed, so
// nothing is ever created under an untrusted parent (12 T3).
func ensurePrivateStoreDir(dir, boundary string) error {
	if err := checkTrustedBoundary(boundary); err != nil {
		return err
	}
	rel, err := filepath.Rel(boundary, dir)
	if err != nil {
		return fmt.Errorf("store: relate %s to %s: %w", dir, boundary, err)
	}
	cur := boundary
	if rel != "." {
		for _, comp := range strings.Split(rel, string(filepath.Separator)) {
			cur = filepath.Join(cur, comp)
			info, err := os.Lstat(cur)
			if errors.Is(err, os.ErrNotExist) {
				if mkErr := os.Mkdir(cur, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
					return fmt.Errorf("store: create db dir %s: %w", cur, mkErr)
				}
				info, err = os.Lstat(cur)
			}
			if err != nil {
				return fmt.Errorf("store: stat %s: %w", cur, err)
			}
			if err := checkOwnedPrivateComponent(cur, info); err != nil {
				return err
			}
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("store: stat db dir %s: %w", dir, err)
	}
	if err := checkOwnedPrivateComponent(dir, info); err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("store: db dir %s has mode %04o; must be 0700", dir, info.Mode().Perm())
	}
	return nil
}

// checkOwnedPrivateComponent requires a real directory owned by the
// effective user that group and others cannot write.
func checkOwnedPrivateComponent(p string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("store: %s must not be a symlink", p)
	}
	if !info.IsDir() {
		return fmt.Errorf("store: %s is not a directory", p)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("store: cannot verify owner of %s", p)
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("store: %s owned by uid %d; expected %d", p, st.Uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("store: %s has mode %04o (group/world writable)", p, info.Mode().Perm())
	}
	return nil
}

// checkTrustedBoundary requires the boundary to be a real directory owned by
// the effective user or root and not writable by group or others. A
// root-owned 0755 parent such as /var/lib qualifies; a world-writable one
// such as /tmp does not, sticky bit or not, because any user could have
// created the next component.
func checkTrustedBoundary(boundary string) error {
	info, err := os.Lstat(boundary)
	if err != nil {
		return fmt.Errorf("store: trusted root %s: %w", boundary, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("store: trusted root %s must not be a symlink; name the directory it resolves to", boundary)
	}
	if !info.IsDir() {
		return fmt.Errorf("store: trusted root %s is not a directory", boundary)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("store: cannot verify owner of trusted root %s", boundary)
	}
	if int(st.Uid) != os.Geteuid() && st.Uid != 0 {
		return fmt.Errorf("store: trusted root %s owned by uid %d; expected %d or root", boundary, st.Uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("store: trusted root %s has mode %04o (group/world writable)", boundary, info.Mode().Perm())
	}
	return nil
}

// preflightStorePaths validates the database file and its WAL/SHM sidecar paths
// BEFORE the first SQLite operation: any pre-existing path must be a regular
// file (never a symlink, FIFO, or device), owned by euid, and not accessible
// to group or others.
func preflightStorePaths(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("store: stat %s: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("store: %s must not be a symlink", p)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("store: %s must be a regular file", p)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			if int(st.Uid) != os.Geteuid() {
				return fmt.Errorf("store: %s owned by uid %d; expected %d", p, st.Uid, os.Geteuid())
			}
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("store: %s has mode %04o; must have no group/other bits", p, info.Mode().Perm())
		}
	}
	return nil
}

// hardenStoreFiles restricts newly created SQLite DB and WAL/SHM sidecar files
// to mode 0600 so they are unreadable by other OS accounts.
func hardenStoreFiles(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("store: stat %s: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("store: %s must be a regular file", p)
		}
		if info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(p, 0o600); err != nil {
				return fmt.Errorf("store: chmod 0600 %s: %w", p, err)
			}
		}
	}
	return nil
}

func sqliteFileURI(absPath string) string {
	u := url.URL{
		Scheme:   "file",
		Path:     absPath,
		RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=synchronous(FULL)",
	}
	return u.String()
}

// OpenSQLite opens (or creates) the SQLite database at path inside the
// user's home directory. It is OpenSQLiteWithOptions with no trusted root, so
// a path outside the home directory is refused.
func OpenSQLite(path string) (*SQLite, error) {
	return OpenSQLiteWithOptions(path, SQLiteOptions{})
}

// OpenSQLiteWithOptions opens (or creates) the SQLite database at path,
// enforces private storage preconditions BEFORE any SQLite operation (every
// directory from the database's up to the trusted boundary, then the
// database file and its sidecars), configures durable WAL mode
// (synchronous=FULL on the writer connection), and runs versioned schema
// migrations in a transaction. See SQLiteOptions for the boundary.
func OpenSQLiteWithOptions(path string, opts SQLiteOptions) (*SQLite, error) {
	if path == "" {
		return nil, errors.New("store: sqlite path is empty")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: resolve db path: %w", err)
	}
	dbDir := filepath.Dir(absPath)
	boundary, err := trustedBoundary(absPath, dbDir, opts)
	if err != nil {
		return nil, err
	}
	if err := ensurePrivateStoreDir(dbDir, boundary); err != nil {
		return nil, err
	}
	// Validate existing DB and sidecar paths BEFORE opening or touching SQLite.
	if err := preflightStorePaths(absPath); err != nil {
		return nil, err
	}

	// Pre-create the DB file with 0600 if absent so it is never created world/group readable.
	if _, err := os.Lstat(absPath); errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(absPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			_ = f.Close()
		}
	}

	// Properly escaped file: URI so paths containing '?', '#', '%', or spaces
	// refer to the exact intended file.
	dsn := sqliteFileURI(absPath)

	writer, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	// auto_vacuum=INCREMENTAL must be set before tables are created on a fresh DB.
	for _, stmt := range []string{
		"PRAGMA auto_vacuum = INCREMENTAL",
		"PRAGMA journal_mode = WAL",
		"PRAGMA journal_size_limit = 134217728",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA foreign_keys = ON",
		"PRAGMA synchronous = FULL",
		"PRAGMA temp_store = MEMORY",
	} {
		if _, err := writer.Exec(stmt); err != nil {
			writer.Close()
			return nil, fmt.Errorf("store: pragma %q: %w", stmt, err)
		}
	}

	// Verify durable synchronous=FULL (2) on the active writer connection.
	var syncMode int
	if err := writer.QueryRow("PRAGMA synchronous").Scan(&syncMode); err != nil {
		writer.Close()
		return nil, fmt.Errorf("store: verify synchronous pragma: %w", err)
	}
	if syncMode < 2 {
		writer.Close()
		return nil, fmt.Errorf("store: writer synchronous mode is %d; must be >= 2 (FULL)", syncMode)
	}

	schema, err := migrate(writer, opts.Attachments)
	if err != nil {
		writer.Close()
		return nil, fmt.Errorf("store: migrate: %w", err)
	}

	reader, err := sql.Open("sqlite", dsn)
	if err != nil {
		writer.Close()
		return nil, fmt.Errorf("store: open reader: %w", err)
	}
	reader.SetMaxOpenConns(4)
	reader.SetMaxIdleConns(4)

	if err := hardenStoreFiles(absPath); err != nil {
		reader.Close()
		writer.Close()
		return nil, err
	}

	clock := opts.Now
	if clock == nil {
		clock = time.Now
	}
	return &SQLite{path: absPath, writer: writer, reader: reader, now: func() int64 { return clock().UnixMilli() },
		attachments: schema >= 5}, nil
}

// Close closes both the reader and writer database pools.
func (s *SQLite) Close() error {
	errR := s.reader.Close()
	errW := s.writer.Close()
	if errW != nil {
		return errW
	}
	return errR
}

// schemaV1 is the baseline schema (user_version 1).
const schemaV1 = `
CREATE TABLE IF NOT EXISTS meta (
	k TEXT PRIMARY KEY,
	v INTEGER NOT NULL
);
INSERT OR IGNORE INTO meta(k, v) VALUES ('event_seq', 0);
INSERT OR IGNORE INTO meta(k, v) VALUES ('pruned_through_seq', 0);
INSERT OR IGNORE INTO meta(k, v) VALUES ('policy_version', 1);

CREATE TABLE IF NOT EXISTS threads (
	id TEXT PRIMARY KEY,
	owner TEXT NOT NULL,
	name TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	machine TEXT NOT NULL,
	ssh_user TEXT NOT NULL DEFAULT '',
	cwd TEXT NOT NULL DEFAULT '',
	worktree_path TEXT NOT NULL DEFAULT '',
	branch TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '',
	account TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	perm_mode TEXT NOT NULL DEFAULT '',
	access TEXT NOT NULL DEFAULT '',
	native_session_id TEXT NOT NULL DEFAULT '',
	native_opened INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT '',
	phase TEXT NOT NULL DEFAULT '',
	active_run_id TEXT NOT NULL DEFAULT '',
	pending_request_id TEXT NOT NULL DEFAULT '',
	pending_kind TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	last_error_class TEXT NOT NULL DEFAULT '',
	limit_reset_at INTEGER NOT NULL DEFAULT 0,
	offline INTEGER NOT NULL DEFAULT 0,
	last_seq INTEGER NOT NULL DEFAULT 0,
	pruned_through_seq INTEGER NOT NULL DEFAULT 0,
	runner_seq INTEGER NOT NULL DEFAULT 0,
	attach_gen INTEGER NOT NULL DEFAULT 0,
	runner_log_id TEXT NOT NULL DEFAULT '',
	context_tokens INTEGER NOT NULL DEFAULT 0,
	context_window INTEGER NOT NULL DEFAULT 0,
	parent_thread_id TEXT NOT NULL DEFAULT '',
	last_line TEXT NOT NULL DEFAULT '',
	queued_count INTEGER NOT NULL DEFAULT 0,
	pinned_at INTEGER NOT NULL DEFAULT 0,
	settled_at INTEGER NOT NULL DEFAULT 0,
	archived_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_threads_owner_updated ON threads(owner, updated_at DESC, id ASC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_threads_live_name ON threads(owner, LOWER(name)) WHERE name != '' AND archived_at = 0;

CREATE TABLE IF NOT EXISTS thread_reads (
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	user TEXT NOT NULL,
	last_read_seq INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (thread_id, user)
);

CREATE TABLE IF NOT EXISTS runs (
	id TEXT PRIMARY KEY,
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	ordinal INTEGER NOT NULL,
	user_item_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	queue_pos INTEGER NOT NULL DEFAULT 0,
	origin TEXT NOT NULL DEFAULT '',
	sender_thread_id TEXT NOT NULL DEFAULT '',
	sender_mode TEXT NOT NULL DEFAULT '',
	hop INTEGER NOT NULL DEFAULT 0,
	agent_message_id TEXT NOT NULL DEFAULT '',
	output_schema BLOB,
	output_json BLOB,
	requested_at INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER NOT NULL DEFAULT 0,
	completed_at INTEGER NOT NULL DEFAULT 0,
	failure_json BLOB,
	usage_json BLOB,
	checkpoint_before TEXT NOT NULL DEFAULT '',
	checkpoint_after TEXT NOT NULL DEFAULT '',
	UNIQUE(thread_id, ordinal)
);
CREATE INDEX IF NOT EXISTS idx_runs_thread_queue ON runs(thread_id, status, queue_pos, ordinal);

CREATE TABLE IF NOT EXISTS items (
	id TEXT PRIMARY KEY,
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	run_id TEXT NOT NULL DEFAULT '',
	pos INTEGER NOT NULL,
	type TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	parent_id TEXT NOT NULL DEFAULT '',
	streaming INTEGER NOT NULL DEFAULT 0,
	payload_json BLOB,
	body_omitted INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER NOT NULL DEFAULT 0,
	completed_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_items_thread_pos_id ON items(thread_id, pos, id);

CREATE TABLE IF NOT EXISTS requests (
	id TEXT PRIMARY KEY,
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	run_id TEXT NOT NULL DEFAULT '',
	item_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	native_id TEXT NOT NULL DEFAULT '',
	proc TEXT NOT NULL DEFAULT '',
	payload_json BLOB,
	answer_json BLOB,
	answered_by TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0,
	resolved_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_requests_thread_status ON requests(thread_id, status, created_at, id);

CREATE TABLE IF NOT EXISTS events (
	seq INTEGER PRIMARY KEY,
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	kind TEXT NOT NULL DEFAULT '',
	payload_json BLOB,
	at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_events_thread_seq ON events(thread_id, seq);
CREATE INDEX IF NOT EXISTS idx_events_at ON events(at);

CREATE TABLE IF NOT EXISTS outbox (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT NOT NULL UNIQUE,
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	kind TEXT NOT NULL DEFAULT '',
	request_id TEXT NOT NULL DEFAULT '',
	line_json BLOB,
	redact_json BLOB,
	state TEXT NOT NULL DEFAULT 'pending',
	reason TEXT NOT NULL DEFAULT '',
	sent_seq INTEGER NOT NULL DEFAULT 0,
	proc TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_outbox_thread_state ON outbox(thread_id, state, seq);

CREATE TABLE IF NOT EXISTS receipts (
	principal TEXT NOT NULL,
	client_id TEXT NOT NULL,
	payload_hash TEXT NOT NULL,
	result_json BLOB,
	created_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (principal, client_id)
);
CREATE INDEX IF NOT EXISTS idx_receipts_created ON receipts(created_at);

CREATE TABLE IF NOT EXISTS audit (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	at INTEGER NOT NULL DEFAULT 0,
	actor TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL DEFAULT '',
	thread_id TEXT NOT NULL DEFAULT '',
	target TEXT NOT NULL DEFAULT '',
	outcome TEXT NOT NULL DEFAULT '',
	policy INTEGER NOT NULL DEFAULT 0,
	node TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audit_thread_id ON audit(thread_id, id);
CREATE INDEX IF NOT EXISTS idx_audit_at ON audit(at, id);

CREATE TABLE IF NOT EXISTS machine_accounts (
	machine TEXT NOT NULL,
	ssh_user TEXT NOT NULL,
	owner TEXT NOT NULL,
	PRIMARY KEY (machine, ssh_user)
);

CREATE TABLE IF NOT EXISTS attachments (
	id TEXT PRIMARY KEY,
	thread_id TEXT NOT NULL DEFAULT '',
	owner TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT '',
	mime TEXT NOT NULL DEFAULT '',
	size INTEGER NOT NULL DEFAULT 0,
	kind TEXT NOT NULL DEFAULT '',
	inline_flag INTEGER NOT NULL DEFAULT 0,
	path TEXT NOT NULL DEFAULT '',
	remote_path TEXT NOT NULL DEFAULT '',
	sent INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS agent_messages (
	id TEXT PRIMARY KEY,
	request_key TEXT UNIQUE,
	from_thread TEXT NOT NULL DEFAULT '',
	to_thread TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',
	expect_reply INTEGER NOT NULL DEFAULT 0,
	output_schema BLOB,
	state TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	reply_text TEXT NOT NULL DEFAULT '',
	reply_json BLOB,
	hop INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0,
	replied_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_agent_messages_to_state ON agent_messages(to_thread, state, created_at, id);
CREATE INDEX IF NOT EXISTS idx_agent_messages_pair ON agent_messages(from_thread, to_thread, created_at);
`

// schemaV2 adds the authorisation an outbox row was decided under
// (OutboxEntry.Authority and the rest; 12 T7). Every column has a default,
// so a row stored at v1 reads as authority unknown.
const schemaV2 = `
ALTER TABLE outbox ADD COLUMN authority TEXT NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN policy INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox ADD COLUMN login TEXT NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN node TEXT NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN not_after INTEGER NOT NULL DEFAULT 0;
`

// schemaV3 adds the authorisation a run was asked for under (agent.Run
// Decider; 12 T7). A run stored at v2 reads as authority unknown.
const schemaV3 = `
ALTER TABLE runs ADD COLUMN decider_authority TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN decider_policy INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN decider_login TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN decider_node TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN decider_not_after INTEGER NOT NULL DEFAULT 0;
`

// schemaV4 adds the sidebar's view of a thread's runs, its machine's
// display name, what the person must see on its row (agent.Thread.Attention),
// the agent process its runner log last showed running and when its deletion
// began (agent.Thread).
// A thread stored at v3 gets its run fields from its runs here, as the
// manager would have kept them; its machine name stays empty until the hub
// resolves it, it needs no attention, and no process is assumed to run.
const schemaV4 = `
ALTER TABLE threads ADD COLUMN machine_name TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN attention_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN attention_text TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN runner_proc TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN deleting_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE threads ADD COLUMN active_run_started_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE threads ADD COLUMN last_run_status TEXT NOT NULL DEFAULT '';
ALTER TABLE threads ADD COLUMN last_run_ended_at INTEGER NOT NULL DEFAULT 0;
UPDATE threads SET active_run_started_at = COALESCE(
	(SELECT r.started_at FROM runs r WHERE r.thread_id = threads.id AND r.id = threads.active_run_id), 0)
	WHERE active_run_id != '';
UPDATE threads SET
	last_run_status = COALESCE((SELECT r.status FROM runs r WHERE r.thread_id = threads.id
		AND r.status IN ('completed', 'interrupted', 'failed', 'cancelled') AND r.completed_at > 0
		ORDER BY r.completed_at DESC, r.ordinal DESC LIMIT 1), ''),
	last_run_ended_at = COALESCE((SELECT r.completed_at FROM runs r WHERE r.thread_id = threads.id
		AND r.status IN ('completed', 'interrupted', 'failed', 'cancelled') AND r.completed_at > 0
		ORDER BY r.completed_at DESC, r.ordinal DESC LIMIT 1), 0);
`

// schemaV5 adds what an attachment needs to be checked and claimed: the
// declared media type (Mime is the sniffed one), the hash of the stored
// bytes, and the message and client id that claimed it (AttachmentClaim).
const schemaV5 = `
ALTER TABLE attachments ADD COLUMN declared_mime TEXT NOT NULL DEFAULT '';
ALTER TABLE attachments ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE attachments ADD COLUMN message_id TEXT NOT NULL DEFAULT '';
ALTER TABLE attachments ADD COLUMN client_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_attachments_thread ON attachments(thread_id, created_at, id);
CREATE INDEX IF NOT EXISTS idx_attachments_unclaimed ON attachments(message_id, created_at, id);
`

// handoffColumns are the columns of a thread's change of agent and of a
// run's agent (docs/chat/19-providers.md 19.8). They are added whenever
// missing, outside the numbered schema: every one has a default and no older
// hub reads or writes it, so an older image still opens the database (a
// numbered step would lock it out) and a database kept at the
// pre-attachments schema gets them too.
var handoffColumns = []struct{ table, column, ddl string }{
	{"threads", "natives", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "switch_agent", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "switch_account", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "switch_model", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "switch_effort", "TEXT NOT NULL DEFAULT ''"},
	{"runs", "agent", "TEXT NOT NULL DEFAULT ''"},
	{"runs", "account", "TEXT NOT NULL DEFAULT ''"},
	{"runs", "model", "TEXT NOT NULL DEFAULT ''"},
	{"runs", "effort", "TEXT NOT NULL DEFAULT ''"},
	{"runs", "handoff_item_id", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "conductor", "INTEGER NOT NULL DEFAULT 0"},
	{"threads", "config_dir", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "background", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "goal", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "project_id", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "project_seen", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "project_lead", "INTEGER NOT NULL DEFAULT 0"},
	{"threads", "switch_for", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "home_agent", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "home_account", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "home_model", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "home_effort", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "payer", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "away_note", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "digest", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "digest_to", "INTEGER NOT NULL DEFAULT 0"},
	{"threads", "notes", "TEXT NOT NULL DEFAULT ''"},
	{"threads", "notes_to", "INTEGER NOT NULL DEFAULT 0"},
	{"runs", "payer", "TEXT NOT NULL DEFAULT ''"},
}

// projectSchema: projects (agent.Project), and agent names unique per owner
// AND project (the same name may live in two projects), replacing the
// per-owner index of v1. Made after the project_id column exists.
const projectSchema = `
CREATE TABLE IF NOT EXISTS projects (
	id         TEXT PRIMARY KEY,
	owner      TEXT NOT NULL,
	name       TEXT NOT NULL,
	brief      TEXT NOT NULL DEFAULT '',
	rev        INTEGER NOT NULL DEFAULT 1,
	brief_by   TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_projects_owner_name ON projects(owner, LOWER(name));
CREATE TABLE IF NOT EXISTS shares (
	id         TEXT PRIMARY KEY,
	owner      TEXT NOT NULL,
	kind       TEXT NOT NULL,
	target_id  TEXT NOT NULL,
	link_id    TEXT NOT NULL,
	login      TEXT NOT NULL,
	role       TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_shares_unique ON shares(kind, target_id, link_id, LOWER(login));
CREATE UNIQUE INDEX IF NOT EXISTS idx_threads_one_project_lead ON threads(project_id) WHERE project_lead = 1 AND archived_at = 0 AND project_id != '';
DROP INDEX IF EXISTS idx_threads_live_name;
CREATE UNIQUE INDEX IF NOT EXISTS idx_threads_live_project_name ON threads(owner, project_id, LOWER(name)) WHERE name != '' AND archived_at = 0;`

// conductorSchema: at most one live Conductor per person, and the
// Conductor's ledger. Created idempotently, outside the numbered steps,
// after the conductor column exists.
const conductorSchema = `
CREATE UNIQUE INDEX IF NOT EXISTS idx_threads_one_conductor ON threads(owner) WHERE conductor = 1 AND archived_at = 0;
CREATE TABLE IF NOT EXISTS conductor_ledger (
	owner      TEXT PRIMARY KEY,
	body       TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);`

// mediaTable holds the pictures and videos agents produced (agent.Media).
// Like the handoff columns it is made outside the numbered schema steps,
// whatever the attachments switch: an older hub opens the database and
// ignores it, so rolling back stays safe.
const mediaTable = `
CREATE TABLE IF NOT EXISTS media (
	id TEXT PRIMARY KEY,
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	owner TEXT NOT NULL DEFAULT '',
	item_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT '',
	mime TEXT NOT NULL DEFAULT '',
	size INTEGER NOT NULL DEFAULT 0,
	sha256 TEXT NOT NULL DEFAULT '',
	path TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_media_thread ON media(thread_id, created_at, id);
`

// pushTable holds the browsers that take Web Push notifications
// (PushSubscription). Made outside the numbered schema steps, like media:
// an older hub opens the database and ignores it.
const pushTable = `
CREATE TABLE IF NOT EXISTS push_subscriptions (
	endpoint TEXT PRIMARY KEY,
	login TEXT NOT NULL,
	p256dh TEXT NOT NULL,
	auth TEXT NOT NULL,
	label TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_push_subscriptions_login ON push_subscriptions(login, created_at);
`

// activityTables hold the Conductor's activity feed (ConductorActivity)
// and when each person last got their morning brief. Made outside the
// numbered schema steps, like media, after pushTable (extraTables).
// AUTOINCREMENT so an id is never reused once the oldest lines are pruned:
// the page pages by id.
const activityTables = `
CREATE TABLE IF NOT EXISTS conductor_activity (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	owner TEXT NOT NULL,
	at INTEGER NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	chat_id TEXT NOT NULL DEFAULT '',
	chat_name TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_conductor_activity_owner ON conductor_activity(owner, id);
CREATE TABLE IF NOT EXISTS conductor_briefs (
	owner TEXT PRIMARY KEY,
	at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS conductor_scores (
	owner TEXT NOT NULL,
	kind TEXT NOT NULL,
	key TEXT NOT NULL,
	at INTEGER NOT NULL,
	PRIMARY KEY (owner, kind, key)
);
CREATE INDEX IF NOT EXISTS idx_conductor_scores_at ON conductor_scores(owner, at);
CREATE TABLE IF NOT EXISTS conductor_decisions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	owner TEXT NOT NULL,
	title TEXT NOT NULL,
	context TEXT NOT NULL DEFAULT '',
	options TEXT NOT NULL DEFAULT '[]',
	chat_id TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	closed_at INTEGER NOT NULL DEFAULT 0,
	answer TEXT NOT NULL DEFAULT '',
	pending_at INTEGER NOT NULL DEFAULT 0,
	pending_dest TEXT NOT NULL DEFAULT '',
	pending_caller TEXT NOT NULL DEFAULT '',
	pending_attempt TEXT NOT NULL DEFAULT '',
	chosen TEXT NOT NULL DEFAULT '',
	grant_used_at INTEGER NOT NULL DEFAULT 0,
	grant_attempt TEXT NOT NULL DEFAULT '',
	chosen_at INTEGER NOT NULL DEFAULT 0,
	grant_sent_at INTEGER NOT NULL DEFAULT 0,
	grant_text TEXT NOT NULL DEFAULT '',
	chosen_until INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_conductor_decisions_open ON conductor_decisions(owner, closed_at);
CREATE TABLE IF NOT EXISTS conductor_timers (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	owner TEXT NOT NULL,
	at INTEGER NOT NULL,
	text TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	fired_at INTEGER NOT NULL DEFAULT 0,
	delivered_at INTEGER NOT NULL DEFAULT 0,
	message TEXT NOT NULL DEFAULT '',
	dest TEXT NOT NULL DEFAULT ''
);
`

// extraTables makes the tables kept outside the numbered steps that come
// after the push table, and adds push_subscriptions.tz to a database an
// older hub made (an older hub ignores both).
func extraTables(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_runs_thread_started ON runs(thread_id, started_at)`); err != nil {
		return fmt.Errorf("run start index: %w", err)
	}
	if _, err := tx.Exec(activityTables); err != nil {
		return fmt.Errorf("activity tables: %w", err)
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS projects (id TEXT PRIMARY KEY, owner TEXT NOT NULL, name TEXT NOT NULL, brief TEXT NOT NULL DEFAULT '', rev INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("projects: %w", err)
	}
	var hasBy int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('projects') WHERE name = 'brief_by'`).Scan(&hasBy); err != nil {
		return err
	}
	if hasBy == 0 {
		if _, err := tx.Exec(`ALTER TABLE projects ADD COLUMN brief_by TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add projects.brief_by: %w", err)
		}
	}
	if _, err := tx.Exec(projectSchema); err != nil {
		return fmt.Errorf("projects: %w", err)
	}
	var hasSeat int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('shares') WHERE name = 'allow_seat'`).Scan(&hasSeat); err != nil {
		return err
	}
	if hasSeat == 0 {
		if _, err := tx.Exec(`ALTER TABLE shares ADD COLUMN allow_seat INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add shares.allow_seat: %w", err)
		}
	}
	var hasConsent int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('shares') WHERE name = 'seat_consent'`).Scan(&hasConsent); err != nil {
		return err
	}
	if hasConsent == 0 {
		if _, err := tx.Exec(`ALTER TABLE shares ADD COLUMN seat_consent INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add shares.seat_consent: %w", err)
		}
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('push_subscriptions') WHERE name = 'tz'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := tx.Exec(`ALTER TABLE push_subscriptions ADD COLUMN tz TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add push_subscriptions.tz: %w", err)
		}
	}
	// A timer table made before deliveries were recorded (Sol,
	// conductor-plus-882fdcf 1).
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('conductor_timers') WHERE name = 'delivered_at'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := tx.Exec(`ALTER TABLE conductor_timers ADD COLUMN delivered_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add conductor_timers.delivered_at: %w", err)
		}
		// Before deliveries were recorded, fired meant delivered: those
		// are done, not due again (Sol, conductor-plus-7884b82 1).
		if _, err := tx.Exec(`UPDATE conductor_timers SET delivered_at = fired_at WHERE fired_at > 0`); err != nil {
			return fmt.Errorf("mark fired timers delivered: %w", err)
		}
	}
	// A verified selection's expiry on the outbox row that carries it.
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('outbox') WHERE name = 'quote_expires'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := tx.Exec(`ALTER TABLE outbox ADD COLUMN quote_expires INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add outbox.quote_expires: %w", err)
		}
	}
	for _, col := range []struct{ name, ddl string }{
		{"pending_at", "INTEGER NOT NULL DEFAULT 0"}, {"pending_dest", "TEXT NOT NULL DEFAULT ''"}, {"pending_caller", "TEXT NOT NULL DEFAULT ''"},
		{"pending_attempt", "TEXT NOT NULL DEFAULT ''"},
		{"chosen", "TEXT NOT NULL DEFAULT ''"}, {"grant_used_at", "INTEGER NOT NULL DEFAULT 0"}, {"grant_attempt", "TEXT NOT NULL DEFAULT ''"},
		{"chosen_at", "INTEGER NOT NULL DEFAULT 0"}, {"grant_sent_at", "INTEGER NOT NULL DEFAULT 0"},
		{"grant_text", "TEXT NOT NULL DEFAULT ''"}, {"chosen_until", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('conductor_decisions') WHERE name = ?`, col.name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := tx.Exec(`ALTER TABLE conductor_decisions ADD COLUMN ` + col.name + ` ` + col.ddl); err != nil {
				return fmt.Errorf("add conductor_decisions.%s: %w", col.name, err)
			}
		}
	}
	for _, col := range []string{"message", "dest"} {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('conductor_timers') WHERE name = ?`, col).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := tx.Exec(`ALTER TABLE conductor_timers ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("add conductor_timers.%s: %w", col, err)
			}
		}
	}
	// After the column exists (an older table lacks it until just above).
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_conductor_timers_pending ON conductor_timers(delivered_at, at)`); err != nil {
		return fmt.Errorf("timers index: %w", err)
	}
	return nil
}

// ensureHandoffColumns adds the handoff columns a database lacks.
func ensureHandoffColumns(tx *sql.Tx) error {
	have := map[string]map[string]bool{}
	for _, c := range handoffColumns {
		if have[c.table] == nil {
			have[c.table] = map[string]bool{}
			rows, err := tx.Query(`SELECT name FROM pragma_table_info(?)`, c.table)
			if err != nil {
				return err
			}
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					rows.Close()
					return err
				}
				have[c.table][name] = true
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		if have[c.table][c.column] {
			continue
		}
		if _, err := tx.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.table, c.column, c.ddl)); err != nil {
			return fmt.Errorf("add %s.%s: %w", c.table, c.column, err)
		}
	}
	return nil
}

// migrate brings the database to the newest schema it may have: with
// attachments, currentSchemaVersion; without, preAttachmentsSchema, unless it
// is past that already. It returns the schema the database is at.
func migrate(db *sql.DB, attachments bool) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	if version > currentSchemaVersion {
		return 0, fmt.Errorf("unsupported schema version %d (max supported %d)", version, currentSchemaVersion)
	}
	target := currentSchemaVersion
	if !attachments {
		target = max(preAttachmentsSchema, version)
	}
	if version == target {
		if err := ensureHandoffColumns(tx); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(conductorSchema); err != nil {
			return 0, fmt.Errorf("conductor schema: %w", err)
		}
		if _, err := tx.Exec(mediaTable); err != nil {
			return 0, fmt.Errorf("media table: %w", err)
		}
		if _, err := tx.Exec(pushTable); err != nil {
			return 0, fmt.Errorf("push table: %w", err)
		}
		if err := extraTables(tx); err != nil {
			return 0, err
		}
		return version, tx.Commit()
	}

	if version == 0 {
		if _, err := tx.Exec(schemaV1); err != nil {
			return 0, err
		}
		version = 1
	}
	if version < 2 {
		// v2: the authorisation an outbox row was decided under
		// (OutboxEntry.Authority and the rest; 12 T7). Forward only. A row
		// stored before reads as authority unknown, which the hub's
		// dispatch gate refuses for anything it cannot prove harmless.
		if _, err := tx.Exec(schemaV2); err != nil {
			return 0, fmt.Errorf("migrate to v2: %w", err)
		}
	}
	if version < 3 {
		// v3: the authorisation a queued run was asked for under, so the
		// lines written when it starts are judged by its sender's.
		if _, err := tx.Exec(schemaV3); err != nil {
			return 0, fmt.Errorf("migrate to v3: %w", err)
		}
	}
	if version < 4 {
		// v4: the sidebar's view of the runs, the machine's display name and
		// the agent process last seen running. Forward only.
		if _, err := tx.Exec(schemaV4); err != nil {
			return 0, fmt.Errorf("migrate to v4: %w", err)
		}
	}
	if version < 5 && target >= 5 {
		// v5: attachment checks and claims. An attachment stored before has
		// no claim and no hash; none was ever sent (the feature did not
		// exist), so the sweeper removing it loses nothing.
		if _, err := tx.Exec(schemaV5); err != nil {
			return 0, fmt.Errorf("migrate to v5: %w", err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", target)); err != nil {
		return 0, fmt.Errorf("set user_version: %w", err)
	}
	if err := ensureHandoffColumns(tx); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(conductorSchema); err != nil {
		return 0, fmt.Errorf("conductor schema: %w", err)
	}
	if _, err := tx.Exec(mediaTable); err != nil {
		return 0, fmt.Errorf("media table: %w", err)
	}
	if _, err := tx.Exec(pushTable); err != nil {
		return 0, fmt.Errorf("push table: %w", err)
	}
	if err := extraTables(tx); err != nil {
		return 0, err
	}
	return target, tx.Commit()
}

func jsonEqual(a, b []byte) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	var ca, cb bytes.Buffer
	errA := json.Compact(&ca, a)
	errB := json.Compact(&cb, b)
	if errA == nil && errB == nil {
		return bytes.Equal(ca.Bytes(), cb.Bytes())
	}
	return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
}

func isConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "PRIMARY KEY constraint failed") ||
		strings.Contains(msg, "constraint failed")
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func copyBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp
}

// --- Threads ---

func (s *SQLite) CreateThread(ctx context.Context, t agent.Thread) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO threads (
			id, owner, name, title, machine, ssh_user, cwd, worktree_path, branch,
			agent, account, model, effort, perm_mode, access,
			native_session_id, native_opened, status, phase, active_run_id,
			pending_request_id, pending_kind, last_error, last_error_class,
			limit_reset_at, offline, last_seq, runner_seq, attach_gen, runner_log_id,
			context_tokens, context_window, parent_thread_id, last_line, queued_count,
			pinned_at, settled_at, archived_at, created_at, updated_at,
			machine_name, runner_proc, active_run_started_at, last_run_status, last_run_ended_at,
			attention_kind, attention_text, deleting_at,
			natives, switch_agent, switch_account, switch_model, switch_effort, conductor, config_dir, background, goal,
			project_id, project_seen, project_lead,
			switch_for, home_agent, home_account, home_model, home_effort, payer, away_note, digest, digest_to, notes, notes_to
		) VALUES (
			?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?,
			?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		)`,
		t.ID, t.Owner, t.Name, t.Title, t.Machine, t.SSHUser, t.Cwd, t.WorktreePath, t.Branch,
		t.Agent, t.Account, t.Model, t.Effort, t.PermMode, t.Access,
		t.NativeSessionID, boolToInt(t.NativeOpened), string(t.Status), t.Phase, t.ActiveRunID,
		t.PendingRequestID, t.PendingKind, t.LastError, t.LastErrorClass,
		t.LimitResetAt, boolToInt(t.Offline), t.LastSeq, t.RunnerSeq, t.AttachGen, t.RunnerLogID,
		t.ContextTokens, t.ContextWindow, t.ParentThreadID, t.LastLine, t.QueuedCount,
		t.PinnedAt, t.SettledAt, t.ArchivedAt, t.CreatedAt, t.UpdatedAt,
		t.MachineName, t.RunnerProc, t.ActiveRunStartedAt, string(t.LastRunStatus), t.LastRunEndedAt,
		t.Attention.Kind, t.Attention.Text, t.DeletingAt,
		string(t.Natives), t.SwitchAgent, t.SwitchAccount, t.SwitchModel, t.SwitchEffort, boolToInt(t.Conductor), t.ConfigDir,
		string(t.Background), string(t.Goal),
		t.ProjectID, t.ProjectSeen, boolToInt(t.ProjectLead),
		t.SwitchFor, t.HomeAgent, t.HomeAccount, t.HomeModel, t.HomeEffort, t.Payer, t.AwayNote, t.Digest, t.DigestTo, t.Notes, t.NotesTo,
	)
	if isConstraintErr(err) {
		return ErrConflict
	}
	if err == nil {
		s.notifyChange()
	}
	return err
}

const threadCols = `
	id, owner, name, title, machine, ssh_user, cwd, worktree_path, branch,
	agent, account, model, effort, perm_mode, access,
	native_session_id, native_opened, status, phase, active_run_id,
	pending_request_id, pending_kind, last_error, last_error_class,
	limit_reset_at, offline, last_seq, runner_seq, attach_gen, runner_log_id,
	context_tokens, context_window, parent_thread_id, last_line, queued_count,
	pinned_at, settled_at, archived_at, created_at, updated_at,
	machine_name, runner_proc, active_run_started_at, last_run_status, last_run_ended_at,
	attention_kind, attention_text, deleting_at,
	natives, switch_agent, switch_account, switch_model, switch_effort, conductor, config_dir, background, goal,
	project_id, project_seen, project_lead,
	switch_for, home_agent, home_account, home_model, home_effort, payer, away_note, digest, digest_to, notes, notes_to`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanThread(r rowScanner) (agent.Thread, error) {
	var t agent.Thread
	var nativeOpened, offline, conductor, projectLead int
	var status, lastRunStatus, natives, background, goal string
	err := r.Scan(
		&t.ID, &t.Owner, &t.Name, &t.Title, &t.Machine, &t.SSHUser, &t.Cwd, &t.WorktreePath, &t.Branch,
		&t.Agent, &t.Account, &t.Model, &t.Effort, &t.PermMode, &t.Access,
		&t.NativeSessionID, &nativeOpened, &status, &t.Phase, &t.ActiveRunID,
		&t.PendingRequestID, &t.PendingKind, &t.LastError, &t.LastErrorClass,
		&t.LimitResetAt, &offline, &t.LastSeq, &t.RunnerSeq, &t.AttachGen, &t.RunnerLogID,
		&t.ContextTokens, &t.ContextWindow, &t.ParentThreadID, &t.LastLine, &t.QueuedCount,
		&t.PinnedAt, &t.SettledAt, &t.ArchivedAt, &t.CreatedAt, &t.UpdatedAt,
		&t.MachineName, &t.RunnerProc, &t.ActiveRunStartedAt, &lastRunStatus, &t.LastRunEndedAt,
		&t.Attention.Kind, &t.Attention.Text, &t.DeletingAt,
		&natives, &t.SwitchAgent, &t.SwitchAccount, &t.SwitchModel, &t.SwitchEffort, &conductor, &t.ConfigDir,
		&background, &goal,
		&t.ProjectID, &t.ProjectSeen, &projectLead,
		&t.SwitchFor, &t.HomeAgent, &t.HomeAccount, &t.HomeModel, &t.HomeEffort, &t.Payer, &t.AwayNote, &t.Digest, &t.DigestTo, &t.Notes, &t.NotesTo,
	)
	if err != nil {
		return agent.Thread{}, err
	}
	t.Natives = agent.NativeList(natives)
	t.Background = agent.BackgroundList(background)
	t.Goal = agent.GoalJSON(goal)
	t.LastRunStatus = agent.RunStatus(lastRunStatus)
	t.NativeOpened = nativeOpened != 0
	t.Offline = offline != 0
	t.Conductor = conductor != 0
	t.ProjectLead = projectLead != 0
	t.Status = agent.ThreadStatus(status)
	return t, nil
}

func (s *SQLite) GetThread(ctx context.Context, id string) (agent.Thread, error) {
	row := s.reader.QueryRowContext(ctx, `SELECT `+threadCols+` FROM threads WHERE id = ?`, id)
	t, err := scanThread(row)
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Thread{}, ErrNotFound
	}
	return t, err
}

func (s *SQLite) GetThreadByName(ctx context.Context, owner, name string) (agent.Thread, error) {
	if name == "" {
		return agent.Thread{}, ErrNotFound
	}
	row := s.reader.QueryRowContext(ctx,
		`SELECT `+threadCols+` FROM threads WHERE owner = ? AND LOWER(name) = LOWER(?) AND archived_at = 0`,
		owner, name,
	)
	t, err := scanThread(row)
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Thread{}, ErrNotFound
	}
	return t, err
}

func (s *SQLite) ListThreads(ctx context.Context, f ThreadFilter) ([]agent.Thread, error) {
	var conds []string
	var args []any

	if len(f.Owners) > 0 {
		placeholders := make([]string, len(f.Owners))
		for i, o := range f.Owners {
			placeholders[i] = "?"
			args = append(args, o)
		}
		conds = append(conds, "owner IN ("+strings.Join(placeholders, ",")+")")
	}
	if f.Machine != "" {
		conds = append(conds, "machine = ?")
		args = append(args, f.Machine)
	}
	if !f.IncludeArchived {
		conds = append(conds, "archived_at = 0")
	}
	if !f.IncludeSettled {
		conds = append(conds, "settled_at = 0")
	}

	q := "SELECT " + threadCols + " FROM threads"
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY updated_at DESC, id ASC"

	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []agent.Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *SQLite) DeleteThread(ctx context.Context, id string) error {
	return s.deleteThread(ctx, id, nil)
}

// DeleteThreadAudited implements Store: the thread's rows go and e is
// appended in one transaction.
func (s *SQLite) DeleteThreadAudited(ctx context.Context, id string, e AuditEntry) error {
	return s.deleteThread(ctx, id, &e)
}

func (s *SQLite) deleteThread(ctx context.Context, id string, audit *AuditEntry) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Rows that reference the thread by a foreign key go with it (ON DELETE
	// CASCADE: runs, items, requests, events, outbox, read marks); these
	// keep its id without one.
	for _, q := range []string{
		`DELETE FROM attachments WHERE thread_id = ?`,
		`DELETE FROM agent_messages WHERE from_thread = ?1 OR to_thread = ?1`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM threads WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if audit != nil {
		e := *audit
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit (at, actor, role, action, thread_id, target, outcome, policy, node)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.At, e.Actor, e.Role, e.Action, e.ThreadID, e.Target, e.Outcome, e.Policy, e.Node,
		); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notifyChange()
	return nil
}

// --- Per-user read state ---

func (s *SQLite) MarkRead(ctx context.Context, threadID, user string, seq int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var exists int
	if err := s.writer.QueryRowContext(ctx, `SELECT 1 FROM threads WHERE id = ?`, threadID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO thread_reads(thread_id, user, last_read_seq) VALUES (?, ?, ?)
		ON CONFLICT(thread_id, user) DO UPDATE SET last_read_seq = MAX(last_read_seq, excluded.last_read_seq)`,
		threadID, user, seq,
	)
	return err
}

func (s *SQLite) GetReadSeqs(ctx context.Context, user string) (map[string]int64, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT thread_id, last_read_seq FROM thread_reads WHERE user = ?`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]int64)
	for rows.Next() {
		var tid string
		var seq int64
		if err := rows.Scan(&tid, &seq); err != nil {
			return nil, err
		}
		out[tid] = seq
	}
	return out, rows.Err()
}

// --- CommitBatch ---

func (s *SQLite) CommitBatch(ctx context.Context, threadID string, b Batch) ([]agent.Event, error) {
	if len(b.Attachments) > 0 && !s.attachments {
		return nil, ErrAttachmentsOff
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	th, err := scanThread(tx.QueryRowContext(ctx, `SELECT `+threadCols+` FROM threads WHERE id = ?`, threadID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	// Validate cross-thread ownership for every entity in the batch.
	for i := range b.Items {
		if b.Items[i].ThreadID != "" && b.Items[i].ThreadID != threadID {
			return nil, ErrConflict
		}
		b.Items[i].ThreadID = threadID
		var ownerThread string
		if err := tx.QueryRowContext(ctx, `SELECT thread_id FROM items WHERE id = ?`, b.Items[i].ID).Scan(&ownerThread); err == nil && ownerThread != threadID {
			return nil, ErrConflict
		}
	}
	for i := range b.Runs {
		if b.Runs[i].ThreadID != "" && b.Runs[i].ThreadID != threadID {
			return nil, ErrConflict
		}
		b.Runs[i].ThreadID = threadID
		var ownerThread string
		if err := tx.QueryRowContext(ctx, `SELECT thread_id FROM runs WHERE id = ?`, b.Runs[i].ID).Scan(&ownerThread); err == nil && ownerThread != threadID {
			return nil, ErrConflict
		}
	}
	for i := range b.Requests {
		if b.Requests[i].ThreadID != "" && b.Requests[i].ThreadID != threadID {
			return nil, ErrConflict
		}
		b.Requests[i].ThreadID = threadID
		var ownerThread string
		if err := tx.QueryRowContext(ctx, `SELECT thread_id FROM requests WHERE id = ?`, b.Requests[i].ID).Scan(&ownerThread); err == nil && ownerThread != threadID {
			return nil, ErrConflict
		}
	}
	// Check ExpectPolicy inside the transaction before applying any mutation.
	if b.ExpectPolicy != 0 {
		var curPolicy int64
		if err := tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = 'policy_version'`).Scan(&curPolicy); err != nil {
			return nil, err
		}
		if curPolicy != b.ExpectPolicy {
			return nil, fmt.Errorf("%w: policy version %d != expected %d", ErrConflict, curPolicy, b.ExpectPolicy)
		}
	}
	// The commit-boundary deadline, inside the transaction and before any row
	// is written, so an expired batch does no work; it is checked once more
	// just before the commit (below).
	if b.NotAfter != 0 {
		if now := s.now(); now > b.NotAfter {
			return nil, fmt.Errorf("%w: now %d is after %d", ErrExpired, now, b.NotAfter)
		}
	}

	// Atomic command receipt check + insert inside this transaction (873988b).
	if b.Receipt != nil {
		var exists int
		err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM receipts WHERE principal = ? AND client_id = ?`,
			b.Receipt.Principal, b.Receipt.ClientID,
		).Scan(&exists)
		if err == nil {
			return nil, fmt.Errorf("%w: receipt already exists", ErrConflict)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO receipts (principal, client_id, payload_hash, result_json, created_at)
			VALUES (?, ?, ?, ?, ?)`,
			b.Receipt.Principal, b.Receipt.ClientID, b.Receipt.PayloadHash, b.Receipt.ResultJSON, b.Receipt.CreatedAt,
		); err != nil {
			if isConstraintErr(err) {
				return nil, fmt.Errorf("%w: receipt conflict", ErrConflict)
			}
			return nil, err
		}
	}

	// T6: ExpectPending + ExpectProc compare-and-commit inside this transaction.
	// ExpectPending requires status == pending AND no answer or answerer
	// recorded yet, AND a non-empty Proc matching ExpectProc (if set).
	for _, reqID := range b.ExpectPending {
		var reqThread, reqStatus, reqProc, reqAnsweredBy string
		var reqAnswer []byte
		err := tx.QueryRowContext(ctx,
			`SELECT thread_id, status, proc, answer_json, answered_by FROM requests WHERE id = ?`, reqID,
		).Scan(&reqThread, &reqStatus, &reqProc, &reqAnswer, &reqAnsweredBy)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: request %s not found", ErrConflict, reqID)
		}
		if err != nil {
			return nil, err
		}
		if reqThread != threadID || reqStatus != agent.ReqPending {
			return nil, fmt.Errorf("%w: request %s not pending", ErrConflict, reqID)
		}
		if len(reqAnswer) > 0 || reqAnsweredBy != "" {
			return nil, fmt.Errorf("%w: request %s already decided", ErrConflict, reqID)
		}
		if reqProc == "" {
			return nil, fmt.Errorf("%w: request %s has empty process identity", ErrConflict, reqID)
		}
		if b.ExpectProc != "" && reqProc != b.ExpectProc {
			return nil, fmt.Errorf("%w: request %s proc %q != expected %q", ErrConflict, reqID, reqProc, b.ExpectProc)
		}
	}
	for i := range b.Events {
		if b.Events[i].ThreadID != "" && b.Events[i].ThreadID != threadID {
			return nil, ErrConflict
		}
		b.Events[i].ThreadID = threadID
	}
	for i := range b.Outbox {
		if b.Outbox[i].ThreadID != "" && b.Outbox[i].ThreadID != threadID {
			return nil, ErrConflict
		}
		b.Outbox[i].ThreadID = threadID
		// Outbox rows are inserted in state pending only.
		if b.Outbox[i].State == "" {
			b.Outbox[i].State = OutboxPending
		} else if b.Outbox[i].State != OutboxPending {
			return nil, fmt.Errorf("%w: outbox %s must be inserted in pending state, got %q", ErrConflict, b.Outbox[i].ID, b.Outbox[i].State)
		}
	}

	// Upsert runs.
	for _, r := range b.Runs {
		var failJSON []byte
		if r.Failure != nil {
			failJSON, err = json.Marshal(r.Failure)
			if err != nil {
				return nil, err
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO runs (
				id, thread_id, ordinal, user_item_id, status, queue_pos,
				origin, sender_thread_id, sender_mode, hop, agent_message_id,
				output_schema, output_json, requested_at, started_at, completed_at,
				failure_json, usage_json, checkpoint_before, checkpoint_after,
				decider_authority, decider_policy, decider_login, decider_node, decider_not_after,
				agent, account, model, effort, handoff_item_id, payer
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			-- The decider is written with the run and never changed: an
			-- update leaves its columns alone.
			ON CONFLICT(id) DO UPDATE SET
				ordinal = excluded.ordinal,
				user_item_id = excluded.user_item_id,
				status = excluded.status,
				queue_pos = excluded.queue_pos,
				origin = excluded.origin,
				sender_thread_id = excluded.sender_thread_id,
				sender_mode = excluded.sender_mode,
				hop = excluded.hop,
				agent_message_id = excluded.agent_message_id,
				output_schema = excluded.output_schema,
				output_json = excluded.output_json,
				requested_at = excluded.requested_at,
				started_at = excluded.started_at,
				completed_at = excluded.completed_at,
				failure_json = excluded.failure_json,
				usage_json = excluded.usage_json,
				checkpoint_before = excluded.checkpoint_before,
				checkpoint_after = excluded.checkpoint_after,
				agent = excluded.agent,
				account = excluded.account,
				model = excluded.model,
				effort = excluded.effort,
				handoff_item_id = excluded.handoff_item_id,
				payer = excluded.payer`,
			r.ID, r.ThreadID, r.Ordinal, r.UserItemID, string(r.Status), r.QueuePos,
			r.Origin, r.SenderThreadID, r.SenderMode, r.Hop, r.AgentMessageID,
			[]byte(r.OutputSchema), []byte(r.Output), r.RequestedAt, r.StartedAt, r.CompletedAt,
			failJSON, []byte(r.Usage), r.CheckpointBefore, r.CheckpointAfter,
			r.Decider.Authority, r.Decider.Policy, r.Decider.Login, r.Decider.Node, r.Decider.NotAfter,
			r.Agent, r.Account, r.Model, r.Effort, r.HandoffItemID, r.Payer,
		)
		if isConstraintErr(err) {
			return nil, ErrConflict
		}
		if err != nil {
			return nil, err
		}
	}

	// Upsert items.
	for _, it := range b.Items {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO items (
				id, thread_id, run_id, pos, type, status, parent_id,
				streaming, payload_json, body_omitted, started_at, completed_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				run_id = excluded.run_id,
				pos = excluded.pos,
				type = excluded.type,
				status = excluded.status,
				parent_id = excluded.parent_id,
				streaming = excluded.streaming,
				payload_json = excluded.payload_json,
				body_omitted = excluded.body_omitted,
				started_at = excluded.started_at,
				completed_at = excluded.completed_at,
				updated_at = excluded.updated_at`,
			it.ID, it.ThreadID, it.RunID, it.Pos, it.Type, string(it.Status), it.ParentID,
			boolToInt(it.Streaming), []byte(it.Payload), boolToInt(it.BodyOmitted),
			it.StartedAt, it.CompletedAt, it.UpdatedAt,
		)
		if isConstraintErr(err) {
			return nil, ErrConflict
		}
		if err != nil {
			return nil, err
		}
	}

	// Upsert requests with immutability and kept attribution (df71914):
	// Kind, NativeID, Proc, ThreadID, RunID, ItemID, Payload, CreatedAt are
	// immutable; Answer and AnsweredBy are never cleared or replaced once set.
	for _, q := range b.Requests {
		existing, err := scanRequest(tx.QueryRowContext(ctx, `SELECT `+reqCols+` FROM requests WHERE id = ?`, q.ID))
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO requests (
					id, thread_id, run_id, item_id, kind, status, native_id, proc,
					payload_json, answer_json, answered_by, created_at, resolved_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				q.ID, q.ThreadID, q.RunID, q.ItemID, q.Kind, q.Status, q.NativeID, q.Proc,
				[]byte(q.Payload), []byte(q.Answer), q.AnsweredBy, q.CreatedAt, q.ResolvedAt,
			)
			if isConstraintErr(err) {
				return nil, ErrConflict
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}

		// Verify immutable fields match the stored request.
		if existing.ThreadID != q.ThreadID ||
			existing.RunID != q.RunID ||
			existing.ItemID != q.ItemID ||
			existing.Kind != q.Kind ||
			existing.NativeID != q.NativeID ||
			existing.Proc != q.Proc ||
			existing.CreatedAt != q.CreatedAt ||
			!jsonEqual(existing.Payload, q.Payload) {
			return nil, fmt.Errorf("%w: immutable request field changed for %s", ErrConflict, q.ID)
		}

		// Request status moves only forward: pending -> final (resolved,
		// cancelled, expired, undeliverable). An upsert that would return a
		// final request to pending or change one final status into another
		// keeps the stored status.
		newStatus := existing.Status
		if existing.Status == agent.ReqPending && q.Status != "" {
			newStatus = q.Status
		}
		newResolvedAt := existing.ResolvedAt
		if newResolvedAt == 0 && q.ResolvedAt != 0 {
			newResolvedAt = q.ResolvedAt
		} else if existing.Status == agent.ReqPending && q.ResolvedAt != 0 {
			newResolvedAt = q.ResolvedAt
		}
		newAnswer := existing.Answer
		if len(newAnswer) == 0 && len(q.Answer) > 0 {
			newAnswer = q.Answer
		}
		newAnsweredBy := existing.AnsweredBy
		if newAnsweredBy == "" && q.AnsweredBy != "" {
			newAnsweredBy = q.AnsweredBy
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE requests SET
				status = ?, answer_json = ?, answered_by = ?, resolved_at = ?
			WHERE id = ?`,
			newStatus, []byte(newAnswer), newAnsweredBy, newResolvedAt, q.ID,
		); err != nil {
			return nil, err
		}
	}

	// Insert outbox rows (IDs must be unique).
	for _, ob := range b.Outbox {
		var redactJSON []byte
		if len(ob.Redact) > 0 {
			redactJSON, err = json.Marshal(ob.Redact)
			if err != nil {
				return nil, err
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO outbox (
				id, thread_id, kind, request_id, line_json, redact_json,
				state, reason, sent_seq, proc, created_at,
				authority, policy, login, node, not_after, quote_expires
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ob.ID, ob.ThreadID, ob.Kind, ob.RequestID, ob.Line, redactJSON,
			ob.State, ob.Reason, ob.SentSeq, ob.Proc, ob.CreatedAt,
			ob.Authority, ob.Policy, ob.Login, ob.Node, ob.NotAfter, ob.QuoteExpires,
		)
		if isConstraintErr(err) {
			return nil, ErrConflict
		}
		if err != nil {
			return nil, err
		}
	}

	// Claim the message's attachments inside this transaction: an upload is
	// either swept or referred to, never both, and never by two messages
	// (unless the same command is resent).
	for _, c := range b.Attachments {
		if c.ID == "" || c.MessageID == "" || c.Owner == "" {
			return nil, fmt.Errorf("%w: incomplete attachment claim", ErrConflict)
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE attachments SET message_id = ?, client_id = ?, remote_path = ?, sent = 1
			WHERE id = ? AND thread_id = ? AND owner = ? AND (message_id = '' OR (client_id != '' AND client_id = ?))`,
			c.MessageID, c.ClientID, c.RemotePath, c.ID, threadID, c.Owner, c.ClientID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, fmt.Errorf("%w: attachment %s cannot be claimed", ErrConflict, c.ID)
		}
	}

	// Apply forward-only outbox state transitions inside this transaction (873988b, df71914).
	for _, st := range b.OutboxStates {
		var rowThread, curState string
		var curSentSeq int64
		err := tx.QueryRowContext(ctx,
			`SELECT thread_id, state, sent_seq FROM outbox WHERE id = ?`, st.ID,
		).Scan(&rowThread, &curState, &curSentSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: outbox %s", ErrNotFound, st.ID)
		}
		if err != nil {
			return nil, err
		}
		if rowThread != threadID {
			return nil, fmt.Errorf("%w: outbox %s belongs to another thread", ErrConflict, st.ID)
		}
		if !validOutboxTransition(curState, st.State) {
			return nil, fmt.Errorf("%w: invalid outbox transition %q -> %q for %s", ErrConflict, curState, st.State, st.ID)
		}
		if st.State == OutboxSent && st.SentSeq <= 0 {
			return nil, fmt.Errorf("%w: outbox %s transition to sent requires SentSeq > 0", ErrConflict, st.ID)
		}
		nextSentSeq := curSentSeq
		if st.SentSeq > 0 {
			nextSentSeq = st.SentSeq
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE outbox SET state = ?, sent_seq = ?, reason = CASE WHEN ? != '' THEN ? ELSE reason END
			WHERE id = ?`,
			st.State, nextSentSeq, st.Reason, st.Reason, st.ID,
		); err != nil {
			return nil, err
		}
	}

	// Insert audit entries.
	for _, a := range b.Audit {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit (at, actor, role, action, thread_id, target, outcome, policy, node)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.At, a.Actor, a.Role, a.Action, a.ThreadID, a.Target, a.Outcome, a.Policy, a.Node,
		); err != nil {
			return nil, err
		}
	}

	// Score events earned by this change, in its transaction.
	for _, sc := range b.Scores {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO conductor_scores (owner, kind, key, at) VALUES (?, ?, ?, ?)`,
			sc.Owner, sc.Kind, sc.Key, sc.At); err != nil {
			return nil, err
		}
	}

	// Apply ThreadPatch, Events, and AdvanceRunnerSeq to th.
	if b.ThreadPatch != nil {
		applyThreadPatch(&th, *b.ThreadPatch)
	}
	if b.AdvanceRunnerSeq != nil && *b.AdvanceRunnerSeq > th.RunnerSeq {
		th.RunnerSeq = *b.AdvanceRunnerSeq
	}

	var assigned []agent.Event
	if len(b.Events) > 0 {
		var curSeq int64
		if err := tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = 'event_seq'`).Scan(&curSeq); err != nil {
			return nil, err
		}
		assigned = make([]agent.Event, len(b.Events))
		for i, ev := range b.Events {
			curSeq++
			ev.Seq = curSeq
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO events (seq, thread_id, kind, payload_json, at)
				VALUES (?, ?, ?, ?, ?)`,
				ev.Seq, ev.ThreadID, ev.Kind, []byte(ev.Payload), ev.At,
			); err != nil {
				return nil, err
			}
			assigned[i] = ev
		}
		if _, err := tx.ExecContext(ctx, `UPDATE meta SET v = ? WHERE k = 'event_seq'`, curSeq); err != nil {
			return nil, err
		}
		if curSeq > th.LastSeq {
			th.LastSeq = curSeq
		}
	}

	if b.ThreadPatch != nil || b.AdvanceRunnerSeq != nil || len(assigned) > 0 {
		_, err := tx.ExecContext(ctx, `
			UPDATE threads SET
				name = ?, title = ?, model = ?, effort = ?, perm_mode = ?,
				native_session_id = ?, native_opened = ?, status = ?, phase = ?,
				active_run_id = ?, pending_request_id = ?, pending_kind = ?,
				last_error = ?, last_error_class = ?, limit_reset_at = ?, offline = ?,
				last_seq = ?, runner_seq = ?, attach_gen = ?, runner_log_id = ?,
				context_tokens = ?, context_window = ?, last_line = ?,
				queued_count = ?, pinned_at = ?, settled_at = ?,
				archived_at = ?, updated_at = ?,
				machine_name = ?, runner_proc = ?, active_run_started_at = ?,
				last_run_status = ?, last_run_ended_at = ?,
				attention_kind = ?, attention_text = ?, deleting_at = ?,
				agent = ?, account = ?, natives = ?,
				switch_agent = ?, switch_account = ?, switch_model = ?, switch_effort = ?,
				background = ?, goal = ?, project_id = ?, project_seen = ?, project_lead = ?,
				switch_for = ?, home_agent = ?, home_account = ?, home_model = ?, home_effort = ?, payer = ?, away_note = ?, digest = ?, digest_to = ?, notes = ?, notes_to = ?
			WHERE id = ?`,
			th.Name, th.Title, th.Model, th.Effort, th.PermMode,
			th.NativeSessionID, boolToInt(th.NativeOpened), string(th.Status), th.Phase,
			th.ActiveRunID, th.PendingRequestID, th.PendingKind,
			th.LastError, th.LastErrorClass, th.LimitResetAt, boolToInt(th.Offline),
			th.LastSeq, th.RunnerSeq, th.AttachGen, th.RunnerLogID,
			th.ContextTokens, th.ContextWindow, th.LastLine,
			th.QueuedCount, th.PinnedAt, th.SettledAt,
			th.ArchivedAt, th.UpdatedAt,
			th.MachineName, th.RunnerProc, th.ActiveRunStartedAt,
			string(th.LastRunStatus), th.LastRunEndedAt,
			th.Attention.Kind, th.Attention.Text, th.DeletingAt,
			th.Agent, th.Account, string(th.Natives),
			th.SwitchAgent, th.SwitchAccount, th.SwitchModel, th.SwitchEffort,
			string(th.Background), string(th.Goal), th.ProjectID, th.ProjectSeen, boolToInt(th.ProjectLead),
			th.SwitchFor, th.HomeAgent, th.HomeAccount, th.HomeModel, th.HomeEffort, th.Payer, th.AwayNote, th.Digest, th.DigestTo, th.Notes, th.NotesTo, th.ID,
		)
		if isConstraintErr(err) {
			return nil, ErrConflict
		}
		if err != nil {
			return nil, err
		}
	}

	// The commit-boundary deadline again, after every query and write of the
	// batch: the work above takes time, and a session that ends during it
	// must not commit. This is the last cancellable point before the database
	// commit itself; past the deadline the deferred Rollback undoes every row
	// written above. What remains after it is the commit call, which cannot
	// be interleaved with a clock read.
	if b.NotAfter != 0 {
		if now := s.now(); now > b.NotAfter {
			return nil, fmt.Errorf("%w: now %d is after %d at the commit", ErrExpired, now, b.NotAfter)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.notifyChange()
	return assigned, nil
}

// validOutboxTransition enforces the forward-only outbox state machine:
// pending -> sent | undeliverable | unknown; unknown -> sent;
// undeliverable -> sent (late proven acknowledgement). Sent is final.
func validOutboxTransition(from, to string) bool {
	switch from {
	case OutboxPending:
		return to == OutboxSent || to == OutboxUndeliverable || to == OutboxUnknown
	case OutboxUnknown:
		return to == OutboxSent
	case OutboxUndeliverable:
		return to == OutboxSent
	case OutboxSent:
		return false
	default:
		return false
	}
}

func applyThreadPatch(t *agent.Thread, p ThreadPatch) {
	if p.Name != nil {
		t.Name = *p.Name
	}
	if p.Title != nil {
		t.Title = *p.Title
	}
	if p.Model != nil {
		t.Model = *p.Model
	}
	if p.Effort != nil {
		t.Effort = *p.Effort
	}
	if p.PermMode != nil {
		t.PermMode = *p.PermMode
	}
	if p.NativeSessionID != nil {
		t.NativeSessionID = *p.NativeSessionID
	}
	if p.Agent != nil {
		t.Agent = *p.Agent
	}
	if p.Account != nil {
		t.Account = *p.Account
	}
	if p.Natives != nil {
		t.Natives = agent.NativeList(*p.Natives)
	}
	if p.SwitchAgent != nil {
		t.SwitchAgent = *p.SwitchAgent
	}
	if p.SwitchAccount != nil {
		t.SwitchAccount = *p.SwitchAccount
	}
	if p.SwitchModel != nil {
		t.SwitchModel = *p.SwitchModel
	}
	if p.Goal != nil {
		t.Goal = agent.GoalJSON(*p.Goal)
	}
	if p.Background != nil {
		t.Background = agent.BackgroundList(*p.Background)
	}
	if p.SwitchEffort != nil {
		t.SwitchEffort = *p.SwitchEffort
	}
	if p.NativeOpened != nil {
		t.NativeOpened = *p.NativeOpened
	}
	if p.Status != nil {
		t.Status = agent.ThreadStatus(*p.Status)
	}
	if p.Phase != nil {
		t.Phase = *p.Phase
	}
	if p.ActiveRunID != nil {
		t.ActiveRunID = *p.ActiveRunID
	}
	if p.PendingRequestID != nil {
		t.PendingRequestID = *p.PendingRequestID
	}
	if p.PendingKind != nil {
		t.PendingKind = *p.PendingKind
	}
	if p.LastError != nil {
		t.LastError = *p.LastError
	}
	if p.LastErrorClass != nil {
		t.LastErrorClass = *p.LastErrorClass
	}
	if p.LimitResetAt != nil {
		t.LimitResetAt = *p.LimitResetAt
	}
	if p.Offline != nil {
		t.Offline = *p.Offline
	}
	if p.ContextTokens != nil {
		t.ContextTokens = *p.ContextTokens
	}
	if p.ContextWindow != nil {
		t.ContextWindow = *p.ContextWindow
	}
	if p.LastLine != nil {
		t.LastLine = *p.LastLine
	}
	if p.QueuedCount != nil {
		t.QueuedCount = *p.QueuedCount
	}
	// AttachGen is only ever raised; a lower value is ignored (873988b).
	if p.AttachGen != nil && *p.AttachGen > t.AttachGen {
		t.AttachGen = *p.AttachGen
	}
	if p.RunnerLogID != nil {
		t.RunnerLogID = *p.RunnerLogID
	}
	if p.RunnerProc != nil {
		t.RunnerProc = *p.RunnerProc
	}
	if p.MachineName != nil {
		t.MachineName = *p.MachineName
	}
	if p.AttentionKind != nil {
		t.Attention.Kind = *p.AttentionKind
	}
	if p.DeletingAt != nil {
		t.DeletingAt = *p.DeletingAt
	}
	if p.AttentionText != nil {
		t.Attention.Text = *p.AttentionText
	}
	if p.ActiveRunStartedAt != nil {
		t.ActiveRunStartedAt = *p.ActiveRunStartedAt
	}
	if p.LastRunStatus != nil {
		t.LastRunStatus = agent.RunStatus(*p.LastRunStatus)
	}
	if p.LastRunEndedAt != nil {
		t.LastRunEndedAt = *p.LastRunEndedAt
	}
	if p.PinnedAt != nil {
		t.PinnedAt = *p.PinnedAt
	}
	if p.ProjectID != nil {
		t.ProjectID = *p.ProjectID
	}
	if p.ProjectSeen != nil {
		t.ProjectSeen = *p.ProjectSeen
	}
	if p.ProjectLead != nil {
		t.ProjectLead = *p.ProjectLead
	}
	if p.DigestTo != nil {
		t.DigestTo = *p.DigestTo
	}
	if p.NotesTo != nil {
		t.NotesTo = *p.NotesTo
	}
	for _, f := range []struct {
		dst *string
		src *string
	}{{&t.SwitchFor, p.SwitchFor}, {&t.HomeAgent, p.HomeAgent}, {&t.HomeAccount, p.HomeAccount}, {&t.HomeModel, p.HomeModel}, {&t.HomeEffort, p.HomeEffort}, {&t.Payer, p.Payer}, {&t.AwayNote, p.AwayNote}, {&t.Digest, p.Digest}, {&t.Notes, p.Notes}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if p.SettledAt != nil {
		t.SettledAt = *p.SettledAt
	}
	if p.ArchivedAt != nil {
		t.ArchivedAt = *p.ArchivedAt
	}
	if p.UpdatedAt != 0 {
		t.UpdatedAt = p.UpdatedAt
	}
}

// --- Snapshot (single WAL read transaction, 12 R2) ---

func (s *SQLite) Snapshot(ctx context.Context, threadID string, itemLimit int) (Snapshot, error) {
	return s.snapshot(ctx, threadID, itemLimit, false)
}

// ChatSnapshot returns the visible window and its run metadata in one read
// transaction. Internal consumers of Snapshot still get the full run list.
func (s *SQLite) ChatSnapshot(ctx context.Context, threadID string, itemLimit int) (Snapshot, error) {
	return s.snapshot(ctx, threadID, itemLimit, true)
}

func (s *SQLite) snapshot(ctx context.Context, threadID string, itemLimit int, window bool) (Snapshot, error) {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()

	th, err := scanThread(tx.QueryRowContext(ctx, `SELECT `+threadCols+` FROM threads WHERE id = ?`, threadID))
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, ErrNotFound
	}
	if err != nil {
		return Snapshot{}, err
	}

	reqs, err := queryRequests(ctx, tx, `SELECT `+reqCols+` FROM requests WHERE thread_id = ? AND status = ? ORDER BY created_at ASC, id ASC`, threadID, agent.ReqPending)
	if err != nil {
		return Snapshot{}, err
	}

	items, cursor, err := listItemsTx(ctx, tx, threadID, itemLimit, "")
	if err != nil {
		return Snapshot{}, err
	}

	var runs []agent.Run
	if window {
		runs, err = pageRuns(ctx, tx, threadID, items, true)
	} else {
		runs, err = queryRuns(ctx, tx, `SELECT `+runCols+` FROM runs WHERE thread_id = ? ORDER BY ordinal ASC`, threadID)
	}
	if err != nil {
		return Snapshot{}, err
	}

	return Snapshot{
		Seq:           th.LastSeq,
		Thread:        th,
		Runs:          runs,
		Items:         items,
		Requests:      reqs,
		HistoryCursor: cursor,
	}, nil
}

// --- Runs ---

const runCols = `
	id, thread_id, ordinal, user_item_id, status, queue_pos,
	origin, sender_thread_id, sender_mode, hop, agent_message_id,
	output_schema, output_json, requested_at, started_at, completed_at,
	failure_json, usage_json, checkpoint_before, checkpoint_after,
	decider_authority, decider_policy, decider_login, decider_node, decider_not_after,
	agent, account, model, effort, handoff_item_id, payer`

func scanRun(r rowScanner) (agent.Run, error) {
	var run agent.Run
	var status string
	var outSchema, outJSON, failJSON, usageJSON []byte
	err := r.Scan(
		&run.ID, &run.ThreadID, &run.Ordinal, &run.UserItemID, &status, &run.QueuePos,
		&run.Origin, &run.SenderThreadID, &run.SenderMode, &run.Hop, &run.AgentMessageID,
		&outSchema, &outJSON, &run.RequestedAt, &run.StartedAt, &run.CompletedAt,
		&failJSON, &usageJSON, &run.CheckpointBefore, &run.CheckpointAfter,
		&run.Decider.Authority, &run.Decider.Policy, &run.Decider.Login, &run.Decider.Node, &run.Decider.NotAfter,
		&run.Agent, &run.Account, &run.Model, &run.Effort, &run.HandoffItemID, &run.Payer,
	)
	if err != nil {
		return agent.Run{}, err
	}
	run.Status = agent.RunStatus(status)
	run.OutputSchema = copyBytes(outSchema)
	run.Output = copyBytes(outJSON)
	run.Usage = copyBytes(usageJSON)
	if len(failJSON) > 0 {
		var f agent.Failure
		if err := json.Unmarshal(failJSON, &f); err != nil {
			return agent.Run{}, err
		}
		run.Failure = &f
	}
	return run, nil
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryRuns(ctx context.Context, q queryer, query string, args ...any) ([]agent.Run, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agent.Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PageRuns supplies author, model and status for previously unseen turns.
func (s *SQLite) PageRuns(ctx context.Context, threadID string, items []agent.Item) ([]agent.Run, error) {
	return pageRuns(ctx, s.reader, threadID, items, false)
}

func pageRuns(ctx context.Context, q queryer, threadID string, items []agent.Item, initial bool) ([]agent.Run, error) {
	args := []any{threadID}
	seen := map[string]bool{}
	for _, it := range items {
		if it.RunID != "" && !seen[it.RunID] {
			seen[it.RunID] = true
			args = append(args, it.RunID)
		}
	}
	if len(seen) == 0 && !initial {
		return nil, nil
	}
	filter := "0"
	if len(seen) > 0 {
		filter = "id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(seen)), ",") + ")"
	}
	if initial {
		// Keep live and queued runs even before they have a visible item.
		// A representative of each provider/payer preserves attribution
		// when the change happened before this page.
		filter += ` OR status IN ('starting','running','waiting','queued')
			OR ordinal IN (SELECT MAX(ordinal) FROM runs WHERE thread_id=? GROUP BY agent,payer)`
		args = append(args, threadID)
	}
	return queryRuns(ctx, q, `SELECT `+runCols+` FROM runs WHERE thread_id=? AND (`+filter+`) ORDER BY ordinal ASC`, args...)
}

func (s *SQLite) GetRun(ctx context.Context, id string) (agent.Run, error) {
	r, err := scanRun(s.reader.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Run{}, ErrNotFound
	}
	return r, err
}

func (s *SQLite) ListRuns(ctx context.Context, threadID string) ([]agent.Run, error) {
	return queryRuns(ctx, s.reader, `SELECT `+runCols+` FROM runs WHERE thread_id = ? ORDER BY ordinal ASC`, threadID)
}

func (s *SQLite) RunStartedAfter(ctx context.Context, threadID string, at int64) (bool, error) {
	var found bool
	err := s.reader.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs WHERE thread_id = ? AND started_at > ?)`, threadID, at).Scan(&found)
	return found, err
}

func (s *SQLite) NextQueuedRun(ctx context.Context, threadID string) (agent.Run, bool, error) {
	r, err := scanRun(s.reader.QueryRowContext(ctx,
		`SELECT `+runCols+` FROM runs WHERE thread_id = ? AND status = ? ORDER BY queue_pos ASC, ordinal ASC LIMIT 1`,
		threadID, string(agent.RunQueued),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Run{}, false, nil
	}
	if err != nil {
		return agent.Run{}, false, err
	}
	return r, true, nil
}

// --- Items ---

const itemCols = `
	id, thread_id, run_id, pos, type, status, parent_id,
	streaming, payload_json, body_omitted, started_at, completed_at, updated_at`

func scanItem(r rowScanner) (agent.Item, error) {
	var it agent.Item
	var status string
	var streaming, bodyOmitted int
	var payload []byte
	err := r.Scan(
		&it.ID, &it.ThreadID, &it.RunID, &it.Pos, &it.Type, &status, &it.ParentID,
		&streaming, &payload, &bodyOmitted, &it.StartedAt, &it.CompletedAt, &it.UpdatedAt,
	)
	if err != nil {
		return agent.Item{}, err
	}
	it.Status = agent.ItemStatus(status)
	it.Streaming = streaming != 0
	it.BodyOmitted = bodyOmitted != 0
	it.Payload = copyBytes(payload)
	return it, nil
}

type itemCursor struct {
	T string `json:"t"`
	P int64  `json:"p"`
	I string `json:"i"`
}

func encodeCursor(threadID string, pos int64, id string) string {
	raw, _ := json.Marshal(itemCursor{T: threadID, P: pos, I: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(threadID, cur string) (int64, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cur)
	if err != nil {
		return 0, "", ErrConflict
	}
	var c itemCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.T == "" || c.I == "" || c.T != threadID {
		return 0, "", ErrConflict
	}
	return c.P, c.I, nil
}

func listItemsTx(ctx context.Context, q queryer, threadID string, limit int, before string) ([]agent.Item, string, error) {
	var args []any
	var sb strings.Builder
	sb.WriteString("SELECT " + itemCols + " FROM items WHERE thread_id = ?")
	args = append(args, threadID)

	if before != "" {
		pos, id, err := decodeCursor(threadID, before)
		if err != nil {
			return nil, "", err
		}
		sb.WriteString(" AND (pos < ? OR (pos = ? AND id < ?))")
		args = append(args, pos, pos, id)
	}

	if limit > 0 {
		sb.WriteString(" ORDER BY pos DESC, id DESC LIMIT ?")
		args = append(args, limit+1)
	} else {
		sb.WriteString(" ORDER BY pos ASC, id ASC")
	}

	rows, err := q.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var items []agent.Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, "", err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}

	if limit <= 0 {
		return items, "", nil
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	// Reverse to ascending (pos, id) order.
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	next := ""
	if hasMore && len(items) > 0 {
		next = encodeCursor(threadID, items[0].Pos, items[0].ID)
	}
	return items, next, nil
}

// RecentDialogue returns only the message fields used by Home and the
// watcher. Limit the indexed timeline first, so a long stretch of tool
// calls cannot resurrect a question outside the last 40 items.
func (s *SQLite) RecentDialogue(ctx context.Context, threadID string) ([]agent.Item, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT type, CASE WHEN type = ? THEN payload_json END, started_at, completed_at, updated_at
		FROM items WHERE thread_id = ? ORDER BY pos DESC, id DESC LIMIT 40`,
		agent.ItemAssistantMessage, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []agent.Item
	for rows.Next() {
		var it agent.Item
		var payload []byte
		if err := rows.Scan(&it.Type, &payload, &it.StartedAt, &it.CompletedAt, &it.UpdatedAt); err != nil {
			return nil, err
		}
		if it.Type == agent.ItemUserMessage || it.Type == agent.ItemAssistantMessage {
			it.Payload = payload
			items = append(items, it)
		}
	}
	slices.Reverse(items)
	return items, rows.Err()
}

func (s *SQLite) ListItems(ctx context.Context, threadID string, limit int, before string) ([]agent.Item, string, error) {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM threads WHERE id = ?`, threadID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	} else if err != nil {
		return nil, "", err
	}
	return listItemsTx(ctx, tx, threadID, limit, before)
}

func (s *SQLite) GetItem(ctx context.Context, id string) (agent.Item, error) {
	it, err := scanItem(s.reader.QueryRowContext(ctx, `SELECT `+itemCols+` FROM items WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Item{}, ErrNotFound
	}
	return it, err
}

// --- Requests ---

const reqCols = `
	id, thread_id, run_id, item_id, kind, status, native_id, proc,
	payload_json, answer_json, answered_by, created_at, resolved_at`

func scanRequest(r rowScanner) (agent.Request, error) {
	var q agent.Request
	var payload, answer []byte
	err := r.Scan(
		&q.ID, &q.ThreadID, &q.RunID, &q.ItemID, &q.Kind, &q.Status, &q.NativeID, &q.Proc,
		&payload, &answer, &q.AnsweredBy, &q.CreatedAt, &q.ResolvedAt,
	)
	if err != nil {
		return agent.Request{}, err
	}
	q.Payload = copyBytes(payload)
	q.Answer = copyBytes(answer)
	return q, nil
}

func queryRequests(ctx context.Context, q queryer, query string, args ...any) ([]agent.Request, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agent.Request
	for rows.Next() {
		req, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, rows.Err()
}

func (s *SQLite) GetRequest(ctx context.Context, id string) (agent.Request, error) {
	q, err := scanRequest(s.reader.QueryRowContext(ctx, `SELECT `+reqCols+` FROM requests WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Request{}, ErrNotFound
	}
	return q, err
}

func (s *SQLite) ListPendingRequests(ctx context.Context, threadID string) ([]agent.Request, error) {
	return queryRequests(ctx, s.reader,
		`SELECT `+reqCols+` FROM requests WHERE thread_id = ? AND status = ? ORDER BY created_at ASC, id ASC`,
		threadID, agent.ReqPending,
	)
}

// --- Events ---

func (s *SQLite) AppendEvent(ctx context.Context, ev agent.Event) (agent.Event, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return agent.Event{}, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM threads WHERE id = ?`, ev.ThreadID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return agent.Event{}, ErrNotFound
	} else if err != nil {
		return agent.Event{}, err
	}

	var curSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = 'event_seq'`).Scan(&curSeq); err != nil {
		return agent.Event{}, err
	}
	curSeq++
	ev.Seq = curSeq

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO events (seq, thread_id, kind, payload_json, at) VALUES (?, ?, ?, ?, ?)`,
		ev.Seq, ev.ThreadID, ev.Kind, []byte(ev.Payload), ev.At,
	); err != nil {
		return agent.Event{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET v = ? WHERE k = 'event_seq'`, curSeq); err != nil {
		return agent.Event{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE threads SET last_seq = MAX(last_seq, ?) WHERE id = ?`, curSeq, ev.ThreadID); err != nil {
		return agent.Event{}, err
	}
	if err := tx.Commit(); err != nil {
		return agent.Event{}, err
	}
	s.notifyChange()
	return ev, nil
}

func (s *SQLite) ListEventsAfter(ctx context.Context, threadID string, afterSeq int64, maxCount, maxBytes int) ([]agent.Event, ReplayOutcome, error) {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, ReplayOK, err
	}
	defer tx.Rollback()

	var prunedThrough int64
	if threadID == "" {
		if err := tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = 'pruned_through_seq'`).Scan(&prunedThrough); err != nil {
			return nil, ReplayOK, err
		}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT pruned_through_seq FROM threads WHERE id = ?`, threadID).Scan(&prunedThrough)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, ReplayOK, err
		}
	}
	if prunedThrough > 0 && afterSeq < prunedThrough {
		return nil, ReplayPruned, nil
	}

	var rows *sql.Rows
	if threadID == "" {
		rows, err = tx.QueryContext(ctx, `SELECT seq, thread_id, kind, payload_json, at FROM events WHERE seq > ? ORDER BY seq ASC`, afterSeq)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT seq, thread_id, kind, payload_json, at FROM events WHERE thread_id = ? AND seq > ? ORDER BY seq ASC`, threadID, afterSeq)
	}
	if err != nil {
		return nil, ReplayOK, err
	}
	defer rows.Close()

	var out []agent.Event
	totalBytes := 0
	for rows.Next() {
		var ev agent.Event
		var payload []byte
		if err := rows.Scan(&ev.Seq, &ev.ThreadID, &ev.Kind, &payload, &ev.At); err != nil {
			return nil, ReplayOK, err
		}
		ev.Payload = copyBytes(payload)
		totalBytes += len(ev.Payload)
		out = append(out, ev)
		if (maxCount > 0 && len(out) > maxCount) || (maxBytes > 0 && totalBytes > maxBytes) {
			return nil, ReplayOverflow, nil
		}
	}
	return out, ReplayOK, rows.Err()
}

func (s *SQLite) PruneEventsBefore(ctx context.Context, cutoffMs int64) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Record per-thread pruned_through_seq before deleting.
	if _, err := tx.ExecContext(ctx, `
		UPDATE threads
		SET pruned_through_seq = MAX(
			pruned_through_seq,
			COALESCE((SELECT MAX(seq) FROM events WHERE events.thread_id = threads.id AND events.at < ?), 0)
		)
		WHERE id IN (SELECT DISTINCT thread_id FROM events WHERE at < ?)`,
		cutoffMs, cutoffMs,
	); err != nil {
		return 0, err
	}

	// Record global pruned_through_seq before deleting.
	var maxPruned sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM events WHERE at < ?`, cutoffMs).Scan(&maxPruned); err != nil {
		return 0, err
	}
	if maxPruned.Valid {
		if _, err := tx.ExecContext(ctx,
			`UPDATE meta SET v = MAX(v, ?) WHERE k = 'pruned_through_seq'`,
			maxPruned.Int64,
		); err != nil {
			return 0, err
		}
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM events WHERE at < ?`, cutoffMs)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// --- Outbox ---

func (s *SQLite) PendingOutbox(ctx context.Context, threadID string) ([]OutboxEntry, error) {
	return s.outboxByState(ctx, threadID, OutboxPending)
}

func (s *SQLite) UnknownOutbox(ctx context.Context, threadID string) ([]OutboxEntry, error) {
	return s.outboxByState(ctx, threadID, OutboxUnknown)
}

func (s *SQLite) outboxByState(ctx context.Context, threadID, state string) ([]OutboxEntry, error) {
	return s.queryOutbox(ctx, `
		SELECT id, thread_id, kind, request_id, line_json, redact_json, state, reason, sent_seq, proc, created_at,
			authority, policy, login, node, not_after, quote_expires
		FROM outbox WHERE thread_id = ? AND state = ? ORDER BY seq ASC`,
		threadID, state,
	)
}

func (s *SQLite) ListOutbox(ctx context.Context, threadID string) ([]OutboxEntry, error) {
	return s.queryOutbox(ctx, `
		SELECT id, thread_id, kind, request_id, line_json, redact_json, state, reason, sent_seq, proc, created_at,
			authority, policy, login, node, not_after, quote_expires
		FROM outbox WHERE thread_id = ? ORDER BY seq ASC`,
		threadID,
	)
}

func (s *SQLite) queryOutbox(ctx context.Context, query string, args ...any) ([]OutboxEntry, error) {
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []OutboxEntry
	for rows.Next() {
		var e OutboxEntry
		var line, redactJSON []byte
		if err := rows.Scan(&e.ID, &e.ThreadID, &e.Kind, &e.RequestID, &line, &redactJSON, &e.State, &e.Reason, &e.SentSeq, &e.Proc, &e.CreatedAt,
			&e.Authority, &e.Policy, &e.Login, &e.Node, &e.NotAfter, &e.QuoteExpires); err != nil {
			return nil, err
		}
		e.Line = copyBytes(line)
		if len(redactJSON) > 0 {
			_ = json.Unmarshal(redactJSON, &e.Redact)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- Command receipts ---

func (s *SQLite) GetReceipt(ctx context.Context, principal, clientID string) (Receipt, bool, error) {
	var r Receipt
	var resJSON []byte
	err := s.reader.QueryRowContext(ctx, `
		SELECT principal, client_id, payload_hash, result_json, created_at
		FROM receipts WHERE principal = ? AND client_id = ?`,
		principal, clientID,
	).Scan(&r.Principal, &r.ClientID, &r.PayloadHash, &resJSON, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, false, nil
	}
	if err != nil {
		return Receipt{}, false, err
	}
	r.ResultJSON = copyBytes(resJSON)
	return r, true, nil
}

func (s *SQLite) PutReceipt(ctx context.Context, r Receipt) (Receipt, bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, false, err
	}
	defer tx.Rollback()

	var existing Receipt
	var resJSON []byte
	err = tx.QueryRowContext(ctx, `
		SELECT principal, client_id, payload_hash, result_json, created_at
		FROM receipts WHERE principal = ? AND client_id = ?`,
		r.Principal, r.ClientID,
	).Scan(&existing.Principal, &existing.ClientID, &existing.PayloadHash, &resJSON, &existing.CreatedAt)
	if err == nil {
		existing.ResultJSON = copyBytes(resJSON)
		if existing.PayloadHash != r.PayloadHash {
			return existing, true, ErrConflict
		}
		return existing, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, false, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO receipts (principal, client_id, payload_hash, result_json, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		r.Principal, r.ClientID, r.PayloadHash, r.ResultJSON, r.CreatedAt,
	); err != nil {
		return Receipt{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Receipt{}, false, err
	}
	r.ResultJSON = copyBytes(r.ResultJSON)
	return r, false, nil
}

func (s *SQLite) PruneReceiptsBefore(ctx context.Context, cutoffMs int64) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	res, err := s.writer.ExecContext(ctx, `DELETE FROM receipts WHERE created_at < ?`, cutoffMs)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- Audit ---

func (s *SQLite) AppendAudit(ctx context.Context, e AuditEntry) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO audit (at, actor, role, action, thread_id, target, outcome, policy, node)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At, e.Actor, e.Role, e.Action, e.ThreadID, e.Target, e.Outcome, e.Policy, e.Node,
	)
	return err
}

func (s *SQLite) ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error) {
	var conds []string
	var args []any

	q := `SELECT a.at, a.actor, a.role, a.action, a.thread_id, a.target, a.outcome, a.policy, a.node FROM audit a`
	if f.Owner != "" {
		q += ` JOIN threads t ON t.id = a.thread_id`
		conds = append(conds, "t.owner = ?")
		args = append(args, f.Owner)
	}
	if f.ThreadID != "" {
		conds = append(conds, "a.thread_id = ?")
		args = append(args, f.ThreadID)
	}
	if f.SinceMs > 0 {
		conds = append(conds, "a.at >= ?")
		args = append(args, f.SinceMs)
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	if f.Limit > 0 {
		q += " ORDER BY a.id DESC LIMIT ?"
		args = append(args, f.Limit)
	} else {
		q += " ORDER BY a.id ASC"
	}

	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.At, &e.Actor, &e.Role, &e.Action, &e.ThreadID, &e.Target, &e.Outcome, &e.Policy, &e.Node); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if f.Limit > 0 {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, nil
}

// --- Policy and machine accounts ---

func (s *SQLite) PolicyVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.reader.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = 'policy_version'`).Scan(&v)
	return v, err
}

func (s *SQLite) BumpPolicyVersion(ctx context.Context) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var v int64
	if err := tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = 'policy_version'`).Scan(&v); err != nil {
		return 0, err
	}
	v++
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET v = ? WHERE k = 'policy_version'`, v); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.notifyChange()
	return v, nil
}

// ClaimMachineAccount binds a machine account to owner.
// Note: although the parameter and column are named sshUser / ssh_user, the
// claim key is the canonical machine identifier and the EFFECTIVE OS identity
// resolved on that machine (docs/chat/12-review-resolutions.md T3).
func (s *SQLite) ReleaseMachineAccounts(ctx context.Context, machine, owner string) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `DELETE FROM machine_accounts WHERE machine = ? AND owner = ?`, machine, owner)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *SQLite) ClaimMachineAccount(ctx context.Context, machine, sshUser, owner string) (string, bool, error) {
	if machine == "" || sshUser == "" || owner == "" {
		return "", false, ErrConflict
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO machine_accounts(machine, ssh_user, owner) VALUES (?, ?, ?)`,
		machine, sshUser, owner,
	); err != nil {
		return "", false, err
	}
	var current string
	if err := tx.QueryRowContext(ctx,
		`SELECT owner FROM machine_accounts WHERE machine = ? AND ssh_user = ?`,
		machine, sshUser,
	).Scan(&current); err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return current, current == owner, nil
}

// MachineAccountOwner reports the owner holding the claim for (machine,
// sshUser), if any, without creating or modifying a claim.
// GetLedger implements Store.
func (s *SQLite) GetLedger(ctx context.Context, owner string) (string, int64, error) {
	var body string
	var at int64
	err := s.reader.QueryRowContext(ctx, `SELECT body, updated_at FROM conductor_ledger WHERE owner = ?`, owner).Scan(&body, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, ErrNotFound
	}
	return body, at, err
}

// PutLedger implements Store.
func (s *SQLite) PutLedger(ctx context.Context, owner, body string, at int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO conductor_ledger (owner, body, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(owner) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at`, owner, body, at)
	return err
}

func (s *SQLite) MachineAccountOwner(ctx context.Context, machine, sshUser string) (string, bool, error) {
	if machine == "" || sshUser == "" {
		return "", false, nil
	}
	var owner string
	err := s.reader.QueryRowContext(ctx,
		`SELECT owner FROM machine_accounts WHERE machine = ? AND ssh_user = ?`,
		machine, sshUser,
	).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return owner, true, nil
}

// --- Attachments ---

// CreateMedia records m. A record with m's id already there is kept and is
// no error (the same picture again, from a replay).
func (s *SQLite) CreateMedia(ctx context.Context, m agent.MediaFile) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT OR IGNORE INTO media (id, thread_id, owner, item_id, source, name, mime, size, sha256, path, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ThreadID, m.Owner, m.ItemID, m.Source, m.Name, m.Mime, m.Size, m.SHA256, m.Path, m.CreatedAt)
	if isConstraintErr(err) {
		return ErrNotFound // the thread is gone
	}
	return err
}

// GetMedia returns the media record id, or ErrNotFound.
func (s *SQLite) GetMedia(ctx context.Context, id string) (agent.MediaFile, error) {
	var m agent.MediaFile
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, thread_id, owner, item_id, source, name, mime, size, sha256, path, created_at
		FROM media WHERE id = ?`, id).Scan(
		&m.ID, &m.ThreadID, &m.Owner, &m.ItemID, &m.Source, &m.Name, &m.Mime, &m.Size, &m.SHA256, &m.Path, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	m.Kind = agent.MediaKind(m.Mime)
	return m, err
}

// ListMediaPaths returns the stored file name of every media record.
func (s *SQLite) ListMediaPaths(ctx context.Context) (map[string]bool, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT path FROM media`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

// PutPushSubscription implements Store.
func (s *SQLite) PutPushSubscription(ctx context.Context, p PushSubscription) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO push_subscriptions (endpoint, login, p256dh, auth, label, created_at, tz) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET
			p256dh = excluded.p256dh, auth = excluded.auth, label = excluded.label, tz = excluded.tz,
			created_at = CASE WHEN push_subscriptions.login = excluded.login THEN push_subscriptions.created_at ELSE excluded.created_at END,
			login = excluded.login`,
		p.Endpoint, p.Login, p.P256dh, p.Auth, p.Label, p.CreatedAt, p.TZ)
	return err
}

// ListPushSubscriptions implements Store.
func (s *SQLite) ListPushSubscriptions(ctx context.Context, login string) ([]PushSubscription, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT endpoint, login, p256dh, auth, label, created_at, tz FROM push_subscriptions
		WHERE login = ? ORDER BY created_at, endpoint`, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushSubscription
	for rows.Next() {
		var p PushSubscription
		if err := rows.Scan(&p.Endpoint, &p.Login, &p.P256dh, &p.Auth, &p.Label, &p.CreatedAt, &p.TZ); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePushSubscription implements Store.
func (s *SQLite) DeletePushSubscription(ctx context.Context, login, endpoint string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ? AND login = ?`, endpoint, login)
	return err
}

// AddConductorActivity implements Store.
func (s *SQLite) AddConductorActivity(ctx context.Context, a ConductorActivity) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO conductor_activity (owner, at, kind, chat_id, chat_name, text) VALUES (?, ?, ?, ?, ?, ?)`,
		a.Owner, a.At, a.Kind, a.ChatID, a.ChatName, a.Text)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM conductor_activity WHERE owner = ? AND id <= (
			SELECT id FROM conductor_activity WHERE owner = ? ORDER BY id DESC LIMIT 1 OFFSET ?)`,
		a.Owner, a.Owner, ConductorActivityKeep); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// ListConductorActivity implements Store.
func (s *SQLite) ListConductorActivity(ctx context.Context, f ActivityFilter) ([]ConductorActivity, error) {
	limit := f.Limit
	if limit <= 0 || limit > ConductorActivityKeep*4 {
		limit = ConductorActivityKeep
	}
	before := f.Before
	if before <= 0 {
		before = math.MaxInt64
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, owner, at, kind, chat_id, chat_name, text FROM conductor_activity
		WHERE owner = ? AND id < ? AND at > ? ORDER BY id DESC LIMIT ?`, f.Owner, before, f.SinceAt, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConductorActivity
	for rows.Next() {
		var a ConductorActivity
		if err := rows.Scan(&a.ID, &a.Owner, &a.At, &a.Kind, &a.ChatID, &a.ChatName, &a.Text); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetBriefAt implements Store.
func (s *SQLite) GetBriefAt(ctx context.Context, owner string) (int64, error) {
	var at int64
	err := s.reader.QueryRowContext(ctx, `SELECT at FROM conductor_briefs WHERE owner = ?`, owner).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return at, err
}

// PutBriefAt implements Store.
func (s *SQLite) PutBriefAt(ctx context.Context, owner string, at int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO conductor_briefs (owner, at) VALUES (?, ?)
		ON CONFLICT(owner) DO UPDATE SET at = excluded.at`, owner, at)
	return err
}

func (s *SQLite) CreateAttachment(ctx context.Context, a agent.Attachment) error {
	if !s.attachments {
		return ErrAttachmentsOff
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO attachments (
			id, thread_id, owner, name, mime, size, kind, inline_flag,
			path, remote_path, sent, created_at, declared_mime, sha256, message_id, client_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.ThreadID, a.Owner, a.Name, a.Mime, a.Size, a.Kind, boolToInt(a.Inline),
		a.Path, a.RemotePath, boolToInt(a.Sent), a.CreatedAt, a.DeclaredMime, a.SHA256, a.MessageID, a.ClientID,
	)
	if isConstraintErr(err) {
		return ErrConflict
	}
	return err
}

const attachmentCols = `id, thread_id, owner, name, mime, size, kind, inline_flag,
	path, remote_path, sent, created_at, declared_mime, sha256, message_id, client_id`

func scanAttachment(r rowScanner) (agent.Attachment, error) {
	var a agent.Attachment
	var inlineFlag, sent int
	err := r.Scan(
		&a.ID, &a.ThreadID, &a.Owner, &a.Name, &a.Mime, &a.Size, &a.Kind, &inlineFlag,
		&a.Path, &a.RemotePath, &sent, &a.CreatedAt, &a.DeclaredMime, &a.SHA256, &a.MessageID, &a.ClientID,
	)
	a.Inline = inlineFlag != 0
	a.Sent = sent != 0
	return a, err
}

func (s *SQLite) GetAttachment(ctx context.Context, id string) (agent.Attachment, error) {
	if !s.attachments {
		return agent.Attachment{}, ErrAttachmentsOff
	}
	a, err := scanAttachment(s.reader.QueryRowContext(ctx, `SELECT `+attachmentCols+` FROM attachments WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Attachment{}, ErrNotFound
	}
	if err != nil {
		return agent.Attachment{}, err
	}
	return a, nil
}

func (s *SQLite) ListAttachments(ctx context.Context, f AttachmentFilter) ([]agent.Attachment, error) {
	if !s.attachments {
		return nil, ErrAttachmentsOff
	}
	q := `SELECT ` + attachmentCols + ` FROM attachments WHERE 1 = 1`
	var args []any
	if f.ThreadID != "" {
		q += ` AND thread_id = ?`
		args = append(args, f.ThreadID)
	}
	if f.UnclaimedBefore != 0 {
		q += ` AND message_id = '' AND created_at < ?`
		args = append(args, f.UnclaimedBefore)
	}
	q += ` ORDER BY created_at, id`
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agent.Attachment
	for rows.Next() {
		a, err := scanAttachment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *SQLite) DeleteAttachment(ctx context.Context, id string, unclaimedOnly bool) error {
	if !s.attachments {
		return ErrAttachmentsOff
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	q := `DELETE FROM attachments WHERE id = ?`
	if unclaimedOnly {
		q += ` AND message_id = ''`
	}
	res, err := s.writer.ExecContext(ctx, q, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists int
	if err := s.writer.QueryRowContext(ctx, `SELECT 1 FROM attachments WHERE id = ?`, id).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	return fmt.Errorf("%w: attachment %s is referred to by a message", ErrConflict, id)
}

func (s *SQLite) AttachmentBytes(ctx context.Context, threadID string) (thread, total int64, err error) {
	if !s.attachments {
		return 0, 0, ErrAttachmentsOff
	}
	err = s.reader.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(CASE WHEN thread_id = ? THEN size ELSE 0 END), 0), COALESCE(SUM(size), 0) FROM attachments`,
		threadID).Scan(&thread, &total)
	return thread, total, err
}

func (s *SQLite) MarkAttachmentSent(ctx context.Context, id, remotePath string) error {
	if !s.attachments {
		return ErrAttachmentsOff
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	res, err := s.writer.ExecContext(ctx, `UPDATE attachments SET sent = 1, remote_path = ? WHERE id = ?`, remotePath, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Agent messages ---

const msgCols = `
	id, COALESCE(request_key, ''), from_thread, to_thread, text, expect_reply,
	output_schema, state, run_id, reply_text, reply_json, hop, created_at, replied_at`

func scanAgentMessage(r rowScanner) (agent.AgentMessage, error) {
	var m agent.AgentMessage
	var expectReply int
	var outSchema, replyJSON []byte
	err := r.Scan(
		&m.ID, &m.RequestKey, &m.FromThread, &m.ToThread, &m.Text, &expectReply,
		&outSchema, &m.State, &m.RunID, &m.ReplyText, &replyJSON, &m.Hop, &m.CreatedAt, &m.RepliedAt,
	)
	if err != nil {
		return agent.AgentMessage{}, err
	}
	m.ExpectReply = expectReply != 0
	m.OutputSchema = copyBytes(outSchema)
	m.ReplyJSON = copyBytes(replyJSON)
	return m, nil
}

func (s *SQLite) CreateAgentMessage(ctx context.Context, m agent.AgentMessage) (agent.AgentMessage, bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return agent.AgentMessage{}, false, err
	}
	defer tx.Rollback()

	if m.RequestKey != "" {
		existing, err := scanAgentMessage(tx.QueryRowContext(ctx,
			`SELECT `+msgCols+` FROM agent_messages WHERE request_key = ?`, m.RequestKey,
		))
		if err == nil {
			return existing, false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return agent.AgentMessage{}, false, err
		}
	}

	var reqKey any
	if m.RequestKey != "" {
		reqKey = m.RequestKey
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO agent_messages (
			id, request_key, from_thread, to_thread, text, expect_reply,
			output_schema, state, run_id, reply_text, reply_json, hop, created_at, replied_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, reqKey, m.FromThread, m.ToThread, m.Text, boolToInt(m.ExpectReply),
		[]byte(m.OutputSchema), m.State, m.RunID, m.ReplyText, []byte(m.ReplyJSON), m.Hop, m.CreatedAt, m.RepliedAt,
	)
	if isConstraintErr(err) {
		return agent.AgentMessage{}, false, ErrConflict
	}
	if err != nil {
		return agent.AgentMessage{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return agent.AgentMessage{}, false, err
	}
	return m, true, nil
}

func (s *SQLite) GetAgentMessage(ctx context.Context, id string) (agent.AgentMessage, error) {
	m, err := scanAgentMessage(s.reader.QueryRowContext(ctx, `SELECT `+msgCols+` FROM agent_messages WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.AgentMessage{}, ErrNotFound
	}
	return m, err
}

func (s *SQLite) UpdateAgentMessage(ctx context.Context, m agent.AgentMessage) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	res, err := s.writer.ExecContext(ctx, `
		UPDATE agent_messages SET
			state = ?, run_id = ?, reply_text = ?, reply_json = ?, replied_at = ?
		WHERE id = ?`,
		m.State, m.RunID, m.ReplyText, []byte(m.ReplyJSON), m.RepliedAt, m.ID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLite) ListOpenAgentMessages(ctx context.Context, toThread string) ([]agent.AgentMessage, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT `+msgCols+` FROM agent_messages
		WHERE to_thread = ? AND state IN (?, ?, ?)
		ORDER BY created_at ASC, id ASC`,
		toThread, agent.MsgQueued, agent.MsgDelivered, agent.MsgNeedsHuman,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []agent.AgentMessage
	for rows.Next() {
		m, err := scanAgentMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *SQLite) CountPairMessagesSince(ctx context.Context, threadA, threadB string, sinceMs int64) (int, error) {
	var n int
	err := s.reader.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM agent_messages
		WHERE ((from_thread = ? AND to_thread = ?) OR (from_thread = ? AND to_thread = ?))
		  AND created_at >= ?`,
		threadA, threadB, threadB, threadA, sinceMs,
	).Scan(&n)
	return n, err
}

// AddConductorTimer implements Store.
func (s *SQLite) AddConductorTimer(ctx context.Context, t ConductorTimer) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `INSERT INTO conductor_timers (owner, at, text, created_at, message, dest) VALUES (?, ?, ?, ?, ?, ?)`,
		t.Owner, t.At, t.Text, t.CreatedAt, t.Message, t.Dest)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *SQLite) timers(ctx context.Context, q string, args ...any) ([]ConductorTimer, error) {
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConductorTimer
	for rows.Next() {
		var t ConductorTimer
		if err := rows.Scan(&t.ID, &t.Owner, &t.At, &t.Text, &t.CreatedAt, &t.FiredAt, &t.DeliveredAt, &t.Message, &t.Dest); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListConductorTimers implements Store.
func (s *SQLite) ListConductorTimers(ctx context.Context, owner string) ([]ConductorTimer, error) {
	return s.timers(ctx, `SELECT id, owner, at, text, created_at, fired_at, delivered_at, message, dest FROM conductor_timers
		WHERE owner = ? AND delivered_at = 0 ORDER BY at, id`, owner)
}

// DueConductorTimers implements Store.
func (s *SQLite) DueConductorTimers(ctx context.Context, now, staleBefore int64) ([]ConductorTimer, error) {
	return s.timers(ctx, `SELECT id, owner, at, text, created_at, fired_at, delivered_at, message, dest FROM conductor_timers
		WHERE delivered_at = 0 AND at <= ? AND fired_at < ? ORDER BY at, id`, now, staleBefore)
}

// ClaimConductorTimer implements Store.
func (s *SQLite) ClaimConductorTimer(ctx context.Context, id, at, staleBefore int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `UPDATE conductor_timers SET fired_at = ?
		WHERE id = ? AND delivered_at = 0 AND fired_at < ?`, at, id, staleBefore)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeliveredConductorTimer implements Store.
func (s *SQLite) DeliveredConductorTimer(ctx context.Context, id, claimedAt, at int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `UPDATE conductor_timers SET delivered_at = ?
		WHERE id = ? AND fired_at = ? AND delivered_at = 0`, at, id, claimedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// CancelConductorTimer implements Store.
func (s *SQLite) CancelConductorTimer(ctx context.Context, owner string, id int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `DELETE FROM conductor_timers WHERE id = ? AND owner = ? AND delivered_at = 0`, id, owner)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// AddDecision implements Store.
func (s *SQLite) AddDecision(ctx context.Context, d Decision) (int64, error) {
	opts, err := json.Marshal(d.Options)
	if err != nil {
		return 0, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `INSERT INTO conductor_decisions (owner, title, context, options, chat_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, d.Owner, d.Title, d.Context, string(opts), d.ChatID, d.CreatedAt)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func scanDecision(r rowScanner) (Decision, error) {
	var d Decision
	var opts string
	if err := r.Scan(&d.ID, &d.Owner, &d.Title, &d.Context, &opts, &d.ChatID, &d.CreatedAt, &d.ClosedAt, &d.Answer, &d.PendingAt, &d.PendingDest, &d.PendingCaller, &d.PendingAttempt,
		&d.Chosen, &d.GrantUsedAt, &d.GrantAttempt, &d.ChosenAt, &d.GrantSentAt, &d.GrantText, &d.ChosenUntil); err != nil {
		return Decision{}, err
	}
	_ = json.Unmarshal([]byte(opts), &d.Options)
	return d, nil
}

const decisionCols = `id, owner, title, context, options, chat_id, created_at, closed_at, answer, pending_at, pending_dest, pending_caller, pending_attempt, chosen, grant_used_at, grant_attempt, chosen_at, grant_sent_at, grant_text, chosen_until`

// ListOpenDecisions implements Store.
func (s *SQLite) ListOpenDecisions(ctx context.Context, owner string) ([]Decision, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+decisionCols+` FROM conductor_decisions
		WHERE owner = ? AND closed_at = 0 AND pending_at = 0 ORDER BY id DESC`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListAnsweredDecisions implements Store.
func (s *SQLite) ListAnsweredDecisions(ctx context.Context, owner string, since int64) ([]Decision, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+decisionCols+` FROM conductor_decisions
		WHERE owner = ? AND closed_at >= ? AND closed_at != 0 AND answer != '' ORDER BY closed_at DESC LIMIT 50`, owner, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDecision implements Store.
func (s *SQLite) GetDecision(ctx context.Context, id int64) (Decision, error) {
	d, err := scanDecision(s.reader.QueryRowContext(ctx, `SELECT `+decisionCols+` FROM conductor_decisions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Decision{}, ErrNotFound
	}
	return d, err
}

// CloseDecision implements Store.
func (s *SQLite) CloseDecision(ctx context.Context, owner string, id int64, answer string, at int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `UPDATE conductor_decisions SET closed_at = ?, answer = ?
		WHERE id = ? AND owner = ? AND closed_at = 0 AND pending_at = 0`, at, answer, id, owner)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ReserveDecision implements Store.
func (s *SQLite) ReserveDecision(ctx context.Context, owner string, id int64, answer, chosen string, chosenUntil int64, dest, caller, attempt string, at int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	chosenAt := int64(0)
	if chosen != "" {
		chosenAt = at
	}
	res, err := s.writer.ExecContext(ctx, `UPDATE conductor_decisions SET pending_at = ?, answer = ?, chosen = ?, chosen_at = ?, chosen_until = ?, pending_dest = ?, pending_caller = ?, pending_attempt = ?,
		grant_used_at = 0, grant_attempt = '', grant_sent_at = 0, grant_text = ''
		WHERE id = ? AND owner = ? AND closed_at = 0 AND pending_at = 0`, at, answer, chosen, chosenAt, chosenUntil, dest, caller, attempt, id, owner)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SettleDecision implements Store.
func (s *SQLite) SettleDecision(ctx context.Context, owner string, id int64, attempt string, at int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `UPDATE conductor_decisions SET closed_at = ?, pending_at = 0,
		chosen = CASE WHEN chosen_until > ? THEN chosen ELSE '' END
		WHERE id = ? AND owner = ? AND closed_at = 0 AND pending_at != 0 AND pending_attempt = ?`, at, at, id, owner, attempt)
	return err
}

// ReleaseDecision implements Store.
func (s *SQLite) ReleaseDecision(ctx context.Context, owner string, id int64, attempt string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `UPDATE conductor_decisions SET pending_at = 0, answer = '', chosen = '', chosen_at = 0, pending_dest = '', pending_caller = '', pending_attempt = ''
		WHERE id = ? AND owner = ? AND closed_at = 0 AND pending_at != 0 AND pending_attempt = ?`, id, owner, attempt)
	return err
}

// ClaimDecisionGrant implements Store.
func (s *SQLite) ClaimDecisionGrant(ctx context.Context, owner string, id int64, chatID, attempt, text string, notBefore, at int64) (Decision, bool, error) {
	if chatID == "" || attempt == "" {
		return Decision{}, false, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// One statement, claim and read together, not cancelled midway: a claim
	// is never taken without its caller learning its attempt.
	d, err := scanDecision(s.writer.QueryRowContext(context.WithoutCancel(ctx), `UPDATE conductor_decisions SET
		grant_attempt = CASE WHEN grant_used_at = 0 THEN ? ELSE grant_attempt END,
		grant_text = CASE WHEN grant_used_at = 0 THEN ? ELSE grant_text END,
		grant_used_at = CASE WHEN grant_used_at = 0 THEN ? ELSE grant_used_at END
		WHERE id = ? AND owner = ? AND closed_at != 0 AND pending_at = 0 AND chosen != '' AND chosen_at >= ? AND chat_id = ? AND grant_sent_at = 0
		RETURNING `+decisionCols, attempt, text, at, id, owner, notBefore, chatID))
	if errors.Is(err, sql.ErrNoRows) {
		return Decision{}, false, nil
	}
	if err != nil {
		return Decision{}, false, err
	}
	return d, true, nil
}

// SettleDecisionGrant implements Store.
func (s *SQLite) SettleDecisionGrant(ctx context.Context, owner string, id int64, attempt string, at int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `UPDATE conductor_decisions SET grant_sent_at = ?
		WHERE id = ? AND owner = ? AND grant_used_at != 0 AND grant_sent_at = 0 AND grant_attempt = ?`, at, id, owner, attempt)
	return err
}

// ListPendingDecisions implements Store.
func (s *SQLite) ListPendingDecisions(ctx context.Context, before int64) ([]Decision, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+decisionCols+` FROM conductor_decisions
		WHERE closed_at = 0 AND pending_at != 0 AND pending_at < ? ORDER BY id`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// AddScore implements Store.
func (s *SQLite) AddScore(ctx context.Context, owner, kind, key string, at int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `INSERT OR IGNORE INTO conductor_scores (owner, kind, key, at) VALUES (?, ?, ?, ?)`, owner, kind, key, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// CountScores implements Store.
func (s *SQLite) CountScores(ctx context.Context, owner string, from, to int64) (map[string]int, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT kind, COUNT(*) FROM conductor_scores WHERE owner = ? AND at >= ? AND at < ? GROUP BY kind`, owner, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// RecordCorrection implements Store.
func (s *SQLite) RecordCorrection(ctx context.Context, owner, source string, repeat bool, ledger string, at int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO conductor_scores (owner, kind, key, at) VALUES (?, 'correction', ?, ?)`, owner, source, at)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if repeat {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO conductor_scores (owner, kind, key, at) VALUES (?, 'repeat', ?, ?)`, owner, source, at); err != nil {
			return false, err
		}
	}
	if ledger != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO conductor_ledger (owner, body, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(owner) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at`, owner, ledger, at); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// --- Projects ---

const projectCols = `id, owner, name, brief, rev, created_at, updated_at, brief_by`

func scanProject(r rowScanner) (agent.Project, error) {
	var p agent.Project
	err := r.Scan(&p.ID, &p.Owner, &p.Name, &p.Brief, &p.Rev, &p.CreatedAt, &p.UpdatedAt, &p.BriefBy)
	return p, err
}

// CreateProject implements Store.
func (s *SQLite) CreateProject(ctx context.Context, p agent.Project) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `INSERT INTO projects (`+projectCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Owner, p.Name, p.Brief, p.Rev, p.CreatedAt, p.UpdatedAt, p.BriefBy)
	if isConstraintErr(err) {
		return ErrConflict
	}
	return err
}

// GetProject implements Store.
func (s *SQLite) GetProject(ctx context.Context, id string) (agent.Project, error) {
	p, err := scanProject(s.reader.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.Project{}, ErrNotFound
	}
	return p, err
}

// ListProjects implements Store: by name.
func (s *SQLite) ListProjects(ctx context.Context, owner string) ([]agent.Project, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+projectCols+` FROM projects WHERE owner = ? ORDER BY LOWER(name), id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agent.Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdateProject implements Store.
func (s *SQLite) UpdateProject(ctx context.Context, p agent.Project) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `UPDATE projects SET name = ?, brief = ?, rev = ?, updated_at = ?, brief_by = ? WHERE id = ?`,
		p.Name, p.Brief, p.Rev, p.UpdatedAt, p.BriefBy, p.ID)
	if isConstraintErr(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteProject implements Store.
func (s *SQLite) DeleteProject(ctx context.Context, id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Shares ---

// AddShare implements Store.
func (s *SQLite) AddShare(ctx context.Context, sh agent.Share) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `INSERT INTO shares (id, owner, kind, target_id, link_id, login, role, created_at, allow_seat) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sh.ID, sh.Owner, sh.Kind, sh.TargetID, sh.LinkID, sh.Login, sh.Role, sh.CreatedAt, boolToInt(sh.AllowSeat))
	if isConstraintErr(err) {
		return ErrConflict
	}
	return err
}

// ListShares implements Store.
func (s *SQLite) ListShares(ctx context.Context, owner string) ([]agent.Share, error) {
	q := `SELECT id, owner, kind, target_id, link_id, login, role, created_at, allow_seat, seat_consent FROM shares`
	var args []any
	if owner != "" {
		q += ` WHERE owner = ?`
		args = append(args, owner)
	}
	rows, err := s.reader.QueryContext(ctx, q+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agent.Share{}
	for rows.Next() {
		var sh agent.Share
		var seat, consent int
		if err := rows.Scan(&sh.ID, &sh.Owner, &sh.Kind, &sh.TargetID, &sh.LinkID, &sh.Login, &sh.Role, &sh.CreatedAt, &seat, &consent); err != nil {
			return nil, err
		}
		sh.AllowSeat, sh.SeatConsent = seat != 0, consent != 0
		out = append(out, sh)
	}
	return out, rows.Err()
}

// DeleteShare implements Store.
func (s *SQLite) DeleteShare(ctx context.Context, id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `DELETE FROM shares WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetShareSeatConsent implements Store.
func (s *SQLite) SetShareSeatConsent(ctx context.Context, id string, consent bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `UPDATE shares SET seat_consent = ? WHERE id = ?`, boolToInt(consent), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
