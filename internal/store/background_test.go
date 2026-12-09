package store_test

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// The background column on a database from before it: added at open,
// written by a thread patch, kept across a reopen, cleared by one.
func TestBackgroundColumnExistingDatabaseReopenClear(t *testing.T) {
	s, path := openTestDB(t, "t1")
	require.NoError(t, s.Close())
	// The database as an older hub left it: no background column.
	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	_, err = db.Exec(`ALTER TABLE threads DROP COLUMN background`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s, err = openTrusted(path)
	require.NoError(t, err)
	list := agent.EncodeBackground([]agent.BackgroundTask{{ID: "b1", Kind: agent.BgCommand, Description: "train"}})
	th, err := updateThread(t, s, "t1", store.ThreadPatch{Background: ptr(string(list))})
	require.NoError(t, err)
	require.Equal(t, list, th.Background)
	require.NoError(t, s.Close())

	s, err = openTrusted(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	th, err = s.GetThread(ctx, "t1")
	require.NoError(t, err)
	require.Equal(t, list, th.Background, "kept across a reopen")
	th, err = updateThread(t, s, "t1", store.ThreadPatch{Background: ptr("")})
	require.NoError(t, err)
	require.Empty(t, th.Background)
}
