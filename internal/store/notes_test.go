package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/stretchr/testify/require"
)

// The notes are kept across a reopen of the database.
func TestThreadNotesPersist(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	require.NoError(t, os.Mkdir(dir, 0o700))
	path := filepath.Join(dir, "papaya.db")
	s, err := OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: filepath.Dir(dir)})
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, s.CreateThread(ctx, agent.Thread{ID: "t1", Owner: "a", Machine: "m", Notes: "first", NotesTo: 2}))
	n, to := "second", 7
	_, err = s.CommitBatch(ctx, "t1", Batch{ThreadPatch: &ThreadPatch{Notes: &n, NotesTo: &to}})
	require.NoError(t, err)
	require.NoError(t, s.Close())
	s, err = OpenSQLiteWithOptions(path, SQLiteOptions{TrustedRoot: filepath.Dir(dir)})
	require.NoError(t, err)
	defer s.Close()
	got, err := s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, "second", got.Notes)
	require.Equal(t, 7, got.NotesTo)
}
