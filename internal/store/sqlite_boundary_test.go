package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// These tests build every directory they rely on explicitly and chmod it, so
// the umask and the location of t.TempDir() (often under a world-writable
// /tmp) do not decide the outcome. HOME is pointed at a separate private
// directory so "outside the home directory" holds wherever the tests run.

// mkdirMode creates p and forces its mode past the umask.
func mkdirMode(t *testing.T, p string, mode os.FileMode) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(p, 0o700))
	require.NoError(t, os.Chmod(p, mode))
	return p
}

// isolateHome points HOME at a fresh private directory and returns it.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := mkdirMode(t, filepath.Join(t.TempDir(), "home"), 0o700)
	t.Setenv("HOME", home)
	return home
}

// requireNothingCreated asserts that neither the database nor a sidecar
// exists, i.e. the open was refused before SQLite touched the path.
func requireNothingCreated(t *testing.T, dbPath string) {
	t.Helper()
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"} {
		_, err := os.Lstat(p)
		require.True(t, os.IsNotExist(err), "%s must not have been created (err=%v)", p, err)
	}
}

func openWithRoot(path, root string) (*store.SQLite, error) {
	return store.OpenSQLiteWithOptions(path, store.SQLiteOptions{TrustedRoot: root})
}

// TestPreflightOutsideHomeUntrustedParentRejectedBeforeAnyFile covers a
// database outside the home directory whose leaf directory is private (0700)
// while a parent between it and the boundary is not.
func TestPreflightOutsideHomeUntrustedParentRejectedBeforeAnyFile(t *testing.T) {
	isolateHome(t)

	for _, mode := range []os.FileMode{0o777, 0o770, 0o777 | os.ModeSticky} {
		t.Run(mode.String(), func(t *testing.T) {
			// Proves: a group- or world-writable parent (sticky or not) below
			// a valid trusted root fails the walk, and no database or sidecar
			// file is created in the private leaf.
			root := mkdirMode(t, filepath.Join(t.TempDir(), "state"), 0o700)
			shared := mkdirMode(t, filepath.Join(root, "shared"), mode)
			leaf := mkdirMode(t, filepath.Join(shared, "priv"), 0o700)
			dbPath := filepath.Join(leaf, "papaya.db")

			_, err := openWithRoot(dbPath, root)
			require.Error(t, err)
			require.Contains(t, err.Error(), shared)
			require.Contains(t, err.Error(), "group/world writable")
			requireNothingCreated(t, dbPath)
			entries, err := os.ReadDir(leaf)
			require.NoError(t, err)
			require.Empty(t, entries, "the private leaf must stay empty")
		})
	}

	t.Run("missing_leaf_not_created_under_untrusted_parent", func(t *testing.T) {
		// Proves: directories are created only beneath components that have
		// already passed, so a missing leaf is not made under a writable parent.
		root := mkdirMode(t, filepath.Join(t.TempDir(), "state"), 0o700)
		shared := mkdirMode(t, filepath.Join(root, "shared"), 0o777)
		leaf := filepath.Join(shared, "priv")

		_, err := openWithRoot(filepath.Join(leaf, "papaya.db"), root)
		require.Error(t, err)
		_, statErr := os.Lstat(leaf)
		require.True(t, os.IsNotExist(statErr), "leaf must not be created under an untrusted parent")
	})

	t.Run("no_trusted_root", func(t *testing.T) {
		// Proves: outside the home directory with no trusted root, opening is
		// refused with an error that names the path and the option to set,
		// even though the leaf is private.
		leaf := mkdirMode(t, filepath.Join(t.TempDir(), "priv"), 0o700)
		dbPath := filepath.Join(leaf, "papaya.db")

		_, err := store.OpenSQLite(dbPath)
		require.Error(t, err)
		require.Contains(t, err.Error(), dbPath)
		require.Contains(t, err.Error(), "outside the home directory")
		require.Contains(t, err.Error(), "TrustedRoot")
		requireNothingCreated(t, dbPath)
	})

	t.Run("world_writable_trusted_root", func(t *testing.T) {
		// Proves: a boundary like /tmp (world-writable with the sticky bit)
		// is not accepted as a trusted root.
		root := mkdirMode(t, filepath.Join(t.TempDir(), "tmp-like"), 0o777|os.ModeSticky)
		leaf := mkdirMode(t, filepath.Join(root, "priv"), 0o700)
		dbPath := filepath.Join(leaf, "papaya.db")

		_, err := openWithRoot(dbPath, root)
		require.Error(t, err)
		require.Contains(t, err.Error(), "trusted root")
		requireNothingCreated(t, dbPath)
	})
}

// TestPreflightRejectsSymlinkedAncestor proves that a symlink anywhere
// between the trusted root and the database directory is rejected, even when
// it points at private directories, and nothing is created at its target.
func TestPreflightRejectsSymlinkedAncestor(t *testing.T) {
	isolateHome(t)
	root := mkdirMode(t, filepath.Join(t.TempDir(), "state"), 0o700)
	realDir := mkdirMode(t, filepath.Join(root, "real"), 0o700)
	target := mkdirMode(t, filepath.Join(realDir, "priv"), 0o700)
	require.NoError(t, os.Symlink(realDir, filepath.Join(root, "link")))

	_, err := openWithRoot(filepath.Join(root, "link", "priv", "papaya.db"), root)
	require.Error(t, err)
	require.Contains(t, err.Error(), "symlink")
	requireNothingCreated(t, filepath.Join(target, "papaya.db"))

	// The database directory itself as a symlink is rejected the same way.
	require.NoError(t, os.Symlink(target, filepath.Join(root, "leaflink")))
	_, err = openWithRoot(filepath.Join(root, "leaflink", "papaya.db"), root)
	require.Error(t, err)
	require.Contains(t, err.Error(), "symlink")
	requireNothingCreated(t, filepath.Join(target, "papaya.db"))
}

// TestPreflightStringPrefixIsNotContainment proves the boundary is compared by
// path components: /x/state-evil/... shares a string prefix with /x/state but
// is not beneath it.
func TestPreflightStringPrefixIsNotContainment(t *testing.T) {
	isolateHome(t)
	base := t.TempDir()
	root := mkdirMode(t, filepath.Join(base, "state"), 0o700)
	evil := mkdirMode(t, filepath.Join(base, "state-evil", "priv"), 0o700)
	require.NoError(t, os.Chmod(filepath.Join(base, "state-evil"), 0o700))
	dbPath := filepath.Join(evil, "papaya.db")

	_, err := openWithRoot(dbPath, root)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not beneath the trusted root")
	require.Contains(t, err.Error(), dbPath)
	requireNothingCreated(t, dbPath)

	// A relative trusted root is refused rather than resolved against the
	// working directory.
	_, err = openWithRoot(dbPath, "state")
	require.Error(t, err)
	require.Contains(t, err.Error(), "absolute")
	requireNothingCreated(t, dbPath)
}

// TestTrustedExternalStateDirOpens proves the positive cases: a private state
// root outside the home directory that the test creates (0700) works, with
// missing subdirectories created 0700, and also with the database directly in
// the root; a database inside HOME works with no option.
func TestTrustedExternalStateDirOpens(t *testing.T) {
	home := isolateHome(t)
	root := mkdirMode(t, filepath.Join(t.TempDir(), "state"), 0o700)

	for _, dbPath := range []string{
		filepath.Join(root, "chat", "data", "papaya.db"), // subdirectories created
		filepath.Join(root, "papaya.db"),                 // database directory is the root
	} {
		s, err := openWithRoot(dbPath, root)
		require.NoError(t, err, dbPath)
		require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "t1", Owner: "alice", Machine: "m1"}))
		require.NoError(t, s.Close())

		info, err := os.Stat(filepath.Dir(dbPath))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm())

		s2, err := openWithRoot(dbPath, root)
		require.NoError(t, err)
		th, err := s2.GetThread(ctx, "t1")
		require.NoError(t, err)
		require.Equal(t, "t1", th.ID)
		require.NoError(t, s2.Close())
	}

	// Inside HOME the home directory is the boundary; no option needed.
	homeDB := filepath.Join(home, ".papaya", "papaya.db")
	s, err := store.OpenSQLite(homeDB)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	// ...and an untrusted directory between HOME and the database still fails.
	mkdirMode(t, filepath.Join(home, "open"), 0o777)
	leaf := mkdirMode(t, filepath.Join(home, "open", "priv"), 0o700)
	_, err = store.OpenSQLite(filepath.Join(leaf, "papaya.db"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "group/world writable")
	requireNothingCreated(t, filepath.Join(leaf, "papaya.db"))
}
