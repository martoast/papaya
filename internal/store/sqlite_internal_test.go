package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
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
